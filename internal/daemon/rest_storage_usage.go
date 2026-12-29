// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/charmbracelet/log"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/wiremap"
)

const (
	defaultStoragePage = 50
	maxStoragePage     = 200
	// storagePageTTL is how long a page token can be used.
	storagePageTTL = time.Hour
	// storagePagePurpose names the key that signs page tokens.
	storagePagePurpose = "storage-usage-page"
)

var errStoragePageToken = errors.New("page_token is unknown or expired; start again at the first page")

// storageUsage serves GET /v1/storage/usage, the route that every service that
// stores objects has. Its rules are in Proto's storage_usage.proto.
type storageUsage struct {
	store domain.Store
	authz *AuthzService
	key   []byte
	// auditArchive is whether Flow also writes audit archives, which it doesn't
	// measure.
	auditArchive bool
	now          func() time.Time
}

// registerStorageUsageRoutes adds the route. key signs page tokens; without
// one, tokens last until Flow restarts. auditArchive is whether Flow also writes
// audit archives.
func registerStorageUsageRoutes(mux *http.ServeMux, store domain.Store, authz *AuthzService, key []byte, auditArchive bool) {
	if len(key) == 0 {
		key = make([]byte, sha256.Size)
		_, _ = rand.Read(key) // never fails
	}
	s := &storageUsage{store: store, authz: authz, key: key, auditArchive: auditArchive, now: time.Now}
	mux.HandleFunc("GET /v1/storage/usage", s.get)
}

func (s *storageUsage) get(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if err := s.authz.RequireIdentity(r.Context()); err != nil {
		writeProblem(w, http.StatusForbidden, "missing authenticated identity")
		return
	}
	q := r.URL.Query()
	req := &commonv1.GetStorageUsageRequest{BucketKind: q.Get("bucket_kind"), PageToken: q.Get("page_token")}
	if v := q.Get("page_size"); v != "" {
		n, err := strconv.ParseInt(v, 10, 32)
		if err != nil || n < 0 {
			writeProblem(w, http.StatusBadRequest, "page_size must be a number that isn't negative")
			return
		}
		req.PageSize = int32(n)
	}
	usage, err := s.usage(r.Context(), req)
	switch {
	case errors.Is(err, errStoragePageToken):
		writeProblem(w, http.StatusBadRequest, err.Error())
	case err != nil:
		log.Error("read storage usage", "err", err)
		writeProblem(w, http.StatusInternalServerError, "storage usage could not be read")
	default:
		writeProto(w, http.StatusOK, usage)
	}
}

