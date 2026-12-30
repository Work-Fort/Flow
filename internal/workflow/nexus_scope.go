// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// The Hive project of a Nexus job decides who may read the job, so it only comes
// from Flow's protected record of the instance's project: never from a job
// document, a config or a field that somebody can edit, and never from two IDs
// being equal.

const hiveProjectKey = "hive_project_id"

// WithHiveProjects sets the Hive projects of Flow projects that no provisioning
// run made, by Flow project ID, as the operator lists them. A recorded project
// always counts first.
func (s *Service) WithHiveProjects(byProject map[string]string) *Service {
	s.hiveProjects = byProject
	return s
}

// jobHiveProject returns the Hive project that jobs of inst belong to, and
// where it is from. It is empty without an error only for an instance without a
// project. A project without a known Hive project is ErrValidation, and a lookup
// that failed ErrRuntimeUnavailable: neither may submit a job without a project.
func (s *Service) jobHiveProject(ctx context.Context, inst *domain.WorkflowInstance) (id, source string, err error) {
	if inst.ProjectID == "" {
		return "", "", nil
	}
	id, err = s.store.HiveProjectOf(ctx, inst.ProjectID)
	if err != nil {
		log.Warn("hive project of a nexus job not read", "instance", inst.ID, "project", inst.ProjectID, "err", err)
		return "", "", fmt.Errorf("%w: the Hive project of this instance could not be read, so the job was not submitted; try again", domain.ErrRuntimeUnavailable)
	}
	if id != "" {
		return id, "provisioned", nil
	}
	if id = s.hiveProjects[inst.ProjectID]; id != "" {
		return id, "configured", nil
	}
	return "", "", fmt.Errorf("%w: project %s has no verified Hive project, so its jobs can't be submitted: an operator must list it in --nexus-hive-projects", domain.ErrValidation, inst.ProjectID)
}

// checkReservedJobKeys refuses a job document from a hook or a config that
// names the job's Hive project, in any spelling.
func checkReservedJobKeys(raw json.RawMessage) error {
	var doc map[string]json.RawMessage
	if json.Unmarshal(raw, &doc) != nil {
		return nil // a document that is no object has other checks
	}
	for k := range doc {
		if reservedJobKey(k) {
			return fmt.Errorf("%w: job: %q can't be set: Flow takes it from the instance's project", domain.ErrValidation, k)
		}
	}
	return nil
}

func reservedJobKey(k string) bool {
	return jobKey(strings.ReplaceAll(strings.TrimSpace(k), "-", "")) == "hiveprojectid"
}

// checkConfigJob is checkReservedJobKeys for the job in a hook's or an
// instance's nexus config.
func checkConfigJob(config json.RawMessage) error {
	var cfg struct {
		Job json.RawMessage `json:"job"`
	}
	if json.Unmarshal(config, &cfg) != nil {
		return nil
	}
	if err := checkReservedJobKeys(config); err != nil {
		return err
	}
	return checkReservedJobKeys(cfg.Job)
}

// withHiveProject sets the project of a finished job document.
func withHiveProject(spec json.RawMessage, project string) (json.RawMessage, error) {
	if err := checkReservedJobKeys(spec); err != nil {
		return nil, err
	}
	if project != "" {
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(spec, &doc); err != nil {
			return nil, err
		}
		doc[hiveProjectKey] = mustMarshalJSON(project)
		var err error
		if spec, err = json.Marshal(doc); err != nil {
			return nil, err
		}
	}
	return spec, checkSpecScope(spec, project)
}

