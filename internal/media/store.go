// SPDX-License-Identifier: Apache-2.0
package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ErrNotFound is returned for an object the store does not have.
var ErrNotFound = errors.New("media object not found")

// Object describes a stored object being served.
type Object struct {
	// Key is the object's storage key.
	Key string
	// ID is the attachment's ID; its ETag is derived from it, since an
	// attachment's bytes never change.
	ID          string
	Filename    string
	ContentType string
	ModTime     time.Time
	// Disposition is "" (inline) or DispositionAttachment.
	Disposition string
	// InlineSafe is whether the file is known to be what ContentType says, a picture
	// that a browser may show in place.
	InlineSafe bool
	// TTL is how long the URL that asks for the object stays valid.
	TTL time.Duration
}

// ETag is the strong entity tag of an object.
func (o Object) ETag() string { return `"` + o.ID + `"` }

// Store keeps the bytes of attachments.
type Store interface {
	// Put stores size bytes of r under key.
	Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) error
	// Open returns the object's bytes; ErrNotFound when there is none.
	Open(ctx context.Context, key string) (io.ReadCloser, error)
	// Delete removes the object; a missing one is no error.
	Delete(ctx context.Context, key string) error
	// Serve answers a GET or HEAD for o, honouring Range, If-Range and
	// If-None-Match.
	Serve(w http.ResponseWriter, r *http.Request, o Object)
}

// setHeaders sets the headers every media answer has.
func setHeaders(w http.ResponseWriter, o Object) {
	h := w.Header()
	ct := o.ContentType
	if ct == "" {
		ct = "application/octet-stream"
	}
	h.Set("Content-Type", ct)
	h.Set("ETag", o.ETag())
	h.Set("Accept-Ranges", "bytes")
	h.Set("Cache-Control", "private, max-age=300")
	// The file is untrusted: never run it as a page of Flow's origin.
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; media-src 'self'; img-src 'self'; style-src 'unsafe-inline'; sandbox")
	disp := "inline"
	if o.Disposition == DispositionAttachment {
		disp = DispositionAttachment
	}
	if o.Filename != "" {
		if v := mime.FormatMediaType(disp, map[string]string{"filename": o.Filename}); v != "" {
			disp = v
		}
	}
	h.Set("Content-Disposition", disp)
}

// etagMatches reports whether an If-None-Match or If-Range value names etag.
func etagMatches(header, etag string) bool {
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if part == "*" || strings.TrimPrefix(part, "W/") == etag {
			return true
		}
	}
	return false
}

// FSStore keeps objects as files below a root directory.
type FSStore struct {
	root string
}

// NewFSStore returns a store below root, creating it.
func NewFSStore(root string) (*FSStore, error) {
	if strings.TrimSpace(root) == "" {
		return nil, errors.New("media dir is empty")
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("create media dir: %w", err)
	}
	return &FSStore{root: root}, nil
}

// path is the file of key, refusing keys that leave the root.
func (s *FSStore) path(key string) (string, error) {
	clean := filepath.Clean("/" + key)
	if key == "" || clean == "/" || strings.Contains(key, "..") || strings.ContainsRune(key, 0) {
		return "", fmt.Errorf("bad media key %q", key)
	}
	return filepath.Join(s.root, filepath.FromSlash(clean)), nil
}

// Put writes the object to a temporary file and moves it into place.
func (s *FSStore) Put(_ context.Context, key string, r io.Reader, size int64, _ string) error {
	p, err := s.path(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return fmt.Errorf("create media dir: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".upload-*")
	if err != nil {
		return fmt.Errorf("create media file: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	n, err := io.Copy(tmp, r)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("write media file: %w", err)
	}
	if size >= 0 && n != size {
		return fmt.Errorf("write media file: got %d bytes, want %d", n, size)
	}
	if err := os.Rename(tmp.Name(), p); err != nil {
		return fmt.Errorf("store media file: %w", err)
	}
	return nil
}

// AcceptsUnknownSize reports that Put takes a body of unknown size (-1).
func (s *FSStore) AcceptsUnknownSize() bool { return true }

// Open opens the object's file.
func (s *FSStore) Open(_ context.Context, key string) (io.ReadCloser, error) {
	p, err := s.path(key)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	return f, err
}

// Delete removes the object's file.
func (s *FSStore) Delete(_ context.Context, key string) error {
	p, err := s.path(key)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("delete media file: %w", err)
	}
	return nil
}

// Serve answers with http.ServeContent, which handles Range, If-Range and
// If-None-Match against the ETag set here.
func (s *FSStore) Serve(w http.ResponseWriter, r *http.Request, o Object) {
	p, err := s.path(o.Key)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	f, err := os.Open(p)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	setHeaders(w, o)
	mod := o.ModTime
	if mod.IsZero() {
		mod = st.ModTime()
	}
	http.ServeContent(w, r, "", mod, f)
}
