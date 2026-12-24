// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/charmbracelet/log"
	"github.com/danielgtaylor/huma/v2"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// ArtifactSHA256Header carries the checksum Nexus recorded of an artifact.
const ArtifactSHA256Header = "X-Flow-Artifact-Sha256"

// workerJobArtifactTimeout bounds the download of one artifact.
const workerJobArtifactTimeout = 30 * time.Minute

type runWorkerJobBody struct {
	Commands       []string          `json:"commands" minItems:"1" maxItems:"50" doc:"Shell commands, run in order in one job from the root of the checkout. The job stops at the first that fails"`
	Commit         string            `json:"commit" doc:"Full SHA of the commit to build. It must be the tip of the branch in Combine"`
	Branch         string            `json:"branch,omitempty" doc:"The pushed branch (default: the item's combine_branch)"`
	Env            map[string]string `json:"env,omitempty" doc:"The job's environment besides the profile's. Not for secrets: Nexus shows it with the job"`
	Profile        string            `json:"profile,omitempty" doc:"One of the instance's job_profiles (default: the first)"`
	Large          bool              `json:"large,omitempty" doc:"Use the profile's larger size"`
	SpawnAttemptID string            `json:"spawn_attempt_id,omitempty" doc:"The worker's FLOW_SPAWN_ATTEMPT_ID, which shows that it is the item's current worker"`
}

// workerJobResponse is a worker's job as REST and MCP show it.
type workerJobResponse struct {
	JobID      string                 `json:"job_id"`
	WorkItemID string                 `json:"work_item_id"`
	State      string                 `json:"state" doc:"Nexus's job state, or submitting or submit_failed"`
	Ended      bool                   `json:"ended" doc:"Nothing runs any more"`
	Succeeded  bool                   `json:"succeeded" doc:"Every command succeeded"`
	Error      string                 `json:"error,omitempty"`
	Commit     string                 `json:"commit"`
	WebURL     string                 `json:"web_url,omitempty" doc:"The job's page in Nexus"`
	Artifacts  []domain.NexusArtifact `json:"artifacts"`
	CreatedAt  time.Time              `json:"created_at"`
	UpdatedAt  time.Time              `json:"updated_at"`
}

func workerJobToResponse(j *domain.NexusJob) workerJobResponse {
	arts := j.Artifacts
	if arts == nil {
		arts = []domain.NexusArtifact{}
	}
	return workerJobResponse{
		JobID: j.JobID, WorkItemID: j.WorkItemID, State: j.State,
		Ended: workflow.WorkerJobEnded(j), Succeeded: j.State == domain.NexusJobDone,
		Error: j.Error, Commit: j.Commit, WebURL: j.WebURL, Artifacts: arts,
		CreatedAt: j.CreatedAt, UpdatedAt: j.UpdatedAt,
	}
}

func workerJobsToResponse(jobs []*domain.NexusJob) []workerJobResponse {
	out := make([]workerJobResponse, 0, len(jobs))
	for _, j := range jobs {
		out = append(out, workerJobToResponse(j))
	}
	return out
}

type runWorkerJobInput struct {
	ID   string `path:"id" doc:"Work item ID"`
	Body runWorkerJobBody
}

type workerJobOutput struct {
	Body workerJobResponse
}

type workerJobListOutput struct {
	Body []workerJobResponse
}

type getWorkerJobInput struct {
	ID          string `path:"id" doc:"Work item ID"`
	JobID       string `path:"job_id" doc:"Job ID"`
	WaitSeconds int    `query:"wait_seconds" minimum:"0" maximum:"50" doc:"Answer when the job has ended, or after this many seconds"`
}

type workerJobLogInput struct {
	ID    string `path:"id" doc:"Work item ID"`
	JobID string `path:"job_id" doc:"Job ID"`
	Step  string `query:"step" doc:"Step name or number from 1 (default: the running or latest step)"`
	Tail  int    `query:"tail" default:"200" minimum:"0" maximum:"100000" doc:"Return the last N lines (0 = everything Nexus serves)"`
}

type workerJobArtifactInput struct {
	ID    string `path:"id" doc:"Work item ID"`
	JobID string `path:"job_id" doc:"Job ID"`
	Name  string `query:"name" required:"true" doc:"The artifact's name, as the job lists it"`
}

