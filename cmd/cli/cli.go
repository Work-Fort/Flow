// SPDX-License-Identifier: Apache-2.0

// Package cli implements Flow's Bash-first resource CLI subcommands using the
// zero-secret pkg/client HTTP/mTLS transport.
package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	flowclient "github.com/Work-Fort/Flow/pkg/client"
)

// Commands returns all Bash-first Flow resource CLI top-level commands.
func Commands() []*cobra.Command {
	return []*cobra.Command{
		newHealthCmd(),
		newTemplatesCmd(),
		newInstancesCmd(),
		newItemsCmd(),
		newMilestonesCmd(),
		newWorkersCmd(),
		newApproveCmd(),
		newRejectCmd(),
		newAccessCmd(),
		newProjectsCmd(),
		newBotsCmd(),
		newProvidersCmd(),
		newSchedulesCmd(),
		newNetworkCmd(),
		newSettingsCmd(),
		newWorkerResourcesCmd(),
		newHoldsCmd(),
		newJobsCmd(),
		newMeCmd(),
		newConfigCmd(),
	}
}

type cliOptions struct {
	Client flowclient.Options
	JSON   bool
}

func (o *cliOptions) bindPersistentFlags(cmd *cobra.Command) {
	flowclient.RegisterPersistentFlags(cmd, &o.Client)
	cmd.PersistentFlags().BoolVar(&o.JSON, "json", false, "Emit raw JSON output")
}

func (o *cliOptions) apiClient(cmd *cobra.Command) (*flowclient.APIClient, error) {
	return o.apiClientTimeout(cmd, 30*time.Second)
}

func (o *cliOptions) apiClientTimeout(cmd *cobra.Command, timeout time.Duration) (*flowclient.APIClient, error) {
	o.Client.Resolve(cmd)
	return o.Client.NewAPIClient(timeout)
}

func writeJSONBytes(w io.Writer, raw []byte) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, trimmed, "", "  "); err != nil {
		_, werr := fmt.Fprintln(w, string(trimmed))
		return werr
	}
	pretty.WriteByte('\n')
	_, err := w.Write(pretty.Bytes())
	return err
}

func writeJSONValue(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func newTabWriter(w io.Writer) *tabwriter.Writer {
	return tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
}

func oneLine(s string, maxLen int) string {
	line := strings.TrimSpace(strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")[0])
	if maxLen > 3 && len(line) > maxLen {
		return line[:maxLen-3] + "..."
	}
	return line
}

func readTextInput(inline, filePath string, inlineChanged, fileChanged bool, stdin io.Reader) (string, bool, error) {
	if inlineChanged && fileChanged {
		return "", false, errors.New("specify either inline text or file input, not both")
	}
	if fileChanged {
		p := strings.TrimSpace(filePath)
		if p == "" {
			return "", false, errors.New("input file path must not be empty")
		}
		var (
			data []byte
			err  error
		)
		if p == "-" {
			data, err = io.ReadAll(stdin)
		} else {
			data, err = os.ReadFile(p)
		}
		if err != nil {
			return "", false, fmt.Errorf("read input %q: %w", p, err)
		}
		return string(data), true, nil
	}
	if inlineChanged {
		return inline, true, nil
	}
	return "", false, nil
}

// addUIConfigFlags registers --ui-config / --ui-config-file on cmd.
func addUIConfigFlags(cmd *cobra.Command, inline, file *string) {
	cmd.Flags().StringVar(inline, "ui-config", "", "Opaque UI config JSON object (or null to clear)")
	cmd.Flags().StringVar(file, "ui-config-file", "", "Read UI config JSON from file (or - for stdin)")
}

// readUIConfig reads --ui-config / --ui-config-file. set is false when
// neither flag was given. The value is passed through verbatim; the
// server validates that it is a JSON object or null.
func readUIConfig(c *cobra.Command, inline, file string) (json.RawMessage, bool, error) {
	raw, set, err := readJSONInput(inline, file, c.Flags().Changed("ui-config"), c.Flags().Changed("ui-config-file"), c.InOrStdin())
	if err != nil || !set {
		return nil, set, err
	}
	if raw == nil {
		return nil, false, errors.New("ui-config: empty value (use null to clear)")
	}
	return raw, true, nil
}

func readJSONInput(inline, filePath string, inlineChanged, fileChanged bool, stdin io.Reader) (json.RawMessage, bool, error) {
	text, set, err := readTextInput(inline, filePath, inlineChanged, fileChanged, stdin)
	if err != nil || !set {
		return nil, set, err
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil, true, nil
	}
	if !json.Valid([]byte(trimmed)) {
		return nil, false, errors.New("invalid JSON payload")
	}
	return json.RawMessage(trimmed), true, nil
}
