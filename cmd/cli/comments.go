// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"errors"
	"fmt"
	"io"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	flowclient "github.com/Work-Fort/Flow/pkg/client"
)

func newItemsCommentCmd(opts *cliOptions) *cobra.Command {
	var body, bodyFile, kind string
	var attachments []string
	var noNotify bool
	cmd := &cobra.Command{
		Use:   "comment <item-id> [body]",
		Short: "Comment on a work item (notifies its Sharkfin channel)",
		Long: `Add a comment to a work item's discussion. Unless --no-notify is given, a
compact notice goes to the item's linked Sharkfin channel, pinging an
assigned agent and the @handles in the body, so that agents wake. A person is
pinged for being the item's requester or assignee only if they asked for it
("flow me preferences"); @handles in quoted lines (> ...) and code ping nobody.

The body is the second argument, --body, or --body-file (- reads stdin).`,
		Example: `  flow items comment wi_123 "Cut looks good, @showrunner-lead please check audio"
  flow items comment wi_123 --kind review --body-file notes.md --attachment att_abc`,
		Args: cobra.RangeArgs(1, 2),
		RunE: func(c *cobra.Command, args []string) error {
			text, err := commentBody(c, args, body, bodyFile)
			if err != nil {
				return err
			}
			in := flowclient.CommentInput{Body: text, AttachmentIDs: attachments, Kind: kind}
			if noNotify {
				in.NotifySharkfin = new(bool)
			}
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			cm, err := client.CreateComment(c.Context(), args[0], in)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONValue(c.OutOrStdout(), cm)
			}
			out := fmt.Sprintf("added comment %s to %s", cm.ID, cm.WorkItemID)
			if n := cm.SharkfinNotice; n != nil {
				if n.Error != "" {
					out += fmt.Sprintf(" (Sharkfin notice not posted: %s)", n.Error)
				} else {
					out += fmt.Sprintf(" (notified #%s)", n.Channel)
				}
			}
			_, err = fmt.Fprintln(c.OutOrStdout(), out)
			return err
		},
	}
	cmd.Flags().StringVar(&body, "body", "", "Comment text (Markdown)")
	cmd.Flags().StringVar(&bodyFile, "body-file", "", "Read the comment text from a file (- for stdin)")
	cmd.Flags().StringVar(&kind, "kind", "", "comment (default) or review")
	cmd.Flags().StringArrayVar(&attachments, "attachment", nil, "Attachment of the item to show with the comment (repeatable)")
	cmd.Flags().BoolVar(&noNotify, "no-notify", false, "Do not post a notice to Sharkfin")
	return cmd
}

func commentBody(c *cobra.Command, args []string, body, bodyFile string) (string, error) {
	n := 0
	for _, set := range []bool{len(args) > 1, body != "", bodyFile != ""} {
		if set {
			n++
		}
	}
	if n > 1 {
		return "", errors.New("give the body once: as an argument, --body or --body-file")
	}
	switch {
	case len(args) > 1:
		return args[1], nil
	case bodyFile == "-":
		b, err := io.ReadAll(c.InOrStdin())
		return string(b), err
	case bodyFile != "":
		b, err := os.ReadFile(bodyFile)
		return string(b), err
	}
	return body, nil
}

func newItemsCommentsCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "comments <item-id>",
		Short: "List a work item's discussion, oldest first",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			list, err := client.ListComments(c.Context(), args[0])
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONValue(c.OutOrStdout(), list)
			}
			w := c.OutOrStdout()
			for _, cm := range list {
				who := cm.AuthorPrincipal
				if cm.AuthorDisplayName != "" {
					who = cm.AuthorDisplayName + " (" + cm.AuthorPrincipal + ")"
				}
				head := fmt.Sprintf("%s  %s  %s", cm.ID, cm.CreatedAt.Format(time.RFC3339), who)
				if cm.Kind != "comment" {
					head += "  [" + cm.Kind + "]"
				}
				if cm.EditedAt != nil {
					head += "  (edited)"
				}
				if cm.Deleted {
					_, _ = fmt.Fprintf(w, "%s\n  (deleted)\n\n", head)
					continue
				}
				_, _ = fmt.Fprintln(w, head)
				for _, line := range strings.Split(cm.Body, "\n") {
					_, _ = fmt.Fprintln(w, "  "+line)
				}
				if n := cm.SharkfinNotice; n != nil && n.MessageID != 0 {
					_, _ = fmt.Fprintf(w, "  (Sharkfin: #%s, message %d)\n", strings.TrimPrefix(n.Channel, "#"), n.MessageID)
				}
				for _, a := range cm.Attachments {
					_, _ = fmt.Fprintf(w, "  📎 %s %s (%d bytes)\n", a.ID, a.Filename, a.SizeBytes)
				}
				_, _ = fmt.Fprintln(w)
			}
			return nil
		},
	}
}

func newItemsAttachCmd(opts *cliOptions) *cobra.Command {
	var sharkfinID, contentType string
	cmd := &cobra.Command{
		Use:   "attach <item-id> [file]",
		Short: "Attach a file (or a Sharkfin attachment) to a work item",
		Example: `  flow items attach wi_123 ./render.mp4
  flow items attach wi_123 --sharkfin att_abc`,
		Args: cobra.RangeArgs(1, 2),
		RunE: func(c *cobra.Command, args []string) error {
			if (len(args) == 2) == (sharkfinID != "") {
				return errors.New("give a file or --sharkfin, not both")
			}
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			var a *flowclient.Attachment
			if sharkfinID != "" {
				a, err = client.AttachSharkfinAttachment(c.Context(), args[0], sharkfinID)
			} else {
				f, ferr := os.Open(args[1])
				if ferr != nil {
					return ferr
				}
				defer f.Close()
				st, ferr := f.Stat()
				if ferr != nil {
					return ferr
				}
				ct := contentType
				if ct == "" {
					ct = mime.TypeByExtension(filepath.Ext(args[1]))
				}
				a, err = client.UploadAttachment(c.Context(), args[0], filepath.Base(args[1]), ct, f, st.Size())
			}
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONValue(c.OutOrStdout(), a)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "attached %s (%s, %d bytes) to %s\n", a.ID, a.Filename, a.SizeBytes, a.WorkItemID)
			return err
		},
	}
	cmd.Flags().StringVar(&sharkfinID, "sharkfin", "", "Copy this Sharkfin attachment, which you may read, instead of uploading a file. Needs a sign-in token, not an API key")
	cmd.Flags().StringVar(&contentType, "content-type", "", "Media type of the file (default: from its extension or content)")
	return cmd
}

func newItemsAttachmentsCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "attachments <item-id>",
		Short: "List a work item's attachments",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			list, err := client.ListAttachments(c.Context(), args[0])
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONValue(c.OutOrStdout(), list)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "ID\tCREATED\tFILENAME\tTYPE\tBYTES\tSOURCE")
			for _, a := range list {
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%s\n", a.ID, a.CreatedAt.Format(time.RFC3339), a.Filename, a.ContentType, a.SizeBytes, a.Source)
			}
			return tw.Flush()
		},
	}
}
