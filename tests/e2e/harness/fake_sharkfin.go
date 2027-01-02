// SPDX-License-Identifier: Apache-2.0
package harness

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// SharkfinMessage records a message Flow posted to a channel via the
// adapter. Tests assert against Messages() to verify outbound chat
// behaviour.
type SharkfinMessage struct {
	ID       int64
	Channel  string
	Body     string
	Metadata map[string]any
	// Mentions is the explicit mention list; nil when the field was omitted.
	Mentions       []string
	IdempotencyKey string
	// AttachmentIDs are the uploads sent with the message.
	AttachmentIDs []string
}

// SharkfinUpload records an attachment upload.
type SharkfinUpload struct {
	ID          string
	Channel     string
	Filename    string
	ContentType string
	Body        []byte
}

// SharkfinQuestion records a question card Flow posted with /ask.
type SharkfinQuestion struct {
	ID            int64
	Seq           int64
	Channel       string
	Question      string
	Options       []SharkfinQuestionOption
	Multi         bool
	AllowOther    bool
	For           []string
	AttachmentIDs []string
	// Media is the attachment shown inside the card.
	Media string
	Steps []SharkfinStep
	// Body is the request as sent.
	Body map[string]any
	// ResponseID is the ID of its answer, 0 while it has none, and Outcome what
	// it shows about that answer.
	ResponseID int64
	Outcome    *SharkfinOutcome
}

// SharkfinStep is a step shown on a question card.
type SharkfinStep struct {
	Label string `json:"label"`
	State string `json:"state"`
}

// SharkfinOutcome is what a question card shows about its answer.
type SharkfinOutcome struct {
	Verb   string         `json:"verb"`
	Detail string         `json:"detail"`
	Steps  []SharkfinStep `json:"steps"`
}

func validSteps(steps []SharkfinStep) bool {
	return len(steps) <= 10 && !slices.ContainsFunc(steps, func(s SharkfinStep) bool {
		return s.Label == "" || len(s.Label) > 80 || !slices.Contains([]string{"done", "current", "upcoming"}, s.State)
	})
}

// Answer answers a question as Sharkfin does, with its rules for who may and
// for notes, and returns the webhook to deliver. The error is Sharkfin's refusal.
func (s *FakeSharkfin) Answer(question int64, who, kind, choice, note string) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.questions, func(q SharkfinQuestion) bool { return q.ID == question })
	if i < 0 {
		return nil, errors.New("no such question")
	}
	q := &s.questions[i]
	if len(q.For) > 0 && !slices.Contains(q.For, who) {
		return nil, errors.New("403: you may not answer this question")
	}
	if q.ResponseID != 0 {
		return nil, errors.New("409: question already answered")
	}
	o := slices.IndexFunc(q.Options, func(o SharkfinQuestionOption) bool { return o.ID == choice })
	switch {
	case o < 0:
		return nil, errors.New("400: unknown option")
	case q.Options[o].RequiresNote && strings.TrimSpace(note) == "":
		return nil, errors.New("400: option needs a note")
	case note != "" && !q.Options[o].AllowNote:
		return nil, errors.New("400: this answer takes no note")
	}
	s.nextResponseID++
	q.ResponseID = s.nextResponseID
	return map[string]any{"type": "a2ui.responded", "timestamp": "2027-01-02T10:00:00Z", "data": map[string]any{
		"channel": q.Channel, "message_id": formatInt(q.ID), "seq": formatInt(q.Seq),
		"responder": map[string]any{"username": who, "kind": kind}, "choices": []string{choice}, "note": note,
		"reply_message_id": formatInt(100000 + q.ResponseID), "response_id": formatInt(q.ResponseID),
	}}, nil
}

