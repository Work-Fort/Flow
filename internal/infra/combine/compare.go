// SPDX-License-Identifier: Apache-2.0
package combine

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
)

const uploadPack = "git-upload-pack"

// CompareBranch reports whether branch has commits that base lacks.
//
// Combine's REST API cannot list or compare branches, so this asks its Git
// endpoint: the ref advertisement tells which branches exist, and the start of
// a shallow fetch that excludes base tells whether any commits are left.
func (a *Adapter) CompareBranch(ctx context.Context, repo, branch, base string) (*domain.BranchComparison, error) {
	refs, caps, err := a.listRefs(ctx, repo)
	if err != nil {
		return nil, err
	}
	tip, branchOK := refs["refs/heads/"+branch]
	baseTip, baseOK := refs["refs/heads/"+base]
	res := &domain.BranchComparison{BranchExists: branchOK, BaseExists: baseOK, Tip: tip}
	if !branchOK || !baseOK || tip == baseTip {
		return res, nil
	}
	if !slices.Contains(caps, "deepen-not") {
		return nil, errors.New("combine's Git endpoint does not support deepen-not")
	}
	res.HasNewCommits, err = a.hasCommitsBeyond(ctx, repo, tip, base)
	if err != nil {
		return nil, err
	}
	return res, nil
}

// BranchTip returns the commit branch points at.
func (a *Adapter) BranchTip(ctx context.Context, repo, branch string) (string, error) {
	refs, _, err := a.listRefs(ctx, repo)
	if err != nil {
		return "", err
	}
	tip, ok := refs["refs/heads/"+branch]
	if !ok {
		return "", fmt.Errorf("%w: branch %q of combine repository %q", domain.ErrNotFound, branch, repo)
	}
	return tip, nil
}

// BranchContains reports whether commit is the tip of branch or in its
// history. A commit that Combine does not have is not contained.
func (a *Adapter) BranchContains(ctx context.Context, repo, branch, commit string) (bool, error) {
	refs, caps, err := a.listRefs(ctx, repo)
	if err != nil {
		return false, err
	}
	tip, ok := refs["refs/heads/"+branch]
	if !ok {
		return false, fmt.Errorf("%w: branch %q of combine repository %q", domain.ErrNotFound, branch, repo)
	}
	commit = strings.ToLower(strings.TrimSpace(commit))
	if commit == "" {
		return false, errors.New("no commit to look for")
	}
	if strings.EqualFold(tip, commit) {
		return true, nil
	}
	if !slices.Contains(caps, "deepen-not") {
		return false, errors.New("combine's Git endpoint does not support deepen-not")
	}
	// The commit is contained when it has nothing beyond the branch.
	beyond, err := a.hasCommitsBeyond(ctx, repo, commit, branch)
	if errors.Is(err, errCombineRefused) {
		return false, nil // Combine does not have the commit
	}
	if err != nil {
		return false, err
	}
	return !beyond, nil
}

// listRefs reads the Git protocol v0 ref advertisement.
func (a *Adapter) listRefs(ctx context.Context, repo string) (refs map[string]string, caps []string, err error) {
	body, err := a.doGit(ctx, http.MethodGet, gitPath(repo)+"/info/refs?service="+uploadPack, nil)
	if err != nil {
		return nil, nil, err
	}
	defer body.Close()

	r := bufio.NewReader(body)
	if line, err := readPktLine(r); err != nil {
		return nil, nil, fmt.Errorf("read combine refs: %w", err)
	} else if line != "# service="+uploadPack {
		return nil, nil, errors.New("read combine refs: not a Git ref advertisement")
	}
	if _, err := readPktLine(r); !errors.Is(err, errFlush) {
		return nil, nil, errors.New("read combine refs: malformed advertisement")
	}
	refs = map[string]string{}
	for {
		line, err := readPktLine(r)
		if errors.Is(err, errFlush) {
			return refs, caps, nil
		}
		if err != nil {
			return nil, nil, fmt.Errorf("read combine refs: %w", err)
		}
		line, c, hasCaps := strings.Cut(line, "\x00")
		if hasCaps {
			caps = strings.Fields(c)
		}
		if oid, name, ok := strings.Cut(line, " "); ok {
			refs[name] = oid
		}
	}
}

