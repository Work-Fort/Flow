// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func runtimeConfigs(config string) []domain.IntegrationConfig {
	return []domain.IntegrationConfig{{AdapterType: RuntimeAdapterType, Config: json.RawMessage(config)}}
}

func TestCheckInstanceRuntimeConfig_ToolVM(t *testing.T) {
	f := newResourceFixture(t, "")
	for _, tc := range []struct{ name, toolVM, refused string }{
		{"none", `null`, ""},
		{"all settings", `{"image":"img","dependency_drive":"deps","cores":2,"memory_mib":2048,"root_size":"10G","network_id":"strict","max_duration_sec":60,"stopped_ttl_sec":60,"user":"1000:1000"}`, ""},
		{"image's user", `{"image":"img"}`, ""},
		{"no image", `{"cores":1}`, "image is required"},
		{"shares", `{"image":"img","shares":["auth"]}`, "shares is not allowed"},
		{"empty shares", `{"image":"img","shares":[]}`, "shares is not allowed"},
		{"shares in capitals", `{"image":"img","Shares":["auth"]}`, "shares is not allowed"},
		{"secret files", `{"image":"img","secret_files":[{"name":"k"}]}`, "secret_files is not allowed"},
		{"unknown setting", `{"image":"img","allow_root":true}`, "allow_root"},
		{"root", `{"image":"img","user":"0"}`, "is root"},
		{"root, written differently", `{"image":"img","user":"00:1000"}`, "is root"},
		{"root group", `{"image":"img","user":"1000:0"}`, "is root"},
		{"root by name", `{"image":"img","user":"root"}`, "numeric"},
		{"negative", `{"image":"img","cores":-1}`, "cores"},
		{"too large", `{"image":"img","memory_mib":4294967296}`, "memory_mib"},
		{"no object", `"img"`, "want an object"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := f.svc.CheckInstanceRuntimeConfig(runtimeConfigs(`{"tool_vm":` + tc.toolVM + `}`))
			if tc.refused == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if !errors.Is(err, domain.ErrValidation) || !strings.Contains(err.Error(), tc.refused) {
				t.Errorf("err = %v, want one about %q", err, tc.refused)
			}
		})
	}
}

// The dependency drive has to be the instance's own or its project's, by name or ID.
func TestCheckInstanceWorkerResources_ToolVMDrive(t *testing.T) {
	f := newResourceFixture(t, "")
	ctx := context.Background()
	for drive, project := range map[string]string{"a-state": "prj_a", "b-secrets": "prj_b"} {
		if _, err := f.svc.SetWorkerResourceOwners(ctx, domain.WorkerResourceRef{Kind: domain.WorkerResourceDrive, Name: drive},
			[]domain.WorkerResourceOwner{{Kind: domain.WorkerResourceOwnerProject, ID: project}}, "op"); err != nil {
			t.Fatal(err)
		}
	}
	for drive, allowed := range map[string]bool{"a-state": true, "id-a": true, "b-secrets": false, "id-b": false} {
		inst := resourceInstance("ins_a", "prj_a", `{"master_drive":"a-state","secrets_drive":"a-state","tool_vm":{"image":"img","dependency_drive":"`+drive+`"}}`, "")
		err := f.svc.CheckInstanceWorkerResources(ctx, inst, nil)
		if allowed && err != nil || !allowed && !errors.Is(err, domain.ErrPermissionDenied) {
			t.Errorf("drive %s: %v, want allowed = %v", drive, err, allowed)
		}
	}
}
