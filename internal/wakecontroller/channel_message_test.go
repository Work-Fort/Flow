// SPDX-License-Identifier: Apache-2.0
package wakecontroller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/log"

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

const secretProof = "proof-that-stays-secret"

func channelMessage(target string, seq int64) domain.WakeEvent {
	ev := mention(target, seq)
	ev.Event, ev.TargetID, ev.FromType, ev.TargetProof = domain.WakeEventChannelMessage, "id-"+target, "user", secretProof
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
	got := w.calls[0].req
	if got.Recheck == nil {
		t.Error("a channel message must be checked again after a wait")
	}
	got.Recheck = nil
	if !reflect.DeepEqual(got, want) {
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

// checks is what the checks of a channel message answer.
type checks struct {
	nopStream
	eligible   bool
	err        error
	agent      string
	agentErr   error
	workers    []string
	workersErr error
	checked    []domain.WakeEvent
}

func (s *checks) CheckWakeTarget(_ context.Context, ev domain.WakeEvent) (bool, error) {
	s.checked = append(s.checked, ev)
	return s.eligible, s.err
}

func (s *checks) configure(cfg *Config) {
	cfg.Stream = s
	cfg.RunsWorkers = func(_ context.Context, n string) (bool, error) { return slices.Contains(s.workers, n), s.workersErr }
	cfg.PersistentAgent = func(context.Context, string) (string, error) { return s.agent, s.agentErr }
}

// Every check has to say yes. A refused post leaves the message free for a
// mention, which needs none of the checks, and starts the target by its name.
func TestChannelMessageNeedsEveryCheck(t *testing.T) {
	down := errors.New("down")
	cases := map[string]struct {
		change func(*checks)
		mutate func(*Config)
		want   string // the agent that the post starts
	}{
		"all say yes":                 {func(*checks) {}, nil, "agt-1"},
		"the event no longer holds":   {func(s *checks) { s.eligible = false }, nil, ""},
		"sharkfin is down":            {func(s *checks) { s.err = down }, nil, ""},
		"an error beats a yes":        {func(s *checks) { s.eligible, s.err = true, down }, nil, ""},
		"no persistent agent":         {func(s *checks) { s.agent = "" }, nil, ""},
		"hive is down":                {func(s *checks) { s.agentErr = down }, nil, ""},
		"username is a worker's":      {func(s *checks) { s.workers = []string{"a"} }, nil, ""},
		"canonical ID is a worker's":  {func(s *checks) { s.workers = []string{"agt-1"} }, nil, ""},
		"canonical ID of a job":       {func(s *checks) { s.agent = "worker-wi-1" }, nil, ""},
		"canonical ID of a local job": {func(s *checks) { s.agent = "local-worker-wi-1" }, nil, ""},
		"workers unknown":             {func(s *checks) { s.workersErr = down }, nil, ""},
		"no agent lookup":             {func(*checks) {}, func(c *Config) { c.PersistentAgent = nil }, ""},
		"no worker lookup":            {func(*checks) {}, func(c *Config) { c.RunsWorkers = nil }, ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s := &checks{eligible: true, agent: "agt-1"}
			tc.change(s)
			w, r, chat := newWaker(domain.WakeAgentResult{Status: domain.WakeStatusWaking}), &fakeRestarter{}, &fakeChat{}
			c := newTestController(t, w, chat, newClock(), func(cfg *Config) {
				s.configure(cfg)
				cfg.Restarter = r
				if tc.mutate != nil {
					tc.mutate(cfg)
				}
			})
			ev := channelMessage("a", 1)
			handle(c, ev)
			if tc.want != "" {
				if w.count() != 1 || w.calls[0].req.AgentID != tc.want || len(s.checked) != 1 || s.checked[0] != ev {
					t.Fatalf("%d calls, checked %+v", w.count(), s.checked)
				}
				return
			}
			reactions, notices := chat.snapshot()
			if w.count() != 0 || len(r.got) != 0 || len(reactions) != 0 || len(notices) != 0 {
				t.Fatalf("calls %d restarts %d reactions %v notices %v", w.count(), len(r.got), reactions, notices)
			}
			ev.Event = domain.WakeEventMention
			handle(c, ev)
			if w.count() != 1 || w.calls[0].req.AgentID != "a" || w.calls[0].req.Recheck != nil {
				t.Fatalf("the mention made %d calls", w.count())
			}
		})
	}
}

// recheckWaker makes each request wait, during which wait changes something.
type recheckWaker struct {
	wait    func()
	started int
}

func (w *recheckWaker) WakeAgent(ctx context.Context, req domain.WakeAgentRequest) (domain.WakeAgentResult, error) {
	w.wait()
	if !req.Recheck(ctx) {
		return domain.WakeAgentResult{}, domain.ErrWakeWithdrawn
	}
	w.started++
	return domain.WakeAgentResult{Status: domain.WakeStatusWaking}, nil
}

func TestChannelMessageChangesWhilePending(t *testing.T) {
	for name, change := range map[string]func(*checks){
		"nothing":     func(*checks) {},
		"opted out":   func(s *checks) { s.eligible = false },
		"name reused": func(s *checks) { s.agent = "agt-2" },
		"hive down":   func(s *checks) { s.agentErr = errors.New("down") },
		"now workers": func(s *checks) { s.workers = []string{"a"} },
	} {
		t.Run(name, func(t *testing.T) {
			s, chat := &checks{eligible: true, agent: "agt-1"}, &fakeChat{}
			w := &recheckWaker{wait: func() { change(s) }}
			c := newTestController(t, nil, chat, newClock(), func(cfg *Config) { s.configure(cfg); cfg.Waker = w })
			handle(c, channelMessage("a", 1))
			want := 0
			if name == "nothing" {
				want = 1
			}
			reactions, notices := chat.snapshot()
			if w.started != want || len(reactions) != want || len(notices) != 0 {
				t.Fatalf("started %d, reactions %v, notices %v", w.started, reactions, notices)
			}
			// The refusal is no failure of the agent: the next post is tried at once.
			if change = func(*checks) {}; want == 0 {
				*s = checks{eligible: true, agent: "agt-1"}
				if handle(c, channelMessage("a", 2)); w.started != 1 {
					t.Errorf("the next post started %d", w.started)
				}
			}
		})
	}
}

func TestChannelMessageNotices(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	log.SetLevel(log.DebugLevel)
	defer func() { log.SetOutput(os.Stderr); log.SetLevel(log.InfoLevel) }()
	for _, tc := range []struct {
		res           domain.WakeAgentResult
		err           error
		post, mention string
	}{
		{domain.WakeAgentResult{Status: domain.WakeStatusCapacityExceeded, RetryAfter: time.Minute}, nil,
			"No capacity to wake `a` for #flow#1 right now; try again in about 1m0s.",
			"No capacity to wake `a` for #flow#1 right now; mention it again in about 1m0s."},
		{domain.WakeAgentResult{Status: domain.WakeStatusNexusUnavailable}, nil,
			"Could not wake `a` for #flow#1 (nexus unavailable); Flow will try again on a new message after 5s.",
			"Could not wake `a` for #flow#1 (nexus unavailable); Flow will try again on a mention after 5s."},
		{domain.WakeAgentResult{}, errors.New("down"),
			"Could not wake `a` for #flow#1; Flow will try again on a new message after 5s.",
			"Could not wake `a` for #flow#1; Flow will try again on a mention after 5s."},
	} {
		for want, ev := range map[string]domain.WakeEvent{tc.post: channelMessage("a", 1), tc.mention: mention("a", 1)} {
			w, chat := newWaker(tc.res), &fakeChat{}
			w.err = tc.err
			handle(newTestController(t, w, chat, newClock(), nil), ev)
			if _, notices := chat.snapshot(); len(notices) != 1 || notices[0].Content != want {
				t.Errorf("notices %+v, want %q", notices, want)
			}
		}
	}
	// Refused checks are logged, too.
	for _, s := range []*checks{{agent: "a"}, {agent: "a", err: errors.New("down")}, {}} {
		handle(newTestController(t, newWaker(domain.WakeAgentResult{}), &fakeChat{}, newClock(), s.configure), channelMessage("a", 1))
	}
	if out := logs.String(); !strings.Contains(out, "event still holds") || strings.Contains(out, secretProof) {
		t.Errorf("logs lack the refusals or have the proof:\n%s", out)
	}
}

// Nobody retries the refused wake of a post, so a mention must not wait for its
// backoff, nor get lost when it comes during the call.
func TestRefusedPostDoesNotHoldUpMentions(t *testing.T) {
	refusals := map[string]struct {
		res  domain.WakeAgentResult
		err  error
		want int // calls after a post, a second post and a mention
	}{
		"no capacity": {domain.WakeAgentResult{Status: domain.WakeStatusCapacityExceeded, RetryAfter: time.Hour}, nil, 2},
		"error":       {domain.WakeAgentResult{}, errors.New("down"), 2},
		"withdrawn":   {domain.WakeAgentResult{}, domain.ErrWakeWithdrawn, 3},
		"waking":      {domain.WakeAgentResult{Status: domain.WakeStatusWaking}, nil, 1},
		"running":     {domain.WakeAgentResult{Status: domain.WakeStatusAlreadyRunning}, nil, 1},
	}
	for name, tc := range refusals {
		t.Run("later/"+name, func(t *testing.T) {
			w := newWaker(tc.res)
			w.err = tc.err
			c := newTestController(t, w, &fakeChat{}, newClock(), nil)
			handle(c, channelMessage("a", 1))
			handle(c, channelMessage("a", 2))
			handle(c, mention("a", 3))
			if w.count() != tc.want {
				t.Fatalf("%d calls, want %d", w.count(), tc.want)
			}
			if last := w.calls[tc.want-1].req; tc.want > 1 && (last.Reason != domain.WakeReasonMention || last.Seq != 3) {
				t.Errorf("last call %+v", last)
			}
		})
		t.Run("during/"+name, func(t *testing.T) {
			w := newWaker(tc.res)
			w.err, w.block = tc.err, true
			c := newTestController(t, w, &fakeChat{}, newClock(), nil)
			c.Handle(t.Context(), channelMessage("a", 1))
			call := <-w.got
			for seq := int64(2); seq <= 3; seq++ {
				c.Handle(t.Context(), mention("a", seq))
			}
			w.mu.Lock()
			w.block = false
			w.mu.Unlock()
			close(call.release)
			c.WaitInflight()
			want := min(tc.want, 2)
			if w.count() != want {
				t.Fatalf("%d calls, want %d", w.count(), want)
			}
			if last := w.calls[want-1].req; want > 1 && (last.Reason != domain.WakeReasonMention || last.Seq != 2) {
				t.Errorf("last call %+v", last)
			}
		})
	}
}
