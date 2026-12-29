// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/charmbracelet/log"
	"github.com/google/uuid"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/pushwake"
	"github.com/Work-Fort/Flow/internal/wiremap"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// PushConfig enables waking mobile devices.
type PushConfig struct {
	// RelayOrigin is the origin that Relay sends to, shown to clients.
	RelayOrigin string
	// Relay sends through the push relay; nil turns that off.
	Relay domain.PushSender
	// UnifiedPush sends to the devices' own endpoints, which Endpoints checks;
	// nil turns that off.
	UnifiedPush domain.PushSender
	Endpoints   domain.PushEndpointChecker
	// Timing is for tests.
	Timing pushwake.Timing
}

func (c *PushConfig) sender(t domain.PushTransport) domain.PushSender {
	switch {
	case c == nil:
		return nil
	case t == domain.PushTransportRelay:
		return c.Relay
	case t == domain.PushTransportUnifiedPush && c.Endpoints != nil:
		return c.UnifiedPush
	}
	return nil
}

const (
	maxPushBody        = 16 << 10
	maxPushDeviceLabel = 100
	maxPushWakeToken   = 4096
)

var (
	// pushRegistrationID is what fits in a path segment as it is.
	pushRegistrationID = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._~-]{0,127}$`)
	// pushWakeToken is the token68 syntax of the Authorization header.
	pushWakeToken = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)
)

// pushAPI serves the routes of workfort/flow/v1/push_api.proto.
type pushAPI struct {
	notify *notificationAPI
	cfg    *PushConfig
	mu     sync.Mutex // UnifiedPush registrations, one at a time
}

func registerPushRoutes(mux *http.ServeMux, notify *notificationAPI, cfg *PushConfig) *pushAPI {
	a := &pushAPI{notify: notify, cfg: cfg}
	mux.HandleFunc("GET /v1/push/sender-info", a.person(a.senderInfo))
	mux.HandleFunc("POST /v1/me/push-registrations", a.person(a.register))
	mux.HandleFunc("GET /v1/me/push-registrations", a.person(a.list))
	mux.HandleFunc("DELETE /v1/me/push-registrations/{registration_id}", a.person(a.remove))
	mux.HandleFunc("GET /v1/me/notifications", a.person(a.notifications))
	return a
}

// person lets only people through who signed in directly, and keeps every
// answer out of caches.
func (a *pushAPI) person(next func(http.ResponseWriter, *http.Request, domain.PushOwner)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if id, ok := flowauth.IdentityFromContext(r.Context()); !ok || id.Subject == "" {
			writeProblem(w, http.StatusUnauthorized, "missing authenticated identity")
			return
		}
		id, err := signedInPerson(r.Context())
		if err != nil || id.RestrictedScope != "" {
			writeProblem(w, http.StatusForbidden, "only a person who is signed in directly may do this")
			return
		}
		if standing, err := a.standing(r.Context(), id.Subject); err == nil && standing == personBlocked {
			writeProblem(w, http.StatusForbidden, "this account is disabled or not a person's")
			return
		}
		next(w, r, domain.PushOwner{Issuer: id.Issuer, Subject: id.Subject, Username: id.Username, Project: id.Project, Groups: id.Groups})
	}
}

// personStanding is what Hive's directory says about a person.
type personStanding int

const (
	personActive personStanding = iota
	// personBlocked is disabled, or an agent whatever their token says.
	personBlocked
	// personUnknown is not in a directory that does list people.
	personUnknown
)

func (a *pushAPI) standing(ctx context.Context, subject string) (personStanding, error) {
	dir := a.notify.svc.Principals()
	if dir == nil {
		return personActive, nil
	}
	list, err := dir.ListPrincipals(ctx)
	if errors.Is(err, domain.ErrNotFound) { // a Hive without a directory
		return personActive, nil
	}
	if err != nil {
		return personActive, err
	}
	people := false
	for _, p := range list {
		person := strings.EqualFold(p.Kind, "user")
		if p.Principal == subject {
			if person && p.Enabled {
				return personActive, nil
			}
			return personBlocked, nil
		}
		people = people || person
	}
	if people {
		return personUnknown, nil
	}
	return personActive, nil
}

// eligible implements pushwake.Config.Eligible with the rules of the pull. The
// person isn't there to sign in, so Hive's directory has to know them. While it
// can't be read they are woken: a wake shows nothing, and the pull that follows
// needs a valid sign-in.
func (a *pushAPI) eligible(ctx context.Context, o domain.PushOwner) (pushwake.Pending, error) {
	standing, err := a.standing(ctx, o.Subject)
	if err != nil {
		log.Warn("push: waking without hive's directory", "err", err)
	} else if standing != personActive {
		return nil, nil
	}
	id := flowauth.Identity{
		Issuer: o.Issuer, Subject: o.Subject, Username: o.Username, Project: o.Project, Groups: o.Groups, AuthMethod: workflow.AuthMethodOIDC,
	}
	f := a.notify.newFilter(actionCallerOf(flowauth.ContextWithIdentity(ctx, id), a.notify.svc))
	return func(ctx context.Context, n *domain.Notification) (bool, error) {
		return f.pending(flowauth.ContextWithIdentity(ctx, id), n)
	}, nil
}

// failed answers 500 without the reason.
func (a *pushAPI) failed(w http.ResponseWriter, what string, err error) {
	log.Error(what, "err", err)
	writeProblem(w, http.StatusInternalServerError, what+" failed")
}

// senderInfo is GET /v1/push/sender-info.
func (a *pushAPI) senderInfo(w http.ResponseWriter, r *http.Request, _ domain.PushOwner) {
	key, err := a.notify.store.PushSenderKey(r.Context())
	var x string
	if err == nil {
		x, err = key.PublicX()
	}
	if err != nil {
		a.failed(w, "get push sender info", err)
		return
	}
	info := &flowv1.GetPushSenderInfoResponse{
		SenderPublicKeyJwk: &commonv1.Ed25519PublicJwk{Kty: "OKP", Crv: "Ed25519", X: x},
		SenderKeyId:        key.ID,
	}
	if a.cfg.sender(domain.PushTransportRelay) != nil {
		info.RelayOrigin = &a.cfg.RelayOrigin
	}
	writeProto(w, http.StatusOK, info)
}

// register is POST /v1/me/push-registrations.
func (a *pushAPI) register(w http.ResponseWriter, r *http.Request, owner domain.PushOwner) {
	var in flowv1.RegisterPushEndpointRequest
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPushBody))
	if err == nil {
		err = wire.Unmarshal(body, &in)
	}
	if err != nil {
		// Not err: it could quote a secret from the body.
		writeProblem(w, http.StatusBadRequest, "the body must be a JSON object with either relay or unifiedpush")
		return
	}
	now := time.Now()
	reg, problem := pushRegistrationOf(&in, now)
	if problem != "" {
		writeProblem(w, http.StatusBadRequest, problem)
		return
	}
	reg.Owner = owner
	if a.cfg.sender(reg.Transport) == nil {
		writeProblem(w, http.StatusConflict, string(reg.Transport)+" is turned off on this server")
		return
	}
	ctx := r.Context()
	if standing, err := a.standing(ctx, owner.Subject); err == nil && standing != personActive {
		writeProblem(w, http.StatusForbidden, "hive's directory doesn't know this account")
		return
	}
	if reg.Transport == domain.PushTransportUnifiedPush {
		if err := a.cfg.Endpoints.CheckEndpoint(ctx, reg.Target.Reveal()); err != nil {
			writeProblem(w, http.StatusBadRequest, err.Error())
			return
		}
		// The same endpoint again is the same registration.
		a.mu.Lock()
		defer a.mu.Unlock()
		existing, err := a.notify.store.ListPushRegistrations(ctx, owner, now)
		if err != nil {
			a.failed(w, "list push registrations", err)
			return
		}
		reg.ID = "up_" + uuid.NewString()
		if i := slices.IndexFunc(existing, func(e domain.PushRegistration) bool {
			return e.Transport == reg.Transport && e.Target == reg.Target
		}); i >= 0 {
			reg.ID = existing[i].ID
		}
	}
	saved, err := a.notify.store.SavePushRegistration(ctx, reg, now)
	switch {
	case errors.Is(err, domain.ErrPushStaleGeneration), errors.Is(err, domain.ErrTooManyPushRegistrations):
		writeProblem(w, http.StatusConflict, err.Error())
	case err != nil:
		a.failed(w, "save push registration", err)
	default:
		writeProto(w, http.StatusCreated, wiremap.PushRegistrationToProto(*saved))
	}
}

// pushRegistrationOf checks a request and returns what is wrong with it, without
// its secrets.
func pushRegistrationOf(in *flowv1.RegisterPushEndpointRequest, now time.Time) (reg domain.PushRegistration, problem string) {
	switch t := in.GetTransport().(type) {
	case *flowv1.RegisterPushEndpointRequest_Relay:
		expires := t.Relay.GetExpiresAt()
		reg = domain.PushRegistration{
			Transport: domain.PushTransportRelay, DeviceLabel: t.Relay.GetDeviceLabel(),
			ID: t.Relay.GetRegistrationId(), Generation: t.Relay.GetGeneration(), Target: domain.Secret(t.Relay.GetWakeToken()),
		}
		switch {
		case !pushRegistrationID.MatchString(reg.ID):
			return reg, "registration_id is missing or malformed"
		case reg.Generation == 0:
			return reg, "generation is required"
		case len(reg.Target) > maxPushWakeToken || !pushWakeToken.MatchString(reg.Target.Reveal()):
			return reg, "wake_token is missing or malformed"
		case !expires.IsValid() || !expires.AsTime().After(now):
			return reg, "expires_at must be in the future"
		}
		at := expires.AsTime()
		reg.ExpiresAt = &at
	case *flowv1.RegisterPushEndpointRequest_Unifiedpush:
		reg = domain.PushRegistration{
			Transport: domain.PushTransportUnifiedPush, DeviceLabel: t.Unifiedpush.GetDeviceLabel(), Target: domain.Secret(t.Unifiedpush.GetEndpointUrl()),
		}
	default:
		return reg, "either relay or unifiedpush is required"
	}
	reg.DeviceLabel = strings.TrimSpace(reg.DeviceLabel)
	if utf8.RuneCountInString(reg.DeviceLabel) > maxPushDeviceLabel || strings.ContainsFunc(reg.DeviceLabel, unicode.IsControl) {
		return reg, "device_label is too long or has control characters"
	}
	return reg, ""
}

// list is GET /v1/me/push-registrations.
func (a *pushAPI) list(w http.ResponseWriter, r *http.Request, owner domain.PushOwner) {
	regs, err := a.notify.store.ListPushRegistrations(r.Context(), owner, time.Now())
	if err != nil {
		a.failed(w, "list push registrations", err)
		return
	}
	out := &flowv1.ListPushRegistrationsResponse{}
	for _, reg := range regs {
		out.Registrations = append(out.Registrations, wiremap.PushRegistrationToProto(reg))
	}
	writeProto(w, http.StatusOK, out)
}

// remove is DELETE /v1/me/push-registrations/{registration_id}. Repeating it is
// no error: a device does so until it gets an answer.
func (a *pushAPI) remove(w http.ResponseWriter, r *http.Request, owner domain.PushOwner) {
	if err := a.notify.store.DeletePushRegistration(r.Context(), owner, r.PathValue("registration_id")); err != nil {
		a.failed(w, "delete push registration", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
