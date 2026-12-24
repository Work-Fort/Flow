// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"cmp"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	flowclient "github.com/Work-Fort/Flow/pkg/client"
)

func newInstancesRuleRunsCmd(opts *cliOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "rule-runs",
		Short: "List and retry the runs of an instance's rules",
	}
	cmd.AddCommand(newInstancesRuleRunsListCmd(opts), newInstancesRuleRunsRetryCmd(opts))
	return cmd
}

func newInstancesRuleRunsListCmd(opts *cliOptions) *cobra.Command {
	var limit int
	cmd := &cobra.Command{
		Use:   "list <instance-id-or-key>",
		Short: "List the most recent runs of an instance's rules",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			path := "/v1/instances/" + url.PathEscape(args[0]) + "/rule-runs"
			if limit > 0 {
				path += "?limit=" + strconv.Itoa(limit)
			}
			var runs []flowclient.RuleRun
			raw, err := client.DoJSON(c.Context(), http.MethodGet, path, nil, &runs)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "ID\tRULE\tEVENT\tSTATUS\tITEMS\tCREATED\tPROBLEM")
			for _, r := range runs {
				problem := r.Error
				if n := len(r.Warnings); n > 0 {
					problem = fmt.Sprintf("%d warning(s): %s", n, r.Warnings[0])
				}
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%s\t%s\n", r.ID, r.RuleKey, cmp.Or(r.EventID, "-"), r.Status, len(r.ItemIDs),
					r.CreatedAt.UTC().Format(time.RFC3339), strings.Join(strings.Fields(problem), " "))
			}
			return tw.Flush()
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 0, "Most recent runs to list (default 100, at most 500)")
	return cmd
}

func newInstancesRuleRunsRetryCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "retry <instance-id-or-key> <run-id>",
		Short: "Retry a rule run that failed or has warnings",
		Long: `Start a rule run that failed, or succeeded with warnings, again in the background.

Items the run already created are found again, not created twice, and actions it
is finished with are left out. The rule runs as it is now. Needs instance:write.
"flow instances rule-runs list" prints the run IDs and shows the outcome.`,
		Args: cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			if err := client.RetryRuleRun(c.Context(), args[0], args[1]); err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), []byte(`{"status":"pending"}`))
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "retrying %s; see: flow instances rule-runs list %s\n", args[1], args[0])
			return err
		},
	}
}
