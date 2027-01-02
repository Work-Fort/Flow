// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Limits of comments.
const (
	maxCommentBody        = 20000
	maxCommentAttachments = 20
	// maxCommentNotice is how many bytes of a comment its chat notice shows,
	// far below the 1 MiB that Sharkfin accepts for a message.
	maxCommentNotice = 8000
	// maxCommentMentions caps the handles a comment's notice pings.
	maxCommentMentions = 20
)

// CreateCommentRequest adds a comment to a work item's discussion.
type CreateCommentRequest struct {
	WorkItemID        string
	AuthorPrincipal   string
	AuthorDisplayName string
	Body              string
	AttachmentIDs     []string
	// Kind defaults to domain.CommentKindComment.
	Kind string
	// NotifySharkfin posts a notice of the comment to the item's Sharkfin
	// channel, pinging an assigned agent and the handles the body mentions, so
	// that agents wake. A person is not pinged for being the item's requester
	// or assignee unless their preferences ask for it.
	NotifySharkfin bool
}

// CommentNotice says where a comment's chat notice went.
type CommentNotice struct {
	Channel   string
	MessageID int64
	Mentions  []string
	// Error is why the notice was not posted, if it was not.
	Error string
}

// CreateComment stores a comment and, when asked, posts its notice. Errors:
//   - domain.ErrNotFound if the item does not exist
//   - domain.ErrValidation for an empty or oversized comment, or attachments
//     that are not the item's
func (s *Service) CreateComment(ctx context.Context, req CreateCommentRequest) (*domain.WorkItemComment, *CommentNotice, error) {
	w, err := s.store.GetWorkItem(ctx, req.WorkItemID)
	if err != nil {
		return nil, nil, err
	}
	kind := cmpOr(strings.TrimSpace(req.Kind), domain.CommentKindComment)
	switch kind {
	case domain.CommentKindComment, domain.CommentKindReview, domain.CommentKindSystem:
	default:
		return nil, nil, fmt.Errorf("%w: kind must be comment, review or system, not %q", domain.ErrValidation, kind)
	}
	body := strings.TrimSpace(req.Body)
	ids, err := s.checkCommentAttachments(ctx, w.ID, req.AttachmentIDs)
	if err != nil {
		return nil, nil, err
	}
	if err := checkCommentBody(body, ids); err != nil {
		return nil, nil, err
	}
	c := &domain.WorkItemComment{
		ID: newID("cmt"), WorkItemID: w.ID, AuthorPrincipal: strings.TrimSpace(req.AuthorPrincipal),
		AuthorDisplayName: cleanText(req.AuthorDisplayName, 200), Body: body, AttachmentIDs: ids, Kind: kind,
		CreatedAt: domain.NormalizeTimestamp(time.Now()),
	}
	if err := s.store.CreateWorkItemComment(ctx, c); err != nil {
		return nil, nil, err
	}
	// Before the notice, so that readers do not wait for the chat.
	s.hints.send(ItemHint{InstanceID: w.InstanceID, WorkItemID: w.ID, Event: HintCommentCreated})
	var notice *CommentNotice
	if req.NotifySharkfin {
		notice = s.notifyComment(ctx, w, c)
	}
	return c, notice, nil
}

func checkCommentBody(body string, ids []string) error {
	if body == "" && len(ids) == 0 {
		return fmt.Errorf("%w: a comment needs a body or attachments", domain.ErrValidation)
	}
	if len(body) > maxCommentBody {
		return fmt.Errorf("%w: body is longer than %d characters", domain.ErrValidation, maxCommentBody)
	}
	return nil
}