// hasCommitsBeyond reports whether tip has commits that base lacks.
//
// It asks for a fetch of tip that excludes base's history and reads only the
// list of shallow commits, before any pack is built. Git has to walk
// "tip --not base" for that list, so the answer is exact. Counting what an
// ordinary fetch would send is not: with the bitmap settings Combine uses, a
// pack may hold commits the client already has. When nothing is left, Git
// ends the reply without sending anything.
func (a *Adapter) hasCommitsBeyond(ctx context.Context, repo, tip, base string) (bool, error) {
	var req bytes.Buffer
	writePktLine(&req, "want "+tip+" deepen-not agent=flow\n")
	writePktLine(&req, "deepen-not refs/heads/"+base+"\n")
	req.WriteString("0000")

	body, err := a.doGit(ctx, http.MethodPost, gitPath(repo)+"/"+uploadPack, &req)
	if err != nil {
		return false, err
	}
	defer body.Close()

	r := bufio.NewReader(body)
	if _, err := r.Peek(1); errors.Is(err, io.EOF) {
		return false, nil
	}
	for {
		line, err := readPktLine(r)
		if errors.Is(err, errFlush) {
			return true, nil
		}
		if err != nil {
			return false, fmt.Errorf("read combine shallow list: %w", err)
		}
		if !strings.HasPrefix(line, "shallow ") {
			return false, fmt.Errorf("%w: %s", errCombineRefused, line)
		}
	}
}

// doGit calls Combine's Git smart HTTP endpoint. The caller closes the body.
func (a *Adapter) doGit(ctx context.Context, method, path string, body io.Reader) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, method, a.baseURL+path, body)
	if err != nil {
		return nil, fmt.Errorf("create combine git request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/x-"+uploadPack+"-request")
		req.Header.Set("Accept", "application/x-"+uploadPack+"-result")
	}
	if err := a.authorize(req); err != nil {
		return nil, err
	}
	resp, err := a.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", domain.ErrRuntimeUnavailable, err)
	}
	if resp.StatusCode == http.StatusOK {
		return resp.Body, nil
	}
	resp.Body.Close()
	err = fmt.Errorf("combine git HTTP %d", resp.StatusCode)
	switch resp.StatusCode {
	case http.StatusNotFound:
		return nil, fmt.Errorf("%w: %w", domain.ErrNotFound, err)
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, fmt.Errorf("%w: %w", domain.ErrPermissionDenied, err)
	}
	return nil, err
}

func gitPath(repo string) string {
	parts := strings.Split(strings.Trim(strings.TrimSuffix(strings.TrimSpace(repo), ".git"), "/"), "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return "/" + strings.Join(parts, "/") + ".git"
}

var errCombineRefused = errors.New("combine refused to compare branches")

var errFlush = errors.New("flush packet")

// readPktLine reads one Git pkt-line without its trailing newline. A flush
// packet is reported as errFlush.
func readPktLine(r io.Reader) (string, error) {
	var size [4]byte
	if _, err := io.ReadFull(r, size[:]); err != nil {
		return "", err
	}
	n, err := strconv.ParseUint(string(size[:]), 16, 16)
	if err != nil {
		return "", fmt.Errorf("bad packet length %q", size)
	}
	if n == 0 {
		return "", errFlush
	}
	if n < 4 {
		return "", fmt.Errorf("bad packet length %d", n)
	}
	buf := make([]byte, n-4)
	if _, err := io.ReadFull(r, buf); err != nil {
		return "", err
	}
	return strings.TrimSuffix(string(buf), "\n"), nil
}

func writePktLine(b *bytes.Buffer, s string) {
	fmt.Fprintf(b, "%04x%s", len(s)+4, s)
}

var _ domain.BranchComparer = (*Adapter)(nil)
