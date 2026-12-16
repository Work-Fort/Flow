// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestDefaultNotifyChannel(t *testing.T) {
	for _, tc := range []struct{ name, runtime, fields, chat, def, want string }{
		{"no default", `{}`, `{}`, "", "", "fallback"},
		{"default replaces the repository name", `{}`, `{"combine_repo":"app"}`, "", "general", "general"},
		{"chat integration wins", `{}`, `{}`, "team", "general", "team"},
		{"runtime config wins", `{"notify_channel":"#ops"}`, `{}`, "team", "general", "ops"},
		{"item wins", `{"notify_channel":"ops"}`, `{"notify_channel":"mine"}`, "team", "general", "mine"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, chat := newHandInFixture(t, tc.runtime, tc.fields)
			f.svc.WithDefaultNotifyChannel(tc.def)
			ctx := context.Background()
			inst, err := f.store.GetInstance(ctx, "ins_wk")
			if err != nil {
				t.Fatal(err)
			}
			if tc.chat != "" {
				inst.IntegrationConfigs = append(inst.IntegrationConfigs, domain.IntegrationConfig{
					AdapterType: "chat", Config: json.RawMessage(`{"channel":"` + tc.chat + `"}`),
				})
			}
			item, err := f.store.GetWorkItem(ctx, "wi_wk")
			if err != nil {
				t.Fatal(err)
			}

			// One notice of each kind that picks its channel itself.
			f.svc.postHandIn(ctx, inst, item, &domain.TransitionHistory{ID: "h1"})
			f.svc.spawnFailed(ctx, inst, domain.WorkerSpec{WorkItemID: item.ID, InstanceID: inst.ID}, "", errors.New("no image"))
			if len(chat.notices) != 2 {
				t.Fatalf("notices = %+v, want two", chat.notices)
			}
			for _, n := range chat.notices {
				if n.Channel != tc.want {
					t.Errorf("%q went to %q, want %q", n.Content, n.Channel, tc.want)
				}
			}
			// GitHub events: for the whole instance, and for an item.
			for _, n := range []*githubNotice{{instanceWide: true}, {items: []*domain.WorkItem{item}}} {
				want := tc.want
				if n.instanceWide && tc.name == "item wins" {
					want = "ops"
				}
				if got := f.svc.noticeTargets(ctx, inst, n); len(got) != 1 || got[0].Channel != want {
					t.Errorf("GitHub event targets = %+v, want %q", got, want)
				}
			}
		})
	}
}
