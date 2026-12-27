// SPDX-License-Identifier: Apache-2.0
package admin

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"
	"github.com/tailscale/hujson"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra"
)

// newCeremoniesCmd manages what hardware-key ceremonies may be for. There is no
// API for it: whoever can change it can decide what gets installed where.
func newCeremoniesCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "ceremonies", Short: "Manage the recipients and actions of hardware-key ceremonies in the database"}
	var db, actor string
	imp := &cobra.Command{
		Use:   "import <registry-file>",
		Short: "Validate a HuJSON registry and replace the one in the database",
		Long: "Validate a HuJSON file with recipients and actions, and replace the registry with\n" +
			"it. A running daemon uses it at once: open ceremonies that it no longer allows\n" +
			"can't be claimed or become ready.",
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			raw, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			reg, err := parseCeremonyRegistry(raw)
			if err != nil {
				return err
			}
			store, err := infra.Open(db)
			if err != nil {
				return fmt.Errorf("open store: %w", err)
			}
			defer store.Close()
			payload, err := json.Marshal(map[string]any{"recipients": reg.Recipients, "actions": reg.Actions})
			if err != nil {
				return err
			}
			if err := store.SetCeremonyRegistry(c.Context(), reg, &domain.AuditEvent{Type: domain.AuditEventCeremonyRegistry, AgentID: actor, Payload: payload}); err != nil {
				return err
			}
			fmt.Fprintf(c.OutOrStdout(), "imported %d recipients and %d actions\n", len(reg.Recipients), len(reg.Actions))
			return nil
		},
	}
	imp.Flags().StringVar(&actor, "actor", "admin-cli", "Actor recorded in the audit trail")
	show := &cobra.Command{
		Use:   "show",
		Short: "Print the registry as JSON",
		Args:  cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			store, err := infra.Open(db)
			if err != nil {
				return fmt.Errorf("open store: %w", err)
			}
			defer store.Close()
			reg, err := store.GetCeremonyRegistry(c.Context())
			if err != nil {
				return err
			}
			enc := json.NewEncoder(c.OutOrStdout())
			enc.SetIndent("", "  ")
			return enc.Encode(reg)
		},
	}
	for _, sub := range []*cobra.Command{imp, show} {
		sub.Flags().StringVar(&db, "db", "", "Database path or DSN (required)")
		_ = sub.MarkFlagRequired("db")
		cmd.AddCommand(sub)
	}
	return cmd
}

func parseCeremonyRegistry(raw []byte) (*domain.CeremonyRegistry, error) {
	std, err := hujson.Standardize(raw)
	if err != nil {
		return nil, fmt.Errorf("read registry: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(std))
	dec.DisallowUnknownFields()
	reg := &domain.CeremonyRegistry{}
	if err := dec.Decode(reg); err != nil {
		return nil, fmt.Errorf("read registry: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("read registry: text after the object")
	}
	return reg, reg.Validate()
}
