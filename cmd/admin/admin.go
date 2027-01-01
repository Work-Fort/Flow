// SPDX-License-Identifier: Apache-2.0
package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/transfer"
	"github.com/Work-Fort/Flow/internal/workflow"
)

func NewCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "admin", Short: "Admin commands"}
	cmd.AddCommand(newSeedCmd())
	cmd.AddCommand(newSeedVocabulariesCmd())
	cmd.AddCommand(newSeedTemplatesCmd())
	cmd.AddCommand(newKeyCmd())
	cmd.AddCommand(newPolicyCmd())
	cmd.AddCommand(newCeremoniesCmd())
	cmd.AddCommand(newConvertDependsOnCmd())
	return cmd
}

// SeedVocabularies is workflow.SeedVocabularies.
func SeedVocabularies(ctx context.Context, store domain.VocabularyStore) error {
	return workflow.SeedVocabularies(ctx, store)
}

func newSeedVocabulariesCmd() *cobra.Command {
	var db string
	cmd := &cobra.Command{
		Use:   "seed-vocabularies",
		Short: "Seed built-in SDLC and bug-tracker vocabularies",
		RunE: func(cmd *cobra.Command, args []string) error {
			store, err := infra.Open(db)
			if err != nil {
				return fmt.Errorf("open store: %w", err)
			}
			defer store.Close()
			return SeedVocabularies(context.Background(), store)
		},
	}
	cmd.Flags().StringVar(&db, "db", "", "Database path (required)")
	cmd.MarkFlagRequired("db")
	return cmd
}

func newSeedCmd() *cobra.Command {
	var db, file string
	cmd := &cobra.Command{
		Use:   "seed",
		Short: "Load a workflow template from a JSON file",
		RunE: func(cmd *cobra.Command, args []string) error {
			store, err := infra.Open(db)
			if err != nil {
				return fmt.Errorf("open store: %w", err)
			}
			defer store.Close()
			t, err := transfer.ImportTemplate(context.Background(), store, evaluators.New(), file, nil)
			if err != nil {
				return fmt.Errorf("import template: %w", err)
			}
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(t)
		},
	}
	cmd.Flags().StringVar(&db, "db", "", "Database path (required)")
	cmd.Flags().StringVar(&file, "file", "", "Path to workflow JSON template (required)")
	cmd.MarkFlagRequired("db")
	cmd.MarkFlagRequired("file")
	return cmd
}

func newSeedTemplatesCmd() *cobra.Command {
	var db string
	cmd := &cobra.Command{
		Use:   "seed-templates",
		Short: "Idempotently seed built-in access-request and dual-forge-sdlc templates",
		RunE: func(cmd *cobra.Command, _ []string) error {
			store, err := infra.Open(db)
			if err != nil {
				return fmt.Errorf("open store: %w", err)
			}
			defer store.Close()
			return workflow.SeedBuiltinTemplates(context.Background(), store)
		},
	}
	cmd.Flags().StringVar(&db, "db", "", "Database path (required)")
	cmd.MarkFlagRequired("db")
	return cmd
}
