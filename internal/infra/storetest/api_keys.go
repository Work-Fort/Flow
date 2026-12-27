// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunAgentKeys checks that a store keeps whether a key was made for an agent.
func RunAgentKeys(t *testing.T, open func(t *testing.T) domain.Store) {
	s := open(t)
	for _, k := range []*domain.APIKey{
		{ID: "k1", Name: "a", Principal: "lead-1", KeyHash: "h1", Agent: true},
		{ID: "k2", Name: "b", Principal: "lead-1", KeyHash: "h2"},
	} {
		if err := s.CreateAPIKey(t.Context(), k); err != nil {
			t.Fatal(err)
		}
		got, err := s.GetAPIKeyByHash(t.Context(), k.KeyHash)
		if err != nil || got.Agent != k.Agent {
			t.Errorf("%s = %+v, %v", k.ID, got, err)
		}
	}
	list, err := s.ListAPIKeys(t.Context())
	if err != nil || len(list) != 2 || list[0].Agent == list[1].Agent {
		t.Errorf("keys = %+v, %v", list, err)
	}
}
