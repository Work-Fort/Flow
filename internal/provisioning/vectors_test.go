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
	"enroll-old-host-denied":                "needs a host replaced across services: Hive blocks reactivation until the old certificate expired and every service closed its sessions. Flow isn't told of a replacement; only its own expiry and session closure are tested (enroll-expired-certificate-old-session)",
	"agent-credential-restrictions-refused": agentsNotSent,
	"agent-identity-not-inferred":           agentsNotSent,
	"agent-issuer-no-fallback":              agentsNotSent,
}

const agentsNotSent = "Flow doesn't name agents to Combine by urn:workfort:hive:agents yet: a caller with a key or certificate has no issuer, so no action is sent in their name (actionActor)"

// TestContractVectorsAreAccountedFor checks that every vector for Flow in
// Proto's contract-tests for project setup and delegated holds is named by a
// test, or listed above. It doesn't replay the vectors.
func TestContractVectorsAreAccountedFor(t *testing.T) {
	dir, err := exec.CommandContext(t.Context(), "go", "list", "-m", "-f", "{{.Dir}}", "github.com/Work-Fort/Proto").Output()
	if err != nil {
		t.Fatal(err)
	}
	type vector struct {
		ID       string   `json:"id"`
		Services []string `json:"services"`
	}
	var vectors []vector
	for _, file := range []string{"project_provisioning.json", "delegated_holds.json"} {
		data, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(dir)), "contract-tests", file))
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Vectors []vector `json:"vectors"`
		}
		if err := json.Unmarshal(data, &doc); err != nil || len(doc.Vectors) == 0 {
			t.Fatalf("%s: %d vectors, %v", file, len(doc.Vectors), err)
		}
		vectors = append(vectors, doc.Vectors...)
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
	for _, v := range vectors {
		if !slices.Contains(v.Services, "flow") {
			continue
		}
		if _, listed := notTested[v.ID]; listed == named[v.ID] {
			t.Errorf("vector %s: named by a test: %v, listed as not tested: %v", v.ID, named[v.ID], listed)
		}
	}
}
