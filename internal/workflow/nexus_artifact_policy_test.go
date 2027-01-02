// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/media"
)

// zipBytes is a small zip archive, which is also what an APK looks like to
// a content sniffer.
func zipBytes(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("AndroidManifest.xml")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("<manifest/>"))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

var elfBytes = append([]byte{0x7f, 'E', 'L', 'F', 2, 1, 1, 0}, make([]byte, 64)...)

// policyHook is buildHook with an "artifacts" policy (raw JSON, "" for none).
func policyHook(artifacts string) string {
	if artifacts == "" {
		return buildHook
	}
	return `{"job":{"build":{"profile":"go","repo":"app","ref":"{{field.combine_branch}}"}},
	"on_success":"build_ok","on_failure":"build_failed","artifacts":` + artifacts + `}`
}

// setInstanceNexus replaces the fixture instance's nexus integration config.
func (f *nexusFixture) setInstanceNexus(t *testing.T, cfg string) {
	t.Helper()
	ctx := context.Background()
	inst, err := f.store.GetInstance(ctx, f.inst)
	if err != nil {
		t.Fatal(err)
	}
	for i := range inst.IntegrationConfigs {
		if inst.IntegrationConfigs[i].AdapterType == "nexus" {
			inst.IntegrationConfigs[i].Config = json.RawMessage(cfg)
		}
	}
	if err := f.store.UpdateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
}

type artifactRun struct {
	notice   domain.ChatNotice
	attached []string // base names uploaded
	opened   []string
	types    map[string]string
}

// runArtifacts submits the job, makes its artifacts ready and returns what
// was posted.
func (f *nexusFixture) runArtifacts(t *testing.T, files map[string][]byte) artifactRun {
	t.Helper()
	f.move(t, "trn_start")
	const job = "flow-wi_abc123-1"
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	slices.Sort(names)
	var arts []domain.NexusArtifact
	for _, n := range names {
		arts = append(arts, f.nexus.artifact(job, n, files[n]))
	}
	f.event(t, NexusEventArtifactsReady, job, "collecting", NexusEventData{Artifacts: arts})
	notices := f.chat.all()
	if len(notices) != 1 {
		t.Fatalf("notices = %+v", notices)
	}
	run := artifactRun{notice: notices[0], types: f.chat.types}
	for _, id := range notices[0].AttachmentIDs {
		_, base, _ := strings.Cut(strings.TrimPrefix(id, "att_"), "_")
		run.attached = append(run.attached, base)
	}
	slices.Sort(run.attached)
	f.nexus.mu.Lock()
	run.opened = slices.Clone(f.nexus.opened)
	f.nexus.mu.Unlock()
	slices.Sort(run.opened)
	return run
}

func mixedArtifacts(t *testing.T) map[string][]byte {
	return map[string][]byte{
		"out/report.txt":      []byte("all tests passed\n"),
		"out/shot.png":        append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 16)...),
		"out/result.json":     []byte(`{"ok":true}`),
		"out/doc.pdf":         []byte("%PDF-1.4\n%\xe2\xe3\n"),
		"bin/tool":            elfBytes,
		"dist/app-debug.apk":  zipBytes(t),
		"other/app-extra.apk": zipBytes(t),
	}
}

// TestNexusArtifacts_NoPolicy: without a policy, nobody chose to publish the
// artifacts, so none is copied or named.
func TestNexusArtifacts_NoPolicy(t *testing.T) {
	const job = "flow-wi_abc123-1"
	f := newNexusFixture(t, policyHook(""))
	withTestMedia(t, f.svc, 1<<20)
	f.move(t, "trn_start")
	f.event(t, NexusEventArtifactsReady, job, "collecting", NexusEventData{Artifacts: []domain.NexusArtifact{f.nexus.artifact(job, "report.txt", []byte("ok"))}})
	atts, err := f.store.ListWorkItemAttachments(context.Background(), f.item.ID)
	if err != nil || len(atts) != 0 || len(f.chat.all()) != 0 || len(f.nexus.opened) != 0 || !f.job(t, job).ArtifactsPosted {
		t.Fatalf("attachments %v, notices %v, opened %v, %v", atts, f.chat.all(), f.nexus.opened, err)
	}
}

