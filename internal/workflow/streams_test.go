// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/media"
)

func TestVerifiedReader(t *testing.T) {
	const data = "0123456789"
	sum := sha256.Sum256([]byte(data))
	none := sha256.Sum256(nil)
	good, empty := hex.EncodeToString(sum[:]), hex.EncodeToString(none[:])
	broken, blocked := errors.New("broken"), errors.New("blocked")
	text := func(s string, then ...error) func() io.Reader {
		return func() io.Reader {
			if len(then) > 0 {
				return io.MultiReader(strings.NewReader(s), iotest.ErrReader(then[0]))
			}
			return strings.NewReader(s)
		}
	}
	for name, c := range map[string]struct {
		src   func() io.Reader
		size  int64
		sum   string
		ready error
		want  error
	}{
		"good":         {text(data), 10, good, nil, nil},
		"upper case":   {text(data), 10, strings.ToUpper(good), nil, nil},
		"empty":        {text(""), 0, empty, nil, nil},
		"other digest": {text(data), 10, empty, nil, errArtifactMismatch},
		"too short":    {text(data), 11, good, nil, errArtifactMismatch},
		"too long":     {text(data + "x"), 10, good, nil, errArtifactMismatch},
		"not so empty": {text("x"), 0, empty, nil, errArtifactMismatch},
		"fails":        {text("01234", broken), 10, good, nil, broken},
		"fails at end": {text(data, broken), 10, good, nil, broken},
		"not admitted": {text(data), 10, good, blocked, blocked},
	} {
		for how, wrap := range map[string]func(io.Reader) io.Reader{
			"whole": func(r io.Reader) io.Reader { return r }, "bytewise": iotest.OneByteReader, "eof with data": iotest.DataErrReader,
		} {
			t.Run(name+"/"+how, func(t *testing.T) {
				asked := 0
				v := newVerifiedReader(wrap(c.src()), c.size, c.sum, func() error { asked++; return c.ready })
				got, err := io.ReadAll(v)
				if !errors.Is(err, c.want) || c.want == nil && err != nil {
					t.Fatalf("err = %v, want %v", err, c.want)
				}
				if c.want == nil && (int64(len(got)) != c.size || asked != 1) {
					t.Errorf("read %q, asked %d times", got, asked)
				}
				// A wrong file is never passed on as a whole.
				if c.want != nil && c.size > 0 && int64(len(got)) >= c.size {
					t.Errorf("passed on %q", got)
				}
				if _, again := v.Read(make([]byte, 1)); c.want != nil && !errors.Is(again, c.want) || c.want == nil && again != io.EOF {
					t.Errorf("the next Read = %v", again)
				}
			})
		}
	}
}

// A file of unknown size is measured in memory if it is small, else in the media
// store, which doesn't keep it.
func TestMeasure(t *testing.T) {
	ctx := t.Context()
	f := newGateCardFixture(t)
	big := bytes.Repeat([]byte("0123456789abcdef"), measureMemory/16+1)
	check := func(data []byte) {
		t.Helper()
		r, n, done, err := f.svc.measure(ctx, io.MultiReader(bytes.NewReader(data)))
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r)
		if err != nil || n != int64(len(data)) || !bytes.Equal(got, data) {
			t.Errorf("measured %d, read %d, %v; want %d bytes", n, len(got), err, len(data))
		}
		done()
	}
	check(nil)
	check(big[:measureMemory])
	if _, _, _, err := f.svc.measure(ctx, bytes.NewReader(big)); !errors.Is(err, domain.ErrInvalidState) {
		t.Errorf("large, without a media store: %v", err)
	}

	store := media.NewDBStore(f.store)
	signer, err := media.NewSigner([]byte("test-secret"))
	if err != nil {
		t.Fatal(err)
	}
	keys := &keyStore{Store: store}
	f.svc.WithMedia(MediaConfig{Store: keys, Signer: signer})
	check(big)
	broken := errors.New("broken")
	if _, _, _, err := f.svc.measure(ctx, io.MultiReader(bytes.NewReader(big), iotest.ErrReader(broken))); !errors.Is(err, broken) {
		t.Errorf("a source that fails: %v", err)
	}
	if len(keys.put) != 2 {
		t.Errorf("stored %v", keys.put)
	}
	for _, k := range keys.put {
		if _, err := store.Open(ctx, k); !errors.Is(err, media.ErrNotFound) {
			t.Errorf("%s is still there: %v", k, err)
		}
	}
}

// keyStore notes the keys of what is stored.
type keyStore struct {
	media.Store
	put []string
}

func (s *keyStore) Put(ctx context.Context, key string, r io.Reader, size int64, ct string) error {
	s.put = append(s.put, key)
	return s.Store.Put(ctx, key, r, size, ct)
}
