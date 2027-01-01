// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	sharkfininfra "github.com/Work-Fort/Flow/internal/infra/sharkfin"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/media"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// fakeSharkfin answers the Sharkfin calls of attachments, comments and gate
// cards, and records them.
type fakeSharkfin struct {
	mu       sync.Mutex
	notices  []map[string]any
	resolves []string // "<path> <body>"
	resolved map[string]bool
	// readers are the "<issuer> <subject>" pairs who may read att_sf.
	readers    []string
	checkDown  bool
	checks     []string // "<issuer> <subject>"
	downloaded int
	// refuse answers the paths that end in a key with an error.
	refuse map[string]sharkfinRefusal
}

type sharkfinRefusal struct {
	status int
	body   string
}

func (f *fakeSharkfin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	for suffix, no := range f.refuse {
		if strings.HasSuffix(r.URL.Path, suffix) {
			http.Error(w, no.body, no.status)
			return
		}
	}
	switch {
	case r.URL.Path == "/api/v1/auth/register":
		w.WriteHeader(http.StatusOK)
	case r.URL.Path == "/api/v1/media/config":
		_, _ = w.Write([]byte(`{"enabled":true,"max_upload_bytes":1048576,"max_attachments":10}`))
	case strings.HasSuffix(r.URL.Path, "/ask"):
		_, _ = w.Write([]byte(`{"id":500,"seq":7}`))
	case strings.HasSuffix(r.URL.Path, "/a2ui-resolve"):
		f.resolves = append(f.resolves, r.URL.Path+" "+string(body))
		if f.resolved[r.URL.Path] {
			http.Error(w, "already resolved", http.StatusConflict)
			return
		}
		if f.resolved == nil {
			f.resolved = map[string]bool{}
		}
		f.resolved[r.URL.Path] = true
		_, _ = w.Write([]byte(`{}`))
	case strings.HasSuffix(r.URL.Path, "/messages"):
		var m map[string]any
		_ = json.Unmarshal(body, &m)
		m["path"] = r.URL.Path
		f.notices = append(f.notices, m)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":` + strconv.Itoa(600+len(f.notices)) + `}`))
	case strings.HasPrefix(r.URL.Path, "/api/v1/channels/") && strings.HasSuffix(r.URL.Path, "/attachments"):
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"attachment":{"id":"att_copy"}}`))
	case strings.HasSuffix(r.URL.Path, "/check-access"):
		var in struct{ Issuer, Subject string }
		_ = json.Unmarshal(body, &in)
		who := in.Issuer + " " + in.Subject
		f.checks = append(f.checks, who)
		if f.checkDown {
			http.Error(w, "frame.png is in #hidden", http.StatusServiceUnavailable)
			return
		}
		if r.URL.Path == "/api/v1/attachments/att_sf/check-access" && slices.Contains(f.readers, who) {
			_, _ = w.Write([]byte(`{"allowed":true}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	case r.URL.Path == "/api/v1/attachments/urls":
		f.downloaded++
		_, _ = w.Write([]byte(`{"urls":{"att_sf":{"url":"/media/att_sf?sig=x","url_expires_at":"2030-01-01T00:00:00Z"}}}`))
	case r.URL.Path == "/media/att_sf":
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Content-Disposition", `attachment; filename="frame.png"`)
		_, _ = w.Write([]byte("sharkfin-bytes"))
	default:
		http.NotFound(w, r)
	}
}

type mediaEnv struct {
	base  string
	now   time.Time
	nowMu sync.Mutex
	sf    *fakeSharkfin
	store domain.Store
}

func (e *mediaEnv) clock() time.Time {
	e.nowMu.Lock()
	defer e.nowMu.Unlock()
	return e.now
}

func (e *mediaEnv) advance(d time.Duration) {
	e.nowMu.Lock()
	defer e.nowMu.Unlock()
	e.now = e.now.Add(d)
}

