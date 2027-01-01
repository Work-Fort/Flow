// SPDX-License-Identifier: Apache-2.0

// Package sharkfin provides a Flow ChatProvider backed by the Sharkfin chat service.
package sharkfin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/charmbracelet/log"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
	sharkfinv1 "github.com/Work-Fort/Proto/gen/go/workfort/sharkfin/v1"
	"github.com/Work-Fort/Proto/wire"
)

// Adapter implements domain.ChatProvider using the Sharkfin REST API.
//
// Flow receives chat events through the Sharkfin webhook receiver
// (internal/daemon/webhook_sharkfin.go), so it has no need for the
// WebSocket event stream.
type Adapter struct {
	client restClient
	// onPostFailed: see OnPostFailed.
	onPostFailed func()
	// wakeParse outlives a single stream, so reconnects don't reset its limit.
	wakeParse wakeParseWarner
}

// OnPostFailed calls fn whenever a message, notice or question could not be
// posted. Set it before the adapter is used.
func (a *Adapter) OnPostFailed(fn func()) { a.onPostFailed = fn }

// post sends a message, notice or question.
func (a *Adapter) post(ctx context.Context, path string, body, out proto.Message) error {
	err := a.client.do(ctx, http.MethodPost, path, body, out)
	if err != nil {
		a.postFailed()
	}
	return err
}

func (a *Adapter) postFailed() {
	if a.onPostFailed != nil {
		a.onPostFailed()
	}
}

// Probe reports whether Sharkfin is up. It needs no valid API key: any answer
// but a server error will do.
func (a *Adapter) Probe(ctx context.Context) error {
	if a.client.initErr != nil {
		return fmt.Errorf("sharkfin client: %w", a.client.initErr)
	}
	return svcclient.ProbeHealth(ctx, a.client.http, a.client.baseURL)
}

// New constructs an Adapter. baseURL is the HTTP base URL returned by
// Pylon (e.g., "http://sharkfin:16000"). serviceToken is a Passport API key
// (wf-svc_* format). No network I/O happens at construction time.
func New(baseURL, serviceToken string) *Adapter {
	return NewWithConfig(Config{BaseURL: baseURL, APIKey: serviceToken})
}

// Config configures a directly addressed Sharkfin adapter.
type Config struct {
	// BaseURL is the Sharkfin server root, e.g. "https://sharkfin:16000".
	BaseURL string
	// APIKey authenticates with an API key; may be empty under mTLS.
	APIKey string
	// ClientCertFile and ClientKeyFile enable mutual TLS; CACertFile
	// verifies the server against a custom CA bundle.
	ClientCertFile string
	ClientKeyFile  string
	CACertFile     string
	// Transport, when set, sends the requests instead of a transport made from the
	// certificates above.
	Transport http.RoundTripper
}

// NewWithConfig constructs an Adapter from cfg. Unreadable TLS files surface
// as errors on the first call.
func NewWithConfig(cfg Config) *Adapter { return &Adapter{client: newRESTClient(cfg)} }

// PostMessage sends content to channel and returns the message ID.
// metadata is attached as a JSON sidecar on the message. If metadata
// is nil or empty, no metadata is attached.
func (a *Adapter) PostMessage(ctx context.Context, channel, content string, metadata json.RawMessage) (int64, error) {
	body := &sharkfinv1.SendMessageRequest{Body: validText(content)}
	if metadata = bytes.TrimSpace(metadata); len(metadata) > 0 && string(metadata) != "null" {
		body.Metadata = &structpb.Struct{}
		if err := wire.Unmarshal(metadata, body.Metadata); err != nil {
			return 0, errors.New("sharkfin post message: metadata is not a JSON object")
		}
	}
	var out sharkfinv1.SendMessageResponse
	if err := a.post(ctx, messagesPath(channel), body, &out); err != nil {
		return 0, fmt.Errorf("sharkfin post message to %s: %w", channel, err)
	}
	return out.GetId(), nil
}

func messagesPath(channel string) string {
	return "/api/v1/channels/" + url.PathEscape(channel) + "/messages"
}

// CreateChannel creates a channel in Sharkfin. It returns ErrAlreadyExists
// when Sharkfin answers 409.
func (a *Adapter) CreateChannel(ctx context.Context, name string, public bool) error {
	// public is always sent: without it Sharkfin picks its own default.
	body := &sharkfinv1.CreateChannelRequest{Name: name, Public: &public}
	if err := a.client.do(ctx, http.MethodPost, "/api/v1/channels", body, nil); err != nil {
		if errors.Is(err, domain.ErrInvalidState) {
			err = fmt.Errorf("%w: %w", domain.ErrAlreadyExists, err)
		}
		return fmt.Errorf("sharkfin create channel %s: %w", name, err)
	}
	return nil
}

