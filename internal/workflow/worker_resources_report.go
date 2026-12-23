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

// RefusedWorkerResource is a share or drive that an instance's workers would
// use and may not.
type RefusedWorkerResource struct {
	InstanceID   string                    `json:"instance_id"`
	InstanceName string                    `json:"instance_name"`
	Kind         domain.WorkerResourceKind `json:"kind"`
	Name         string                    `json:"name"`
	// Source is where the name comes from: "config", "item <ID>" for the
	// repository of an open item, or "candidate <ID>" for a routing
	// candidate's credential.
	Source string `json:"source"`
}

// WorkerResourceReport lists what keep_resources_in_scope refuses now.
type WorkerResourceReport struct {
	Refused []RefusedWorkerResource
	// Unchecked says what could not be checked, by instance ID.
	Unchecked map[string]string
}

// CheckWorkerResources reports the shares and drives that workers of instances
// would be refused: those that the configs and the open items name, and the
// credential shares of the routing candidates.
func (s *Service) CheckWorkerResources(ctx context.Context, instances []*domain.WorkflowInstance) (*WorkerResourceReport, error) {
	report := &WorkerResourceReport{Refused: []RefusedWorkerResource{}, Unchecked: map[string]string{}}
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
	check := func(ref domain.WorkerResourceRef, source string) {
		if ref.Name == "" || seen[ref] {
			return
		}
		seen[ref] = true
		if s.checkResourceRef(ctx, resources, ref, nodeURLOf(inst)) != nil {
			report.Refused = append(report.Refused, RefusedWorkerResource{InstanceID: inst.ID, InstanceName: inst.Name, Kind: ref.Kind, Name: ref.Name, Source: source})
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
	return s.candidateShares(ctx, cfg, inst, items, func(share, candidate string) {
		check(domain.WorkerResourceRef{Kind: domain.WorkerResourceShare, Name: share}, "candidate "+candidate)
	}, func(agent string, err error) error {
		report.Unchecked[inst.ID] = fmt.Sprintf("the routing candidates of agent %q: %v", agent, err)
		return nil
	})
}

// candidateShares calls use for the credential share of every routing candidate
// that Hive allows for the instance's workers: for its own agent and model, and
// for those that items name. failed gets the error when Hive does not name an
// agent's candidates; an error that it returns ends the listing.
func (s *Service) candidateShares(ctx context.Context, cfg runtimeInstanceConfig, inst *domain.WorkflowInstance, items []*domain.WorkItem, use func(share, candidate string), failed func(agent string, err error) error) error {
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
			if share, err := s.candidateShare(cfg, c); err == nil && share != "" {
				use(share, c.ID)
			}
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
			"instance", r.InstanceID, "kind", r.Kind, "name", r.Name, "source", r.Source)
	}
	for id, what := range report.Unchecked {
		log.Warn("worker resources: not checked", "instance", id, "what", what)
	}
}
