// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/charmbracelet/log"
	"github.com/danielgtaylor/huma/v2"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/media"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/wiremap"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// uploadTimeout bounds reading one attachment upload, past the server's
// short request read timeout.
const uploadTimeout = 30 * time.Minute

// mediaStreamTimeout bounds writing one /media answer, past the server's
// write timeout, so that long videos can be streamed.
const mediaStreamTimeout = 2 * time.Hour

// --- attachment types ---

type attachmentResponse struct {
	ID                   string    `json:"id"`
	WorkItemID           string    `json:"work_item_id"`
	Filename             string    `json:"filename"`
	ContentType          string    `json:"content_type"`
	SizeBytes            int64     `json:"size_bytes"`
	Source               string    `json:"source" doc:"upload, sharkfin or nexus"`
	SharkfinAttachmentID string    `json:"sharkfin_attachment_id,omitempty"`
	CreatedBy            string    `json:"created_by,omitempty"`
	CreatedAt            time.Time `json:"created_at"`
	URL                  string    `json:"url,omitempty" doc:"Signed inline playback URL (relative to Flow's base URL); needs no Authorization"`
	DownloadURL          string    `json:"download_url,omitempty" doc:"Signed download URL (Content-Disposition: attachment)"`
	URLExpiresAt         time.Time `json:"url_expires_at,omitzero"`
}

func attachmentToResponse(svc *workflow.Service, a *domain.WorkItemAttachment, ttl time.Duration) attachmentResponse {
	r := attachmentResponse{
		ID: a.ID, WorkItemID: a.WorkItemID, Filename: a.Filename, ContentType: a.ContentType, SizeBytes: a.SizeBytes,
		Source: a.Source, SharkfinAttachmentID: a.SharkfinAttachmentID, CreatedBy: a.CreatedBy, CreatedAt: a.CreatedAt,
	}
	r.URL, r.URLExpiresAt = svc.AttachmentURL(a, ttl, "")
	r.DownloadURL, _ = svc.AttachmentURL(a, ttl, media.DispositionAttachment)
	return r
}

type AttachmentOutput struct {
	Body attachmentResponse
}

// attachmentListOutput is a flowv1.ListWorkItemAttachmentsResponse as ProtoJSON.
type attachmentListOutput struct {
	ContentType string `header:"Content-Type"`
	Body        []byte
}

// attachmentListBody documents the answer, workfort.flow.v1.ListWorkItemAttachmentsResponse,
// in the OpenAPI document (a test checks its fields against the Proto message).
// The answer itself is written from the Proto type.
type attachmentListBody struct {
	Attachments []attachmentListEntry `json:"attachments,omitempty" nullable:"false" doc:"Oldest first; left out when the item has none"`
}

// attachmentListEntry documents workfort.flow.v1.WorkItemAttachment.
type attachmentListEntry struct {
	ID                   string    `json:"id"`
	WorkItemID           string    `json:"work_item_id"`
	Filename             string    `json:"filename"`
	ContentType          string    `json:"content_type,omitempty"`
	SizeBytes            string    `json:"size_bytes,omitempty" doc:"Size in bytes, a decimal number as a string; left out for an empty file"`
	Source               string    `json:"source" doc:"upload, sharkfin or nexus"`
	SharkfinAttachmentID string    `json:"sharkfin_attachment_id,omitempty"`
	CreatedBy            string    `json:"created_by,omitempty"`
	CreatedAt            time.Time `json:"created_at"`
	URL                  string    `json:"url,omitempty" doc:"Signed inline playback URL (relative to Flow's base URL); needs no Authorization"`
	DownloadURL          string    `json:"download_url,omitempty" doc:"Signed download URL (Content-Disposition: attachment)"`
	URLExpiresAt         time.Time `json:"url_expires_at,omitzero"`
}

func attachmentToProto(svc *workflow.Service, a *domain.WorkItemAttachment) *flowv1.WorkItemAttachment {
	var u wiremap.AttachmentURLs
	u.Inline, u.ExpiresAt = svc.AttachmentURL(a, 0, "")
	u.Download, _ = svc.AttachmentURL(a, 0, media.DispositionAttachment)
	return wiremap.WorkItemAttachmentToProto(a, u)
}

type AttachmentPathInput struct {
	ID           string `path:"id" doc:"Work item ID"`
	AttachmentID string `path:"att_id" doc:"Attachment ID"`
}

