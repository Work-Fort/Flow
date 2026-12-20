// SPDX-License-Identifier: Apache-2.0
package hive

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

// ModelIssuesPath is Hive's endpoint of models that are no longer offered.
const ModelIssuesPath = "/v1/model-issues"

// Compile-time check.
var _ domain.ModelIssueSource = (*ModelIssueClient)(nil)

// ModelIssueClient reads Hive's GET /v1/model-issues.
type ModelIssueClient struct {
	c       *svcclient.Client
	baseURL string
}

// NewModelIssueClient builds a ModelIssueClient; cfg.Name defaults to "hive".
func NewModelIssueClient(cfg svcclient.Config) (*ModelIssueClient, error) {
	if cfg.Name == "" {
		cfg.Name = "hive"
	}
	c, err := svcclient.New(cfg)
	if err != nil {
		return nil, err
	}
	return &ModelIssueClient{c: c, baseURL: strings.TrimRight(cfg.BaseURL, "/")}, nil
}

// ListModelIssues implements domain.ModelIssueSource. Any failure, a 404 from
// a Hive without the endpoint and a 403 included, is an error (wrapping
// domain.ErrNotFound and domain.ErrPermissionDenied): never a shorter list.
func (m *ModelIssueClient) ListModelIssues(ctx context.Context) ([]domain.ModelIssue, error) {
	code, _, data, err := m.c.GetWithStatus(ctx, ModelIssuesPath, nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, m.c.StatusError(ModelIssuesPath, code, data)
	}
	var out struct {
		// A pointer tells a missing list from an empty one.
		Issues *[]domain.ModelIssue `json:"issues"`
	}
	if err := json.NewDecoder(bytes.NewReader(data)).Decode(&out); err != nil || out.Issues == nil {
		return nil, fmt.Errorf("decode hive model issues: %w", orMissing(err))
	}
	issues := *out.Issues
	for i := range issues {
		if issues[i].URL == "" {
			issues[i].URL = m.baseURL + "/ui/model-issues"
		}
	}
	return issues, nil
}

func orMissing(err error) error {
	if err != nil {
		return err
	}
	return fmt.Errorf("no issues list in the answer")
}
