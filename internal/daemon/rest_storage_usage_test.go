// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/workflow"
)

const storageTestPolicy = `{"flow": [
	{"project": "*", "principals": ["admin"], "capabilities": ["*"]},
	{"project": "*", "principals": ["billing"], "capabilities": ["policy:operate"]},
	{"project": "*", "principals": ["reader", "reader2"], "capabilities": ["work_item:read"]},
	{"project": "*", "principals": ["cleaner"], "capabilities": ["work_item:read", "work_item:transition"]},
	{"project": "*", "principals": ["auditor"], "capabilities": ["work_item:read", "policy:super_admin"]},
	{"project": "alpha", "principals": ["member"], "capabilities": ["work_item:read"]},
	{"project": "alpha", "principals": ["maintainer"], "capabilities": ["work_item:read", "work_item:transition"]},
	{"project": "alpha", "principals": ["operator"], "capabilities": ["work_item:read", "work_item:transition"]},
	{"project": "*", "principals": ["operator"], "capabilities": ["policy:operate"]},
	{"project": "alpha", "instances": ["ins_a2"], "principals": ["tester"], "capabilities": ["work_item:read"]},
	{"project": "*", "principals": ["guest"], "capabilities": ["project:read", "instance:read"]},
]}`

// storageEnv has project alpha with ins_a1 and ins_a2, project beta with ins_b,
// and ins_none without a project. Each has one item, "wi_" + instance.
type storageEnv struct {
	*testing.T
	store domain.Store
	mux   *http.ServeMux
	h     *storageUsage
}

