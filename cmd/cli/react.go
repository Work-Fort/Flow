// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	flowclient "github.com/Work-Fort/Flow/pkg/client"
	sharkfinv1 "github.com/Work-Fort/Proto/gen/go/workfort/sharkfin/v1"
	"github.com/Work-Fort/Proto/wire"
)

func newItemsReactCmd(opts *cliOptions) *cobra.Command {
	var customID string
	var remove, list bool
	cmd := &cobra.Command{
		Use:   "react <item-id> <comment-id> [emoji]",
		Short: "Add, remove or list the reactions to a comment",
		Long: `Add your reaction to a comment (👍 unless you name another emoji), remove it or
list everyone's. These are the reactions of the Sharkfin message that the
comment's notice became, so they show in both places. A comment without a
notice has none.

Sharkfin gets the call from you, not from Flow: you need to be able to read, and
react in, the message's channel. Your Sharkfin address and sign-in come from
SHARKFIN_URL and SHARKFIN_TOKEN_FILE. Without SHARKFIN_URL, and with a Flow URL
that ends in /api/flow, it is the Sharkfin next to it, with your Flow sign-in.`,
		Example: `  flow items react wi_123 cmt_abc
  flow items react wi_123 cmt_abc 🎉 --remove
  flow items react wi_123 cmt_abc --custom-emoji <emoji-id>
  flow items react wi_123 cmt_abc --list`,
		Args: cobra.RangeArgs(2, 3),
		RunE: func(c *cobra.Command, args []string) error {
			r := flowclient.Reaction{CustomEmojiID: strings.TrimSpace(customID)}
			if len(args) == 3 {
				if r.Emoji = strings.TrimSpace(args[2]); r.Emoji == "" {
					return errors.New("the emoji is empty")
				}
			}
			switch {
			case list && (remove || r != flowclient.Reaction{}):
				return errors.New("--list takes no emoji and no --remove")
			case r.Emoji != "" && r.CustomEmojiID != "":
				return errors.New("give an emoji or --custom-emoji, not both")
			case r == flowclient.Reaction{}:
				r.Emoji = "👍"
			}
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			messageID, err := commentMessage(c.Context(), client, args[0], args[1])
			if err != nil {
				return err
			}
			sharkfin, err := opts.Client.NewSharkfinClient(30 * time.Second)
			if err != nil {
				return err
			}
			if list {
				res, err := sharkfin.Reactions(c.Context(), messageID)
				if err != nil {
					return err
				}
				return writeReactions(c.OutOrStdout(), opts.JSON, res, res.GetReactions())
			}
			change := sharkfin.AddReaction
			if remove {
				change = sharkfin.RemoveReaction
			}
			res, err := change(c.Context(), messageID, r)
			if err != nil {
				return err
			}
			return writeReactions(c.OutOrStdout(), opts.JSON, res, res.GetReactions())
		},
	}
	cmd.Flags().StringVar(&customID, "custom-emoji", "", "React with the custom emoji that has this ID")
	cmd.Flags().BoolVar(&remove, "remove", false, "Remove your reaction")
	cmd.Flags().BoolVar(&list, "list", false, "List the reactions")
	return cmd
}

// commentMessage returns the ID of the Sharkfin message that the comment's notice
// became.
func commentMessage(ctx context.Context, client *flowclient.APIClient, itemID, commentID string) (int64, error) {
	comments, err := client.ListComments(ctx, itemID)
	if err != nil {
		return 0, err
	}
	for _, cm := range comments {
		if cm.ID != commentID {
			continue
		}
		if cm.SharkfinNotice == nil || cm.SharkfinNotice.MessageID == 0 {
			return 0, fmt.Errorf("comment %s has no Sharkfin message to react to", commentID)
		}
		return cm.SharkfinNotice.MessageID, nil
	}
	return 0, fmt.Errorf("%s has no comment %s", itemID, commentID)
}

// writeReactions prints the reactions a message has now, one emoji per line.
func writeReactions(w io.Writer, asJSON bool, answer proto.Message, groups []*sharkfinv1.ReactionGroup) error {
	if asJSON {
		b, err := wire.Marshal(answer)
		if err != nil {
			return err
		}
		return writeJSONBytes(w, b)
	}
	if len(groups) == 0 {
		_, err := fmt.Fprintln(w, "no reactions")
		return err
	}
	for _, g := range groups {
		line := fmt.Sprintf("%s %d (%s)", g.GetEmoji(), g.GetCount(), strings.Join(g.GetUsers(), ", "))
		if id := g.GetCustomEmojiId(); id != "" {
			line += " " + id
		}
		if _, err := fmt.Fprintln(w, line); err != nil {
			return err
		}
	}
	return nil
}
