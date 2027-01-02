// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/media"
)

// errArtifactMismatch means a file isn't the one that was announced.
var errArtifactMismatch = errors.New("the file does not match its size or sha256")

// verifiedReader passes on a file of a known size and sha256. It holds the last bytes
// back until the whole file was checked and ready agreed, and fails instead. Whoever
// reads it with the size in hand, such as an HTTP upload with a Content-Length, can
// then never complete a wrong file.
type verifiedReader struct {
	r     io.Reader
	left  int64
	sum   hash.Hash
	want  string
	ready func() error
	// err is what every further Read returns.
	err error
}

func newVerifiedReader(r io.Reader, size int64, sha256Hex string, ready func() error) *verifiedReader {
	return &verifiedReader{r: r, left: size, sum: sha256.New(), want: sha256Hex, ready: ready}
}

func (v *verifiedReader) Read(p []byte) (int, error) {
	if v.err != nil {
		return 0, v.err
	}
	if len(p) == 0 {
		return 0, nil
	}
	n := 0
	if v.left > 0 {
		var err error
		n, err = v.r.Read(p[:min(int64(len(p)), v.left)])
		v.sum.Write(p[:n])
		v.left -= int64(n)
		if v.left > 0 {
			if errors.Is(err, io.EOF) {
				err = fmt.Errorf("%w: %d bytes are missing", errArtifactMismatch, v.left)
			}
			v.err = err
			return n, err
		}
	}
	if v.err = v.finish(); v.err != nil {
		return 0, v.err
	}
	v.err = io.EOF
	if n == 0 {
		return 0, io.EOF
	}
	return n, nil
}

func (v *verifiedReader) finish() error {
	switch _, err := io.ReadFull(v.r, make([]byte, 1)); {
	case err == nil:
		return fmt.Errorf("%w: it is longer", errArtifactMismatch)
	case !errors.Is(err, io.EOF):
		return err
	}
	if !strings.EqualFold(hex.EncodeToString(v.sum.Sum(nil)), v.want) {
		return errArtifactMismatch
	}
	return v.ready()
}

// measureMemory is how much of a file of unknown size Flow keeps in memory.
const measureMemory = 1 << 20

// measure finds the size of r and returns its bytes to read again. A small file stays
// in memory; a larger one goes through the media store, never through a local disk.
// The caller calls done after reading.
func (s *Service) measure(ctx context.Context, r io.Reader) (body io.Reader, size int64, done func(), err error) {
	var buf bytes.Buffer
	n, err := io.Copy(&buf, io.LimitReader(r, measureMemory+1))
	if err != nil {
		return nil, 0, nil, err
	}
	if n <= measureMemory {
		return &buf, n, func() {}, nil
	}
	if s.media == nil {
		return nil, 0, nil, fmt.Errorf("%w: the file is larger than %d bytes and its size isn't known, and Flow has no media store to keep it in meanwhile",
			domain.ErrInvalidState, measureMemory)
	}
	key := transitPrefix + longID("tmp")
	// Queued first: the file is deleted also after a crash.
	if err := s.store.QueueObjectDeletion(ctx, domain.ObjectDeletion{StorageKey: key, NotBefore: s.media.Signer.Now().Add(storeIntent)}); err != nil {
		return nil, 0, nil, err
	}
	drop := func() { s.dropObject(ctx, key, "") }
	n, err = s.putMedia(ctx, key, io.MultiReader(&buf, r), -1, media.MaxDirectBytes, "application/octet-stream")
	if err != nil {
		drop()
		return nil, 0, nil, err
	}
	stored, err := s.media.Store.Open(ctx, key)
	if err != nil {
		drop()
		return nil, 0, nil, err
	}
	return stored, n, func() {
		_ = stored.Close()
		drop()
	}, nil
}
