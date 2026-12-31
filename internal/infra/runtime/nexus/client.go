// SPDX-License-Identifier: Apache-2.0
package nexus

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

type transportError struct {
	err error
}

func (e transportError) Error() string { return e.err.Error() }
func (e transportError) Unwrap() error { return e.err }

// isPlacementSkip returns true when err means the target Nexus node is
// unreachable or has VM/Drive runtime endpoints disabled (404 / 503).
func isPlacementSkip(err error) bool {
	return isOutage(err) || errors.Is(err, domain.ErrNotFound)
}

// isOutage reports whether Nexus gave no answer, or said that it is unavailable.
// What the request was for may have happened all the same.
func isOutage(err error) bool {
	var te transportError
	return errors.As(err, &te) || errors.Is(err, domain.ErrRuntimeUnavailable)
}

func (d *Driver) bearerToken() string {
	if d.cfg.TokenFile != "" {
		if b, err := os.ReadFile(d.cfg.TokenFile); err == nil {
			if tok := strings.TrimSpace(string(b)); tok != "" {
				return tok
			}
		}
	}
	return d.cfg.ServiceToken
}

func nodeURL(nodeBase, path string) string {
	return strings.TrimRight(nodeBase, "/") + path
}

func (d *Driver) do(req *http.Request) (*http.Response, error) {
	return d.doWith(d.http, req)
}

func (d *Driver) doWith(client *http.Client, req *http.Request) (*http.Response, error) {
	tok := d.bearerToken()
	if tok == "" && d.cfg.TokenFile != "" {
		return nil, fmt.Errorf("%w: the file of the Nexus key can't be read or is empty", domain.ErrRuntimeUnavailable)
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	return client.Do(req)
}

// vmQuotaDetail is how Nexus words a refusal at its max_vms limit. Nexus
// answers 403 for it, as it does for real permission errors, so only the
// detail tells them apart.
const vmQuotaDetail = "vm count quota exceeded"

// How Nexus refuses to create or start a VM on a node that is short of
// memory: 503 with this code. Nexus v0.54 to v0.56 send no code, only a detail
// that starts with nodeFullDetail. Any other 503 means that Nexus is down.
const (
	nodeFullCode   = "insufficient_capacity"
	nodeFullDetail = "insufficient capacity"
)

// isNodeFull reports whether body, of a 503 answer, says that the node has no
// room for the VM.
func isNodeFull(body []byte) bool {
	var p struct {
		Code   string `json:"code"`
		Detail string `json:"detail"`
	}
	if json.Unmarshal(body, &p) != nil {
		return false
	}
	return p.Code == nodeFullCode || strings.HasPrefix(strings.ToLower(strings.TrimSpace(p.Detail)), nodeFullDetail)
}

// httpStatusError keeps the HTTP status of a failed Nexus call next to the
// domain-aware error, for callers that read a status in their own way (such
// as a remote device attach on VM create).
type httpStatusError struct {
	code int
	// problem is the "code" of the problem document, if Nexus sent one.
	problem string
	err     error
}

func (e httpStatusError) Error() string { return e.err.Error() }
func (e httpStatusError) Unwrap() error { return e.err }

// statusCode returns the HTTP status of a failed Nexus call, or 0.
func statusCode(err error) int {
	var se httpStatusError
	if errors.As(err, &se) {
		return se.code
	}
	return 0
}

// problemCode returns the "code" that Nexus sent with a failed call, or "".
func problemCode(err error) string {
	var se httpStatusError
	if errors.As(err, &se) {
		return se.problem
	}
	return ""
}

// statusErr maps a non-2xx response to a domain-aware error.
func (d *Driver) statusErr(resp *http.Response) error {
	const maxBody = 4096
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	var p struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(body, &p) // not every answer is a problem document
	return httpStatusError{code: resp.StatusCode, problem: p.Code, err: statusErrBody(resp, body)}
}

func statusErrBody(resp *http.Response, body []byte) error {
	bodyStr := strings.TrimSpace(string(body))
	if strings.Contains(strings.ToLower(bodyStr), vmQuotaDetail) {
		return fmt.Errorf("nexus http %d: %s: %w", resp.StatusCode, bodyStr, domain.ErrWorkerCapacity)
	}
	switch resp.StatusCode {
	case http.StatusBadRequest:
		return fmt.Errorf("nexus rejected: %s: %w", bodyStr, domain.ErrValidation)
	case http.StatusNotFound:
		return fmt.Errorf("nexus not found: %s: %w", bodyStr, domain.ErrNotFound)
	case http.StatusConflict:
		return fmt.Errorf("nexus conflict: %s: %w", bodyStr, domain.ErrInvalidState)
	case http.StatusServiceUnavailable:
		if isNodeFull(body) {
			return fmt.Errorf("nexus http %d: %s: %w", resp.StatusCode, bodyStr, domain.ErrWorkerCapacity)
		}
		return fmt.Errorf("nexus unavailable: %s: %w", bodyStr, domain.ErrRuntimeUnavailable)
	default:
		return fmt.Errorf("nexus http %d: %s", resp.StatusCode, bodyStr)
	}
}

func (d *Driver) getJSONOn(ctx context.Context, nodeBase, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, nodeURL(nodeBase, path), nil)
	if err != nil {
		return err
	}
	resp, err := d.do(req)
	if err != nil {
		return fmt.Errorf("nexus get %s: %w", path, transportError{err: err})
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return d.statusErr(resp)
	}
	if out == nil {
		return nil
	}
	return decodeAnswer(resp.Body, out)
}