func TestNexusArtifacts_Defaults(t *testing.T) {
	f := newNexusFixture(t, policyHook(`{"include_defaults":true}`))
	run := f.runArtifacts(t, mixedArtifacts(t))
	want := []string{"doc.pdf", "report.txt", "result.json", "shot.png"}
	if !slices.Equal(run.attached, want) {
		t.Fatalf("attached = %v, want %v", run.attached, want)
	}
	if strings.Contains(run.notice.Content, "app-debug.apk") || !strings.Contains(run.notice.Content, "3 not attached") {
		t.Fatalf("notice = %s", run.notice.Content)
	}
}

func TestNexusArtifacts_GlobOptIn(t *testing.T) {
	for _, glob := range []string{`"*.apk"`, `"dist/*.apk"`} {
		t.Run(glob, func(t *testing.T) {
			f := newNexusFixture(t, policyHook(`{"attach":[`+glob+`]}`))
			run := f.runArtifacts(t, mixedArtifacts(t))
			want := []string{"app-debug.apk"}
			if glob == `"*.apk"` {
				want = []string{"app-debug.apk", "app-extra.apk"}
			}
			if !slices.Equal(run.attached, want) {
				t.Fatalf("attached = %v, want %v", run.attached, want)
			}
			// Only the matching artifacts are downloaded.
			var wantOpened []string
			for _, n := range []string{"dist/app-debug.apk", "other/app-extra.apk"} {
				if slices.Contains(want, n[strings.LastIndex(n, "/")+1:]) {
					wantOpened = append(wantOpened, n)
				}
			}
			if !slices.Equal(run.opened, wantOpened) {
				t.Fatalf("opened = %v, want %v", run.opened, wantOpened)
			}
			if got := run.types["app-debug.apk"]; got != "application/vnd.android.package-archive" {
				t.Fatalf("apk content type = %q", got)
			}
			if strings.Contains(run.notice.Content, "report.txt") || !strings.Contains(run.notice.Content, " not attached") {
				t.Fatalf("notice = %s", run.notice.Content)
			}
		})
	}
}

func TestNexusArtifacts_GlobWithDefaults(t *testing.T) {
	f := newNexusFixture(t, policyHook(`{"attach":["*.apk"],"include_defaults":true}`))
	run := f.runArtifacts(t, mixedArtifacts(t))
	want := []string{"app-debug.apk", "app-extra.apk", "doc.pdf", "report.txt", "result.json", "shot.png"}
	if !slices.Equal(run.attached, want) {
		t.Fatalf("attached = %v, want %v", run.attached, want)
	}
}

func TestNexusArtifacts_AllowTypes(t *testing.T) {
	cases := map[string][]string{
		`["application/vnd.android.package-archive"]`: {"app-debug.apk", "app-extra.apk"},
		`["APPLICATION/*"]`:                           {"app-debug.apk", "app-extra.apk", "doc.pdf", "tool"}, // JSON sniffs as text/plain
		`["image/png"]`:                               {"shot.png"},
	}
	for types, want := range cases {
		t.Run(types, func(t *testing.T) {
			f := newNexusFixture(t, policyHook(`{"allow_types":`+types+`}`))
			run := f.runArtifacts(t, mixedArtifacts(t))
			if !slices.Equal(run.attached, want) {
				t.Fatalf("attached = %v, want %v", run.attached, want)
			}
		})
	}
}