// registerWorkerJobRoutes registers the jobs that an item's own worker runs.
// Running one is for that worker only (see workflow.RunWorkerJob); whoever may
// read the item may read its jobs.
func registerWorkerJobRoutes(api huma.API, svc *workflow.Service, authz *AuthzService) {
	mayRead := func(ctx context.Context, itemID string) error {
		return requireAuthz(ctx, authz, "work_item:read", authz.ResolveWorkItemProject(ctx, itemID))
	}

	huma.Register(api, huma.Operation{
		OperationID:   "run-worker-job",
		Method:        http.MethodPost,
		Path:          "/v1/items/{id}/jobs",
		Summary:       "Run commands as a Nexus job on a pushed commit, as the item's own worker",
		Description:   "Only for the item's current worker. Flow submits the job with its own Nexus key; the job gets nothing of the worker's environment.",
		Tags:          []string{"Workers"},
		DefaultStatus: http.StatusCreated,
		Middlewares:   huma.Middlewares{withResponseController},
	}, func(ctx context.Context, input *runWorkerJobInput) (*workerJobOutput, error) {
		if err := requireAuthz(ctx, authz, policy.CapWorkItemTransition, authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		extendDeadlines(ctx, workflow.WorkerJobSubmitBudget)
		b := input.Body
		j, err := svc.RunWorkerJob(ctx, workflow.WorkerJobRequest{
			WorkItemID: input.ID, CallerIDs: callerIDs(ctx), SpawnAttemptID: b.SpawnAttemptID,
			Commit: b.Commit, Branch: b.Branch, Commands: b.Commands, Env: b.Env, Profile: b.Profile, Large: b.Large,
		})
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &workerJobOutput{Body: workerJobToResponse(j)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "list-worker-jobs",
		Method:      http.MethodGet,
		Path:        "/v1/items/{id}/jobs",
		Summary:     "List the Nexus jobs the item's workers ran, oldest first",
		Description: "The states are the last ones Flow heard of; get a job for its current one.",
		Tags:        []string{"Workers"},
	}, func(ctx context.Context, input *WorkerItemInput) (*workerJobListOutput, error) {
		if err := mayRead(ctx, input.ID); err != nil {
			return nil, err
		}
		jobs, err := svc.ListWorkerJobs(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &workerJobListOutput{Body: workerJobsToResponse(jobs)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-worker-job",
		Method:      http.MethodGet,
		Path:        "/v1/items/{id}/jobs/{job_id}",
		Summary:     "Get a job of the item's worker, optionally waiting for it to end",
		Tags:        []string{"Workers"},
		Middlewares: huma.Middlewares{withResponseController},
	}, func(ctx context.Context, input *getWorkerJobInput) (*workerJobOutput, error) {
		if err := mayRead(ctx, input.ID); err != nil {
			return nil, err
		}
		wait := time.Duration(input.WaitSeconds) * time.Second
		extendDeadlines(ctx, wait+workflow.WorkerJobReadBudget)
		j, err := svc.GetWorkerJob(ctx, input.ID, input.JobID, wait)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &workerJobOutput{Body: workerJobToResponse(j)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-worker-job-log",
		Method:      http.MethodGet,
		Path:        "/v1/items/{id}/jobs/{job_id}/log",
		Summary:     "Read the log of a job of the item's worker, also while it runs",
		Description: "404 while the job has no output yet.",
		Tags:        []string{"Workers"},
		Responses: map[string]*huma.Response{
			"200": {Description: "Log text", Content: map[string]*huma.MediaType{"text/plain": {}}},
		},
		Middlewares: huma.Middlewares{withResponseController},
	}, func(ctx context.Context, input *workerJobLogInput) (*huma.StreamResponse, error) {
		if err := mayRead(ctx, input.ID); err != nil {
			return nil, err
		}
		extendDeadlines(ctx, workflow.WorkerJobSubmitBudget)
		l, err := svc.WorkerJobLog(ctx, input.ID, input.JobID, input.Step, input.Tail)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &huma.StreamResponse{Body: func(hctx huma.Context) {
			hctx.SetHeader("Content-Type", "text/plain; charset=utf-8")
			hctx.SetHeader("Cache-Control", "no-store")
			hctx.SetHeader("X-Output-Truncated", strconv.FormatBool(l.Truncated))
			_, _ = io.WriteString(hctx.BodyWriter(), l.Text)
		}}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-worker-job-artifact",
		Method:      http.MethodGet,
		Path:        "/v1/items/{id}/jobs/{job_id}/artifact",
		Summary:     "Download an artifact of a job of the item's worker",
		Description: ArtifactSHA256Header + " is the checksum Nexus recorded.",
		Tags:        []string{"Workers"},
		Responses: map[string]*huma.Response{
			"200": {Description: "The file", Content: map[string]*huma.MediaType{"application/octet-stream": {}}},
		},
		Middlewares: huma.Middlewares{withResponseController},
	}, func(ctx context.Context, input *workerJobArtifactInput) (*huma.StreamResponse, error) {
		if err := mayRead(ctx, input.ID); err != nil {
			return nil, err
		}
		extendDeadlines(ctx, workerJobArtifactTimeout)
		a, rc, err := svc.OpenWorkerJobArtifact(ctx, input.ID, input.JobID, input.Name)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &huma.StreamResponse{Body: func(hctx huma.Context) {
			defer rc.Close()
			// Built from the branch's code: never shown as a page of Flow.
			hctx.SetHeader("Content-Type", "application/octet-stream")
			hctx.SetHeader("Content-Disposition", "attachment")
			hctx.SetHeader("X-Content-Type-Options", "nosniff")
			hctx.SetHeader("Content-Length", strconv.FormatInt(a.Bytes, 10))
			hctx.SetHeader(ArtifactSHA256Header, a.SHA256)
			if _, err := io.Copy(hctx.BodyWriter(), rc); err != nil {
				log.Debug("worker job artifact copy", "job", input.JobID, "err", err)
			}
		}}, nil
	})
}
