// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	nexusv1 "github.com/Work-Fort/Proto/gen/go/workfort/nexus/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	flowclient "github.com/Work-Fort/Flow/pkg/client"
)

const (
	// jobPollWait is how long Flow holds one request that waits for a job.
	jobPollWait = 50 * time.Second
	// jobRequestTimeout is longer than Flow takes to answer such a request.
	jobRequestTimeout = jobPollWait + 40*time.Second
	// maxJobReadFailures is how many times in a row reading a job may fail
	// before the wait ends.
	maxJobReadFailures = 5
	// maxJobSubmits is how many times a job is submitted before giving up.
	maxJobSubmits = 3
)

// jobRetryDelay is the pause after a failed submit or read of a job.
var jobRetryDelay = 5 * time.Second

func newJobsCmd() *cobra.Command {
	opts := &cliOptions{}
	var item string
	cmd := &cobra.Command{
		Use:   "jobs",
		Short: "Run builds and tests of your own work item as Nexus jobs (workers)",
		Long: `Run builds and tests of your own work item as Nexus jobs.

For workers that Flow started: Flow submits the job with its own Nexus key. The
work item is $FLOW_WORK_ITEM_ID unless --item names another one, whose jobs can
only be read. A worker can also cancel the jobs that it started.

Whoever may read the work item sees a job's progress and outcome. Its details,
log and artifacts need access to the job itself, which Nexus checks each time.`,
	}
	opts.bindPersistentFlags(cmd)
	cmd.PersistentFlags().StringVar(&item, "item", "", "Work item (default $FLOW_WORK_ITEM_ID)")
	itemID := func() (string, error) {
		id := strings.TrimSpace(item)
		if id == "" {
			id = strings.TrimSpace(os.Getenv("FLOW_WORK_ITEM_ID"))
		}
		if id == "" {
			return "", errors.New("no work item: set FLOW_WORK_ITEM_ID or give --item")
		}
		return id, nil
	}
	cmd.AddCommand(newJobsRunCmd(opts, itemID), newJobsListCmd(opts, itemID), newJobsGetCmd(opts, itemID), newJobsDetailsCmd(opts, itemID),
		newJobsWaitCmd(opts, itemID), newJobsCancelCmd(opts, itemID), newJobsLogsCmd(opts, itemID), newJobsArtifactsCmd(opts, itemID))
	return cmd
}

type itemIDFunc func() (string, error)

// jobWaitFlags are the flags of the commands that wait for a job.
type jobWaitFlags struct {
	timeout time.Duration
	tail    int
}

func (f *jobWaitFlags) bind(cmd *cobra.Command) {
	cmd.Flags().DurationVar(&f.timeout, "timeout", time.Hour, "Stop waiting after this time; the job goes on")
	cmd.Flags().IntVar(&f.tail, "tail", 100, "Lines of the log to print when the job has ended (0 = none)")
}

