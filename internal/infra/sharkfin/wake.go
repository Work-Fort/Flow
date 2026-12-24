// SPDX-License-Identifier: Apache-2.0
package sharkfin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// WakeEventsPath is Sharkfin's outbound wake event stream (Sharkfin v0.94.0).
const WakeEventsPath = "/api/v1/wake/events"

// offlineMentionEvent is the only wake event Flow acts on.
const offlineMentionEvent = "offline_mention"

// maxErrorDetail bounds the error body quoted from a refused stream.
const maxErrorDetail = 512

// wakeParseWarnEvery is the shortest time between two warnings about wake
// events that Flow can't parse.
const wakeParseWarnEvery = 10 * time.Minute

// wakeParseWarner logs wake events that Flow can't parse, at most once per
// wakeParseWarnEvery so that a changed event format does not flood the log.
type wakeParseWarner struct {
	mu         sync.Mutex
	last       time.Time
	suppressed int
}

// warn never logs the event's data: it holds the message body.
func (w *wakeParseWarner) warn(event string, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()
	if !w.last.IsZero() && now.Sub(w.last) < wakeParseWarnEvery {
		w.suppressed++
		return
	}
	log.Warn("sharkfin wake stream: skipped an event that can't be parsed", "event", event, "err", err, "suppressed", w.suppressed)
	w.last, w.suppressed = now, 0
}

// flexInt64 is an integer that Sharkfin sends as a JSON number or as a string
// holding one (#workfort#2019).
type flexInt64 int64

func (n *flexInt64) UnmarshalJSON(b []byte) error {
	raw := string(b)
	if raw == "null" {
		return nil
	}
	if len(raw) >= 2 && raw[0] == '"' {
		raw = raw[1 : len(raw)-1]
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		// encoding/json adds the field's name to this error type.
		return &json.UnmarshalTypeError{Value: "non-integer value", Type: reflect.TypeFor[int64]()}
	}
	*n = flexInt64(v)
	return nil
}

// parseOfflineMention decodes the data of an offline_mention event.
func parseOfflineMention(data []byte) (domain.OfflineMentionEvent, error) {
	// The outer fields take precedence over the embedded ones.
	var wire struct {
		domain.OfflineMentionEvent
		Seq       flexInt64 `json:"seq"`
		MessageID flexInt64 `json:"message_id"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return domain.OfflineMentionEvent{}, err
	}
	ev := wire.OfflineMentionEvent
	ev.Seq, ev.MessageID = int64(wire.Seq), int64(wire.MessageID)
	return ev, nil
}

// AddReaction adds emoji as a reaction to message seq of channel.
func (a *Adapter) AddReaction(ctx context.Context, channel string, seq int64, emoji string) error {
	path := "/api/v1/channels/" + url.PathEscape(channel) + "/messages/" + strconv.FormatInt(seq, 10) + "/reactions"
	if err := a.client.do(ctx, http.MethodPost, path, map[string]string{"emoji": emoji}, nil); err != nil {
		return fmt.Errorf("sharkfin react to %s#%d: %w", channel, seq, err)
	}
	return nil
}

// StreamWakeEvents follows Sharkfin's wake event stream and calls onEvent for
// every offline_mention event, until ctx ends, the stream ends or onEvent
// returns an error. An event that can't be parsed is logged and skipped. It
// always returns a non-nil error; a refused stream (401 or 403, e.g. a closed
// wake policy) wraps domain.ErrPermissionDenied.
func (a *Adapter) StreamWakeEvents(ctx context.Context, onEvent func(domain.OfflineMentionEvent) error) error {
	c := &a.client
	if c.initErr != nil {
		return fmt.Errorf("sharkfin client: %w", c.initErr)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+WakeEventsPath, nil)
	if err != nil {
		return fmt.Errorf("create sharkfin wake stream request: %w", err)
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Cache-Control", "no-cache")
	c.authorize(req)
	resp, err := c.streamHTTP().Do(req)
	if err != nil {
		return fmt.Errorf("sharkfin wake stream: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorDetail))
		err := fmt.Errorf("sharkfin wake stream: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			return fmt.Errorf("%w: %w", domain.ErrPermissionDenied, err)
		case http.StatusNotFound:
			return fmt.Errorf("%w: %w", domain.ErrNotFound, err)
		}
		return err
	}
	err = readSSE(resp.Body, func(event string, data []byte) error {
		if event != offlineMentionEvent {
			return nil
		}
		ev, err := parseOfflineMention(data)
		if err != nil {
			a.wakeParse.warn(event, err)
			return nil // a malformed frame must not end the stream
		}
		if ev.Event == "" {
			ev.Event = event
		}
		return onEvent(ev)
	})
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if err == nil {
		err = io.EOF
	}
	return fmt.Errorf("sharkfin wake stream: %w", err)
}

// streamHTTP is the REST client without its overall timeout, which would cut
// off a long-lived stream. It shares the transport (and so mTLS and the CA).
func (c *restClient) streamHTTP() *http.Client {
	hc := *c.http
	hc.Timeout = 0
	return &hc
}

// readSSE parses a text/event-stream and calls dispatch per frame that has
// data. It returns nil at the end of the stream. Lines are read with a
// bufio.Reader, so a line of any length is accepted.
func readSSE(r io.Reader, dispatch func(event string, data []byte) error) error {
	br := bufio.NewReader(r)
	var (
		event   string
		data    bytes.Buffer
		hasData bool
	)
	flush := func() error {
		defer func() { event, hasData = "", false; data.Reset() }()
		if !hasData {
			return nil
		}
		name := event
		if name == "" {
			name = "message"
		}
		return dispatch(name, data.Bytes())
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		eof := errors.Is(err, io.EOF)
		if eof && line == "" {
			return nil
		}
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		switch {
		case line == "":
			if ferr := flush(); ferr != nil {
				return ferr
			}
		case strings.HasPrefix(line, ":"):
			// comment, e.g. ": connected" or ": keepalive"
		default:
			field, value, _ := strings.Cut(line, ":")
			value = strings.TrimPrefix(value, " ")
			switch field {
			case "event":
				event = value
			case "data":
				if hasData {
					data.WriteByte('\n')
				}
				data.WriteString(value)
				hasData = true
			}
		}
		if eof {
			// A frame without its closing blank line is incomplete.
			return nil
		}
	}
}