type AttachmentURLInput struct {
	ID           string `path:"id" doc:"Work item ID"`
	AttachmentID string `path:"att_id" doc:"Attachment ID"`
	Disposition  string `query:"disposition" enum:"inline,attachment," doc:"attachment for a download URL"`
	TTLSeconds   int    `query:"ttl_seconds" minimum:"0" doc:"URL lifetime (default the daemon's, at most 86400)"`
}

type signedURL struct {
	URL          string    `json:"url"`
	URLExpiresAt time.Time `json:"url_expires_at"`
}

type AttachmentURLOutput struct {
	Body signedURL
}

type MintAttachmentURLsInput struct {
	ID   string `path:"id" doc:"Work item ID"`
	Body struct {
		IDs         []string `json:"ids,omitempty" doc:"Attachments to mint URLs for (default all of the item's)"`
		Disposition string   `json:"disposition,omitempty" enum:"inline,attachment," doc:"attachment for download URLs"`
		TTLSeconds  int      `json:"ttl_seconds,omitempty" minimum:"0" doc:"URL lifetime (default the daemon's, at most 86400)"`
	}
}

type MintAttachmentURLsOutput struct {
	Body struct {
		URLs map[string]signedURL `json:"urls" doc:"By attachment ID; unknown IDs are left out"`
	}
}

func dispositionOf(s string) string {
	if s == media.DispositionAttachment {
		return media.DispositionAttachment
	}
	return ""
}

// --- comment types ---

type commentResponse struct {
	ID                string               `json:"id"`
	WorkItemID        string               `json:"work_item_id"`
	AuthorPrincipal   string               `json:"author_principal"`
	AuthorDisplayName string               `json:"author_display_name,omitempty"`
	Body              string               `json:"body"`
	AttachmentIDs     []string             `json:"attachment_ids"`
	Attachments       []attachmentResponse `json:"attachments,omitempty" doc:"The comment's attachments with signed URLs"`
	Kind              string               `json:"kind" doc:"comment, review or system"`
	CreatedAt         time.Time            `json:"created_at"`
	EditedAt          *time.Time           `json:"edited_at,omitempty"`
	DeletedAt         *time.Time           `json:"deleted_at,omitempty"`
	Deleted           bool                 `json:"deleted"`
	// SharkfinNotice is set on a comment whose notice was posted, and in the
	// answer to creating one whose notice failed.
	SharkfinNotice *commentNoticeResponse `json:"sharkfin_notice,omitempty" doc:"The Sharkfin message that the comment's notice became (channel and message_id). mentions and error are only in the answer to creating the comment"`
}

type commentNoticeResponse struct {
	Channel   string   `json:"channel,omitempty"`
	MessageID int64    `json:"message_id,omitempty"`
	Mentions  []string `json:"mentions,omitempty"`
	Error     string   `json:"error,omitempty"`
}

// commentToResponse renders c; atts are the item's attachments by ID.
func commentToResponse(svc *workflow.Service, c *domain.WorkItemComment, atts map[string]*domain.WorkItemAttachment) commentResponse {
	r := commentResponse{
		ID: c.ID, WorkItemID: c.WorkItemID, AuthorPrincipal: c.AuthorPrincipal, AuthorDisplayName: c.AuthorDisplayName,
		Body: c.Body, AttachmentIDs: c.AttachmentIDs, Kind: c.Kind, CreatedAt: c.CreatedAt, EditedAt: c.EditedAt,
		DeletedAt: c.DeletedAt, Deleted: c.DeletedAt != nil,
	}
	if r.Deleted {
		r.Body, r.AttachmentIDs = "", nil
	} else if c.SharkfinMessageID != 0 {
		r.SharkfinNotice = &commentNoticeResponse{Channel: c.SharkfinChannel, MessageID: c.SharkfinMessageID}
	}
	if r.AttachmentIDs == nil {
		r.AttachmentIDs = []string{}
	}
	for _, id := range r.AttachmentIDs {
		if a, ok := atts[id]; ok {
			r.Attachments = append(r.Attachments, attachmentToResponse(svc, a, 0))
		}
	}
	return r
}

func attachmentsByID(ctx context.Context, svc *workflow.Service, workItemID string) map[string]*domain.WorkItemAttachment {
	out := map[string]*domain.WorkItemAttachment{}
	list, err := svc.ListAttachments(ctx, workItemID)
	if err != nil {
		return out
	}
	for _, a := range list {
		out[a.ID] = a
	}
	return out
}

