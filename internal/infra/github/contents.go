// SPDX-License-Identifier: Apache-2.0
package github

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
)

// maxDirEntries is how many entries of a directory GitHub lists at most; it
// leaves out the rest without saying so.
const maxDirEntries = 1000

// ListTags implements domain.RepoReader via GET /repos/{owner}/{repo}/tags.
func (a *Adapter) ListTags(ctx context.Context, repo string) ([]string, error) {
	rp, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	type tag struct {
		Name string `json:"name"`
	}
	tags, err := listPages(ctx, a, rp+"/tags", func(p *[]tag) []tag { return *p })
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(tags))
	for _, t := range tags {
		names = append(names, t.Name)
	}
	return names, nil
}

// ListFiles implements domain.RepoReader via
// GET /repos/{owner}/{repo}/contents/{dir}.
func (a *Adapter) ListFiles(ctx context.Context, repo, ref, dir string) ([]string, error) {
	path, err := contentsPath(repo, ref, dir)
	if err != nil {
		return nil, err
	}
	var entries []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	}
	if err := a.doJSON(ctx, http.MethodGet, path, nil, &entries); err != nil {
		return nil, err
	}
	if len(entries) >= maxDirEntries {
		return nil, fmt.Errorf("%w: %s has too many entries to list", domain.ErrInvalidState, dir)
	}
	var names []string
	for _, e := range entries {
		if e.Type == "file" {
			names = append(names, e.Name)
		}
	}
	return names, nil
}

// ReadFile implements domain.RepoReader via
// GET /repos/{owner}/{repo}/contents/{path}.
func (a *Adapter) ReadFile(ctx context.Context, repo, ref, file string) ([]byte, error) {
	path, err := contentsPath(repo, ref, file)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
	}
	if err := a.doJSON(ctx, http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	// GitHub leaves out the content of files above 1 MB.
	if resp.Encoding != "base64" {
		return nil, fmt.Errorf("%w: github sent no content for %s (encoding %q)", domain.ErrInvalidState, file, resp.Encoding)
	}
	b, err := base64.StdEncoding.DecodeString(resp.Content) // ignores line breaks
	if err != nil {
		return nil, fmt.Errorf("decode github content of %s: %w", file, err)
	}
	return b, nil
}

func contentsPath(repo, ref, path string) (string, error) {
	rp, err := repoPath(repo)
	if err != nil {
		return "", err
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return rp + "/contents/" + strings.Join(parts, "/") + "?ref=" + url.QueryEscape(ref), nil
}

var _ domain.RepoReader = (*Adapter)(nil)