func newStorageEnv(t *testing.T, store domain.Store, authz *AuthzService) *storageEnv {
	t.Helper()
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(workflow.SeedBuiltinTemplates(ctx, store))
	must(store.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc_sdlc", Name: "sdlc"}))
	for _, p := range []string{"alpha", "beta"} {
		must(store.CreateProject(ctx, &domain.Project{ID: "prj_" + p, Name: p, ChannelName: "#" + p, VocabularyID: "voc_sdlc"}))
	}
	for _, in := range [][2]string{{"ins_a1", "prj_alpha"}, {"ins_a2", "prj_alpha"}, {"ins_b", "prj_beta"}, {"ins_none", ""}} {
		must(store.CreateInstance(ctx, &domain.WorkflowInstance{ID: in[0], TemplateID: workflow.BuiltinDualForgeSDLCTemplateID,
			TemplateVersion: 1, TeamID: "t", Name: "name of " + in[0], ProjectID: in[1]}))
		must(store.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_" + in[0], InstanceID: in[0], Title: "x", CurrentStepID: "stp_df_in_progress"}))
	}
	h := &storageUsage{store: store, authz: authz, key: []byte("key"), now: time.Now}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/storage/usage", h.get)
	return &storageEnv{T: t, store: store, mux: mux, h: h}
}

// attach refers to the object key from the item of instance.
func (e *storageEnv) attach(id, instance, key, source string, size int64) {
	e.Helper()
	if err := e.store.CreateWorkItemAttachment(context.Background(), &domain.WorkItemAttachment{ID: id, WorkItemID: "wi_" + instance,
		Filename: id, StorageKey: key, Source: source, SizeBytes: size, SHA256: strings.Repeat("a", 64)}); err != nil {
		e.Fatal(err)
	}
}

func (e *storageEnv) seed() {
	e.Helper()
	e.attach("a1", "ins_a1", "a1", domain.AttachmentSourceUpload, 60)
	e.attach("a2", "ins_a2", "a2", domain.AttachmentSourceSharkfin, 30)
	e.attach("b", "ins_b", "b", domain.AttachmentSourceUpload, 500)
	e.attach("none", "ins_none", "none", domain.AttachmentSourceUpload, 7)
	e.attach("nexus", "ins_a1", "nexus", domain.AttachmentSourceNexus, 40)
}

func (e *storageEnv) request(who, query string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/v1/storage/usage?"+query, nil)
	if who != "" {
		req = req.WithContext(flowauth.ContextWithIdentity(req.Context(), flowauth.Identity{Subject: who, Username: who}))
	}
	rr := httptest.NewRecorder()
	e.mux.ServeHTTP(rr, req)
	return rr
}

// get returns the answer and checks it against the rules of storage_usage.proto.
func (e *storageEnv) get(who, query string) *commonv1.StorageUsage {
	e.Helper()
	rr := e.request(who, query)
	if rr.Code != http.StatusOK || rr.Header().Get("Cache-Control") != "private, no-store" || rr.Header().Get("Content-Type") != "application/json" {
		e.Fatalf("%s ?%s: %d %v %s", who, query, rr.Code, rr.Header(), rr.Body)
	}
	u := &commonv1.StorageUsage{}
	if err := wire.Unmarshal(rr.Body.Bytes(), u); err != nil {
		e.Fatalf("%s: %v", rr.Body, err)
	}
	if want, err := wire.Marshal(u); err != nil || string(want) != rr.Body.String() {
		e.Fatalf("got  %s\nwant %s (%v)", rr.Body, want, err)
	}
	totals := u.GetFortTotals()
	if u.GetService() != "flow" || !u.GetAsOf().IsValid() || (totals == nil) != u.GetFortTotalsWithheld() ||
		(!u.GetIncomplete() && (u.GetIncompleteReason() != 0 || u.VisibleLiveBytes == nil || totals != nil && totals.LiveBytes == nil)) ||
		totals.GetEstimatedReclaimableBytes() > totals.GetLiveBytes() {
		e.Fatalf("invalid answer: %s", rr.Body)
	}
	if totals != nil && (totals.PendingGcBytes != nil || totals.LockedBackupBytes != nil) {
		e.Fatalf("counts that Flow doesn't know: %s", rr.Body)
	}
	for _, b := range u.GetBuckets() {
		if b.GetKind() == "" || b.GetId() == "" || (b.LiveBytes == nil && !u.GetIncomplete()) || b.GetEstimatedReclaimableBytes() > b.GetLiveBytes() {
			e.Fatalf("invalid bucket: %s", rr.Body)
		}
	}
	return u
}

// itoa shows a count, "?" when it is absent.
func itoa(n *int64) string {
	if n == nil {
		return "?"
	}
	return strconv.FormatInt(*n, 10)
}

func rows(u *commonv1.StorageUsage) string {
	var out []string
	for _, b := range u.GetBuckets() {
		out = append(out, b.GetId()+"="+itoa(b.LiveBytes)+"/"+itoa(b.EstimatedReclaimableBytes))
	}
	return strings.Join(out, " ")
}

func totals(u *commonv1.StorageUsage) string {
	if u.GetFortTotals() == nil {
		return "withheld"
	}
	return itoa(u.FortTotals.LiveBytes) + "/" + itoa(u.FortTotals.EstimatedReclaimableBytes)
}

func TestStorageUsage(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		e := newStorageEnv(t, store, NewAuthzService(store, mustPolicy(t, storageTestPolicy)))

		u := e.get("admin", "")
		if totals(u) != "0/0" || itoa(u.VisibleLiveBytes) != "0" || rows(u) != "" {
			t.Errorf("nothing stored: %v", u)
		}
		e.seed()
		for _, c := range []struct{ who, totals, visible, rows string }{
			{"admin", "637/637", "637", "ins_b=500/500 prj_beta=500/500 prj_alpha=130/130 ins_a1=100/100 ins_a2=30/30 ins_none=7/7"},
			{"billing", "637/637", "637", "ins_b=500/500 prj_beta=500/500 prj_alpha=130/130 ins_a1=100/100 ins_a2=30/30 ins_none=7/7"},
			{"auditor", "637/637", "637", "ins_b=500/500 prj_beta=500/500 prj_alpha=130/130 ins_a1=100/100 ins_a2=30/30 ins_none=7/7"},
			{"reader", "withheld", "637", "ins_b=500/? prj_beta=500/? prj_alpha=130/? ins_a1=100/? ins_a2=30/? ins_none=7/?"},
			{"cleaner", "withheld", "637", "ins_b=500/? prj_beta=500/? prj_alpha=130/? ins_a1=100/? ins_a2=30/? ins_none=7/?"},
			{"member", "withheld", "130", "prj_alpha=130/? ins_a1=100/? ins_a2=30/?"},
			{"tester", "withheld", "30", "ins_a2=30/?"},
			{"guest", "withheld", "0", ""},
		} {
			u := e.get(c.who, "")
			if u.GetIncomplete() || totals(u) != c.totals || itoa(u.VisibleLiveBytes) != c.visible || rows(u) != c.rows {
				t.Errorf("%s: totals %s, visible %s, rows %s", c.who, totals(u), itoa(u.VisibleLiveBytes), rows(u))
			}
		}
		if b := e.get("member", "").GetBuckets()[0]; b.GetKind() != "project" || b.GetName() != "alpha" {
			t.Errorf("bucket = %v", b)
		}

		// bucket_kind selects only buckets.
		for kind, want := range map[string]string{
			"project": "prj_beta=500/500 prj_alpha=130/130", "instance": "ins_b=500/500 ins_a1=100/100 ins_a2=30/30 ins_none=7/7", "channel": "",
		} {
			if u := e.get("admin", "bucket_kind="+kind); totals(u) != "637/637" || itoa(u.VisibleLiveBytes) != "637" || rows(u) != want {
				t.Errorf("%s: %s", kind, rows(u))
			}
		}
	})
}