func newJobsRunCmd(opts *cliOptions, itemID itemIDFunc) *cobra.Command {
	var (
		req    flowv1.RunWorkerJobRequest
		env    []string
		detach bool
		wait   jobWaitFlags
	)
	cmd := &cobra.Command{
		Use:   "run <command>...",
		Short: "Run commands in one job on the pushed HEAD, and wait for the result",
		Long: `Run shell commands as one Nexus job, and wait for the result.

Each argument is one shell command, so quote it. They run in order from the root
of the checkout, and the job stops at the first that fails. Commands whose
outputs you compare belong in one job.

The job builds HEAD of the current git repository, which must be pushed: it must
be the tip of the branch in Combine. Uncommitted changes are not in the job.

The job gets nothing of your environment, only what its profile sets and --env
gives. Commands and variables are shown with the job in Nexus: put no secrets in
them.

The command fails when the job does. A job can take long, so run this in the
background, or use --detach and "flow jobs wait".`,
		Example: `  flow jobs run 'go vet ./...' 'go test ./...'
  flow jobs run --large --env GOFLAGS=-race 'go test ./...'
  flow jobs run --profile web --detach 'pnpm install' 'pnpm test'`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			id, err := itemID()
			if err != nil {
				return err
			}
			req.Commands = args
			req.SpawnAttemptId = os.Getenv("FLOW_SPAWN_ATTEMPT_ID")
			for _, kv := range env {
				k, v, ok := strings.Cut(kv, "=")
				if !ok {
					return fmt.Errorf("--env %s: write NAME=value", k)
				}
				if req.Env == nil {
					req.Env = map[string]string{}
				}
				req.Env[k] = v
			}
			if err := fillFromGit(c, &req); err != nil {
				return err
			}
			client, err := opts.apiClientTimeout(c, jobRequestTimeout)
			if err != nil {
				return err
			}
			req.IdempotencyKey = rand.Text()
			j, err := submitJob(c, client, id, &req)
			if err != nil {
				return err
			}
			if detach {
				if opts.JSON {
					return writeProtoJSON(c.OutOrStdout(), j)
				}
				_, err = fmt.Fprintf(c.OutOrStdout(), "%s submitted (%s)\nWait for it with: flow jobs wait %s\n", j.JobId, j.State, j.JobId)
				return err
			}
			return waitForJob(c, opts, client, id, j, wait)
		},
	}
	cmd.Flags().StringVar(&req.Profile, "profile", "", "One of the instance's job_profiles (default: the first)")
	cmd.Flags().BoolVar(&req.Large, "large", false, "Use the profile's larger size")
	cmd.Flags().StringArrayVar(&env, "env", nil, "Variable for the job, NAME=value (repeatable). Not for secrets")
	cmd.Flags().StringVar(&req.Branch, "branch", "", "The pushed branch in Combine (default: the current branch)")
	cmd.Flags().StringVar(&req.Commit, "commit", "", "Commit to build (default: HEAD)")
	cmd.Flags().BoolVar(&detach, "detach", false, "Print the job's ID and don't wait")
	wait.bind(cmd)
	return cmd
}

// submitJob submits a job, and again when it got no answer or a server error.
// The request's idempotency key keeps that from starting a second job.
func submitJob(c *cobra.Command, client *flowclient.APIClient, itemID string, req *flowv1.RunWorkerJobRequest) (*flowv1.WorkerJob, error) {
	for try := 1; ; try++ {
		j, err := client.RunWorkerJob(c.Context(), itemID, req)
		var apiErr *flowclient.APIError
		if err == nil || c.Context().Err() != nil || try == maxJobSubmits ||
			(errors.As(err, &apiErr) && apiErr.StatusCode < http.StatusInternalServerError) {
			return j, err
		}
		_, _ = fmt.Fprintf(c.ErrOrStderr(), "job not submitted, trying again: %v\n", err)
		select {
		case <-c.Context().Done():
			return nil, c.Context().Err()
		case <-time.After(jobRetryDelay):
		}
	}
}

func gitOutput(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", args...).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) > 0 {
			err = errors.New(oneLine(string(exit.Stderr), 200))
		}
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return strings.TrimSpace(string(out)), nil
}

