// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/types/known/durationpb"
)

func newMeCmd() *cobra.Command {
	opts := &cliOptions{}
	cmd := &cobra.Command{Use: "me", Short: "Your own settings in Flow"}
	opts.bindPersistentFlags(cmd)
	cmd.AddCommand(newMePreferencesCmd(opts))
	return cmd
}

func newMePreferencesCmd(opts *cliOptions) *cobra.Command {
	const withinFlag, clearFlag = "badge-due-within", "clear-badge-due-within"
	var within time.Duration
	var clearWithin bool
	cmd := &cobra.Command{
		Use:   "preferences",
		Short: "Show your preferences, or change those given as flags",
		Example: "  flow me preferences\n" +
			"  flow me preferences --badge-due-within 24h\n" +
			"  flow me preferences --clear-badge-due-within",
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			req := &flowv1.UpdateMyPreferencesRequest{ClearBadgeDueWithin: clearWithin}
			if c.Flags().Changed(withinFlag) {
				if within < 0 {
					return errors.New("--badge-due-within must be zero or more")
				}
				req.Preferences = &flowv1.UserPreferences{BadgeDueWithin: durationpb.New(within)}
			}
			method, body := http.MethodGet, any(nil)
			if clearWithin || req.Preferences != nil {
				raw, err := wire.Marshal(req)
				if err != nil {
					return err
				}
				method, body = http.MethodPatch, json.RawMessage(raw)
			}
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			raw, err := client.DoJSON(c.Context(), method, "/v1/me/preferences", body, nil)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			// Both answers hold the same preferences.
			var res flowv1.GetMyPreferencesResponse
			if err := wire.Unmarshal(raw, &res); err != nil {
				return fmt.Errorf("the answer is not a GetMyPreferencesResponse: %w", err)
			}
			value := "off (the badge counts every item needing your action)"
			if d := res.GetPreferences().GetBadgeDueWithin(); d != nil {
				value = d.AsDuration().String()
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "badge-due-within: %s\n", value)
			return err
		},
	}
	cmd.Flags().DurationVar(&within, withinFlag, 0, "Count only items due within this time in your action badge, such as 24h; overdue items and items without due_at always count")
	cmd.Flags().BoolVar(&clearWithin, clearFlag, false, "Count every item needing your action again")
	cmd.MarkFlagsMutuallyExclusive(withinFlag, clearFlag)
	return cmd
}
