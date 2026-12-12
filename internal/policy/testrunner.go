// SPDX-License-Identifier: GPL-2.0-only
package policy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"

	"github.com/tailscale/hujson"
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
	Project       string   `json:"project"`
	Capability    string   `json:"capability"`
	Expect        string   `json:"expect"` // "allow" or "deny"
}

// TestResult captures the outcome of running one TestCase.
type TestResult struct {
	Name   string
	Passed bool
	Got    string
	Want   string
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
		allowed := pol.Can(tc.Subject, tc.Username, tc.Groups, tc.Capability, tc.Project, tc.CallerProject)
		got := "deny"
		if allowed {
			got = "allow"
		}
		results = append(results, TestResult{
			Name:   tc.Name,
			Passed: got == tc.Expect,
			Got:    got,
			Want:   tc.Expect,
		})
	}
	return results, nil
}

// RunTestsFile reads a test suite file from disk and evaluates it against pol.
func RunTestsFile(pol *Policy, testFilePath string) ([]TestResult, error) {
	data, err := os.ReadFile(testFilePath)
	if err != nil {
		return nil, fmt.Errorf("read policy tests %s: %w", testFilePath, err)
	}
	return RunTests(pol, data)
}
