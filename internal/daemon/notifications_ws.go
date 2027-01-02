// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/charmbracelet/log"
	"github.com/coder/websocket"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/notifications"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/provisioning"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// NotificationPath is the notification_path of /ui/health: Flow's
// WebSocket notification stream.
const NotificationPath = "/v1/notifications/subscribe"

// Keepalive defaults and bounds of the notification stream.
const (
	notifyDefaultPing  = 60 * time.Second
	notifyDefaultPong  = 150 * time.Second
	notifyMinInterval  = time.Second
	notifyMaxPing      = 5 * time.Minute
	notifyMaxPong      = 15 * time.Minute
	notifyWriteTimeout = 10 * time.Second
	notifyReplayPage   = 500
)

// Values of "type" on the badge and keepalive frames.
const (
	notifyTypeBadge = "badge"
	notifyTypePing  = "ping"
	notifyTypePong  = "pong"
)

// notificationAPI serves GET /v1/notifications/subscribe.
type notificationAPI struct {
	store domain.Store
	svc   *workflow.Service
	authz *AuthzService
	hub   *notifications.Hub
	// minInterval is the least ping_interval and pong_timeout accepted
	// (tests lower it).
	minInterval time.Duration
	// mayReadRun decides who gets the progress of a run. Nil sends none.
	mayReadRun func(ctx context.Context, who provisioning.Person, run *domain.ProvisioningRun) bool
	// mayReadCeremony decides who is told of a ceremony. Nil tells nobody.
	mayReadCeremony func(ctx context.Context, r *domain.CeremonyRequest) bool
}

func registerNotificationRoutes(mux *http.ServeMux, store domain.Store, svc *workflow.Service, authz *AuthzService, hub *notifications.Hub, mayReadRun func(context.Context, provisioning.Person, *domain.ProvisioningRun) bool, mayReadCeremony func(context.Context, *domain.CeremonyRequest) bool) *notificationAPI {
	a := &notificationAPI{mayReadRun: mayReadRun, mayReadCeremony: mayReadCeremony, store: store, svc: svc, authz: authz, hub: hub, minInterval: notifyMinInterval}
	mux.HandleFunc("GET "+NotificationPath, a.subscribe)
	return a
}

// subscribeParams are the query parameters of the stream.
type subscribeParams struct {
	since   int64
	ping    time.Duration
	pong    time.Duration
	dismiss bool
}

func (a *notificationAPI) parseParams(r *http.Request) (subscribeParams, error) {
	p := subscribeParams{ping: notifyDefaultPing, pong: notifyDefaultPong}
	q := r.URL.Query()
	since := q.Get("since")
	if since == "" {
		since = r.Header.Get("Last-Event-ID")
	}
	if since = strings.TrimSpace(since); since != "" {
		v, err := strconv.ParseInt(since, 10, 64)
		if err != nil || v < 0 {
			return p, fmt.Errorf("invalid since %q", since)
		}
		p.since = v
	}
	duration := func(name string, def, hi time.Duration) (time.Duration, error) {
		raw := strings.TrimSpace(q.Get(name))
		if raw == "" {
			return def, nil
		}
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			return 0, fmt.Errorf("invalid %s %q", name, raw)
		}
		return min(max(d, a.minInterval), hi), nil
	}
	var err error
	if p.ping, err = duration("ping_interval", notifyDefaultPing, notifyMaxPing); err != nil {
		return p, err
	}
	if p.pong, err = duration("pong_timeout", notifyDefaultPong, notifyMaxPong); err != nil {
		return p, err
	}
	p.pong = max(p.pong, p.ping)
	switch v := strings.ToLower(strings.TrimSpace(q.Get("dismiss"))); v {
	case "", "false", "0":
	case "true", "1":
		p.dismiss = true
	default:
		return p, fmt.Errorf("invalid dismiss %q", v)
	}
	return p, nil
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// subscribe streams the caller's notifications over a WebSocket: first the
// replay (with since=0, the notifications not yet dismissed; else every
// row after since), then a badge frame, then new rows as they come, each
// followed by a badge frame when the caller's action count changed. The count
// also changes with the caller's due window and as items enter it.
func (a *notificationAPI) subscribe(w http.ResponseWriter, r *http.Request) {
	id, ok := flowauth.IdentityFromContext(r.Context())
	if !ok || strings.TrimSpace(id.CanonicalName()) == "" {
		writeJSONError(w, http.StatusUnauthorized, "missing authenticated identity")
		return
	}
	p, err := a.parseParams(r)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	// The stream outlives the server's read and write timeouts.
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{})
	_ = rc.SetWriteDeadline(time.Time{})
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		// Callers authenticate with a bearer token, an API key or a client
		// certificate, never an ambient browser cookie, so a cross-origin
		// page cannot open the stream as someone else. Gateways (Pylon,
		// Scope's BFF) forward the browser's Origin.
		InsecureSkipVerify: true,
	})
	if err != nil {
		log.Debug("notification stream: accept", "err", err)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	s := &notifyStream{
		api:    a,
		conn:   conn,
		params: p,
		caller: actionCallerOf(ctx, a.svc),
		badge:  -1,
	}
	if person, err := signedInPerson(ctx); err == nil {
		s.person = personOf(person)
	}
	err = s.run(ctx, cancel)
	switch {
	case err == nil, errors.Is(err, context.Canceled):
		_ = conn.Close(websocket.StatusNormalClosure, "")
	case errors.Is(err, errPongTimeout):
		_ = conn.Close(websocket.StatusPolicyViolation, "pong timeout")
	case errors.Is(err, errSubscriberLost):
		_ = conn.Close(websocket.StatusTryAgainLater, "fell behind: reconnect with since")
	default:
		log.Debug("notification stream ended", "caller", id.CanonicalName(), "err", err)
		_ = conn.Close(websocket.StatusInternalError, "")
	}
}

