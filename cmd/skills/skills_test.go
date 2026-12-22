// SPDX-License-Identifier: Apache-2.0
package skills

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestSkills_ListAndShow(t *testing.T) {
	var out bytes.Buffer
	cmd := NewCmd()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"list", "--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("skills list --json: %v", err)
	}

	var got []SkillSummary
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("decode skills list: %v", err)
	}
	if len(got) != 5 {
		t.Fatalf("want 5 embedded skills, got %d (%+v)", len(got), got)
	}

	for _, name := range []string{"flow-cli", "flow-access", "flow-nexus-jobs", "flow-sdlc", "flow-web-bundles"} {
		out.Reset()
		c := NewCmd()
		c.SetOut(&out)
		c.SetArgs([]string{"show", name})
		if err := c.Execute(); err != nil {
			t.Fatalf("skills show %s: %v", name, err)
		}
		if !strings.Contains(out.String(), "name: "+name) {
			t.Errorf("skill %s missing frontmatter name", name)
		}
	}
}
