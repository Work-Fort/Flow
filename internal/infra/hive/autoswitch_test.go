// SPDX-License-Identifier: Apache-2.0
package hive_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/autoswitch"
	"github.com/Work-Fort/Flow/internal/infra/hive"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

func TestAutoSwitchClient(t *testing.T) {
	var body string
	state := "running"
	conflict := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == hive.AutoSwitchAgentsPath:
			_, _ = io.WriteString(w, `{"agents":[{"id":"agt_1","name":"flow-lead","account":"claude-personal","model":"claude-opus-5-5","switching":false,
"accounts":[{"account":"claude-work","model":"claude-opus-5-5","usable":false},{"account":"claude-personal"}]},
{"id":"agt_2","account":"chatgpt-work","off_list":true,"accounts":[{"account":"claude-work"}]}]}`)
		case r.Method == http.MethodPost && r.URL.Path == hive.AutoSwitchPath:
			b, _ := io.ReadAll(r.Body)
			body = string(b)
			if conflict {
				w.WriteHeader(http.StatusConflict)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"rol_1"}`)
		case r.Method == http.MethodGet && r.URL.Path == hive.RolloutPath("rol_1"):
			_, _ = io.WriteString(w, `{"id":"rol_1","state":"`+state+`"}`)
		default:
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c, err := hive.NewAutoSwitchClient(svcclient.Config{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	agents, err := c.ListAutoSwitchAgents(ctx)
	if err != nil || len(agents) != 2 {
		t.Fatalf("agents = %+v, %v", agents, err)
	}
	if agents[0].OffList || !agents[1].OffList {
		t.Errorf("off list = %v, %v; want false when the field is missing, then true", agents[0].OffList, agents[1].OffList)
	}
	a := agents[0]
	if a.ID != "agt_1" || a.Account != "claude-personal" || len(a.Accounts) != 2 || a.Accounts[0].Usable || !a.Accounts[1].Usable {
		t.Errorf("agent = %+v", a)
	}
	id, err := c.StartSwitch(ctx, "claude-work", "claude-opus-5-5", []string{"agt_1"})
	if err != nil || id != "rol_1" {
		t.Fatalf("id = %q, %v", id, err)
	}
	if body != `{"account":"claude-work","model":"claude-opus-5-5","agents":["agt_1"]}` {
		t.Errorf("body = %s", body)
	}
	if done, err := c.SwitchFinished(ctx, "rol_1"); err != nil || done {
		t.Errorf("running: %v, %v", done, err)
	}
	state = "paused"
	if done, err := c.SwitchFinished(ctx, "rol_1"); err != nil || done {
		t.Errorf("paused: %v, %v", done, err)
	}
	state = "done"
	if done, err := c.SwitchFinished(ctx, "rol_1"); err != nil || !done {
		t.Errorf("done: %v, %v", done, err)
	}
	conflict = true
	if _, err := c.StartSwitch(ctx, "claude-work", "", []string{"agt_1"}); !errors.Is(err, autoswitch.ErrBusy) {
		t.Errorf("409: %v", err)
	}
}

// usable alone decides: unset (an older Hive) means usable, and a reason may
// come with a usable account.
func TestAutoSwitchClient_Usable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"agents":[{"id":"agt_1","account":"a","new_field":1,"accounts":[
{"account":"a","usable":true,"reason":"already on it"},{"account":"b","reason":"note"},{"account":"c","usable":false},{"account":"d","usable":null}]}]}`)
	}))
	defer srv.Close()
	c, err := hive.NewAutoSwitchClient(svcclient.Config{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	agents, err := c.ListAutoSwitchAgents(context.Background())
	if err != nil || len(agents) != 1 {
		t.Fatalf("agents = %+v, %v", agents, err)
	}
	want := []autoswitch.Choice{{Account: "a", Usable: true}, {Account: "b", Usable: true}, {Account: "c"}, {Account: "d", Usable: true}}
	if !slices.Equal(agents[0].Accounts, want) {
		t.Errorf("accounts = %+v, want %+v", agents[0].Accounts, want)
	}
}

// A field Flow can't parse fails the list, and the log names the field but
// not its value (protojson names it in lowerCamelCase).
func TestAutoSwitchClient_Unparsed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"agents":[{"id":"agt_1","off_list":"SECRET"}]}`)
	}))
	defer srv.Close()
	c, err := hive.NewAutoSwitchClient(svcclient.Config{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	old := log.Default()
	log.SetDefault(log.New(&buf))
	defer log.SetDefault(old)
	agents, err := c.ListAutoSwitchAgents(context.Background())
	if err == nil || agents != nil {
		t.Fatalf("agents = %+v, %v; want an error", agents, err)
	}
	for name, got := range map[string]string{"error": err.Error(), "log": buf.String()} {
		if !strings.Contains(got, "offList") || strings.Contains(got, "SECRET") {
			t.Errorf("%s = %q; want the field without its value", name, got)
		}
	}
	if !strings.Contains(buf.String(), "hive_auto_switch_agents") {
		t.Errorf("log = %q; want the feed", buf.String())
	}
}
