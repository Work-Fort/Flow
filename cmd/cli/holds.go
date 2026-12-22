// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"
)

func newHoldsCmd() *cobra.Command {
	opts := &cliOptions{}
	cmd := &cobra.Command{
		Use:   "holds",
		Short: "Hold and release workers and persistent agents (people only)",
		Long: "A target is worker:wkr_<work item ID> or agent:<Hive agent ID>. Holding and releasing need\n" +
			"agent_control:hold and agent_control:release, and are refused to agents and services.",
	}
	opts.bindPersistentFlags(cmd)
	cmd.AddCommand(newHoldsCreateCmd(opts), newHoldsGetCmd(opts), newHoldsActiveCmd(opts), newHoldsReleaseCmd(opts))
	return cmd
}

// doHold sends a hold request and prints the ProtoJSON answer. A conflict is
// printed too, and returned as an error.
func doHold(c *cobra.Command, opts *cliOptions, method, path string, body proto.Message) error {
	client, err := opts.apiClient(c)
	if err != nil {
		return err
	}
	var payload any
	if body != nil {
		raw, err := wire.Marshal(body)
		if err != nil {
			return err
		}
		payload = json.RawMessage(raw)
	}
	raw, status, err := client.Do(c.Context(), method, path, payload)
	if err != nil {
		return err
	}
	if status == http.StatusConflict {
		var hc flowv1.HoldConflict
		if wire.Unmarshal(raw, &hc) == nil && hc.GetCode() != "" {
			_, _ = fmt.Fprintf(c.OutOrStdout(), "%s\n", raw)
			return fmt.Errorf("hold conflict: %s", hc.GetCode())
		}
	}
	if status >= http.StatusBadRequest {
		return fmt.Errorf("HTTP %d: %s", status, strings.TrimSpace(string(raw)))
	}
	_, err = fmt.Fprintf(c.OutOrStdout(), "%s\n", raw)
	return err
}

func newHoldsCreateCmd(opts *cliOptions) *cobra.Command {
	var reason string
	cmd := &cobra.Command{
		Use:   "create <kind>:<id> [--reason <text>]",
		Short: "Hold a target (answers with its open hold if it has one)",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			kind, id, ok := strings.Cut(args[0], ":")
			if !ok {
				return fmt.Errorf("the target must be <kind>:<id>")
			}
			return doHold(c, opts, http.MethodPost, "/v1/holds", &flowv1.CreateHoldRequest{TargetKind: kind, TargetId: id, Reason: reason})
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "", "Why the target is held")
	return cmd
}

func newHoldsGetCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "get <hold-id>",
		Short: "Show a hold",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			return doHold(c, opts, http.MethodGet, "/v1/holds/"+url.PathEscape(args[0]), nil)
		},
	}
}

func newHoldsActiveCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "active <kind>:<id>",
		Short: "Show whether a target has an open hold",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			q := url.Values{"target": {args[0]}, "active": {"true"}}
			return doHold(c, opts, http.MethodGet, "/v1/holds?"+q.Encode(), nil)
		},
	}
}

func newHoldsReleaseCmd(opts *cliOptions) *cobra.Command {
	var generation string
	cmd := &cobra.Command{
		Use:   "release <hold-id> --generation <n>",
		Short: "Release a hold of the given generation",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			gen, err := strconv.ParseUint(generation, 10, 32)
			if err != nil {
				return fmt.Errorf("--generation must be the hold's generation")
			}
			return doHold(c, opts, http.MethodPost, "/v1/holds/"+url.PathEscape(args[0])+"/release",
				&flowv1.ReleaseHoldRequest{Generation: uint32(gen)})
		},
	}
	cmd.Flags().StringVar(&generation, "generation", "", "The hold's generation (required)")
	_ = cmd.MarkFlagRequired("generation")
	return cmd
}
