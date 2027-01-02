// SPDX-License-Identifier: Apache-2.0
package media

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// uploadPartSize is how much of a file of unknown size is in memory at a time. S3
	// takes no smaller parts than 5 MiB, but for the last.
	uploadPartSize = 8 << 20
	// maxUploadParts is how many parts S3 takes.
	maxUploadParts = 10_000
	// abortTimeout bounds giving up a multipart upload.
	abortTimeout = 30 * time.Second
)

// putUnsized uploads r, whose size isn't known: in one request if it fits into one
// part, else as a multipart upload. The object only appears once r ended without an
// error.
func (s *S3Store) putUnsized(ctx context.Context, key string, r io.Reader, contentType string) error {
	var buf bytes.Buffer
	last, err := readPart(&buf, r)
	if err != nil {
		return fmt.Errorf("media s3: read %s: %w", key, err)
	}
	if last {
		return s.Put(ctx, key, bytes.NewReader(buf.Bytes()), int64(buf.Len()), contentType)
	}
	id, err := s.createMultipart(ctx, key, contentType)
	if err != nil {
		return err
	}
	if err := s.putParts(ctx, key, id, &buf, r); err != nil {
		// Parts take up space until the upload is aborted.
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), abortTimeout)
		defer cancel()
		_, _, aerr := s.multipart(clean, http.MethodDelete, key, url.Values{"uploadId": {id}}, nil, "")
		return errors.Join(err, aerr)
	}
	return nil
}

// readPart reads the next part of r into buf, and reports whether it is the last.
func readPart(buf *bytes.Buffer, r io.Reader) (last bool, err error) {
	buf.Reset()
	_, err = io.CopyN(buf, r, uploadPartSize)
	if errors.Is(err, io.EOF) {
		return true, nil
	}
	return false, err
}

type completedPart struct {
	PartNumber int
	ETag       string
}

// putParts uploads buf and then the rest of r, and completes the upload.
func (s *S3Store) putParts(ctx context.Context, key, id string, buf *bytes.Buffer, r io.Reader) error {
	var done struct {
		XMLName xml.Name        `xml:"CompleteMultipartUpload"`
		Part    []completedPart `xml:"Part"`
	}
	for last := false; ; {
		if buf.Len() > 0 {
			n := len(done.Part) + 1
			if n > maxUploadParts {
				return fmt.Errorf("media s3: put %s: more than %d parts", key, maxUploadParts)
			}
			h, _, err := s.multipart(ctx, http.MethodPut, key, url.Values{"partNumber": {strconv.Itoa(n)}, "uploadId": {id}}, buf.Bytes(), "")
			if err != nil {
				return err
			}
			etag := h.Get("ETag")
			if etag == "" {
				return fmt.Errorf("media s3: put %s: part %d has no ETag", key, n)
			}
			done.Part = append(done.Part, completedPart{n, etag})
		}
		if last {
			break
		}
		var err error
		if last, err = readPart(buf, r); err != nil {
			return fmt.Errorf("media s3: read %s: %w", key, err)
		}
	}
	list, err := xml.Marshal(done)
	if err != nil {
		return fmt.Errorf("media s3: put %s: %w", key, err)
	}
	_, body, err := s.multipart(ctx, http.MethodPost, key, url.Values{"uploadId": {id}}, list, "application/xml")
	if err != nil {
		return err
	}
	// S3 answers 200 before it is done, so the body has the outcome.
	var result struct{ XMLName xml.Name }
	if err := xml.Unmarshal(bytes.TrimSpace(body), &result); err != nil || result.XMLName.Local != "CompleteMultipartUploadResult" {
		return fmt.Errorf("media s3: put %s: not confirmed: %s", key, excerpt(body))
	}
	return nil
}

func (s *S3Store) createMultipart(ctx context.Context, key, contentType string) (id string, err error) {
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	_, body, err := s.multipart(ctx, http.MethodPost, key, url.Values{"uploads": {""}}, nil, contentType)
	if err != nil {
		return "", err
	}
	var out struct {
		UploadID string `xml:"UploadId"`
	}
	if err := xml.Unmarshal(bytes.TrimSpace(body), &out); err != nil || out.UploadID == "" {
		return "", fmt.Errorf("media s3: put %s: no upload ID: %s", key, excerpt(body))
	}
	return out.UploadID, nil
}

// multipart sends one request of a multipart upload.
func (s *S3Store) multipart(ctx context.Context, method, key string, query url.Values, body []byte, contentType string) (http.Header, []byte, error) {
	req, err := s.request(ctx, method, key, bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	// S3 wants spaces as %20.
	req.URL.RawQuery = strings.ReplaceAll(query.Encode(), "+", "%20")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := s.do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("media s3: put %s: %w", key, err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, nil, fmt.Errorf("media s3: put %s: HTTP %d: %s", key, resp.StatusCode, excerpt(out))
	}
	if err != nil {
		return nil, nil, fmt.Errorf("media s3: put %s: %w", key, err)
	}
	return resp.Header, out, nil
}

// excerpt is the start of an answer, for an error.
func excerpt(body []byte) string {
	return strings.TrimSpace(string(body[:min(len(body), 1024)]))
}
