// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"

	"github.com/Work-Fort/Flow/internal/domain"
)

// followPublication records what became of a published pull request. It is found
// by forge, repository ID and number, never by branch or repository name. An
// event that says nothing new changes nothing.
func (s *Service) followPublication(ctx context.Context, ev *domain.UpstreamEvent) error {
	if ev.Type != "pull_request" || ev.Source == "" || ev.UpstreamRepoID == "" || ev.Number <= 0 {
		return nil
	}
	const (
		open   = flowv1.PublicationState_PUBLICATION_STATE_PR_OPEN
		closed = flowv1.PublicationState_PUBLICATION_STATE_CLOSED
		merged = flowv1.PublicationState_PUBLICATION_STATE_MERGED
	)
	for try := 0; ; try++ {
		p, version, err := s.store.FindItemPublication(ctx, ev.Source, ev.UpstreamRepoID, ev.Number)
		if errors.Is(err, domain.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if p.State == merged { // for good
			return nil
		}
		switch {
		case ev.Action == "merged":
			p.State, p.MergeSha = merged, ev.MergeSHA
		case ev.Action == "closed" && p.State != closed:
			p.State = closed
		case ev.Action == "reopened" && p.State == closed:
			p.State = open
		default:
			return nil
		}
		p.Detail = ""
		err = s.store.PutItemPublication(ctx, p, version)
		if !errors.Is(err, domain.ErrStaleWrite) || try == 4 {
			return err
		}
	}
}