func (d *Driver) postJSONOn(ctx context.Context, nodeBase, path string, body, out any) error {
	return d.postJSONWith(ctx, d.http, nodeBase, path, body, out)
}

func (d *Driver) patchJSONOn(ctx context.Context, nodeBase, path string, body, out any) error {
	return d.sendJSONWith(ctx, d.http, http.MethodPatch, nodeBase, path, body, out)
}

func (d *Driver) postJSONWith(ctx context.Context, client *http.Client, nodeBase, path string, body, out any) error {
	return d.sendJSONWith(ctx, client, http.MethodPost, nodeBase, path, body, out)
}

func (d *Driver) sendJSONWith(ctx context.Context, client *http.Client, method, nodeBase, path string, body, out any) error {
	verb := strings.ToLower(method)
	var rdr io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("nexus %s %s: marshal: %w", verb, path, err)
		}
		rdr = bytes.NewReader(buf)
	}
	req, err := http.NewRequestWithContext(ctx, method, nodeURL(nodeBase, path), rdr)
	if err != nil {
		return err
	}
	if rdr != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := d.doWith(client, req)
	if err != nil {
		return fmt.Errorf("nexus %s %s: %w", verb, path, transportError{err: err})
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return d.statusErr(resp)
	}
	if out == nil {
		return nil
	}
	return decodeAnswer(resp.Body, out)
}

// maxAnswer bounds an answer of Nexus.
const maxAnswer = 8 << 20

// decodeAnswer reads an answer of Nexus, normally a Proto message.
func decodeAnswer(r io.Reader, out any) error {
	data, err := io.ReadAll(io.LimitReader(r, maxAnswer))
	if err != nil {
		return fmt.Errorf("read the answer of nexus: %w", transportError{err: err})
	}
	return svcclient.Decode(data, out)
}

func (d *Driver) deleteOn(ctx context.Context, nodeBase, path string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, nodeURL(nodeBase, path), nil)
	if err != nil {
		return err
	}
	resp, err := d.do(req)
	if err != nil {
		return fmt.Errorf("nexus delete %s: %w", path, transportError{err: err})
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return d.statusErr(resp)
	}
	return nil
}

func (d *Driver) primaryNode() string {
	if nodes := d.nodeList(); len(nodes) > 0 { // read once: the settings may change
		return nodes[0]
	}
	return d.cfg.BaseURL
}

func (d *Driver) getJSON(ctx context.Context, path string, out any) error {
	return d.getJSONOn(ctx, d.primaryNode(), path, out)
}

func (d *Driver) postJSON(ctx context.Context, path string, body, out any) error {
	return d.postJSONOn(ctx, d.primaryNode(), path, body, out)
}

func (d *Driver) delete(ctx context.Context, path string) error {
	return d.deleteOn(ctx, d.primaryNode(), path)
}
