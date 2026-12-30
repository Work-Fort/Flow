// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"os"

	"github.com/tailscale/hujson"

	"github.com/Work-Fort/Flow/internal/domain"
)

// TestSuite represents a HuJSON/JSON file containing policy assertion test cases.
type TestSuite struct {
	Tests []TestCase `json:"tests"`
}

// TestCase defines a single authorization check against a Policy.
type TestCase struct {
	Name          string   `json:"name"`
	Subject       string   `json:"subject,omitempty"`
	Username      string   `json:"username,omitempty"`
	Groups        []string `json:"groups,omitempty"`
	CallerProject string   `json:"caller_project,omitempty"`
	Project       string   `json:"project"`               // name, agent:<Hive agent ID> or team:<Hive team ID>
	ProjectID     string   `json:"project_id,omitempty"`  // prj_...
	Instance      string   `json:"instance,omitempty"`    // key
	InstanceID    string   `json:"instance_id,omitempty"` // ins_...
	Capability    string   `json:"capability"`
	Expect        string   `json:"expect"` // "allow" or "deny"
}

// target is what the test asks about.
func (tc TestCase) target() ProjectRef {
	if exact, ok := TargetRef(tc.Project); ok {
		return exact
	}
	return ProjectRef{ID: tc.ProjectID, Name: tc.Project, Instance: InstanceRef{ID: tc.InstanceID, Key: tc.Instance}}
}

// TestResult captures the outcome of running one TestCase.
type TestResult struct {
	Name   string
	Passed bool
	Got    string
	Want   string
	// Warning says why the result may differ from a real request.
	Warning string
}

// RunTests parses testData (HuJSON/JSON) and evaluates every TestCase against pol.
func RunTests(pol *Policy, testData []byte) ([]TestResult, error) {
	if pol == nil {
		return nil, fmt.Errorf("policy is nil")
	}
	std, err := hujson.Standardize(testData)
	if err != nil {
		return nil, fmt.Errorf("standardize test suite hujson: %w", err)
	}

	var suite TestSuite
	dec := json.NewDecoder(bytes.NewReader(std))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&suite); err != nil {
		return nil, fmt.Errorf("decode test suite: %w", err)
	}

	results := make([]TestResult, 0, len(suite.Tests))
	for i, tc := range suite.Tests {
		if _, ok := KnownCapabilities[tc.Capability]; !ok {
			return nil, fmt.Errorf("test %d (%q): invalid capability %q", i, tc.Name, tc.Capability)
		}
		if tc.Expect != "allow" && tc.Expect != "deny" {
			return nil, fmt.Errorf("test %d (%q): invalid expect %q (want allow or deny)", i, tc.Name, tc.Expect)
		}
		if tc.ProjectID != "" && !domain.LooksLikeProjectID(tc.ProjectID) {
			return nil, fmt.Errorf("test %d (%q): project_id %q is not a project ID (%s...)", i, tc.Name, tc.ProjectID, domain.ProjectIDPrefix)
		}
		if tc.InstanceID != "" && !domain.LooksLikeInstanceID(tc.InstanceID) {
			return nil, fmt.Errorf("test %d (%q): instance_id %q is not an instance ID (%s...)", i, tc.Name, tc.InstanceID, domain.InstanceIDPrefix)
		}
		allowed := pol.Can(tc.Subject, tc.Username, tc.Groups, tc.Capability,
			tc.target(), ProjectRef{Name: tc.CallerProject})
		got := "deny"
		if allowed {
			got = "allow"
		}
		results = append(results, TestResult{
			Name:    tc.Name,
			Passed:  got == tc.Expect,
			Got:     got,
			Want:    tc.Expect,
			Warning: cmp.Or(pol.incompleteProject(tc), pol.incompleteInstance(tc)),
		})
	}
	return results, nil
}

// incompleteProject describes a test that gives only the project's name or only
// its ID while the policy has rules of the other form. A real request always
// has both, so such a test can miss a rule that applies.
func (p *Policy) incompleteProject(tc TestCase) string {
	if (tc.Project == "") == (tc.ProjectID == "") {
		return ""
	}
	if _, exact := TargetRef(tc.Project); exact { // an agent or a team, not a project
		return ""
	}
	for _, r := range p.Flow {
		switch {
		case r.Project == "*":
		case r.Project == "self":
			// The caller's project is given by name.
			if tc.Project == "" && tc.CallerProject != "" {
				return "has project_id but no project (name), which \"self\" rules need here"
			}
		case domain.LooksLikeProjectID(r.Project):
			if tc.ProjectID == "" {
				return fmt.Sprintf("has project (name) but no project_id, and the policy has rules by project ID (%s)", r.Project)
			}
		case tc.Project == "":
			return fmt.Sprintf("has project_id but no project (name), and the policy has rules by project name (%s)", r.Project)
		}
	}
	return ""
}

// incompleteInstance is incompleteProject for the instance.
func (p *Policy) incompleteInstance(tc TestCase) string {
	if (tc.Instance == "") == (tc.InstanceID == "") {
		return ""
	}
	for _, r := range p.Flow {
		for _, entry := range r.Instances {
			switch byID := domain.LooksLikeInstanceID(entry); {
			case byID && tc.InstanceID == "":
				return fmt.Sprintf("has instance (key) but no instance_id, and the policy has rules by instance ID (%s)", entry)
			case !byID && tc.Instance == "":
				return fmt.Sprintf("has instance_id but no instance (key), and the policy has rules by instance key (%s)", entry)
			}
		}
	}
	return ""
}

// RunTestsFile reads a test suite file from disk and evaluates it against pol.
func RunTestsFile(pol *Policy, testFilePath string) ([]TestResult, error) {
	data, err := os.ReadFile(testFilePath)
	if err != nil {
		return nil, fmt.Errorf("read policy tests %s: %w", testFilePath, err)
	}
	return RunTests(pol, data)
}
