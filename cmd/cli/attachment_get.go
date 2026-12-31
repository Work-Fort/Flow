// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	flowclient "github.com/Work-Fort/Flow/pkg/client"
)

func newItemsAttachmentCmd(opts *cliOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "attachment",
		Short: "Work with one attachment of a work item",
	}
	cmd.AddCommand(newItemsAttachmentGetCmd(opts), newItemsAttachmentDeleteCmd(opts))
	return cmd
}

func newItemsAttachmentGetCmd(opts *cliOptions) *cobra.Command {
	var output string
	cmd := &cobra.Command{
		Use:   "get <item-id> <att-id>",
		Short: "Download an attachment of a work item",
		Long: `Download an attachment of a work item.

Without --output the file gets the attachment's filename in the current
directory, and an existing file is not replaced.`,
		Example: `  flow items attachment get wi_123 att_abc
  flow items attachment get wi_123 att_abc -o /tmp/shot.png
  flow items attachment get wi_123 att_abc -o - | less`,
		Args: cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			a, err := client.GetAttachment(c.Context(), args[0], args[1])
			if err != nil {
				return err
			}
			body, err := client.OpenAttachment(c.Context(), a)
			if err != nil {
				return err
			}
			defer body.Close()
			if output == "-" {
				return copyAttachment(c.OutOrStdout(), body, a)
			}
			path, replace := attachmentPath(output, a)
			if err := saveAttachment(path, replace, body, a); err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONValue(c.OutOrStdout(), map[string]any{
					"id": a.ID, "work_item_id": a.WorkItemID, "filename": a.Filename,
					"content_type": a.ContentType, "size_bytes": a.SizeBytes, "path": path,
				})
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "saved %s to %s (%d bytes)\n", a.ID, path, a.SizeBytes)
			return err
		},
	}
	cmd.Flags().StringVarP(&output, "output", "o", "", "File or existing directory to write to, or - for standard output (default: the attachment's filename in the current directory)")
	return cmd
}

func newItemsAttachmentDeleteCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "delete <item-id> <att-id>",
		Short: "Delete an attachment of a work item and its file for good (work_item:transition)",
		Long: "Delete an attachment of a work item and its file for good.\n\n" +
			"Flow refuses to delete a file that a gate of the item names.",
		Args: cobra.ExactArgs(2),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			if err := client.DeleteAttachment(c.Context(), args[0], args[1]); err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONValue(c.OutOrStdout(), map[string]any{"id": args[1], "work_item_id": args[0], "deleted": true})
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "Deleted %s of %s\n", args[1], args[0])
			return err
		},
	}
}

// attachmentPath returns where to save a, and whether a file there may be
// replaced: only one the user named, never one the uploader's filename hits.
func attachmentPath(output string, a *flowclient.Attachment) (path string, replace bool) {
	if output != "" {
		if st, err := os.Stat(output); err != nil || !st.IsDir() {
			return output, true
		}
	}
	name := filepath.Base(a.Filename)
	if !filepath.IsLocal(name) || name == "." {
		name = a.ID
	}
	return filepath.Join(output, name), false
}

// saveAttachment writes body to path and removes the file again when the
// download fails.
func saveAttachment(path string, replace bool, body io.Reader, a *flowclient.Attachment) error {
	flags := os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	if !replace {
		flags = os.O_WRONLY | os.O_CREATE | os.O_EXCL
	}
	f, err := os.OpenFile(path, flags, 0o644)
	if !replace && errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%s already exists; name the file to write with --output", path)
	}
	if err != nil {
		return err
	}
	st, statErr := f.Stat()
	err = errors.Join(statErr, copyAttachment(f, body, a))
	err = errors.Join(err, f.Close())
	if err != nil && statErr == nil && st.Mode().IsRegular() {
		_ = os.Remove(path)
	}
	return err
}

func copyAttachment(w io.Writer, body io.Reader, a *flowclient.Attachment) error {
	n, err := io.Copy(w, body)
	if err != nil {
		return fmt.Errorf("download %s: %w", a.ID, err)
	}
	if n != a.SizeBytes {
		return fmt.Errorf("download %s: got %d bytes, want %d", a.ID, n, a.SizeBytes)
	}
	return nil
}
