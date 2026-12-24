// SPDX-License-Identifier: Apache-2.0
package sharkfin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
	sharkfinv1 "github.com/Work-Fort/Proto/gen/go/workfort/sharkfin/v1"
)

var (
	_ domain.ChatQuestions            = (*Adapter)(nil)
	_ domain.ChatAttachmentDownloader = (*Adapter)(nil)
)

// AskQuestion implements domain.ChatQuestions with
// POST /api/v1/channels/{channel}/ask. Answers arrive as a2ui.responded
// webhooks to the question author's registered webhooks. When Sharkfin
// refuses the card with files inside it, it is posted again without: the
// files are then shown below the card.
func (a *Adapter) AskQuestion(ctx context.Context, q domain.ChatQuestion) (int64, int64, error) {
	body, inCard := askRequest(q)
	var out sharkfinv1.AskQuestionResponse
	path := "/api/v1/channels/" + url.PathEscape(q.Channel) + "/ask"
	err := a.client.do(ctx, http.MethodPost, path, body, &out)
	// Only a refusal is certain not to have posted the card.
	if inCard && errors.Is(err, domain.ErrValidation) {
		log.Warn("sharkfin refused the files inside the card; posting them below it", "channel", q.Channel, "err", err)
		body.Media = ""
		for _, o := range body.Options {
			o.Image, o.Media = "", ""
		}
		err = a.client.do(ctx, http.MethodPost, path, body, &out)
	}
	if err != nil {
		a.postFailed()
		return 0, 0, fmt.Errorf("sharkfin ask in %s: %w", q.Channel, err)
	}
	if out.GetId() == 0 {
		return 0, 0, fmt.Errorf("sharkfin ask in %s: answer has no message id", q.Channel)
	}
	return out.GetId(), out.GetSeq(), nil
}

// askRequest is the request that posts q, and whether it shows files inside
// the card. Sharkfin refuses a file inside the card that is not also in
// attachment_ids.
func askRequest(q domain.ChatQuestion) (req *sharkfinv1.AskQuestionRequest, inCard bool) {
	req = &sharkfinv1.AskQuestionRequest{
		Question: q.Question, Multi: q.Multi, Other: q.AllowOther, For: q.For,
		AttachmentIds: slices.Clone(q.AttachmentIDs), Media: q.MediaID,
	}
	inCard = q.MediaID != ""
	for _, o := range q.Options {
		opt := &sharkfinv1.QuestionOption{Id: o.ID, Label: o.Label}
		if o.AttachmentID != "" {
			inCard = true
			if o.Video {
				opt.Media = o.AttachmentID
			} else {
				opt.Image = o.AttachmentID
			}
			if !slices.Contains(req.AttachmentIds, o.AttachmentID) {
				req.AttachmentIds = append(req.AttachmentIds, o.AttachmentID)
			}
		}
		req.Options = append(req.Options, opt)
	}
	return req, inCard
}

// DownloadAttachment implements domain.ChatAttachmentDownloader with
// Sharkfin's two-step download: POST /api/v1/attachments/urls names a
// short-lived URL of the file (proxy: true asks for Sharkfin's own /media
// URL), which is then fetched.
func (a *Adapter) DownloadAttachment(ctx context.Context, id string) (*domain.ChatAttachmentFile, error) {
	c := a.client
	req := struct {
		IDs         []string `json:"ids"`
		Disposition string   `json:"disposition"`
		Proxy       bool     `json:"proxy"`
	}{IDs: []string{id}, Disposition: "attachment", Proxy: true}
	var out struct {
		URLs map[string]struct {
			URL          string `json:"url"`
			URLExpiresAt string `json:"url_expires_at"`
		} `json:"urls"`
	}
	if err := c.do(ctx, http.MethodPost, "/api/v1/attachments/urls", req, &out); err != nil {
		return nil, fmt.Errorf("sharkfin download %s: %w", id, err)
	}
	// Sharkfin leaves out attachments that don't exist or that this identity
	// may not read.
	ref, ok := out.URLs[id]
	if !ok || ref.URL == "" {
		return nil, fmt.Errorf("%w: sharkfin download %s: attachment has no url", domain.ErrNotFound, id)
	}
	target, err := c.resolve(ref.URL)
	if err != nil {
		return nil, fmt.Errorf("sharkfin download %s: %w", id, err)
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, fmt.Errorf("create sharkfin download: %w", err)
	}
	// The URL is signed; the key goes only to Sharkfin itself.
	if c.sameOrigin(target) {
		c.authorize(hreq)
	}
	// The file may take longer than the API timeout: the caller's context
	// bounds it instead.
	hc := *c.http
	hc.Timeout = 0
	resp, err := hc.Do(hreq)
	if err != nil {
		return nil, fmt.Errorf("sharkfin download %s: %w", id, err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		err := fmt.Errorf("sharkfin download %s: HTTP %d: %s", id, resp.StatusCode, strings.TrimSpace(string(msg)))
		switch resp.StatusCode {
		case http.StatusNotFound:
			return nil, fmt.Errorf("%w: %w", domain.ErrNotFound, err)
		case http.StatusForbidden, http.StatusUnauthorized:
			return nil, fmt.Errorf("%w: %w", domain.ErrPermissionDenied, err)
		}
		return nil, err
	}
	filename := ""
	if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil {
		filename = params["filename"]
	}
	return &domain.ChatAttachmentFile{
		Body: resp.Body, Filename: firstNonEmpty(filename, id), ContentType: resp.Header.Get("Content-Type"), Size: resp.ContentLength,
	}, nil
}

// sameOrigin reports whether target has Sharkfin's scheme and host.
func (c *restClient) sameOrigin(target string) bool {
	base, err := url.Parse(c.baseURL)
	if err != nil {
		return false
	}
	u, err := url.Parse(target)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Scheme, base.Scheme) && strings.EqualFold(u.Host, base.Host)
}

