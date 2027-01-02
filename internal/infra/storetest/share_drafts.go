// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunShareDrafts runs the ShareDraftStore contract tests.
func RunShareDrafts(t *testing.T, open func(t *testing.T) domain.Store) {
	s, ctx := open(t), context.Background()
	if err := s.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl_share", Key: "share", Name: "Share", Version: 1}); err != nil {
		t.Fatal(err)
	}
	want := func(who, part, body string) {
		t.Helper()
		got, err := s.GetShareDraft(ctx, who, "tpl_share", part)
		if body == "" {
			if !errors.Is(err, domain.ErrNotFound) {
				t.Errorf("%s of %s = %s, %v; want none", part, who, got, err)
			}
			return
		}
		if err != nil || string(got) != body {
			t.Errorf("%s of %s = %s, %v; want %s", part, who, got, err, body)
		}
	}
	put := func(who, part, body string) {
		t.Helper()
		if err := s.PutShareDraft(ctx, who, "tpl_share", part, json.RawMessage(body)); err != nil {
			t.Fatal(err)
		}
	}
	want("kaz", domain.ShareListing, "")
	put("Kaz", domain.ShareListing, `{"label":"One"}`)
	put("kaz", domain.ShareListing, `{"label":"Two"}`)
	put("kaz", domain.ShareNames, `{}`)
	put("ann", domain.ShareListing, `{"label":"Ann"}`)
	want("KAZ", domain.ShareListing, `{"label":"Two"}`)
	want("kaz", domain.ShareNames, `{}`)
	want("kaz", domain.ShareTexts, "")
	want("ann", domain.ShareListing, `{"label":"Ann"}`)
	if err := s.PutShareDraft(ctx, "kaz", "tpl_none", domain.ShareNames, json.RawMessage(`{}`)); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("draft for no template: %v", err)
	}
	if err := s.DeleteTemplate(ctx, "tpl_share"); err != nil {
		t.Fatal(err)
	}
	want("kaz", domain.ShareListing, "")
}