// checkCommentAttachments refuses attachments that are not the item's.
func (s *Service) checkCommentAttachments(ctx context.Context, workItemID string, in []string) ([]string, error) {
	if len(in) > maxCommentAttachments {
		return nil, fmt.Errorf("%w: at most %d attachments", domain.ErrValidation, maxCommentAttachments)
	}
	var out []string
	for _, id := range in {
		id = strings.TrimSpace(id)
		if id == "" || slices.Contains(out, id) {
			continue
		}
		if _, err := s.GetAttachment(ctx, workItemID, id); err != nil {
			return nil, fmt.Errorf("%w: attachment %s is not an attachment of %s", domain.ErrValidation, id, workItemID)
		}
		out = append(out, id)
	}
	return out, nil
}

// ListComments returns a work item's comments, oldest first, deleted ones
// included (callers show them as deleted).
func (s *Service) ListComments(ctx context.Context, workItemID string) ([]*domain.WorkItemComment, error) {
	if _, err := s.store.GetWorkItem(ctx, workItemID); err != nil {
		return nil, err
	}
	return s.store.ListWorkItemComments(ctx, workItemID)
}

// getComment returns a comment of a work item.
func (s *Service) getComment(ctx context.Context, workItemID, commentID string) (*domain.WorkItemComment, error) {
	c, err := s.store.GetWorkItemComment(ctx, commentID)
	if err != nil {
		return nil, err
	}
	if c.WorkItemID != workItemID {
		return nil, fmt.Errorf("%w: comment %s", domain.ErrNotFound, commentID)
	}
	return c, nil
}

// UpdateCommentRequest edits a comment.
type UpdateCommentRequest struct {
	WorkItemID string
	CommentID  string
	// Body and AttachmentIDs, when set, replace the comment's.
	Body          *string
	AttachmentIDs *[]string
	// Caller is the authenticated caller; only the author may edit.
	Caller string
}

// UpdateComment edits a comment. Errors:
//   - domain.ErrNotFound if the item has no such comment
//   - domain.ErrPermissionDenied unless the caller wrote it
//   - domain.ErrInvalidState for a deleted comment
func (s *Service) UpdateComment(ctx context.Context, req UpdateCommentRequest) (*domain.WorkItemComment, error) {
	c, err := s.getComment(ctx, req.WorkItemID, req.CommentID)
	if err != nil {
		return nil, err
	}
	if !sameHandle(c.AuthorPrincipal, req.Caller) {
		return nil, fmt.Errorf("%w: only the author may edit a comment", domain.ErrPermissionDenied)
	}
	if c.DeletedAt != nil {
		return nil, fmt.Errorf("%w: comment %s is deleted", domain.ErrInvalidState, c.ID)
	}
	if req.Body != nil {
		c.Body = strings.TrimSpace(*req.Body)
	}
	if req.AttachmentIDs != nil {
		if c.AttachmentIDs, err = s.checkCommentAttachments(ctx, c.WorkItemID, *req.AttachmentIDs); err != nil {
			return nil, err
		}
	}
	if err := checkCommentBody(c.Body, c.AttachmentIDs); err != nil {
		return nil, err
	}
	now := domain.NormalizeTimestamp(time.Now())
	c.EditedAt = &now
	if err := s.store.UpdateWorkItemComment(ctx, c); err != nil {
		return nil, err
	}
	s.hintItem(ctx, c.WorkItemID, HintCommentUpdated)
	return c, nil
}

// DeleteComment marks a comment deleted. The author or a project admin may
// delete it; deleting a deleted comment changes nothing. Errors:
//   - domain.ErrNotFound if the item has no such comment
//   - domain.ErrPermissionDenied for anyone else
func (s *Service) DeleteComment(ctx context.Context, workItemID, commentID, caller string, admin bool) (*domain.WorkItemComment, error) {
	c, err := s.getComment(ctx, workItemID, commentID)
	if err != nil {
		return nil, err
	}
	if !admin && !sameHandle(c.AuthorPrincipal, caller) {
		return nil, fmt.Errorf("%w: only the author or a project admin may delete a comment", domain.ErrPermissionDenied)
	}
	if c.DeletedAt != nil {
		return c, nil
	}
	now := domain.NormalizeTimestamp(time.Now())
	c.DeletedAt = &now
	if err := s.store.UpdateWorkItemComment(ctx, c); err != nil {
		return nil, err
	}
	s.hintItem(ctx, c.WorkItemID, HintCommentDeleted)
	return c, nil
}

