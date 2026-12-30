// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"context"
	"crypto/rand"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	flowclient "github.com/Work-Fort/Flow/pkg/client"
)

// newSetupGrantsCmd manages the setup grants for newly created teams.
func newSetupGrantsCmd(opts *flowclient.Options) *cobra.Command {
	// run makes a command that prints the answer of one call, zero values included.
	run := func(c *cobra.Command, call func(ctx context.Context, api *flowclient.APIClient, args []string) (proto.Message, error)) *cobra.Command {
		c.RunE = func(c *cobra.Command, args []string) error {
			opts.Resolve(c)
			api, err := opts.NewAPIClient(30 * time.Second)
			if err != nil {
				return err
			}
			res, err := call(c.Context(), api, args)
			if err != nil {
				return err
			}
			raw, err := protojson.MarshalOptions{UseProtoNames: true, EmitDefaultValues: true}.Marshal(res)
			if err != nil {
				return err
			}
			return printJSON(c.OutOrStdout(), raw)
		}
		return c
	}
	operations := func(c *cobra.Command, to *[]string) {
		c.Flags().StringSliceVar(to, "operation", nil, "Operation, for example provisioning:delegate_create (repeatable, required)")
		_ = c.MarkFlagRequired("operation")
	}
	note := func(c *cobra.Command, to *string) {
		c.Flags().StringVar(to, "note", "", "Reason, for the audit log")
	}

	rules := run(&cobra.Command{
		Use:   "rules",
		Short: "List the opt-ins, their state and the available operations",
		Args:  cobra.NoArgs,
	}, func(ctx context.Context, api *flowclient.APIClient, _ []string) (proto.Message, error) {
		return api.ListSetupGrantRules(ctx)
	})

	on := &commonv1.EnableSetupGrantsRequest{}
	var onBase int64
	enable := &cobra.Command{
		Use:   "enable <service>",
		Short: "Opt in: issue grants to a service for teams created from now on",
		Args:  cobra.ExactArgs(1),
	}
	operations(enable, &on.Operations)
	note(enable, &on.Note)
	enable.Flags().Int64Var(&onBase, "base-revision", 0, "Fail unless this is the current revision of the opt-ins (default: the current one)")
	run(enable, func(ctx context.Context, api *flowclient.APIClient, args []string) (proto.Message, error) {
		on.ServicePrincipal, on.IdempotencyKey, on.BaseRevision = args[0], rand.Text(), &onBase
		if !enable.Flags().Changed("base-revision") {
			now, err := api.ListSetupGrantRules(ctx)
			if err != nil {
				return nil, err
			}
			on.BaseRevision = proto.Int64(now.GetRevision())
		}
		return api.EnableSetupGrants(ctx, on)
	})

	off := &commonv1.DisableSetupGrantsRequest{}
	var offBase int64
	disable := &cobra.Command{
		Use:   "disable <service>",
		Short: "Stop new grants; issued ones keep working until they are revoked",
		Args:  cobra.ExactArgs(1),
	}
	operations(disable, &off.Operations)
	note(disable, &off.Note)
	disable.Flags().Int64Var(&offBase, "base-revision", 0, "Fail unless this is the current revision of the opt-ins")
	run(disable, func(ctx context.Context, api *flowclient.APIClient, args []string) (proto.Message, error) {
		off.ServicePrincipal, off.IdempotencyKey = args[0], rand.Text()
		if disable.Flags().Changed("base-revision") {
			off.BaseRevision = &offBase
		}
		return api.DisableSetupGrants(ctx, off)
	})

	filter := &commonv1.ListSetupGrantsRequest{}
	list := run(&cobra.Command{
		Use:   "list",
		Short: "List issued grants, also those of disabled opt-ins",
		Args:  cobra.NoArgs,
	}, func(ctx context.Context, api *flowclient.APIClient, _ []string) (proto.Message, error) {
		return api.ListSetupGrants(ctx, filter)
	})
	list.Flags().StringVar(&filter.ServicePrincipal, "service", "", "Only grants of this service")
	list.Flags().StringVar(&filter.Operation, "operation", "", "Only grants for this operation")
	list.Flags().StringVar(&filter.TeamId, "team", "", "Only grants for this Hive team ID")
	list.Flags().BoolVar(&filter.IncludeRevoked, "include-revoked", false, "Also list revoked grants")
	list.Flags().Uint32Var(&filter.Limit, "limit", 100, "Maximum grants to list")
	list.Flags().StringVar(&filter.PageToken, "page-token", "", "next_page_token of the previous page")

	one := &commonv1.RevokeSetupGrantRequest{}
	revoke := run(&cobra.Command{
		Use:   "revoke <service>",
		Short: "Revoke one issued grant for good",
		Args:  cobra.ExactArgs(1),
	}, func(ctx context.Context, api *flowclient.APIClient, args []string) (proto.Message, error) {
		one.ServicePrincipal = args[0]
		return api.RevokeSetupGrant(ctx, one)
	})
	revoke.Flags().StringVar(&one.Operation, "operation", "", "Operation (required)")
	revoke.Flags().StringVar(&one.TeamId, "team", "", "Hive team ID (required)")
	_ = revoke.MarkFlagRequired("operation")
	_ = revoke.MarkFlagRequired("team")
	note(revoke, &one.Note)

	many := &commonv1.BulkRevokeSetupGrantsRequest{}
	bulk := run(&cobra.Command{
		Use:   "bulk-revoke <service>",
		Short: "Revoke the issued grants of some or all teams for good",
		Long: "Revoke the issued grants of some or all teams for good. Policy rules stay as they are.\n" +
			"An opt-in that is still on goes on issuing grants for other new teams: disable it first to end them all.",
		Args: cobra.ExactArgs(1),
	}, func(ctx context.Context, api *flowclient.APIClient, args []string) (proto.Message, error) {
		many.ServicePrincipal = args[0]
		return api.BulkRevokeSetupGrants(ctx, many)
	})
	operations(bulk, &many.Operations)
	bulk.Flags().StringSliceVar(&many.TeamIds, "team", nil, "Hive team ID (repeatable)")
	bulk.Flags().BoolVar(&many.AllTeams, "all-teams", false, "Revoke the grants of every team")
	bulk.MarkFlagsOneRequired("team", "all-teams")
	bulk.MarkFlagsMutuallyExclusive("team", "all-teams")
	note(bulk, &many.Note)

	cmd := &cobra.Command{
		Use:   "setup-grants",
		Short: "Manage automatic setup grants for newly created teams (needs policy:super_admin)",
	}
	cmd.AddCommand(rules, enable, disable, list, revoke, bulk)
	return cmd
}
