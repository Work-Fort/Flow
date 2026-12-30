// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"context"
	"errors"
	"fmt"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// policyFileSeedActor is recorded on the revision that SeedFromFile writes.
const policyFileSeedActor = "policy-file-seed"

// SeedFromFile commits the policy file at path as revision 1 if the database
// has no policy yet. Otherwise it doesn't touch the file, which may then be
// stale or gone. The file must pass the same checks as an import.
func (m *Manager) SeedFromFile(ctx context.Context, path string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if err := m.load(ctx); err != nil {
		return err
	}
	if m.db.Load() != nil {
		logFileIgnored(path)
		return nil
	}

	p, err := LoadFile(path)
	if err != nil {
		return err
	}
	pr := propose(p)
	report, err := m.review(ctx, &Policy{}, pr, false)
	if err != nil {
		return err
	}
	if !report.GetValid() {
		_, err := saved(nil, report, nil)
		return err
	}
	rev, event, err := FirstRevision(pr.policy, RevisionPolicyFileSeed, policyFileSeedActor, "Imported from --policy-file")
	if err != nil {
		return err
	}
	err = m.store.CreateFirstPolicyRevision(ctx, rev, event)
	lost := errors.Is(err, domain.ErrInvalidState) // another start or import won the race
	if err != nil && !lost {
		return fmt.Errorf("store the first policy revision: %w", err)
	}
	if err := m.load(ctx); err != nil {
		return err
	}
	if m.db.Load() == nil {
		return errors.New("the first policy revision is missing after it was stored")
	}
	if lost {
		logFileIgnored(path)
		return nil
	}
	log.Info("policy file imported into the database; --policy-file can be removed", "path", path, "policy_revision", rev.Revision, "sha256", rev.SHA256)
	return nil
}

func logFileIgnored(path string) {
	log.Info("database policy is active; --policy-file is ignored and can be removed", "path", path)
}