func newMediaEnv(t *testing.T) *mediaEnv {
	t.Helper()
	ctx := context.Background()
	store, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	steps := []domain.Step{
		{ID: "stp_dev", TemplateID: "tpl_m", Key: "dev", Name: "Dev", Type: domain.StepTypeTask, Position: 0},
		{ID: "stp_review", TemplateID: "tpl_m", Key: "review", Name: "Review", Type: domain.StepTypeGate, Position: 1,
			Approval: &domain.ApprovalConfig{Mode: domain.ApprovalModeAny, RequiredApprovers: 1, RejectionStepID: "stp_dev"}},
		{ID: "stp_done", TemplateID: "tpl_m", Key: "done", Name: "Done", Type: domain.StepTypeTask, Position: 2},
	}
	trs := []domain.Transition{
		{ID: "tr_submit", TemplateID: "tpl_m", Key: "submit", FromStepID: "stp_dev", ToStepID: "stp_review"},
		{ID: "tr_ship", TemplateID: "tpl_m", Key: "ship", FromStepID: "stp_review", ToStepID: "stp_done"},
		{ID: "tr_back", TemplateID: "tpl_m", Key: "back", FromStepID: "stp_review", ToStepID: "stp_dev"},
	}
	if err := store.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl_m", Name: "m", Version: 1, Steps: steps, Transitions: trs}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_m", TemplateID: "tpl_m", TemplateVersion: 1, Name: "m",
		IntegrationConfigs: []domain.IntegrationConfig{{ID: "ic_m", InstanceID: "ins_m", AdapterType: workflow.RuntimeAdapterType,
			Config: json.RawMessage(`{"notify_channel":"flow"}`)}}}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_m", InstanceID: "ins_m", Title: "Render", CurrentStepID: "stp_review",
		AssignedAgentID: "flow-dev", Fields: json.RawMessage(`{"requester":"flow-lead"}`)}); err != nil {
		t.Fatal(err)
	}

	e := &mediaEnv{now: time.Unix(1_800_000_000, 0), sf: &fakeSharkfin{}, store: store}
	sfSrv := newTestServer(t, e.sf)
	fs, err := media.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	signer, err := media.NewSigner([]byte("secret"))
	if err != nil {
		t.Fatal(err)
	}
	signer.WithClock(e.clock)
	main, _, _, err := NewServers(ServerConfig{
		Evaluators: evaluators.New(),
		Store:      store, Health: NewHealthService(),
		Sharkfin: sharkfininfra.New(sfSrv, "sfk_test"),
		Media:    workflow.MediaConfig{Store: fs, Signer: signer, MaxUploadBytes: 1 << 20},
	})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = main.Serve(ln) }()
	t.Cleanup(func() { _ = main.Close() })
	e.base = "http://" + ln.Addr().String()
	return e
}

func newTestServer(t *testing.T, h http.Handler) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return "http://" + ln.Addr().String()
}

func (e *mediaEnv) do(t *testing.T, method, path, contentType string, body io.Reader, hdr map[string]string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, e.base+path, body)
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

func (e *mediaEnv) json(t *testing.T, method, path string, in, out any, want int) {
	t.Helper()
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	resp, b := e.do(t, method, path, "application/json", body, nil)
	if resp.StatusCode != want {
		t.Fatalf("%s %s: status %d, want %d: %s", method, path, resp.StatusCode, want, b)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatalf("%s %s: decode %q: %v", method, path, b, err)
		}
	}
}

