// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"
)

const runtimeSettingsPath = "/v1/settings/runtime"

// autoSwitchModes are the modes as the CLI writes them.
var autoSwitchModes = map[string]flowv1.AutoSwitchMode{
	"off":     flowv1.AutoSwitchMode_AUTO_SWITCH_MODE_OFF,
	"dry-run": flowv1.AutoSwitchMode_AUTO_SWITCH_MODE_DRY_RUN,
	"on":      flowv1.AutoSwitchMode_AUTO_SWITCH_MODE_ON,
}

func newSettingsCmd() *cobra.Command {
	opts := &cliOptions{}
	cmd := &cobra.Command{Use: "settings", Short: "Show and change Flow's settings"}
	opts.bindPersistentFlags(cmd)
	runtime := &cobra.Command{Use: "runtime", Short: "Settings that change while Flow runs, without a restart"}
	runtime.AddCommand(newSettingsRuntimeGetCmd(opts), newSettingsRuntimeSetCmd(opts))
	cmd.AddCommand(runtime)
	return cmd
}

// doRuntimeSettings sends a request (nil: GET) and returns the answer with its
// raw form.
func doRuntimeSettings(c *cobra.Command, opts *cliOptions, req *flowv1.PatchRuntimeSettingsRequest) (*flowv1.GetRuntimeSettingsResponse, []byte, error) {
	client, err := opts.apiClient(c)
	if err != nil {
		return nil, nil, err
	}
	method, body := http.MethodGet, any(nil)
	if req != nil {
		raw, err := wire.Marshal(req)
		if err != nil {
			return nil, nil, err
		}
		method, body = http.MethodPatch, json.RawMessage(raw)
	}
	raw, err := client.DoJSON(c.Context(), method, runtimeSettingsPath, body, nil)
	if err != nil {
		return nil, nil, err
	}
	var out flowv1.GetRuntimeSettingsResponse
	if err := wire.Unmarshal(raw, &out); err != nil {
		return nil, nil, fmt.Errorf("decode the runtime settings: %w", err)
	}
	return &out, raw, nil
}

func printRuntimeSettings(w io.Writer, s *flowv1.GetRuntimeSettingsResponse) error {
	mode := "unknown"
	for name, m := range autoSwitchModes {
		if m == s.GetSettings().GetAutoSwitch() {
			mode = name
		}
	}
	effect := "yes"
	if s.GetAppliedRevision() != s.GetSavedRevision() {
		effect = "no: " + cmp.Or(s.GetApplyError(), "not applied yet")
	}
	tw := newTabWriter(w)
	_, _ = fmt.Fprintf(tw, "Auto switch\t%s\nWake controller\t%s\nAdvertise notification path\t%s\nRevision\t%d\nIn effect\t%s\nChanged\t%s by %s\n",
		mode, onOff(s.GetSettings().GetWakeController()), onOff(s.GetSettings().GetAdvertiseNotificationPath()), s.GetSavedRevision(), effect,
		s.GetUpdatedAt().AsTime().Format(time.RFC3339), cmp.Or(s.GetUpdatedBy(), "the startup flags"))
	return tw.Flush()
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

func newSettingsRuntimeGetCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "get",
		Short: "Show the runtime settings and whether they are in effect (settings:read)",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			s, raw, err := doRuntimeSettings(c, opts, nil)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONBytes(c.OutOrStdout(), raw)
			}
			return printRuntimeSettings(c.OutOrStdout(), s)
		},
	}
}

func newSettingsRuntimeSetCmd(opts *cliOptions) *cobra.Command {
	var mode string
	var wake, advertise bool
	var expected uint64
	cmd := &cobra.Command{
		Use:   "set",
		Short: "Change runtime settings; those without a flag stay as they are (settings:read and settings:write)",
		Long: "Change runtime settings; those without a flag stay as they are.\n" +
			"The command fails if the change was saved but is not in effect, and says why.\n\n" +
			"--auto-switch=dry-run only reports the switches it would make, but instance rules with on: allot.pool_reset still fire.",
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			req := &flowv1.PatchRuntimeSettingsRequest{}
			f := c.Flags()
			if f.Changed("auto-switch") {
				m, ok := autoSwitchModes[strings.TrimSpace(mode)]
				if !ok {
					return fmt.Errorf("--auto-switch: %q is not off, dry-run or on", mode)
				}
				req.AutoSwitch = m.Enum()
			}
			if f.Changed("wake-controller") {
				req.WakeController = proto.Bool(wake)
			}
			if f.Changed("advertise-notification-path") {
				req.AdvertiseNotificationPath = proto.Bool(advertise)
			}
			if req.AutoSwitch == nil && req.WakeController == nil && req.AdvertiseNotificationPath == nil {
				return errors.New("nothing to set; use --auto-switch, --wake-controller or --advertise-notification-path")
			}
			if req.ExpectedRevision = expected; !f.Changed("expected-revision") {
				cur, _, err := doRuntimeSettings(c, opts, nil)
				if err != nil {
					return err
				}
				req.ExpectedRevision = cur.GetSavedRevision()
			}
			s, raw, err := doRuntimeSettings(c, opts, req)
			if err != nil {
				return err
			}
			if opts.JSON {
				err = writeJSONBytes(c.OutOrStdout(), raw)
			} else {
				err = printRuntimeSettings(c.OutOrStdout(), s)
			}
			if err != nil {
				return err
			}
			if req.GetAutoSwitch() == flowv1.AutoSwitchMode_AUTO_SWITCH_MODE_DRY_RUN {
				_, _ = fmt.Fprintln(c.ErrOrStderr(), "Note: in dry-run, instance rules with on: allot.pool_reset still fire.")
			}
			if s.GetAppliedRevision() != s.GetSavedRevision() {
				return fmt.Errorf("the change is saved, but not in effect: %s", cmp.Or(s.GetApplyError(), "not applied yet"))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&mode, "auto-switch", "", "Switch agents between model accounts: off, dry-run (pool_reset rules still fire) or on")
	cmd.Flags().BoolVar(&wake, "wake-controller", false, "Start sleeping agents that have a wake waiting")
	cmd.Flags().BoolVar(&advertise, "advertise-notification-path", false, "Name the notification stream in /ui/health, so that Scope subscribes to it")
	cmd.Flags().Uint64Var(&expected, "expected-revision", 0, "Fail unless this is the saved revision (default: the one read just before)")
	return cmd
}
