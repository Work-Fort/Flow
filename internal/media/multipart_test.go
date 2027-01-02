// SPDX-License-Identifier: Apache-2.0
package media_test

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Work-Fort/Flow/internal/media"
	"github.com/Work-Fort/Flow/internal/media/s3test"
)

// TestS3PutUnknownSize checks uploads whose size isn't known: what comes back, and
// that one that fails leaves neither an object nor parts.
func TestS3PutUnknownSize(t *testing.T) {
	t.Parallel()
	const part = 8 << 20
	for name, c := range map[string]struct {
		size, requests int
	}{
		"empty":          {0, 1},
		"small":          {5, 1},
		"one part":       {part, 3}, // its end is only known after it
		"part and a bit": {part + 1, 4},
		"two parts":      {2 * part, 4},
		"three parts":    {2*part + 100, 5},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := s3test.New(t)
			s := directStore(t, b)
			data := strings.Repeat("0123456789abcdef!", c.size/17+1)[:c.size]
			if err := s.Put(t.Context(), "flow/blobs/a", io.MultiReader(strings.NewReader(data)), -1, "text/plain"); err != nil {
				t.Fatal(err)
			}
			if got := len(b.Requests()); got != c.requests {
				t.Errorf("%d requests, want %d", got, c.requests)
			}
			r, err := s.Open(t.Context(), "flow/blobs/a")
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			if got, err := io.ReadAll(r); err != nil || string(got) != data {
				t.Errorf("stored %d bytes, %v; want %d", len(got), err, len(data))
			}
			if n := b.Unfinished(); n != 0 {
				t.Errorf("%d unfinished uploads", n)
			}
		})
	}

	broken := errors.New("broken")
	big := func() io.Reader { return strings.NewReader(strings.Repeat("x", 2*part+1)) }
	multipart := func(method string) func(s3test.Request) int {
		return func(r s3test.Request) int {
			if r.Multipart && r.Method == method {
				return http.StatusInternalServerError
			}
			return 0
		}
	}
	for name, c := range map[string]struct {
		body io.Reader
		fail func(s3test.Request) int
		want error
	}{
		"source fails early":  {io.MultiReader(strings.NewReader("abc"), iotest.ErrReader(broken)), nil, broken},
		"source fails late":   {io.MultiReader(big(), iotest.ErrReader(broken)), nil, broken},
		"part is refused":     {big(), multipart(http.MethodPut), nil},
		"start is refused":    {big(), multipart(http.MethodPost), nil},
		"complete is refused": {big(), nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := s3test.New(t)
			if name == "complete is refused" {
				posts := 0
				c.fail = func(r s3test.Request) int {
					if r.Method == http.MethodPost {
						if posts++; posts == 2 {
							return http.StatusInternalServerError
						}
					}
					return 0
				}
			}
			b.Fail(c.fail)
			err := directStore(t, b).Put(t.Context(), "flow/blobs/a", c.body, -1, "")
			if err == nil || c.want != nil && !errors.Is(err, c.want) {
				t.Errorf("Put = %v", err)
			}
			if keys := b.Keys(""); len(keys) != 0 || b.Unfinished() != 0 {
				t.Errorf("left: %v and %d uploads", keys, b.Unfinished())
			}
		})
	}
}

var _ media.Store = (*media.S3Store)(nil)
