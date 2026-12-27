// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"fmt"
	"slices"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/provisioning"
)

// CheckProjectLead asks Hive whether agentID, the authenticated agent that acts,
// is a Lead of the project of inst now. Call it right before the act, also for
// one that was queued. It is only one more condition: the policies and the usual
// rights are checked elsewhere, and names, roles, handles and the lead of the
// instance never stand in for the assignment.
//
// Errors wrap domain.ErrNotProjectLead, or domain.ErrLeadUnknown when Hive can't
// be asked, and a *provisioning.Error.
func CheckProjectLead(ctx context.Context, store domain.Store, dir domain.TeamDirectory, inst *domain.WorkflowInstance, agentID string) error {
	denied := func(why string) error {
		return fmt.Errorf("%w: %w", domain.ErrNotProjectLead, provisioning.Errorf(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_DELEGATION_DENIED, "%s", why))
	}
	if agentID == "" || inst.ProjectID == "" {
		return denied("the instance has no project whose Lead could act")
	}
	project, err := store.HiveProjectOf(ctx, inst.ProjectID)
	if err != nil {
		return fmt.Errorf("read the Hive project of the instance: %w", err)
	}
	if project == "" {
		project = inst.ProjectID // one that no setup made has the ID of its Hive project
	}
	unknown := func() error {
		return fmt.Errorf("%w: %w", domain.ErrLeadUnknown, provisioning.Errorf(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNAVAILABLE, "Hive can't say now who leads the project, so nothing was done; try again"))
	}
	if dir == nil {
		return unknown()
	}
	teams, err := dir.ListTeams(ctx)
	if err != nil {
		log.Warn("an agent may not act as Lead: hive's team directory can't be read", "instance", inst.ID, "err", err)
		return unknown()
	}
	var found []domain.DirectoryProject
	for _, t := range teams {
		for _, p := range t.Projects {
			if p.ID == project {
				found = append(found, p)
			}
		}
	}
	if len(found) != 1 || !slices.Contains(found[0].LeadAgentIDs, agentID) {
		return denied("only a Lead that Hive lists for this project may do this")
	}
	return nil
}