func (s *storageUsage) usage(ctx context.Context, req *commonv1.GetStorageUsageRequest) (*commonv1.StorageUsage, error) {
	var after *domain.StorageBucket
	if req.GetPageToken() != "" {
		b, err := s.openPageToken(ctx, req.GetBucketKind(), req.GetPageToken())
		if err != nil {
			return nil, err
		}
		after = &b
	}

	asOf := s.now()
	list, err := s.store.ListStoredAttachments(ctx)
	if err != nil {
		return nil, err
	}
	instances, err := s.store.ListInstances(ctx, "")
	if err != nil {
		return nil, err
	}
	projects, err := s.store.ListProjects(ctx)
	if err != nil {
		return nil, err
	}

	all := domain.NewStoredObjects(list, nil)
	readable := map[string]bool{}
	readableInstances := s.authz.ReadableInstances(ctx, policy.CapWorkItemRead, instances)
	for _, inst := range readableInstances {
		readable[inst.ID] = true
	}
	visible := domain.NewStoredObjects(list, func(a domain.StoredAttachment) bool { return readable[a.InstanceID] })
	out := wiremap.StorageUsage{Service: uiName, AsOf: asOf}
	out.VisibleLiveBytes, out.Complete = visible.LiveBytes()

	// Whoever may administer all of Flow reads the totals and may learn what
	// references from elsewhere do. This looks at permissions only: an answer
	// that depended on the references would give hidden ones away.
	fortWide := s.authz.Authorize(ctx, policy.CapPolicySuperAdmin, policy.ProjectRef{}) == nil
	if fortWide {
		live, complete := all.LiveBytes()
		out.Totals = &wiremap.StorageTotals{LiveBytes: live}
		if live != nil {
			out.Totals.ReclaimableBytes = all.ReclaimableBytes(all)
		}
		// The totals are of all that Flow stores, so they lack the archives. Only
		// who reads the totals learns of that.
		out.Complete = complete && !s.auditArchive
	}

	byInstance := map[string][]domain.StoredAttachment{}
	for _, a := range list {
		byInstance[a.InstanceID] = append(byInstance[a.InstanceID], a)
	}
	buckets := make([]domain.StorageBucket, 0, len(byInstance))
	add := func(kind, id, name string, target policy.ProjectRef, refs []domain.StoredAttachment) {
		if len(refs) == 0 || (req.GetBucketKind() != "" && req.GetBucketKind() != kind) {
			return
		}
		objects := domain.NewStoredObjects(refs, nil)
		b := domain.StorageBucket{Kind: kind, ID: id, Name: name}
		b.LiveBytes, _ = objects.LiveBytes()
		if fortWide && b.LiveBytes != nil && s.authz.Authorize(ctx, policy.CapWorkItemTransition, target) == nil {
			b.ReclaimableBytes = objects.ReclaimableBytes(all)
		}
		buckets = append(buckets, b)
	}
	targets := map[string]policy.ProjectRef{}
	for _, p := range projects {
		targets[p.ID] = policy.RefOf(p)
	}
	for _, inst := range readableInstances {
		add(domain.StorageBucketInstance, inst.ID, inst.Name, targets[inst.ProjectID].In(inst), byInstance[inst.ID])
	}
	for _, p := range projects {
		// Reading some of its instances isn't enough to see a project's sum.
		if s.authz.Authorize(ctx, policy.CapWorkItemRead, targets[p.ID]) != nil {
			continue
		}
		var refs []domain.StoredAttachment
		for _, inst := range instances {
			if inst.ProjectID == p.ID {
				refs = append(refs, byInstance[inst.ID]...)
			}
		}
		add(domain.StorageBucketProject, p.ID, p.Name, targets[p.ID], refs)
	}

	slices.SortFunc(buckets, domain.CompareStorageBuckets)
	if after != nil {
		buckets = slices.DeleteFunc(buckets, func(b domain.StorageBucket) bool { return domain.CompareStorageBuckets(b, *after) <= 0 })
	}
	size := min(int(req.GetPageSize()), maxStoragePage)
	if size == 0 {
		size = defaultStoragePage
	}
	if len(buckets) > size {
		buckets = buckets[:size]
		if out.NextPageToken, err = s.pageToken(ctx, req.GetBucketKind(), buckets[size-1]); err != nil {
			return nil, err
		}
	}
	out.Buckets = buckets
	return wiremap.StorageUsageToProto(out), nil
}

// storagePage is the position after a page: its last bucket, which the caller
// has seen.
type storagePage struct {
	Live    *int64 `json:"l,omitempty"`
	Kind    string `json:"k"`
	ID      string `json:"i"`
	Expires int64  `json:"e"`
}

// pageMAC signs a page for the caller in ctx and one bucket_kind.
func (s *storageUsage) pageMAC(ctx context.Context, bucketKind string, page []byte) ([]byte, error) {
	id, _ := flowauth.IdentityFromContext(ctx)
	bound, err := json.Marshal([]any{id.Issuer, id.Subject, id.Username, id.External, bucketKind, page})
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, s.key)
	mac.Write(bound)
	return mac.Sum(nil), nil
}

func (s *storageUsage) pageToken(ctx context.Context, bucketKind string, last domain.StorageBucket) (string, error) {
	page, err := json.Marshal(storagePage{Live: last.LiveBytes, Kind: last.Kind, ID: last.ID, Expires: s.now().Add(storagePageTTL).Unix()})
	if err != nil {
		return "", err
	}
	mac, err := s.pageMAC(ctx, bucketKind, page)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(page) + "." + base64.RawURLEncoding.EncodeToString(mac), nil
}

func (s *storageUsage) openPageToken(ctx context.Context, bucketKind, token string) (domain.StorageBucket, error) {
	body, sig, _ := strings.Cut(token, ".")
	page, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return domain.StorageBucket{}, errStoragePageToken
	}
	got, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil {
		return domain.StorageBucket{}, errStoragePageToken
	}
	want, err := s.pageMAC(ctx, bucketKind, page)
	if err != nil {
		return domain.StorageBucket{}, err
	}
	var p storagePage
	if !hmac.Equal(got, want) || json.Unmarshal(page, &p) != nil || s.now().Unix() >= p.Expires {
		return domain.StorageBucket{}, errStoragePageToken
	}
	return domain.StorageBucket{Kind: p.Kind, ID: p.ID, LiveBytes: p.Live}, nil
}
