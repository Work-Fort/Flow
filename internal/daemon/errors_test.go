// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/charmbracelet/log"
	"github.com/danielgtaylor/huma/v2"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestMapDomainErr(t *testing.T) {
	errOther := errors.New("some unknown error")

	cases := []struct {
		name       string
		input      error
		wantStatus int
		wantNil    bool
	}{
		{"nil", nil, 0, true},
		{"ErrNotFound", domain.ErrNotFound, http.StatusNotFound, false},
		{"ErrAlreadyExists", domain.ErrAlreadyExists, http.StatusConflict, false},
		{"ErrHasDependencies", domain.ErrHasDependencies, http.StatusConflict, false},
		{"ErrGuardDenied", domain.ErrGuardDenied, http.StatusUnprocessableEntity, false},
		{"ErrInvalidTransition", domain.ErrInvalidTransition, http.StatusUnprocessableEntity, false},
		{"ErrNotAtGateStep", domain.ErrNotAtGateStep, http.StatusUnprocessableEntity, false},
		{"ErrGateRequiresApproval", domain.ErrGateRequiresApproval, http.StatusUnprocessableEntity, false},
		{"ErrInvalidGuard", domain.ErrInvalidGuard, http.StatusUnprocessableEntity, false},
		{"ErrPermissionDenied", domain.ErrPermissionDenied, http.StatusForbidden, false},
		{"ErrHookFailed", domain.ErrHookFailed, http.StatusBadGateway, false},
		{"ErrHookFailed wrapping forge 404", fmt.Errorf("%w: github open_pr: %w", domain.ErrHookFailed, domain.ErrNotFound), http.StatusBadGateway, false},
		{"ErrHookFailed wrapping forge 403", fmt.Errorf("%w: github merge_pr: %w", domain.ErrHookFailed, domain.ErrPermissionDenied), http.StatusBadGateway, false},
		{"ErrHookFailed wrapping ErrChecksNotPassed", fmt.Errorf("%w: github merge_pr: %w", domain.ErrHookFailed, domain.ErrChecksNotPassed), http.StatusConflict, false},
		{"ErrHandInRefused", domain.ErrHandInRefused, http.StatusUnprocessableEntity, false},
		{"ChatError 401", fmt.Errorf("sharkfin ask in flow: %w", &domain.ChatError{Status: 401, Text: "bad key"}), http.StatusBadGateway, false},
		{"ChatError 403", fmt.Errorf("sharkfin ask in flow: %w", &domain.ChatError{Status: 403, Text: "forbidden by policy"}), http.StatusBadGateway, false},
		{"ChatError 500", &domain.ChatError{Status: 500, Text: "boom"}, http.StatusBadGateway, false},
		{"ChatError with ErrValidation", fmt.Errorf("%w: %w", domain.ErrValidation, &domain.ChatError{Status: 413, Text: "too large"}), http.StatusBadRequest, false},
		{"ChatError with ErrNotFound", fmt.Errorf("%w: %w", domain.ErrNotFound, &domain.ChatError{Status: 404, Text: "no channel"}), http.StatusNotFound, false},
		{"unknown", errOther, http.StatusInternalServerError, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := mapDomainErr(tc.input)
			if tc.wantNil {
				if got != nil {
					t.Errorf("want nil, got %v", got)
				}
				return
			}
			if got == nil {
				t.Fatalf("want error, got nil")
			}
			humaErr, ok := got.(huma.StatusError)
			if !ok {
				t.Fatalf("want huma.StatusError, got %T: %v", got, got)
			}
			if humaErr.GetStatus() != tc.wantStatus {
				t.Errorf("status: got %d, want %d", humaErr.GetStatus(), tc.wantStatus)
			}
		})
	}
}

// An unexpected error is logged with its cause, while the caller gets none of it.
func TestMapDomainErrLogsUnexpectedErrors(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	got := mapDomainErr(fmt.Errorf("update instance: %w", errors.New("database is locked (5) (SQLITE_BUSY)")))
	var problem *huma.ErrorModel
	if !errors.As(got, &problem) {
		t.Fatalf("got %T: %v", got, got)
	}
	if problem.Status != http.StatusInternalServerError || problem.Detail != "internal error" || len(problem.Errors) != 0 {
		t.Errorf("the caller gets %+v, want a 500 that says only \"internal error\"", problem)
	}
	if !strings.Contains(logs.String(), "ERRO") || !strings.Contains(logs.String(), "update instance: database is locked") {
		t.Errorf("the log lacks the error: %q", logs.String())
	}

	logs.Reset()
	_ = mapDomainErr(domain.ErrNotFound)
	if logs.Len() != 0 {
		t.Errorf("an expected error was logged: %q", logs.String())
	}
}
