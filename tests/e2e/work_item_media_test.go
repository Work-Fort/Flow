// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

type attachmentVM struct {
	ID                   string    `json:"id"`
	WorkItemID           string    `json:"work_item_id"`
	Filename             string    `json:"filename"`
	ContentType          string    `json:"content_type"`
	SizeBytes            int64     `json:"size_bytes"`
	Source               string    `json:"source"`
	SharkfinAttachmentID string    `json:"sharkfin_attachment_id"`
	CreatedBy            string    `json:"created_by"`
	URL                  string    `json:"url"`
	DownloadURL          string    `json:"download_url"`
	URLExpiresAt         time.Time `json:"url_expires_at"`
}

type commentVM struct {
	ID              string         `json:"id"`
	WorkItemID      string         `json:"work_item_id"`
	AuthorPrincipal string         `json:"author_principal"`
	Body            string         `json:"body"`
	AttachmentIDs   []string       `json:"attachment_ids"`
	Attachments     []attachmentVM `json:"attachments"`
	Kind            string         `json:"kind"`
	EditedAt        *time.Time     `json:"edited_at"`
	Deleted         bool           `json:"deleted"`
	SharkfinNotice  *struct {
		Channel   string   `json:"channel"`
		MessageID int64    `json:"message_id"`
		Mentions  []string `json:"mentions"`
		Error     string   `json:"error"`
	} `json:"sharkfin_notice"`
}

// rawRequest sends a request with an optional bearer token (empty: none).
func rawRequest(t *testing.T, method, rawURL, token, contentType string, body io.Reader, hdr map[string]string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, rawURL, body)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

