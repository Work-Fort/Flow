// SPDX-License-Identifier: Apache-2.0

// Package push holds the adapters of domain.PushSender: the push relay and
// UnifiedPush. A wake never says anything about its message.
package push

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

const (
	requestTimeout = 10 * time.Second
	maxRetryAfter  = 24 * time.Hour
)

// newClient returns a client that never follows a redirect: the target of a
// wake is the one that was checked, and credentials go nowhere else.
func newClient(tr *http.Transport) *http.Client {
	return &http.Client{
		Timeout:   requestTimeout,
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// do sends req and closes the answer's body.
func do(c *http.Client, req *http.Request) (*http.Response, error) {
	resp, err := c.Do(req)
	if err != nil {
		// url.Error has the URL in its text, which is a secret for UnifiedPush.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("push: request failed: %w", err)
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	resp.Body.Close()
	return resp, nil
}

// result maps the status codes that mean the same for every transport.
func result(resp *http.Response, now time.Time) error {
	switch code := resp.StatusCode; {
	case code >= 200 && code < 300:
		return nil
	case code == http.StatusGone:
		return domain.ErrPushGone
	case code == http.StatusTooManyRequests, code >= 500:
		if after := retryAfter(resp.Header.Get("Retry-After"), now); after > 0 {
			return &domain.PushRetryLaterError{Status: code, After: after}
		}
		return fmt.Errorf("push: status %d", code)
	case code == http.StatusUnauthorized, code == http.StatusRequestTimeout:
		return fmt.Errorf("push: status %d", code)
	default:
		return fmt.Errorf("%w: status %d", domain.ErrPushRejected, code)
	}
}

// retryAfter reads a Retry-After header (seconds or a date); 0 when there is
// none to follow.
func retryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if secs, err := strconv.ParseInt(v, 10, 64); err == nil {
		if secs <= 0 {
			return 0
		}
		return time.Duration(min(secs, int64(maxRetryAfter/time.Second))) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		return min(max(t.Sub(now), 0), maxRetryAfter)
	}
	return 0
}
