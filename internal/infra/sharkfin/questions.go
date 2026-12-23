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
	"strconv"
	"strings"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

var (
	_ domain.ChatQuestions            = (*Adapter)(nil)
	_ domain.ChatAttachmentDownloader = (*Adapter)(nil)
)

// AskQuestion implements domain.ChatQuestions with
// POST /api/v1/channels/{channel}/ask. Answers arrive as a2ui.responded
// webhooks to the question author's registered webhooks. When Sharkfin
// refuses the card with media, it is posted again without: the file is then
// shown below the card.
func (a *Adapter) AskQuestion(ctx context.Context, q domain.ChatQuestion) (int64, int64, error) {
	type option struct {
		ID           string `json:"id"`
		Label        string `json:"label"`
		AttachmentID string `json:"attachment_id,omitempty"`
	}
	body := struct {
		Question      string   `json:"question"`
		Options       []option `json:"options"`
		Multi         bool     `json:"multi"`
		AllowOther    bool     `json:"allow_other"`
		For           []string `json:"for,omitempty"`
		AttachmentIDs []string `json:"attachment_ids,omitempty"`
		Media         string   `json:"media,omitempty"`
	}{Question: q.Question, Multi: q.Multi, AllowOther: q.AllowOther, For: q.For, AttachmentIDs: q.AttachmentIDs, Media: q.MediaID}
	for _, o := range q.Options {
		body.Options = append(body.Options, option(o))
	}
	var out struct {
		ID  int64 `json:"id"`
		Seq int64 `json:"seq"`
	}
	path := "/api/v1/channels/" + url.PathEscape(q.Channel) + "/ask"
	err := a.client.do(ctx, http.MethodPost, path, body, &out)
	// Only a refusal is certain not to have posted the card.
	if body.Media != "" && errors.Is(err, domain.ErrValidation) {
		log.Warn("sharkfin refused the card's media; posting it without", "channel", q.Channel, "media", body.Media, "err", err)
		body.Media = ""
		err = a.client.do(ctx, http.MethodPost, path, body, &out)
	}
	if err != nil {
		a.postFailed()
		return 0, 0, fmt.Errorf("sharkfin ask in %s: %w", q.Channel, err)
	}
	if out.ID == 0 {
		return 0, 0, fmt.Errorf("sharkfin ask in %s: answer has no message id", q.Channel)
	}
	return out.ID, out.Seq, nil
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
// as it is, since Flow reads both formats. It returns the webhook's ID and
// whether it registered one.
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
			return wh.ID, false, nil
		}
	}
	id, err := a.RegisterWebhook(ctx, callbackURL)
	return id, err == nil, err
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