type CommentOutput struct {
	Body commentResponse
}

type CommentListOutput struct {
	Body []commentResponse
}

type CreateCommentInput struct {
	ID   string `path:"id" doc:"Work item ID"`
	Body struct {
		Body              string   `json:"body,omitempty" doc:"Markdown text; @handles are pinged in the Sharkfin notice"`
		AttachmentIDs     []string `json:"attachment_ids,omitempty" doc:"Attachments of the item to show with the comment"`
		Kind              string   `json:"kind,omitempty" enum:"comment,review," doc:"Default comment"`
		AuthorDisplayName string   `json:"author_display_name,omitempty"`
		NotifySharkfin    *bool    `json:"notify_sharkfin,omitempty" doc:"Post a notice to the item's Sharkfin channel (default true)"`
	}
}

type CommentPathInput struct {
	ID        string `path:"id" doc:"Work item ID"`
	CommentID string `path:"cmt_id" doc:"Comment ID"`
}

type UpdateCommentInput struct {
	ID        string `path:"id" doc:"Work item ID"`
	CommentID string `path:"cmt_id" doc:"Comment ID"`
	Body      struct {
		Body          *string   `json:"body,omitempty"`
		AttachmentIDs *[]string `json:"attachment_ids,omitempty"`
	}
}

// --- routes ---