func TestWorkItemMedia_AttachmentsAndSignedPlayback(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	base := env.Daemon.BaseURL()
	tok := env.Daemon.SignJWT("usr-lead", "show-lead", "Show Lead", "user")
	lead := harness.NewClient(base, tok)
	instID := seedReviewGate(t, lead, "media", nil)
	wi := submitToReview(t, lead, instID, nil)

	if status, raw, err := lead.GetJSON("/v1/items/"+wi+"/attachments", nil); err != nil || status != http.StatusOK || string(raw) != "{}" {
		t.Fatalf("list without attachments: %d %v %s", status, err, raw)
	}

	// Without auth, uploads are refused.
	if resp, _ := rawRequest(t, http.MethodPost, base+"/v1/items/"+wi+"/attachments?filename=x.txt", "", "text/plain", strings.NewReader("x"), nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous upload: %d", resp.StatusCode)
	}

	// Multipart upload of a "video".
	video := bytes.Repeat([]byte("0123456789"), 1000)
	var mp bytes.Buffer
	mw := multipart.NewWriter(&mp)
	fw, _ := mw.CreateFormFile("file", "render.mp4")
	_, _ = fw.Write(video)
	_ = mw.Close()
	resp, body := rawRequest(t, http.MethodPost, base+"/v1/items/"+wi+"/attachments", tok, mw.FormDataContentType(), &mp, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload: %d %s", resp.StatusCode, body)
	}
	var up attachmentVM
	_ = json.Unmarshal(body, &up)
	if up.Filename != "render.mp4" || up.ContentType != "video/mp4" || up.SizeBytes != int64(len(video)) || up.Source != "upload" ||
		up.CreatedBy != "show-lead" || !strings.HasPrefix(up.URL, "/media/"+up.ID+"?") {
		t.Fatalf("uploaded = %+v", up)
	}

	// A copy of a Sharkfin attachment.
	env.Sharkfin.SeedAttachment("att_sf_still", "still.png", "image/png", []byte("png-bytes"))
	env.Sharkfin.AllowAttachment("att_sf_still", env.JWKS.Issuer(), "usr-lead")
	var sf attachmentVM
	if status, raw, err := lead.PostJSON("/v1/items/"+wi+"/attachments", map[string]any{"sharkfin_attachment_id": "att_sf_still"}, &sf); err != nil || status != http.StatusCreated {
		t.Fatalf("sharkfin copy: %d %v %s", status, err, raw)
	}
	if sf.Source != "sharkfin" || sf.SharkfinAttachmentID != "att_sf_still" || sf.Filename != "still.png" || sf.SizeBytes != 9 {
		t.Fatalf("sharkfin copy = %+v", sf)
	}

	// The list is a workfort.flow.v1.ListWorkItemAttachmentsResponse: sizes are strings.
	type row struct {
		ID        string    `json:"id"`
		Filename  string    `json:"filename"`
		SizeBytes string    `json:"size_bytes"`
		CreatedAt time.Time `json:"created_at"`
		URL       string    `json:"url"`
	}
	var list struct {
		Attachments []row `json:"attachments"`
	}
	if status, raw, err := lead.GetJSON("/v1/items/"+wi+"/attachments", &list); err != nil || status != http.StatusOK || len(list.Attachments) != 2 {
		t.Fatalf("list: %d %v %s", status, err, raw)
	}
	if a, b := list.Attachments[0], list.Attachments[1]; a.ID != up.ID || a.Filename != "render.mp4" || a.SizeBytes != "10000" ||
		a.CreatedAt.IsZero() || !strings.HasPrefix(a.URL, "/media/"+up.ID+"?") || b.ID != sf.ID || b.SizeBytes != "9" {
		t.Fatalf("list = %+v", list)
	}

	// Playback needs no Authorization: the signature is the capability.
	resp, body = rawRequest(t, http.MethodGet, base+up.URL, "", "", nil, nil)
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, video) || resp.Header.Get("Accept-Ranges") != "bytes" {
		t.Fatalf("play: %d %v", resp.StatusCode, resp.Header)
	}
	etag := resp.Header.Get("ETag")
	resp, body = rawRequest(t, http.MethodGet, base+up.URL, "", "", nil, map[string]string{"Range": "bytes=5000-5009"})
	if resp.StatusCode != http.StatusPartialContent || string(body) != "0123456789" || resp.Header.Get("Content-Range") != "bytes 5000-5009/10000" {
		t.Fatalf("seek: %d %q %v", resp.StatusCode, body, resp.Header)
	}
	resp, body = rawRequest(t, http.MethodGet, base+up.URL, "", "", nil, map[string]string{"Range": "bytes=0-4", "If-Range": `"stale"`})
	if resp.StatusCode != http.StatusOK || len(body) != len(video) {
		t.Fatalf("stale if-range: %d", resp.StatusCode)
	}
	if resp, _ = rawRequest(t, http.MethodGet, base+up.URL, "", "", nil, map[string]string{"If-None-Match": etag}); resp.StatusCode != http.StatusNotModified {
		t.Fatalf("if-none-match: %d", resp.StatusCode)
	}
	if resp, _ = rawRequest(t, http.MethodHead, base+up.URL, "", "", nil, nil); resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Length") != "10000" {
		t.Fatalf("head: %d %v", resp.StatusCode, resp.Header)
	}
	resp, _ = rawRequest(t, http.MethodGet, base+up.DownloadURL, "", "", nil, nil)
	if cd := resp.Header.Get("Content-Disposition"); resp.StatusCode != http.StatusOK || cd != "attachment; filename=render.mp4" {
		t.Fatalf("download: %d %q", resp.StatusCode, cd)
	}
	u, _ := url.Parse(up.URL)
	q := u.Query()
	sig := []byte(q.Get("sig"))
	sig[0] ^= 1
	q.Set("sig", string(sig))
	if resp, _ = rawRequest(t, http.MethodGet, base+u.Path+"?"+q.Encode(), "", "", nil, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("tampered: %d", resp.StatusCode)
	}

	// A short-lived URL expires.
	var short struct {
		URL          string    `json:"url"`
		URLExpiresAt time.Time `json:"url_expires_at"`
	}
	if status, raw, err := lead.GetJSON("/v1/items/"+wi+"/attachments/"+up.ID+"/url?ttl_seconds=1", &short); err != nil || status != http.StatusOK {
		t.Fatalf("mint: %d %v %s", status, err, raw)
	}
	time.Sleep(time.Until(short.URLExpiresAt) + 1100*time.Millisecond)
	if resp, _ = rawRequest(t, http.MethodGet, base+short.URL, "", "", nil, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expired: %d", resp.StatusCode)
	}
	var minted struct {
		URLs map[string]struct {
			URL string `json:"url"`
		} `json:"urls"`
	}
	if status, raw, err := lead.PostJSON("/v1/items/"+wi+"/attachments/urls", map[string]any{}, &minted); err != nil || status != http.StatusOK || len(minted.URLs) != 2 {
		t.Fatalf("mint all: %d %v %s", status, err, raw)
	}
	if resp, body = rawRequest(t, http.MethodGet, base+minted.URLs[sf.ID].URL, "", "", nil, nil); resp.StatusCode != http.StatusOK || string(body) != "png-bytes" {
		t.Fatalf("refreshed url: %d %q", resp.StatusCode, body)
	}

	if status, raw, err := lead.DeleteJSON("/v1/items/" + wi + "/attachments/" + up.ID); err != nil || status != http.StatusNoContent {
		t.Fatalf("delete: %d %v %s", status, err, raw)
	}
	if resp, _ = rawRequest(t, http.MethodGet, base+minted.URLs[up.ID].URL, "", "", nil, nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("deleted attachment plays: %d", resp.StatusCode)
	}
}

