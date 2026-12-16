// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// resolvingLauncher knows its drives by ID and name.
type resolvingLauncher struct {
	*fakeLauncher
	drives map[string]string // ID -> name
}

func (l *resolvingLauncher) WorkerDriveName(_ context.Context, ref, _ string) (string, error) {
	if name, ok := l.drives[ref]; ok {
		return name, nil
	}
	for _, name := range l.drives {
		if name == ref {
			return name, nil
		}
	}
	return "", domain.ErrNotFound
}

func resourceService(t *testing.T, store domain.Store, raw string) *Service {
	t.Helper()
	shares := []string{"auth", "auth-b"}
	r, err := domain.ParseWorkerResources(raw, shares)
	if err != nil {
		t.Fatal(err)
	}
	l := &resolvingLauncher{&fakeLauncher{}, map[string]string{"id-a": "a-state", "id-b": "b-secrets"}}
	return New(store, nil).WithWorkers(l, WorkerDefaults{Shares: shares, Resources: r})
}

func resourceInstance(runtime, combine string) *domain.WorkflowInstance {
	inst := &domain.WorkflowInstance{ID: "ins_a", ProjectID: "prj_a"}
	for adapter, cfg := range map[string]string{RuntimeAdapterType: runtime, "combine": combine} {
		if cfg != "" {
			inst.IntegrationConfigs = append(inst.IntegrationConfigs, domain.IntegrationConfig{AdapterType: adapter, Config: json.RawMessage(cfg)})
		}
	}
	return inst
}

func TestCheckInstanceWorkerResources(t *testing.T) {
	const limits = "drive:a-state=prj_a,drive:a-secrets=prj_a,drive:b-state=prj_b,drive:b-secrets=prj_b,share:media=prj_a,share:media-b=prj_b"
	const ok = `{"repo":"a"}`
	for _, tc := range []struct {
		name, limits, runtime, combine, prev string
		refused                              []string
	}{
		{name: "allowed", limits: limits, runtime: `{"repo":"a","shares":["auth"," media "]}`},
		{name: "drive by id", limits: limits, runtime: `{"repo":"a","master_drive":"id-a"}`},
		{name: "other drive by id", limits: limits, runtime: `{"repo":"a","secrets_drive":"id-b"}`, refused: []string{"id-b"}},
		{name: "other project", limits: limits, runtime: `{"repo":"b","shares":["media-b"]}`, refused: []string{"b-state", "b-secrets", "media-b"}},
		{name: "unknown drive", limits: limits, runtime: `{"repo":"a","master_drive":"sec-wi-1"}`, refused: []string{"sec-wi-1"}},
		{name: "from the combine config", limits: limits, runtime: `{}`, combine: `{"repo":"org/b"}`, refused: []string{"b-state", "b-secrets"}},
		{name: "no drives known yet", limits: limits, runtime: `{}`},
		{name: "default share of another project", limits: "share:auth-b=prj_b", runtime: ok, refused: []string{"auth-b"}},
		{name: "no shares", limits: "share:auth-b=prj_b", runtime: `{"shares":[]}`},
		{name: "no limits", runtime: `{"repo":"b","shares":["media-b"]}`},
		{name: "no workers", limits: limits, combine: `{"repo":"b"}`},
		{name: "unchanged", limits: limits, runtime: `{"repo":"b","shares":["media-b"],"image":"new"}`, prev: `{"repo":"b","shares":["media-b"]}`},
		{name: "one more", limits: limits, runtime: `{"repo":"b","shares":["media-b","x"]}`, prev: `{"repo":"b","shares":["media-b"]}`, refused: []string{"x"}},
		{name: "changed", limits: limits, runtime: `{"repo":"b"}`, prev: ok, refused: []string{"b-state", "b-secrets"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var prev *domain.WorkflowInstance
			if tc.prev != "" {
				prev = resourceInstance(tc.prev, "")
			}
			err := resourceService(t, nil, tc.limits).CheckInstanceWorkerResources(context.Background(), resourceInstance(tc.runtime, tc.combine), prev)
			if len(tc.refused) == 0 {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, domain.ErrPermissionDenied) || strings.Count(err.Error(), "not allowed") != len(tc.refused) {
				t.Fatalf("err = %v, want %v refused", err, tc.refused)
			}
			for _, name := range tc.refused {
				if !strings.Contains(err.Error(), `"`+name+`"`) {
					t.Errorf("err = %v does not name %s", err, name)
				}
			}
			if strings.Contains(err.Error(), "prj_") {
				t.Errorf("err = %v names a project", err)
			}
		})
	}
}

func TestWarnRefusedWorkerResources(t *testing.T) {
	f := newWorkerFixture(t, `{"shares":["media"]}`, `{}`, false) // without a project
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	resourceService(t, f.store, "share:media=prj_a").WarnRefusedWorkerResources(context.Background())
	if out := buf.String(); strings.Count(out, "WARN") != 1 || !strings.Contains(out, "ins_wk") || !strings.Contains(out, "media") {
		t.Errorf("log = %s", out)
	}
	buf.Reset()
	resourceService(t, f.store, "").WarnRefusedWorkerResources(context.Background())
	if buf.Len() != 0 {
		t.Errorf("without limits: %s", buf.String())
	}
}
