// SPDX-License-Identifier: Apache-2.0
package nexus

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

const secretContent = "very-secret-capability"

var secretFiles = []domain.SecretFile{{Name: "cap", Content: []byte(secretContent), Mode: 0o400, UID: 999, GID: 999}}

// spawnWithFiles starts a worker with files on a Nexus that answers as refuse
// says ("" for a request it lets through), and returns the body of the create.
func spawnWithFiles(t *testing.T, files []domain.SecretFile, refuse func(path, body string) (int, string)) (string, *statefulNexus, error) {
	t.Helper()
	n := newStatefulNexus(t, "flow-state", "flow-secrets")
	var create string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(strings.NewReader(string(b)))
		if r.Method == http.MethodPost && r.URL.Path == "/v1/vms" {
			create = string(b)
		}
		if refuse != nil && r.Method == http.MethodPost {
			if code, answer := refuse(r.URL.Path, string(b)); code != 0 {
				w.WriteHeader(code)
				_, _ = w.Write([]byte(answer))
				return
			}
		}
		n.serve(w, r)
	}))
	t.Cleanup(srv.Close)
	spec := workerSpec("")
	spec.SecretFiles = files
	_, err := New(Config{BaseURLs: []string{srv.URL}}).SpawnWorker(t.Context(), spec)
	return create, n, err
}

func TestWorker_SecretFiles(t *testing.T) {
	create, _, err := spawnWithFiles(t, secretFiles, nil)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal([]byte(create), &body); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf(`[{"name":"cap","content_b64":%q,"mode":256,"uid":999,"gid":999}]`, base64.StdEncoding.EncodeToString([]byte(secretContent)))
	if got := string(body["secret_files"]); got != want {
		t.Errorf("secret_files = %s, want %s", got, want)
	}
	if _, ok := body["secret_files_on_restart"]; ok {
		t.Error("secret_files_on_restart is set")
	}
	if create, _, err = spawnWithFiles(t, nil, nil); err != nil || strings.Contains(create, "secret_files") {
		t.Errorf("without files: %s, %v", create, err)
	}
}

// A refusal of the files is told apart, leaves nothing behind, and never
// carries what Nexus quoted.
func TestWorker_SecretFilesRefused(t *testing.T) {
	b64 := base64.StdEncoding.EncodeToString([]byte(secretContent))
	for name, c := range map[string]struct {
		path, answer string
		code         int
		refused      bool
	}{
		"not enabled":    {"/v1/vms", `{"detail":"secret_files: secret files are not enabled on this node"}`, 400, true},
		"unknown field":  {"/v1/vms", `{"errors":[{"message":"unexpected property","location":"body.secret_files","value":{"content_b64":"` + b64 + `"}}]}`, 422, true},
		"quoted content": {"/v1/vms", `{"detail":"bad value ` + b64 + `"}`, 400, true},
		"no noswap":      {"/start", `{"detail":"runtime failed: secret files: noswap"}`, 500, true},
		"something else": {"/v1/vms", `{"detail":"no such image"}`, 400, false},
	} {
		t.Run(name, func(t *testing.T) {
			_, n, err := spawnWithFiles(t, secretFiles, func(path, _ string) (int, string) {
				if strings.HasSuffix(path, c.path) {
					return c.code, c.answer
				}
				return 0, ""
			})
			if err == nil || errors.Is(err, domain.ErrSecretFilesRefused) != c.refused {
				t.Fatalf("err = %v, refused want %v", err, c.refused)
			}
			if strings.Contains(err.Error(), b64) || strings.Contains(err.Error(), secretContent) {
				t.Fatalf("the error holds the content: %v", err)
			}
			if len(n.vms) != 0 || len(n.drives) != 2 {
				t.Errorf("left behind: %d VMs, %d drives", len(n.vms), len(n.drives))
			}
		})
	}
}

func TestSecretFile_NeverPrintsItsContent(t *testing.T) {
	spec := domain.WorkerSpec{SecretFiles: secretFiles}
	marshaled, err := json.Marshal(secretFiles)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{fmt.Sprintf("%v", spec), fmt.Sprintf("%+v", spec), fmt.Sprintf("%#v", secretFiles), fmt.Sprintf("%s %x %q", secretFiles, secretFiles, secretFiles[0]), string(marshaled)} {
		if strings.Contains(s, secretContent) || strings.Contains(s, fmt.Sprintf("%x", secretContent)) || strings.Contains(s, base64.StdEncoding.EncodeToString([]byte(secretContent))) || strings.Contains(s, "118 101 114") {
			t.Errorf("printed: %s", s)
		}
	}
}
