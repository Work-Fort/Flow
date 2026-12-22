// SPDX-License-Identifier: Apache-2.0
package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra"
)

// itemIDPattern finds work item IDs in free text such as "wi_1 (merge first)".
var itemIDPattern = regexp.MustCompile(`\bwi_[0-9A-Za-z_]+`)

func newConvertDependsOnCmd() *cobra.Command {
	var db string
	var dryRun, apply bool
	cmd := &cobra.Command{
		Use:   "convert-depends-on",
		Short: "Turn depends_on keys in work item fields into blocked_by links (once; dry run by default)",
		Long: `Turn the depends_on keys that people wrote into work item fields into
blocked_by links, and remove the keys. Without --apply it only prints what it
would do.

IDs of items that don't exist are skipped and listed. An item keeps its key
when the key names no item ID, or when a link is refused, for example because
it would close a cycle.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if apply && cmd.Flags().Changed("dry-run") && dryRun {
				return errors.New("give either --dry-run or --apply")
			}
			if !apply && !dryRun {
				return errors.New("give --apply to change items")
			}
			store, err := infra.Open(db)
			if err != nil {
				return fmt.Errorf("open store: %w", err)
			}
			defer store.Close()
			return ConvertDependsOn(cmd.Context(), store, cmd.OutOrStdout(), apply)
		},
	}
	cmd.Flags().StringVar(&db, "db", "", "Database path or DSN (required)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", true, "Only print what would change")
	cmd.Flags().BoolVar(&apply, "apply", false, "Add the links and remove the keys")
	_ = cmd.MarkFlagRequired("db")
	return cmd
}

// ConvertDependsOn links the items named in fields.depends_on of every work
// item and removes the key, or only prints that when apply is false. It goes
// on after an item it can't convert and then returns an error.
func ConvertDependsOn(ctx context.Context, store domain.Store, out io.Writer, apply bool) error {
	instances, err := store.ListInstances(ctx, "")
	if err != nil {
		return err
	}
	var converted, links, kept int
	var missing []string
	for _, inst := range instances {
		items, err := store.ListWorkItems(ctx, inst.ID, "", "", "")
		if err != nil {
			return err
		}
		for _, w := range items {
			var fields map[string]json.RawMessage
			if json.Unmarshal(w.Fields, &fields) != nil {
				continue
			}
			raw, ok := fields[domain.DependsOnField]
			if !ok {
				continue
			}
			_, _ = fmt.Fprintf(out, "%s (%s, %s): depends_on %s\n", w.ID, w.Title, w.CurrentStepID, raw)
			ids := slices.Compact(slices.Sorted(slices.Values(itemIDPattern.FindAllString(string(raw), -1))))
			if len(ids) == 0 && !emptyJSON(raw) {
				_, _ = fmt.Fprintln(out, "  kept: it names no work item ID")
				kept++
				continue
			}
			var found []string
			for _, id := range ids {
				dep, err := store.GetWorkItem(ctx, id)
				if errors.Is(err, domain.ErrNotFound) {
					_, _ = fmt.Fprintf(out, "  skipped: %s does not exist\n", id)
					missing = append(missing, w.ID+" -> "+id)
					continue
				}
				if err != nil {
					return err
				}
				_, _ = fmt.Fprintf(out, "  blocked_by %s (%s, %s)\n", id, dep.Title, dep.CurrentStepID)
				found = append(found, id)
			}
			if apply {
				_, err := store.PatchWorkItem(ctx, w.ID, &domain.WorkItemPatch{
					DependsOn:         found,
					FieldsPatch:       map[string]json.RawMessage{domain.DependsOnField: json.RawMessage("null")},
					ExpectedUpdatedAt: &w.UpdatedAt, // the key was read before
				})
				if err != nil {
					_, _ = fmt.Fprintf(out, "  kept: %v\n", err)
					kept++
					continue
				}
			}
			converted++
			links += len(found)
		}
	}
	verb := "would convert"
	if apply {
		verb = "converted"
	}
	_, _ = fmt.Fprintf(out, "%s %d items with %d links; %d items kept their key\n", verb, converted, links, kept)
	if len(missing) > 0 {
		_, _ = fmt.Fprintf(out, "items that don't exist: %s\n", strings.Join(missing, ", "))
	}
	if !apply {
		_, _ = fmt.Fprintln(out, "dry run: nothing changed; a link that would close a cycle is only found with --apply")
		return nil
	}
	if kept > 0 {
		return fmt.Errorf("%d items kept their depends_on key", kept)
	}
	return nil
}

// emptyJSON reports whether raw names nothing at all.
func emptyJSON(raw json.RawMessage) bool {
	switch strings.TrimSpace(string(raw)) {
	case "null", `""`, "[]":
		return true
	}
	return false
}
