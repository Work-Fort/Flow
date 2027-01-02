// SPDX-License-Identifier: Apache-2.0
package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/Work-Fort/Flow/internal/domain"
)

// DBStore keeps objects in Flow's database, for installations that have neither a
// bucket nor a disk of their own for files.
type DBStore struct{ db domain.MediaObjectStore }

// NewDBStore returns a store on db.
func NewDBStore(db domain.MediaObjectStore) *DBStore { return &DBStore{db: db} }

// AcceptsUnknownSize reports that Put takes a body of unknown size (-1).
func (s *DBStore) AcceptsUnknownSize() bool { return true }

// Put stores the object part by part. It can only be read once it is complete.
func (s *DBStore) Put(ctx context.Context, key string, r io.Reader, size int64, _ string) error {
	if key == "" {
		return errors.New("bad media key")
	}
	if err := s.db.BeginMediaObject(ctx, key); err != nil {
		return err
	}
	total, err := s.putParts(ctx, key, r)
	if err == nil && size >= 0 && total != size {
		err = fmt.Errorf("store media: got %d bytes, want %d", total, size)
	}
	if err == nil {
		err = s.db.FinishMediaObject(ctx, key, total)
	}
	if err != nil {
		return errors.Join(err, s.db.DeleteMediaObject(context.WithoutCancel(ctx), key))
	}
	return nil
}

func (s *DBStore) putParts(ctx context.Context, key string, r io.Reader) (total int64, err error) {
	buf := make([]byte, domain.MediaPartSize)
	for seq := int64(0); ; seq++ {
		n, err := io.ReadFull(r, buf)
		if n > 0 {
			if err := s.db.AppendMediaPart(ctx, key, seq, buf[:n]); err != nil {
				return total, err
			}
			total += int64(n)
		}
		switch {
		case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
			return total, nil
		case err != nil:
			return total, fmt.Errorf("read media: %w", err)
		}
	}
}

// Open returns the object's bytes.
func (s *DBStore) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	return s.open(ctx, key)
}

func (s *DBStore) open(ctx context.Context, key string) (*dbObject, error) {
	size, err := s.db.MediaObjectSize(ctx, key)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &dbObject{ctx: ctx, db: s.db, key: key, size: size, seq: -1}, nil
}

// Delete removes the object.
func (s *DBStore) Delete(ctx context.Context, key string) error {
	return s.db.DeleteMediaObject(ctx, key)
}

// Serve answers with http.ServeContent, as FSStore does.
func (s *DBStore) Serve(w http.ResponseWriter, r *http.Request, o Object) {
	f, err := s.open(r.Context(), o.Key)
	if errors.Is(err, ErrNotFound) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "media unavailable", http.StatusBadGateway)
		return
	}
	setHeaders(w, o)
	http.ServeContent(w, r, "", o.ModTime, f)
}

// dbObject reads an object for as long as the request that opened it lasts.
type dbObject struct {
	ctx  context.Context
	db   domain.MediaObjectStore
	key  string
	size int64
	pos  int64
	// part is part seq, the last one that was read.
	part []byte
	seq  int64
}

func (o *dbObject) Read(p []byte) (int, error) {
	if o.pos >= o.size {
		return 0, io.EOF
	}
	if seq := o.pos / domain.MediaPartSize; seq != o.seq {
		part, err := o.db.ReadMediaPart(o.ctx, o.key, seq)
		if err != nil {
			return 0, err
		}
		o.part, o.seq = part, seq
	}
	at := o.pos % domain.MediaPartSize
	if at >= int64(len(o.part)) {
		return 0, io.ErrUnexpectedEOF
	}
	n := copy(p, o.part[at:])
	o.pos += int64(n)
	return n, nil
}

func (o *dbObject) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		offset += o.pos
	case io.SeekEnd:
		offset += o.size
	}
	if offset < 0 {
		return 0, errors.New("seek before the start of the media")
	}
	o.pos = offset
	return offset, nil
}

func (o *dbObject) Close() error { return nil }
