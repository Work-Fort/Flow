// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	nexusv1 "github.com/Work-Fort/Proto/gen/go/workfort/nexus/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/danielgtaylor/huma/v2"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// workerJobToProto is the summary of j: whoever may read the item sees it. Details
// only come from Nexus, for the viewer (see registerJobDetailRoutes).
func workerJobToProto(j *domain.NexusJob) *flowv1.WorkerJob {
	sum := j.Summary()
	return &flowv1.WorkerJob{
		JobId: sum.JobID, WorkItemId: sum.WorkItemID, State: sum.State, Ended: sum.Ended, Succeeded: sum.Succeeded,
		CreatedAt: timestamppb.New(sum.CreatedAt), UpdatedAt: timestamppb.New(sum.UpdatedAt),
	}
}

func artifactLinkToProto(l *domain.NexusArtifactLink) *nexusv1.DelegatedJobArtifactLinkResponse {
	return &nexusv1.DelegatedJobArtifactLinkResponse{Name: l.Name, Sha256: l.SHA256, Bytes: l.Bytes, Url: l.URL, ExpiresAt: timestamppb.New(l.ExpiresAt)}
}

func workerJobsToProto(jobs []*domain.NexusJob) *flowv1.ListWorkerJobsResponse {
	out := &flowv1.ListWorkerJobsResponse{}
	for _, j := range jobs {
		out.Jobs = append(out.Jobs, workerJobToProto(j))
	}
	return out
}

// workerJobRequest is req as a call of the authenticated caller for itemID.
func workerJobRequest(ctx context.Context, itemID string, req *flowv1.RunWorkerJobRequest) workflow.WorkerJobRequest {
	return workflow.WorkerJobRequest{
		WorkItemID: itemID, CallerIDs: callerIDs(ctx), SpawnAttemptID: req.GetSpawnAttemptId(),
		Commit: req.GetCommit(), Branch: req.GetBranch(), Commands: req.GetCommands(), Env: req.GetEnv(),
		Profile: req.GetProfile(), Large: req.GetLarge(), IdempotencyKey: req.GetIdempotencyKey(),
	}
}

type runWorkerJobInput struct {
	ID      string `path:"id" doc:"Work item ID"`
	RawBody []byte `contentType:"application/json"`
}

// workerJobOutput is a workfort.flow.v1 message as ProtoJSON.
type workerJobOutput struct {
	ContentType  string `header:"Content-Type"`
	CacheControl string `header:"Cache-Control"`
	Body         []byte
}

func newWorkerJobOutput(m proto.Message) (*workerJobOutput, error) {
	body, err := wire.Marshal(m)
	if err != nil {
		return nil, err
	}
	return &workerJobOutput{ContentType: "application/json", Body: body}, nil
}

type getWorkerJobInput struct {
	ID          string `path:"id" doc:"Work item ID"`
	JobID       string `path:"job_id" doc:"Job ID"`
	WaitSeconds int    `query:"wait_seconds" minimum:"0" maximum:"50" doc:"Answer when the job has ended, or after this many seconds"`
}

type cancelWorkerJobInput struct {
	ID             string `path:"id" doc:"Work item ID"`
	JobID          string `path:"job_id" doc:"Job ID"`
	SpawnAttemptID string `query:"spawn_attempt_id" required:"true" doc:"The worker's FLOW_SPAWN_ATTEMPT_ID"`
}

type jobDetailsInput struct {
	ID    string `path:"id" doc:"Work item ID"`
	JobID string `path:"job_id" doc:"Job ID"`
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
	Name  string `query:"name" required:"true" doc:"The artifact's name, as the job's details list it"`
}