func TestNexusArtifacts_MaxBytes(t *testing.T) {
	files := map[string][]byte{
		"small.txt": bytes.Repeat([]byte("a"), 100),
		"mid.txt":   bytes.Repeat([]byte("b"), 600),
		"big.txt":   bytes.Repeat([]byte("c"), 2000), // above the chat's 1024
	}
	t.Run("below the chat limit", func(t *testing.T) {
		f := newNexusFixture(t, policyHook(`{"max_bytes":500}`))
		run := f.runArtifacts(t, files)
		if !slices.Equal(run.attached, []string{"small.txt"}) || !slices.Equal(run.opened, []string{"small.txt"}) {
			t.Fatalf("attached = %v, opened = %v", run.attached, run.opened)
		}
	})
	t.Run("above the chat limit", func(t *testing.T) {
		f := newNexusFixture(t, policyHook(`{"max_bytes":1000000}`))
		run := f.runArtifacts(t, files)
		if !slices.Equal(run.attached, []string{"mid.txt", "small.txt"}) || slices.Contains(run.opened, "big.txt") {
			t.Fatalf("attached = %v, opened = %v", run.attached, run.opened)
		}
	})
}

func TestNexusArtifacts_InstanceDefaultAndOverride(t *testing.T) {
	t.Run("inherited", func(t *testing.T) {
		f := newNexusFixture(t, policyHook(""))
		f.setInstanceNexus(t, `{"owner":"flow","artifacts":{"attach":["*.apk"]}}`)
		run := f.runArtifacts(t, mixedArtifacts(t))
		if !slices.Equal(run.attached, []string{"app-debug.apk", "app-extra.apk"}) {
			t.Fatalf("attached = %v", run.attached)
		}
		if p := f.job(t, "flow-wi_abc123-1").ArtifactPolicy; p == nil || !slices.Equal(p.Attach, []string{"*.apk"}) {
			t.Fatalf("stored policy = %+v", p)
		}
	})
	t.Run("overridden", func(t *testing.T) {
		f := newNexusFixture(t, policyHook(`{"allow_types":["image/*"]}`))
		f.setInstanceNexus(t, `{"owner":"flow","artifacts":{"attach":["*.apk"]}}`)
		run := f.runArtifacts(t, mixedArtifacts(t))
		if !slices.Equal(run.attached, []string{"shot.png"}) {
			t.Fatalf("attached = %v", run.attached)
		}
	})
}

func TestNexusArtifacts_PolicyFromSubmitTime(t *testing.T) {
	// A policy changed after the submit does not apply to the job.
	f := newNexusFixture(t, policyHook(""))
	f.setInstanceNexus(t, `{"owner":"flow","artifacts":{"attach":["*.apk"]}}`)
	f.move(t, "trn_start")
	f.setInstanceNexus(t, `{"owner":"flow"}`)
	const job = "flow-wi_abc123-1"
	a := f.nexus.artifact(job, "app.apk", zipBytes(t))
	f.event(t, NexusEventArtifactsReady, job, "collecting", NexusEventData{Artifacts: []domain.NexusArtifact{a}})
	if n := f.chat.all(); len(n) != 1 || len(n[0].AttachmentIDs) != 1 {
		t.Fatalf("notices = %+v", n)
	}
}

