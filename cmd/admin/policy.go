// SPDX-License-Identifier: Apache-2.0
package admin

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Flow/internal/infra"
	"github.com/Work-Fort/Flow/internal/policy"
)

func newPolicyCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "policy", Short: "Manage the policy directly in the database"}

	var db, tests, actor string
	imp := &cobra.Command{
		Use:   "import <policy-file>",
		Short: "Validate a HuJSON policy and commit it to the database",
		Long: "Validate a HuJSON policy, optionally run its assertion tests, and commit it as a\n" +
			"new revision. A running daemon picks it up on SIGHUP or restart.",
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			pol, err := policy.LoadFile(args[0])
			if err != nil {
				return err
			}
			if tests != "" {
				results, err := policy.RunTestsFile(pol, tests)
				if err != nil {
					return err
				}
				failed := 0
				for _, r := range results {
					if r.Warning != "" {
						fmt.Fprintf(c.ErrOrStderr(), "WARNING: %s: %s\n", r.Name, r.Warning)
					}
					if !r.Passed {
						fmt.Fprintf(c.OutOrStdout(), "FAIL: %s (got %s, want %s)\n", r.Name, r.Got, r.Want)
						failed++
					}
				}
				if failed > 0 {
					return fmt.Errorf("%d of %d policy tests failed; nothing imported", failed, len(results))
				}
			}

			store, err := infra.Open(db)
			if err != nil {
				return fmt.Errorf("open store: %w", err)
			}
			defer store.Close()
			mgr, err := policy.NewManager(c.Context(), store, nil, nil)
			if err != nil {
				return err
			}
			rev, err := mgr.Replace(c.Context(), policy.Change{
				Caller: policy.Caller{Name: actor, Offline: true},
				Source: policy.RevisionAdminCLI,
			}, pol)
			if err != nil {
				return err
			}
			// The log goes to a file, so tell the person importing here too.
			warnings, err := mgr.UnknownProjects(c.Context(), mgr.Current())
			if err != nil {
				fmt.Fprintf(c.ErrOrStderr(), "WARNING: could not check the project IDs in the policy: %v\n", err)
			}
			for _, w := range warnings {
				fmt.Fprintf(c.ErrOrStderr(), "WARNING: %s\n", w)
			}
			fmt.Fprintf(c.OutOrStdout(), "imported policy revision %d (sha256 %s)\n", rev.Revision, rev.SHA256)
			return nil
		},
	}
	imp.Flags().StringVar(&db, "db", "", "Database path or DSN (required)")
	imp.Flags().StringVar(&tests, "tests", "", "Policy assertion test file that must pass first")
	imp.Flags().StringVar(&actor, "actor", "admin-cli", "Actor recorded on the revision")
	_ = imp.MarkFlagRequired("db")

	cmd.AddCommand(imp)
	return cmd
}
