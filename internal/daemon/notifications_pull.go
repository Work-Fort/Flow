// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow"
)

const (
	pullDefaultLimit = 50
	pullMaxLimit     = 200
	// pullBatch rows are read at a time, and at most pullMaxRows for a page.
	pullBatch         = 200
	pullMaxRows       = 2000
	pullMaxDismissals = 500
)

func pullParams(r *http.Request) (since int64, limit int, problem string) {
	q := r.URL.Query()
	if s := q.Get("surface"); s != "" && s != "mobile" {
		return 0, 0, "surface must be mobile"
	}
	var err error
	if v := q.Get("since"); v != "" {
		if since, err = strconv.ParseInt(v, 10, 64); err != nil || since < 0 {
			return 0, 0, "since must be a cursor"
		}
	}
	limit = pullDefaultLimit
	if v := q.Get("limit"); v != "" {
		if limit, err = strconv.Atoi(v); err != nil || limit < 1 {
			return 0, 0, "limit must be a positive number"
		}
	}
	return since, min(limit, pullMaxLimit), ""
}

// notifications is GET /v1/me/notifications: what the stream of
// GET /v1/notifications/subscribe has after the same cursor, as far as it is
// still pending for the caller at this moment, and what no longer is.
func (a *pushAPI) notifications(w http.ResponseWriter, r *http.Request, owner domain.PushOwner) {
	since, limit, problem := pullParams(r)
	if problem != "" {
		writeProblem(w, http.StatusBadRequest, problem)
		return
	}
	// Wakes are decided with the rights of the latest sign-in.
	if err := a.notify.store.RefreshPushOwner(r.Context(), owner); err != nil {
		log.Warn("push: refresh the owner of registrations", "err", err)
	}
	out, err := a.notify.pull(r.Context(), since, limit)
	if err != nil {
		a.failed(w, "get notifications", err)
		return
	}
	writeProto(w, http.StatusOK, out)
}

// puller collects one page.
type puller struct {
	api     *notificationAPI
	caller  workflow.ActionCaller
	f       *notifyFilter
	pending map[int64]bool
	// done is, by channel, the last notification that no longer waits for the
	// caller.
	done map[string]int64
}

func (a *notificationAPI) pull(ctx context.Context, since int64, limit int) (*flowv1.GetNotificationsResponse, error) {
	caller := actionCallerOf(ctx, a.svc)
	p := &puller{api: a, caller: caller, f: a.newFilter(caller), pending: map[int64]bool{}, done: map[string]int64{}}
	out := &flowv1.GetNotificationsResponse{}
	// Before the rows: one that comes meanwhile has a greater ID.
	head, err := a.store.LatestNotificationID(ctx)
	if err != nil {
		return nil, err
	}
	if since > head {
		// Flow never gave out this cursor, or was restored from a backup.
		out.ResyncRequired, since = true, 0
	}
	pos := since
page:
	for read := 0; ; {
		rows, err := a.store.ListNotifications(ctx, domain.NotificationQuery{AfterID: pos, ActiveOnly: since == 0, Limit: pullBatch})
		if err != nil {
			return nil, err
		}
		for _, n := range rows {
			if len(out.Notifications) == limit {
				out.HasMore = true
				break page
			}
			show, err := p.look(ctx, n)
			if err != nil {
				return nil, err
			}
			if show {
				msg, err := notificationToProto(n)
				if err != nil {
					return nil, err
				}
				out.Notifications = append(out.Notifications, msg)
			}
			pos = n.ID
		}
		if len(rows) < pullBatch {
			pos = max(pos, head)
			break
		}
		if read += len(rows); read >= pullMaxRows {
			out.HasMore = true
			break
		}
	}
	out.NextCursor = pos
	return out, p.dismissals(ctx, out)
}

