// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunWorkerResources runs the WorkerResourceStore contract tests.
func RunWorkerResources(t *testing.T, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	s := open(t)
	now := time.Now().UTC().Truncate(time.Second)
	res := func(ref string, owners ...domain.WorkerResourceOwner) *domain.WorkerResource {
		r, err := domain.ParseWorkerResourceRef(ref)
		if err != nil {
			t.Fatal(err)
		}
		return &domain.WorkerResource{WorkerResourceRef: r, Owners: owners, UpdatedBy: "kaz", UpdatedAt: now}
	}
	insA := domain.WorkerResourceOwner{Kind: domain.WorkerResourceOwnerInstance, ID: "ins_a"}
	insB := domain.WorkerResourceOwner{Kind: domain.WorkerResourceOwnerInstance, ID: "ins_b"}
	prj := domain.WorkerResourceOwner{Kind: domain.WorkerResourceOwnerProject, ID: "prj_a"}
	want := func(lines ...string) {
		t.Helper()
		list, err := s.ListWorkerResources(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, r := range list {
			if r.UpdatedBy != "kaz" || !r.UpdatedAt.Equal(now) {
				t.Errorf("%s: updated by %q at %v", r, r.UpdatedBy, r.UpdatedAt)
			}
			got = append(got, fmt.Sprint(r.String(), " ", r.Owners))
		}
		if !slices.Equal(got, lines) {
			t.Fatalf("got %q, want %q", got, lines)
		}
	}
	put := func(r *domain.WorkerResource, previous ...domain.WorkerResourceOwner) {
		t.Helper()
		if old, err := s.PutWorkerResource(ctx, r); err != nil || !slices.Equal(old, previous) {
			t.Fatalf("put %s: previous = %v, %v; want %v", r, old, err, previous)
		}
	}

	want()
	put(res("drive:a", prj, insB, insA, insA))
	want("drive:a [instance:ins_a instance:ins_b project:prj_a]")
	put(res("drive:a", insB), insA, insB, prj)
	put(res("drive:gone"))
	want("drive:a [instance:ins_b]")

	// The import runs once, and keeps what is there.
	if done, err := s.WorkerResourcesImported(ctx); done || err != nil {
		t.Fatalf("imported = %v, %v", done, err)
	}
	const importers = 4
	oks, errs := make([]bool, importers), make([]error, importers)
	var wg sync.WaitGroup
	for i := range importers {
		wg.Go(func() {
			oks[i], errs[i] = s.ImportWorkerResources(ctx, []*domain.WorkerResource{res("drive:a", insA), res("drive:b", insA), res("share:p/*")})
		})
	}
	wg.Wait()
	ran := 0
	for i, ok := range oks {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if ok {
			ran++
		}
	}
	if done, err := s.WorkerResourcesImported(ctx); ran != 1 || !done || err != nil {
		t.Fatalf("%d imports ran, imported = %v, %v", ran, done, err)
	}
	want("drive:a [instance:ins_b]", "drive:b [instance:ins_a]", "share:p/* []")
	put(res("share:p/*", prj))
	put(res("drive:b"), insA)
	want("drive:a [instance:ins_b]", "share:p/* [project:prj_a]")

	// A deleted instance or project owns nothing; the record stays.
	if err := s.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc_wr", Name: "wr"}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateProject(ctx, &domain.Project{ID: "prj_a", Name: "a", ChannelName: "#a", VocabularyID: "voc_wr"}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl_wr", Name: "t", Version: 1}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_b", TemplateID: "tpl_wr", TemplateVersion: 1, TeamID: "t", Name: "b", Status: domain.InstanceStatusActive}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteInstance(ctx, "ins_b"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteProject(ctx, "prj_a"); err != nil {
		t.Fatal(err)
	}
	want("drive:a []", "share:p/* []")
}
