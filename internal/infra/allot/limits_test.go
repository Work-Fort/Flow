// SPDX-License-Identifier: Apache-2.0
package allot_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/allot"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

// hub answers every request with status and answer, and keeps the last body.
func hub(t *testing.T, status int, answer string) (*allot.Client, *string) {
	t.Helper()
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != allot.IngestPath {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(srv.Close)
	c, err := allot.New(svcclient.Config{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return c, &body
}

func limitReport() domain.QuotaLimitReport {
	at := time.UnixMilli(1798477200123)
	return domain.QuotaLimitReport{Provider: "claude", Account: "work", At: at, RetryAt: at.Add(15 * time.Minute), Code: "worker_exit_80"}
}

// The body has limits and nothing else, or a caller with only
// allot:limits:push gets 403.
func TestReportLimit_Body(t *testing.T) {
	full := limitReport()
	full.Model, full.TeamID, full.ProjectID, full.InstanceID, full.WorkItemID, full.WorkerRunID = "opus", "tm_1", "prj_1", "ins_1", "wi_1", "run_1"
	for name, tc := range map[string]struct {
		report domain.QuotaLimitReport
		want   string
	}{
		"everything known": {full, `{"limits":[{"provider":"claude","account":"work","ts":"1798477200123","retry_at":"1798478100123","model":"opus","code":"worker_exit_80",
			"attribution":{"flow_team_id":"tm_1","flow_project_id":"prj_1","flow_instance_id":"ins_1","flow_work_item_id":"wi_1","flow_worker_run_id":"run_1"}}]}`},
		"only the account": {limitReport(), `{"limits":[{"provider":"claude","account":"work","ts":"1798477200123","retry_at":"1798478100123","code":"worker_exit_80"}]}`},
	} {
		t.Run(name, func(t *testing.T) {
			c, body := hub(t, http.StatusOK, `{"ok":true,"limits":1}`)
			if err := c.ReportLimit(context.Background(), tc.report); err != nil {
				t.Fatal(err)
			}
			var got, want any
			if err := json.Unmarshal([]byte(*body), &got); err != nil {
				t.Fatalf("body %s: %v", *body, err)
			}
			if err := json.Unmarshal([]byte(tc.want), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("body =\n%s\nwant\n%s", *body, tc.want)
			}
		})
	}
}

func TestReportLimit_Answers(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		answer string
		want   error
	}{
		"stored":           {200, `{"ok":true,"messages":0,"readings":0,"limits":1,"duplicates":0,"refused":0}`, nil},
		"duplicate":        {200, `{"ok":true,"duplicates":1}`, nil},
		"refused":          {200, `{"ok":true,"messages":0,"readings":0,"limits":0,"duplicates":0,"refused":1}`, domain.ErrValidation},
		"not ok":           {200, `{"limits":1}`, domain.ErrValidation},
		"no grant yet":     {403, `{"error":"forbidden"}`, domain.ErrPermissionDenied},
		"hub out of order": {503, `{"error":"x"}`, domain.ErrRuntimeUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := hub(t, tc.status, tc.answer)
			if err := c.ReportLimit(context.Background(), limitReport()); !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
		})
	}
	t.Run("not JSON", func(t *testing.T) {
		c, _ := hub(t, http.StatusOK, `<html>`)
		if err := c.ReportLimit(context.Background(), limitReport()); err == nil {
			t.Error("accepted")
		}
	})
}
