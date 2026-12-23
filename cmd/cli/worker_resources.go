// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow"
)

const workerResourcesPath = "/v1/worker-resources"

type workerResourceVM struct {
	Kind      string                       `json:"kind"`
	Name      string                       `json:"name"`
	Owners    []domain.WorkerResourceOwner `json:"owners"`
	UpdatedBy string                       `json:"updated_by"`
}

func (r workerResourceVM) owners() string {
	names := make([]string, 0, len(r.Owners))
	for _, o := range r.Owners {
		names = append(names, o.String())
	}
	return cmp.Or(strings.Join(names, ", "), "-")
}

type workerResourceCheckVM struct {
	Refused   []workflow.WorkerResourceUse `json:"refused"`
	Implicit  []workflow.WorkerResourceUse `json:"implicit"`
	Shared    []workerResourceVM           `json:"shared"`
	Unowned   []workerResourceVM           `json:"unowned"`
	Unchecked []workerResourceUncheckedVM  `json:"unchecked"`
}

type workerResourceUncheckedVM struct {
	InstanceID string `json:"instance_id"`
	Reason     string `json:"reason"`
}

func newWorkerResourcesCmd() *cobra.Command {
	opts := &cliOptions{}
	cmd := &cobra.Command{
		Use:   "worker-resources",
		Short: "Manage which instances and projects own the Nexus shares and drives of workers",
		Long: "Manage which instances and projects own the Nexus shares and drives of workers.\n\n" +
			"Workers may only use what their instance or its project owns, the daemon's default\n" +
			"shares, and the credential shares without an owner that Hive names for their routing\n" +
			"candidates, if the routing agent is in the Hive team that owns the project, unless the instance's runtime config has\n" +
			"\"keep_resources_in_scope\": false.",
	}
	opts.bindPersistentFlags(cmd)
	cmd.AddCommand(newWorkerResourcesListCmd(opts), newWorkerResourcesSetCmd(opts), newWorkerResourcesCheckCmd(opts))
	return cmd
}

func printWorkerResources(w io.Writer, list []workerResourceVM) error {
	tw := newTabWriter(w)
	_, _ = fmt.Fprintln(tw, "RESOURCE\tOWNERS\tUPDATED_BY")
	for _, r := range list {
		_, _ = fmt.Fprintf(tw, "%s:%s\t%s\t%s\n", r.Kind, r.Name, r.owners(), cmp.Or(r.UpdatedBy, "-"))
	}
	return tw.Flush()
}

func newWorkerResourcesListCmd(opts *cliOptions) *cobra.Command {
	var kind string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List shares and drives with their owners",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			path := workerResourcesPath
			if kind != "" {
				path += "?" + url.Values{"kind": {kind}}.Encode()
			}
			var list []workerResourceVM
			raw, err := client.DoJSON(c.Context(), http.MethodGet, path, nil, &list)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			return printWorkerResources(c.OutOrStdout(), list)
		},
	}
	cmd.Flags().StringVar(&kind, "kind", "", "Only this kind: share or drive")
	return cmd
}

func newWorkerResourcesSetCmd(opts *cliOptions) *cobra.Command {
	var owners []string
	var none bool
	cmd := &cobra.Command{
		Use:   "set <share:name|drive:name>",
		Short: "Replace the owners of a share or drive (needs policy:operate)",
		Long: "Replace the owners of a share or drive, given by its name in Nexus. Needs policy:operate.\n" +
			"share:<name>/* stands for every account folder of a parent share.\n" +
			"It applies to workers started afterwards.",
		Example: "  flow worker-resources set drive:pylon-secrets --owner instance:pylon-sdlc\n" +
			"  flow worker-resources set 'share:workfort-auth/*' --owner project:prj_1",
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if none == (len(owners) > 0) {
				return errors.New("give either --owner, which may be repeated, or --no-owner")
			}
			ref, err := domain.ParseWorkerResourceRef(args[0])
			if err != nil {
				return err
			}
			list := []domain.WorkerResourceOwner{}
			for _, o := range owners {
				kind, id, ok := strings.Cut(o, ":")
				if !ok || id == "" || (kind != string(domain.WorkerResourceOwnerInstance) && kind != string(domain.WorkerResourceOwnerProject)) {
					return fmt.Errorf("--owner %q: want instance:<ID or key> or project:<ID or key>", o)
				}
				list = append(list, domain.WorkerResourceOwner{Kind: domain.WorkerResourceOwnerKind(kind), ID: id})
			}
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var r workerResourceVM
			raw, err := client.DoJSON(c.Context(), http.MethodPut, workerResourcesPath,
				map[string]any{"kind": ref.Kind, "name": ref.Name, "owners": list}, &r)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			return printWorkerResources(c.OutOrStdout(), []workerResourceVM{r})
		},
	}
	cmd.Flags().StringSliceVar(&owners, "owner", nil, "instance:<ID or key>, or project:<ID or key> for all instances of a project; repeat it or separate owners with commas")
	cmd.Flags().BoolVar(&none, "no-owner", false, "Remove all owners")
	return cmd
}