// registerWorkerJobRoutes registers the jobs that an item's own worker runs.
// Running and cancelling one is for that worker only (see workflow.RunWorkerJob
// and CancelWorkerJob); whoever may
// read the item sees the progress and outcome of its jobs, and nothing else.
func registerWorkerJobRoutes(api huma.API, svc *workflow.Service, authz *AuthzService) {
	mayRead := func(ctx context.Context, itemID string) error {
		return requireAuthz(ctx, authz, "work_item:read", authz.ResolveWorkItemProject(ctx, itemID))
	}

	responses := func(status, message string) map[string]*huma.Response {
		return map[string]*huma.Response{status: {
			Description: "workfort.flow.v1." + message + " as ProtoJSON: empty and false fields are left out",
			Content:     map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{Type: huma.TypeObject}}},
		}}
	}

	huma.Register(api, huma.Operation{
		OperationID: "run-worker-job",
		Method:      http.MethodPost,
		Path:        "/v1/items/{id}/jobs",
		Summary:     "Run commands as a Nexus job on a pushed commit, as the item's own worker",
		Description: "The body is a workfort.flow.v1.RunWorkerJobRequest as ProtoJSON. Only for the item's current worker. Flow submits the job with its own Nexus key; " +
			"the job gets nothing of the worker's environment. A request that repeats an idempotency_key returns the first one's job, or 409 if it asks for something else.",
		Tags:          []string{"Workers"},
		DefaultStatus: http.StatusCreated,
		Responses:     responses("201", "WorkerJob"),
		// The Proto decoder checks the body.
		SkipValidateBody: true,
		Middlewares:      huma.Middlewares{withResponseController},
	}, func(ctx context.Context, input *runWorkerJobInput) (*workerJobOutput, error) {
		if err := requireAuthz(ctx, authz, policy.CapWorkItemTransition, authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		extendDeadlines(ctx, workflow.WorkerJobSubmitBudget)
		var req flowv1.RunWorkerJobRequest
		if err := wire.Unmarshal(input.RawBody, &req); err != nil {
			return nil, huma.Error400BadRequest("request body is not a RunWorkerJobRequest: " + err.Error())
		}
		j, err := svc.RunWorkerJob(ctx, workerJobRequest(ctx, input.ID, &req))
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return newWorkerJobOutput(workerJobToProto(j))
	})

	huma.Register(api, huma.Operation{
		OperationID: "list-worker-jobs",
		Method:      http.MethodGet,
		Path:        "/v1/items/{id}/jobs",
		Summary:     "List the Nexus jobs the item's workers ran, oldest first",
		Description: "The states are the last ones Flow heard of; get a job for its current one.",
		Tags:        []string{"Workers"},
		Responses:   responses("200", "ListWorkerJobsResponse"),
	}, func(ctx context.Context, input *WorkerItemInput) (*workerJobOutput, error) {
		if err := mayRead(ctx, input.ID); err != nil {
			return nil, err
		}
		jobs, err := svc.ListWorkerJobs(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return newWorkerJobOutput(workerJobsToProto(jobs))
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-worker-job",
		Method:      http.MethodGet,
		Path:        "/v1/items/{id}/jobs/{job_id}",
		Summary:     "Get a job of the item's worker, optionally waiting for it to end",
		Tags:        []string{"Workers"},
		Responses:   responses("200", "WorkerJob"),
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
		return newWorkerJobOutput(workerJobToProto(j))
	})

	huma.Register(api, huma.Operation{
		OperationID: "cancel-worker-job",
		Method:      http.MethodPost,
		Path:        "/v1/items/{id}/jobs/{job_id}/cancel",
		Summary:     "Cancel a job, as the worker that started it",
		Description: "Only for the item's current worker, and only for jobs that the same attempt started. A pending job is cancelled at once. " +
			"A running one may still show as running in the answer; get the job to see it end. A job that has ended is returned as it is.",
		Tags:        []string{"Workers"},
		Responses:   responses("200", "WorkerJob"),
		Middlewares: huma.Middlewares{withResponseController},
	}, func(ctx context.Context, input *cancelWorkerJobInput) (*workerJobOutput, error) {
		if err := requireAuthz(ctx, authz, policy.CapWorkItemTransition, authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		extendDeadlines(ctx, workflow.WorkerJobSubmitBudget)
		j, err := svc.CancelWorkerJob(ctx, workflow.CancelWorkerJobRequest{
			WorkItemID: input.ID, JobID: input.JobID, CallerIDs: callerIDs(ctx), SpawnAttemptID: input.SpawnAttemptID,
		})
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return newWorkerJobOutput(workerJobToProto(j))
	})

	registerJobDetailRoutes(api, svc, authz, mayRead)
	registerWorkerToolVMRoute(api, svc, authz)
}

// registerJobDetailRoutes registers what needs access to a job itself: Nexus
// checks the caller's own on every request, against the project the job was
// submitted for. Flow's access never counts, and there is no other way to the
// data when Nexus refuses. They are for every Nexus job of the item, also those of
// its transitions.
func registerJobDetailRoutes(api huma.API, svc *workflow.Service, authz *AuthzService, mayRead func(context.Context, string) error) {
	viewer := func(ctx context.Context, itemID string) (domain.JobViewer, error) {
		if err := mayRead(ctx, itemID); err != nil {
			return domain.JobViewer{}, err
		}
		v, err := authz.jobViewer(ctx)
		if err != nil {
			return v, mapDomainErr(err)
		}
		extendDeadlines(ctx, workflow.WorkerJobSubmitBudget)
		return v, nil
	}
	const access = "Nexus checks that the caller may read the job itself; reading the work item is not enough. 403 for everyone else, " +
		"for a restricted or project-scoped credential, and for a job without a recorded project."
	answer := func(message string) map[string]*huma.Response {
		return map[string]*huma.Response{"200": {
			Description: "workfort.nexus.v1." + message + " as ProtoJSON",
			Content:     map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{Type: huma.TypeObject}}},
		}}
	}

	huma.Register(api, huma.Operation{
		OperationID: "get-job-details",
		Method:      http.MethodGet,
		Path:        "/v1/items/{id}/jobs/{job_id}/details",
		Summary:     "Get a Nexus job of the item as Nexus shows it to the caller",
		Description: access,
		Tags:        []string{"Workers"},
		Responses:   answer("Job"),
		Middlewares: huma.Middlewares{withResponseController},
	}, func(ctx context.Context, input *jobDetailsInput) (*workerJobOutput, error) {
		v, err := viewer(ctx, input.ID)
		if err != nil {
			return nil, err
		}
		raw, err := svc.JobDetails(ctx, v, input.ID, input.JobID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		var j nexusv1.Job
		if err := wire.Unmarshal(raw, &j); err != nil {
			return nil, mapDomainErr(fmt.Errorf("%w: Nexus's answer is not a job", domain.ErrRuntimeUnavailable))
		}
		out, err := newWorkerJobOutput(&j)
		if err != nil {
			return nil, err
		}
		out.CacheControl = "no-store"
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-worker-job-log",
		Method:      http.MethodGet,
		Path:        "/v1/items/{id}/jobs/{job_id}/log",
		Summary:     "Read the log of a Nexus job of the item, also while it runs",
		Description: access + " Also 403 while the job has no output yet: Nexus doesn't tell that apart.",
		Tags:        []string{"Workers"},
		Responses: map[string]*huma.Response{
			"200": {Description: "Log text", Content: map[string]*huma.MediaType{"text/plain": {}}},
		},
		Middlewares: huma.Middlewares{withResponseController},
	}, func(ctx context.Context, input *workerJobLogInput) (*huma.StreamResponse, error) {
		v, err := viewer(ctx, input.ID)
		if err != nil {
			return nil, err
		}
		l, err := svc.JobLog(ctx, v, input.ID, input.JobID, input.Step, input.Tail)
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
		Summary:     "Get a short-lived link to an artifact of a Nexus job of the item, straight to its storage",
		Description: access + " Flow never serves the file itself. Whoever has the URL can download the file until expires_at, so treat it like a password. Ask again for a new one.",
		Tags:        []string{"Workers"},
		Responses:   answer("DelegatedJobArtifactLinkResponse"),
		Middlewares: huma.Middlewares{withResponseController},
	}, func(ctx context.Context, input *workerJobArtifactInput) (*workerJobOutput, error) {
		v, err := viewer(ctx, input.ID)
		if err != nil {
			return nil, err
		}
		l, err := svc.JobArtifactLink(ctx, v, input.ID, input.JobID, input.Name)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		out, err := newWorkerJobOutput(artifactLinkToProto(l))
		if err != nil {
			return nil, err
		}
		out.CacheControl = "no-store"
		return out, nil
	})
}