func registerMediaRoutes(api huma.API, mux *http.ServeMux, svc *workflow.Service, authz *AuthzService) {
	mux.Handle("POST /v1/items/{id}/attachments", handleAttachmentUpload(svc, authz))
	mux.Handle("POST /v1/items/{id}/attachments/uploads", handleInitUpload(svc, authz))
	mux.Handle("POST /v1/items/{id}/attachments/uploads/{upload_id}/commit", handleCommitUpload(svc, authz))
	mux.Handle("GET "+media.PathPrefix+"{att_id}", handleSignedMedia(svc))
	mux.Handle("HEAD "+media.PathPrefix+"{att_id}", handleSignedMedia(svc))

	huma.Register(api, huma.Operation{
		OperationID: "list-work-item-attachments",
		Method:      http.MethodGet,
		Path:        "/v1/items/{id}/attachments",
		Summary:     "List a work item's attachments with short-lived signed playback URLs",
		Description: "Upload with POST /v1/items/{id}/attachments: multipart/form-data (a file part), a raw body with ?filename=, or JSON {\"sharkfin_attachment_id\": \"att_...\"} to copy a Sharkfin attachment that the signed-in person may read. When Flow keeps files in an object storage that takes them directly, it refuses file bodies: start with POST /v1/items/{id}/attachments/uploads (workfort.flow.v1.InitWorkItemAttachmentUploadRequest), which answers 501 otherwise.",
		Tags:        []string{"Attachments"},
		Responses: map[string]*huma.Response{"200": {
			Description: "workfort.flow.v1.ListWorkItemAttachmentsResponse as ProtoJSON; empty fields are left out",
			Content: map[string]*huma.MediaType{"application/json": {
				// Inline: Huma adds a $schema field, which is not sent, to a schema it refers to.
				Schema: api.OpenAPI().Components.Schemas.Schema(reflect.TypeFor[attachmentListBody](), false, "ListWorkItemAttachmentsResponse"),
			}},
		}},
	}, func(ctx context.Context, input *IDPathInput) (*attachmentListOutput, error) {
		if err := requireAuthz(ctx, authz, "work_item:read", authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		list, err := svc.ListAttachments(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		res := &flowv1.ListWorkItemAttachmentsResponse{}
		for _, a := range list {
			res.Attachments = append(res.Attachments, attachmentToProto(svc, a))
		}
		body, err := wire.Marshal(res)
		if err != nil {
			return nil, err
		}
		return &attachmentListOutput{ContentType: "application/json", Body: body}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-work-item-attachment",
		Method:      http.MethodGet,
		Path:        "/v1/items/{id}/attachments/{att_id}",
		Summary:     "Get a work item attachment with short-lived signed playback URLs",
		Tags:        []string{"Attachments"},
	}, func(ctx context.Context, input *AttachmentPathInput) (*AttachmentOutput, error) {
		if err := requireAuthz(ctx, authz, "work_item:read", authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		a, err := svc.GetAttachment(ctx, input.ID, input.AttachmentID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &AttachmentOutput{Body: attachmentToResponse(svc, a, 0)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-work-item-attachment-url",
		Method:      http.MethodGet,
		Path:        "/v1/items/{id}/attachments/{att_id}/url",
		Summary:     "Mint a fresh signed playback URL of an attachment",
		Tags:        []string{"Attachments"},
	}, func(ctx context.Context, input *AttachmentURLInput) (*AttachmentURLOutput, error) {
		if err := requireAuthz(ctx, authz, "work_item:read", authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		a, err := svc.GetAttachment(ctx, input.ID, input.AttachmentID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		u, exp := svc.AttachmentURL(a, time.Duration(input.TTLSeconds)*time.Second, dispositionOf(input.Disposition))
		return &AttachmentURLOutput{Body: signedURL{URL: u, URLExpiresAt: exp}}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "mint-work-item-attachment-urls",
		Method:      http.MethodPost,
		Path:        "/v1/items/{id}/attachments/urls",
		Summary:     "Mint fresh signed playback URLs of a work item's attachments",
		Tags:        []string{"Attachments"},
	}, func(ctx context.Context, input *MintAttachmentURLsInput) (*MintAttachmentURLsOutput, error) {
		if err := requireAuthz(ctx, authz, "work_item:read", authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		list, err := svc.ListAttachments(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		want := map[string]bool{}
		for _, id := range input.Body.IDs {
			want[strings.TrimSpace(id)] = true
		}
		out := &MintAttachmentURLsOutput{}
		out.Body.URLs = map[string]signedURL{}
		ttl := time.Duration(input.Body.TTLSeconds) * time.Second
		for _, a := range list {
			if len(want) > 0 && !want[a.ID] {
				continue
			}
			u, exp := svc.AttachmentURL(a, ttl, dispositionOf(input.Body.Disposition))
			out.Body.URLs[a.ID] = signedURL{URL: u, URLExpiresAt: exp}
		}
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID:   "delete-work-item-attachment",
		Method:        http.MethodDelete,
		Path:          "/v1/items/{id}/attachments/{att_id}",
		Summary:       "Delete a work item attachment and its bytes",
		DefaultStatus: http.StatusNoContent,
		Tags:          []string{"Attachments"},
	}, func(ctx context.Context, input *AttachmentPathInput) (*struct{}, error) {
		if err := requireAuthz(ctx, authz, policy.CapWorkItemTransition, authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		if err := svc.DeleteAttachment(ctx, input.ID, input.AttachmentID, resolveActorFromContext(ctx, "")); err != nil {
			return nil, mapDomainErr(err)
		}
		return nil, nil
	})

	// --- comments ---

	huma.Register(api, huma.Operation{
		OperationID: "list-work-item-comments",
		Method:      http.MethodGet,
		Path:        "/v1/items/{id}/comments",
		Summary:     "List a work item's discussion, oldest first (deleted comments keep their place, without body)",
		Tags:        []string{"Comments"},
	}, func(ctx context.Context, input *IDPathInput) (*CommentListOutput, error) {
		if err := requireAuthz(ctx, authz, "work_item:read", authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		list, err := svc.ListComments(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		atts := attachmentsByID(ctx, svc, input.ID)
		out := make([]commentResponse, len(list))
		for i, c := range list {
			out[i] = commentToResponse(svc, c, atts)
		}
		return &CommentListOutput{Body: out}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID:   "create-work-item-comment",
		Method:        http.MethodPost,
		Path:          "/v1/items/{id}/comments",
		Summary:       "Comment on a work item",
		Description:   "With notify_sharkfin (default true) a compact notice goes to the item's linked Sharkfin channel, pinging an assigned agent, the @handles in the body (not those in quoted lines or code) and people whose preferences ask for it, so that agents wake.",
		DefaultStatus: http.StatusCreated,
		Tags:          []string{"Comments"},
	}, func(ctx context.Context, input *CreateCommentInput) (*CommentOutput, error) {
		if err := requireAuthz(ctx, authz, policy.CapWorkItemCreate, authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		notify := input.Body.NotifySharkfin == nil || *input.Body.NotifySharkfin
		c, notice, err := svc.CreateComment(ctx, workflow.CreateCommentRequest{
			WorkItemID: input.ID, AuthorPrincipal: resolveActorFromContext(ctx, ""), AuthorDisplayName: input.Body.AuthorDisplayName,
			Body: input.Body.Body, AttachmentIDs: input.Body.AttachmentIDs, Kind: input.Body.Kind, NotifySharkfin: notify,
		})
		if err != nil {
			return nil, mapDomainErr(err)
		}
		out := &CommentOutput{}
		out.Body = commentToResponse(svc, c, attachmentsByID(ctx, svc, input.ID))
		if notice != nil {
			out.Body.SharkfinNotice = &commentNoticeResponse{Channel: notice.Channel, MessageID: notice.MessageID, Mentions: notice.Mentions, Error: notice.Error}
		}
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "update-work-item-comment",
		Method:      http.MethodPatch,
		Path:        "/v1/items/{id}/comments/{cmt_id}",
		Summary:     "Edit a comment (its author only)",
		Tags:        []string{"Comments"},
	}, func(ctx context.Context, input *UpdateCommentInput) (*CommentOutput, error) {
		if err := requireAuthz(ctx, authz, policy.CapWorkItemCreate, authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		c, err := svc.UpdateComment(ctx, workflow.UpdateCommentRequest{
			WorkItemID: input.ID, CommentID: input.CommentID, Body: input.Body.Body, AttachmentIDs: input.Body.AttachmentIDs,
			Caller: resolveActorFromContext(ctx, ""),
		})
		if err != nil {
			return nil, mapDomainErr(err)
		}
		out := &CommentOutput{}
		out.Body = commentToResponse(svc, c, attachmentsByID(ctx, svc, input.ID))
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "delete-work-item-comment",
		Method:      http.MethodDelete,
		Path:        "/v1/items/{id}/comments/{cmt_id}",
		Summary:     "Delete a comment (its author or a project admin, project:write)",
		Description: "The comment keeps its place in the discussion, marked deleted, without body.",
		Tags:        []string{"Comments"},
	}, func(ctx context.Context, input *CommentPathInput) (*CommentOutput, error) {
		project := authz.ResolveWorkItemProject(ctx, input.ID)
		if err := requireAuthz(ctx, authz, policy.CapWorkItemCreate, project); err != nil {
			return nil, err
		}
		admin := authz.Authorize(ctx, "project:write", project) == nil
		c, err := svc.DeleteComment(ctx, input.ID, input.CommentID, resolveActorFromContext(ctx, ""), admin)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		out := &CommentOutput{}
		out.Body = commentToResponse(svc, c, nil)
		return out, nil
	})
}

// externalCopyRefused answers an outside caller who names a Sharkfin attachment.
// They are refused whatever they may read there, before Sharkfin is asked.
const externalCopyRefused = "outside accounts can't copy Sharkfin attachments; upload the file instead"

// externalCaller reports whether the caller belongs to an additional OIDC issuer.
func externalCaller(ctx context.Context) bool {
	id, ok := flowauth.IdentityFromContext(ctx)
	return ok && id.External
}

// tokenPerson returns the caller as their verified OIDC token names them, or
// nobody: for API keys, client certificates and callers of an additional issuer,
// whose subject carries Flow's prefix.
func tokenPerson(ctx context.Context) domain.TokenPerson {
	id, ok := flowauth.IdentityFromContext(ctx)
	if !ok || id.AuthMethod != "oidc" || id.External || id.RestrictedScope != "" || id.Issuer == flowauth.AgentIssuer {
		return domain.TokenPerson{}
	}
	return domain.TokenPerson{Issuer: id.Issuer, Subject: id.Subject}
}

// writeProblem writes a Huma-style problem answer.
func writeProblem(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"title": http.StatusText(status), "status": status, "detail": msg})
}

// writeDomainError answers with the status mapDomainErr gives err.
func writeDomainError(w http.ResponseWriter, err error) {
	var se huma.StatusError
	if errors.As(mapDomainErr(err), &se) {
		writeProblem(w, se.GetStatus(), se.Error())
		return
	}
	writeProblem(w, http.StatusInternalServerError, "internal error")
}

// handleAttachmentUpload is POST /v1/items/{id}/attachments: a multipart
// file part, a raw body named by ?filename=, or JSON naming a Sharkfin
// attachment to copy. It streams the file instead of buffering it.
func handleAttachmentUpload(svc *workflow.Service, authz *AuthzService) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		id := r.PathValue("id")
		if !authz.AuthorizeHTTP(w, r, policy.CapWorkItemCreate, authz.ResolveWorkItemProject(ctx, id)) {
			return
		}
		if !svc.MediaEnabled() {
			writeProblem(w, http.StatusConflict, "work item attachments are not configured")
			return
		}
		mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if mt != "application/json" && svc.DirectUploads() {
			writeProblem(w, http.StatusConflict, "this Flow takes files straight into its object storage: start with POST /v1/items/{id}/attachments/uploads")
			return
		}
		rc := http.NewResponseController(w)
		_ = rc.SetReadDeadline(time.Now().Add(uploadTimeout))
		_ = rc.SetWriteDeadline(time.Now().Add(uploadTimeout))
		actor := resolveActorFromContext(ctx, "")
		var (
			a   *domain.WorkItemAttachment
			err error
		)
		switch {
		case mt == "application/json":
			var body struct {
				SharkfinAttachmentID string `json:"sharkfin_attachment_id"`
			}
			if derr := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&body); derr != nil || strings.TrimSpace(body.SharkfinAttachmentID) == "" {
				writeProblem(w, http.StatusBadRequest, `JSON body must be {"sharkfin_attachment_id": "att_..."}`)
				return
			}
			if externalCaller(ctx) {
				writeProblem(w, http.StatusForbidden, externalCopyRefused)
				return
			}
			a, err = svc.AttachSharkfinAttachment(ctx, id, body.SharkfinAttachmentID, actor, tokenPerson(ctx))
		case mt == "multipart/form-data":
			a, err = uploadMultipart(svc, w, r, id, actor)
			if a == nil && err == nil {
				return
			}
		default:
			name := r.URL.Query().Get("filename")
			if strings.TrimSpace(name) == "" {
				writeProblem(w, http.StatusBadRequest, "upload multipart/form-data with a file part, JSON with sharkfin_attachment_id, or a raw body with ?filename=")
				return
			}
			size := r.ContentLength
			if max := svc.MaxAttachmentBytes(); size > max {
				writeProblem(w, http.StatusRequestEntityTooLarge, "attachment is too large")
				return
			}
			a, err = svc.AddAttachment(ctx, workflow.AddAttachmentRequest{
				WorkItemID: id, Filename: name, ContentType: r.Header.Get("Content-Type"), Body: r.Body, Size: size, CreatedBy: actor,
			})
		}
		if err != nil {
			writeDomainError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(attachmentToResponse(svc, a, 0))
	})
}

// maxUploadCall bounds the body of an init or commit.
const maxUploadCall = 16 << 10

// readUploadCall decodes the body of an init or commit, or answers itself and
// returns false. No body is an empty message.
func readUploadCall(w http.ResponseWriter, r *http.Request, m proto.Message) bool {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxUploadCall))
	if err == nil && len(bytes.TrimSpace(body)) > 0 {
		err = wire.Unmarshal(body, m)
	}
	if err != nil {
		writeProblem(w, http.StatusBadRequest, "the request body is not valid")
		return false
	}
	return true
}

// handleInitUpload is POST /v1/items/{id}/attachments/uploads.
func handleInitUpload(svc *workflow.Service, authz *AuthzService) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, id := r.Context(), r.PathValue("id")
		w.Header().Set("Cache-Control", "no-store")
		if !authz.AuthorizeHTTP(w, r, policy.CapWorkItemCreate, authz.ResolveWorkItemProject(ctx, id)) {
			return
		}
		var req flowv1.InitWorkItemAttachmentUploadRequest
		if !readUploadCall(w, r, &req) {
			return
		}
		u, put, err := svc.InitUpload(ctx, workflow.InitUploadRequest{
			WorkItemID: id, Filename: req.GetFilename(), ContentType: req.GetContentType(), SizeBytes: req.GetSizeBytes(),
			SHA256: req.GetSha256(), CreatedBy: resolveActorFromContext(ctx, ""),
		})
		if err != nil {
			if errors.Is(err, workflow.ErrUploadRateLimited) {
				w.Header().Set("Retry-After", "60")
			}
			writeDomainError(w, err)
			return
		}
		writeProto(w, http.StatusCreated, &flowv1.InitWorkItemAttachmentUploadResponse{
			UploadId: u.ID, UploadUrl: put.URL, Method: http.MethodPut, Headers: put.Headers, ExpiresAt: timestamppb.New(put.ExpiresAt),
		})
	})
}

// handleCommitUpload is POST /v1/items/{id}/attachments/uploads/{upload_id}/commit.
func handleCommitUpload(svc *workflow.Service, authz *AuthzService) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, id := r.Context(), r.PathValue("id")
		w.Header().Set("Cache-Control", "no-store")
		if !authz.AuthorizeHTTP(w, r, policy.CapWorkItemCreate, authz.ResolveWorkItemProject(ctx, id)) {
			return
		}
		if !readUploadCall(w, r, &flowv1.CommitWorkItemAttachmentUploadRequest{}) {
			return
		}
		// The storage may take a while to copy a large file.
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(workflow.CommitUploadTimeout + 10*time.Second))
		a, err := svc.CommitUpload(ctx, id, r.PathValue("upload_id"), resolveActorFromContext(ctx, ""))
		if err != nil {
			writeDomainError(w, err)
			return
		}
		writeProto(w, http.StatusOK, attachmentToProto(svc, a))
	})
}