// JoinChannel joins the named channel.
func (a *Adapter) JoinChannel(ctx context.Context, channel string) error {
	if err := a.client.do(ctx, http.MethodPost, "/api/v1/channels/"+url.PathEscape(channel)+"/join", nil, nil); err != nil {
		return fmt.Errorf("sharkfin join channel %s: %w", channel, err)
	}
	return nil
}

// Register registers Flow's identity as a service bot with Sharkfin.
func (a *Adapter) Register(ctx context.Context) error {
	if err := a.client.do(ctx, http.MethodPost, "/api/v1/auth/register", nil, nil); err != nil {
		return fmt.Errorf("sharkfin register: %w", err)
	}
	return nil
}

// Webhook formats of Sharkfin. With proto, the events that have a Proto type
// arrive as Standard Webhooks and the others stay in Sharkfin's own JSON.
const (
	webhookFormatLegacy = "legacy"
	webhookFormatProto  = "proto"
)

// RegisterWebhook registers a webhook callback URL in the proto format.
// Returns the webhook ID. A Sharkfin that refuses the request is asked again
// without the format, which releases before v0.134.0 don't know.
func (a *Adapter) RegisterWebhook(ctx context.Context, callbackURL string) (string, error) {
	var out sharkfinv1.MessageWebhook
	body := &sharkfinv1.RegisterWebhookRequest{Url: callbackURL, Format: proto.String(webhookFormatProto)}
	err := a.client.do(ctx, http.MethodPost, "/api/v1/webhooks", body, &out)
	if errors.Is(err, domain.ErrValidation) {
		log.Warn("sharkfin refused the webhook with a format; registering it without", "format", webhookFormatProto, "err", err)
		body.Format = nil
		err = a.client.do(ctx, http.MethodPost, "/api/v1/webhooks", body, &out)
	}
	if err != nil {
		return "", fmt.Errorf("sharkfin register webhook: %w", err)
	}
	return out.GetId(), nil
}

// Webhook is a webhook registered with Sharkfin.
type Webhook struct {
	ID     string
	URL    string
	Active bool
	// Format is "legacy" or "proto"; empty from a Sharkfin before v0.134.0.
	Format string
}

// SetWebhookFormat changes the format of a webhook, which keeps its ID and
// secret.
func (a *Adapter) SetWebhookFormat(ctx context.Context, id, format string) error {
	if err := a.client.do(ctx, http.MethodPatch, "/api/v1/webhooks/"+url.PathEscape(id), &sharkfinv1.UpdateWebhookRequest{Format: format}, nil); err != nil {
		return fmt.Errorf("sharkfin set format of webhook %s: %w", id, err)
	}
	return nil
}

// DeleteWebhook removes a webhook of this identity. One that is already gone is
// no error.
func (a *Adapter) DeleteWebhook(ctx context.Context, id string) error {
	err := a.client.do(ctx, http.MethodDelete, "/api/v1/webhooks/"+url.PathEscape(id), nil, nil)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return fmt.Errorf("sharkfin delete webhook %s: %w", id, err)
	}
	return nil
}

// ListWebhooks returns all registered webhooks for this identity.
func (a *Adapter) ListWebhooks(ctx context.Context) ([]Webhook, error) {
	data, _, err := a.client.send(ctx, http.MethodGet, "/api/v1/webhooks", nil)
	if err != nil {
		return nil, fmt.Errorf("sharkfin list webhooks: %w", err)
	}
	list, err := svcclient.DecodeList(data, (*sharkfinv1.ListWebhooksResponse).GetWebhooks)
	if err != nil {
		return nil, fmt.Errorf("sharkfin list webhooks: decode sharkfin response: %w", err)
	}
	whs := make([]Webhook, 0, len(list))
	for _, wh := range list {
		whs = append(whs, Webhook{ID: wh.GetId(), URL: wh.GetUrl(), Active: wh.GetActive(), Format: wh.GetFormat()})
	}
	return whs, nil
}

// Close closes idle connections.
func (a *Adapter) Close() error {
	if a.client.http != nil {
		a.client.http.CloseIdleConnections()
	}
	return nil
}

// Ensure Adapter satisfies domain.ChatProvider at compile time.
var _ domain.ChatProvider = (*Adapter)(nil)
