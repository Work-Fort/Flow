// SPDX-License-Identifier: Apache-2.0
package mcpbridge

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/charmbracelet/log"
	"github.com/spf13/cobra"

	flowclient "github.com/Work-Fort/Flow/pkg/client"
)

// NewCmd returns the mcp-bridge cobra command.
func NewCmd() *cobra.Command {
	var opts flowclient.Options

	cmd := &cobra.Command{
		Use:   "mcp-bridge",
		Short: "Stdio-to-HTTP MCP bridge",
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.Resolve(cmd)
			return run(opts)
		},
	}

	flowclient.RegisterFlags(cmd, &opts)
	return cmd
}

func run(opts flowclient.Options) error {
	tok, err := opts.ReadToken()
	if err != nil {
		return err
	}
	if tok == "" && opts.ClientCert == "" {
		return fmt.Errorf("credentials required: provide --token-file, --credentials-file, --identity, FLOW_TOKEN, or --client-cert/--client-key")
	}

	httpClient, err := opts.HTTPClient(60 * time.Second)
	if err != nil {
		return err
	}

	mcpURL := opts.EffectiveURL() + "/mcp"
	var sessionID string

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 1024*1024), 1024*1024)

	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}

		reqTok := tok
		if opts.ClientCert == "" {
			if refreshed, rErr := opts.ReadToken(); rErr == nil && refreshed != "" {
				reqTok = refreshed
			}
		}

		req, err := http.NewRequest(http.MethodPost, mcpURL, bytes.NewReader(line))
		if err != nil {
			log.Error("create request", "err", err)
			continue
		}

		req.Header.Set("Content-Type", "application/json")
		if reqTok != "" {
			req.Header.Set("Authorization", "Bearer "+reqTok)
		}
		if sessionID != "" {
			req.Header.Set("Mcp-Session-Id", sessionID)
		}

		resp, err := httpClient.Do(req)
		if err != nil {
			log.Error("forward request", "err", err)
			continue
		}

		if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
			sessionID = sid
		}

		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			log.Error("read response", "err", err)
			continue
		}
		body = bytes.TrimSpace(body)
		if resp.StatusCode == http.StatusAccepted || len(body) == 0 {
			continue
		}

		if _, err := os.Stdout.Write(body); err != nil {
			return fmt.Errorf("stdout write: %w", err)
		}
		if _, err := os.Stdout.Write([]byte("\n")); err != nil {
			return fmt.Errorf("stdout write: %w", err)
		}
	}

	if err := scanner.Err(); err != nil {
		return fmt.Errorf("stdin read: %w", err)
	}

	return nil
}
