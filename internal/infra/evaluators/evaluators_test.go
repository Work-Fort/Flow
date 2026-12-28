// SPDX-License-Identifier: Apache-2.0
package evaluators_test

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
)

var update = flag.Bool("update", false, "write testdata/behaviour.txt")

// TestBehaviour pins what stored expressions do, error texts included.
// testdata/behaviour.txt was recorded when the domain still called cel-go and
// cron itself. A difference changes what templates and rules that people have
// stored mean.
func TestBehaviour(t *testing.T) {
	const golden = "testdata/behaviour.txt"
	ev := evaluators.New()
	var out strings.Builder

	guardCtx := domain.GuardContext{
		Item: domain.GuardItem{Title: "T", Priority: "high", Rank: 7,
			Fields: map[string]any{"n": float64(2), "tags": []any{"a"}}},
		Approval: domain.GuardApproval{Count: 2},
	}
	for _, e := range []string{
		"", `item.priority == "high"`, `item.priority == "low"`, `approval.count >= 2`, `item.fields.n == 2.0`,
		`item.fields.n == 2`, `item.rank == 7`, `"x" in actor.groups`, `"a" in item.fields.tags`, `has(item.fields.zz)`,
		`item.fields.zz == "x"`, `item.title`, `1 + 1`, `item.priority ==`, `nope == 1`, `1 == "a"`,
		`item.title.glob("T*")`, `item.title.matches("[")`, `1/0 == 1`,
	} {
		fmt.Fprintf(&out, "guard %q\n  validate %v\n  evaluate %v\n", e, ev.ValidateGuard(e), ev.EvaluateGuard(e, guardCtx))
	}

	for _, e := range []string{
		"", `tag.glob("v*")`, `tag.glob("[")`, `tag.glob(1)`, `event.tag.glob(1)`, `wip < 2 && size(ready) == 0`,
		`mine == "m"`, `branch == ""`, `"text"`, `1`, `wip`, `ready`, `item`, `item.x`, `tag`, `tag ==`,
		`unknown_var == 1`, `item.fields.kind == "x"`, `wip == "a"`, `tag.matches("[")`, `null`,
	} {
		r := &domain.InstanceRule{When: e, Vars: map[string]string{"mine": "m", "tag": "reserved"}}
		ok, err := ev.EvaluateRuleFilter(r, map[string]any{"tag": "v1", "mine": "m"})
		fmt.Fprintf(&out, "filter %q\n  validate %v\n  evaluate %v %v\n", e, ev.ValidateRuleFilter(r), ok, err)
	}

	newYork, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	from := []time.Time{
		time.Date(2026, 3, 8, 6, 30, 0, 0, time.UTC),
		time.Date(2026, 3, 8, 1, 45, 0, 0, newYork),   // clocks go forward at 2:00
		time.Date(2026, 11, 1, 1, 45, 0, 0, newYork),  // clocks go back at 2:00
		time.Date(2026, 11, 1, 0, 59, 59, 0, newYork), // 1:00 comes twice
	}
	for _, e := range []string{
		"*/15 * * * *", " 30 2 * * * ", "30 1 * * *", "0 9 * * MON-FRI", "0 0 29 2 *", "0 0 31 2 *", "0 0 13 * 5",
		"", "* * * *", "0 * * * * *", "@daily", "TZ=UTC 0 9 * * *", "CRON_TZ=UTC 0 9 * * *", "61 * * * *",
		"x * * * *", "*/0 * * * *", "5-1 * * * *", "0 0 * * 7",
	} {
		sch, err := ev.ParseCron(e)
		fmt.Fprintf(&out, "cron %q %v\n", e, err)
		if err != nil {
			continue
		}
		for _, f := range from {
			fmt.Fprintf(&out, "  %s -> %s\n", f.Format(time.RFC3339), sch.Next(f).Format(time.RFC3339))
		}
	}

	if *update {
		if err := os.WriteFile(golden, []byte(out.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	got, wants := strings.Split(out.String(), "\n"), strings.Split(string(want), "\n")
	for i := range max(len(got), len(wants)) {
		var g, w string
		if i < len(got) {
			g = got[i]
		}
		if i < len(wants) {
			w = wants[i]
		}
		if g != w {
			t.Fatalf("line %d:\n got %s\nwant %s", i+1, g, w)
		}
	}
}