// setOutcome is a2ui-outcome: it needs an answer, and the one named.
func (s *FakeSharkfin) setOutcome(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Outcome    *SharkfinOutcome `json:"outcome"`
		ResponseID int64            `json:"response_id,string"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Outcome == nil || !validSteps(req.Outcome.Steps) {
		http.Error(w, "invalid outcome", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.questions {
		q := &s.questions[i]
		if formatInt(q.ID) != r.PathValue("id") {
			continue
		}
		if q.ResponseID == 0 || req.ResponseID != 0 && req.ResponseID != q.ResponseID {
			http.Error(w, "question has another answer than response_id", http.StatusConflict)
			return
		}
		q.Outcome = req.Outcome
		writeJSON(w, http.StatusOK, map[string]any{"message_id": formatInt(q.ID)})
		return
	}
	http.NotFound(w, r)
}

// SharkfinQuestionOption is one option of a SharkfinQuestion.
type SharkfinQuestionOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Image string `json:"image,omitempty"`
	Media string `json:"media,omitempty"`

	AllowNote    bool `json:"allow_note,omitempty"`
	RequiresNote bool `json:"requires_note,omitempty"`
}

// NoticeFault is how the fake mishandles a message.
// SharkfinResolution is a question card closed through a2ui-resolve.
type SharkfinResolution struct {
	Channel    string
	Seq        string
	MessageID  string
	Summary    string   `json:"summary"`
	ResolvedBy string   `json:"resolved_by"`
	Silent     bool     `json:"silent"`
	Withdrawn  bool     `json:"withdrawn"`
	Choices    []string `json:"choices"`
	Source     string   `json:"source"`

	Outcome *SharkfinOutcome `json:"outcome"`
}

// Resolutions returns the question cards closed through a2ui-resolve, in
// order (repeats answered 409 included).
func (s *FakeSharkfin) Resolutions() []SharkfinResolution {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]SharkfinResolution(nil), s.resolutions...)
}

// resolve records an a2ui-resolve call; a card already resolved answers
// 409 Conflict, as Sharkfin does.
func (s *FakeSharkfin) resolve(w http.ResponseWriter, r *http.Request, channel, seq, id string) {
	var res SharkfinResolution
	if err := json.NewDecoder(r.Body).Decode(&res); err != nil || res.Summary == "" {
		http.Error(w, "summary is required", http.StatusBadRequest)
		return
	}
	res.Channel, res.Seq, res.MessageID = channel, seq, id
	key := channel + "#" + seq + "/" + id
	s.mu.Lock()
	if s.resolvedCards == nil {
		s.resolvedCards = map[string]bool{}
	}
	seen := s.resolvedCards[key]
	s.resolvedCards[key] = true
	s.resolutions = append(s.resolutions, res)
	for i := range s.questions {
		q := &s.questions[i]
		if id == formatInt(q.ID) || q.Channel == channel && seq == formatInt(q.Seq) {
			if q.ResponseID != 0 {
				seen = true
				continue
			}
			s.nextResponseID++
			q.ResponseID, q.Outcome = s.nextResponseID, res.Outcome
		}
	}
	s.mu.Unlock()
	if seen {
		http.Error(w, "already resolved", http.StatusConflict)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"resolved": true})
}

type NoticeFault int

const (
	// NoticeRefused answers 503 without storing the message.
	NoticeRefused NoticeFault = iota + 1
	// NoticeReplyLost stores the message but answers 503, like a connection
	// that breaks before the reply arrives.
	NoticeReplyLost
)

// SharkfinChannelCreate records a CreateChannel call.
type SharkfinChannelCreate struct {
	Name   string
	Public bool
}

// SharkfinWebhook is a webhook Flow registered.
type SharkfinWebhook struct {
	ID     string
	URL    string
	Format string // "legacy" or "proto"
}

// FakeSharkfin is a hand-rolled HTTP fake of the Sharkfin REST surface
// Flow uses. It intentionally does NOT import sharkfinclient or reuse
// Sharkfin's real handlers — drift between this fake and Sharkfin's
// wire format must surface in tests.
type FakeSharkfin struct {
	url            string
	mu             sync.Mutex
	registered     bool
	channels       []SharkfinChannelCreate
	messages       []SharkfinMessage
	webhooks       []SharkfinWebhook
	oldWebhooks    bool
	nextMessageID  int64
	nextResponseID int64
	fault          func(body string) NoticeFault
	uploads        []SharkfinUpload
	questions      []SharkfinQuestion
	resolutions    []SharkfinResolution
	resolvedCards  map[string]bool
	// seeded are attachments of other identities, by ID.
	seeded map[string]SharkfinUpload
	// readers are who may read an attachment: {ID, issuer, subject}.
	readers map[[3]string]bool
	// accessDown makes check-access answer 503.
	accessDown bool
	downloads  []string
	// MaxUploadBytes is the media limit the fake reports (default 1 MiB).
	MaxUploadBytes   int64
	refuseMedia      bool
	reactions        []string
	messageReactions messageReactions
	wakeEvents       chan string // frames of the wake stream
	withdrawn        []string    // targets whose wake events no longer hold
	wakeChecks       []string    // targets of check-target calls
}

// Mention sends the wake event of a message in channel that mentions the
// offline agent target. It waits in a queue until Flow follows the stream.
func (s *FakeSharkfin) Mention(target, channel string, seq int) {
	s.MentionID(target, "", channel, seq)
}

// MentionID is Mention with the target's stable identity ID.
func (s *FakeSharkfin) MentionID(target, targetID, channel string, seq int) {
	b, _ := json.Marshal(map[string]any{"event": "offline_mention", "target": target, "target_id": targetID, "target_type": "agent", "from": "kaz", "channel": channel, "seq": seq, "message_id": seq})
	s.wakeEvents <- "event: offline_mention\ndata: " + string(b) + "\n\n"
}

// ChannelMessage sends the wake event of a post in channel that mentions nobody
// but is to wake the offline agent target. fromType is the sender's type.
func (s *FakeSharkfin) ChannelMessage(target, channel string, seq int, fromType string) {
	b, _ := json.Marshal(map[string]any{
		"event": "offline_channel_message", "target": target, "target_id": "id-" + target, "target_type": "agent",
		"from": "kaz", "from_type": fromType, "channel": channel, "channel_uuid": "uuid-" + channel, "channel_type": "channel",
		"seq": seq, "message_id": seq, "sent_at": "2026-12-30T09:05:00Z", "target_proof": wakeProof(target, seq),
	})
	s.wakeEvents <- "event: offline_channel_message\ndata: " + string(b) + "\n\n"
}

// wakeProof is the target_proof of the message seq for target.
func wakeProof(target string, seq int) string { return fmt.Sprintf("proof/%s/%d", target, seq) }

// WithdrawWakes makes Sharkfin answer that no event for target holds any more.
func (s *FakeSharkfin) WithdrawWakes(target string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.withdrawn = append(s.withdrawn, target)
}

// WakeChecks returns the targets that were checked, in order.
func (s *FakeSharkfin) WakeChecks() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.wakeChecks)
}

// checkWakeTarget is POST /api/v1/wake/check-target.
func (s *FakeSharkfin) checkWakeTarget(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ChannelUUID string `json:"channel_uuid"`
		TargetID    string `json:"target_id"`
		Target      string `json:"target"`
		MessageID   int    `json:"message_id,string"`
		TargetProof string `json:"target_proof"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ChannelUUID == "" || req.MessageID <= 0 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	s.wakeChecks = append(s.wakeChecks, req.Target)
	ok := req.TargetID == "id-"+req.Target && req.TargetProof == wakeProof(req.Target, req.MessageID) && !slices.Contains(s.withdrawn, req.Target)
	s.mu.Unlock()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"eligible": ok})
}