func newWorkerResourcesCheckCmd(opts *cliOptions) *cobra.Command {
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "check [--dry-run [-- <daemon flags>]]",
		Short: "List the shares and drives that workers would be refused, and those with several owners or none",
		Long: "List the shares and drives that workers would be refused, and those with several owners or none.\n" +
			"\"implicit (profile)\" are credential shares without an owner that workers may use because\n" +
			"Hive names them for a routing candidate and the routing agent is in the Hive team that\n" +
			"owns the instance's project.\n\n" +
			"With --dry-run, this version of Flow answers instead of the running daemon: it reads the\n" +
			"instances, items and owners from that daemon, which may be older, and says what it would\n" +
			"refuse after an upgrade, including the import of owners at its first start. Nothing is\n" +
			"changed. Run it with the daemon's FLOW_* environment and config file, and its flags after\n" +
			"--, where Nexus and Hive can be reached. Use an identity that may read every instance:\n" +
			"others are not checked.",
		Example: "  flow worker-resources check\n" +
			"  flow worker-resources check --dry-run --url https://flow.example -- --nexus-url https://nexus.example --hive-url https://hive.example",
		Args: func(c *cobra.Command, args []string) error {
			if len(args) > 0 && (!dryRun || c.ArgsLenAtDash() != 0) {
				return errors.New("only --dry-run takes arguments: the daemon's flags, after --")
			}
			return nil
		},
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var res workerResourceCheckVM
			if dryRun {
				res, n, err := dryRunWorkerResources(c.Context(), client, args)
				if err != nil {
					return err
				}
				if opts.JSON {
					return writeJSONValue(c.OutOrStdout(), res)
				}
				if err := printWorkerResourceCheck(c.OutOrStdout(), res); err != nil {
					return err
				}
				_, err = fmt.Fprintf(c.OutOrStdout(), "dry run over %d instances; nothing was changed\n", n)
				return err
			}
			raw, err := client.DoJSON(c.Context(), http.MethodGet, workerResourcesPath+"/check", nil, &res)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			return printWorkerResourceCheck(c.OutOrStdout(), res)
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Check with this version of Flow against the data of the running daemon, before an upgrade")
	return cmd
}

func printWorkerResourceCheck(w io.Writer, res workerResourceCheckVM) error {
	tw := newTabWriter(w)
	_, _ = fmt.Fprintln(tw, "STATUS\tRESOURCE\tDETAIL")
	for _, r := range res.Refused {
		reason := ""
		if r.Reason != "" {
			reason = ": " + r.Reason
		}
		_, _ = fmt.Fprintf(tw, "refused\t%s:%s\t%s (%s), from %s%s\n", r.Kind, r.Name, r.InstanceID, r.InstanceName, r.Source, reason)
	}
	for _, r := range res.Implicit {
		_, _ = fmt.Fprintf(tw, "implicit (profile)\t%s:%s\t%s (%s), from %s\n", r.Kind, r.Name, r.InstanceID, r.InstanceName, r.Source)
	}
	for _, r := range res.Shared {
		_, _ = fmt.Fprintf(tw, "shared\t%s:%s\t%s\n", r.Kind, r.Name, r.owners())
	}
	for _, r := range res.Unowned {
		_, _ = fmt.Fprintf(tw, "unowned\t%s:%s\tassign it with 'flow worker-resources set'\n", r.Kind, r.Name)
	}
	for _, u := range res.Unchecked {
		_, _ = fmt.Fprintf(tw, "unchecked\t-\t%s: %s\n", u.InstanceID, u.Reason)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	_, err := fmt.Fprintf(w, "%d refused, %d shared, %d unowned, %d unchecked, %d implicit\n", len(res.Refused), len(res.Shared), len(res.Unowned), len(res.Unchecked), len(res.Implicit))
	return err
}