// fillFromGit sets the commit and branch that were not given, and warns about
// changes that the job will not see.
func fillFromGit(c *cobra.Command, req *flowv1.RunWorkerJobRequest) error {
	rev := req.Commit
	if rev == "" {
		rev = "HEAD"
	}
	sha, err := gitOutput(c.Context(), "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
	if err != nil {
		return fmt.Errorf("find the commit to build: %w", err)
	}
	req.Commit = sha
	if req.Branch == "" {
		// Without a current branch, Flow takes the item's combine_branch.
		req.Branch, _ = gitOutput(c.Context(), "symbolic-ref", "--quiet", "--short", "HEAD")
	}
	if changes, err := gitOutput(c.Context(), "status", "--porcelain"); err == nil && changes != "" {
		_, _ = fmt.Fprintln(c.ErrOrStderr(), "warning: uncommitted changes are not in the job")
	}
	return nil
}

// waitForJob waits for j to end, prints the end of its log and the result, and
// returns an error unless the job succeeded.
func waitForJob(c *cobra.Command, opts *cliOptions, client *flowclient.APIClient, itemID string, j *flowv1.WorkerJob, f jobWaitFlags) error {
	ctx, cancel := context.WithTimeout(c.Context(), f.timeout)
	defer cancel()
	progress := c.ErrOrStderr()
	_, _ = fmt.Fprintf(progress, "%s: %s\n", j.JobId, j.State)
	id, state, failures := j.JobId, j.State, 0
	// Read once more also when it ended already: its artifacts may be new.
	for first := true; first || !j.Ended; first = false {
		next, err := client.GetWorkerJob(ctx, itemID, id, jobPollWait)
		if ctx.Err() != nil {
			if c.Context().Err() != nil {
				return c.Context().Err()
			}
			return fmt.Errorf("job %s has not ended after %s (%s); it goes on: flow jobs wait %s", id, f.timeout, state, id)
		}
		if err != nil {
			var apiErr *flowclient.APIError
			if errors.As(err, &apiErr) && apiErr.StatusCode < http.StatusInternalServerError {
				return err
			}
			if failures++; failures >= maxJobReadFailures {
				return fmt.Errorf("read job %s: %w; the job may still run: flow jobs wait %s", id, err, id)
			}
			select {
			case <-ctx.Done():
			case <-time.After(jobRetryDelay):
			}
			continue
		}
		failures = 0
		if j = next; j.State != state {
			state = j.State
			_, _ = fmt.Fprintf(progress, "%s: %s\n", id, state)
		}
	}
	if opts.JSON {
		if err := writeProtoJSON(c.OutOrStdout(), j); err != nil {
			return err
		}
	} else {
		if f.tail > 0 {
			if err := printJobLog(c, client, itemID, id, "", f.tail); err != nil {
				_, _ = fmt.Fprintf(progress, "log not read: %v\n", err)
			}
		}
		if err := printJob(c.OutOrStdout(), j); err != nil {
			return err
		}
	}
	return jobError(j)
}

func jobError(j *flowv1.WorkerJob) error {
	if j.Succeeded {
		return nil
	}
	return fmt.Errorf("job %s %s; with access to the job, see why: flow jobs details %s", j.JobId, j.State, j.JobId)
}

func printJobLog(c *cobra.Command, client *flowclient.APIClient, itemID, jobID, step string, tail int) error {
	body, err := client.WorkerJobLog(c.Context(), itemID, jobID, step, tail)
	if err != nil {
		return err
	}
	defer body.Close()
	_, err = io.Copy(c.OutOrStdout(), body)
	return err
}

func writeProtoJSON(w io.Writer, m proto.Message) error {
	raw, err := wire.Marshal(m)
	if err != nil {
		return err
	}
	return writeJSONValue(w, json.RawMessage(raw))
}

func printJob(w io.Writer, j *flowv1.WorkerJob) error {
	tw := newTabWriter(w)
	_, _ = fmt.Fprintf(tw, "Job:\t%s\nState:\t%s\nCreated:\t%s\nUpdated:\t%s\n", j.JobId, j.State,
		j.CreatedAt.AsTime().Format(time.RFC3339), j.UpdatedAt.AsTime().Format(time.RFC3339))
	return tw.Flush()
}

func newJobsListCmd(opts *cliOptions, itemID itemIDFunc) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List the jobs the item's workers ran, oldest first",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			id, err := itemID()
			if err != nil {
				return err
			}
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			jobs, err := client.ListWorkerJobs(c.Context(), id)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeProtoJSON(c.OutOrStdout(), jobs)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "JOB\tSTATE\tCREATED\tUPDATED")
			for _, j := range jobs.GetJobs() {
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", j.JobId, j.State, j.CreatedAt.AsTime().Format(time.RFC3339), j.UpdatedAt.AsTime().Format(time.RFC3339))
			}
			return tw.Flush()
		},
	}
}