// A size that Flow doesn't know is never 0, and only those who may read of it
// learn that there is one.
func TestStorageUsageIncomplete(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		e := newStorageEnv(t, store, NewAuthzService(store, mustPolicy(t, storageTestPolicy)))
		e.seed()
		member := e.get("member", "")
		e.attach("b?", "ins_b", "b?", domain.AttachmentSourceUpload, 0)
		e.attach("none?", "ins_none", "none?", domain.AttachmentSourceUpload, -1)
		if err := store.DeleteWorkItemAttachment(context.Background(), "none"); err != nil {
			t.Fatal(err)
		}
		u := e.get("admin", "")
		if !u.GetIncomplete() || u.GetIncompleteReason() != commonv1.StorageIncompleteReason_STORAGE_INCOMPLETE_REASON_NOT_MEASURED ||
			totals(u) != "630/630" || rows(u) != "ins_b=500/500 prj_beta=500/500 prj_alpha=130/130 ins_a1=100/100 ins_a2=30/30 ins_none=?/?" {
			t.Errorf("admin: %v", u)
		}
		if u := e.get("billing", ""); !u.GetIncomplete() {
			t.Errorf("totals with an unknown size: %v", u)
		}
		got := e.get("member", "")
		if got.AsOf, member.AsOf = nil, nil; got.String() != member.String() {
			t.Errorf("a hidden unknown size shows: %v, before %v", got, member)
		}
		// An unknown size sorts last, also across pages.
		last := e.get("admin", "page_size=5")
		if u := e.get("admin", "page_token="+url.QueryEscape(last.GetNextPageToken())); rows(u) != "ins_none=?/?" || u.GetNextPageToken() != "" {
			t.Errorf("last page: %v", u)
		}
	})
}