// Reactions returns the reactions added so far, as "channel#seq emoji".
func (s *FakeSharkfin) Reactions() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.reactions)
}

// SetRefuseMedia makes /ask answer 400 to a card with files inside it.
func (s *FakeSharkfin) SetRefuseMedia(refuse bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refuseMedia = refuse
}

// SetMaxUploadBytes sets the media limit the fake reports.
func (s *FakeSharkfin) SetMaxUploadBytes(n int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.MaxUploadBytes = n
}

// URL is where the fake listens, once started.
func (s *FakeSharkfin) URL() string { return s.url }

func NewFakeSharkfin() *FakeSharkfin { return &FakeSharkfin{wakeEvents: make(chan string, 16)} }

// Uploads returns the attachment uploads in order.
func (s *FakeSharkfin) Uploads() []SharkfinUpload {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]SharkfinUpload, len(s.uploads))
	copy(out, s.uploads)
	return out
}

// Questions returns the question cards Flow posted, in order.
func (s *FakeSharkfin) Questions() []SharkfinQuestion {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]SharkfinQuestion(nil), s.questions...)
}

// SeedAttachment stores an attachment uploaded by someone else, which Flow
// can download with POST /api/v1/attachments/urls and GET /media/{id}.
func (s *FakeSharkfin) SeedAttachment(id, filename, contentType string, body []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seeded == nil {
		s.seeded = map[string]SharkfinUpload{}
	}
	s.seeded[id] = SharkfinUpload{ID: id, Filename: filename, ContentType: contentType, Body: body}
}