// resolve makes a URL Sharkfin returned absolute.
func (c *restClient) resolve(ref string) (string, error) {
	base, err := url.Parse(c.baseURL + "/")
	if err != nil {
		return "", err
	}
	u, err := base.Parse(ref)
	if err != nil {
		return "", err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("url scheme %q is not http(s)", u.Scheme)
	}
	return u.String(), nil
}

// EnsureWebhook registers callbackURL unless an active webhook of this
// identity already has it, so restarts don't register it again. A kept
// webhook in the legacy format is switched to proto; if that fails it is kept
// as it is, since Flow reads both formats. This identity's other webhooks to
// WebhookPath, left from an earlier address, are then removed. It returns the
// webhook's ID and whether it registered one.
func (a *Adapter) EnsureWebhook(ctx context.Context, callbackURL string) (string, bool, error) {
	whs, err := a.ListWebhooks(ctx)
	if err != nil {
		return "", false, err
	}
	for _, wh := range whs {
		if wh.Active && wh.URL == callbackURL {
			if wh.Format == "" || wh.Format == webhookFormatLegacy {
				if err := a.SetWebhookFormat(ctx, wh.ID, webhookFormatProto); err != nil {
					log.Warn("sharkfin webhook stays in the legacy format", "id", wh.ID, "err", err)
				} else {
					log.Info("sharkfin webhook switched to the proto format", "id", wh.ID)
				}
			}
			a.removeStaleWebhooks(ctx, whs, wh.ID)
			return wh.ID, false, nil
		}
	}
	id, err := a.RegisterWebhook(ctx, callbackURL)
	if err != nil {
		return "", false, err
	}
	a.removeStaleWebhooks(ctx, whs, id)
	return id, true, nil
}

// removeStaleWebhooks deletes the webhooks of whs to WebhookPath, on any host,
// except keepID. Deliveries to an address Flow no longer answers on keep
// failing and degrade Sharkfin's notifications. A webhook that can't be deleted
// is only logged: the next start tries again.
func (a *Adapter) removeStaleWebhooks(ctx context.Context, whs []Webhook, keepID string) {
	if keepID == "" {
		return // Unknown which one is current.
	}
	for _, wh := range whs {
		u, err := url.Parse(wh.URL)
		if err != nil || u.Path != WebhookPath || wh.ID == "" || wh.ID == keepID {
			continue
		}
		// Without user info and query, which may hold credentials.
		addr := u.Scheme + "://" + u.Host + u.Path
		if err := a.DeleteWebhook(ctx, wh.ID); err != nil {
			log.Warn("old sharkfin webhook not removed", "id", wh.ID, "url", addr, "err", err)
			continue
		}
		log.Info("old sharkfin webhook removed", "id", wh.ID, "url", addr)
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

var _ domain.ChatQuestionResolver = (*Adapter)(nil)

// ResolveQuestion implements domain.ChatQuestionResolver with
// POST /api/v1/channels/{channel}/messages/{seq}/a2ui-resolve (or
// POST /api/v1/messages/{id}/a2ui-resolve without a seq). A card that is
// already resolved (409 Conflict) is no error.
func (a *Adapter) ResolveQuestion(ctx context.Context, r domain.ChatQuestionResolution) error {
	return a.ResolveA2UI(ctx, r)
}

// ResolveA2UI closes a question card: see ResolveQuestion.
func (a *Adapter) ResolveA2UI(ctx context.Context, r domain.ChatQuestionResolution) error {
	var path string
	switch {
	case r.Channel != "" && r.Seq > 0:
		path = "/api/v1/channels/" + url.PathEscape(r.Channel) + "/messages/" + strconv.FormatInt(r.Seq, 10) + "/a2ui-resolve"
	case r.MessageID > 0:
		path = "/api/v1/messages/" + strconv.FormatInt(r.MessageID, 10) + "/a2ui-resolve"
	default:
		return fmt.Errorf("%w: sharkfin a2ui-resolve: no question message", domain.ErrValidation)
	}
	body := struct {
		Summary    string   `json:"summary"`
		ResolvedBy string   `json:"resolved_by,omitempty"`
		Silent     bool     `json:"silent"`
		Choices    []string `json:"choices,omitempty"`
		Source     string   `json:"source,omitempty"`
	}{Summary: r.Summary, ResolvedBy: r.ResolvedBy, Silent: r.Silent, Choices: r.Choices, Source: r.Source}
	err := a.client.do(ctx, http.MethodPost, path, body, nil)
	if errors.Is(err, domain.ErrInvalidState) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("sharkfin a2ui-resolve: %w", err)
	}
	return nil
}
