// SPDX-License-Identifier: GPL-2.0-only
package audit

import (
	"fmt"

	"github.com/spf13/cobra"

	internalaudit "github.com/Work-Fort/Flow/internal/audit"
)

// NewCmd creates the audit subcommand tree.
func NewCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "audit",
		Short: "Inspect and verify tamper-evident audit logs",
	}

	var startSeq uint64
	var genesisHash string

	verifyCmd := &cobra.Command{
		Use:   "verify <file-or-dir>",
		Short: "Verify SHA-256 hash chain continuity of a JSONL audit sink file or directory",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			res, err := internalaudit.VerifyPath(args[0], internalaudit.VerifyOptions{
				StartSeq:    startSeq,
				GenesisHash: genesisHash,
			})
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "audit chain OK: %s (%d records, seq %d..%d, head=%s)\n",
				args[0], res.Records, res.FirstSeq, res.LastSeq, res.HeadHash)
			return nil
		},
	}
	verifyCmd.Flags().Uint64Var(&startSeq, "start-seq", 0, "Expected first sequence number (0 defaults to 1)")
	verifyCmd.Flags().StringVar(&genesisHash, "genesis-hash", "", "Expected prev_hash for the first record (empty defaults to genesis zeros)")

	cmd.AddCommand(verifyCmd)
	return cmd
}