// checkSpecScope checks that a rendered job document asks for exactly this
// project, and that its output sink names no other.
func checkSpecScope(spec json.RawMessage, project string) error {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(spec, &doc); err != nil {
		return fmt.Errorf("%w: job: not a JSON object", domain.ErrValidation)
	}
	found := ""
	for k, v := range doc {
		switch {
		case k == hiveProjectKey:
			if json.Unmarshal(v, &found) != nil || found == "" {
				return fmt.Errorf("%w: job: %s is not valid", domain.ErrValidation, k)
			}
		case reservedJobKey(k):
			return fmt.Errorf("%w: job: %q can't be set", domain.ErrValidation, k)
		case jobKey(k) == "outputsink":
			var sink map[string]json.RawMessage
			if json.Unmarshal(v, &sink) != nil {
				continue // Nexus refuses it
			}
			for sk, sv := range sink {
				var id string
				if c := jobKey(sk); c != "projectid" && !reservedJobKey(sk) || string(sv) == "null" {
					continue
				}
				if json.Unmarshal(sv, &id) != nil || id != "" && id != project {
					return fmt.Errorf("%w: job: output_sink.%s is not the job's Hive project", domain.ErrValidation, sk)
				}
			}
		}
	}
	if found != project {
		return fmt.Errorf("%w: job: %s is not the one recorded for the job", domain.ErrValidation, hiveProjectKey)
	}
	return nil
}

// checkJobScope checks a recorded job right before each submit, the first and
// every later one. The record counts, not the instance's project of now.
func checkJobScope(j *domain.NexusJob, inst *domain.WorkflowInstance) error {
	if j.HiveProjectID == "" && inst.ProjectID != "" {
		return fmt.Errorf("%w: the job was recorded without a Hive project, so it can't be submitted; start a new one", domain.ErrValidation)
	}
	return checkSpecScope(j.Spec, j.HiveProjectID)
}

// checkConfirmedScope refuses an answer of Nexus that doesn't confirm the job's
// project, as from one that ignores the field.
func checkConfirmedScope(j *domain.NexusJob, st *domain.NexusJobStatus) error {
	if st.HiveProjectID != j.HiveProjectID {
		return fmt.Errorf("%w: Nexus did not confirm the job's Hive project", domain.ErrRuntimeUnavailable)
	}
	return nil
}

// publicNexusError says what went wrong with a Nexus call without Nexus's own
// words, which can have details of the job.
func publicNexusError(err error) string {
	switch {
	case errors.Is(err, domain.ErrNexusBlocked):
		return domain.ErrNexusBlocked.Error()
	case errors.Is(err, domain.ErrRemoteDeviceBusy):
		return "its remote device is leased to someone else"
	case errors.Is(err, domain.ErrRemoteDeviceNotFound):
		return "no remote device matches"
	case errors.Is(err, domain.ErrRemoteDeviceDenied):
		return "its remote device is not allowed"
	case errors.Is(err, domain.ErrValidation):
		return "Nexus refused the job as not valid"
	case errors.Is(err, domain.ErrPermissionDenied):
		return "Nexus does not let Flow do this"
	case errors.Is(err, domain.ErrNotFound):
		return "Nexus has no such job"
	}
	return "Nexus could not be reached or did not answer as expected"
}

// flowError marks an error that Flow itself found before it asked Nexus. Its
// text is about the configuration, so readers of the item may see it.
type flowError struct{ error }

func (e flowError) Unwrap() error { return e.error }

func publicJobError(err error) string {
	if fe := (flowError{}); errors.As(err, &fe) {
		return truncate(fe.Error(), 600)
	}
	return publicNexusError(err)
}

// logUnmappedInstances names the instances whose jobs are refused because their
// project has no verified Hive project.
func (s *Service) logUnmappedInstances(ctx context.Context) {
	list, err := s.store.ListInstances(ctx, "")
	if err != nil {
		log.Warn("instances without a hive project not listed", "err", err)
		return
	}
	var ids []string
	for _, inst := range list {
		if _, _, err := s.jobHiveProject(ctx, inst); errors.Is(err, domain.ErrValidation) {
			ids = append(ids, inst.ID+" ("+inst.ProjectID+")")
		}
	}
	if len(ids) > 0 {
		slices.Sort(ids)
		log.Warn("these instances can't submit nexus jobs: their project has no verified Hive project (--nexus-hive-projects)", "instances", ids)
	}
}

