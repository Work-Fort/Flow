// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/charmbracelet/log"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/ceremony"
	"github.com/Work-Fort/Flow/internal/domain"
	pyloninfra "github.com/Work-Fort/Flow/internal/infra/pylon"
	"github.com/Work-Fort/Flow/internal/notifications"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/wiremap"
	"github.com/Work-Fort/Flow/internal/workflow"
)

const (
	maxCeremonyBody     = 16 << 10
	defaultCeremonyPage = 50
	maxCeremonyPage     = 200
)

// newCeremonyService wires the ceremonies to Pylon, Hive's directory, the
// notification stream and the gates.
func newCeremonyService(cfg ServerConfig, svc *workflow.Service, principals domain.PrincipalDirectory, hub *notifications.Hub) *ceremony.Service {
	c := ceremony.Config{Store: cfg.Store, Principals: principals, Issuer: cfg.OIDCIssuer, FortID: cfg.FortID,
		Advance: svc.AdvanceCeremonyGate,
		Publish: func(r *domain.CeremonyRequest) {
			hub.Publish(&domain.Notification{Kind: notifications.KindCeremony, Ceremony: r})
		}}
	if cfg.PylonURL != "" {
		pc := cfg.Pylon
		if pc.BaseURL = cfg.PylonURL; pc.ClientCert == "" && pc.Token == "" {
			pc.Token = cfg.ServiceToken
		}
		if origins, err := pyloninfra.NewOrigins(pc); err != nil {
			log.Error("hardware-key ceremonies are off: Pylon can't be addressed", "err", err)
		} else {
			c.Origins = origins
		}
	}
	return ceremony.New(c)
}

// ceremonyCaller names the caller of ctx, with the rights that the policy itself
// gives them.
func ceremonyCaller(ctx context.Context, authz *AuthzService) (ceremony.Caller, flowauth.Identity, bool) {
	id, ok := flowauth.IdentityFromContext(ctx)
	if !ok || id.Subject == "" || id.RestrictedScope != "" {
		return ceremony.Caller{}, id, false
	}
	c := ceremony.Caller{Subject: id.Subject, Username: id.Username, Kind: "service"}
	switch {
	case id.AuthMethod == "oidc":
		c.Issuer = id.Issuer
		if c.Kind = "user"; id.Agent {
			c.Kind = "agent"
		}
	case id.AgentKey:
		c.Kind = "agent"
	default:
		// A certificate, or a key that was not made for an agent.
		c.Service = !id.External
	}
	has := func(capability string) bool {
		return authz.authorizeStrict(ctx, id, capability, policy.ProjectRef{}) == nil
	}
	c.ReadAll = has(policy.CapCeremonyRead)
	c.Deliver = c.Service && has(policy.CapCeremonyDeliver)
	return c, id, true
}

// mayReadCeremony is the rule for stream frames, the same as for reads.
func mayReadCeremony(authz *AuthzService) func(context.Context, *domain.CeremonyRequest) bool {
	return func(ctx context.Context, r *domain.CeremonyRequest) bool {
		c, _, ok := ceremonyCaller(ctx, authz)
		return ok && c.MayRead(r)
	}
}

type ceremonyAPI struct {
	authz *AuthzService
	svc   *ceremony.Service
}

func registerCeremonyRoutes(mux *http.ServeMux, authz *AuthzService, svc *ceremony.Service) {
	a := ceremonyAPI{authz: authz, svc: svc}
	mux.HandleFunc("POST /v1/ceremonies", a.create)
	mux.HandleFunc("GET /v1/ceremonies", a.list)
	mux.HandleFunc("GET /v1/ceremonies/{id}", a.get)
	mux.HandleFunc("POST /v1/ceremonies/{id}/cancel", a.cancel)
	mux.HandleFunc("POST /v1/ceremonies/{id}/claim", a.claim)
	mux.HandleFunc("POST /v1/ceremonies/{id}/receipt", a.receipt)
}

// errCeremonyBody is a body that isn't exactly the documented type. What was
// wrong with it is not kept: it is text that the caller chose.
var errCeremonyBody = fmt.Errorf("%w: the body is not valid", domain.ErrValidation)

// readCeremony decodes a body and refuses keys that its type doesn't have.
func readCeremony(w http.ResponseWriter, r *http.Request, m proto.Message) error {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxCeremonyBody))
	if err != nil || protojson.Unmarshal(body, m) != nil {
		return errCeremonyBody
	}
	return nil
}