func TestMediaAPI_AttachmentsAndSignedPlayback(t *testing.T) {
	e := newMediaEnv(t)
	content := []byte("0123456789abcdefghij")

	// Multipart upload.
	var mp bytes.Buffer
	mw := multipart.NewWriter(&mp)
	_ = mw.WriteField("note", "ignored")
	fw, _ := mw.CreateFormFile("file", "cut.mp4")
	_, _ = fw.Write(content)
	_ = mw.Close()
	resp, b := e.do(t, http.MethodPost, "/v1/items/wi_m/attachments", mw.FormDataContentType(), &mp, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("multipart upload: %d %s", resp.StatusCode, b)
	}
	var up attachmentResponse
	_ = json.Unmarshal(b, &up)
	if up.Filename != "cut.mp4" || up.ContentType != "video/mp4" || up.SizeBytes != int64(len(content)) || up.URL == "" || up.DownloadURL == "" || up.URLExpiresAt.IsZero() {
		t.Fatalf("uploaded = %+v", up)
	}

	// Raw upload. Nobody is signed in here, so no Sharkfin attachment is copied.
	resp, b = e.do(t, http.MethodPost, "/v1/items/wi_m/attachments?filename=notes.txt", "text/plain", strings.NewReader("hello"), nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("raw upload: %d %s", resp.StatusCode, b)
	}
	var note attachmentResponse
	_ = json.Unmarshal(b, &note)
	e.json(t, http.MethodPost, "/v1/items/wi_m/attachments", map[string]string{"sharkfin_attachment_id": "att_sf"}, nil, http.StatusForbidden)
	if resp, b = e.do(t, http.MethodPost, "/v1/items/wi_m/attachments", "application/octet-stream", strings.NewReader("x"), nil); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("raw upload without filename: %d %s", resp.StatusCode, b)
	}
	if resp, b = e.do(t, http.MethodPost, "/v1/items/wi_m/attachments?filename=big", "", bytes.NewReader(make([]byte, 2<<20)), nil); resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized upload: %d %s", resp.StatusCode, b)
	}
	if resp, _ = e.do(t, http.MethodPost, "/v1/items/wi_none/attachments?filename=x", "", strings.NewReader("x"), nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("upload to missing item: %d", resp.StatusCode)
	}

	if atts := e.attachments(t); len(atts) != 2 || atts[0].GetId() != up.ID || atts[0].GetUrl() == "" {
		t.Fatalf("list = %v", atts)
	}

	// Signed playback, without Authorization.
	resp, b = e.do(t, http.MethodGet, up.URL, "", nil, nil)
	if resp.StatusCode != http.StatusOK || !bytes.Equal(b, content) || resp.Header.Get("Accept-Ranges") != "bytes" ||
		resp.Header.Get("ETag") != `"`+up.ID+`"` || resp.Header.Get("Content-Type") != "video/mp4" {
		t.Fatalf("play: %d %v %q", resp.StatusCode, resp.Header, b)
	}
	resp, b = e.do(t, http.MethodGet, up.URL, "", nil, map[string]string{"Range": "bytes=10-"})
	if resp.StatusCode != http.StatusPartialContent || string(b) != "abcdefghij" {
		t.Fatalf("seek: %d %q", resp.StatusCode, b)
	}
	resp, b = e.do(t, http.MethodGet, up.URL, "", nil, map[string]string{"Range": "bytes=0-1", "If-Range": `"` + up.ID + `"`})
	if resp.StatusCode != http.StatusPartialContent || string(b) != "01" {
		t.Fatalf("if-range: %d %q", resp.StatusCode, b)
	}
	resp, _ = e.do(t, http.MethodGet, up.URL, "", nil, map[string]string{"If-None-Match": `"` + up.ID + `"`})
	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("if-none-match: %d", resp.StatusCode)
	}
	resp, b = e.do(t, http.MethodHead, up.URL, "", nil, nil)
	if resp.StatusCode != http.StatusOK || len(b) != 0 {
		t.Fatalf("head: %d", resp.StatusCode)
	}
	resp, _ = e.do(t, http.MethodGet, up.DownloadURL, "", nil, nil)
	if cd := resp.Header.Get("Content-Disposition"); resp.StatusCode != http.StatusOK || !strings.HasPrefix(cd, "attachment;") {
		t.Fatalf("download: %d %q", resp.StatusCode, cd)
	}
	u, _ := url.Parse(up.URL)
	q := u.Query()
	q.Set("disposition", "attachment")
	if resp, _ = e.do(t, http.MethodGet, u.Path+"?"+q.Encode(), "", nil, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("added disposition: %d", resp.StatusCode)
	}
	q = u.Query()
	sig := []byte(q.Get("sig"))
	sig[3] ^= 1
	q.Set("sig", string(sig))
	if resp, _ = e.do(t, http.MethodGet, u.Path+"?"+q.Encode(), "", nil, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("tampered: %d", resp.StatusCode)
	}
	if resp, _ = e.do(t, http.MethodGet, "/media/"+note.ID+"?"+u.RawQuery, "", nil, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("signature of another attachment: %d", resp.StatusCode)
	}

	// Expired URLs are refused; fresh ones are minted.
	e.advance(time.Hour)
	if resp, _ = e.do(t, http.MethodGet, up.URL, "", nil, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expired: %d", resp.StatusCode)
	}
	var one signedURL
	e.json(t, http.MethodGet, "/v1/items/wi_m/attachments/"+up.ID+"/url?ttl_seconds=60", nil, &one, http.StatusOK)
	if !one.URLExpiresAt.Equal(e.clock().Add(time.Minute).UTC()) {
		t.Fatalf("minted = %+v", one)
	}
	if resp, b = e.do(t, http.MethodGet, one.URL, "", nil, nil); resp.StatusCode != http.StatusOK || !bytes.Equal(b, content) {
		t.Fatalf("fresh url: %d", resp.StatusCode)
	}
	var many struct {
		URLs map[string]signedURL `json:"urls"`
	}
	e.json(t, http.MethodPost, "/v1/items/wi_m/attachments/urls", map[string]any{"ids": []string{note.ID, "att_unknown"}, "disposition": "attachment"}, &many, http.StatusOK)
	if len(many.URLs) != 1 || !strings.Contains(many.URLs[note.ID].URL, "disposition=attachment") {
		t.Fatalf("minted many = %+v", many)
	}

	// Delete.
	e.json(t, http.MethodDelete, "/v1/items/wi_m/attachments/"+up.ID, nil, nil, http.StatusNoContent)
	if resp, _ = e.do(t, http.MethodGet, one.URL, "", nil, nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("deleted media: %d", resp.StatusCode)
	}
	e.json(t, http.MethodGet, "/v1/items/wi_m/attachments/"+up.ID, nil, nil, http.StatusNotFound)
}