func TestWorkItemMedia_CommentsWakeSharkfin(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	base := env.Daemon.BaseURL()
	leadTok := env.Daemon.SignJWT("usr-lead", "show-lead", "Show Lead", "user")
	lead := harness.NewClient(base, leadTok)
	dev := harness.NewClient(base, env.Daemon.SignJWT("usr-dev", "show-dev", "Show Dev", "user"))
	instID := seedReviewGate(t, lead, "talk", nil)
	wi := submitToReview(t, lead, instID, map[string]any{"requester": "flow-lead"})

	var att attachmentVM
	resp, body := rawRequest(t, http.MethodPost, base+"/v1/items/"+wi+"/attachments?filename=frame.png", leadTok, "image/png", strings.NewReader("png"), nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload: %d %s", resp.StatusCode, body)
	}
	_ = json.Unmarshal(body, &att)

	// REST: the notice wakes the mentioned handles, not the requester.
	var c commentVM
	if status, raw, err := lead.PostJSON("/v1/items/"+wi+"/comments", map[string]any{
		"body": "Audio pops at 0:42 @kaz", "attachment_ids": []string{att.ID},
	}, &c); err != nil || status != http.StatusCreated {
		t.Fatalf("comment: %d %v %s", status, err, raw)
	}
	if c.AuthorPrincipal != "show-lead" || len(c.Attachments) != 1 || c.Attachments[0].URL == "" || c.SharkfinNotice == nil ||
		c.SharkfinNotice.Channel != "show" || c.SharkfinNotice.Error != "" {
		t.Fatalf("comment = %+v", c)
	}
	msgs := env.Sharkfin.Messages()
	last := msgs[len(msgs)-1]
	if last.Channel != "show" || !slices.Equal(last.Mentions, []string{"kaz"}) || !strings.Contains(last.Body, wi) ||
		!strings.Contains(last.Body, "Audio pops") || last.IdempotencyKey == "" {
		t.Fatalf("notice = %+v", last)
	}

	// Only the author edits.
	if status, _, _ := dev.PatchJSON("/v1/items/"+wi+"/comments/"+c.ID, map[string]any{"body": "hijack"}, nil); status != http.StatusForbidden {
		t.Fatalf("edit by another: %d", status)
	}
	var edited commentVM
	if status, raw, err := lead.PatchJSON("/v1/items/"+wi+"/comments/"+c.ID, map[string]any{"body": "Audio fixed"}, &edited); err != nil || status != http.StatusOK || edited.EditedAt == nil {
		t.Fatalf("edit: %d %v %s", status, err, raw)
	}

	// CLI parity.
	dir := t.TempDir()
	cli := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(env.Daemon.Binary(), args...)
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "FLOW_") {
				cmd.Env = append(cmd.Env, kv)
			}
		}
		cmd.Env = append(cmd.Env, "FLOW_URL="+base, "FLOW_TOKEN="+leadTok, "XDG_CONFIG_HOME="+dir, "XDG_STATE_HOME="+dir)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) || err != nil {
			t.Fatalf("flow %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	if out := cli("items", "comment", wi, "From the CLI @show-dev", "--kind", "review"); !strings.Contains(out, "added comment cmt_") || !strings.Contains(out, "notified #show") {
		t.Fatalf("cli comment: %s", out)
	}
	if out := cli("items", "comments", wi); !strings.Contains(out, "Audio fixed") || !strings.Contains(out, "From the CLI") || !strings.Contains(out, "[review]") {
		t.Fatalf("cli comments: %s", out)
	}
	notes := filepath.Join(dir, "notes.txt")
	_ = os.WriteFile(notes, []byte("notes"), 0o600)
	if out := cli("items", "attach", wi, notes); !strings.Contains(out, "attached att_") {
		t.Fatalf("cli attach: %s", out)
	}
	if out := cli("items", "attachments", wi); !strings.Contains(out, "notes.txt") || !strings.Contains(out, "frame.png") {
		t.Fatalf("cli attachments: %s", out)
	}

	if out := cli("items", "attachment", "get", wi, att.ID); !strings.Contains(out, "saved "+att.ID+" to frame.png") {
		t.Fatalf("cli attachment get: %s", out)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "frame.png")); err != nil || string(b) != "png" {
		t.Fatalf("downloaded %q, %v", b, err)
	}
	if out := cli("items", "attachment", "get", wi, att.ID, "-o", "-"); out != "png" {
		t.Fatalf("cli attachment get -o -: %q", out)
	}

	// MCP parity.
	mcp := harness.NewMCPClient(base+"/mcp", leadTok)
	if err := mcp.Initialize(); err != nil {
		t.Fatal(err)
	}
	rawAtt, err := mcp.Call("get_work_item_attachment", map[string]any{"id": wi, "attachment_id": att.ID})
	if err != nil {
		t.Fatal(err)
	}
	var ma attachmentVM
	if err := json.Unmarshal([]byte(rawAtt), &ma); err != nil || ma.ID != att.ID || ma.URLExpiresAt.IsZero() {
		t.Fatalf("mcp attachment = %s (%v)", rawAtt, err)
	}
	if resp, body := rawRequest(t, http.MethodGet, base+ma.DownloadURL, "", "", nil, nil); resp.StatusCode != http.StatusOK || string(body) != "png" {
		t.Fatalf("mcp download_url: %d %q", resp.StatusCode, body)
	}
	otherItem := submitToReview(t, lead, instID, nil)
	if out, err := mcp.Call("get_work_item_attachment", map[string]any{"id": otherItem, "attachment_id": att.ID}); err == nil {
		t.Fatalf("mcp returns another item's attachment: %s", out)
	}
	raw, err := mcp.Call("comment_work_item", map[string]any{"id": wi, "body": "From MCP", "notify_sharkfin": false})
	if err != nil {
		t.Fatal(err)
	}
	var mc commentVM
	if err := json.Unmarshal([]byte(raw), &mc); err != nil || mc.Body != "From MCP" || mc.SharkfinNotice != nil {
		t.Fatalf("mcp comment = %s (%v)", raw, err)
	}
	if raw, err = mcp.Call("list_work_item_comments", map[string]any{"id": wi}); err != nil {
		t.Fatal(err)
	}
	var all []commentVM
	if err := json.Unmarshal([]byte(raw), &all); err != nil || len(all) != 3 || all[2].Body != "From MCP" {
		t.Fatalf("mcp list = %s (%v)", raw, err)
	}

	// Delete keeps the comment's place without body.
	var del commentVM
	if status, raw, err := lead.Do(http.MethodDelete, "/v1/items/"+wi+"/comments/"+c.ID, nil, &del); err != nil || status != http.StatusOK || !del.Deleted {
		t.Fatalf("delete: %d %v %s", status, err, raw)
	}
	var after []commentVM
	if status, raw, err := lead.GetJSON("/v1/items/"+wi+"/comments", &after); err != nil || status != http.StatusOK || !after[0].Deleted || after[0].Body != "" {
		t.Fatalf("after delete: %d %v %s", status, err, raw)
	}
}

