// SPDX-License-Identifier: Apache-2.0
package provisioning_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// notTested are the contract vectors that name Flow and that no test of Flow
// covers, with the reason. An entry goes away with its test.
var notTested = map[string]string{
	"import-private-normal-checks":           "Combine reads the source; Flow only passes the import_ref on",
	"grant-new-repository":                   "Combine binds the grant; the engine has no step that creates an upstream repository",
	"channel-members-preview":                "Sharkfin counts the members; Flow has no test of a members channel yet",
	"team-created-first":                     "Hive creates the team; Flow only takes an existing team_id",
	"enroll-shared-certificate-unavailable":  "enrollment is between Hive and Nexus; Flow has no test of its report yet",
	"enroll-cancel-revokes-first":            "Hive revokes; Flow has no test of a running agent cleanup yet",
	"enroll-old-host-denied":                 "Hive and the services refuse the certificate",
	"enroll-expired-certificate-old-session": "certificate sessions are not part of the engine",
}

// TestContractVectorsAreAccountedFor checks that every vector for Flow in
// Proto's contract-tests/project_provisioning.json is named by a test, or listed
// above. It doesn't replay the vectors.
func TestContractVectorsAreAccountedFor(t *testing.T) {
	dir, err := exec.CommandContext(t.Context(), "go", "list", "-m", "-f", "{{.Dir}}", "github.com/Work-Fort/Proto").Output()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "contract-tests", "project_provisioning.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Vectors []struct {
			ID       string   `json:"id"`
			Services []string `json:"services"`
		} `json:"vectors"`
	}
	if err := json.Unmarshal(data, &doc); err != nil || len(doc.Vectors) == 0 {
		t.Fatalf("%d vectors, %v", len(doc.Vectors), err)
	}
	named := map[string]bool{}
	word := regexp.MustCompile(`[a-z0-9]+(?:-[a-z0-9]+)+`)
	err = filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, "_test.go") || d.Name() == "vectors_test.go" {
			return err
		}
		src, err := os.ReadFile(path)
		for _, w := range word.FindAllString(string(src), -1) {
			named[w] = true
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range doc.Vectors {
		if !slices.Contains(v.Services, "flow") {
			continue
		}
		if _, listed := notTested[v.ID]; listed == named[v.ID] {
			t.Errorf("vector %s: named by a test: %v, listed as not tested: %v", v.ID, named[v.ID], listed)
		}
	}
}