func sameHandle(a, b string) bool {
	a, b = normalizeHandle(a), normalizeHandle(b)
	return a != "" && a == b
}

// mentionPattern finds @handles in a comment body. A letter, digit or mark
// of any script, or an ellipsis (a shortened address), before the @ makes it
// part of an email address.
var mentionPattern = regexp.MustCompile(`(?:^|[^\p{L}\p{N}\p{M}_…@/.])@([A-Za-z0-9][A-Za-z0-9._-]{0,63})`)

// handlePattern finds every @handle, whatever precedes it.
var handlePattern = regexp.MustCompile(`@([A-Za-z0-9][A-Za-z0-9._-]{0,63})`)

// domainPattern matches a token that ends like a domain name
// (`users.noreply.invalid`), which is no handle.
var domainPattern = regexp.MustCompile(`\.[A-Za-z]+$`)

// bodyMentions returns the handles a body mentions, in order, once each.
// Like Sharkfin's parser it skips npm scopes (`@workfort/auth`) and
// anything inside inline code or fenced code blocks. It also skips quoted
// lines (`> ...`), domains and the parts of email addresses.
func bodyMentions(body string) []string {
	body = stripCodeAndQuotes(body)
	var out []string
	for _, m := range mentionPattern.FindAllStringSubmatchIndex(body, -1) {
		if m[1] < len(body) && body[m[1]] == '/' {
			continue
		}
		h := strings.ToLower(strings.TrimRight(body[m[2]:m[3]], "._-"))
		if h != "" && !domainPattern.MatchString(h) && !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	return out
}

// defuseMentions puts a zero-width space after the @ of every handle in s that
// is not in keep, so that no reader of the text takes it for a mention. It
// leaves email addresses and paths alone, but not a handle after an underscore
// (`_@flow_`), which Sharkfin takes for a mention.
func defuseMentions(s string, keep []string) string {
	var b strings.Builder
	last := 0
	for _, m := range handlePattern.FindAllStringSubmatchIndex(s, -1) {
		before, _ := utf8.DecodeLastRuneInString(s[:m[0]])
		if m[0] > 0 && (unicode.In(before, unicode.L, unicode.N, unicode.M) || strings.ContainsRune("…@/.", before)) {
			continue
		}
		if slices.Contains(keep, strings.ToLower(strings.TrimRight(s[m[2]:m[3]], "._-"))) {
			continue
		}
		b.WriteString(s[last:m[2]])
		b.WriteString("\u200b")
		last = m[2]
	}
	b.WriteString(s[last:])
	return b.String()
}

// cleanLines removes control and invisible formatting characters from
// untrusted text like cleanText, but keeps its line breaks and indentation.
func cleanLines(s string) string {
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(s)
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n', r == '\t':
			return r
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), r == unicode.ReplacementChar:
			return -1
		}
		return r
	}, s)
	return strings.TrimRight(strings.TrimLeft(s, "\n"), " \t\n")
}

// quoteLines renders text as a Markdown blockquote.
func quoteLines(s string) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight("> "+line, " \t")
	}
	return strings.Join(lines, "\n")
}

// stripCodeAndQuotes blanks out fenced code blocks, inline code spans and
// blockquote lines, keeping line breaks so the text around them still splits
// into words.
func stripCodeAndQuotes(body string) string {
	lines := strings.Split(body, "\n")
	fence := ""
	for i, line := range lines {
		t := strings.TrimLeft(line, " ")
		if fence == "" {
			if f := fenceMarker(t); f != "" && len(line)-len(t) <= 3 {
				fence = f
				lines[i] = ""
				continue
			}
			if strings.HasPrefix(strings.TrimLeft(line, " \t"), ">") {
				lines[i] = ""
				continue
			}
			lines[i] = stripInlineCode(line)
			continue
		}
		if strings.HasPrefix(t, fence) && strings.Trim(t, fence[:1]) == "" {
			fence = ""
		}
		lines[i] = ""
	}
	return strings.Join(lines, "\n")
}