// A sum that an int64 can't hold is left out, not wrapped, and those who can't
// read all of it don't learn of it.
func TestStorageUsageOverflow(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		e := newStorageEnv(t, store, NewAuthzService(store, mustPolicy(t, storageTestPolicy)))
		e.attach("max", "ins_a1", "max", domain.AttachmentSourceUpload, math.MaxInt64)
		const most = "9223372036854775807"
		if u := e.get("admin", ""); u.GetIncomplete() || totals(u) != most+"/"+most {
			t.Errorf("largest sum: %v", u)
		}
		e.attach("one", "ins_a2", "one", domain.AttachmentSourceUpload, 1)
		u := e.get("admin", "")
		if !u.GetIncomplete() || u.GetIncompleteReason() != commonv1.StorageIncompleteReason_STORAGE_INCOMPLETE_REASON_NOT_MEASURED ||
			totals(u) != "?/?" || u.VisibleLiveBytes != nil || rows(u) != "ins_a1="+most+"/"+most+" ins_a2=1/1 prj_alpha=?/?" {
			t.Errorf("admin: %v", u)
		}
		if u := e.get("member", ""); !u.GetIncomplete() || u.VisibleLiveBytes != nil || rows(u) != "ins_a1="+most+"/? ins_a2=1/? prj_alpha=?/?" {
			t.Errorf("member: %v", u)
		}
		if u := e.get("tester", ""); u.GetIncomplete() || rows(u) != "ins_a2=1/?" {
			t.Errorf("tester: %v", u)
		}
	})
}

// Audit archives aren't measured, so the totals lack them. Whoever can't read
// the totals gets the same answer as without archives.
func TestStorageUsageAuditArchive(t *testing.T) {
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	authz := NewAuthzService(store, mustPolicy(t, storageTestPolicy))
	e := newStorageEnv(t, store, authz)
	e.seed()
	e.mux = http.NewServeMux()
	registerStorageUsageRoutes(e.mux, store, authz, nil, true)
	for _, who := range []string{"admin", "billing", "auditor"} {
		u := e.get(who, "")
		if !u.GetIncomplete() || u.GetIncompleteReason() != commonv1.StorageIncompleteReason_STORAGE_INCOMPLETE_REASON_NOT_MEASURED || totals(u) != "637/637" {
			t.Errorf("%s: %v", who, u)
		}
	}
	for _, who := range []string{"reader", "member", "guest"} {
		if u := e.get(who, ""); u.GetIncomplete() || totals(u) != "withheld" {
			t.Errorf("%s: %v", who, u)
		}
	}
}

// Only a caller with rights over all of Flow learns that a hidden project
// refers to the same object. Everyone else gets the same answer either way.
func TestStorageUsageHiddenReference(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		e := newStorageEnv(t, store, NewAuthzService(store, mustPolicy(t, storageTestPolicy)))
		e.seed()
		answers := func() map[string]string {
			out := map[string]string{}
			for _, who := range []string{"member", "maintainer", "tester", "guest", "operator"} {
				u := e.get(who, "")
				u.AsOf = nil
				b, err := wire.Marshal(u)
				if err != nil {
					t.Fatal(err)
				}
				out[who] = string(b)
			}
			return out
		}
		before := answers()
		if u := e.get("operator", ""); rows(u) != "ins_b=500/500 prj_beta=500/500 prj_alpha=130/130 ins_a1=100/100 ins_a2=30/30 ins_none=7/7" {
			t.Errorf("operator before: %s", rows(u))
		}
		e.attach("shared", "ins_b", "a1", domain.AttachmentSourceUpload, 60)
		after := answers()
		for _, who := range []string{"member", "maintainer", "tester", "guest"} {
			if before[who] != after[who] || strings.Contains(after[who], "reclaimable") {
				t.Errorf("%s\nwithout the hidden reference %s\nwith it                      %s", who, before[who], after[who])
			}
		}
		// The object counts once in the totals and isn't freed by one project.
		if u := e.get("operator", ""); totals(u) != "637/637" || itoa(u.VisibleLiveBytes) != "637" || rows(u) != "ins_b=560/500 prj_beta=560/500 prj_alpha=130/70 ins_a1=100/40 ins_a2=30/30 ins_none=7/7" {
			t.Errorf("operator after: %s %s", totals(u), rows(u))
		}
		if u := e.get("admin", ""); itoa(u.VisibleLiveBytes) != "637" {
			t.Errorf("shared object in the sum of the visible: %v", u)
		}
	})
}

