// SPDX-License-Identifier: Apache-2.0
package audit_test

import (
	"path/filepath"
	"testing"

	"github.com/Work-Fort/Flow/internal/audit"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestWrapStore_SeedImportReachesTheSink(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	target, seq, head, err := audit.OpenFileTarget(path)
	if err != nil {
		t.Fatal(err)
	}
	base, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	store := audit.WrapStore(base, audit.NewChainSink(seq, head, target))
	if err := store.ImportLocalSeed(t.Context(), storetest.LocalSeed("k1")); err != nil {
		t.Fatal(err)
	}
	// A refused import leaves no trace.
	if err := store.ImportLocalSeed(t.Context(), storetest.LocalSeed("k2")); err == nil {
		t.Fatal("second import succeeded")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	res, err := audit.VerifyPath(path, audit.VerifyOptions{})
	if err != nil || res.Records != 1 {
		t.Fatalf("sink = %+v, %v; want one record", res, err)
	}
}
