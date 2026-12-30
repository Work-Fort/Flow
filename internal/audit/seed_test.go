// SPDX-License-Identifier: Apache-2.0
package audit_test

import (
	"path/filepath"
	"testing"

	"github.com/Work-Fort/Flow/internal/audit"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/infra/storetest"
)

func TestWrapStore_SeedImportReachesTheSink(t *testing.T) {
	for name, seed := range map[string]func(domain.Store) error{
		"local seed": func(s domain.Store) error { return s.ImportLocalSeed(t.Context(), storetest.LocalSeed("k1")) },
		"policy file": func(s domain.Store) error {
			l := storetest.LocalSeed()
			return s.CreateFirstPolicyRevision(t.Context(), l.Policy, l.Audit)
		},
	} {
		t.Run(name, func(t *testing.T) { testSeedReachesTheSink(t, seed) })
	}
}

func testSeedReachesTheSink(t *testing.T, seed func(domain.Store) error) {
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
	if err := seed(store); err != nil {
		t.Fatal(err)
	}
	// A refused import leaves no trace.
	if err := seed(store); err == nil {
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
