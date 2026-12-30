// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"fmt"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
)

// loadPolicy returns the manager of the policy in the database. If there is
// none, it first imports policyFile, unless that is empty.
func loadPolicy(ctx context.Context, store domain.Store, policyFile string, bootstrapAdmins []string) (*policy.Manager, error) {
	m, err := policy.NewManager(ctx, store, nil, bootstrapAdmins)
	if err != nil {
		return nil, fmt.Errorf("load policy: %w", err)
	}
	if policyFile != "" {
		if err := m.SeedFromFile(ctx, policyFile); err != nil {
			return nil, fmt.Errorf("import --policy-file %s: %w", policyFile, err)
		}
	}
	if admins := m.BootstrapAdmins(); len(admins) > 0 {
		log.Warn("bootstrap admins are active: they hold every capability, whatever the policy says", "principals", admins)
	}
	return m, nil
}
