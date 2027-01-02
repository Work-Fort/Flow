// SPDX-License-Identifier: Apache-2.0

// Package s3test is an S3-compatible bucket for tests. It checks every signature by
// itself, from the request as it arrived, and refuses what S3 refuses.
package s3test

import (
	"crypto/hmac"
	"crypto/md5" //nolint:gosec // ETags are MD5
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Keys of the bucket.
const (
	AccessKey = "AKTEST"
	SecretKey = "test-secret"
	Region    = "auto"
	Name      = "files"
)

// Request is one that the bucket got.
type Request struct {
	Method, Key string
	// Presigned is whether the URL was signed, and not the headers.
	Presigned bool
	// Copy is whether it copied an object.
	Copy bool
	// Multipart is whether it was a step of a multipart upload.
	Multipart bool
	// Authorization and Cookie are whether it had these headers.
	Authorization, Cookie bool
	// Received and Sent are how many bytes the request and the answer had.
	Received, Sent int
	Status         int
}

// Bucket keeps objects in memory.
type Bucket struct {
	URL string

	mu      sync.Mutex
	objects map[string]object
	uploads map[string]*multipart
	log     []Request
	fail    func(Request) int
	before  func(Request)
}

type object struct {
	data        []byte
	contentType string
	etag        string
}

// multipart is an upload in parts that is neither completed nor aborted.
type multipart struct {
	key, contentType string
	parts            map[int]object
}

// minPartSize is the least that all parts but the last must have.
const minPartSize = 5 << 20

// New starts a bucket.
func New(t testing.TB) *Bucket {
	b := &Bucket{objects: map[string]object{}, uploads: map[string]*multipart{}}
	srv := httptest.NewServer(b)
	t.Cleanup(srv.Close)
	b.URL = srv.URL
	return b
}

// Fail makes the bucket answer the requests for which f returns a status with it.
func (b *Bucket) Fail(f func(Request) int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.fail = f
}

// Before calls f before each request is handled. f may use the bucket.
func (b *Bucket) Before(f func(Request)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.before = f
}

// Set stores an object behind everybody's back.
func (b *Bucket) Set(key, data string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.objects[key] = newObject([]byte(data), "application/octet-stream")
}

// Get returns the bytes of an object.
func (b *Bucket) Get(key string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	o, ok := b.objects[key]
	return string(o.data), ok
}

// Keys returns the keys of all objects that start with prefix.
func (b *Bucket) Keys(prefix string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for k := range b.objects {
		if strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

// Unfinished returns how many multipart uploads were neither completed nor aborted.
func (b *Bucket) Unfinished() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.uploads)
}

// Requests returns what the bucket got since the last call.
func (b *Bucket) Requests() []Request {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := b.log
	b.log = nil
	return out
}

func newObject(data []byte, contentType string) object {
	sum := md5.Sum(append([]byte(contentType+"\n"), data...)) //nolint:gosec // as above
	return object{data: data, contentType: contentType, etag: `"` + hex.EncodeToString(sum[:]) + `"`}
}

type countedBody struct {
	io.ReadCloser
	n int
}

func (c *countedBody) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	c.n += n
	return n, err
}

type counter struct {
	http.ResponseWriter
	n, status int
}

func (c *counter) WriteHeader(status int) {
	c.status = status
	c.ResponseWriter.WriteHeader(status)
}

func (c *counter) Write(p []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	n, err := c.ResponseWriter.Write(p)
	c.n += n
	return n, err
}

func (b *Bucket) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	key, ok := strings.CutPrefix(r.URL.Path, "/"+Name+"/")
	req := Request{Method: r.Method, Key: key, Presigned: r.URL.Query().Has("X-Amz-Signature"), Copy: r.Header.Get("x-amz-copy-source") != "",
		Multipart:     r.URL.Query().Has("uploads") || r.URL.Query().Has("uploadId"),
		Authorization: r.Header.Get("Authorization") != "", Cookie: r.Header.Get("Cookie") != ""}
	b.mu.Lock()
	before, fail := b.before, b.fail
	b.mu.Unlock()
	if before != nil {
		before(req)
	}
	c, body := &counter{ResponseWriter: w}, &countedBody{ReadCloser: r.Body}
	r.Body = body
	status := 0
	if fail != nil {
		status = fail(req)
	}
	switch why := verify(r); {
	case !ok || key == "":
		refuse(c, http.StatusNotFound, "NoSuchBucket")
	case why != "":
		refuse(c, http.StatusForbidden, why)
	case status != 0:
		refuse(c, status, "InternalError")
	default:
		b.handle(c, r, key)
	}
	req.Received, req.Sent, req.Status = body.n, c.n, c.status
	b.mu.Lock()
	b.log = append(b.log, req)
	b.mu.Unlock()
}

