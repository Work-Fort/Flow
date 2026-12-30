// SPDX-License-Identifier: Apache-2.0
package sharkfin

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
	sharkfinv1 "github.com/Work-Fort/Proto/gen/go/workfort/sharkfin/v1"
	"github.com/Work-Fort/Proto/wire"
)

var (
	_ domain.ChatAttachments      = (*Adapter)(nil)
	_ domain.ChatAttachmentAccess = (*Adapter)(nil)
)

// CanReadAttachment implements domain.ChatAttachmentAccess with
// POST /api/v1/attachments/{id}/check-access. Only a 200 that says so is a yes.
func (a *Adapter) CanReadAttachment(ctx context.Context, p domain.TokenPerson, id string) (bool, error) {
	c := a.client
	if c.initErr == nil {
		// A redirect is no answer: don't take one from another address.
		hc := *c.http
		hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		c.http = &hc
	}
	body, status, err := c.send(ctx, http.MethodPost, "/api/v1/attachments/"+url.PathEscape(id)+"/check-access",
		&sharkfinv1.CheckAttachmentAccessRequest{Issuer: p.Issuer, Subject: p.Subject})
	if err != nil {
		return false, fmt.Errorf("sharkfin attachment access: %w", err)
	}
	if status != http.StatusOK {
		return false, fmt.Errorf("sharkfin attachment access: unexpected HTTP %d", status)
	}
	var out sharkfinv1.CheckAttachmentAccessResponse
	if err := wire.Unmarshal(body, &out); err != nil {
		return false, fmt.Errorf("sharkfin attachment access: decode answer: %w", err)
	}
	return out.GetAllowed(), nil
}

// MediaConfig implements domain.ChatAttachments with GET /api/v1/media/config.
func (a *Adapter) MediaConfig(ctx context.Context) (*domain.ChatMediaConfig, error) {
	var out sharkfinv1.MediaConfig
	if err := a.client.do(ctx, http.MethodGet, "/api/v1/media/config", nil, &out); err != nil {
		return nil, fmt.Errorf("sharkfin media config: %w", err)
	}
	return &domain.ChatMediaConfig{Enabled: out.GetEnabled(), MaxUploadBytes: out.GetMaxUploadBytes(), MaxAttachments: int(out.GetMaxAttachments())}, nil
}

// UploadAttachment implements domain.ChatAttachments: it streams r to
// POST /api/v1/channels/{channel}/attachments and returns the pending
// attachment's ID, to send with a notice.
func (a *Adapter) UploadAttachment(ctx context.Context, channel, filename, contentType string, r io.Reader, size int64) (string, error) {
	c := a.client
	if c.initErr != nil {
		return "", fmt.Errorf("sharkfin client: %w", c.initErr)
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	path := "/api/v1/channels/" + url.PathEscape(channel) + "/attachments?filename=" + url.QueryEscape(filename)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, r)
	if err != nil {
		return "", fmt.Errorf("create sharkfin upload: %w", err)
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", contentType)
	c.authorize(req)
	// The file may take longer than the API timeout: the caller's context
	// bounds it instead.
	hc := *c.http
	hc.Timeout = 0
	resp, err := hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("sharkfin upload to %s: %w", channel, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("sharkfin upload to %s: HTTP %d: %s", channel, resp.StatusCode, strings.TrimSpace(string(body)))
		if resp.StatusCode == http.StatusRequestEntityTooLarge {
			return "", fmt.Errorf("%w: %w", domain.ErrValidation, err)
		}
		return "", err
	}
	var out sharkfinv1.UploadAttachmentResponse
	if err := wire.Unmarshal(body, &out); err != nil || out.GetAttachment().GetId() == "" {
		return "", fmt.Errorf("sharkfin upload to %s: answer has no attachment id", channel)
	}
	return out.GetAttachment().GetId(), nil
}