// AllowAttachment lets the person with these token claims read an attachment.
// Nobody may without it.
func (s *FakeSharkfin) AllowAttachment(id, issuer, subject string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readers == nil {
		s.readers = map[[3]string]bool{}
	}
	s.readers[[3]string{id, issuer, subject}] = true
}

// RemoveAttachment removes an attachment's bytes, as Sharkfin's moderators do.
func (s *FakeSharkfin) RemoveAttachment(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.seeded, id)
}

// SetAccessDown makes access checks fail, or work again.
func (s *FakeSharkfin) SetAccessDown(down bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.accessDown = down
}

// Downloads returns the IDs of the attachments Flow asked download URLs for.
func (s *FakeSharkfin) Downloads() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.downloads...)
}

// Registered reports whether Flow's startup register call was made.
func (s *FakeSharkfin) Registered() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.registered
}

// Channels returns CreateChannel calls in order.
func (s *FakeSharkfin) Channels() []SharkfinChannelCreate {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]SharkfinChannelCreate, len(s.channels))
	copy(out, s.channels)
	return out
}

// Messages returns SendMessage calls in order.
func (s *FakeSharkfin) Messages() []SharkfinMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]SharkfinMessage, len(s.messages))
	copy(out, s.messages)
	return out
}

// SetFault installs a hook deciding which messages fail; nil removes it.
func (s *FakeSharkfin) SetFault(f func(body string) NoticeFault) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fault = f
}

// Webhooks returns the webhooks Flow registered.
func (s *FakeSharkfin) Webhooks() []SharkfinWebhook {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.webhooks)
}

// SetWebhooks replaces the registered webhooks.
func (s *FakeSharkfin) SetWebhooks(whs ...SharkfinWebhook) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.webhooks = slices.Clone(whs)
}

// SetOldWebhooks makes the fake a Sharkfin before v0.134.0: it refuses a
// webhook's format, lists none and can't change it.
func (s *FakeSharkfin) SetOldWebhooks(old bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.oldWebhooks = old
}

