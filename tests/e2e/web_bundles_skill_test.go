// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// webBundlesFake is a hand-rolled fake of Combine's web bundle API: builds per
// app and one release pointer per app and channel. Other paths go to the event
// feed of the repository they name.
type webBundlesFake struct {
	mu     sync.Mutex
	builds map[string][]map[string]any // by project/app
	live   map[string][]map[string]any // promotions by project/app/channel, the last one is live
	down   bool                        // promotions answer 503
}

func newWebBundlesFake(t *testing.T, feeds map[string]*harness.FakeCombine) (*webBundlesFake, string) {
	t.Helper()
	f := &webBundlesFake{builds: map[string][]map[string]any{}, live: map[string][]map[string]any{}}
	answer := func(w http.ResponseWriter, status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	mux := http.NewServeMux()
	for repo, feed := range feeds {
		base, stop := feed.Start()
		t.Cleanup(stop)
		u, err := url.Parse(base)
		if err != nil {
			t.Fatal(err)
		}
		mux.Handle("/api/v1/repos/"+repo+"/", httputil.NewSingleHostReverseProxy(u))
	}
	mux.HandleFunc("GET /api/v1/bundles/builds/{project}/{app}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		builds := f.builds[r.PathValue("project")+"/"+r.PathValue("app")]
		if len(builds) == 0 {
			answer(w, http.StatusNotFound, map[string]any{"code": "not_found", "message": "no builds"})
			return
		}
		list := []any{}
		for _, b := range builds {
			list = append(list, map[string]any{"receipt": b})
		}
		answer(w, http.StatusOK, map[string]any{"builds": list})
	})
	mux.HandleFunc("GET /api/v1/bundles/promotions/{project}/{app}/{channel}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		done := f.live[r.PathValue("project")+"/"+r.PathValue("app")+"/"+r.PathValue("channel")]
		if len(done) == 0 {
			answer(w, http.StatusNotFound, map[string]any{"code": "not_promoted", "message": "never promoted"})
			return
		}
		answer(w, http.StatusOK, done[len(done)-1])
	})
	mux.HandleFunc("POST /api/v1/bundles/promotions", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Target map[string]any `json:"target"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			answer(w, http.StatusBadRequest, map[string]any{"code": "invalid", "message": err.Error()})
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()

		if f.down {
			answer(w, http.StatusServiceUnavailable, map[string]any{"message": "try later"})
			return
		}
		key := fmt.Sprintf("%v/%v/%v", req.Target["project_id"], req.Target["app_id"], req.Target["channel"])
		if req.Target["expected_prior_revision"] != strconv.Itoa(len(f.live[key])) {
			answer(w, http.StatusConflict, map[string]any{"code": "stale_revision", "message": "the channel moved on"})
			return
		}
		p := maps.Clone(req.Target)
		delete(p, "expected_prior_revision")
		p["revision"] = strconv.Itoa(len(f.live[key]) + 1)
		f.live[key] = append(f.live[key], p)
		answer(w, http.StatusOK, map[string]any{"promotion": p})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return f, srv.URL
}

// current returns how often the app was released on the channel live, and the
// commit and digest that are live.
func (f *webBundlesFake) current(app string) (revision int, sha, digest string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	done := f.live["prj_web/"+app+"/live"]
	if len(done) == 0 {
		return 0, "", ""
	}
	last := done[len(done)-1]
	return len(done), last["source_sha"].(string), last["digest"].(string)
}

// TestWebBundlesSkill_FollowedLiterally runs the sh blocks of the
// flow-web-bundles skill as they are printed, with only the <placeholders>
// filled in, against a daemon with a fake Nexus and a fake Combine: a build
// from a merged pull request and by hand, the approval, the release, a stale
// approval and a rollback. A second app with another build profile then goes
// through the same template.
func TestWebBundlesSkill_FollowedLiterally(t *testing.T) {
	nexus, nexusURL := newNexusJobsFake(t)
	feed := &harness.FakeCombine{Repo: "docs-site"}
	merged := func(number int, target, sha string) map[string]any {
		return map[string]any{"type": "pull_request", "action": "merged", "number": number, "title": "Change", "author_association": "MEMBER",
			"branch": "fix", "target_branch": target, "commit_sha": sha, "url": fmt.Sprintf("https://github.com/acme/docs-site/pull/%d", number)}
	}
	feed.Append(merged(1, "main", strings.Repeat("0", 40))) // history: releases nothing
	combine, combineURL := newWebBundlesFake(t, map[string]*harness.FakeCombine{"docs-site": feed, "status-board": {Repo: "status-board"}})

	dir := t.TempDir()
	write := func(name, content string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	env := harness.NewEnv(t, harness.WithEnvExtraArgs("--combine-url", combineURL, "--github-events-interval", "50ms",
		"--nexus-jobs-url", nexusURL, "--nexus-webhook-id", "wh_flow", "--nexus-webhook-secret-file", write("secret", nexusSecret)))
	t.Cleanup(func() { env.Cleanup(t) })
	dev := env.Daemon.SignJWT("usr-dev", "dev", "Dev", "user")
	c := harness.NewClient(env.Daemon.BaseURL(), dev)
	if status, body, err := c.PostJSON("/v1/projects", map[string]any{"name": "web", "key": "web", "channel_name": "#web"}, nil); err != nil || status != http.StatusCreated {
		t.Fatalf("create project: %d %s %v", status, body, err)
	}

	// A shell with the flow executable and nothing else of Flow.
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(env.Daemon.Binary(), filepath.Join(bin, "flow")); err != nil {
		t.Fatal(err)
	}
	devToken := write("dev-token", dev)
	approverToken := write("approver-token", env.JWKS.SignJWTWithGroups("usr-lead", "lead", "Lead", []string{"web-approvers"}))
	token := devToken
	fill := map[string]string{"<team-id>": "team-eng", "<project>": "web", "<combine-project-id>": "prj_web", "<approver-role>": "web-approvers"}
	sh := func(script string) (string, error) {
		for k, v := range fill {
			script = strings.ReplaceAll(script, k, v)
		}
		cmd := exec.Command("sh", "-e", "-c", script)
		cmd.Dir = dir
		cmd.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "HOME=" + dir, "XDG_CONFIG_HOME=" + dir, "XDG_STATE_HOME=" + dir,
			"FLOW_URL=" + env.Daemon.BaseURL(), "FLOW_TOKEN_FILE=" + token}
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Logf("%s\n%s%s", script, out, stderr.String())
			err = fmt.Errorf("%w: %s", err, stderr.String())
		}
		return string(out), err
	}

	skill, err := sh("flow skills show flow-web-bundles")
	if err != nil {
		t.Fatal(err)
	}
	var blocks []string
	for _, m := range regexp.MustCompile("(?ms)^( *)```sh\n(.*?)^ *```$").FindAllStringSubmatch(skill, -1) {
		lines := strings.Split(m[2], "\n")
		for i := range lines {
			lines[i] = strings.TrimPrefix(lines[i], m[1])
		}
		blocks = append(blocks, strings.Join(lines, "\n"))
	}
	if len(blocks) != 13 {
		t.Fatalf("the skill has %d sh blocks, want 13: extend this test with the new ones", len(blocks))
	}
	const (
		getTemplate = iota
		createTemplate
		createInstance
		createItem
		start
		showGate
		approve
		reject
		getItem
		rollBack
		retry
		built
		finish
	)
	run := func(i int, wantStart string) string {
		t.Helper()
		if !strings.HasPrefix(blocks[i], wantStart) {
			t.Fatalf("block %d starts %.60q, want %q", i, blocks[i], wantStart)
		}
		out, err := sh(blocks[i])
		if err != nil {
			t.Fatalf("block %d: %v", i, err)
		}
		return out
	}

	type workItem struct {
		ID     string         `json:"id"`
		Title  string         `json:"title"`
		Step   string         `json:"current_step_id"`
		Fields map[string]any `json:"fields"`
	}
	read := func(id string) (w workItem) {
		t.Helper()
		fill["<item-id>"] = id
		if err := json.Unmarshal([]byte(run(getItem, "flow items get")), &w); err != nil {
			t.Fatal(err)
		}
		w.Step = strings.TrimPrefix(w.Step, "stp_wb_")
		return w
	}
	waitStep := func(id, step string) workItem {
		t.Helper()
		eventually(t, id+" at "+step, func() bool { return read(id).Step == step })
		return read(id)
	}
	list := func(instance string) (items []workItem) {
		t.Helper()
		if status, body, err := c.GetJSON("/v1/instances/"+instance+"/items", &items); err != nil || status != http.StatusOK {
			t.Fatalf("list items: %d %s %v", status, body, err)
		}
		return items
	}
	create := func(block int, sha string) string {
		t.Helper()
		fill["<commit-sha>"] = sha
		m := regexp.MustCompile(`created (wi_\S+)`).FindStringSubmatch(run(block, "flow items create"))
		if m == nil {
			t.Fatal("no item was created")
		}
		return m[1]
	}
	startBuild := func(id string) {
		t.Helper()
		fill["<item-id>"] = id
		run(start, "flow items transition")
	}
	job := func(id string, n int) string { return fmt.Sprintf("flow-%s-%d", id, n) }
	jobs := func(id string) (docs []map[string]any) {
		nexus.with(func() {
			for _, d := range nexus.submitted {
				if strings.HasPrefix(d["id"].(string), "flow-"+id+"-") {
					docs = append(docs, d)
				}
			}
		})
		return docs
	}
	events := 0
	deliver := func(typ string, data map[string]any) {
		t.Helper()
		events++
		if status := deliverNexusEvent(t, env.Daemon.BaseURL(), nexusSecret, fmt.Sprintf("msg_flow_%012d", events), typ, data); status != http.StatusNoContent {
			t.Fatalf("%s: %d", typ, status)
		}
	}
	digestOf := func(sha string) string { return strings.Repeat(sha[:1], 63) + "d" }
	// finishJob ends the item's newest job as Nexus does: the job collected its
	// files and uploaded them. Combine lists the build only if stored is set.
	finishJob := func(id, app, sha string, stored bool) {
		t.Helper()
		eventually(t, "the job of "+id, func() bool { return read(id).Fields["nexus_job_state"] == "pending" })
		name := job(id, len(jobs(id)))
		file := nexus.addArtifact(name, "index.html", []byte("<!doctype html>"))
		if stored {
			combine.store(app, sha, digestOf(sha), name)
		}
		nexus.with(func() { nexus.states[name] = "done" })
		deliver("job.artifacts_ready", map[string]any{"job_id": name, "state": "collecting", "commit": sha, "artifacts": []any{protoJSONArtifact(file)}})
		deliver("job.finished", map[string]any{"job_id": name, "state": "done",
			"sink_receipt": map[string]any{"type": "web-bundle", "ref": "prj_web/" + app + "@" + sha, "digest": digestOf(sha)}})
	}
	// gate reads what an approval of the item releases; approveItem approves
	// what gate read last.
	gate := func(id string) string {
		t.Helper()
		fill["<item-id>"] = id
		out := run(showGate, "flow items gate")
		m := regexp.MustCompile(`SUBJECT DIGEST\s+([0-9a-f]{64})`).FindStringSubmatch(out)
		if m == nil {
			t.Fatalf("no subject digest: %s", out)
		}
		fill["<subject-digest>"] = m[1]
		return strings.Join(strings.Fields(out), " ")
	}
	approveItem := func(id, as string) error {
		t.Helper()
		if !strings.HasPrefix(blocks[approve], "flow approve") {
			t.Fatalf("approve block: %s", blocks[approve])
		}
		fill["<item-id>"], token = id, as
		defer func() { token = devToken }()
		_, err := sh(blocks[approve])
		return err
	}
	wantLive := func(app string, revision int, sha string) {
		t.Helper()
		if r, s, d := combine.current(app); r != revision || s != sha || (revision > 0 && d != digestOf(sha)) {
			t.Fatalf("%s: revision %d is live, commit %q, digest %q; want %d, %q", app, r, s, d, revision, sha)
		}
	}
	shaA, shaB, shaC, shaD := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("e", 40)

	// Set up.
	if _, err := sh(blocks[getTemplate]); err == nil {
		t.Fatal("the template exists before it was created")
	}
	run(createTemplate, "flow templates create")
	run(getTemplate, "flow templates get")
	run(createInstance, "cat > configs.json")
	eventually(t, "the first read of the feed", feed.CaughtUp)

	// A merged pull request creates an item for the merge commit, which waits
	// until somebody starts its build. An issue becomes an item that builds nothing. A merge into another branch, or one
	// whose branch Combine did not report, creates no item.
	feed.Append(map[string]any{"type": "issue", "action": "opened", "number": 7, "title": "Typo", "author_association": "MEMBER"})
	feed.Append(merged(5, "release/1", strings.Repeat("5", 40)))
	unreported := merged(6, "", strings.Repeat("6", 40))
	delete(unreported, "target_branch")
	feed.Append(unreported)
	feed.Append(merged(8, "main", shaA))
	var first, issue string
	eventually(t, "the items of the feed", func() bool {
		for _, w := range list("docs-site-releases") {
			if w.Title == "Release docs-site from pull request 8" {
				first = w.ID
			} else {
				issue = w.ID
			}
		}
		return first != "" && issue != ""
	})
	if w := read(first); w.Step != "queued" || len(jobs(first)) != 0 {
		t.Fatalf("the item of the merge = %+v", w)
	}
	startBuild(first)
	waitStep(first, "building")
	eventually(t, "the first job", func() bool { return len(jobs(first)) == 1 })
	doc := jobs(first)[0]
	build, _ := doc["build"].(map[string]any)
	sink, _ := doc["output_sink"].(map[string]any)
	if doc["owner"] != "user:usr-dev" || build["profile"] != "static-site" || build["repo"] != "docs-site" || build["ref"] != shaA ||
		sink["type"] != "web-bundle" || sink["target"] != "prj_web/docs-site" || !slices.Equal(sink["output_names"].([]any), []any{"site"}) {
		t.Fatalf("job = %v", doc)
	}

	// The build waits for approval, its files are nowhere in Flow or chat, and
	// only the approver role releases it.
	finishJob(first, "docs-site", shaA, true)
	waitStep(first, "approval")
	var attached struct {
		Attachments []any `json:"attachments"`
	}
	if status, body, err := c.GetJSON("/v1/items/"+first+"/attachments", &attached); err != nil || (status == http.StatusOK && len(attached.Attachments) != 0) {
		t.Fatalf("attachments of the item: %d %s %v", status, body, err)
	}
	if ups := env.Sharkfin.Uploads(); len(ups) != 0 {
		t.Fatalf("bundle files in chat: %+v", ups)
	}
	for _, m := range env.Sharkfin.Messages() {
		if len(m.AttachmentIDs) != 0 {
			t.Fatalf("message with files: %+v", m)
		}
	}
	if g := gate(first); !strings.Contains(g, "REF "+shaA) || !strings.Contains(g, "prj_web / docs-site") ||
		!strings.Contains(g, digestOf(shaA)) || !strings.Contains(g, "REPLACES REVISION 0") {
		t.Fatalf("gate = %s", g)
	}
	if err := approveItem(first, devToken); err == nil {
		t.Fatal("a caller without the approver role released the build")
	}
	wantLive("docs-site", 0, "")
	if err := approveItem(first, approverToken); err != nil {
		t.Fatal(err)
	}
	waitStep(first, "live")
	wantLive("docs-site", 1, shaA)
	if items := list("docs-site-releases"); len(items) != 2 {
		t.Fatalf("items = %+v, want only those of pull request 8 and the issue", items)
	}
	if w := read(issue); w.Step != "queued" || len(jobs(issue)) != 0 {
		t.Fatalf("the issue's item = %+v", w)
	}

	// Two builds by hand wait; the second is released first. The approval of
	// the other one is then stale: nothing goes live until it is given again.
	second, third := create(createItem, shaB), create(createItem, shaC)
	startBuild(second)
	startBuild(third)
	finishJob(second, "docs-site", shaB, true)
	finishJob(third, "docs-site", shaC, true)
	waitStep(second, "approval")
	waitStep(third, "approval")
	gate(second)
	stale := fill["<subject-digest>"]
	gate(third)
	if err := approveItem(third, approverToken); err != nil {
		t.Fatal(err)
	}
	waitStep(third, "live")
	wantLive("docs-site", 2, shaC)
	fill["<subject-digest>"] = stale
	if err := approveItem(second, approverToken); err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("stale approval: %v", err)
	}
	wantLive("docs-site", 2, shaC)
	if w := read(second); w.Step != "approval" {
		t.Fatalf("after a stale approval the item is at %s", w.Step)
	}
	if g := gate(second); !strings.Contains(g, "REPLACES REVISION 2") || fill["<subject-digest>"] == stale {
		t.Fatalf("gate after a stale approval = %s", g)
	}

	// Combine is down: the item stays, and the same approval works later.
	combine.set(func() { combine.down = true })
	if err := approveItem(second, approverToken); err == nil || !strings.Contains(err.Error(), "502") {
		t.Fatalf("approval while Combine is down: %v", err)
	}
	if w := read(second); w.Step != "approval" || w.Fields["last_hook_error"] == nil {
		t.Fatalf("item while Combine is down = %+v", w)
	}
	combine.set(func() { combine.down = false })
	if err := approveItem(second, approverToken); err != nil {
		t.Fatal(err)
	}
	waitStep(second, "live")
	wantLive("docs-site", 3, shaB)

	// Roll back to the first release, as its item names it: no job runs.
	old := read(first).Fields
	if old["nexus_sink_receipt"] != nil {
		t.Fatalf("the item shows the job's receipt: %v", old)
	}
	fill["<bundle-digest>"] = digestOf(shaA)
	rollback := create(rollBack, old["source_sha"].(string))
	waitStep(rollback, "approval")
	if g := gate(rollback); !strings.Contains(g, "REF "+shaA) || !strings.Contains(g, "REPLACES REVISION 3") {
		t.Fatalf("gate of the rollback = %s", g)
	}
	if err := approveItem(rollback, approverToken); err != nil {
		t.Fatal(err)
	}
	waitStep(rollback, "live")
	wantLive("docs-site", 4, shaA)
	if n := len(jobs(rollback)); n != 0 {
		t.Fatalf("the rollback ran %d jobs", n)
	}
	// A digest Combine does not have never gets to the approval.
	fill["<bundle-digest>"] = strings.Repeat("f", 64)
	unknown := create(rollBack, shaA)
	// Neither does a build of a branch or a short SHA start.
	branch, short := create(createItem, "main"), create(createItem, shaA[:12])
	failedRuns := func() (n int) {
		var runs []struct {
			Status string `json:"status"`
		}
		if status, body, err := c.GetJSON("/v1/instances/docs-site-releases/rule-runs", &runs); err != nil || status != http.StatusOK {
			t.Fatalf("rule runs: %d %s %v", status, body, err)
		}
		for _, r := range runs {
			if r.Status == "failed" {
				n++
			}
		}
		return n
	}
	for _, id := range []string{branch, short} {
		fill["<item-id>"] = id
		if _, err := sh(blocks[start]); err == nil {
			t.Fatalf("the build of %s started", id)
		}
	}
	eventually(t, "the refused rollback", func() bool { return failedRuns() == 1 })
	for _, id := range []string{unknown, branch, short} {
		if w := read(id); w.Step != "queued" || len(jobs(id)) != 0 {
			t.Fatalf("refused item = %+v, %d jobs", w, len(jobs(id)))
		}
	}

	// A failed build is built again; a build Combine does not list yet waits at
	// building; a rejected one goes to failed.
	fourth := create(createItem, shaD)
	startBuild(fourth)
	waitStep(fourth, "building")
	eventually(t, "the job", func() bool { return len(jobs(fourth)) == 1 })
	nexus.with(func() { nexus.states[job(fourth, 1)] = "failed" })
	deliver("job.finished", map[string]any{"job_id": job(fourth, 1), "state": "failed", "error": "step_failed"})
	if w := waitStep(fourth, "failed"); w.Fields["nexus_job_error"] != nil {
		t.Fatalf("failed item = %+v", w)
	}
	run(retry, "flow items transition")
	waitStep(fourth, "building")
	eventually(t, "the second job", func() bool { return len(jobs(fourth)) == 2 })
	finishJob(fourth, "docs-site", shaD, false)
	eventually(t, "the refused gate", func() bool {
		e, _ := read(fourth).Fields["last_hook_error"].(string)
		return strings.Contains(e, "Combine has no build")
	})
	if w := read(fourth); w.Step != "building" {
		t.Fatalf("an unlisted build is at %s", w.Step)
	}
	combine.store("docs-site", shaD, digestOf(shaD), job(fourth, 2))
	run(built, "flow items transition")
	waitStep(fourth, "approval")
	token = approverToken
	run(reject, "flow reject")
	token = devToken
	waitStep(fourth, "failed")
	wantLive("docs-site", 4, shaA)

	// A second app: another repository, profile and output, and no rule that
	// finishes the item, so it is seen at promoting.
	other := strings.NewReplacer("docs-site", "status-board", "static-site", "bundler", `["site"]`, `["dist"]`,
		`"step == 'promoting'"`, `"false"`)
	for i := range blocks {
		blocks[i] = other.Replace(blocks[i])
	}
	run(createInstance, "cat > configs.json")
	board := create(createItem, shaB)
	startBuild(board)
	waitStep(board, "building")
	eventually(t, "the job of the second app", func() bool { return len(jobs(board)) == 1 })
	doc = jobs(board)[0]
	build, _ = doc["build"].(map[string]any)
	sink, _ = doc["output_sink"].(map[string]any)
	if build["profile"] != "bundler" || build["repo"] != "status-board" || sink["target"] != "prj_web/status-board" || !slices.Equal(sink["output_names"].([]any), []any{"dist"}) {
		t.Fatalf("job of the second app = %v", doc)
	}
	finishJob(board, "status-board", shaB, true)
	waitStep(board, "approval")
	if g := gate(board); !strings.Contains(g, "prj_web / status-board") || !strings.Contains(g, "REPLACES REVISION 0") {
		t.Fatalf("gate of the second app = %s", g)
	}
	if err := approveItem(board, approverToken); err != nil {
		t.Fatal(err)
	}
	waitStep(board, "promoting")
	wantLive("status-board", 1, shaB)
	run(finish, "flow items transition")
	waitStep(board, "live")
	wantLive("docs-site", 4, shaA)
	if ups := env.Sharkfin.Uploads(); len(ups) != 0 {
		t.Fatalf("bundle files in chat: %+v", ups)
	}
}

// store records a build that Nexus uploaded.
func (f *webBundlesFake) store(app, sha, digest, job string) {
	f.set(func() {
		f.builds["prj_web/"+app] = append(f.builds["prj_web/"+app],
			map[string]any{"project_id": "prj_web", "app_id": app, "source_sha": sha, "digest": digest, "job_id": job})
	})
}

func (f *webBundlesFake) set(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}
