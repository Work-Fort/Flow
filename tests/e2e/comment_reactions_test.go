// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// reactor is a person or agent with a sign-in of their own, in Flow and in Chat.
type reactor struct {
	name, token string
	// env is how their flow CLI finds both services.
	env []string
}

// TestCommentReactionJourney follows the one set of reactions that a comment and
// its notice in Chat share. A person and an ephemeral agent react from either side,
// each with their own sign-in: a Fort's services are reached at addresses of their
// own (Embedded, as Flow's workers have them) or behind one gateway (Connected).
// How the web UI shows and changes them is in web/test/components/comment-reactions.test.tsx.
func TestCommentReactionJourney(t *testing.T) {
	for _, mode := range []string{"Embedded", "Connected"} {
		t.Run(mode, func(t *testing.T) { commentReactionJourney(t, mode == "Connected") })
	}
}

func commentReactionJourney(t *testing.T, connected bool) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	base, chat := env.Daemon.BaseURL(), env.Sharkfin.URL()
	env.Sharkfin.AddCustomEmoji("cm_party", "party")

	signIn := func(id, name, kind string) reactor {
		r := reactor{name: name, token: env.Daemon.SignJWT(id, name, name, kind)}
		file := filepath.Join(t.TempDir(), "token")
		if err := os.WriteFile(file, []byte(r.token), 0o600); err != nil {
			t.Fatal(err)
		}
		if connected {
			r.env = []string{"FLOW_URL=" + gateway(t, base, chat) + "/forts/main/api/flow", "FLOW_TOKEN_FILE=" + file}
		} else {
			r.env = []string{"FLOW_URL=" + base, "FLOW_TOKEN_FILE=" + file, "SHARKFIN_URL=" + chat, "SHARKFIN_TOKEN_FILE=" + file}
		}
		return r
	}
	kaz := signIn("usr-kaz", "kaz", "user")
	agent := signIn("usr-wrk", "local-worker-1", "agent")

	// Two comments on one item with a notice each, and one without.
	lead := harness.NewClient(base, kaz.token)
	wi := submitToReview(t, lead, seedReviewGate(t, lead, "talk", nil), nil)
	comment := func(body string, notify bool) commentVM {
		t.Helper()
		var c commentVM
		if status, raw, err := lead.PostJSON("/v1/items/"+wi+"/comments", map[string]any{"body": body, "notify_sharkfin": notify}, &c); err != nil || status != http.StatusCreated {
			t.Fatalf("comment: %d %v %s", status, err, raw)
		}
		return c
	}
	first, second, quiet := comment("First", true), comment("Second", true), comment("Quiet", false)

	// The list names the message that each notice became.
	var list []commentVM
	if status, raw, err := lead.GetJSON("/v1/items/"+wi+"/comments", &list); err != nil || status != http.StatusOK || len(list) != 3 {
		t.Fatalf("comments: %d %v %s", status, err, raw)
	}
	message := map[string]int64{}
	for i, c := range []commentVM{first, second} {
		n := list[i].SharkfinNotice
		if n == nil || n.Channel != "show" || n.MessageID == 0 || n.MessageID != c.SharkfinNotice.MessageID {
			t.Fatalf("notice of comment %d = %+v, want %+v", i, n, c.SharkfinNotice)
		}
		posted := env.Sharkfin.Messages()
		if !slices.ContainsFunc(posted, func(m harness.SharkfinMessage) bool {
			return m.ID == n.MessageID && strings.Contains(m.Body, c.Body)
		}) {
			t.Fatalf("message %d is not the notice of %q", n.MessageID, c.Body)
		}
		message[c.ID] = n.MessageID
	}
	if message[first.ID] == message[second.ID] || list[2].SharkfinNotice != nil {
		t.Fatalf("messages = %v, quiet notice = %+v", message, list[2].SharkfinNotice)
	}

	inFlow := func(r reactor, args ...string) (string, error) {
		cmd := exec.Command(env.Daemon.Binary(), append([]string{"items", "react", wi}, args...)...)
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "FLOW_") && !strings.HasPrefix(kv, "SHARKFIN_") {
				cmd.Env = append(cmd.Env, kv)
			}
		}
		cmd.Dir = t.TempDir()
		cmd.Env = append(cmd.Env, r.env...)
		cmd.Env = append(cmd.Env, "XDG_CONFIG_HOME="+cmd.Dir, "XDG_STATE_HOME="+cmd.Dir)
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	inChat := func(r reactor, method, comment, reaction string) {
		t.Helper()
		resp, body := rawRequest(t, method, fmt.Sprintf("%s/api/v1/messages/%d/reactions/%s", chat, message[comment], reaction), r.token, "", nil, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s %s in Chat: %d %s", method, reaction, resp.StatusCode, body)
		}
	}
	// must runs a change in Flow; expect compares what Flow lists for a comment.
	must := func(r reactor, args ...string) {
		t.Helper()
		if out, err := inFlow(r, args...); err != nil {
			t.Fatalf("%s: react %v: %v\n%s", r.name, args, err, out)
		}
	}
	expect := func(r reactor, comment string, want ...string) {
		t.Helper()
		if len(want) == 0 {
			want = []string{"no reactions"}
		}
		if out, err := inFlow(r, comment, "--list"); err != nil || out != strings.Join(want, "\n") {
			t.Fatalf("%s sees %q, %v; want %q", r.name, out, err, want)
		}
	}

	// Either of them, from either side, on the comment they chose only.
	must(kaz, first.ID, "👍")
	inChat(agent, http.MethodPut, first.ID, url.PathEscape("👍"))
	must(agent, second.ID, "🎉")
	inChat(kaz, http.MethodPut, second.ID, "custom/cm_party")
	must(agent, second.ID, "--custom-emoji", "cm_party")
	for _, r := range []reactor{kaz, agent} {
		expect(r, first.ID, "👍 2 (kaz, local-worker-1)")
		expect(r, second.ID, "🎉 1 (local-worker-1)", ":party: 2 (kaz, local-worker-1) cm_party")
	}

	// A repeat after a lost reply changes nothing more.
	env.Sharkfin.LoseReactionReplies(1)
	if out, err := inFlow(kaz, first.ID, "🚀"); err == nil {
		t.Fatalf("a lost reply counts as done: %s", out)
	}
	must(kaz, first.ID, "🚀")
	must(kaz, first.ID, "🚀")
	expect(agent, first.ID, "👍 2 (kaz, local-worker-1)", "🚀 1 (kaz)")

	// Both sides remove too, and only their own.
	must(kaz, first.ID, "🚀", "--remove")
	must(kaz, first.ID, "🚀", "--remove")
	inChat(kaz, http.MethodDelete, first.ID, url.PathEscape("👍"))
	must(kaz, second.ID, "--custom-emoji", "cm_party", "--remove")
	expect(kaz, first.ID, "👍 1 (local-worker-1)")
	expect(kaz, second.ID, "🎉 1 (local-worker-1)", ":party: 1 (local-worker-1) cm_party")

	// Who loses the channel loses the reactions, and nobody else answers for them.
	env.Sharkfin.HideChannel("kaz", "show", true)
	for _, args := range [][]string{{first.ID, "--list"}, {first.ID, "👀"}, {first.ID, "👍", "--remove"}, {second.ID, "--custom-emoji", "cm_party"}} {
		out, err := inFlow(kaz, args...)
		if err == nil || !strings.Contains(out, "403") || strings.Contains(out, "local-worker-1") {
			t.Fatalf("react %v without the channel: %v\n%s", args, err, out)
		}
	}
	expect(agent, first.ID, "👍 1 (local-worker-1)")
	env.Sharkfin.HideChannel("kaz", "show", false)
	expect(kaz, first.ID, "👍 1 (local-worker-1)")

	// A comment without a notice, or a deleted one, has none, and Chat isn't asked.
	if status, raw, err := lead.Do(http.MethodDelete, "/v1/items/"+wi+"/comments/"+second.ID, nil, nil); err != nil || status != http.StatusOK {
		t.Fatalf("delete: %d %v %s", status, err, raw)
	}
	asked := len(env.Sharkfin.ReactionCallers())
	for _, c := range []string{quiet.ID, second.ID} {
		if out, err := inFlow(kaz, c, "👍"); err == nil || !strings.Contains(out, "no Sharkfin message") {
			t.Fatalf("react to %s: %v\n%s", c, err, out)
		}
	}
	callers := env.Sharkfin.ReactionCallers()
	if len(callers) != asked {
		t.Fatalf("Chat was asked about comments without a message: %v", callers[asked:])
	}

	// Flow never read or changed a reaction itself.
	for _, c := range callers {
		if c != "kaz" && c != "local-worker-1" {
			t.Fatalf("%q called for reactions: %v", c, callers)
		}
	}
}

// gateway serves Flow and Sharkfin of the Fort "main" at one address, as Scope does.
func gateway(t *testing.T, flow, sharkfin string) string {
	t.Helper()
	mux := http.NewServeMux()
	for name, target := range map[string]string{"flow": flow, "sharkfin": sharkfin} {
		u, err := url.Parse(target)
		if err != nil {
			t.Fatal(err)
		}
		prefix := "/forts/main/api/" + name
		mux.Handle(prefix+"/", http.StripPrefix(prefix, httputil.NewSingleHostReverseProxy(u)))
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}
