// SPDX-License-Identifier: Apache-2.0
package hive

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"

	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

// maxAnswer bounds a Hive answer.
const maxAnswer = 8 << 20

// agentAPI calls Hive's agent and role endpoints. The hive/client package reads
// their answers with its own structs, which miss the snake_case keys of the
// wire form; this reads them with Proto's types.
type agentAPI struct {
	http    *http.Client
	baseURL string
	token   string
}

// apiError is a refusal by Hive.
type apiError struct {
	status int
	detail string
}

func (e *apiError) Error() string {
	if e.detail == "" {
		return fmt.Sprintf("hive api error %d", e.status)
	}
	return fmt.Sprintf("hive api error %d: %s", e.status, e.detail)
}

// hasStatus reports whether err is a refusal with this HTTP status.
func hasStatus(err error, status int) bool {
	var e *apiError
	return errors.As(err, &e) && e.status == status
}

// call sends body, unless nil, and returns the answer of a 2xx.
func (a *agentAPI) call(ctx context.Context, method, path string, body any) ([]byte, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("marshal request: %w", err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.baseURL+path, rd)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if a.token != "" {
		req.Header.Set("Authorization", "Bearer "+a.token)
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("execute request: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var e struct {
			Error  string `json:"error"`
			Detail string `json:"detail"`
		}
		_ = json.Unmarshal(data, &e) // not every refusal is JSON
		if e.Error == "" {
			e.Error = e.Detail
		}
		return nil, &apiError{status: resp.StatusCode, detail: e.Error}
	}
	return data, nil
}

func (a *agentAPI) agent(ctx context.Context, method, path string, body any) (*hivev1.AgentRecord, error) {
	data, err := a.call(ctx, method, path, body)
	if err != nil {
		return nil, err
	}
	var out hivev1.AgentRecord
	if err := svcclient.Decode(data, &out); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}
	return &out, nil
}

func (a *agentAPI) getAgent(ctx context.Context, id string) (*hivev1.AgentRecord, error) {
	return a.agent(ctx, http.MethodGet, agentPath(id), nil)
}

func (a *agentAPI) claimAgent(ctx context.Context, role, project, workflowID string, ttlSeconds int) (*hivev1.AgentRecord, error) {
	return a.agent(ctx, http.MethodPost, "/v1/agents/claim", map[string]any{
		"role": role, "project": project, "workflow_id": workflowID, "lease_ttl_seconds": ttlSeconds,
	})
}

// listAgents lists the agents that match the non-empty params.
func (a *agentAPI) listAgents(ctx context.Context, params map[string]string) ([]*hivev1.AgentRecord, error) {
	q := url.Values{}
	for k, v := range params {
		if v != "" {
			q.Set(k, v)
		}
	}
	path := "/v1/agents"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	data, err := a.call(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	out, err := svcclient.DecodeList(data, (*hivev1.ListAgentsResponse).GetAgents)
	if err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}
	return out, nil
}

func (a *agentAPI) getRole(ctx context.Context, id string) (*hivev1.RoleRecord, error) {
	data, err := a.call(ctx, http.MethodGet, "/v1/roles/"+url.PathEscape(id), nil)
	if err != nil {
		return nil, err
	}
	var out hivev1.RoleRecord
	if err := svcclient.Decode(data, &out); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}
	return &out, nil
}

func agentPath(id string) string { return "/v1/agents/" + url.PathEscape(id) }

func trimBaseURL(s string) string { return strings.TrimRight(strings.TrimSpace(s), "/") }