func TestStorageUsagePages(t *testing.T) {
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	e := newStorageEnv(t, store, NewAuthzService(store, mustPolicy(t, storageTestPolicy)))
	e.seed()
	now := time.Now()
	e.h.now = func() time.Time { return now }

	var got []string
	first, token := "", ""
	for page := 0; ; page++ {
		u := e.get("reader", "page_size=2&page_token="+url.QueryEscape(token))
		if itoa(u.VisibleLiveBytes) != "637" || len(u.GetBuckets()) > 2 || page > 3 {
			t.Fatalf("page %d: %v", page, u)
		}
		got = append(got, strings.Fields(rows(u))...)
		if token = u.GetNextPageToken(); token == "" {
			break
		}
		if first == "" {
			first = token
		}
	}
	if all := strings.Fields(rows(e.get("reader", ""))); !slices.Equal(got, all) || len(all) != 6 {
		t.Errorf("pages = %v, want %v", got, all)
	}

	refused := func(who, query string) {
		t.Helper()
		if rr := e.request(who, query); rr.Code != http.StatusBadRequest || rr.Header().Get("Cache-Control") != "private, no-store" {
			t.Errorf("%s ?%s: %d %s", who, query, rr.Code, rr.Body)
		}
	}
	q := "page_token=" + url.QueryEscape(first)
	refused("reader2", q) // the same rights, another caller
	refused("reader", q+"&bucket_kind=project")
	body, sig, _ := strings.Cut(first, ".")
	for _, bad := range []string{"x", ".", body, body + ".", "." + sig, "A" + body[1:] + "." + sig, body + ".AAAA", first + "."} {
		refused("reader", "page_token="+url.QueryEscape(bad))
	}
	for _, bad := range []string{"-1", "x", "99999999999"} {
		refused("reader", "page_size="+bad)
	}
	e.get("reader", "page_size=1000")
	e.get("reader", q)
	now = now.Add(storagePageTTL)
	refused("reader", q)
}

type brokenStorage struct{ domain.Store }

func (brokenStorage) ListStoredAttachments(context.Context) ([]domain.StoredAttachment, error) {
	return nil, errors.New("disk on fire")
}

func TestStorageUsageAccess(t *testing.T) {
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	pol := mustPolicy(t, storageTestPolicy)
	e := newStorageEnv(t, store, NewAuthzService(store, pol))
	if rr := e.request("", ""); rr.Code != http.StatusForbidden {
		t.Errorf("no identity: %d %s", rr.Code, rr.Body)
	}
	// An error is an error, never zeros, and doesn't say what went wrong.
	e.h.store = brokenStorage{store}
	if rr := e.request("admin", ""); rr.Code != http.StatusInternalServerError || strings.Contains(rr.Body.String(), "fire") {
		t.Errorf("broken store: %d %s", rr.Code, rr.Body)
	}

	// The whole server has the route, behind the sign-in.
	srv, _ := NewServer(ServerConfig{Evaluators: evaluators.New(), Store: store, Policy: pol, Health: NewHealthService()})
	rr := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/v1/storage/usage", nil))
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("not signed in: %d %s", rr.Code, rr.Body)
	}
	plain, id, hash, err := flowauth.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateAPIKey(context.Background(), &domain.APIKey{ID: id, Name: "k", Principal: "member", KeyHash: hash}); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/v1/storage/usage", nil)
	req.Header.Set("Authorization", "Bearer "+plain)
	rr = httptest.NewRecorder()
	srv.Handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"fort_totals_withheld":true`) {
		t.Errorf("signed in: %d %s", rr.Code, rr.Body)
	}
}
