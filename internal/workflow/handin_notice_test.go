// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// newHandInFixture returns an in-progress item whose service has a chat and
// retries notices without waiting.
func newHandInFixture(t *testing.T, runtimeCfg, fields string) (*workerFixture, *recordingChat) {
	t.Helper()
	f := newWorkCheckFixture(t, runtimeCfg, fields)
	chat := &recordingChat{}
	f.svc.WithChat(chat)
	f.svc.handIns.retryDelays = []time.Duration{0, 0}
	return f, chat
}

func (f *workerFixture) mustHandIn(t *testing.T, req TransitionRequest) {
	t.Helper()
	if err := f.handIn(req); err != nil {
		t.Fatalf("hand-in: %v", err)
	}
	f.svc.handIns.wg.Wait()
	w, err := f.store.GetWorkItem(context.Background(), "wi_wk")
	if err != nil {
		t.Fatal(err)
	}
	if w.CurrentStepID != "stp_df_local_review" {
		t.Fatalf("step = %s, want stp_df_local_review", w.CurrentStepID)
	}
}

func TestHandInNotice_ChannelMentionsAndText(t *testing.T) {
	const ready = "📥 wi_wk (X) is ready for review."
	for _, tc := range []struct {
		name, runtime, fields string
		req                   TransitionRequest
		channel, text         string
		mentions              []string
	}{
		{"instance config", `{"notify_channel":"#combine","notify_mentions":["@combine","ops"]}`, `{"combine_branch":"refs/heads/feat/x"}`, TransitionRequest{},
			"combine", "@combine @ops " + ready + " Branch: feat/x.", []string{"combine", "ops"}},
		{"item overrides", `{"notify_channel":"combine","notify_mentions":["combine"]}`, `{"combine_branch":"feat/x","notify_channel":"other","notify_mentions":"boss"}`, TransitionRequest{},
			"other", "@boss " + ready + " Branch: feat/x.", []string{"boss"}},
		{"item pings nobody", `{"notify_mentions":["combine"]}`, `{"combine_branch":"feat/x","notify_mentions":[]}`, TransitionRequest{},
			"fallback", ready + " Branch: feat/x.", nil},
		{"no mentions configured", `{}`, `{"combine_branch":"feat/x"}`, TransitionRequest{},
			"fallback", ready + " Branch: feat/x.", nil},
		{"no runtime config", "", `{"combine_branch":"feat/x"}`, TransitionRequest{},
			"fallback", ready + " Branch: feat/x.", nil},
		{"made by the worker", `{"worker_identity":"flow-dev","notify_mentions":"lead"}`, `{"combine_branch":"feat/x"}`, TransitionRequest{ActorAgentID: "flow-dev", CallerIDs: []string{"flow-dev"}},
			"fallback", "@lead " + ready + " Branch: feat/x.", []string{"lead"}},
		{"overridden check, no branch", `{"worker_identity":"flow-dev","notify_mentions":"lead"}`, `{}`, TransitionRequest{OverrideWorkCheck: true, Reason: "parked", CallerIDs: []string{"flow-lead"}},
			"fallback", "@lead " + ready, []string{"lead"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, chat := newHandInFixture(t, tc.runtime, tc.fields)
			f.mustHandIn(t, tc.req)
			if len(chat.notices) != 1 {
				t.Fatalf("notices = %+v, want one", chat.notices)
			}
			n := chat.notices[0]
			if n.Channel != tc.channel || n.Content != tc.text || !slices.Equal(n.Mentions, tc.mentions) {
				t.Errorf("notice = %+v, want channel %q, text %q, mentions %v", n, tc.channel, tc.text, tc.mentions)
			}
			hist, err := f.store.GetTransitionHistory(context.Background(), "wi_wk")
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(hist, func(h *domain.TransitionHistory) bool {
				return h.TransitionID == "trn_df_review" && strings.Contains(n.IdempotencyKey, h.ID)
			}) {
				t.Errorf("key %q does not name the hand-in", n.IdempotencyKey)
			}
		})
	}
}

// The notice needs neither a worker launcher nor a chat provider to be set up.
// A hand-in counts as a review notice in a person's preferences.
func TestHandInNotice_Preferences(t *testing.T) {
	for _, tc := range []struct {
		name  string
		prefs domain.NoticeMentions
		want  []string
	}{
		{"default", domain.NoticeMentions{}, []string{"flow-dev"}},
		{"on", domain.NoticeMentions{Reviews: choice(true)}, []string{"flow-dev", "kaz"}},
		{"another kind", domain.NoticeMentions{Comments: choice(true), Status: choice(true)}, []string{"flow-dev"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, chat := newHandInFixture(t, `{"notify_mentions":["flow-dev"]}`, `{"combine_branch":"feat/x","requester":"kaz"}`)
			f.svc.WithPrincipals(testDirectory)
			if err := f.store.SetNoticeMentions(context.Background(), "kaz", tc.prefs); err != nil {
				t.Fatal(err)
			}
			f.mustHandIn(t, TransitionRequest{})
			if len(chat.notices) != 1 || !slices.Equal(chat.notices[0].Mentions, tc.want) {
				t.Errorf("notices = %+v, want mentions %v", chat.notices, tc.want)
			}
		})
	}
}

