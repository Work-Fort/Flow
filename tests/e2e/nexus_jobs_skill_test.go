// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestNexusJobsSkill_FollowedLiterally runs the sh blocks of the
// flow-nexus-jobs skill as they are printed, with only the <placeholders>
// filled in, against a daemon with a fake Nexus.
func TestNexusJobsSkill_FollowedLiterally(t *testing.T) {
	nexus, nexusURL := newNexusJobsFake(t)
	dir := t.TempDir()
	write := func(name, content string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	env := harness.NewEnv(t, harness.WithEnvExtraArgs("--nexus-jobs-url", nexusURL,
		"--nexus-webhook-id", "wh_flow", "--nexus-webhook-secret-file", write("secret", nexusSecret)))
	t.Cleanup(func() { env.Cleanup(t) })
	jwt := env.Daemon.SignJWT("usr-dev", "dev", "Dev", "user")
	c := harness.NewClient(env.Daemon.BaseURL(), jwt)
	if status, body, err := c.PostJSON("/v1/projects", map[string]any{"name": "audio", "key": "audio", "channel_name": "#audio"}, nil); err != nil || status != http.StatusCreated {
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
	environ := []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "HOME=" + dir, "XDG_CONFIG_HOME=" + dir, "XDG_STATE_HOME=" + dir,
		"FLOW_URL=" + env.Daemon.BaseURL(), "FLOW_TOKEN_FILE=" + write("token", jwt)}
	itemID := ""
	sh := func(script string) (string, error) {
		script = strings.NewReplacer("<team-id>", "team-eng", "<project>", "audio", "<item-id>", itemID).Replace(script)
		cmd := exec.Command("sh", "-e", "-c", script)
		cmd.Dir, cmd.Env = dir, environ
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Logf("%s\n%s%s", script, out, stderr.String())
		}
		return string(out), err
	}

	skill, err := sh("flow skills show flow-nexus-jobs")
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
	if len(blocks) != 9 {
		t.Fatalf("the skill has %d sh blocks, want 9: extend this test with the new ones", len(blocks))
	}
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
	const (
		getTemplate = iota
		createTemplate
		createInstance
		updateInstance
		createItem
		getItem
		retry
		syncItem
		fixFields
	)

	// Set up: the template is not there yet, then it is.
	if _, err := sh(blocks[getTemplate]); err == nil {
		t.Fatal("the template exists before it was created")
	}
	run(createTemplate, "flow templates create")
	run(getTemplate, "flow templates get")
	run(createInstance, "cat > configs.json")
	run(updateInstance, "flow instances update")

	item := func() (step string, fields map[string]any) {
		t.Helper()
		var w struct {
			Step   string         `json:"current_step_id"`
			Fields map[string]any `json:"fields"`
		}
		if err := json.Unmarshal([]byte(run(getItem, "flow items get")), &w); err != nil {
			t.Fatal(err)
		}
		return w.Step, w.Fields
	}
	newItem := func(script string) {
		t.Helper()
		out, err := sh(script)
		m := regexp.MustCompile(`created (wi_\S+)`).FindStringSubmatch(out)
		if err != nil || m == nil {
			t.Fatalf("create item: %q %v", out, err)
		}
		itemID = m[1]
	}
	waitFor := func(what, step, state string) map[string]any {
		t.Helper()
		var last map[string]any
		eventually(t, what, func() bool {
			s, f := item()
			last = f
			return s == step && f["nexus_job_state"] == state
		})
		return last
	}
	job := func(n string) string { return "flow-" + itemID + "-" + n }
	submitted := func(id string) (doc map[string]any) {
		nexus.with(func() {
			for _, d := range nexus.submitted {
				if d["id"] == id {
					doc = d
				}
			}
		})
		return doc
	}
	events := 0
	finish := func(id, state string) {
		t.Helper()
		events++
		nexus.with(func() { nexus.states[id] = state })
		data := map[string]any{"job_id": id, "state": state}
		if state == "failed" {
			data["error"], data["error_detail"] = "step_failed", "02-render exited 2"
		}
		if status := deliverNexusEvent(t, env.Daemon.BaseURL(), nexusSecret, "msg_flow_00000000000"+string(rune('0'+events)), "job.finished", data); status != http.StatusNoContent {
			t.Fatalf("finished event: %d", status)
		}
	}
	result := func(id string) (found *harness.SharkfinMessage) {
		for _, m := range env.Sharkfin.Messages() {
			if strings.Contains(m.Body, "Nexus job "+id) && !strings.Contains(m.Body, "Artifacts of") {
				found = &m
			}
		}
		return found
	}

	// Create an item: the rule starts the job, with everything filled in.
	createBlock := blocks[createItem]
	newItem(createBlock)
	waitFor("the job", "stp_nb_building", "pending")
	doc := submitted(job("1"))
	build, _ := doc["build"].(map[string]any)
	params, _ := build["params"].(map[string]any)
	if doc["owner"] != "audio-team" || doc["notes"] != "Voice takes of scripts/intro.md ("+itemID+")" ||
		build["profile"] != "voice-takes" || build["repo"] != "audio" || build["ref"] != "main" || build["timeout_min"] != float64(60) ||
		params["script"] != "scripts/intro.md" || params["takes"] != "3" {
		t.Fatalf("job = %v", doc)
	}

	// The job fails; retry runs a new one, which is done.
	finish(job("1"), "failed")
	if f := waitFor("the failed job", "stp_nb_failed", "failed"); f["nexus_job_error"] != "step_failed: 02-render exited 2" {
		t.Fatalf("fields = %v", f)
	}
	if m := result(job("1")); m == nil || m.Channel != "audio" || !slices.Equal(m.Mentions, []string{"sam"}) || !strings.Contains(m.Body, "failed") {
		t.Fatalf("failure message = %+v", m)
	}
	run(retry, "flow items update")
	waitFor("the retried job", "stp_nb_building", "pending")
	params, _ = submitted(job("2"))["build"].(map[string]any)["params"].(map[string]any)
	if params["takes"] != "2" {
		t.Fatalf("retried params = %v", params)
	}
	nexus.addArtifact(job("2"), "takes/intro-1.wav", []byte("RIFF\x00\x00\x00\x00WAVEfmt "))
	finish(job("2"), "done")
	f := waitFor("the finished job", "stp_nb_done", "done")
	if arts, _ := f["nexus_artifacts"].([]any); f["nexus_job_id"] != job("2") || len(arts) != 1 {
		t.Fatalf("fields = %v", f)
	}
	if m := result(job("2")); m == nil || !slices.Equal(m.Mentions, []string{"sam"}) {
		t.Fatalf("result message = %+v", m)
	}
	if ups := env.Sharkfin.Uploads(); len(ups) != 1 || ups[0].Channel != "audio" || ups[0].Filename != "intro-1.wav" {
		t.Fatalf("uploads = %+v", ups)
	}

	// Nexus refuses the submit: one message, and sync submits the same job.
	messages := len(env.Sharkfin.Messages())
	nexus.with(func() { nexus.refuse = []int{http.StatusServiceUnavailable} })
	newItem(createBlock)
	if f := waitFor("the refused submit", "stp_nb_building", "submit_failed"); f["nexus_job_id"] != job("1") {
		t.Fatalf("fields = %v", f)
	}
	eventually(t, "last_hook_error", func() bool { _, f := item(); return f["last_hook_error"] != nil })
	notice := func() (found *harness.SharkfinMessage) {
		for _, m := range env.Sharkfin.Messages() {
			if strings.Contains(m.Body, "Nexus job "+job("1")+" for "+itemID) && strings.Contains(m.Body, "was not submitted") {
				found = &m
			}
		}
		return found
	}
	eventually(t, "the submit-failure message", func() bool { return notice() != nil })
	if m := notice(); m.Channel != "audio" || !slices.Equal(m.Mentions, []string{"sam"}) || !strings.Contains(m.Body, "flow items sync "+itemID) {
		t.Fatalf("submit-failure message = %+v", m)
	}
	run(syncItem, "flow items sync")
	if step, f := item(); step != "stp_nb_building" || f["nexus_job_state"] != "pending" || f["nexus_job_id"] != job("1") || f["last_hook_error"] != nil {
		t.Fatalf("after sync: %s %v", step, f)
	}

	// Sync also finishes a job whose end Flow never heard of.
	nexus.with(func() { nexus.states[job("1")] = "done" })
	run(syncItem, "flow items sync")
	waitFor("the synced job", "stp_nb_done", "done")
	if got := len(env.Sharkfin.Messages()); got != messages+2 {
		t.Fatalf("messages = %d, want the submit-failure message and the result after %d", got, messages)
	}

	// Fields that are missing or not strings are refused; sync does not help,
	// the way through failed does.
	for _, bad := range []string{"", `"script": 3, `} {
		newItem(strings.Replace(createBlock, `"script": "scripts/intro.md", `, bad, 1))
		waitFor("the job that cannot be built", "stp_nb_building", "submit_failed")
		eventually(t, "the missing field", func() bool {
			_, f := item()
			e, _ := f["last_hook_error"].(string)
			return strings.Contains(e, `the item has no string field "script"`)
		})
	}
	run(syncItem, "flow items sync")
	waitFor("the job that still cannot be built", "stp_nb_building", "submit_failed")
	run(fixFields, "flow items transition")
	if f := waitFor("the corrected job", "stp_nb_building", "pending"); f["nexus_job_id"] != job("2") || f["last_hook_error"] != nil {
		t.Fatalf("fields = %v", f)
	}
}
