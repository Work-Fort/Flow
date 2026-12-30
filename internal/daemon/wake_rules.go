// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
)

// checkWakeRules checks the rules of an instance that is about to be saved. A
// wake action tells any agent what to do, so adding or changing a rule with one
// needs schedule:write on the instance's project and, when it moves, on its old
// one. agent:wake is not enough: it is for single wakes, not standing ones. prev is nil for a new instance.
func checkWakeRules(ctx context.Context, authz *AuthzService, inst, prev *domain.WorkflowInstance) error {
	var before []domain.InstanceRule
	projects := []string{inst.ProjectID}
	if prev != nil {
		before = prev.Rules
		if prev.ProjectID != inst.ProjectID {
			projects = append(projects, prev.ProjectID)
		}
	}
	changed := domain.ChangedWakeRules(before, inst.Rules)
	if len(changed) == 0 {
		return nil
	}
	for _, id := range projects {
		err := authz.Authorize(ctx, policy.CapScheduleWrite, authz.ResolveProject(ctx, id))
		if errors.Is(err, domain.ErrPermissionDenied) {
			return huma.NewError(http.StatusForbidden, fmt.Sprintf("adding or changing a rule with a wake action (%s) needs %s: %v",
				strings.Join(changed, ", "), policy.CapScheduleWrite, err))
		}
		if err != nil {
			return mapDomainErr(err)
		}
	}
	return nil
}
