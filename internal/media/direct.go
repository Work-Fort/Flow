// SPDX-License-Identifier: Apache-2.0
package media

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// MaxDirectBytes is the most that S3 takes, and copies, in one request.
	MaxDirectBytes int64 = 5 << 30
	// SniffBytes is how much of a picture is read to check that it is one.
	SniffBytes = 4 << 10
	// stagedContentType is what every direct upload is stored as, so that the bucket
	// never serves a file as what its uploader calls it.
	stagedContentType = "application/octet-stream"
	// maxGetTTL caps the lifetime of a presigned GET.
	maxGetTTL = DefaultURLTTL
)

// ErrChanged is returned when an object isn't the one that was looked at before.
var ErrChanged = errors.New("media object changed")

// ObjectInfo is what the storage says about an object.
type ObjectInfo struct {
	Size int64
	ETag string
}

// PresignedPut is a request that whoever has it can send until it expires.
type PresignedPut struct {
	URL string
	// Headers must be sent as they are.
	Headers   map[string]string
	ExpiresAt time.Time
}

// DirectStore is a Store that clients can reach themselves.
type DirectStore interface {
	Store
	// Direct reports whether they should.
	Direct() bool
	// PresignPut lets a client create key with exactly size bytes. sha256 is the hex
	// digest that the storage is asked to check, or empty.
	PresignPut(key string, size int64, sha256 string, ttl time.Duration) (PresignedPut, error)
	// Head returns ErrNotFound when there is no such object. Any other error says
	// nothing about it.
	Head(ctx context.Context, key string) (ObjectInfo, error)
	// ReadStart returns the first bytes of the object, at most SniffBytes, or
	// ErrChanged when it isn't the one with etag.
	ReadStart(ctx context.Context, key, etag string) ([]byte, error)
	// Copy copies the object src with etag to dst inside the storage. It returns
	// ErrChanged when src is another one now.
	Copy(ctx context.Context, src, etag, dst string) error
}

var _ DirectStore = (*S3Store)(nil)

// Direct reports whether clients use presigned URLs.
func (s *S3Store) Direct() bool { return s.direct }

// presign returns a URL for a request with headers, whose names are lowercase.
func (s *S3Store) presign(method, key string, headers map[string]string, query url.Values, ttl time.Duration) (string, time.Time, error) {
	if strings.Contains(key, "..") || key == "" {
		return "", time.Time{}, fmt.Errorf("bad media key %q", key)
	}
	u, err := url.Parse(s.objectURL(key))
	if err != nil {
		return "", time.Time{}, fmt.Errorf("media s3: presign: %w", err)
	}
	now := s.now().UTC().Truncate(time.Second)
	all := map[string]string{"host": u.Host}
	for k, v := range headers {
		all[k] = v
	}
	if query == nil {
		query = url.Values{}
	}
	names := make([]string, 0, len(all))
	for k := range all {
		names = append(names, k)
	}
	slices.Sort(names)
	query.Set("X-Amz-Algorithm", "AWS4-HMAC-SHA256")
	query.Set("X-Amz-Credential", s.accessKey+"/"+now.Format("20060102")+"/"+s.region+"/s3/aws4_request")
	query.Set("X-Amz-Date", now.Format(amzTime))
	query.Set("X-Amz-Expires", strconv.FormatInt(int64(ttl/time.Second), 10))
	query.Set("X-Amz-SignedHeaders", strings.Join(names, ";"))
	// S3 wants spaces as %20.
	u.RawQuery = strings.ReplaceAll(query.Encode(), "+", "%20")
	_, sig, _ := signature(method, u, all, unsignedPayload, now, s.region, s.secretKey)
	u.RawQuery += "&X-Amz-Signature=" + sig
	return u.String(), now.Add(ttl), nil
}

// PresignPut signs the size, a neutral type and that the object must be new.
func (s *S3Store) PresignPut(key string, size int64, sha256 string, ttl time.Duration) (PresignedPut, error) {
	if size < 0 || size > MaxDirectBytes {
		return PresignedPut{}, fmt.Errorf("media s3: can't presign an upload of %d bytes", size)
	}
	p := PresignedPut{Headers: map[string]string{
		"Content-Length": strconv.FormatInt(size, 10), "Content-Type": stagedContentType, "If-None-Match": "*",
	}}
	if sha256 != "" {
		sum, err := hex.DecodeString(sha256)
		if err != nil {
			return PresignedPut{}, fmt.Errorf("media s3: bad sha256: %w", err)
		}
		p.Headers["x-amz-checksum-sha256"] = base64.StdEncoding.EncodeToString(sum)
	}
	signed := map[string]string{}
	for k, v := range p.Headers {
		signed[strings.ToLower(k)] = v
	}
	var err error
	p.URL, p.ExpiresAt, err = s.presign(http.MethodPut, key, signed, nil, ttl)
	return p, err
}

