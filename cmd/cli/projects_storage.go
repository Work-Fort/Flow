// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/spf13/cobra"

	flowclient "github.com/Work-Fort/Flow/pkg/client"
)

const retentionPermanent = "permanent"

func retentionText(days *int) string {
	if days == nil {
		return retentionPermanent
	}
	return strconv.Itoa(*days)
}

func newProjectsUpdateCmd(opts *cliOptions) *cobra.Command {
	var retention string
	cmd := &cobra.Command{
		Use:   "update <project-id-or-key>",
		Short: "Change how long a project keeps its audit log (project:write)",
		Long: "Change how long a project keeps its audit log.\n\n" +
			"Flow deletes older events of the project for good, by default within the hour. A longer retention doesn't bring them back.",
		Example: `  flow projects update website --retention-days 90
  flow projects update website --retention-days permanent`,
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			var in flowclient.ProjectPatch
			if v := strings.TrimSpace(retention); v == retentionPermanent {
				in.ClearRetentionDays = true
			} else {
				n, err := strconv.ParseInt(v, 10, 32)
				if err != nil || n < 1 {
					return fmt.Errorf("--retention-days: %q is not a number of days from 1 or %s", retention, retentionPermanent)
				}
				days := int(n)
				in.RetentionDays = &days
			}
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var p projectVM
			raw, err := client.DoJSON(c.Context(), http.MethodPatch, "/v1/projects/"+url.PathEscape(args[0]), in, &p)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			return printProject(c.OutOrStdout(), &p)
		},
	}
	cmd.Flags().StringVar(&retention, "retention-days", "", "Days to keep the audit log, or "+retentionPermanent)
	_ = cmd.MarkFlagRequired("retention-days")
	return cmd
}

// projectStorage returns the storage usage of the projects that the caller may
// read, or only of the one with ID only, with the buckets of all pages.
func projectStorage(c *cobra.Command, client *flowclient.APIClient, only string) (*commonv1.StorageUsage, error) {
	var out *commonv1.StorageUsage
	req := &commonv1.GetStorageUsageRequest{BucketKind: "project", PageSize: 200}
	for {
		page, err := client.GetStorageUsage(c.Context(), req)
		if err != nil {
			return nil, err
		}
		buckets := page.GetBuckets()
		if out == nil {
			out = page
			out.Buckets = nil
		}
		for _, b := range buckets {
			if only == "" || b.GetId() == only {
				out.Buckets = append(out.Buckets, b)
			}
		}
		next := page.GetNextPageToken()
		if next == "" || (only != "" && len(out.Buckets) > 0) {
			out.NextPageToken = ""
			return out, nil
		}
		if next == req.GetPageToken() {
			return nil, errors.New("the storage usage has a page that leads to itself")
		}
		req.PageToken = next
	}
}

func newProjectsStorageCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "storage [project-id-or-key]",
		Short: "Show how much the attachments of one or all projects take up (work_item:read)",
		Long: "Show how much the attachments of one or all projects take up, the largest first.\n" +
			"Projects without attachments and those that you may not read are left out.\n\n" +
			"RECLAIMABLE is what deleting the attachments that no gate names would free. It needs policy:super_admin and work_item:transition.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			only := ""
			if len(args) == 1 {
				p, err := client.GetProject(c.Context(), args[0])
				if err != nil {
					return err
				}
				only = p.ID
			}
			usage, err := projectStorage(c, client, only)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeProtoJSON(c.OutOrStdout(), usage)
			}
			return printProjectStorage(c.OutOrStdout(), usage)
		},
	}
}

func printProjectStorage(w io.Writer, usage *commonv1.StorageUsage) error {
	if len(usage.GetBuckets()) == 0 {
		_, err := fmt.Fprintln(w, "No attachments that you may read")
		return err
	}
	// An absent count is unknown, never 0.
	count := func(n *int64) string {
		if n == nil {
			return "-"
		}
		return strconv.FormatInt(*n, 10)
	}
	tw := newTabWriter(w)
	_, _ = fmt.Fprintln(tw, "ID\tNAME\tBYTES\tRECLAIMABLE")
	for _, b := range usage.GetBuckets() {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", b.GetId(), b.GetName(), count(b.LiveBytes), count(b.EstimatedReclaimableBytes))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if usage.GetIncomplete() {
		_, err := fmt.Fprintln(w, "Incomplete: Flow could not measure everything that it stores.")
		return err
	}
	return nil
}