var (
	errPongTimeout    = errors.New("pong timeout")
	errSubscriberLost = errors.New("subscriber fell behind")
)

// notifyStream is one subscriber's connection.
type notifyStream struct {
	api    *notificationAPI
	conn   *websocket.Conn
	params subscribeParams
	caller workflow.ActionCaller
	// person is empty unless a person signed in directly.
	person provisioning.Person
	// badge is the last badge count sent (-1: none yet).
	badge int32
	// windowed is set while the subscriber has a due window. dueSoon fires
	// when the next item enters it, or a blocked item is nearly due.
	windowed bool
	dueSoon  *time.Timer
	// activity is the UnixNano time of the last message from the client.
	activity atomic.Int64
}

func (s *notifyStream) run(ctx context.Context, cancel context.CancelFunc) error {
	// Subscribe before the replay so that no row is missed between them;
	// rows the replay already covered are skipped by ID.
	sub := s.api.hub.Subscribe()
	defer sub.Close()

	s.activity.Store(time.Now().UnixNano())
	readErr := make(chan error, 1)
	go func() {
		for {
			_, data, err := s.conn.Read(ctx)
			if err != nil {
				readErr <- err
				cancel()
				return
			}
			s.activity.Store(time.Now().UnixNano())
			// Any message shows that the client is alive; the pong is the
			// only one Flow knows, others are ignored.
			var msg flowv1.NotificationKeepalive
			if err := wire.Unmarshal(data, &msg); err != nil || msg.GetType() != notifyTypePong {
				log.Debug("notification stream: ignored a client message that is not a pong")
			}
		}
	}()

	last, err := s.replay(ctx)
	if err != nil {
		return err
	}
	s.dueSoon = time.NewTimer(0)
	defer s.dueSoon.Stop()
	if err := s.sendBadge(ctx); err != nil {
		return err
	}

	ping := time.NewTicker(s.params.ping)
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			select {
			case err := <-readErr:
				if websocket.CloseStatus(err) != -1 {
					return nil
				}
			default:
			}
			return ctx.Err()
		case <-s.api.hub.Done():
			return nil
		case <-sub.Lost():
			return errSubscriberLost
		case n := <-sub.Events():
			batch := []*domain.Notification{n}
		drain:
			for len(batch) < notifyReplayPage {
				select {
				case n := <-sub.Events():
					batch = append(batch, n)
				default:
					break drain
				}
			}
			sent := false
			f := s.api.newFilter(s.caller)
			for _, n := range batch {
				if n.Kind == notifications.KindRefresh {
					sent = sent || s.refreshes(n)
					continue
				}
				if n.Kind == notifications.KindProvisioning {
					if err := s.sendProgress(ctx, n.Provisioning); err != nil {
						return err
					}
					continue
				}
				if n.Kind == notifications.KindCeremony {
					if err := s.sendCeremony(ctx, n.Ceremony); err != nil {
						return err
					}
					continue
				}
				if n.ID <= last {
					continue
				}
				ok, err := s.deliver(ctx, f, n)
				if err != nil {
					return err
				}
				sent = sent || ok
			}
			if sent {
				if err := s.sendBadge(ctx); err != nil {
					return err
				}
			}
		case <-s.dueSoon.C:
			if err := s.sendBadge(ctx); err != nil {
				return err
			}
		case <-ping.C:
			if time.Since(time.Unix(0, s.activity.Load())) > s.params.pong {
				return errPongTimeout
			}
			frame, err := wire.Marshal(&flowv1.NotificationKeepalive{Type: notifyTypePing})
			if err != nil {
				return err
			}
			if err := s.write(ctx, frame); err != nil {
				return err
			}
		}
	}
}

