// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/spf13/cobra"
)

// newItemsTracesCmd reads the sanitized worker trace of a work item. It needs
// the worker_trace:read permission, and every read is audited.
func newItemsTracesCmd(opts *cliOptions) *cobra.Command {
	var attempt, export string
	var pageSize int
	cmd := &cobra.Command{
		Use:   "traces <item-id> --export jsonl [--attempt <attempt-id>]",
		Short: "Export the worker trace of a work item's attempt (needs worker_trace:read)",
		Long: "Writes the events of one worker attempt as JSON lines (one workfort.adjutant.v1.WorkerTraceEvent per line),\n" +
			"oldest first. Without --attempt it exports the item's newest attempt. The trace is complete only when the\n" +
			"last page says so; an incomplete trace is exported as far as it goes, and the command says so on stderr.",
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if export != "jsonl" {
				return fmt.Errorf("pass --export jsonl: it is the only export format")
			}
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			out := c.OutOrStdout()
			token, complete := "", false
			for {
				q := url.Values{}
				if attempt != "" {
					q.Set("attempt_id", attempt)
				}
				if token != "" {
					q.Set("page_token", token)
				}
				if pageSize > 0 {
					q.Set("page_size", strconv.Itoa(pageSize))
				}
				path := "/v1/items/" + url.PathEscape(args[0]) + "/traces"
				if len(q) > 0 {
					path += "?" + q.Encode()
				}
				raw, err := client.DoJSON(c.Context(), http.MethodGet, path, nil, nil)
				if err != nil {
					return err
				}
				var page flowv1.ListWorkerTraceResponse
				if err := wire.Unmarshal(raw, &page); err != nil {
					return fmt.Errorf("the trace page is not a ListWorkerTraceResponse: %w", err)
				}
				for _, ev := range page.GetEvents() {
					line, err := wire.Marshal(ev)
					if err != nil {
						return err
					}
					if _, err := fmt.Fprintf(out, "%s\n", line); err != nil {
						return err
					}
				}
				if token = page.GetNextPageToken(); token == "" {
					complete = page.GetComplete()
					break
				}
			}
			if !complete {
				_, _ = fmt.Fprintln(c.ErrOrStderr(), "the trace is incomplete: it has no complete end event")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&attempt, "attempt", "", "Attempt ID (default: the newest attempt)")
	cmd.Flags().StringVar(&export, "export", "", "Export format: jsonl")
	cmd.Flags().IntVar(&pageSize, "page-size", 0, "Events per request (default 100, at most 500)")
	return cmd
}
