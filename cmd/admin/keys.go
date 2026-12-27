// SPDX-License-Identifier: Apache-2.0
package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra"
)

func newKeyCmd() *cobra.Command {
	keyCmd := &cobra.Command{
		Use:   "key",
		Short: "Manage Flow scoped API keys (flk_*)",
	}
	keyCmd.AddCommand(newKeyCreateCmd(), newKeyListCmd(), newKeyRevokeCmd())
	return keyCmd
}

func newKeyCreateCmd() *cobra.Command {
	var db, name, principal, project string
	var groups []string
	var ttlHours int
	var agent bool

	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a scoped API key",
		RunE: func(cmd *cobra.Command, _ []string) error {
			store, err := infra.Open(db)
			if err != nil {
				return fmt.Errorf("open store: %w", err)
			}
			defer store.Close()

			plaintext, keyID, keyHash, err := flowauth.GenerateKey()
			if err != nil {
				return err
			}
			var expiresAt *time.Time
			if ttlHours > 0 {
				t := time.Now().UTC().Add(time.Duration(ttlHours) * time.Hour)
				expiresAt = &t
			}
			if groups == nil {
				groups = []string{}
			}
			k := &domain.APIKey{
				ID:        keyID,
				Name:      strings.TrimSpace(name),
				Principal: strings.TrimSpace(principal),
				Project:   strings.TrimSpace(project),
				Groups:    groups,
				KeyHash:   keyHash,
				ExpiresAt: expiresAt,
				CreatedAt: time.Now().UTC(),
				Agent:     agent,
			}
			if err := store.CreateAPIKey(context.Background(), k); err != nil {
				return err
			}
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(map[string]any{
				"key":               k,
				"plaintext_api_key": plaintext,
			})
		},
	}

	cmd.Flags().StringVar(&db, "db", "", "Database path or DSN (required)")
	cmd.Flags().StringVar(&name, "name", "", "Human-readable key label (required)")
	cmd.Flags().StringVar(&principal, "principal", "", "Principal name bound to the key (required)")
	cmd.Flags().BoolVar(&agent, "agent", false, "The key is for the Hive agent whose exact ID is --principal: it may merge and publish as that agent")
	cmd.Flags().StringVar(&project, "project", "", "Optional project scope")
	cmd.Flags().StringSliceVar(&groups, "groups", nil, "Optional policy groups")
	cmd.Flags().IntVar(&ttlHours, "ttl-hours", 0, "Optional lifetime in hours (0 = non-expiring)")
	cmd.MarkFlagRequired("db")
	cmd.MarkFlagRequired("name")
	cmd.MarkFlagRequired("principal")
	return cmd
}

func newKeyListCmd() *cobra.Command {
	var db string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List scoped API keys",
		RunE: func(cmd *cobra.Command, _ []string) error {
			store, err := infra.Open(db)
			if err != nil {
				return fmt.Errorf("open store: %w", err)
			}
			defer store.Close()

			keys, err := store.ListAPIKeys(context.Background())
			if err != nil {
				return err
			}
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(keys)
		},
	}
	cmd.Flags().StringVar(&db, "db", "", "Database path or DSN (required)")
	cmd.MarkFlagRequired("db")
	return cmd
}

func newKeyRevokeCmd() *cobra.Command {
	var db, id string
	cmd := &cobra.Command{
		Use:   "revoke",
		Short: "Revoke a scoped API key by ID",
		RunE: func(cmd *cobra.Command, _ []string) error {
			store, err := infra.Open(db)
			if err != nil {
				return fmt.Errorf("open store: %w", err)
			}
			defer store.Close()

			if err := store.RevokeAPIKey(context.Background(), id, time.Now().UTC()); err != nil {
				return err
			}
			fmt.Printf("revoked %s\n", id)
			return nil
		},
	}
	cmd.Flags().StringVar(&db, "db", "", "Database path or DSN (required)")
	cmd.Flags().StringVar(&id, "id", "", "API key ID (required)")
	cmd.MarkFlagRequired("db")
	cmd.MarkFlagRequired("id")
	return cmd
}