func TestHandInNotice_OptionalParts(t *testing.T) {
	f, chat := newHandInFixture(t, `{"notify_mentions":"lead"}`, `{"combine_branch":"feat/x"}`)
	f.svc.WithWorkers(nil, WorkerDefaults{})
	f.mustHandIn(t, TransitionRequest{})
	if len(chat.notices) != 1 {
		t.Errorf("without a launcher: notices = %+v, want one", chat.notices)
	}

	f, _ = newHandInFixture(t, `{}`, `{"combine_branch":"feat/x"}`)
	f.svc.WithChat(nil)
	f.mustHandIn(t, TransitionRequest{})
}

func TestHandInNotice_OnlyForCommittedHandIns(t *testing.T) {
	f, chat := newHandInFixture(t, `{"notify_mentions":"lead"}`, `{}`)
	if err := f.handIn(TransitionRequest{}); !errors.Is(err, domain.ErrHandInRefused) {
		t.Fatalf("err = %v, want ErrHandInRefused", err)
	}
	f.svc.handIns.wg.Wait()
	if len(chat.notices) != 0 {
		t.Fatalf("a refused hand-in was announced: %+v", chat.notices)
	}

	// Start, gate and rejection around two hand-ins post nothing themselves.
	f, chat = newHandInFixture(t, `{"notify_mentions":"lead"}`, `{"combine_branch":"feat/x"}`)
	f.mustHandIn(t, TransitionRequest{})
	f.transition(t, "trn_df_gate")
	f.reject(t)
	f.svc.handIns.wg.Wait()
	if len(chat.notices) != 1 {
		t.Fatalf("after rework: notices = %+v, want one", chat.notices)
	}
	f.mustHandIn(t, TransitionRequest{})
	if len(chat.notices) != 2 || chat.notices[0].IdempotencyKey == chat.notices[1].IdempotencyKey {
		t.Fatalf("second hand-in: notices = %+v, want two with different keys", chat.notices)
	}
}

func TestHandInNotice_Retries(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		failures                   int
		wantTries, posted, audited int
	}{
		{"recovers", 2, 3, 1, 0},
		{"keeps failing", 100, 3, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, chat := newHandInFixture(t, `{"notify_mentions":"lead"}`, `{"combine_branch":"feat/x"}`)
			var keys []string
			chat.postErr = func(n domain.ChatNotice) error {
				keys = append(keys, n.IdempotencyKey)
				if len(keys) <= tc.failures {
					return errors.New("chat down")
				}
				return nil
			}
			f.mustHandIn(t, TransitionRequest{ActorAgentID: "flow-dev"})
			if len(keys) != tc.wantTries || keys[0] == "" || len(slices.Compact(slices.Clone(keys))) != 1 {
				t.Errorf("keys = %q, want %d attempts with one key", keys, tc.wantTries)
			}
			if len(chat.notices) != tc.posted {
				t.Errorf("notices = %+v, want %d", chat.notices, tc.posted)
			}
			evs, err := f.store.ListAuditEventsFiltered(context.Background(), domain.AuditFilter{WorkflowID: "ins_wk", EventType: string(domain.AuditEventHandInNoticeFailed)})
			if err != nil {
				t.Fatal(err)
			}
			if len(evs) != tc.audited {
				t.Fatalf("audit = %+v, want %d", evs, tc.audited)
			}
			if tc.audited == 0 {
				return
			}
			var p struct {
				WorkItemID string   `json:"work_item_id"`
				Channel    string   `json:"channel"`
				Mentions   []string `json:"mentions"`
				Attempts   int      `json:"attempts"`
				Error      string   `json:"error"`
			}
			if err := json.Unmarshal(evs[0].Payload, &p); err != nil {
				t.Fatal(err)
			}
			if evs[0].AgentID != "flow-dev" || p.WorkItemID != "wi_wk" || p.Channel != "fallback" || !slices.Equal(p.Mentions, []string{"lead"}) || p.Attempts != 3 || p.Error != "chat down" {
				t.Errorf("audit = %+v payload %+v", evs[0], p)
			}
		})
	}
}

func TestHandInNotice_SlowChatDoesNotDelayTransition(t *testing.T) {
	f, chat := newHandInFixture(t, `{}`, `{"combine_branch":"feat/x"}`)
	release := make(chan struct{})
	chat.postErr = func(domain.ChatNotice) error { <-release; return nil }

	// The request's context ends with the request; the notice must survive it.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := f.svc.TransitionItem(ctx, TransitionRequest{WorkItemID: "wi_wk", TransitionID: "trn_df_review"})
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Error("the transition waited for the chat service")
	}
	cancel()
	close(release)
	f.svc.handIns.wg.Wait()
	if len(chat.notices) != 1 {
		t.Errorf("notices = %+v, want one", chat.notices)
	}
}
