// SPDX-License-Identifier: Apache-2.0
package sharkfin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
)

var (
	_ domain.ChatQuestions            = (*Adapter)(nil)
	_ domain.ChatAttachmentDownloader = (*Adapter)(nil)
)

// AskQuestion implements domain.ChatQuestions with
// POST /api/v1/channels/{channel}/ask. Answers arrive as a2ui.responded
// webhooks to the question author's registered webhooks.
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
	}{Question: q.Question, Multi: q.Multi, AllowOther: q.AllowOther, For: q.For, AttachmentIDs: q.AttachmentIDs}
	for _, o := range q.Options {
		body.Options = append(body.Options, option(o))
	}
	var out struct {
		ID  int64 `json:"id"`
		Seq int64 `json:"seq"`
	}
	path := "/api/v1/channels/" + url.PathEscape(q.Channel) + "/ask"
	if err := a.client.do(ctx, http.MethodPost, path, body, &out); err != nil {
		return 0, 0, fmt.Errorf("sharkfin ask in %s: %w", q.Channel, err)
	}
	if out.ID == 0 {
		return 0, 0, fmt.Errorf("sharkfin ask in %s: answer has no message id", q.Channel)
	}
	return out.ID, out.Seq, nil
}

// DownloadAttachment implements domain.ChatAttachmentDownloader with
// GET /api/v1/attachments/{id}. Sharkfin answers with the file, or with JSON
// naming a short-lived URL of it, which is then fetched.
func (a *Adapter) DownloadAttachment(ctx context.Context, id string) (*domain.ChatAttachmentFile, error) {
	c := a.client
	if c.initErr != nil {
		return nil, fmt.Errorf("sharkfin client: %w", c.initErr)
	}
	// The file may take longer than the API timeout: the caller's context
	// bounds it instead.
	hc := *c.http
	hc.Timeout = 0
	get := func(target string, auth bool) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return nil, fmt.Errorf("create sharkfin download: %w", err)
		}
		if auth {
			c.authorize(req)
		}
		resp, err := hc.Do(req)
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
		return resp, nil
	}
	resp, err := get(c.baseURL+"/api/v1/attachments/"+url.PathEscape(id), true)
	if err != nil {
		return nil, err
	}
	filename, ctype := "", resp.Header.Get("Content-Type")
	if mt, _, _ := mime.ParseMediaType(ctype); mt == "application/json" {
		var meta struct {
			URL         string `json:"url"`
			Filename    string `json:"filename"`
			ContentType string `json:"content_type"`
			Attachment  *struct {
				URL         string `json:"url"`
				Filename    string `json:"filename"`
				ContentType string `json:"content_type"`
			} `json:"attachment"`
		}
		err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&meta)
		_ = resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("sharkfin download %s: decode answer: %w", id, err)
		}
		if meta.Attachment != nil {
			meta.URL, meta.Filename, meta.ContentType = meta.Attachment.URL, meta.Attachment.Filename, meta.Attachment.ContentType
		}
		if meta.URL == "" {
			return nil, fmt.Errorf("sharkfin download %s: answer has no url", id)
		}
		target, err := c.resolve(meta.URL)
		if err != nil {
			return nil, fmt.Errorf("sharkfin download %s: %w", id, err)
		}
		// The URL is signed; the key goes only to Sharkfin itself.
		if resp, err = get(target, strings.HasPrefix(target, c.baseURL+"/")); err != nil {
			return nil, err
		}
		filename = meta.Filename
		ctype = firstNonEmpty(meta.ContentType, resp.Header.Get("Content-Type"))
	}
	if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil && params["filename"] != "" {
		filename = firstNonEmpty(filename, params["filename"])
	}
	return &domain.ChatAttachmentFile{
		Body: resp.Body, Filename: firstNonEmpty(filename, id), ContentType: ctype, Size: resp.ContentLength,
	}, nil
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
// identity already has it, so restarts don't register it again. It returns
// the webhook's ID and whether it registered one.
func (a *Adapter) EnsureWebhook(ctx context.Context, callbackURL string) (string, bool, error) {
	whs, err := a.ListWebhooks(ctx)
	if err != nil {
		return "", false, err
	}
	for _, wh := range whs {
		if wh.Active && wh.URL == callbackURL {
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