// fenceMarker returns the run of three or more backticks or tildes a line
// opens a fenced code block with, or "".
func fenceMarker(t string) string {
	for _, c := range []byte{'`', '~'} {
		n := 0
		for n < len(t) && t[n] == c {
			n++
		}
		if n >= 3 {
			return t[:n]
		}
	}
	return ""
}

// stripInlineCode blanks out `code` spans on one line, matching backtick
// runs of equal length; an unmatched run is left as text.
func stripInlineCode(line string) string {
	var b strings.Builder
	for i := 0; i < len(line); {
		if line[i] != '`' {
			b.WriteByte(line[i])
			i++
			continue
		}
		n := 0
		for i+n < len(line) && line[i+n] == '`' {
			n++
		}
		run := line[i : i+n]
		end := -1
		for j := i + n; j < len(line); {
			k := strings.Index(line[j:], run)
			if k < 0 {
				break
			}
			k += j
			m := k + n
			if m < len(line) && line[m] == '`' {
				for m < len(line) && line[m] == '`' {
					m++
				}
				j = m
				continue
			}
			end = k
			break
		}
		if end < 0 {
			b.WriteString(run)
			i += n
			continue
		}
		b.WriteByte(' ')
		i = end + n
	}
	return b.String()
}

// commentKind is the kind of notice a comment's notice is.
func commentKind(c *domain.WorkItemComment) domain.NoticeKind {
	if c.Kind == domain.CommentKindReview {
		return domain.NoticeReviews
	}
	return domain.NoticeComments
}

// commentMentions are the handles a comment's notice pings, never the author:
// the item's assignee if it is an agent, the handles the body mentions, and
// the requester and assignee if they are people who asked for it (see
// noticeTags).
func (s *Service) commentMentions(ctx context.Context, w *domain.WorkItem, c *domain.WorkItemComment) []string {
	dir := s.listPrincipals(ctx)
	author := directoryPerson(dir, c.AuthorPrincipal)
	var out []string
	add := func(h string) {
		h = normalizeHandle(h)
		if h == "" || sameHandle(h, c.AuthorPrincipal) || author != nil && sameHandle(h, personHandle(author)) ||
			slices.Contains(out, h) || len(out) >= maxCommentMentions {
			return
		}
		out = append(out, h)
	}
	if directoryPerson(dir, w.AssignedAgentID) == nil {
		add(w.AssignedAgentID)
	}
	for _, h := range bodyMentions(c.Body) {
		add(h)
	}
	for _, h := range s.noticeTags(ctx, commentKind(c), w, nil) {
		add(h)
	}
	return out
}

