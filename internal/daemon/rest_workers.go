// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/charmbracelet/log"
	"github.com/danielgtaylor/huma/v2"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// Default and maximum number of log lines a worker logs request returns.
const (
	defaultWorkerLogTail = 200
	maxWorkerLogTail     = 10000
)

type ListWorkersInput struct {
	InstanceID string `query:"instance_id" doc:"Only workers of this workflow instance"`
}

type WorkerListOutput struct {
	Body []workflow.WorkerInfo
}

type WorkerItemInput struct {
	ID string `path:"id" doc:"Work item ID"`
}

type WorkerInfoOutput struct {
	Body *workflow.WorkerInfo
}

type WorkerRunsOutput struct {
	Body []*domain.WorkerRun
}

type WorkerLogsInput struct {
	ID     string `path:"id" doc:"Work item ID"`
	Tail   int    `query:"tail" default:"200" minimum:"0" maximum:"10000" doc:"Return the last N lines (0 = runtime default)"`
	Follow bool   `query:"follow" doc:"Keep streaming new output (live logs only)"`
}

type WorkerActionOutput struct {
	Body *workflow.WorkerActionResult
}

// WorkerLogSourceHeader tells whether logs are live or a snapshot Flow saved.
const WorkerLogSourceHeader = "X-Flow-Log-Source"

// WorkerLogSavedAtHeader tells when Flow saved a snapshot (RFC 3339).
const WorkerLogSavedAtHeader = "X-Flow-Log-Saved-At"

// WorkerLogEndedHeader tells how the worker of a snapshot ended: crashed or
// normal.
const WorkerLogEndedHeader = "X-Flow-Log-Worker-Ended"