// replay sends the stored rows the subscriber has not seen and returns the
// greatest ID it read.
func (s *notifyStream) replay(ctx context.Context) (int64, error) {
	last := s.params.since
	f := s.api.newFilter(s.caller)
	for {
		rows, err := s.api.store.ListNotifications(ctx, domain.NotificationQuery{
			AfterID: last, ActiveOnly: s.params.since == 0, Limit: notifyReplayPage,
		})
		if err != nil {
			return 0, err
		}
		for _, n := range rows {
			last = n.ID
			if n.Kind == domain.NotificationKindNotification && n.DismissedAt != nil {
				continue // dismissed before the subscriber could see it
			}
			if _, err := s.deliver(ctx, f, n); err != nil {
				return 0, err
			}
		}
		if len(rows) < notifyReplayPage {
			return last, nil
		}
	}
}

// deliver sends n when it is for the subscriber and reports whether n
// concerns them. A dismiss for the subscriber is reported even when dismiss
// frames are off (dismiss=false), so the badge still refreshes.
func (s *notifyStream) deliver(ctx context.Context, f *notifyFilter, n *domain.Notification) (bool, error) {
	ok, err := f.allows(ctx, n)
	if err != nil || !ok {
		return false, err
	}
	if n.Kind == domain.NotificationKindDismiss && !s.params.dismiss {
		return true, nil
	}
	frame, err := notificationFrame(n)
	if err != nil {
		return false, err
	}
	return true, s.write(ctx, frame)
}

// sendProgress sends the progress of a run if the subscriber may read it at this
// moment.
func (s *notifyStream) sendProgress(ctx context.Context, p *domain.ProvisioningProgress) error {
	if p == nil || s.person.Subject == "" || s.api.mayReadRun == nil || !s.api.mayReadRun(ctx, s.person, p.Run) {
		return nil
	}
	return s.write(ctx, p.Frame)
}

// sendCeremony tells the subscriber that a ceremony changed, if they may read it
// at this moment. The frame only wakes them: they read the ceremony itself.
func (s *notifyStream) sendCeremony(ctx context.Context, r *domain.CeremonyRequest) error {
	if r == nil || s.api.mayReadCeremony == nil || !s.api.mayReadCeremony(ctx, r) {
		return nil
	}
	frame, err := wire.Marshal(&flowv1.CeremonyStatusChanged{Type: notifications.KindCeremony, RequestId: r.Binding.RequestID, State: flowv1.CeremonyState(r.State)})
	if err != nil {
		return err
	}
	return s.write(ctx, frame)
}

func (s *notifyStream) write(ctx context.Context, frame []byte) error {
	wctx, cancel := context.WithTimeout(ctx, notifyWriteTimeout)
	defer cancel()
	return s.conn.Write(wctx, websocket.MessageText, frame)
}

// refreshes reports whether n, a KindRefresh row, can change the badge.
func (s *notifyStream) refreshes(n *domain.Notification) bool {
	if n.RecipientPrincipal != "" {
		return s.caller.Is(n.RecipientPrincipal)
	}
	// A blocked item comes and goes with its due time in every badge.
	return s.windowed || domain.IsBlockedStep(n.StepID)
}

// sendBadge sends the caller's action count (as GET /v1/me/action-summary
// counts it: due_soon_count when set, else total_count) when it changed, and
// sets the timer for the next item to become due soon.
func (s *notifyStream) sendBadge(ctx context.Context) error {
	sum, next, err := newItemSearcher(s.api.store, s.api.svc, s.api.authz).actionSummary(ctx)
	if err != nil {
		return err
	}
	s.windowed = sum.DueSoonCount != nil
	s.dueSoon.Stop()
	if !next.IsZero() {
		s.dueSoon.Reset(time.Until(next))
	}
	count := sum.GetTotalCount()
	if s.windowed {
		count = sum.GetDueSoonCount()
	}
	if count == s.badge {
		return nil
	}
	s.badge = count
	frame, err := badgeFrame(count)
	if err != nil {
		return err
	}
	return s.write(ctx, frame)
}