func newJobsGetCmd(opts *cliOptions, itemID itemIDFunc) *cobra.Command {
	return &cobra.Command{
		Use:   "get <job-id>",
		Short: "Show a job's progress and outcome",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			id, err := itemID()
			if err != nil {
				return err
			}
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			j, err := client.GetWorkerJob(c.Context(), id, args[0], 0)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeProtoJSON(c.OutOrStdout(), j)
			}
			return printJob(c.OutOrStdout(), j)
		},
	}
}

func newJobsDetailsCmd(opts *cliOptions, itemID itemIDFunc) *cobra.Command {
	return &cobra.Command{
		Use:   "details <job-id>",
		Short: "Print a job as Nexus shows it to you, as JSON (needs access to the job)",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			id, err := itemID()
			if err != nil {
				return err
			}
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			_, raw, err := client.JobDetails(c.Context(), id, args[0])
			if err != nil {
				return err
			}
			return writeJSONValue(c.OutOrStdout(), raw)
		},
	}
}

func newJobsWaitCmd(opts *cliOptions, itemID itemIDFunc) *cobra.Command {
	var wait jobWaitFlags
	cmd := &cobra.Command{
		Use:   "wait <job-id>",
		Short: "Wait for a job to end and print its result; fails when the job did",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			id, err := itemID()
			if err != nil {
				return err
			}
			client, err := opts.apiClientTimeout(c, jobRequestTimeout)
			if err != nil {
				return err
			}
			j, err := client.GetWorkerJob(c.Context(), id, args[0], 0)
			if err != nil {
				return err
			}
			return waitForJob(c, opts, client, id, j, wait)
		},
	}
	wait.bind(cmd)
	return cmd
}

func newJobsCancelCmd(opts *cliOptions, itemID itemIDFunc) *cobra.Command {
	return &cobra.Command{
		Use:   "cancel <job-id>",
		Short: "Cancel a job you started, for example after pushing a newer commit",
		Long: `Cancel a job that this worker started.

Only the attempt of the worker that started a job can cancel it. A pending job is
cancelled at once; a running one ends shortly after. A job that has ended stays
as it is, and the command prints how it ended.`,
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			id, err := itemID()
			if err != nil {
				return err
			}
			attempt := os.Getenv("FLOW_SPAWN_ATTEMPT_ID")
			if attempt == "" {
				return errors.New("FLOW_SPAWN_ATTEMPT_ID is not set: only the worker that started a job can cancel it")
			}
			client, err := opts.apiClientTimeout(c, jobRequestTimeout)
			if err != nil {
				return err
			}
			j, err := client.CancelWorkerJob(c.Context(), id, args[0], attempt)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeProtoJSON(c.OutOrStdout(), j)
			}
			if !j.Ended {
				_, err = fmt.Fprintf(c.OutOrStdout(), "%s is being cancelled (%s)\nSee it end with: flow jobs wait %s\n", j.JobId, j.State, j.JobId)
				return err
			}
			return printJob(c.OutOrStdout(), j)
		},
	}
}

func newJobsLogsCmd(opts *cliOptions, itemID itemIDFunc) *cobra.Command {
	var (
		step string
		tail int
	)
	cmd := &cobra.Command{
		Use:   "logs <job-id>",
		Short: "Print a job's log, also while it runs",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			id, err := itemID()
			if err != nil {
				return err
			}
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			return printJobLog(c, client, id, args[0], step, tail)
		},
	}
	cmd.Flags().StringVar(&step, "step", "", "Step name or number from 1 (default: the running or latest step)")
	cmd.Flags().IntVar(&tail, "tail", 200, "Number of lines (0 = everything Nexus serves)")
	return cmd
}

