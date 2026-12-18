// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// TestTransitionLog checks that POST /v1/items/{id}/transition logs the
// caller with each accepted or refused transition.
func TestTransitionLog(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	log.SetFormatter(log.JSONFormatter)
	t.Cleanup(func() { log.SetOutput(os.Stderr); log.SetFormatter(log.TextFormatter) })

	e := newScheduleItemsEnv(t)
	srv := httptest.NewServer(withRequestMeta(e.srv.Config.Handler))
	t.Cleanup(srv.Close)
	if err := e.store.CreateWorkItem(context.Background(), &domain.WorkItem{
		ID: "wi_log", InstanceID: "ins", Title: "t", CurrentStepID: "stp_todo", Priority: domain.PriorityNormal,
	}); err != nil {
		t.Fatal(err)
	}

	transition := func(user, transitionID string, want int) map[string]any {
		t.Helper()
		logs.Reset()
		body, _ := json.Marshal(map[string]any{"transition_id": transitionID})
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/items/wi_log/transition", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "flow-test/1.0")
		if user != "" {
			req.Header.Set("X-Test-User", user)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("%s by %q: status %d, want %d", transitionID, user, resp.StatusCode, want)
		}
		var found map[string]any
		sc := bufio.NewScanner(&logs)
		for sc.Scan() {
			var line map[string]any
			if json.Unmarshal(sc.Bytes(), &line) != nil {
				continue
			}
			if msg, _ := line["msg"].(string); strings.HasPrefix(msg, "work item transition") {
				if found != nil {
					t.Fatalf("more than one transition log line: %s", logs.String())
				}
				found = line
			}
		}
		if found == nil {
			t.Fatalf("no transition log line in %q", logs.String())
		}
		remote, _ := found["remote_addr"].(string)
		if !strings.HasPrefix(remote, "127.0.0.1:") {
			t.Errorf("remote_addr = %q", remote)
		}
		if found["user_agent"] != "flow-test/1.0" || found["work_item"] != "wi_log" || found["transition"] != transitionID {
			t.Errorf("log line = %v", found)
		}
		return found
	}

	ok := transition("items", "trn_review", http.StatusOK)
	if ok["msg"] != "work item transitioned" || ok["level"] != "info" || ok["from_step"] != "stp_todo" ||
		ok["to_step"] != "stp_review" || ok["actor"] != "items" || ok["auth_method"] != "key" {
		t.Errorf("success line = %v", ok)
	}

	// Not at stp_todo any more: the service refuses the transition.
	failed := transition("items", "trn_review", http.StatusUnprocessableEntity)
	if failed["msg"] != "work item transition failed" || failed["level"] != "warn" || failed["from_step"] != "stp_review" ||
		failed["actor"] != "items" || failed["auth_method"] != "key" || failed["err"] == nil || failed["to_step"] != nil {
		t.Errorf("failure line = %v", failed)
	}

	// Refused by authorization before the service is asked.
	denied := transition("reader-a", "trn_approved", http.StatusForbidden)
	if denied["msg"] != "work item transition failed" || denied["actor"] != "reader-a" || denied["auth_method"] != "key" ||
		denied["from_step"] != "" || denied["err"] == nil {
		t.Errorf("denied line = %v", denied)
	}

	anon := transition("", "trn_approved", http.StatusForbidden)
	if anon["msg"] != "work item transition failed" || anon["actor"] != "anonymous" || anon["auth_method"] != "none" {
		t.Errorf("anonymous line = %v", anon)
	}
}