// badgeFrame encodes the badge number; 0, which clears the badge, is sent too.
func badgeFrame(count int32) ([]byte, error) {
	return wire.Marshal(&flowv1.NotificationBadge{Type: notifyTypeBadge, Count: proto.Int32(count)})
}

// notificationFrame encodes n as a workfort.common.v1 frame.
func notificationFrame(n *domain.Notification) ([]byte, error) {
	if n.Kind == domain.NotificationKindDismiss {
		return wire.Marshal(dismissalToProto(n))
	}
	m, err := notificationToProto(n)
	if err != nil {
		return nil, err
	}
	return wire.Marshal(m)
}

func dismissalToProto(n *domain.Notification) *commonv1.NotificationDismissed {
	return &commonv1.NotificationDismissed{
		Type:    domain.NotificationKindDismiss,
		Channel: n.Channel,
		UpToId:  strconv.FormatInt(n.UpToID, 10),
	}
}

func notificationToProto(n *domain.Notification) (*commonv1.Notification, error) {
	meta := map[string]any{"work_item_id": n.WorkItemID}
	for k, v := range map[string]string{"project_id": n.ProjectID, "instance_id": n.InstanceID, "action": n.Action, "step_id": n.StepID} {
		if v != "" {
			meta[k] = v
		}
	}
	md, err := structpb.NewStruct(meta)
	if err != nil {
		return nil, err
	}
	return &commonv1.Notification{
		Id:       strconv.FormatInt(n.ID, 10),
		Channel:  n.Channel,
		Title:    n.Title,
		Body:     n.Body,
		Urgency:  n.Urgency,
		Route:    n.Route,
		SentAt:   timestamppb.New(n.SentAt),
		Metadata: md,
	}, nil
}

// notifyFilter decides which rows are for a caller. It caches role
// and policy lookups, so use one per batch of rows.
type notifyFilter struct {
	api    *notificationAPI
	caller workflow.ActionCaller
	check  *workflow.ActionChecker
	r      *refResolver
}

func (a *notificationAPI) newFilter(caller workflow.ActionCaller) *notifyFilter {
	return &notifyFilter{
		api:    a,
		caller: caller,
		check:  a.svc.NewActionChecker(caller),
		r:      newRefResolver(a.store, a.authz),
	}
}

// allows reports whether n is for the subscriber: it names them, or a role
// they hold (or, for a dismiss, nobody in particular), and they may read
// the work item. A gate's role notification also needs work_item:transition and
// the item still waiting for the caller's approval at that gate (not
// decided by them yet, no_self_approval).
func (f *notifyFilter) allows(ctx context.Context, n *domain.Notification) (bool, error) {
	switch {
	case n.RecipientPrincipal != "":
		if !f.caller.Is(n.RecipientPrincipal) {
			return false, nil
		}
	case n.TargetRole != "":
		if !f.check.HoldsRole(ctx, n.TargetRole) {
			return false, nil
		}
	case n.Kind != domain.NotificationKindDismiss:
		return false, nil
	}
	project, err := f.r.project(ctx, n.ProjectID)
	if err != nil {
		return false, err
	}
	if n.InstanceID != "" {
		inst, err := f.r.instance(ctx, n.InstanceID)
		if err != nil && !errors.Is(err, domain.ErrNotFound) {
			return false, err
		}
		project = project.In(inst)
	}
	if ok, err := f.permitted(ctx, "work_item:read", project); !ok || err != nil {
		return false, err
	}
	if n.Kind != domain.NotificationKindNotification || n.TargetRole == "" {
		return true, nil
	}
	if ok, err := f.permitted(ctx, policy.CapWorkItemTransition, project); !ok || err != nil {
		return false, err
	}
	w, err := f.api.store.GetWorkItem(ctx, n.WorkItemID)
	if errors.Is(err, domain.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if w.CurrentStepID != n.StepID {
		return false, nil
	}
	inst, err := f.r.instance(ctx, w.InstanceID)
	if err != nil {
		return false, ignoreNotFound(err)
	}
	tpl, err := f.r.template(ctx, inst.TemplateID)
	if err != nil {
		return false, ignoreNotFound(err)
	}
	return f.check.AwaitsApproval(ctx, tpl.full, w)
}

func (f *notifyFilter) permitted(ctx context.Context, capability string, project policy.ProjectRef) (bool, error) {
	err := f.r.authorize(ctx, capability, project)
	if errors.Is(err, domain.ErrPermissionDenied) {
		return false, nil
	}
	return err == nil, err
}

func ignoreNotFound(err error) error {
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	return err
}