func refuse(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, "<Error><Code>%s</Code></Error>", code)
}

func (b *Bucket) handle(w http.ResponseWriter, r *http.Request, key string) {
	var body []byte
	if r.Method == http.MethodPut || r.Method == http.MethodPost {
		var err error
		if body, err = io.ReadAll(r.Body); err != nil {
			return // the client went away
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if q := r.URL.Query(); q.Has("uploads") || q.Has("uploadId") {
		b.multipart(w, r, key, body)
		return
	}
	old, exists := b.objects[key]
	switch r.Method {
	case http.MethodPut:
		if r.Header.Get("If-None-Match") == "*" && exists {
			refuse(w, http.StatusPreconditionFailed, "PreconditionFailed")
			return
		}
		if src := r.Header.Get("x-amz-copy-source"); src != "" {
			b.copy(w, r, src, key)
			return
		}
		if sum := r.Header.Get("x-amz-checksum-sha256"); sum != "" {
			got := sha256.Sum256(body)
			if base64.StdEncoding.EncodeToString(got[:]) != sum {
				refuse(w, http.StatusBadRequest, "BadDigest")
				return
			}
		}
		o := newObject(body, r.Header.Get("Content-Type"))
		b.objects[key] = o
		w.Header().Set("ETag", o.etag)
		w.WriteHeader(http.StatusOK)
	case http.MethodDelete:
		delete(b.objects, key)
		w.WriteHeader(http.StatusNoContent)
	case http.MethodGet, http.MethodHead:
		if !exists {
			refuse(w, http.StatusNotFound, "NoSuchKey")
			return
		}
		if m := r.Header.Get("If-Match"); m != "" && m != old.etag {
			refuse(w, http.StatusPreconditionFailed, "PreconditionFailed")
			return
		}
		h := w.Header()
		h.Set("ETag", old.etag)
		h.Set("Content-Type", old.contentType)
		if v := r.URL.Query().Get("response-content-type"); v != "" {
			h.Set("Content-Type", v)
		}
		if v := r.URL.Query().Get("response-content-disposition"); v != "" {
			h.Set("Content-Disposition", v)
		}
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(string(old.data)))
	default:
		refuse(w, http.StatusMethodNotAllowed, "MethodNotAllowed")
	}
}

// multipart handles a step of a multipart upload.
func (b *Bucket) multipart(w http.ResponseWriter, r *http.Request, key string, body []byte) {
	q := r.URL.Query()
	id := q.Get("uploadId")
	if r.Method == http.MethodPost && q.Has("uploads") {
		id = fmt.Sprintf("upload %d+/=", len(b.log)) // needs escaping
		b.uploads[id] = &multipart{key: key, contentType: r.Header.Get("Content-Type"), parts: map[int]object{}}
		_, _ = fmt.Fprintf(w, `<?xml version="1.0"?><InitiateMultipartUploadResult><UploadId>%s</UploadId></InitiateMultipartUploadResult>`, id)
		return
	}
	up := b.uploads[id]
	if up == nil || up.key != key {
		refuse(w, http.StatusNotFound, "NoSuchUpload")
		return
	}
	switch r.Method {
	case http.MethodPut:
		n, err := strconv.Atoi(q.Get("partNumber"))
		if err != nil || n < 1 || n > 10_000 {
			refuse(w, http.StatusBadRequest, "InvalidArgument")
			return
		}
		up.parts[n] = newObject(body, "")
		w.Header().Set("ETag", up.parts[n].etag)
	case http.MethodDelete:
		delete(b.uploads, id)
		w.WriteHeader(http.StatusNoContent)
	case http.MethodPost:
		var in struct {
			XMLName xml.Name `xml:"CompleteMultipartUpload"`
			Part    []struct {
				PartNumber int
				ETag       string
			}
		}
		if err := xml.Unmarshal(body, &in); err != nil || len(in.Part) == 0 {
			refuse(w, http.StatusBadRequest, "MalformedXML")
			return
		}
		var data []byte
		for i, p := range in.Part {
			got, ok := up.parts[p.PartNumber]
			switch {
			case !ok || got.etag != p.ETag:
				refuse(w, http.StatusBadRequest, "InvalidPart")
				return
			case i > 0 && p.PartNumber <= in.Part[i-1].PartNumber:
				refuse(w, http.StatusBadRequest, "InvalidPartOrder")
				return
			case i < len(in.Part)-1 && len(got.data) < minPartSize:
				refuse(w, http.StatusBadRequest, "EntityTooSmall")
				return
			}
			data = append(data, got.data...)
		}
		delete(b.uploads, id)
		b.objects[key] = newObject(data, up.contentType)
		_, _ = fmt.Fprintf(w, `<?xml version="1.0"?><CompleteMultipartUploadResult><ETag>%s</ETag></CompleteMultipartUploadResult>`, b.objects[key].etag)
	default:
		refuse(w, http.StatusMethodNotAllowed, "MethodNotAllowed")
	}
}

func (b *Bucket) copy(w http.ResponseWriter, r *http.Request, src, key string) {
	src, err := url.PathUnescape(src)
	from, ok := b.objects[strings.TrimPrefix(src, "/"+Name+"/")]
	if err != nil || !ok {
		refuse(w, http.StatusNotFound, "NoSuchKey")
		return
	}
	if m := r.Header.Get("x-amz-copy-source-if-match"); m != "" && m != from.etag {
		refuse(w, http.StatusPreconditionFailed, "PreconditionFailed")
		return
	}
	b.objects[key] = from
	w.Header().Set("Content-Type", "application/xml")
	_, _ = fmt.Fprintf(w, `<?xml version="1.0"?><CopyObjectResult><ETag>%s</ETag></CopyObjectResult>`, from.etag)
}

// verify returns why the signature of r is refused, or "".
func verify(r *http.Request) string {
	q := r.URL.Query()
	var credential, signed, sig, date string
	payload := "UNSIGNED-PAYLOAD"
	rawQuery := r.URL.RawQuery
	if q.Has("X-Amz-Signature") {
		if r.Header.Get("Authorization") != "" {
			return "OnlyOneAuthMechanismAllowed"
		}
		credential, signed, sig, date = q.Get("X-Amz-Credential"), q.Get("X-Amz-SignedHeaders"), q.Get("X-Amz-Signature"), q.Get("X-Amz-Date")
		at, err := time.Parse("20060102T150405Z", date)
		expires, err2 := strconv.Atoi(q.Get("X-Amz-Expires"))
		if err != nil || err2 != nil || expires < 1 || expires > 7*24*3600 {
			return "AuthorizationQueryParametersError"
		}
		if time.Since(at) > time.Duration(expires)*time.Second {
			return "ExpiredToken"
		}
		var kept []string
		for part := range strings.SplitSeq(rawQuery, "&") {
			if !strings.HasPrefix(part, "X-Amz-Signature=") {
				kept = append(kept, part)
			}
		}
		slices.Sort(kept)
		rawQuery = strings.Join(kept, "&")
	} else {
		fields, ok := strings.CutPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ")
		if !ok {
			return "AccessDenied"
		}
		for f := range strings.SplitSeq(fields, ", ") {
			k, v, _ := strings.Cut(f, "=")
			switch k {
			case "Credential":
				credential = v
			case "SignedHeaders":
				signed = v
			case "Signature":
				sig = v
			}
		}
		date, payload = r.Header.Get("x-amz-date"), r.Header.Get("x-amz-content-sha256")
	}
	parts := strings.Split(credential, "/")
	if len(parts) != 5 || parts[0] != AccessKey || parts[2] != Region || !strings.HasPrefix(date, parts[1]) {
		return "InvalidAccessKeyId"
	}
	names := strings.Split(signed, ";")
	for k := range r.Header {
		if k = strings.ToLower(k); strings.HasPrefix(k, "x-amz-") && !slices.Contains(names, k) {
			return "AccessDenied: unsigned header " + k
		}
	}
	var canon strings.Builder
	for _, n := range names {
		v := r.Header.Get(n)
		switch n {
		case "host":
			v = r.Host
		case "content-length":
			v = strconv.FormatInt(r.ContentLength, 10)
		}
		canon.WriteString(n + ":" + strings.TrimSpace(v) + "\n")
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{r.Method, r.URL.EscapedPath(), rawQuery, canon.String(), signed, payload}, "\n")))
	key := []byte("AWS4" + SecretKey)
	for _, s := range append(parts[1:5:5], strings.Join([]string{"AWS4-HMAC-SHA256", date, strings.Join(parts[1:], "/"), hex.EncodeToString(sum[:])}, "\n")) {
		m := hmac.New(sha256.New, key)
		m.Write([]byte(s))
		key = m.Sum(nil)
	}
	if hex.EncodeToString(key) != sig {
		return "SignatureDoesNotMatch"
	}
	return ""
}