// Head asks for the size and ETag of an object.
func (s *S3Store) Head(ctx context.Context, key string) (ObjectInfo, error) {
	req, err := s.request(ctx, http.MethodHead, key, nil)
	if err != nil {
		return ObjectInfo{}, err
	}
	resp, err := s.do(req)
	if err != nil {
		return ObjectInfo{}, fmt.Errorf("media s3: head %s: %w", key, err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return ObjectInfo{}, ErrNotFound
	case resp.StatusCode != http.StatusOK:
		return ObjectInfo{}, fmt.Errorf("media s3: head %s: HTTP %d", key, resp.StatusCode)
	case resp.ContentLength < 0 || resp.Header.Get("ETag") == "":
		return ObjectInfo{}, fmt.Errorf("media s3: head %s: no size or ETag", key)
	}
	return ObjectInfo{Size: resp.ContentLength, ETag: resp.Header.Get("ETag")}, nil
}

// ReadStart reads the first bytes of an object into memory.
func (s *S3Store) ReadStart(ctx context.Context, key, etag string) ([]byte, error) {
	req, err := s.request(ctx, http.MethodGet, key, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Range", "bytes=0-"+strconv.Itoa(SniffBytes-1))
	req.Header.Set("If-Match", etag)
	resp, err := s.do(req)
	if err != nil {
		return nil, fmt.Errorf("media s3: read %s: %w", key, err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusPartialContent, http.StatusOK:
	case http.StatusNotFound, http.StatusPreconditionFailed:
		return nil, ErrChanged
	default:
		return nil, fmt.Errorf("media s3: read %s: HTTP %d", key, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, SniffBytes))
	if err != nil {
		return nil, fmt.Errorf("media s3: read %s: %w", key, err)
	}
	return b, nil
}

// Copy has the storage copy an object.
func (s *S3Store) Copy(ctx context.Context, src, etag, dst string) error {
	from, err := url.Parse(s.objectURL(src))
	if err != nil {
		return fmt.Errorf("media s3: copy %s: %w", src, err)
	}
	req, err := s.request(ctx, http.MethodPut, dst, nil)
	if err != nil {
		return err
	}
	// Bucket and key, without the path of the endpoint.
	req.Header.Set("x-amz-copy-source", strings.TrimPrefix(from.EscapedPath(), strings.TrimRight(s.endpoint.EscapedPath(), "/")))
	req.Header.Set("x-amz-copy-source-if-match", etag)
	resp, err := s.do(req)
	if err != nil {
		return fmt.Errorf("media s3: copy %s: %w", src, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusPreconditionFailed:
		return ErrChanged
	case err != nil:
		return fmt.Errorf("media s3: copy %s: %w", src, err)
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("media s3: copy %s: HTTP %d: %s", src, resp.StatusCode, strings.TrimSpace(string(body[:min(len(body), 1024)])))
	}
	// S3 answers 200 before it copies, so the body has the outcome.
	var result struct{ XMLName xml.Name }
	if err := xml.Unmarshal(bytes.TrimSpace(body), &result); err != nil || result.XMLName.Local != "CopyObjectResult" {
		return fmt.Errorf("media s3: copy %s: not confirmed: %s", src, strings.TrimSpace(string(body[:min(len(body), 1024)])))
	}
	return nil
}

// rasterTypes are the pictures that a browser may show in place. None can carry
// script.
var rasterTypes = []string{"image/png", "image/jpeg", "image/webp", "image/gif"}

// IsRaster reports whether contentType is one of a picture that may be shown in
// place, once its bytes were checked.
func IsRaster(contentType string) bool {
	return slices.Contains(rasterTypes, baseType(contentType))
}

// SniffRaster returns the type of the picture that starts with head, or "".
func SniffRaster(head []byte) string {
	if t := http.DetectContentType(head); IsRaster(t) {
		return t
	}
	return ""
}

func baseType(contentType string) string {
	mt, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return ""
	}
	return mt
}

// redirect sends the client to the bucket. The bucket can't add the headers that
// make an untrusted file harmless, so only checked pictures show in place, and
// only types that can't run anything are named.
func (s *S3Store) redirect(w http.ResponseWriter, r *http.Request, o Object) {
	ct := baseType(o.ContentType)
	raster := IsRaster(ct)
	if !raster && !strings.HasPrefix(ct, "video/") && !strings.HasPrefix(ct, "audio/") {
		ct = stagedContentType
	}
	disp := DispositionAttachment
	if raster && o.InlineSafe && o.Disposition != DispositionAttachment {
		disp = "inline"
	}
	if o.Filename != "" {
		if v := mime.FormatMediaType(disp, map[string]string{"filename": o.Filename}); v != "" {
			disp = v
		}
	}
	method := http.MethodGet
	if r.Method == http.MethodHead {
		method = http.MethodHead
	}
	// No longer than the URL that Flow signed.
	ttl := max(min(o.TTL, maxGetTTL), time.Second)
	u, _, err := s.presign(method, o.Key, nil, url.Values{"response-content-type": {ct}, "response-content-disposition": {disp}}, ttl)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Location", u)
	w.WriteHeader(http.StatusFound)
}
