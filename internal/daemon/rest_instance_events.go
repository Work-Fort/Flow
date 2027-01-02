// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"fmt"
	"net/http"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// instanceEventWriteTimeout bounds writing to a client that stopped reading.
const instanceEventWriteTimeout = 10 * time.Second

type instanceEventAPI struct {
	store     domain.Store
	svc       *workflow.Service
	authz     *AuthzService
	keepAlive time.Duration
}

func registerInstanceEventRoute(mux *http.ServeMux, store domain.Store, svc *workflow.Service, authz *AuthzService, keepAlive time.Duration) {
	if keepAlive <= 0 {
		keepAlive = DefaultWakeKeepAlive
	}
	a := &instanceEventAPI{store: store, svc: svc, authz: authz, keepAlive: keepAlive}
	mux.HandleFunc("GET /v1/instances/{id}/events", a.stream)
}

// stream sends a flowv1.InstanceItemEvent for every decision at a gate, step
// change, and change of a comment or attachment of the instance's items, as
// server-sent events. They are hints: nothing is stored or replayed, and a
// client reads the open items after each connect. The stream ends when the
// client falls behind or loses work_item:read, so that it never misses hints
// unnoticed.
func (a *instanceEventAPI) stream(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := instanceIDOf(ctx, a.store, r.PathValue("id"))
	if !a.authz.AuthorizeHTTP(w, r, "work_item:read", a.authz.ResolveInstanceProject(ctx, id)) {
		return
	}
	if _, err := a.store.GetInstance(ctx, id); err != nil {
		writeDomainError(w, err)
		return
	}
	// Subscribed before the client hears that it is connected: whatever it
	// reads after that, later changes come as hints.
	sub := a.svc.ItemHints().Subscribe(id)
	defer sub.Close()

	rc := http.NewResponseController(w)
	// The stream outlives the server's read and write timeouts.
	_ = rc.SetReadDeadline(time.Time{})
	write := func(format string, args ...any) error {
		_ = rc.SetWriteDeadline(time.Now().Add(instanceEventWriteTimeout))
		if _, err := fmt.Fprintf(w, format, args...); err != nil {
			return err
		}
		return rc.Flush()
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if err := write(": connected\n\n"); err != nil {
		return
	}
	// The policy, or the instance's project, may change while the stream is open.
	allowed := func() bool {
		return a.authz.Authorize(ctx, "work_item:read", a.authz.ResolveInstanceProject(ctx, id)) == nil
	}
	keepAlive := time.NewTicker(a.keepAlive)
	defer keepAlive.Stop()
	for {
		var err error
		select {
		case <-ctx.Done():
			return
		case hint, ok := <-sub.Events():
			if !ok || !allowed() {
				return
			}
			var data []byte
			if data, err = wire.Marshal(&flowv1.InstanceItemEvent{ItemId: hint.WorkItemID, Event: hint.Event}); err == nil {
				err = write("event: %s\ndata: %s\n\n", hint.Event, data)
			}
		case <-keepAlive.C:
			if !allowed() {
				return
			}
			err = write(": keepalive\n\n")
		}
		if err != nil {
			log.Debug("instance event stream ended", "instance", id, "err", err)
			return
		}
	}
}