// notifyComment posts the notice of a new comment to the item's channel, and
// records on the comment which message it became.
func (s *Service) notifyComment(ctx context.Context, w *domain.WorkItem, c *domain.WorkItemComment) *CommentNotice {
	inst, _ := s.store.GetInstance(ctx, w.InstanceID)
	n := &CommentNotice{Channel: s.commentChannel(ctx, inst, w), Mentions: s.commentMentions(ctx, w, c)}
	if s.chat == nil || n.Channel == "" {
		n.Error = "no chat provider or channel"
		log.Info("comment notice not posted (no chat provider or channel)", "work_item", w.ID, "comment", c.ID)
		return n
	}
	// The client chooses the display name, so it never replaces the author.
	author := cmpOr(c.AuthorPrincipal, "someone")
	if n := c.AuthorDisplayName; n != "" && !sameHandle(n, author) {
		author = cleanText(n, 50) + " (" + author + ")"
	}
	text := fmt.Sprintf("💬 %s commented on %s", mdCode(author, 100), itemLabel(w))
	if c.Kind == domain.CommentKindReview {
		text = fmt.Sprintf("📝 %s reviewed %s", mdCode(author, 100), itemLabel(w))
	}
	if body := cleanLines(c.Body); body != "" {
		// Quoted handles and ones the cut shortened stay in the text, but only
		// the handles this notice pings may look like mentions.
		text += ":\n" + quoteLines(defuseMentions(truncate(body, maxCommentNotice), n.Mentions))
		if len(body) > maxCommentNotice {
			// The blank line ends the quote, and a code block the cut left open.
			text += "\n\n(truncated)"
		}
	}
	if k := len(c.AttachmentIDs); k > 0 {
		text += fmt.Sprintf("\n📎 %d attachment(s)", k)
	}
	res, err := s.sendNotice(context.WithoutCancel(ctx), inst, domain.ChatNotice{
		Channel: n.Channel, Content: text, Mentions: n.Mentions, IdempotencyKey: noticeKey("comment:"+c.ID, n.Channel),
	}, map[string]any{"work_item_id": w.ID, "comment_id": c.ID})
	if err != nil {
		n.Error = err.Error()
		log.Warn("comment notice failed", "work_item", w.ID, "comment", c.ID, "channel", n.Channel, "err", err)
		return n
	}
	n.MessageID = res.MessageID
	if n.MessageID == 0 {
		return n
	}
	// The notice is out: a lost link only costs the reactions shown with the comment.
	if err := s.store.SetWorkItemCommentNotice(context.WithoutCancel(ctx), c.ID, n.Channel, n.MessageID); err != nil {
		log.Warn("comment notice posted, but not recorded", "work_item", w.ID, "comment", c.ID, "channel", n.Channel, "err", err)
		return n
	}
	c.SharkfinChannel, c.SharkfinMessageID = n.Channel, n.MessageID
	// Who read the comment at its first hint does not know its message yet.
	s.hints.send(ItemHint{InstanceID: w.InstanceID, WorkItemID: w.ID, Event: HintCommentUpdated})
	return n
}

// commentChannel is where a comment's notice goes: the item's linked
// Sharkfin channel, else its notify channel.
func (s *Service) commentChannel(ctx context.Context, inst *domain.WorkflowInstance, w *domain.WorkItem) string {
	if l := s.SharkfinLink(ctx, w); l != nil && l.Channel != "" {
		return l.Channel
	}
	cfg, _ := runtimeConfig(inst)
	return s.workerNotifyChannel(ctx, inst, cfg, w)
}

// SharkfinLink is the Sharkfin message a work item is discussed at.
type SharkfinLink struct {
	Channel string
	// Seq is the message's sequence number in the channel; 0 links the
	// channel only.
	Seq int64
	// Source is "fields" (sharkfin_channel and sharkfin_seq) or
	// "gate_card".
	Source     string
	GateCardID string
}

// SharkfinLink returns the item's linked Sharkfin message: the
// sharkfin_channel and sharkfin_seq fields, else its newest open gate card,
// else its newest gate card. Nil when there is none.
func (s *Service) SharkfinLink(ctx context.Context, w *domain.WorkItem) *SharkfinLink {
	if ch := strings.TrimPrefix(strings.TrimSpace(stringField(w.Fields, "sharkfin_channel")), "#"); ch != "" {
		l := &SharkfinLink{Channel: ch, Source: "fields"}
		switch v := decodeFieldsMap(w.Fields)["sharkfin_seq"].(type) {
		case float64:
			l.Seq = int64(v)
		case string:
			l.Seq, _ = strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		}
		return l
	}
	cards, err := s.store.ListGateCardsByWorkItem(ctx, w.ID)
	if err != nil || len(cards) == 0 {
		return nil
	}
	pick := cards[0]
	for _, c := range cards {
		if c.Status == domain.GateCardOpen {
			pick = c
			break
		}
	}
	return &SharkfinLink{Channel: pick.Channel, Seq: pick.QuestionSeq, Source: "gate_card", GateCardID: pick.ID}
}
