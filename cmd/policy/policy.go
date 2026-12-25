// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"fmt"

	"github.com/spf13/cobra"

	internalpolicy "github.com/Work-Fort/Flow/internal/policy"
)

// NewCmd creates the policy subcommand for validating HuJSON policy files.
func NewCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "policy",
		Short: "Validate policy files and manage the daemon policy",
	}

	checkCmd := &cobra.Command{
		Use:   "check <policy-file> [tests-file]",
		Short: "Validate a policy file and optionally run policy assertion tests",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			pol, err := internalpolicy.LoadFile(args[0])
			if err != nil {
				return err
			}
			// Files with such entries still load, but cannot be imported.
			if err := pol.ValidateForWrite(); err != nil {
				return err
			}
			fmt.Printf("policy OK: %s (%d groups, %d flow rules)\n", args[0], len(pol.Groups), len(pol.Flow))

			for _, w := range append(pol.WildcardWarnings(), pol.PrivilegedTeamWarnings()...) {
				fmt.Fprintf(cmd.ErrOrStderr(), "WARNING: %s\n", w)
			}

			if len(args) == 2 {
				results, err := internalpolicy.RunTestsFile(pol, args[1])
				if err != nil {
					return err
				}
				failed := 0
				for _, r := range results {
					if r.Warning != "" {
						fmt.Fprintf(cmd.ErrOrStderr(), "WARNING: %s: %s\n", r.Name, r.Warning)
					}
					if r.Passed {
						fmt.Printf("PASS: %s\n", r.Name)
					} else {
						fmt.Printf("FAIL: %s (got %s, want %s)\n", r.Name, r.Got, r.Want)
						failed++
					}
				}
				if failed > 0 {
					return fmt.Errorf("%d of %d policy tests failed", failed, len(results))
				}
				fmt.Printf("all %d policy tests passed\n", len(results))
			}
			return nil
		},
	}

	cmd.AddCommand(checkCmd)
	cmd.AddCommand(remoteCommands()...)
	return cmd
}
