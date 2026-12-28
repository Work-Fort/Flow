// SPDX-License-Identifier: Apache-2.0

// Package webhook sends signed Standard Webhooks over HTTP.
package webhook

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/Work-Fort/Flow/internal/schedules"
	"github.com/Work-Fort/Flow/internal/stdwebhook"
)

// timeout bounds one delivery.
const timeout = 10 * time.Second

var _ schedules.WebhookDeliverer = (*Sender)(nil)

// Sender implements schedules.WebhookDeliverer.
type Sender struct {
	signer *stdwebhook.Verifier
	client *http.Client
}

// New returns a Sender that signs with signer.
func New(signer *stdwebhook.Verifier) *Sender {
	return &Sender{signer: signer, client: &http.Client{Timeout: timeout}}
}

// DeliverWebhook posts body to target once.
func (s *Sender) DeliverWebhook(ctx context.Context, target, id string, at time.Time, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(stdwebhook.HeaderID, id)
	req.Header.Set(stdwebhook.HeaderTimestamp, fmt.Sprint(at.Unix()))
	req.Header.Set(stdwebhook.HeaderSignature, s.signer.Sign(id, at, body))
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("target answered %s", resp.Status)
	}
	return nil
}