func newJobsArtifactsCmd(opts *cliOptions, itemID itemIDFunc) *cobra.Command {
	var (
		dir   string
		names []string
	)
	cmd := &cobra.Command{
		Use:   "artifacts <job-id>",
		Short: "Download a job's artifacts and check their checksums (needs access to the job)",
		Example: `  flow jobs artifacts flow-wi_123-1 -o /tmp/shots
  flow jobs artifacts flow-wi_123-1 -o /tmp/out --name report.html`,
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			id, err := itemID()
			if err != nil {
				return err
			}
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			j, _, err := client.JobDetails(c.Context(), id, args[0])
			if err != nil {
				return err
			}
			arts, err := pickArtifacts(j, names)
			if err != nil {
				return err
			}
			for _, a := range arts {
				path, err := downloadJobArtifact(c.Context(), client, id, args[0], dir, a)
				if err != nil {
					return err
				}
				if !opts.JSON {
					_, _ = fmt.Fprintf(c.OutOrStdout(), "saved %s (%d bytes)\n", path, a.Bytes)
				}
			}
			if opts.JSON {
				return writeProtoJSON(c.OutOrStdout(), &flowv1.WorkerJob{JobId: args[0], Artifacts: arts})
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&dir, "output", "o", "", "Directory to write to (required); files there are replaced")
	cmd.Flags().StringArrayVar(&names, "name", nil, "Only this artifact (repeatable)")
	_ = cmd.MarkFlagRequired("output")
	return cmd
}

// pickArtifacts returns j's artifacts, or those called names.
func pickArtifacts(j *nexusv1.Job, names []string) ([]*flowv1.JobArtifact, error) {
	var all []*flowv1.JobArtifact
	for _, v := range j.GetRun().GetFields()["build"].GetStructValue().GetFields()["artifacts"].GetListValue().GetValues() {
		raw, err := v.MarshalJSON()
		if err != nil {
			return nil, err
		}
		var a nexusv1.ArtifactRef
		if err := wire.Unmarshal(raw, &a); err != nil {
			return nil, fmt.Errorf("read the artifacts of job %s: %w", j.Id, err)
		}
		all = append(all, &flowv1.JobArtifact{Name: a.Name, Bytes: a.Bytes, Sha256: a.Sha256})
	}
	if len(all) == 0 {
		return nil, fmt.Errorf("job %s has no artifacts (%s)", j.Id, j.State)
	}
	if len(names) == 0 {
		return all, nil
	}
	byName := map[string]*flowv1.JobArtifact{}
	for _, a := range all {
		byName[a.Name] = a
	}
	var out []*flowv1.JobArtifact
	for _, n := range names {
		a, ok := byName[n]
		if !ok {
			return nil, fmt.Errorf("job %s has no artifact %q", j.Id, n)
		}
		out = append(out, a)
	}
	return out, nil
}

// downloadJobArtifact writes a below dir. The file only gets its name once its
// checksum is right.
func downloadJobArtifact(ctx context.Context, client *flowclient.APIClient, itemID, jobID, dir string, a *flowv1.JobArtifact) (string, error) {
	rel := filepath.FromSlash(a.Name)
	if !filepath.IsLocal(rel) || filepath.Clean(rel) == "." {
		return "", fmt.Errorf("artifact %q would be written outside %s", a.Name, dir)
	}
	path := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	link, err := client.JobArtifactLink(ctx, itemID, jobID, a.Name)
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(link.GetSha256(), a.Sha256) {
		return "", fmt.Errorf("download %s: the link is to a file with another checksum", a.Name)
	}
	body, err := flowclient.OpenArtifactLink(ctx, link)
	if err != nil {
		return "", err
	}
	defer body.Close()
	tmp, err := os.CreateTemp(filepath.Dir(path), ".flow-artifact-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), body)
	if err = errors.Join(err, tmp.Chmod(0o644), tmp.Close()); err != nil {
		return "", fmt.Errorf("download %s: %w", a.Name, err)
	}
	if sum := hex.EncodeToString(h.Sum(nil)); n != a.Bytes || !strings.EqualFold(sum, a.Sha256) {
		return "", fmt.Errorf("download %s: got %d bytes with sha256 %s, want %d with %s", a.Name, n, sum, a.Bytes, a.Sha256)
	}
	return path, os.Rename(tmp.Name(), path)
}
