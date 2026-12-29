// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunStorageUsage runs the StorageUsageStore contract tests against the store
// returned by open (a fresh, empty store per call).
func RunStorageUsage(t *testing.T, open func(t *testing.T) domain.Store) {
	e := newGateEnv(t, open, uploadSubject(), 1)
	list := func() map[string]domain.StoredAttachment {
		t.Helper()
		all, err := e.store.ListStoredAttachments(e.ctx)
		e.must(err)
		out := map[string]domain.StoredAttachment{}
		for _, a := range all {
			out[a.StorageKey] = a
		}
		if len(out) != len(all) {
			t.Fatalf("list = %+v", all)
		}
		return out
	}
	if got := list(); len(got) != 0 {
		t.Fatalf("empty store: %+v", got)
	}

	sum := sha256.Sum256(nil)
	named, other, empty := strings.Repeat("a", 64), strings.Repeat("b", 64), hex.EncodeToString(sum[:])
	e.item("wi_1", `{"upload":"`+named+`"}`)
	e.item("wi_2", `{"upload":"`+named+`"}`)
	attach := func(id, item, source, sha string, size int64) {
		t.Helper()
		e.must(e.store.CreateWorkItemAttachment(e.ctx, &domain.WorkItemAttachment{
			ID: id, WorkItemID: item, Filename: id, StorageKey: id, Source: source, SHA256: sha, SizeBytes: size}))
	}
	attach("named", "wi_1", domain.AttachmentSourceUpload, named, 10)
	attach("other", "wi_1", domain.AttachmentSourceSharkfin, other, 1<<40)
	attach("old", "wi_1", "", "", 7) // stored before Flow kept digests
	attach("early", "wi_2", domain.AttachmentSourceUpload, named, 3)
	attach("empty", "wi_2", domain.AttachmentSourceUpload, empty, 0)
	attach("unsized", "wi_2", domain.AttachmentSourceUpload, other, 0)
	attach("unsized-old", "wi_2", domain.AttachmentSourceUpload, "", 0)
	attach("negative", "wi_2", domain.AttachmentSourceUpload, other, -1)
	attach("orphan", "wi_gone", domain.AttachmentSourceUpload, other, 5)
	attach("artifact", "wi_1", domain.AttachmentSourceNexus, other, 1000) // a copy, which outlives the one in Nexus
	e.must(e.move("wi_1", "stored"))

	known := func(n int64) *int64 { return &n }
	want := map[string]domain.StoredAttachment{
		"named":       {InstanceID: "ins_g", SizeBytes: known(10)},
		"other":       {InstanceID: "ins_g", SizeBytes: known(1 << 40), Deletable: true},
		"old":         {InstanceID: "ins_g", SizeBytes: known(7)},
		"early":       {InstanceID: "ins_g", SizeBytes: known(3), Deletable: true},
		"empty":       {InstanceID: "ins_g", SizeBytes: known(0), Deletable: true},
		"unsized":     {InstanceID: "ins_g", Deletable: true},
		"unsized-old": {InstanceID: "ins_g", Deletable: true},
		"negative":    {InstanceID: "ins_g", Deletable: true},
		"orphan":      {SizeBytes: known(5), Deletable: true},
		"artifact":    {InstanceID: "ins_g", SizeBytes: known(1000), Deletable: true},
	}
	got := list()
	if len(got) != len(want) {
		t.Errorf("list = %+v", got)
	}
	for key, w := range want {
		g, ok := got[key]
		if !ok || g.InstanceID != w.InstanceID || g.Deletable != w.Deletable || (g.SizeBytes == nil) != (w.SizeBytes == nil) ||
			(g.SizeBytes != nil && *g.SizeBytes != *w.SizeBytes) {
			t.Errorf("%s = %+v (%v), want %+v", key, g, ok, w)
		}
		// Deletable says what a deletion would do.
		err := e.store.DeleteWorkItemAttachment(e.ctx, key)
		if w.Deletable && err != nil || !w.Deletable && !errors.Is(err, domain.ErrAttachmentInUse) {
			t.Errorf("delete %s: %v", key, err)
		}
	}
	if got := list(); len(got) != 2 {
		t.Errorf("after the deletions: %+v", got)
	}
}
