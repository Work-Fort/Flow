// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// mcpJobMaxWait keeps a waiting tool call well below the server's write
// timeout, which MCP calls cannot extend.
const mcpJobMaxWait = 10 * time.Second

// registerWorkerJobTools registers the MCP form of /v1/items/{id}/jobs.
func registerWorkerJobTools(s *server.MCPServer, deps MCPDeps) {
	mayRead := func(ctx context.Context, itemID string) error {
		return deps.Authz.Authorize(ctx, "work_item:read", deps.Authz.ResolveWorkItemProject(ctx, itemID))
	}
	viewer := func(ctx context.Context, itemID string) (domain.JobViewer, error) {
		if err := mayRead(ctx, itemID); err != nil {
			return domain.JobViewer{}, err
		}
		return deps.Authz.jobViewer(ctx)
	}
	s.AddTool(
		mcp.NewTool("run_worker_job",
			mcp.WithDescription("Run commands (builds, tests) as one Nexus job on a pushed commit. Only for the work item's own current worker. Returns the job without waiting for it; follow it with get_worker_job."),
			mcp.WithString("id", mcp.Required(), mcp.Description("The caller's own work item (FLOW_WORK_ITEM_ID)")),
			mcp.WithArray("commands", mcp.Required(), mcp.WithStringItems(), mcp.Description("Shell commands, run in order in one job from the root of the checkout; it stops at the first that fails")),
			mcp.WithString("commit", mcp.Required(), mcp.Description("Full SHA of HEAD. It must be the tip of the branch in Combine: push first")),
			mcp.WithString("branch", mcp.Description("The pushed branch (default: the item's combine_branch)")),
			mcp.WithObject("env", mcp.Description("Variables for the job, strings only. Not for secrets: Nexus shows them with the job")),
			mcp.WithString("profile", mcp.Description("One of the instance's job_profiles (default: the first)")),
			mcp.WithBoolean("large", mcp.Description("Use the profile's larger size")),
			mcp.WithString("spawn_attempt_id", mcp.Description("The worker's FLOW_SPAWN_ATTEMPT_ID")),
			mcp.WithString("idempotency_key", mcp.Description("A key of your own for this job. Repeat the call with the same key and arguments when it got no answer: it returns the job instead of starting another")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			id := req.GetString("id", "")
			if err := deps.Authz.Authorize(ctx, policy.CapWorkItemTransition, deps.Authz.ResolveWorkItemProject(ctx, id)); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			var env map[string]string
			if v, ok := req.GetArguments()["env"]; ok {
				raw, err := json.Marshal(v)
				if err == nil {
					err = json.Unmarshal(raw, &env)
				}
				if err != nil {
					return mcp.NewToolResultError("env must be an object of strings"), nil
				}
			}
			commands, err := req.RequireStringSlice("commands")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			j, err := deps.Svc.RunWorkerJob(ctx, workerJobRequest(ctx, id, &flowv1.RunWorkerJobRequest{
				Commands: commands, Commit: req.GetString("commit", ""), Branch: req.GetString("branch", ""), Env: env,
				Profile: req.GetString("profile", ""), Large: req.GetBool("large", false),
				SpawnAttemptId: req.GetString("spawn_attempt_id", ""), IdempotencyKey: req.GetString("idempotency_key", ""),
			}))
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return protoResult(workerJobToProto(j))
		},
	)
	s.AddTool(
		mcp.NewTool("cancel_worker_job",
			mcp.WithDescription("Cancel a job that you started with run_worker_job, for example after pushing a newer commit. Only for the work item's own current worker, and only for jobs of the same attempt. A running job may still show as running in the answer; follow it with get_worker_job. A job that has ended is returned as it is."),
			mcp.WithString("id", mcp.Required(), mcp.Description("The caller's own work item (FLOW_WORK_ITEM_ID)")),
			mcp.WithString("job_id", mcp.Required(), mcp.Description("Job ID")),
			mcp.WithString("spawn_attempt_id", mcp.Required(), mcp.Description("The worker's FLOW_SPAWN_ATTEMPT_ID")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			id := req.GetString("id", "")
			if err := deps.Authz.Authorize(ctx, policy.CapWorkItemTransition, deps.Authz.ResolveWorkItemProject(ctx, id)); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			j, err := deps.Svc.CancelWorkerJob(ctx, workflow.CancelWorkerJobRequest{
				WorkItemID: id, JobID: req.GetString("job_id", ""), CallerIDs: callerIDs(ctx), SpawnAttemptID: req.GetString("spawn_attempt_id", ""),
			})
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return protoResult(workerJobToProto(j))
		},
	)
	s.AddTool(
		mcp.NewTool("list_worker_jobs",
			mcp.WithDescription("List the Nexus jobs a work item's workers ran, oldest first."),
			mcp.WithString("id", mcp.Required(), mcp.Description("Work item ID")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			id := req.GetString("id", "")
			if err := mayRead(ctx, id); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			jobs, err := deps.Svc.ListWorkerJobs(ctx, id)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return protoResult(workerJobsToProto(jobs))
		},
	)
	s.AddTool(
		mcp.NewTool("get_worker_job",
			mcp.WithDescription("Get the progress and outcome of a job of a work item's worker. For its error, artifacts and everything else, use get_worker_job_details. To wait minutes for a job, use flow jobs wait instead."),
			mcp.WithString("id", mcp.Required(), mcp.Description("Work item ID")),
			mcp.WithString("job_id", mcp.Required(), mcp.Description("Job ID")),
			mcp.WithNumber("wait_seconds", mcp.Description("Answer when the job has ended, or after this many seconds (at most 10)")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			id := req.GetString("id", "")
			if err := mayRead(ctx, id); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			wait := min(max(req.GetInt("wait_seconds", 0), 0), int(mcpJobMaxWait/time.Second))
			j, err := deps.Svc.GetWorkerJob(ctx, id, req.GetString("job_id", ""), time.Duration(wait)*time.Second)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return protoResult(workerJobToProto(j))
		},
	)
	s.AddTool(
		mcp.NewTool("get_worker_job_log",
			mcp.WithDescription("Read the end of the log of a Nexus job of a work item, also while it runs. Needs access to the job itself, which Nexus checks. Returns {text, truncated}."),
			mcp.WithString("id", mcp.Required(), mcp.Description("Work item ID")),
			mcp.WithString("job_id", mcp.Required(), mcp.Description("Job ID")),
			mcp.WithString("step", mcp.Description("Step name or number from 1 (default: the running or latest step)")),
			mcp.WithNumber("tail", mcp.Description("Number of lines (default 200)")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			id := req.GetString("id", "")
			v, err := viewer(ctx, id)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			tail := req.GetInt("tail", 200)
			if tail < 1 {
				return mcp.NewToolResultError("tail must be at least 1"), nil
			}
			l, err := deps.Svc.JobLog(ctx, v, id, req.GetString("job_id", ""), req.GetString("step", ""), tail)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return jsonResult(l)
		},
	)
	s.AddTool(
		mcp.NewTool("get_worker_job_details",
			mcp.WithDescription("Get a Nexus job of a work item with its error, steps and artifacts, as Nexus shows it to you. Needs access to the job itself, which Nexus checks."),
			mcp.WithString("id", mcp.Required(), mcp.Description("Work item ID")),
			mcp.WithString("job_id", mcp.Required(), mcp.Description("Job ID")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			id := req.GetString("id", "")
			v, err := viewer(ctx, id)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			raw, err := deps.Svc.JobDetails(ctx, v, id, req.GetString("job_id", ""))
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return mcp.NewToolResultText(string(raw)), nil
		},
	)
	s.AddTool(
		mcp.NewTool("get_worker_job_artifact_link",
			mcp.WithDescription("Get a short-lived download link to an artifact of a Nexus job of a work item: {name, sha256, bytes, url, expires_at}. Needs access to the job itself, which Nexus checks. Whoever has the URL can download the file: never post or store it."),
			mcp.WithString("id", mcp.Required(), mcp.Description("Work item ID")),
			mcp.WithString("job_id", mcp.Required(), mcp.Description("Job ID")),
			mcp.WithString("name", mcp.Required(), mcp.Description("The artifact's name, as get_worker_job_details lists it")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			id := req.GetString("id", "")
			v, err := viewer(ctx, id)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			l, err := deps.Svc.JobArtifactLink(ctx, v, id, req.GetString("job_id", ""), req.GetString("name", ""))
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return protoResult(artifactLinkToProto(l))
		},
	)
}