// --- reads for a viewer ---

// delegatedRead checks that jobID is a job of the item, by Flow's record, and
// returns the call that reads it for viewer.
func (s *Service) delegatedRead(ctx context.Context, viewer domain.JobViewer, workItemID, jobID string) (domain.DelegatedNexusJobs, domain.DelegatedJobRead, error) {
	none := domain.DelegatedJobRead{}
	if s.nexus == nil {
		return nil, none, fmt.Errorf("%w: Nexus is not configured (--nexus-jobs-url)", domain.ErrRuntimeUnavailable)
	}
	j, err := s.store.GetNexusJob(ctx, jobID)
	if err != nil {
		return nil, none, err
	}
	if j.WorkItemID != workItemID {
		return nil, none, fmt.Errorf("%w: work item %q has no job %q", domain.ErrNotFound, workItemID, jobID)
	}
	if j.HiveProjectID == "" || j.Attempt < 1 {
		return nil, none, fmt.Errorf("%w: job %s has no recorded project or attempt, so nobody's access to it can be checked", domain.ErrPermissionDenied, jobID)
	}
	client, err := s.nexus.clientFor(j.NexusURL)
	if err != nil {
		return nil, none, nexusReadError(err)
	}
	d, ok := client.(domain.DelegatedNexusJobs)
	if !ok {
		return nil, none, fmt.Errorf("%w: this Nexus connection can't read jobs for somebody", domain.ErrRuntimeUnavailable)
	}
	return d, domain.DelegatedJobRead{
		Viewer: viewer, JobID: j.JobID, Attempt: j.Attempt, HiveProjectID: j.HiveProjectID, WorkItemID: j.WorkItemID, InstanceID: j.InstanceID,
	}, nil
}

// JobDetails returns a job of the item as Nexus shows it to viewer.
func (s *Service) JobDetails(ctx context.Context, viewer domain.JobViewer, workItemID, jobID string) (json.RawMessage, error) {
	d, r, err := s.delegatedRead(ctx, viewer, workItemID, jobID)
	if err != nil {
		return nil, err
	}
	return d.ReadJobFor(ctx, r)
}

// JobLog reads the end of a job step's log for viewer (step "" is the running or
// latest step).
func (s *Service) JobLog(ctx context.Context, viewer domain.JobViewer, workItemID, jobID, step string, tail int) (*domain.NexusStepLog, error) {
	step = firstNonEmpty(strings.TrimSpace(step), "last")
	if strings.Contains(step, "/") || step == "." || step == ".." {
		return nil, fmt.Errorf("%w: %q is not a step name", domain.ErrValidation, step)
	}
	if tail < 0 || tail > MaxJobLogTail {
		return nil, fmt.Errorf("%w: tail must be 0 to %d", domain.ErrValidation, MaxJobLogTail)
	}
	d, r, err := s.delegatedRead(ctx, viewer, workItemID, jobID)
	if err != nil {
		return nil, err
	}
	return d.StepLogFor(ctx, r, step, tail)
}

// MaxJobLogTail is the most lines that JobLog takes as its tail.
const MaxJobLogTail = 100000

// JobArtifactLink returns a new short-lived link to an artifact of a job for
// viewer. Nexus checks their access each time.
func (s *Service) JobArtifactLink(ctx context.Context, viewer domain.JobViewer, workItemID, jobID, name string) (*domain.NexusArtifactLink, error) {
	if name == "" {
		return nil, fmt.Errorf("%w: name the artifact", domain.ErrValidation)
	}
	d, r, err := s.delegatedRead(ctx, viewer, workItemID, jobID)
	if err != nil {
		return nil, err
	}
	return d.ArtifactLinkFor(ctx, r, name)
}
