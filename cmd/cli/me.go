// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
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
	const mentionsFlag, clearMentionsFlag = "notice-mentions", "clear-notice-mentions"
	var within time.Duration
	var clearWithin, clearMentions bool
	var mentions map[string]string
	cmd := &cobra.Command{
		Use:   "preferences",
		Short: "Show your preferences, or change those given as flags",
		Example: "  flow me preferences\n" +
			"  flow me preferences --badge-due-within 24h\n" +
			"  flow me preferences --clear-badge-due-within\n" +
			"  flow me preferences --notice-mentions comments=on,status=off\n" +
			"  flow me preferences --clear-notice-mentions",
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			req := &flowv1.UpdateMyPreferencesRequest{ClearBadgeDueWithin: clearWithin, ClearNoticeMentions: clearMentions}
			if c.Flags().Changed(withinFlag) {
				if within < 0 {
					return errors.New("--badge-due-within must be zero or more")
				}
				req.Preferences = &flowv1.UserPreferences{BadgeDueWithin: durationpb.New(within)}
			}
			if c.Flags().Changed(mentionsFlag) {
				m, err := parseNoticeMentions(mentions)
				if err != nil {
					return fmt.Errorf("--%s: %w", mentionsFlag, err)
				}
				if req.Preferences == nil {
					req.Preferences = &flowv1.UserPreferences{}
				}
				req.Preferences.NoticeMentions = m
			}
			method, body := http.MethodGet, any(nil)
			if clearWithin || clearMentions || req.Preferences != nil {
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
			_, err = fmt.Fprintf(c.OutOrStdout(), "badge-due-within: %s\nnotice-mentions: %s\n", value,
				formatNoticeMentions(res.GetPreferences().GetNoticeMentions()))
			return err
		},
	}
	cmd.Flags().DurationVar(&within, withinFlag, 0, "Count only items due within this time in your action badge, such as 24h; overdue items and items without due_at always count")
	cmd.Flags().BoolVar(&clearWithin, clearFlag, false, "Count every item needing your action again")
	cmd.Flags().StringToStringVar(&mentions, mentionsFlag, nil, "Which chat notices tag you, as kind=on or kind=off: "+strings.Join(noticeKinds, ", ")+
		". On also tags you for items you requested or are assigned to; off never tags you. A comment that names you always does")
	cmd.Flags().BoolVar(&clearMentions, clearMentionsFlag, false, "Return every kind of notice to its default: tag you only where an operator configured it")
	cmd.MarkFlagsMutuallyExclusive(withinFlag, clearFlag)
	cmd.MarkFlagsMutuallyExclusive(mentionsFlag, clearMentionsFlag)
	return cmd
}

// noticeKinds are the names of the fields of NoticeMentions.
var noticeKinds = []string{"comments", "reviews", "status", "gate_cards"}

// noticeMentionFields are the fields of m by kind, in the order of noticeKinds.
func noticeMentionFields(m *flowv1.NoticeMentions) []**bool {
	return []**bool{&m.Comments, &m.Reviews, &m.Status, &m.GateCards}
}

func parseNoticeMentions(in map[string]string) (*flowv1.NoticeMentions, error) {
	m := &flowv1.NoticeMentions{}
	fields := noticeMentionFields(m)
	for kind, value := range in {
		i := slices.Index(noticeKinds, strings.ReplaceAll(strings.TrimSpace(kind), "-", "_"))
		if i < 0 {
			return nil, fmt.Errorf("unknown kind of notice %q (use %s)", kind, strings.Join(noticeKinds, ", "))
		}
		on := value == "on"
		if !on && value != "off" {
			return nil, fmt.Errorf("%s must be on or off, not %q", kind, value)
		}
		*fields[i] = &on
	}
	return m, nil
}

func formatNoticeMentions(m *flowv1.NoticeMentions) string {
	var set []string
	if m != nil {
		for i, on := range noticeMentionFields(m) {
			switch {
			case *on == nil:
			case **on:
				set = append(set, noticeKinds[i]+"=on")
			default:
				set = append(set, noticeKinds[i]+"=off")
			}
		}
	}
	if len(set) == 0 {
		return "default (notices tag you only where an operator configured it)"
	}
	return strings.Join(set, ", ")
}
