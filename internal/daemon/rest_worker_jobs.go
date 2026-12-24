// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/charmbracelet/log"
	"github.com/danielgtaylor/huma/v2"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// ArtifactSHA256Header carries the checksum Nexus recorded of an artifact.
const ArtifactSHA256Header = "X-Flow-Artifact-Sha256"

// workerJobArtifactTimeout bounds the download of one artifact.
const workerJobArtifactTimeout = 30 * time.Minute

func workerJobToProto(j *domain.NexusJob) *flowv1.WorkerJob {
	out := &flowv1.WorkerJob{
		JobId: j.JobID, WorkItemId: j.WorkItemID, State: j.State,
		Ended: workflow.WorkerJobEnded(j), Succeeded: j.State == domain.NexusJobDone,
		Error: j.Error, Commit: j.Commit, WebUrl: j.WebURL, Profile: j.Profile, ArtifactsKnown: j.ArtifactsKnown,
		CreatedAt: timestamppb.New(j.CreatedAt), UpdatedAt: timestamppb.New(j.UpdatedAt),
	}
	for _, a := range j.Artifacts {
		out.Artifacts = append(out.Artifacts, &flowv1.JobArtifact{Name: a.Name, Bytes: a.Bytes, Sha256: a.SHA256})
	}
	return out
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
	ContentType string `header:"Content-Type"`
	Body        []byte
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