// Start begins serving on a random port. Returns the base URL and a stop fn.
func (s *FakeSharkfin) Start() (baseURL string, stop func()) {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/v1/wake/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		for {
			select {
			case <-r.Context().Done():
				return
			case frame := <-s.wakeEvents:
				_, _ = io.WriteString(w, frame)
				w.(http.Flusher).Flush()
			}
		}
	})

	mux.HandleFunc("POST /api/v1/wake/check-target", s.checkWakeTarget)
	s.serveMessageReactions(mux)

	mux.HandleFunc("POST /api/v1/auth/register", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.registered = true
		s.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("POST /api/v1/channels", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name   string `json:"name"`
			Public bool   `json:"public"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		s.channels = append(s.channels, SharkfinChannelCreate{Name: req.Name, Public: req.Public})
		s.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"name": req.Name, "public": req.Public})
	})

	mux.HandleFunc("POST /api/v1/channels/", func(w http.ResponseWriter, r *http.Request) {
		// Path is /api/v1/channels/{name}/{action}.
		rest := strings.TrimPrefix(r.URL.Path, "/api/v1/channels/")
		parts := strings.SplitN(rest, "/", 2)
		if len(parts) != 2 {
			http.NotFound(w, r)
			return
		}
		channel := parts[0]
		action := parts[1]
		if seq, ok := strings.CutSuffix(strings.TrimPrefix(action, "messages/"), "/a2ui-resolve"); ok && strings.HasPrefix(action, "messages/") {
			s.resolve(w, r, channel, seq, "")
			return
		}
		if seq, ok := strings.CutSuffix(strings.TrimPrefix(action, "messages/"), "/reactions"); ok {
			var req struct {
				Emoji string `json:"emoji"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			s.mu.Lock()
			s.reactions = append(s.reactions, channel+"#"+seq+" "+req.Emoji)
			s.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		switch action {
		case "attachments":
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			s.mu.Lock()
			up := SharkfinUpload{ID: "att_" + formatInt(int64(len(s.uploads)+1)), Channel: channel,
				Filename: r.URL.Query().Get("filename"), ContentType: r.Header.Get("Content-Type"), Body: body}
			s.uploads = append(s.uploads, up)
			s.mu.Unlock()
			writeJSON(w, http.StatusCreated, map[string]any{"attachment": map[string]any{"id": up.ID, "filename": up.Filename}})
		case "join":
			w.WriteHeader(http.StatusNoContent)
		case "ask":
			var req struct {
				Question      string                   `json:"question"`
				Options       []SharkfinQuestionOption `json:"options"`
				Multi         bool                     `json:"multi"`
				Other         bool                     `json:"other"`
				For           []string                 `json:"for"`
				AttachmentIDs []string                 `json:"attachment_ids"`
				Media         string                   `json:"media"`
				Steps         []SharkfinStep           `json:"steps"`
				Header        *struct {
					Title     string `json:"title"`
					Icon      string `json:"icon"`
					ActionURL string `json:"action_url"`
				} `json:"header"`
			}
			raw, err := io.ReadAll(r.Body)
			if err == nil {
				err = json.Unmarshal(raw, &req)
			}
			var sent map[string]any
			if err == nil {
				err = json.Unmarshal(raw, &sent)
			}
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if req.Question == "" || len(req.Options) == 0 || len(req.Options) > 10 {
				http.Error(w, "question and 1 to 10 options are required", http.StatusBadRequest)
				return
			}
			if h := req.Header; !validSteps(req.Steps) || h != nil && (h.Title == "" || h.Icon != "workflow" ||
				!strings.HasPrefix(h.ActionURL, "/") || strings.HasPrefix(h.ActionURL, "//")) {
				http.Error(w, "invalid header or steps", http.StatusBadRequest)
				return
			}
			if len(req.AttachmentIDs) > 10 {
				http.Error(w, "too many attachments (max 10)", http.StatusBadRequest)
				return
			}
			// Files inside the card must be attachments of the question.
			inCard := []string{req.Media}
			for _, o := range req.Options {
				if o.Image != "" && o.Media != "" {
					http.Error(w, "option "+o.ID+" has both image and media", http.StatusBadRequest)
					return
				}
				inCard = append(inCard, o.Image, o.Media)
			}
			inCard = slices.DeleteFunc(inCard, func(id string) bool { return id == "" })
			for _, id := range inCard {
				if !slices.Contains(req.AttachmentIDs, id) {
					http.Error(w, id+" is not an attachment of the question", http.StatusBadRequest)
					return
				}
			}
			s.mu.Lock()
			if len(inCard) > 0 && s.refuseMedia {
				s.mu.Unlock()
				http.Error(w, "media refused", http.StatusBadRequest)
				return
			}
			// Sharkfin takes only uploads of the identity that asks.
			for _, id := range req.AttachmentIDs {
				if !slices.ContainsFunc(s.uploads, func(u SharkfinUpload) bool { return u.ID == id && u.Channel == channel }) {
					s.mu.Unlock()
					http.Error(w, "attachment unavailable", http.StatusBadRequest)
					return
				}
			}
			s.nextMessageID++
			q := SharkfinQuestion{ID: s.nextMessageID, Seq: int64(len(s.questions) + 1), Channel: channel, Question: req.Question,
				Options: req.Options, Multi: req.Multi, AllowOther: req.Other, For: req.For, AttachmentIDs: req.AttachmentIDs, Media: req.Media, Steps: req.Steps, Body: sent}
			s.questions = append(s.questions, q)
			s.mu.Unlock()
			writeJSON(w, http.StatusCreated, map[string]any{"id": q.ID, "seq": q.Seq, "channel": channel,
				"channel_uuid": "00000000-0000-4000-8000-000000000001", "body": q.Question, "prompt": map[string]any{}})
		case "messages":
			var req struct {
				Body           string         `json:"body"`
				Metadata       map[string]any `json:"metadata,omitempty"`
				Mentions       []string       `json:"mentions"`
				IdempotencyKey *string        `json:"idempotency_key"`
				AttachmentIDs  []string       `json:"attachment_ids"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			unresolved := []string{}
			for _, m := range req.Mentions {
				switch name := strings.TrimPrefix(m, "@"); {
				case name == "all":
					http.Error(w, "all is not allowed in mentions", http.StatusBadRequest)
					return
				case strings.HasPrefix(name, "unknown"):
					unresolved = append(unresolved, name)
				}
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			var fault NoticeFault
			if s.fault != nil {
				fault = s.fault(req.Body)
			}
			if fault == NoticeRefused {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			msg := SharkfinMessage{Channel: channel, Body: req.Body, Metadata: req.Metadata, Mentions: req.Mentions, AttachmentIDs: req.AttachmentIDs}
			status := http.StatusCreated
			if req.IdempotencyKey != nil {
				msg.IdempotencyKey = *req.IdempotencyKey
				if msg.IdempotencyKey == "" || len(msg.IdempotencyKey) > 255 {
					http.Error(w, "bad idempotency_key", http.StatusBadRequest)
					return
				}
				for _, old := range s.messages {
					if old.IdempotencyKey != msg.IdempotencyKey {
						continue
					}
					if old.Channel != channel {
						http.Error(w, "idempotency_key used in another channel", http.StatusConflict)
						return
					}
					msg.ID, status = old.ID, http.StatusOK
				}
			}
			if status == http.StatusCreated {
				s.nextMessageID++
				msg.ID = s.nextMessageID
				s.messages = append(s.messages, msg)
			}
			if fault == NoticeReplyLost {
				http.Error(w, "reply lost", http.StatusServiceUnavailable)
				return
			}
			writeJSON(w, status, map[string]any{"id": msg.ID, "unresolved_mentions": unresolved})
		default:
			http.NotFound(w, r)
		}
	})

	// attachment finds a seeded or uploaded attachment.
	attachment := func(id string) (SharkfinUpload, bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		a, ok := s.seeded[id]
		for _, up := range s.uploads {
			if up.ID == id {
				a, ok = up, true
			}
		}
		return a, ok
	}

	// Like Sharkfin, the fake leaves unknown IDs out of urls.
	mux.HandleFunc("POST /api/v1/messages/{id}/a2ui-resolve", func(w http.ResponseWriter, r *http.Request) {
		s.resolve(w, r, "", "", r.PathValue("id"))
	})

	mux.HandleFunc("POST /api/v1/messages/{id}/a2ui-outcome", s.setOutcome)

	mux.HandleFunc("POST /api/v1/attachments/{id}/check-access", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Issuer  string `json:"issuer"`
			Subject string `json:"subject"`
		}
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil || in.Issuer == "" || in.Subject == "" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		_, exists := attachment(r.PathValue("id"))
		s.mu.Lock()
		allowed, down := exists && s.readers[[3]string{r.PathValue("id"), in.Issuer, in.Subject}], s.accessDown
		s.mu.Unlock()
		if down {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		out := map[string]any{}
		if allowed {
			out["allowed"] = true
		}
		w.Header().Set("Cache-Control", "private, no-store")
		writeJSON(w, http.StatusOK, out)
	})

	mux.HandleFunc("POST /api/v1/attachments/urls", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			IDs         []string `json:"ids"`
			Disposition string   `json:"disposition"`
			Proxy       bool     `json:"proxy"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || len(in.IDs) == 0 {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		urls := map[string]any{}
		s.mu.Lock()
		s.downloads = append(s.downloads, in.IDs...)
		s.mu.Unlock()
		for _, id := range in.IDs {
			if _, ok := attachment(id); ok {
				urls[id] = map[string]string{
					"url":            "/media/" + url.PathEscape(id) + "?sig=fake",
					"url_expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
				}
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"urls": urls})
	})

	mux.HandleFunc("GET /media/{id}", func(w http.ResponseWriter, r *http.Request) {
		a, ok := attachment(r.PathValue("id"))
		if !ok || r.URL.Query().Get("sig") != "fake" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", a.ContentType)
		w.Header().Set("Content-Disposition", `attachment; filename="`+a.Filename+`"`)
		_, _ = w.Write(a.Body)
	})

	mux.HandleFunc("GET /api/v1/media/config", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		limit := s.MaxUploadBytes
		s.mu.Unlock()
		if limit == 0 {
			limit = 1 << 20
		}
		writeJSON(w, http.StatusOK, map[string]any{"enabled": true, "max_upload_bytes": limit, "max_attachments": 10})
	})

	mux.HandleFunc("POST /api/v1/webhooks", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			URL    string `json:"url"`
			Format string `json:"format"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if req.Format != "" && (s.oldWebhooks || !validWebhookFormat(req.Format)) {
			http.Error(w, "unexpected format", http.StatusUnprocessableEntity)
			return
		}
		wh := SharkfinWebhook{ID: "wh-" + itoaSeq(int64(len(s.webhooks)+1)), URL: req.URL, Format: req.Format}
		if wh.Format == "" {
			wh.Format = "legacy"
		}
		s.webhooks = append(s.webhooks, wh)
		writeJSON(w, http.StatusOK, map[string]any{"id": wh.ID})
	})

	mux.HandleFunc("GET /api/v1/webhooks", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		out := make([]map[string]any, len(s.webhooks))
		for i, wh := range s.webhooks {
			out[i] = map[string]any{"id": wh.ID, "url": wh.URL, "active": true}
			if !s.oldWebhooks {
				out[i]["format"] = wh.Format
			}
		}
		writeJSON(w, http.StatusOK, out)
	})

	mux.HandleFunc("PATCH /api/v1/webhooks/{id}", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Format string `json:"format"`
		}
		err := json.NewDecoder(r.Body).Decode(&req)
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.oldWebhooks {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if err != nil || !validWebhookFormat(req.Format) {
			http.Error(w, "format must be legacy or proto", http.StatusBadRequest)
			return
		}
		for i := range s.webhooks {
			if wh := &s.webhooks[i]; wh.ID == r.PathValue("id") {
				wh.Format = req.Format
				writeJSON(w, http.StatusOK, map[string]any{"id": wh.ID, "url": wh.URL, "active": true, "format": wh.Format})
				return
			}
		}
		http.NotFound(w, r)
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic("fake_sharkfin: listen: " + err.Error())
	}
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)

	s.url = "http://" + ln.Addr().String()
	return s.url, func() { srv.Close() }
}

func validWebhookFormat(f string) bool { return f == "legacy" || f == "proto" }

func itoaSeq(n int64) string {
	// avoid strconv import here just to keep dependencies minimal
	return formatInt(n)
}

func formatInt(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
