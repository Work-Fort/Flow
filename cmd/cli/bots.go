// SPDX-License-Identifier: Apache-2.0
package cli

import (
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

	flowclient "github.com/Work-Fort/Flow/pkg/client"
)

func newBotsCmd() *cobra.Command {
	opts := &cliOptions{}
	cmd := &cobra.Command{
		Use:   "bots",
		Short: "Manage the bots of projects and their API keys",
		Long: "Manage the bots of projects and their API keys. A project has at most one bot, " +
			"so the commands take the project's ID or key.",
	}
	opts.bindPersistentFlags(cmd)
	cmd.AddCommand(newBotsListCmd(opts), newBotsGetCmd(opts), newBotsCreateCmd(opts), newBotsRotateKeyCmd(opts), newBotsDeleteCmd(opts))
	return cmd
}

func newBotsListCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List the bots of the projects that you may read (project:read)",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			projects, err := client.ListProjects(c.Context())
			if err != nil {
				return err
			}
			list := []json.RawMessage{}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "PROJECT\tBOT\tKEY ID\tROLES\tCREATED")
			for _, p := range projects {
				b, err := client.GetProjectBot(c.Context(), p.ID)
				var apiErr *flowclient.APIError
				if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
					continue // the project has no bot
				}
				if err != nil {
					return fmt.Errorf("bot of %s: %w", p.ID, err)
				}
				raw, err := wire.Marshal(b)
				if err != nil {
					return err
				}
				list = append(list, raw)
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", p.Key, b.GetId(), b.GetApiKeyId(), dash(strings.Join(b.GetHiveRoleAssignments(), ",")),
					b.GetCreatedAt().AsTime().Format(time.RFC3339))
			}
			if opts.JSON {
				return writeJSONValue(c.OutOrStdout(), list)
			}
			return tw.Flush()
		},
	}
}

func printBot(w io.Writer, b *flowv1.ProjectBot) error {
	tw := newTabWriter(w)
	_, _ = fmt.Fprintf(tw, "Bot\t%s\nProject\t%s\nKey ID\t%s\nRoles\t%s\nCreated\t%s\nUpdated\t%s\n", b.GetId(), b.GetProjectId(), b.GetApiKeyId(),
		dash(strings.Join(b.GetHiveRoleAssignments(), ", ")), b.GetCreatedAt().AsTime().Format(time.RFC3339), b.GetUpdatedAt().AsTime().Format(time.RFC3339))
	return tw.Flush()
}

func newBotsGetCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "get <project-id-or-key>",
		Short: "Show the bot of a project, without its key (project:read)",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			b, err := client.GetProjectBot(c.Context(), args[0])
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeProtoJSON(c.OutOrStdout(), b)
			}
			return printBot(c.OutOrStdout(), b)
		},
	}
}

// printBotKey shows a bot and its new key, if Flow made one.
func printBotKey(c *cobra.Command, opts *cliOptions, res *flowv1.ProjectBotKeyResponse) error {
	if opts.JSON {
		return writeProtoJSON(c.OutOrStdout(), res)
	}
	if err := printBot(c.OutOrStdout(), res.GetBot()); err != nil {
		return err
	}
	if res.GetPlaintextApiKey() == "" {
		return nil
	}
	_, _ = fmt.Fprintln(c.ErrOrStderr(), "Save the API key now: Flow doesn't show it again.")
	_, err := fmt.Fprintf(c.OutOrStdout(), "API key  %s\n", res.GetPlaintextApiKey())
	return err
}

func newBotsCreateCmd(opts *cliOptions) *cobra.Command {
	var roles []string
	var keyFile, keyID string
	cmd := &cobra.Command{
		Use:   "create <project-id-or-key>",
		Short: "Give a project its bot and show the bot's new API key once (bot:manage)",
		Long: "Give a project its bot and show the bot's new API key once.\n\n" +
			"With --api-key-file the bot uses a key that you already have. The key itself is not a flag, " +
			"because other users of the computer could see it there.",
		Example: `  flow bots create website --roles developer,reviewer
  flow bots create website --api-key-file ./bot.key --api-key-id flk_1a2b3c`,
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			req := &flowv1.CreateProjectBotRequest{HiveRoleAssignments: trimmed(roles)}
			key, own, err := readTextInput("", keyFile, false, c.Flags().Changed("api-key-file"), c.InOrStdin())
			if err != nil {
				return err
			}
			if own {
				if req.ApiKey = strings.TrimSpace(key); req.ApiKey == "" {
					return errors.New("--api-key-file: the file has no key")
				}
				req.BringYourOwnKey, req.ApiKeyId = true, strings.TrimSpace(keyID)
			} else if c.Flags().Changed("api-key-id") {
				return errors.New("--api-key-id needs --api-key-file")
			}
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			res, err := client.CreateProjectBot(c.Context(), args[0], req)
			if err != nil {
				return err
			}
			return printBotKey(c, opts, res)
		},
	}
	cmd.Flags().StringSliceVar(&roles, "roles", nil, "Hive roles that the bot may claim agents for, comma-separated")
	cmd.Flags().StringVar(&keyFile, "api-key-file", "", "File with an existing API key for the bot, or - for standard input (default: Flow makes a key)")
	cmd.Flags().StringVar(&keyID, "api-key-id", "", "ID of the key in --api-key-file (default: made from the key)")
	return cmd
}

func newBotsRotateKeyCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "rotate-key <project-id-or-key>",
		Short: "Replace the API key of a project's bot and show the new one once; the old one stops working (bot:manage)",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			res, err := client.RotateProjectBotKey(c.Context(), args[0])
			if err != nil {
				return err
			}
			return printBotKey(c, opts, res)
		},
	}
}

func newBotsDeleteCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "delete <project-id-or-key>",
		Short: "Delete the bot of a project; its API key stops working (bot:manage)",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			if err := client.DeleteProjectBot(c.Context(), args[0]); err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONValue(c.OutOrStdout(), map[string]any{"project": args[0], "deleted": true})
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "Deleted the bot of %s\n", args[0])
			return err
		},
	}
}