func TestMediaAPI_CommentsAndGateResolution(t *testing.T) {
	e := newMediaEnv(t)
	var att attachmentResponse
	resp, b := e.do(t, http.MethodPost, "/v1/items/wi_m/attachments?filename=shot.png", "image/png", strings.NewReader("png"), nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload: %d %s", resp.StatusCode, b)
	}
	_ = json.Unmarshal(b, &att)

	var c commentResponse
	e.json(t, http.MethodPost, "/v1/items/wi_m/comments", map[string]any{"body": "Looks off @kaz", "attachment_ids": []string{att.ID}}, &c, http.StatusCreated)
	if c.Kind != "comment" || len(c.Attachments) != 1 || c.Attachments[0].URL == "" || c.SharkfinNotice == nil || c.SharkfinNotice.Channel != "flow" || c.SharkfinNotice.MessageID == 0 {
		t.Fatalf("comment = %+v notice = %+v", c, c.SharkfinNotice)
	}
	e.sf.mu.Lock()
	notices := e.sf.notices
	e.sf.mu.Unlock()
	if len(notices) != 1 || notices[0]["path"] != "/api/v1/channels/flow/messages" {
		t.Fatalf("notices = %+v", notices)
	}
	mentions, _ := json.Marshal(notices[0]["mentions"])
	if string(mentions) != `["flow-dev","kaz"]` || !strings.Contains(notices[0]["body"].(string), "wi_m") {
		t.Fatalf("notice = %+v", notices[0])
	}
	var quiet commentResponse
	e.json(t, http.MethodPost, "/v1/items/wi_m/comments", map[string]any{"body": "quiet", "notify_sharkfin": false}, &quiet, http.StatusCreated)
	e.json(t, http.MethodPost, "/v1/items/wi_m/comments", map[string]any{"body": ""}, nil, http.StatusBadRequest)

	var edited commentResponse
	e.json(t, http.MethodPatch, "/v1/items/wi_m/comments/"+c.ID, map[string]any{"body": "Looks fine"}, &edited, http.StatusOK)
	if edited.Body != "Looks fine" || edited.EditedAt == nil {
		t.Fatalf("edited = %+v", edited)
	}
	var deleted commentResponse
	e.json(t, http.MethodDelete, "/v1/items/wi_m/comments/"+quiet.ID, nil, &deleted, http.StatusOK)
	if !deleted.Deleted || deleted.Body != "" {
		t.Fatalf("deleted = %+v", deleted)
	}
	var list []commentResponse
	e.json(t, http.MethodGet, "/v1/items/wi_m/comments", nil, &list, http.StatusOK)
	if len(list) != 2 || list[0].Body != "Looks fine" || !list[1].Deleted || list[1].Body != "" {
		t.Fatalf("comments = %+v", list)
	}
	if n := list[0].SharkfinNotice; n == nil || n.Channel != "flow" || n.MessageID != c.SharkfinNotice.MessageID || n.Error != "" || n.Mentions != nil {
		t.Fatalf("listed notice = %+v, want message %d", n, c.SharkfinNotice.MessageID)
	}
	if edited.SharkfinNotice == nil || list[1].SharkfinNotice != nil {
		t.Fatalf("notices = %+v (edited), %+v (quiet)", edited.SharkfinNotice, list[1].SharkfinNotice)
	}

	// A gate card links the item to its Sharkfin message, and approving in
	// Flow closes the card in Sharkfin.
	e.json(t, http.MethodPost, "/v1/items/wi_m/gate-card", map[string]any{}, nil, http.StatusCreated)
	var item workItemResponse
	e.json(t, http.MethodGet, "/v1/items/wi_m", nil, &item, http.StatusOK)
	if item.Sharkfin == nil || item.Sharkfin.Channel != "flow" || item.Sharkfin.Seq != 7 || item.Sharkfin.URL != "/chat?channel=flow&seq=7" || item.Sharkfin.Source != "gate_card" {
		t.Fatalf("sharkfin link = %+v", item.Sharkfin)
	}
	e.json(t, http.MethodPost, "/v1/items/wi_m/approve", map[string]any{"agent_id": "kaz"}, &item, http.StatusOK)
	if item.CurrentStepID != "stp_done" {
		t.Fatalf("approved item at %s", item.CurrentStepID)
	}
	e.sf.mu.Lock()
	resolves := e.sf.resolves
	e.sf.mu.Unlock()
	if len(resolves) != 1 || !strings.HasPrefix(resolves[0], "/api/v1/channels/flow/messages/7/a2ui-resolve ") ||
		!strings.Contains(resolves[0], `"source":"flow"`) || !strings.Contains(resolves[0], `"silent":true`) ||
		!strings.Contains(resolves[0], `"resolved_by":"kaz"`) || !strings.Contains(resolves[0], `"choices":["A"]`) {
		t.Fatalf("resolves = %v", resolves)
	}
	cards, _ := e.store.ListGateCardsByWorkItem(context.Background(), "wi_m")
	if len(cards) != 1 || cards[0].Status != domain.GateCardResolved {
		t.Fatalf("cards = %+v", cards)
	}
}