// uploadMultipart stores the first file part of a multipart upload. It
// answers itself (and returns nil, nil) when there is no file part.
func uploadMultipart(svc *workflow.Service, w http.ResponseWriter, r *http.Request, id, actor string) (*domain.WorkItemAttachment, error) {
	mr, err := r.MultipartReader()
	if err != nil {
		writeProblem(w, http.StatusBadRequest, "bad multipart body: "+err.Error())
		return nil, nil
	}
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			writeProblem(w, http.StatusBadRequest, "multipart body has no file part")
			return nil, nil
		}
		if err != nil {
			writeProblem(w, http.StatusBadRequest, "bad multipart body: "+err.Error())
			return nil, nil
		}
		if part.FileName() == "" {
			_ = part.Close()
			continue
		}
		defer part.Close()
		return svc.AddAttachment(r.Context(), workflow.AddAttachmentRequest{
			WorkItemID: id, Filename: part.FileName(), ContentType: part.Header.Get("Content-Type"), Body: part, Size: -1, CreatedBy: actor,
		})
	}
}

// handleSignedMedia is GET and HEAD /media/{att_id}?exp=&sig=[&disposition=]:
// the HMAC signature and expiry are the capability, so it needs no
// Authorization. It answers 403 for an expired or bad signature.
func handleSignedMedia(svc *workflow.Service) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		disposition := q.Get("disposition")
		if disposition != "" && disposition != media.DispositionAttachment {
			http.Error(w, "bad disposition", http.StatusBadRequest)
			return
		}
		store, obj, err := svc.MediaObject(r.Context(), r.PathValue("att_id"), q.Get("exp"), q.Get("sig"), disposition)
		switch {
		case errors.Is(err, media.ErrExpired):
			http.Error(w, "media url expired", http.StatusForbidden)
			return
		case errors.Is(err, media.ErrBadSignature):
			http.Error(w, "media url signature is invalid", http.StatusForbidden)
			return
		case errors.Is(err, domain.ErrNotFound):
			http.Error(w, "not found", http.StatusNotFound)
			return
		case err != nil:
			log.Error("media lookup failed", "attachment", r.PathValue("att_id"), "err", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(mediaStreamTimeout))
		store.Serve(w, r, obj)
	})
}

// sharkfinLinkResponse is the Sharkfin message a work item is discussed at.
type sharkfinLinkResponse struct {
	Channel    string `json:"channel"`
	Seq        int64  `json:"seq,omitempty"`
	URL        string `json:"url" doc:"Relative Sharkfin link: /chat?channel=<channel>&seq=<seq>"`
	Source     string `json:"source" doc:"fields (sharkfin_channel/sharkfin_seq) or gate_card"`
	GateCardID string `json:"gate_card_id,omitempty"`
}

func sharkfinLinkToResponse(l *workflow.SharkfinLink) *sharkfinLinkResponse {
	if l == nil {
		return nil
	}
	u := "/chat?channel=" + url.QueryEscape(l.Channel)
	if l.Seq > 0 {
		u += "&seq=" + strconv.FormatInt(l.Seq, 10)
	}
	return &sharkfinLinkResponse{Channel: l.Channel, Seq: l.Seq, URL: u, Source: l.Source, GateCardID: l.GateCardID}
}
