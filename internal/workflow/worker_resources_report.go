// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// resourceReportTimeout bounds the questions to Nexus and Hive for one report.
const resourceReportTimeout = 20 * time.Second

// WorkerResourceUse is a share or drive that an instance's workers would use.
type WorkerResourceUse struct {
	InstanceID   string                    `json:"instance_id"`
	InstanceName string                    `json:"instance_name"`
	Kind         domain.WorkerResourceKind `json:"kind"`
	Name         string                    `json:"name"`
	// Source is where the name comes from: "config", "item <ID>" for the
	// repository of an open item, or "candidate <ID>" for a routing
	// candidate's credential.
	Source string `json:"source"`
	// Reason says why the implicit team rule does not allow a refused credential
	// share that has no owner record.
	Reason string `json:"reason,omitempty"`
}

// WorkerResourceReport lists what keep_resources_in_scope refuses now.
type WorkerResourceReport struct {
	Refused []WorkerResourceUse
	// Implicit are the credential shares without an owner record that workers may
	// use because Hive names them for a routing candidate and the routing agent is
	// in the team that owns the project.
	Implicit []WorkerResourceUse
	// Unchecked says what could not be checked, by instance ID.
	Unchecked map[string]string
}

// CheckWorkerResources reports the shares and drives that workers of instances
// would be refused: those that the configs and the open items name, and the
// credential shares of the routing candidates. It also reports those of the
// latter that are allowed implicitly.
func (s *Service) CheckWorkerResources(ctx context.Context, instances []*domain.WorkflowInstance) (*WorkerResourceReport, error) {
	report := &WorkerResourceReport{Refused: []WorkerResourceUse{}, Implicit: []WorkerResourceUse{}, Unchecked: map[string]string{}}
	if s.workers == nil || !s.workers.limitsResources {
		return report, nil
	}
	ctx, cancel := context.WithTimeout(ctx, resourceReportTimeout)
	defer cancel()
	for _, listed := range instances {
		inst, err := s.store.GetInstance(ctx, listed.ID) // lists leave the configs out
		if errors.Is(err, domain.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if err := s.reportInstance(ctx, inst, report); err != nil {
			return nil, err
		}
	}
	return report, nil
}

func (s *Service) reportInstance(ctx context.Context, inst *domain.WorkflowInstance, report *WorkerResourceReport) error {
	cfg, ok := runtimeConfig(inst)
	if !ok {
		return nil
	}
	resources, err := s.workerResources(ctx, inst)
	if err != nil || resources.Unlimited() {
		return err
	}
	seen := map[domain.WorkerResourceRef]bool{}
	refused := map[WorkerResourceUse]bool{} // without their source
	use := func(ref domain.WorkerResourceRef, source string) WorkerResourceUse {
		return WorkerResourceUse{InstanceID: inst.ID, InstanceName: inst.Name, Kind: ref.Kind, Name: ref.Name, Source: source}
	}
	check := func(ref domain.WorkerResourceRef, source string) {
		if ref.Name == "" || seen[ref] {
			return
		}
		seen[ref] = true
		if s.checkResourceRef(ctx, resources, ref, nodeURLOf(inst)) != nil {
			refused[use(ref, "")] = true
			report.Refused = append(report.Refused, use(ref, source))
		}
	}
	for _, ref := range s.namedResources(inst) {
		check(ref, "config")
	}

	items, err := s.openItems(ctx, inst)
	if err != nil {
		return err
	}
	for _, item := range items {
		spec := s.workerSpec(cfg, inst, item, nil)
		check(domain.WorkerResourceRef{Kind: domain.WorkerResourceDrive, Name: spec.MasterDrive}, "item "+item.ID)
		check(domain.WorkerResourceRef{Kind: domain.WorkerResourceDrive, Name: spec.SecretsDrive}, "item "+item.ID)
	}
	implicit := map[string]bool{}
	teams := map[string]*teamRule{} // by agent ID
	return s.candidates(ctx, cfg, inst, items, func(agentID string, c domain.RoutingCandidate) {
		if teams[agentID] == nil {
			teams[agentID] = s.newTeamRule(inst, agentID)
		}
		grant, err := s.grantShare(ctx, cfg, resources, teams[agentID], c) // as at the start
		if err != nil || grant.share == "" {
			return
		}
		u := use(domain.WorkerResourceRef{Kind: domain.WorkerResourceShare, Name: grant.share}, "")
		u.Reason = grant.reason
		switch {
		case grant.refused != nil && !refused[u]:
			refused[u] = true
			u.Source = "candidate " + c.ID
			report.Refused = append(report.Refused, u)
		case grant.implicit && !implicit[grant.share]:
			implicit[grant.share] = true
			u.Source = "candidate " + c.ID
			report.Implicit = append(report.Implicit, u)
		}
	}, func(agent string, err error) error {
		report.Unchecked[inst.ID] = fmt.Sprintf("the routing candidates of agent %q: %v", agent, err)
		return nil
	})
}

// candidates calls use for every routing candidate that Hive allows for the
// instance's workers: for its own agent and model, and for those that items
// name. agentID is Hive's ID of the agent. failed gets the error when Hive does
// not name an agent's candidates; an error that it returns ends the listing.
func (s *Service) candidates(ctx context.Context, cfg runtimeInstanceConfig, inst *domain.WorkflowInstance, items []*domain.WorkItem, use func(agentID string, c domain.RoutingCandidate), failed func(agent string, err error) error) error {
	asked := map[domain.CandidateRequest]bool{}
	// Items that name nothing themselves are covered by the empty one.
	for _, item := range append([]*domain.WorkItem{{InstanceID: inst.ID}}, items...) {
		_, model, _ := itemAgentOverride(item.Fields)
		req := domain.CandidateRequest{Agent: s.routingAgent(cfg, inst, item), Model: cmp.Or(model, strings.TrimSpace(cfg.AgentModel))}
		if req.Agent == "" || asked[req] {
			continue
		}
		asked[req] = true
		set, err := s.workers.defaults.Routing.Resolver.ResolveCandidates(ctx, req)
		if errors.Is(err, domain.ErrNotFound) {
			continue // its workers start without routing
		}
		if err != nil {
			if err := failed(req.Agent, err); err != nil {
				return err
			}
			continue
		}
		for _, c := range set.Candidates {
			use(set.AgentID, c)
		}
	}
	return nil
}

// openItems returns the instance's items that are not at a final step.
func (s *Service) openItems(ctx context.Context, inst *domain.WorkflowInstance) ([]*domain.WorkItem, error) {
	tmpl, err := s.store.GetTemplate(ctx, inst.TemplateID)
	if err != nil {
		return nil, err
	}
	items, err := s.store.ListWorkItems(ctx, inst.ID, "", "", "")
	if err != nil {
		return nil, err
	}
	items = slices.DeleteFunc(items, func(w *domain.WorkItem) bool { return isTerminalStep(tmpl, w.CurrentStepID) })
	slices.SortFunc(items, func(a, b *domain.WorkItem) int { return cmp.Compare(a.ID, b.ID) })
	return items, nil
}

// WarnRefusedWorkerResources logs a warning for everything that
// CheckWorkerResources reports for the stored instances.
func (s *Service) WarnRefusedWorkerResources(ctx context.Context) {
	if s.workers == nil || !s.workers.limitsResources || s.workers.importPending.Load() {
		return // a later import warns
	}
	instances, err := s.store.ListInstances(ctx, "")
	if err != nil {
		log.Warn("worker resources: list instances", "err", err)
		return
	}
	report, err := s.CheckWorkerResources(ctx, instances)
	if err != nil {
		log.Warn("worker resources: check instances", "err", err)
		return
	}
	for _, r := range report.Refused {
		log.Warn("workers may not use this share or drive; see 'flow worker-resources check'",
			"instance", r.InstanceID, "kind", r.Kind, "name", r.Name, "source", r.Source, "reason", r.Reason)
	}
	for id, what := range report.Unchecked {
		log.Warn("worker resources: not checked", "instance", id, "what", what)
	}
}