// look reports whether n is a notification that waits for the caller, and notes
// what it says is done.
func (p *puller) look(ctx context.Context, n *domain.Notification) (bool, error) {
	if n.Kind == domain.NotificationKindDismiss {
		concerns, err := p.f.allows(ctx, n)
		if err == nil && !concerns && n.RecipientPrincipal == "" {
			// They may no longer read the item, but were notified of it.
			concerns, err = p.wasNotified(ctx, n)
		}
		if concerns {
			p.done[n.Channel] = max(p.done[n.Channel], n.UpToID)
		}
		return false, err
	}
	if !p.addressed(ctx, n) {
		return false, nil
	}
	if n.DismissedAt == nil {
		ok, err := p.isPending(ctx, n)
		if ok || err != nil {
			return ok, err
		}
	}
	p.done[n.Channel] = max(p.done[n.Channel], n.ID)
	return false, nil
}

// addressed reports whether n names the caller or a role that they hold,
// whether or not they may still see it.
func (p *puller) addressed(ctx context.Context, n *domain.Notification) bool {
	if n.RecipientPrincipal != "" {
		return p.caller.Is(n.RecipientPrincipal)
	}
	return p.f.check.HoldsRole(ctx, n.TargetRole)
}

func (p *puller) wasNotified(ctx context.Context, dismiss *domain.Notification) (bool, error) {
	rows, err := p.api.store.ListNotifications(ctx, domain.NotificationQuery{WorkItemID: dismiss.WorkItemID})
	return slices.ContainsFunc(rows, func(n *domain.Notification) bool {
		return n.Kind == domain.NotificationKindNotification && n.ID <= dismiss.UpToID && p.addressed(ctx, n)
	}), err
}

func (p *puller) isPending(ctx context.Context, n *domain.Notification) (bool, error) {
	if ok, asked := p.pending[n.ID]; asked {
		return ok, nil
	}
	ok, err := p.f.pending(ctx, n)
	if err == nil {
		p.pending[n.ID] = ok
	}
	return ok, err
}

// dismissals adds what the device has to take down. Besides what the page said,
// that is every open notification to the caller that no longer waits for them
// without a dismiss that says so, for example because they lost a right.
func (p *puller) dismissals(ctx context.Context, out *flowv1.GetNotificationsResponse) error {
	open, err := p.api.store.ListNotifications(ctx, domain.NotificationQuery{ActiveOnly: true, Recipients: p.caller.IDs, Roles: p.caller.Groups})
	if err != nil {
		return err
	}
	first := map[string]int64{} // the first pending notification of a channel
	for _, n := range open {
		ok, err := p.isPending(ctx, n)
		if err != nil {
			return err
		}
		if !ok {
			p.done[n.Channel] = max(p.done[n.Channel], n.ID)
		} else if _, has := first[n.Channel]; !has {
			first[n.Channel] = n.ID
		}
	}
	type cutoff struct {
		channel string
		upTo    int64
	}
	var list []cutoff
	for ch, upTo := range p.done {
		// A cutoff takes down everything below it, so it never reaches a request
		// that is still pending.
		if id, has := first[ch]; has {
			upTo = min(upTo, id-1)
		}
		if upTo > 0 {
			list = append(list, cutoff{ch, upTo})
		}
	}
	slices.SortFunc(list, func(a, b cutoff) int {
		return cmp.Or(cmp.Compare(b.upTo, a.upTo), strings.Compare(a.channel, b.channel))
	})
	if len(list) > pullMaxDismissals {
		list, out.DismissalsTruncated = list[:pullMaxDismissals], true
	}
	for _, c := range list {
		out.Dismissals = append(out.Dismissals, dismissalToProto(&domain.Notification{Channel: c.channel, UpToID: c.upTo}))
	}
	return nil
}

// pending reports whether n is for the caller, by the rules of the stream, and
// still waits for them. The store dismisses an assignment that is over; this
// also holds when that failed.
func (f *notifyFilter) pending(ctx context.Context, n *domain.Notification) (bool, error) {
	if n.Kind != domain.NotificationKindNotification || n.DismissedAt != nil {
		return false, nil
	}
	if ok, err := f.allows(ctx, n); !ok || err != nil || n.Action != domain.NotificationActionAssigned {
		return ok, err
	}
	w, err := f.api.store.GetWorkItem(ctx, n.WorkItemID)
	if errors.Is(err, domain.ErrNotFound) {
		return false, nil
	}
	return err == nil && w.CurrentStepID == n.StepID && f.caller.Is(w.AssignedAgentID), err
}
