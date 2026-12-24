// SPDX-License-Identifier: Apache-2.0
package combine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

// maxFileLines is how many lines of a file Combine sends at most per request.
const maxFileLines = 500

// ListTags implements domain.RefComparer via GET /api/v1/repos/{repo}/tags.
func (a *Adapter) ListTags(ctx context.Context, repo string) ([]string, error) {
	var raw json.RawMessage
	if err := a.doJSON(ctx, http.MethodGet, repoPath(repo)+"/tags", nil, &raw); err != nil {
		return nil, err
	}
	var tags []*combinev1.RepoTag
	if bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
		var resp combinev1.ListRepoTagsResponse
		if err := decodeBody(raw, &resp); err != nil {
			return nil, err
		}
		tags = resp.GetTags()
	} else { // a bare array, as Combine sends it today
		var items []json.RawMessage
		if err := decodeBody(raw, &items); err != nil {
			return nil, err
		}
		for _, item := range items {
			t := &combinev1.RepoTag{}
			if err := svcclient.Decode(item, t); err != nil {
				return nil, fmt.Errorf("decode combine tag: %w", err)
			}
			tags = append(tags, t)
		}
	}
	names := make([]string, 0, len(tags))
	for _, t := range tags {
		names = append(names, t.GetName())
	}
	return names, nil
}

// ListAddedFiles implements domain.RefComparer via
// GET /api/v1/repos/{repo}/compare.
func (a *Adapter) ListAddedFiles(ctx context.Context, repo, base, head string) ([]string, error) {
	var resp combinev1.CompareRefsResponse
	q := url.Values{"base": {base}, "head": {head}, "mode": {"two_dot"}}
	if err := a.doJSON(ctx, http.MethodGet, repoPath(repo)+"/compare?"+q.Encode(), nil, &resp); err != nil {
		return nil, err
	}
	// Combine leaves files out when there are too many. The truncated flag
	// alone doesn't tell: it is also set when only hunks are missing.
	diff := resp.GetDiff()
	if diff == nil || int(diff.GetTotalFiles()) > len(diff.GetFiles()) {
		return nil, fmt.Errorf("%w: combine listed %d of the %d files changed from %s to %s",
			domain.ErrInvalidState, len(diff.GetFiles()), diff.GetTotalFiles(), base, head)
	}
	var paths []string
	for _, f := range diff.GetFiles() {
		if s := f.GetStatus(); s == "added" || s == "renamed" {
			paths = append(paths, f.GetPath())
		}
	}
	return paths, nil
}

// ReadFile implements domain.RefComparer via
// GET /api/v1/repos/{repo}/blobs/lines, a page of lines at a time.
func (a *Adapter) ReadFile(ctx context.Context, repo, ref, file string) ([]byte, error) {
	var out bytes.Buffer
	for start := 1; ; {
		var resp combinev1.ListFileLinesResponse
		q := url.Values{"ref": {ref}, "path": {file}, "start": {strconv.Itoa(start)}, "end": {strconv.Itoa(start + maxFileLines - 1)}}
		if err := a.doJSON(ctx, http.MethodGet, repoPath(repo)+"/blobs/lines?"+q.Encode(), nil, &resp); err != nil {
			return nil, err
		}
		if resp.GetIsBinary() {
			return nil, fmt.Errorf("%w: %s is a binary file", domain.ErrInvalidState, file)
		}
		for _, l := range resp.GetLines() {
			if l.GetTruncated() {
				return nil, fmt.Errorf("%w: line %d of %s is too long to read", domain.ErrInvalidState, l.GetLine(), file)
			}
			out.WriteString(strings.TrimSuffix(l.GetContent(), "\n") + "\n")
		}
		if resp.GetEof() {
			return out.Bytes(), nil
		}
		if len(resp.GetLines()) == 0 {
			return nil, fmt.Errorf("%w: combine sent no lines of %s from line %d on, but not its end", domain.ErrInvalidState, file, start)
		}
		start += len(resp.GetLines())
	}
}

var _ domain.RefComparer = (*Adapter)(nil)
