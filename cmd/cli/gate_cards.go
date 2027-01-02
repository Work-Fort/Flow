// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Flow/internal/workflow"
	flowclient "github.com/Work-Fort/Flow/pkg/client"
)

// gateCardTimeout is longer than Flow may take to post a card, which includes
// copying its attachments.
const gateCardTimeout = workflow.GateCardBudget + 30*time.Second

func newItemsGateCardCmd(opts *cliOptions) *cobra.Command {
	var channel, question, other string
	var options, optionAttachments, forHandles, replyTo, attachments, itemAttachments []string
	cmd := &cobra.Command{
		Use:   "gate-card <item-id>",
		Short: "Post a Sharkfin question card whose answer approves or rejects an item at its gate step",
		Long: `Post a Sharkfin question card for a work item at a gate step. The answer is
applied as the responder's approval or rejection, so the gate's guards and
approver checks apply to the responder. Earlier open cards of the item at the
step are superseded.

The card names the item and shows its step, the one before and the next. Without
--option it has "Approve" and "Send back". Approving may come with a note, and
rejecting needs one; the note becomes the comment. With --other reject and no
--option it has "Approve" and a free-text answer that rejects.

--option takes ACTION[@TRANSITION]:LABEL, in order (IDs A, B, ...):
  --option approve:Ship --option approve@publish_now:"Ship now" --option reject:"Send back"

--other adds a free-text answer and sets what it does: reject or none.

The answer mentions you, or the handles given with --reply-to instead.

--attachment takes Sharkfin attachments Flow may read, --item-attachment files
attached to the item itself (flow items attach), or latest_video for its newest
video. The first video, or else the first picture, is shown inside the card.
--option-attachment takes either kind of ID and shows the file with that option.`,
		Example: `  flow items gate-card wi_123 --for kaz
  flow items gate-card wi_123 --channel review --question "Publish episode 4?" \
    --option approve:Publish --option reject:"Needs work" --other reject --attachment att_abc
  flow items gate-card wi_123 --item-attachment latest_video
  flow items gate-card wi_123 --option approve:"Layout A" --option approve:"Layout B" \
    --option-attachment A=att_abc --option-attachment B=att_def`,
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			in := flowclient.GateCardInput{Channel: channel, Question: question, For: forHandles, ReplyTo: replyTo, AttachmentIDs: attachments, ItemAttachmentIDs: itemAttachments}
			for i, spec := range options {
				head, label, ok := strings.Cut(spec, ":")
				action, transition, _ := strings.Cut(head, "@")
				if !ok || strings.TrimSpace(label) == "" || (action != flowclient.GateCardApprove && action != flowclient.GateCardReject) {
					return fmt.Errorf("--option %q: want approve[@TRANSITION]:LABEL or reject:LABEL", spec)
				}
				in.Options = append(in.Options, flowclient.GateCardOption{
					ID: string(rune('A' + i)), Label: strings.TrimSpace(label), Action: action, TransitionID: transition,
				})
			}
			for _, spec := range optionAttachments {
				id, att, ok := strings.Cut(spec, "=")
				found := false
				for i := range in.Options {
					if ok && in.Options[i].ID == id {
						in.Options[i].AttachmentID, found = att, true
					}
				}
				if !found {
					return fmt.Errorf("--option-attachment %q: want OPTION_ID=att_..., with an option of that ID", spec)
				}
			}
			switch other {
			case "":
			case "none":
				in.AllowOther = new(bool)
			case flowclient.GateCardReject:
				allow := true
				in.AllowOther, in.OtherAction = &allow, other
			default:
				return fmt.Errorf("--other must be reject or none")
			}
			client, err := opts.apiClientTimeout(c, gateCardTimeout)
			if err != nil {
				return err
			}
			card, err := client.CreateGateCard(c.Context(), args[0], in)
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONValue(c.OutOrStdout(), card)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "posted gate card %s for %s in #%s#%d\n", card.ID, card.WorkItemID, card.Channel, card.QuestionSeq)
			return err
		},
	}
	cmd.Flags().StringVar(&channel, "channel", "", "Channel to post in (default: the instance's notify channel)")
	cmd.Flags().StringVar(&question, "question", "", "Question text (default: one naming the item and its step)")
	cmd.Flags().StringArrayVar(&options, "option", nil, "Option as ACTION[@TRANSITION]:LABEL (repeatable, in order)")
	cmd.Flags().StringArrayVar(&optionAttachments, "option-attachment", nil, "Attachment shown with an option, as OPTION_ID=att_... (repeatable): one of the item itself (or latest_video), or a Sharkfin attachment that you may read")
	cmd.Flags().StringVar(&other, "other", "", "What a free-text answer does: reject or none")
	cmd.Flags().StringArrayVar(&forHandles, "for", nil, "Only this handle's answers count (repeatable)")
	cmd.Flags().StringArrayVar(&replyTo, "reply-to", nil, "Who the answer mentions instead of you: a user, mention group or project handle (repeatable, max 10)")
	cmd.Flags().StringArrayVar(&attachments, "attachment", nil, "Sharkfin attachment that you may read, shown with the question (repeatable); Flow posts a copy. Needs a sign-in token, not an API key")
	cmd.Flags().StringArrayVar(&itemAttachments, "item-attachment", nil, "Attachment of the item itself shown with the question, or latest_video (repeatable)")
	return cmd
}

func newItemsGateCardsCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "gate-cards <item-id>",
		Short: "List a work item's gate cards, newest first",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			client, err := opts.apiClient(c)
			if err != nil {
				return err
			}
			cards, err := client.ListGateCards(c.Context(), args[0])
			if err != nil {
				return err
			}
			if opts.JSON {
				return writeJSONValue(c.OutOrStdout(), cards)
			}
			tw := newTabWriter(c.OutOrStdout())
			_, _ = fmt.Fprintln(tw, "ID\tCREATED\tSTEP\tCHANNEL\tSEQ\tSTATUS\tRESOLVED BY")
			for _, card := range cards {
				_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%s\t%s\n", card.ID, card.CreatedAt.Format(time.RFC3339),
					card.StepID, card.Channel, card.QuestionSeq, card.Status, card.ResolvedBy)
			}
			return tw.Flush()
		},
	}
}