func TestNexusArtifacts_InvalidPolicyFailsTheSubmit(t *testing.T) {
	for name, policy := range map[string]string{
		"bad glob":           `{"attach":["[a-"]}`,
		"empty glob":         `{"attach":[""]}`,
		"negative max_bytes": `{"max_bytes":-1}`,
		"bad type":           `{"allow_types":["not a type"]}`,
		"empty type":         `{"allow_types":[""]}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newNexusFixture(t, policyHook(policy))
			f.move(t, "trn_start")
			if len(f.nexus.submitted) != 0 {
				t.Fatalf("submitted = %v", f.nexus.submitted)
			}
			j := f.job(t, "flow-wi_abc123-1")
			if j.State != domain.NexusJobSubmitFailed || !strings.Contains(j.Error, "artifacts.") || len(j.Spec) != 0 {
				t.Fatalf("job = %+v", j)
			}
			if e := stringField(f.itemNow(t).Fields, "last_hook_error"); !strings.Contains(e, "artifacts.") {
				t.Fatalf("last_hook_error = %q", e)
			}
		})
	}
}

func TestNexusArtifactPolicy_Matching(t *testing.T) {
	p := &domain.NexusArtifactPolicy{Attach: []string{"*.apk", "dist/*.aab"}, AllowTypes: []string{"text/*", "application/pdf"}}
	for name, want := range map[string]bool{"a.apk": true, "x/y/a.apk": true, "dist/a.aab": true, "other/a.aab": false, "a.aab": false} {
		if got := p.MatchesAttach(name); got != want {
			t.Errorf("MatchesAttach(%q) = %v", name, got)
		}
	}
	for ct, want := range map[string]bool{"text/plain; charset=utf-8": true, "Application/PDF": true, "application/pdfx": false, "texts/plain": false} {
		if got := p.MatchesAllowTypes(ct); got != want {
			t.Errorf("MatchesAllowTypes(%q) = %v", ct, got)
		}
	}
	if p.IncludesDefaults() || !(*domain.NexusArtifactPolicy)(nil).IncludesDefaults() || !(&domain.NexusArtifactPolicy{MaxBytes: 5}).IncludesDefaults() {
		t.Error("IncludesDefaults")
	}
}

func TestArtifactContentType(t *testing.T) {
	z := zipBytes(t)
	for _, c := range []struct {
		name string
		head []byte
		want string
	}{
		{"app.apk", z, "application/vnd.android.package-archive"},
		{"APP.APK", z, "application/vnd.android.package-archive"},
		{"bundle.zip", z, "application/zip"},
		{"tool", elfBytes, "application/octet-stream"},
		{"notes.txt", []byte("hi\n"), "text/plain; charset=utf-8"},
	} {
		if got := artifactContentType(c.name, c.head); got != c.want {
			t.Errorf("artifactContentType(%q) = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestNexusArtifacts_AttachToWorkItem(t *testing.T) {
	ctx := context.Background()
	f := newNexusFixture(t, policyHook(`{"attach_to_work_item":true}`))
	withTestMedia(t, f.svc, 1<<20)
	run := f.runArtifacts(t, mixedArtifacts(t))
	want := []string{"doc.pdf", "report.txt", "result.json", "shot.png"}
	if !slices.Equal(run.attached, want) {
		t.Fatalf("chat attached = %v, want %v", run.attached, want)
	}
	// Each artifact was downloaded once, for chat and the work item.
	opened := slices.Compact(slices.Clone(run.opened))
	if len(opened) != len(run.opened) {
		t.Fatalf("artifacts downloaded twice: %v", run.opened)
	}
	atts, err := f.store.ListWorkItemAttachments(ctx, f.item.ID)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, a := range atts {
		if a.Source != domain.AttachmentSourceNexus || a.CreatedBy != "nexus:flow-wi_abc123-1" {
			t.Fatalf("attachment = %+v", a)
		}
		names = append(names, a.Filename)
	}
	slices.Sort(names)
	if !slices.Equal(names, want) {
		t.Fatalf("work item attachments = %v, want %v", names, want)
	}
	if !strings.Contains(run.notice.Content, "(on the work item)") {
		t.Fatalf("notice = %q", run.notice.Content)
	}

	// Without the flag, nothing is attached to the work item.
	g := newNexusFixture(t, policyHook(`{"include_defaults":true}`))
	withTestMedia(t, g.svc, 1<<20)
	g.runArtifacts(t, mixedArtifacts(t))
	if atts, _ := g.store.ListWorkItemAttachments(ctx, g.item.ID); len(atts) != 0 {
		t.Fatalf("attached without the flag: %+v", atts)
	}
}

// A work item that takes no more files doesn't keep an artifact from the chat.
func TestNexusArtifacts_ItemRefusesChatTakes(t *testing.T) {
	for name, content := range map[string][]byte{"small": []byte("all tests passed\n"), "large": bytes.Repeat([]byte("a line of a log\n"), 1<<6)} {
		t.Run(name, func(t *testing.T) {
			f := newNexusFixture(t, policyHook(`{"attach_to_work_item":true}`))
			withTestMedia(t, f.svc, 2<<20)
			f.svc.media.Store = refusingStore{f.svc.media.Store}
			run := f.runArtifacts(t, map[string][]byte{"report.txt": content})
			if !slices.Equal(run.attached, []string{"report.txt"}) || strings.Contains(run.notice.Content, "(on the work item)") {
				t.Errorf("chat attached = %v, notice = %q", run.attached, run.notice.Content)
			}
			for _, got := range f.chat.uploads {
				if !bytes.Equal(got, content) {
					t.Errorf("the chat got %d bytes, want %d", len(got), len(content))
				}
			}
			if list, err := f.store.ListWorkItemAttachments(context.Background(), f.item.ID); err != nil || len(list) != 0 {
				t.Errorf("attachments = %v, %v", list, err)
			}
		})
	}
}

// An artifact that is read to its end only after the copy was given up keeps no change
// of the settings out.
func TestNexusArtifacts_LateReadAdmitsNothing(t *testing.T) {
	f := newNexusFixture(t, policyHook(`{}`))
	content := bytes.Repeat([]byte("x"), 1000) // more than is read ahead
	art := f.nexus.artifact("job-1", "a.txt", content)
	for _, late := range []bool{false, true} {
		src, err := f.svc.openNexusArtifact(t.Context(), nexusArtifactCopy{jobID: "job-1", artifact: art})
		if err != nil {
			t.Fatal(err)
		}
		if late {
			src.close()
		}
		if got, err := io.ReadAll(src); (err != nil) != late || (len(got) == len(content)) == late {
			t.Errorf("late %v: read %d bytes, %v", late, len(got), err)
		}
		src.close()
		if len(src.closers) != 0 {
			t.Errorf("late %v: %d left to close", late, len(src.closers))
		}
	}
}

// refusingStore reads a part of each file, and refuses it then.
type refusingStore struct{ media.Store }

func (refusingStore) Put(_ context.Context, _ string, r io.Reader, _ int64, _ string) error {
	_, _ = io.CopyN(io.Discard, r, 10)
	return errors.New("the store is full")
}

// Flow stores its copy of an artifact, from the moment it is made until it is
// deleted, whatever happens to the artifact in Nexus.
func TestNexusArtifacts_StorageLifecycle(t *testing.T) {
	ctx := context.Background()
	const job = "flow-wi_abc123-1"
	content := []byte("all tests passed\n")
	f := newNexusFixture(t, policyHook(`{"attach_to_work_item":true}`))
	withTestMedia(t, f.svc, 1<<20)
	stored := func(when string, want int) {
		t.Helper()
		list, err := f.store.ListStoredAttachments(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if live, complete := domain.NewStoredObjects(list, nil).LiveBytes(); live == nil || *live != int64(want) || !complete {
			t.Fatalf("%s: stored %+v, want %d bytes", when, list, want)
		}
	}

	f.move(t, "trn_start")
	art := f.nexus.artifact(job, "report.txt", content)
	stored("only in Nexus", 0)
	f.event(t, NexusEventArtifactsReady, job, "collecting", NexusEventData{Artifacts: []domain.NexusArtifact{art}})
	stored("copied", len(content))

	f.nexus.mu.Lock()
	delete(f.nexus.files, job+"/report.txt")
	f.nexus.mu.Unlock()
	if _, err := f.nexus.OpenArtifact(ctx, job, "report.txt"); err == nil {
		t.Fatal("the artifact is still in Nexus")
	}
	atts, err := f.store.ListWorkItemAttachments(ctx, f.item.ID)
	if err != nil || len(atts) != 1 {
		t.Fatalf("attachments = %v, %v", atts, err)
	}
	rc, err := f.svc.media.Store.Open(ctx, atts[0].StorageKey)
	if err != nil {
		t.Fatalf("the copy went with the original: %v", err)
	}
	_ = rc.Close()
	stored("expired in Nexus", len(content))

	if err := f.svc.DeleteAttachment(ctx, f.item.ID, atts[0].ID, "dev"); err != nil {
		t.Fatal(err)
	}
	stored("copy deleted", 0)
}
