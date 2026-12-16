// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunAgentNetwork runs the AgentNetworkStore contract tests.
func RunAgentNetwork(t *testing.T, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	s := open(t)
	want := func(n domain.AgentNetwork) {
		t.Helper()
		if got, err := s.GetAgentNetwork(ctx); err != nil || got != n {
			t.Fatalf("got %+v, %v; want %+v", got, err, n)
		}
	}
	want(domain.AgentNetwork{})
	var previous domain.AgentNetwork
	for _, n := range []domain.AgentNetwork{
		{HTTPProxy: "http://u:p@a:1", HTTPSProxy: "http://u:p@b:2", NoProxy: "x,y", CABundle: "pem"},
		{HTTPSProxy: "http://c"}, // clears the others
		{},
	} {
		old, err := s.PutAgentNetwork(ctx, n)
		if err != nil || old != previous {
			t.Fatalf("previous = %+v, %v; want %+v", old, err, previous)
		}
		want(n)
		previous = n
	}

	// Simultaneous changes each replace a different value.
	const writers = 6
	olds, errs := make([]domain.AgentNetwork, writers), make([]error, writers)
	var wg sync.WaitGroup
	for i := range writers {
		wg.Go(func() {
			olds[i], errs[i] = s.PutAgentNetwork(ctx, domain.AgentNetwork{NoProxy: strings.Repeat("x", i+1)})
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, o := range olds {
		seen[o.NoProxy] = true
	}
	if len(seen) != writers {
		t.Errorf("%d different previous values, want %d", len(seen), writers)
	}
}
