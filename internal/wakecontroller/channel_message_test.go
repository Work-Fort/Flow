// SPDX-License-Identifier: Apache-2.0
package wakecontroller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sharkfin"
)

type wakeFrame struct {
	ID       string          `json:"id"`
	Event    string          `json:"event"`
	Data     json.RawMessage `json:"data"`
	Accepted bool            `json:"accepted"`
	Started  bool            `json:"started"`
}

// play sends f over a wake stream to c, and returns how many wakes it started.
func play(t *testing.T, c *Controller, w *fakeWaker, f wakeFrame) int {
	t.Helper()
	var data strings.Builder
	for line := range strings.Lines(string(f.Data)) {
		data.WriteString("data: " + strings.TrimRight(line, "\n") + "\n")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(rw, "event: %s\n%s\n", f.Event, data.String())
	}))
	defer srv.Close()
	before := w.count()
	_ = sharkfin.New(srv.URL, "").StreamWakeEvents(t.Context(), func(ev domain.WakeEvent) error {
		c.Handle(t.Context(), ev)
		return nil
	})
	c.WaitInflight()
	return w.count() - before
}

// TestChannelWake_Contract runs Proto's shared vectors: which frames start the
// target, and that one message starts it once.
func TestChannelWake_Contract(t *testing.T) {
	dir, err := exec.CommandContext(t.Context(), "go", "list", "-m", "-f", "{{.Dir}}", "github.com/Work-Fort/Proto").Output()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "contract-tests", "sharkfin_channel_wake_v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Frames        []wakeFrame `json:"frames"`
		Deduplication []struct {
			ID     string      `json:"id"`
			Frames []wakeFrame `json:"frames"`
		} `json:"deduplication"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Frames) == 0 || len(v.Deduplication) == 0 {
		t.Fatal("no vectors")
	}
	wants := map[bool]int{true: 1}
	for _, f := range v.Frames {
		t.Run(f.ID, func(t *testing.T) {
			w := newWaker(domain.WakeAgentResult{Status: domain.WakeStatusWaking})
			c := newTestController(t, w, &fakeChat{}, newClock(), nil)
			if n := play(t, c, w, f); n != wants[f.Accepted] {
				t.Errorf("%d wakes, accepted = %v", n, f.Accepted)
			}
		})
	}
	for _, d := range v.Deduplication {
		t.Run(d.ID, func(t *testing.T) {
			clk := newClock()
			w := newWaker(domain.WakeAgentResult{Status: domain.WakeStatusWaking})
			c := newTestController(t, w, &fakeChat{}, clk, nil)
			for i, f := range d.Frames {
				if n := play(t, c, w, f); n != wants[f.Started] {
					t.Errorf("frame %d: %d wakes, started = %v", i, n, f.Started)
				}
				clk.Advance(time.Hour) // no cooldown hides a second start
			}
		})
	}
}

func channelMessage(target string, seq int64) domain.WakeEvent {
	ev := mention(target, seq)
	ev.Event, ev.TargetID, ev.FromType = domain.WakeEventChannelMessage, "id-"+target, "user"
	return ev
}

func TestChannelMessageWakes(t *testing.T) {
	chat := &fakeChat{}
	w := newWaker(domain.WakeAgentResult{Status: domain.WakeStatusWaking})
	c := newTestController(t, w, chat, newClock(), nil)
	handle(c, channelMessage("a", 1))
	handle(c, channelMessage("a", 1)) // the same post again
	handle(c, channelMessage("a", 2)) // cooling down
	if w.count() != 1 {
		t.Fatalf("calls = %d", w.count())
	}
	want := domain.WakeAgentRequest{AgentID: "a", Reason: domain.WakeReasonChannelMessage, Channel: "flow", Seq: 1, MessageID: 101, RequestedBy: "kaz"}
	if got := w.calls[0].req; got != want {
		t.Errorf("request = %+v, want %+v", got, want)
	}
	reactions, notices := chat.snapshot()
	if fmt.Sprint(reactions) != fmt.Sprint([]reaction{{"flow", 1, "⏳"}, {"flow", 2, "⏳"}}) || len(notices) != 0 {
		t.Errorf("reactions %v notices %v", reactions, notices)
	}
}

// A post never runs a worker's job again, not even through the Restarter; a
// mention still may. Such a post doesn't use up the message for the mention.
func TestChannelMessageNeverStartsWorkers(t *testing.T) {
	w, r := newWaker(domain.WakeAgentResult{Status: domain.WakeStatusWaking}), &fakeRestarter{}
	c := newTestController(t, w, &fakeChat{}, newClock(), func(cfg *Config) {
		cfg.Restarter = r
		cfg.RunsWorkers = func(_ context.Context, target string) (bool, error) {
			if target == "unknown" {
				return false, errors.New("store is down")
			}
			return target == "app-dev", nil
		}
	})
	for _, target := range []string{"worker-wi-1", "local-worker-wi-1", "app-dev", "unknown"} {
		handle(c, channelMessage(target, 1))
	}
	if w.count() != 0 || len(r.got) != 0 {
		t.Fatalf("workers started: waker %d restarter %+v", w.count(), r.got)
	}
	ev := channelMessage("app-dev", 1)
	ev.Event = domain.WakeEventMention
	handle(c, ev)
	handle(c, channelMessage("a", 1))
	if w.count() != 2 {
		t.Fatalf("calls = %d, want the mention and the agent", w.count())
	}
}

func TestSeenMessagesAreBounded(t *testing.T) {
	c := newTestController(t, newWaker(domain.WakeAgentResult{}), &fakeChat{}, newClock(), nil)
	first := func(id int64) bool { return c.firstSeen(domain.WakeEvent{TargetID: "id-a", MessageID: id}) }
	for id := int64(1); id <= 2*maxSeen+1; id++ {
		if !first(id) {
			t.Fatalf("message %d is not new", id)
		}
	}
	if len(c.seen) != maxSeen || len(c.seenOrder) != maxSeen {
		t.Fatalf("remembers %d and %d messages", len(c.seen), len(c.seenOrder))
	}
	if first(maxSeen+2) || first(2*maxSeen+1) {
		t.Error("forgot one of the last messages")
	}
	if !first(maxSeen + 1) {
		t.Error("still knows an older message")
	}
	if ev := (domain.WakeEvent{MessageID: 1}); !c.firstSeen(ev) || !c.firstSeen(ev) {
		t.Error("an event without a target ID must always be new")
	}
}