func writeCeremony(w http.ResponseWriter, status int, m proto.Message) {
	body, err := wire.Marshal(m)
	if err != nil {
		log.Error("encode ceremony answer", "err", err)
		status, body = http.StatusInternalServerError, []byte(`{"title":"Internal Server Error","status":500}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// writeCeremonyErr answers with a code, or with a Problem that has a title and
// status only.
func writeCeremonyErr(w http.ResponseWriter, err error) {
	var refused *ceremony.Refused
	if errors.As(err, &refused) {
		status := http.StatusConflict
		switch refused.Code {
		case domain.CeremonyErrorUnauthorizedService, domain.CeremonyErrorUnauthorizedOperator:
			status = http.StatusForbidden
		}
		writeCeremony(w, status, &flowv1.CeremonyError{Code: flowv1.CeremonyErrorCode(refused.Code)})
		return
	}
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, errCeremonySignIn):
		status = http.StatusUnauthorized
	case errors.Is(err, ceremony.ErrUnavailable):
		status = http.StatusServiceUnavailable
		log.Warn("a ceremony call can't be decided now", "err", err)
	case errors.Is(err, domain.ErrValidation):
		status = http.StatusBadRequest
	case errors.Is(err, domain.ErrPermissionDenied):
		status = http.StatusForbidden
	case errors.Is(err, domain.ErrNotFound):
		status = http.StatusNotFound
	default:
		log.Error("ceremony call failed", "err", err)
	}
	writeCeremony(w, status, &commonv1.Problem{Title: http.StatusText(status), Status: int32(status)})
}

var errCeremonySignIn = errors.New("missing authenticated identity")

func (a ceremonyAPI) answer(w http.ResponseWriter, status int, r *domain.CeremonyRequest, err error) {
	if err != nil {
		writeCeremonyErr(w, err)
		return
	}
	writeCeremony(w, status, wiremap.CeremonyToProto(r))
}

func (a ceremonyAPI) create(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	c, id, ok := ceremonyCaller(ctx, a.authz)
	if !ok {
		writeCeremonyErr(w, errCeremonySignIn)
		return
	}
	if err := a.authz.authorizeStrict(ctx, id, policy.CapCeremonyRequest, policy.ProjectRef{}); err != nil {
		writeCeremonyErr(w, err)
		return
	}
	var req flowv1.CreateCeremonyRequest
	if err := readCeremony(w, r, &req); err != nil {
		writeCeremonyErr(w, err)
		return
	}
	if item := req.GetLinkedWorkItemId(); item != "" {
		if err := a.authz.authorizeStrict(ctx, id, policy.CapCeremonyLink, a.authz.ResolveWorkItemProject(ctx, item)); err != nil {
			writeCeremonyErr(w, err)
			return
		}
	}
	out, err := a.svc.Create(ctx, c, &req)
	a.answer(w, http.StatusCreated, out, err)
}

func (a ceremonyAPI) get(w http.ResponseWriter, r *http.Request) {
	c, _, ok := ceremonyCaller(r.Context(), a.authz)
	if !ok {
		writeCeremonyErr(w, errCeremonySignIn)
		return
	}
	out, err := a.svc.Get(r.Context(), c, r.PathValue("id"))
	a.answer(w, http.StatusOK, out, err)
}

func (a ceremonyAPI) list(w http.ResponseWriter, r *http.Request) {
	c, _, ok := ceremonyCaller(r.Context(), a.authz)
	if !ok {
		writeCeremonyErr(w, errCeremonySignIn)
		return
	}
	f, err := ceremonyFilter(r)
	if err != nil {
		writeCeremonyErr(w, err)
		return
	}
	size := f.Limit
	f.Limit++ // to see whether there is another page
	list, err := a.svc.List(r.Context(), c, f)
	if err != nil {
		writeCeremonyErr(w, err)
		return
	}
	out := &flowv1.ListCeremoniesResponse{}
	if len(list) > size {
		list = list[:size]
		last := list[size-1]
		out.NextPageToken = base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, "%d.%s", last.CreatedAt.UnixMilli(), last.Binding.RequestID))
	}
	for _, c := range list {
		out.Ceremonies = append(out.Ceremonies, wiremap.CeremonyToProto(c))
	}
	writeCeremony(w, http.StatusOK, out)
}

func ceremonyFilter(r *http.Request) (domain.CeremonyFilter, error) {
	q := r.URL.Query()
	f := domain.CeremonyFilter{Limit: defaultCeremonyPage}
	if s := q.Get("state"); s != "" {
		v := flowv1.CeremonyState_value["CEREMONY_STATE_"+strings.ToUpper(s)]
		if v == 0 || s != strings.ToLower(s) {
			return f, errCeremonyBody
		}
		f.State = domain.CeremonyState(v)
	}
	if s := q.Get("page_size"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			return f, errCeremonyBody
		}
		f.Limit = min(n, maxCeremonyPage)
	}
	if s := q.Get("page_token"); s != "" {
		raw, err := base64.RawURLEncoding.DecodeString(s)
		at, id, ok := strings.Cut(string(raw), ".")
		ms, perr := strconv.ParseInt(at, 10, 64)
		if err != nil || perr != nil || !ok || id == "" {
			return f, errCeremonyBody
		}
		f.BeforeCreated, f.BeforeID = ms, id
	}
	return f, nil
}

func (a ceremonyAPI) cancel(w http.ResponseWriter, r *http.Request) {
	ceremonyCall(a, w, r, a.svc.CheckCancel, &flowv1.CancelCeremonyRequest{}, a.svc.Cancel)
}

func (a ceremonyAPI) claim(w http.ResponseWriter, r *http.Request) {
	ceremonyCall(a, w, r, a.svc.CheckService, &flowv1.ClaimCeremonyRequest{}, a.svc.Claim)
}

func (a ceremonyAPI) receipt(w http.ResponseWriter, r *http.Request) {
	ceremonyCall(a, w, r, a.svc.CheckService, &flowv1.RecordCeremonyReceiptRequest{}, a.svc.Receipt)
}

// ceremonyCall answers a call on one ceremony: the caller's right comes first,
// then the body.
func ceremonyCall[M proto.Message](a ceremonyAPI, w http.ResponseWriter, r *http.Request, check func(context.Context, ceremony.Caller, string) error,
	req M, call func(context.Context, ceremony.Caller, string, M) (*domain.CeremonyRequest, error)) {
	ctx, id := r.Context(), r.PathValue("id")
	c, _, ok := ceremonyCaller(ctx, a.authz)
	if !ok {
		writeCeremonyErr(w, errCeremonySignIn)
		return
	}
	if err := check(ctx, c, id); err != nil {
		writeCeremonyErr(w, err)
		return
	}
	if err := readCeremony(w, r, req); err != nil {
		writeCeremonyErr(w, err)
		return
	}
	out, err := call(ctx, c, id, req)
	a.answer(w, http.StatusOK, out, err)
}
