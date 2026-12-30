// SPDX-License-Identifier: Apache-2.0
package sharkfin

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	sharkfinv1 "github.com/Work-Fort/Proto/gen/go/workfort/sharkfin/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// WakeEventsPath is Sharkfin's outbound wake event stream (Sharkfin v0.94.0).
const WakeEventsPath = "/api/v1/wake/events"

// WakeCheckTargetPath asks Sharkfin whether a channel message's wake event still
// holds (Proto v0.165.0).
const WakeCheckTargetPath = "/api/v1/wake/check-target"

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

// safeParseError matches the parts of a ProtoJSON error that don't quote the
// input: the position and the field.
var safeParseError = regexp.MustCompile(`(?:syntax error )?\(line \d+:\d+\)(?:: invalid value for \w+ field \w+)?`)

// parseWakeEvent decodes the data of a frame whose event line says name. seq and
// message_id may be numbers or strings (#workfort#2019). Its errors never
// quote the data.
func parseWakeEvent(name string, data []byte) (domain.WakeEvent, error) {
	var m sharkfinv1.WakeEvent
	if err := wire.Unmarshal(data, &m); err != nil {
		if detail := safeParseError.FindString(err.Error()); detail != "" {
			return domain.WakeEvent{}, errors.New(detail)
		}
		return domain.WakeEvent{}, errors.New("invalid JSON")
	}
	var sentAt time.Time
	if m.GetSentAt() != "" {
		var err error
		if sentAt, err = time.Parse(time.RFC3339, m.GetSentAt()); err != nil {
			return domain.WakeEvent{}, errors.New("sent_at is not an RFC 3339 time")
		}
	}
	if name == domain.WakeEventChannelMessage || m.GetEvent() == domain.WakeEventChannelMessage {
		if err := checkChannelMessage(name, &m); err != nil {
			return domain.WakeEvent{}, err
		}
	}
	proof := ""
	if name == domain.WakeEventChannelMessage { // a mention has none; one that is sent is ignored
		proof = m.GetTargetProof()
	}
	return domain.WakeEvent{
		Event:          name,
		Target:         m.GetTarget(),
		TargetID:       m.GetTargetId(),
		TargetType:     m.GetTargetType(),
		ResolvedHandle: m.GetResolvedHandle(),
		From:           m.GetFrom(),
		FromType:       m.GetFromType(),
		Channel:        m.GetChannel(),
		ChannelUUID:    m.GetChannelUuid(),
		ChannelType:    m.GetChannelType(),
		Seq:            m.GetSeq(),
		MessageID:      m.GetMessageId(),
		Body:           m.GetBody(),
		SentAt:         sentAt,
		TargetProof:    proof,
	}, nil
}

// checkChannelMessage checks what Proto's wake.proto demands of an
// offline_channel_message. A frame that breaks a rule is dropped, never repaired
// or taken for a mention.
func checkChannelMessage(name string, m *sharkfinv1.WakeEvent) error {
	switch {
	case m.GetEvent() != name:
		return errors.New("the event line and the payload name different events")
	case m.GetMessageId() <= 0 || m.GetSeq() <= 0:
		return errors.New("message_id or seq is missing")
	case m.GetTarget() == "" || m.GetTargetId() == "" || m.GetChannelUuid() == "":
		return errors.New("target, target_id or channel_uuid is missing")
	case m.GetTargetType() != "agent" || m.GetFromType() != "user" || m.GetChannelType() != "channel":
		return errors.New("not a person's post in a channel to an agent")
	case m.GetResolvedHandle() != "" || m.GetBody() != "":
		return errors.New("resolved_handle or body is set")
	case m.GetTargetProof() == "":
		return errors.New("target_proof is missing")
	}
	return nil
}

// CheckWakeTarget asks Sharkfin whether ev, a channel message, may still start
// its target. Only an explicit yes is one. An error never quotes the answer,
// which might repeat the proof.
func (a *Adapter) CheckWakeTarget(ctx context.Context, ev domain.WakeEvent) (bool, error) {
	body, status, err := a.client.send(ctx, http.MethodPost, WakeCheckTargetPath, &sharkfinv1.CheckWakeTargetRequest{
		ChannelUuid: ev.ChannelUUID, TargetId: ev.TargetID, Target: ev.Target, MessageId: ev.MessageID, TargetProof: ev.TargetProof,
	})
	var refused *domain.ChatError
	switch {
	case errors.As(err, &refused):
		status = refused.Status
	case err != nil:
		return false, fmt.Errorf("sharkfin wake target check: %w", err)
	}
	if status != http.StatusOK {
		return false, fmt.Errorf("sharkfin wake target check: HTTP %d", status)
	}
	var resp sharkfinv1.CheckWakeTargetResponse
	if err := wire.Unmarshal(body, &resp); err != nil {
		return false, errors.New("sharkfin wake target check: the answer can't be read")
	}
	return resp.GetEligible(), nil
}

// AddReaction adds emoji as a reaction to message seq of channel.
func (a *Adapter) AddReaction(ctx context.Context, channel string, seq int64, emoji string) error {
	path := "/api/v1/channels/" + url.PathEscape(channel) + "/messages/" + strconv.FormatInt(seq, 10) + "/reactions"
	if err := a.client.do(ctx, http.MethodPost, path, &sharkfinv1.AddReactionRequest{Emoji: emoji}, nil); err != nil {
		return fmt.Errorf("sharkfin react to %s#%d: %w", channel, seq, err)
	}
	return nil
}

// StreamWakeEvents follows Sharkfin's wake event stream and calls onEvent for
// every event that Flow acts on (domain.WakeEvent*), until ctx ends, the stream
// ends or onEvent returns an error. An event that can't be parsed is logged and skipped. It
// always returns a non-nil error; a refused stream (401 or 403, e.g. a closed
// wake policy) wraps domain.ErrPermissionDenied.
func (a *Adapter) StreamWakeEvents(ctx context.Context, onEvent func(domain.WakeEvent) error) error {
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
		if event != domain.WakeEventMention && event != domain.WakeEventChannelMessage {
			return nil
		}
		ev, err := parseWakeEvent(event, data)
		if err != nil {
			a.wakeParse.warn(event, err)
			return nil // a malformed frame must not end the stream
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