func TestGateCards_ResolvedFromFlow(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	base := env.Daemon.BaseURL()
	lead := harness.NewClient(base, env.Daemon.SignJWT("usr-lead", "show-lead", "Show Lead", "user"))
	kaz := harness.NewClient(base, env.Daemon.SignJWT("usr-kaz", "kaz", "Kaz", "user"))
	sf := harness.NewClient(base, env.Daemon.SignJWT("svc-sharkfin", "sharkfin", "Sharkfin", "service"))
	instID := seedReviewGate(t, lead, "resolve", nil)
	wi := submitToReview(t, lead, instID, nil)

	var card gateCardVM
	if status, body, err := lead.PostJSON("/v1/items/"+wi+"/gate-card", map[string]any{
		"options": []map[string]any{
			{"label": "Publish", "action": "approve", "transition_id": "publish"},
			{"label": "Schedule", "action": "approve", "transition_id": "schedule"},
			{"label": "Rework", "action": "reject"},
		},
	}, &card); err != nil || status != http.StatusCreated {
		t.Fatalf("gate card: %d %v %s", status, err, body)
	}

	// The item links to the card's Sharkfin message.
	var item struct {
		CurrentStepID string `json:"current_step_id"`
		Sharkfin      *struct {
			Channel string `json:"channel"`
			Seq     int64  `json:"seq"`
			URL     string `json:"url"`
		} `json:"sharkfin"`
	}
	if status, body, err := lead.GetJSON("/v1/items/"+wi, &item); err != nil || status != http.StatusOK || item.Sharkfin == nil ||
		item.Sharkfin.Channel != "show" || item.Sharkfin.Seq != card.QuestionSeq || !strings.HasPrefix(item.Sharkfin.URL, "/chat?channel=show&seq=") {
		t.Fatalf("item = %+v (%d %v %s)", item, status, err, body)
	}

	// Kaz approves in Flow: the card is closed in Sharkfin, silently, as
	// Flow's own resolution.
	if status, body, err := kaz.PostJSON("/v1/items/"+wi+"/approve", map[string]any{"transition_id": "schedule"}, nil); err != nil || status != http.StatusOK {
		t.Fatalf("approve: %d %v %s", status, err, body)
	}
	res := env.Sharkfin.Resolutions()
	if len(res) != 1 || res[0].Channel != "show" || res[0].Seq == "" || res[0].Source != "flow" || !res[0].Silent ||
		res[0].ResolvedBy != "kaz" || !slices.Equal(res[0].Choices, []string{"B"}) || !strings.Contains(res[0].Summary, "Approved in Flow") {
		t.Fatalf("resolutions = %+v", res)
	}
	cards := gateCards(t, lead, wi)
	if len(cards) != 1 || cards[0].Status != "resolved" || cards[0].ResolvedBy != "kaz" {
		t.Fatalf("cards = %+v", cards)
	}

	// Sharkfin's echo of Flow's own resolution is ignored, even naming an
	// option.
	if status, body, err := sf.PostJSON("/v1/webhooks/sharkfin", map[string]any{
		"event": "a2ui.responded", "channel_name": "show", "question_message_id": card.QuestionMessageID, "reply_message_id": 9999,
		"responder": "kaz", "responder_type": "user", "selected_ids": []string{"C"}, "source": "flow",
	}, nil); err != nil || status != http.StatusNoContent {
		t.Fatalf("echo: %d %v %s", status, err, body)
	}
	if step := itemStep(t, lead, wi); step != "stp_scheduled" {
		t.Fatalf("echo moved the item to %s", step)
	}

	// Rejected in Flow: closed too.
	wi2 := submitToReview(t, lead, instID, nil)
	if status, body, err := lead.PostJSON("/v1/items/"+wi2+"/gate-card", map[string]any{}, nil); err != nil || status != http.StatusCreated {
		t.Fatalf("gate card 2: %d %v %s", status, err, body)
	}
	if status, body, err := kaz.PostJSON("/v1/items/"+wi2+"/reject", map[string]any{"comment": "redo"}, nil); err != nil || status != http.StatusOK {
		t.Fatalf("reject: %d %v %s", status, err, body)
	}
	res = env.Sharkfin.Resolutions()
	if len(res) != 2 || res[1].Source != "flow" || !strings.HasPrefix(res[1].Summary, "Rejected in Flow") {
		t.Fatalf("resolutions = %+v", res)
	}
	if cards := gateCards(t, lead, wi2); cards[0].Status != "resolved" {
		t.Fatalf("cards = %+v", cards)
	}
}