// When Sharkfin refuses a gate card or its file, the caller learns where and
// why, without credentials, and no card is kept.
func TestGateCardAPI_SharkfinRefuses(t *testing.T) {
	e := newMediaEnv(t)
	resp, b := e.do(t, http.MethodPost, "/v1/items/wi_m/attachments?filename=shot.png", "image/png", strings.NewReader("png"), nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload: %d %s", resp.StatusCode, b)
	}
	var att attachmentResponse
	_ = json.Unmarshal(b, &att)

	forbidden := sharkfinRefusal{http.StatusForbidden, `{"error":"forbidden by policy for sfk_abcdef123456"}`}
	for _, tt := range []struct {
		name, path string
		refusal    sharkfinRefusal
		want       int
		detail     []string
	}{
		{"upload 403", "/attachments", forbidden, http.StatusBadGateway, []string{"sharkfin upload to flow: HTTP 403: forbidden by policy"}},
		{"ask 403", "/ask", forbidden, http.StatusBadGateway, []string{"sharkfin ask in flow: HTTP 403: forbidden by policy"}},
		{"upload 401", "/attachments", sharkfinRefusal{http.StatusUnauthorized, "no"}, http.StatusBadGateway, []string{"HTTP 401: no"}},
		{"ask 503", "/ask", sharkfinRefusal{http.StatusServiceUnavailable, "down"}, http.StatusBadGateway, []string{"HTTP 503: down"}},
		{"upload 413", "/attachments", sharkfinRefusal{http.StatusRequestEntityTooLarge, "too large"}, http.StatusBadRequest, []string{"sharkfin upload to flow", "HTTP 413: too large"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e.sf.mu.Lock()
			e.sf.refuse = map[string]sharkfinRefusal{tt.path: tt.refusal}
			e.sf.mu.Unlock()
			in, _ := json.Marshal(map[string]any{"item_attachment_ids": []string{att.ID}})
			resp, b := e.do(t, http.MethodPost, "/v1/items/wi_m/gate-card", "application/json", bytes.NewReader(in), nil)
			if resp.StatusCode != tt.want {
				t.Fatalf("status %d, want %d: %s", resp.StatusCode, tt.want, b)
			}
			var problem struct{ Detail string }
			_ = json.Unmarshal(b, &problem)
			for _, want := range tt.detail {
				if !strings.Contains(problem.Detail, want) {
					t.Errorf("detail %q lacks %q", problem.Detail, want)
				}
			}
			if strings.Contains(string(b), "sfk_abcdef123456") {
				t.Errorf("the answer has the key: %s", b)
			}
			if cards, err := e.store.ListGateCardsByWorkItem(context.Background(), "wi_m"); err != nil || len(cards) != 0 {
				t.Errorf("cards = %v, %v, want none", cards, err)
			}
		})
	}
}