func registerWorkerRoutes(api huma.API, svc *workflow.Service, authz *AuthzService) {
	huma.Register(api, huma.Operation{
		OperationID: "list-workers",
		Method:      http.MethodGet,
		Path:        "/v1/workers",
		Summary:     "List ephemeral workers",
		Description: "Workers of work items in a worker step of a runtime-enabled instance, limited to projects the caller may read.",
		Tags:        []string{"Workers"},
	}, func(ctx context.Context, input *ListWorkersInput) (*WorkerListOutput, error) {
		if input.InstanceID != "" {
			if err := requireAuthz(ctx, authz, "work_item:read", authz.ResolveInstanceProject(ctx, input.InstanceID)); err != nil {
				return nil, err
			}
		}
		var authzErr error
		workers, err := svc.ListWorkers(ctx, workflow.ListWorkersFilter{
			InstanceID: input.InstanceID,
			Allow: func(inst *domain.WorkflowInstance) bool {
				err := authz.Authorize(ctx, "work_item:read", authz.ResolveProject(ctx, inst.ProjectID).In(inst))
				if err != nil && !errors.Is(err, domain.ErrPermissionDenied) {
					authzErr = err
				}
				return err == nil
			},
		})
		if err == nil {
			err = authzErr
		}
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &WorkerListOutput{Body: workers}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-work-item-worker",
		Method:      http.MethodGet,
		Path:        "/v1/items/{id}/worker",
		Summary:     "Inspect a work item's worker",
		Tags:        []string{"Workers"},
	}, func(ctx context.Context, input *WorkerItemInput) (*WorkerInfoOutput, error) {
		if err := requireAuthz(ctx, authz, "work_item:read", authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		info, err := svc.InspectItemWorker(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &WorkerInfoOutput{Body: info}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "list-work-item-worker-runs",
		Method:      http.MethodGet,
		Path:        "/v1/items/{id}/worker/runs",
		Summary:     "List every worker run of a work item",
		Description: "One record per started worker, oldest first, kept for as long as the item. outcome is running, handed_in, withdrawn (the item left its worker steps without a hand-in), stopped, timeout, crashed or unknown.",
		Tags:        []string{"Workers"},
	}, func(ctx context.Context, input *WorkerItemInput) (*WorkerRunsOutput, error) {
		if err := requireAuthz(ctx, authz, "work_item:read", authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		runs, err := svc.ItemWorkerRuns(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &WorkerRunsOutput{Body: runs}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-work-item-worker-logs",
		Method:      http.MethodGet,
		Path:        "/v1/items/{id}/worker/logs",
		Summary:     "Read a work item's worker logs",
		Description: "Live logs when the worker exists and the runtime serves them, otherwise the log tail Flow saved of the latest worker when it died or was removed, or shortly before if its logs were gone by then (" + WorkerLogSourceHeader + ": snapshot, " + WorkerLogSavedAtHeader + ": time, " + WorkerLogEndedHeader + ": crashed or normal). The log of a worker that ended normally is deleted 7 days after its item is closed. 404 when there is no log.",
		Tags:        []string{"Workers"},
		Responses: map[string]*huma.Response{
			"200": {Description: "Log text", Content: map[string]*huma.MediaType{"text/plain": {}}},
		},
	}, func(ctx context.Context, input *WorkerLogsInput) (*huma.StreamResponse, error) {
		if err := requireAuthz(ctx, authz, "work_item:read", authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		logs, err := svc.ItemWorkerLogs(ctx, input.ID, domain.WorkerLogsOpts{Tail: input.Tail, Follow: input.Follow})
		if errors.Is(err, domain.ErrLogsUnavailable) {
			return nil, huma.NewError(http.StatusNotFound, err.Error())
		}
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &huma.StreamResponse{Body: func(hctx huma.Context) {
			defer logs.Close()
			hctx.SetHeader("Content-Type", "text/plain; charset=utf-8")
			hctx.SetHeader(WorkerLogSourceHeader, logs.Source)
			if logs.SavedAt != nil {
				hctx.SetHeader(WorkerLogSavedAtHeader, logs.SavedAt.UTC().Format(time.RFC3339))
			}
			if logs.WorkerEnded != "" {
				hctx.SetHeader(WorkerLogEndedHeader, logs.WorkerEnded)
			}
			hctx.SetHeader("Cache-Control", "no-store")
			w := hctx.BodyWriter()
			if !input.Follow {
				if _, err := io.Copy(w, logs); err != nil {
					log.Debug("worker logs copy", "work_item", input.ID, "err", err)
				}
				return
			}
			copyFlushing(w, logs)
		}}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "restart-work-item-worker",
		Method:      http.MethodPost,
		Path:        "/v1/items/{id}/worker/restart",
		Summary:     "Replace a work item's worker with a fresh one",
		Tags:        []string{"Workers"},
	}, func(ctx context.Context, input *WorkerItemInput) (*WorkerActionOutput, error) {
		if err := requireAuthz(ctx, authz, "instance:write", authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		res, err := svc.RestartItemWorker(ctx, input.ID, resolveActorFromContext(ctx, ""))
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &WorkerActionOutput{Body: res}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "stop-work-item-worker",
		Method:      http.MethodPost,
		Path:        "/v1/items/{id}/worker/stop",
		Summary:     "Stop and remove a work item's worker without moving the item",
		Tags:        []string{"Workers"},
	}, func(ctx context.Context, input *WorkerItemInput) (*WorkerActionOutput, error) {
		if err := requireAuthz(ctx, authz, "instance:write", authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		res, err := svc.StopItemWorker(ctx, input.ID, resolveActorFromContext(ctx, ""))
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &WorkerActionOutput{Body: res}, nil
	})
}

// copyFlushing copies a followed log stream, flushing after every read so the
// client sees output as it arrives. The server's write timeout is lifted for
// the stream; it ends when the client disconnects or the runtime closes it.
func copyFlushing(w io.Writer, r io.Reader) {
	var rc *http.ResponseController
	if rw, ok := w.(http.ResponseWriter); ok {
		rc = http.NewResponseController(rw)
		_ = rc.SetWriteDeadline(time.Time{})
	}
	buf := make([]byte, 32*1024)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			if rc != nil {
				_ = rc.Flush()
			}
		}
		if err != nil {
			return
		}
	}
}
