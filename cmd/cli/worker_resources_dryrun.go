// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"

	daemoncmd "github.com/Work-Fort/Flow/cmd/daemon"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow"
	flowclient "github.com/Work-Fort/Flow/pkg/client"
)

// dryRunWorkerResources checks what this version of Flow, started with
// daemonArgs, would refuse the workers of the daemon that client talks to. It
// returns the number of instances that it looked at.
func dryRunWorkerResources(ctx context.Context, client *flowclient.APIClient, daemonArgs []string) (res workerResourceCheckVM, instances int, err error) {
	snap, err := workerResourceSnapshot(ctx, client)
	if err != nil {
		return res, 0, err
	}
	report, resources, err := daemoncmd.DryRunWorkerResources(ctx, daemonArgs, snap)
	if err != nil {
		return res, 0, err
	}
	res = workerResourceCheckVM{Refused: report.Refused, Implicit: report.Implicit, Shared: []workerResourceVM{}, Unowned: []workerResourceVM{}, Unchecked: []workerResourceUncheckedVM{}}
	for _, r := range resources {
		vm := workerResourceVM{Kind: string(r.Kind), Name: r.Name, Owners: append([]domain.WorkerResourceOwner{}, r.Owners...), UpdatedBy: r.UpdatedBy}
		switch {
		case len(r.Owners) == 0:
			res.Unowned = append(res.Unowned, vm)
		case len(r.Owners) > 1:
			res.Shared = append(res.Shared, vm)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(report.Unchecked)) {
		res.Unchecked = append(res.Unchecked, workerResourceUncheckedVM{InstanceID: id, Reason: report.Unchecked[id]})
	}
	return res, len(snap.Instances), nil
}

// workerResourceSnapshot reads what the check needs from a running daemon, which
// may be older than worker resources.
func workerResourceSnapshot(ctx context.Context, client *flowclient.APIClient) (workflow.WorkerResourceSnapshot, error) {
	snap := workflow.WorkerResourceSnapshot{Items: map[string][]*domain.WorkItem{}, Templates: map[string]*domain.WorkflowTemplate{}, Projects: map[string]*domain.Project{}, Imported: true}
	get := func(path string, out any) error {
		_, err := client.DoJSON(ctx, http.MethodGet, path, nil, out)
		return err
	}

	var resources []workerResourceVM
	err := get(workerResourcesPath, &resources)
	var apiErr *flowclient.APIError
	switch {
	case errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound:
		snap.Imported = false
	case err != nil:
		return snap, fmt.Errorf("list worker resources: %w", err)
	}
	for _, r := range resources {
		snap.Resources = append(snap.Resources, &domain.WorkerResource{Owners: r.Owners, UpdatedBy: r.UpdatedBy,
			WorkerResourceRef: domain.WorkerResourceRef{Kind: domain.WorkerResourceKind(r.Kind), Name: r.Name}})
	}

	var listed []struct {
		ID string `json:"id"`
	}
	if err := get("/v1/instances", &listed); err != nil {
		return snap, fmt.Errorf("list instances: %w", err)
	}
	for _, l := range listed {
		path := "/v1/instances/" + url.PathEscape(l.ID)
		var inst struct {
			ID         string `json:"id"`
			Name       string `json:"name"`
			ProjectID  string `json:"project_id"`
			TemplateID string `json:"template_id"`
			Configs    []struct {
				AdapterType string          `json:"adapter_type"`
				Config      json.RawMessage `json:"config"`
			} `json:"integration_configs"`
		}
		if err := get(path, &inst); err != nil { // lists leave the configs out
			return snap, fmt.Errorf("get instance %s: %w", l.ID, err)
		}
		in := &domain.WorkflowInstance{ID: inst.ID, Name: inst.Name, ProjectID: inst.ProjectID, TemplateID: inst.TemplateID}
		for _, c := range inst.Configs {
			in.IntegrationConfigs = append(in.IntegrationConfigs, domain.IntegrationConfig{InstanceID: inst.ID, AdapterType: c.AdapterType, Config: c.Config})
		}
		snap.Instances = append(snap.Instances, in)

		var items []struct {
			ID     string          `json:"id"`
			StepID string          `json:"current_step_id"`
			Fields json.RawMessage `json:"fields"`
		}
		if err := get(path+"/items?include_icebox=true", &items); err != nil {
			return snap, fmt.Errorf("list the items of instance %s: %w", l.ID, err)
		}
		for _, i := range items {
			snap.Items[inst.ID] = append(snap.Items[inst.ID], &domain.WorkItem{ID: i.ID, InstanceID: inst.ID, CurrentStepID: i.StepID, Fields: i.Fields})
		}

		if inst.ProjectID != "" && snap.Projects[inst.ProjectID] == nil {
			var project domain.Project
			err := get("/v1/projects/"+url.PathEscape(inst.ProjectID), &project)
			var apiErr *flowclient.APIError
			switch {
			case errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusForbidden || apiErr.StatusCode == http.StatusNotFound):
				// The check says that the project could not be read.
			case err != nil:
				return snap, fmt.Errorf("get project %s: %w", inst.ProjectID, err)
			default:
				snap.Projects[inst.ProjectID] = &project
			}
		}

		if snap.Templates[inst.TemplateID] != nil {
			continue
		}
		var tmpl struct {
			Transitions []struct {
				FromStepID string `json:"from_step_id"`
			} `json:"transitions"`
		}
		if err := get("/v1/templates/"+url.PathEscape(inst.TemplateID), &tmpl); err != nil {
			return snap, fmt.Errorf("get template %s: %w", inst.TemplateID, err)
		}
		t := &domain.WorkflowTemplate{ID: inst.TemplateID}
		for _, tr := range tmpl.Transitions {
			t.Transitions = append(t.Transitions, domain.Transition{FromStepID: tr.FromStepID})
		}
		snap.Templates[t.ID] = t
	}
	return snap, nil
}
