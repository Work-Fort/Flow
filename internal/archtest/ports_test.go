// SPDX-License-Identifier: Apache-2.0

// Package archtest checks the import boundaries of the hexagonal architecture:
// the domain depends on nothing outside it, the application only on ports, and
// cmd/ wires the adapters of internal/infra to them.
package archtest

import (
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	module = "github.com/Work-Fort/Flow"
	infra  = module + "/internal/infra"
	domain = module + "/internal/domain"
)

// appPackages may use ports only. Their subpackages count too.
var appPackages = []string{
	"autoswitch", "background", "bot", "ceremony", "daemon", "notifications", "pendingwakes", "policy", "provisioning",
	"publication", "pushwake", "scheduler", "schedules", "wakecontroller", "workflow",
}

// domainForbiddenStd are the packages of the standard library that belong in
// adapters.
var domainForbiddenStd = []string{"database/sql", "net/http", "net/rpc", "os/exec"}

// under reports whether pkg is one of roots or inside one.
func under(pkg string, roots ...string) bool {
	return slices.ContainsFunc(roots, func(r string) bool { return pkg == r || strings.HasPrefix(pkg, r+"/") })
}

func isStd(pkg string) bool {
	first, _, _ := strings.Cut(pkg, "/")
	return !strings.Contains(first, ".")
}

// graph has the imports of every package of the module, by import path. Test
// files are left out: they may wire adapters. Build tags are ignored, so files
// for any of them count.
type graph map[string][]string

func readGraph(t *testing.T, root string) graph {
	t.Helper()
	g := graph{}
	err := filepath.WalkDir(root, func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); file != root && (n == "testdata" || n == "node_modules" || n == "vendor" || n[0] == '.' || n[0] == '_') {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, filepath.Dir(file))
		if err != nil {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		pkg := path.Join(module, filepath.ToSlash(rel))
		g[pkg] = slices.Grow(g[pkg], len(f.Imports))
		for _, spec := range f.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			if !slices.Contains(g[pkg], imported) {
				g[pkg] = append(g[pkg], imported)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// violations returns the imports that go around the ports, sorted.
func (g graph) violations() []string {
	var out []string
	add := func(pkg, imported, why string) {
		out = append(out, strings.TrimPrefix(pkg, module+"/")+" imports "+strings.TrimPrefix(imported, module+"/")+": "+why)
	}
	apps := make([]string, len(appPackages))
	for i, p := range appPackages {
		apps[i] = module + "/internal/" + p
	}
	for pkg, imports := range g {
		if under(pkg, domain) {
			for _, i := range imports {
				switch {
				case under(i, module):
					if !under(i, domain) {
						add(pkg, i, "the domain depends on no other package of Flow")
					}
				case isStd(i):
					if under(i, domainForbiddenStd...) {
						add(pkg, i, "I/O belongs in an adapter")
					}
				default:
					add(pkg, i, "the domain uses only the standard library; put libraries behind a port, and map wire types in internal/wiremap or an adapter")
				}
			}
		}
		if under(pkg, module+"/internal/schedules") && slices.Contains(imports, "net/http") {
			add(pkg, "net/http", "webhooks go out through schedules.WebhookDeliverer")
		}
		if under(pkg, apps...) {
			for _, chain := range g.infraChains(pkg) {
				add(pkg, chain, "use a port, and wire the adapter in cmd/")
			}
		}
	}
	slices.Sort(out)
	return out
}

// infraChains returns the adapters that pkg imports, also through packages of
// Flow in between, each with the way to it.
func (g graph) infraChains(pkg string) []string {
	var out []string
	seen := map[string]bool{pkg: true}
	var walk func(pkg, way string)
	walk = func(pkg, way string) {
		for _, i := range g[pkg] {
			if !under(i, module) || seen[i] {
				continue
			}
			seen[i] = true
			if under(i, infra) {
				out = append(out, way+i)
				continue
			}
			walk(i, way+i+" -> ")
		}
	}
	walk(pkg, "")
	return out
}

func TestNothingGoesAroundThePorts(t *testing.T) {
	root := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatal(err)
	}
	g := readGraph(t, root)
	// A package that was renamed must not drop out unnoticed.
	for _, p := range append([]string{"domain", "infra/sqlite"}, appPackages...) {
		if _, ok := g[module+"/internal/"+p]; !ok {
			t.Errorf("internal/%s has no Go files; update the list of packages", p)
		}
	}
	for _, v := range g.violations() {
		t.Error(v)
	}
}

// reaches returns the ways from pkg to packages under one of roots, also through
// packages of Flow in between.
func (g graph) reaches(pkg string, roots ...string) []string {
	var out []string
	seen := map[string]bool{pkg: true}
	var walk func(pkg, way string)
	walk = func(pkg, way string) {
		for _, i := range g[pkg] {
			if seen[i] {
				continue
			}
			seen[i] = true
			if under(i, roots...) {
				out = append(out, way+i)
			} else if under(i, module) {
				walk(i, way+i+" -> ")
			}
		}
	}
	walk(pkg, "")
	return out
}

// TestEmbedLeavesTheProcessAlone checks that pkg/embed, which runs in a program with
// other services, doesn't get at what belongs to the whole process.
func TestEmbedLeavesTheProcessAlone(t *testing.T) {
	g := readGraph(t, filepath.Join("..", ".."))
	const embed = module + "/pkg/embed"
	if len(g[embed]) == 0 {
		t.Fatal("pkg/embed has no Go files")
	}
	for _, way := range g.reaches(embed, "os/signal", "flag", "github.com/spf13", module+"/cmd", module+"/internal/config") {
		t.Errorf("pkg/embed -> %s: flags, signals, the environment and config files belong to the program", way)
	}
	if len(g.reaches(module+"/cmd/daemon", "os/signal")) == 0 {
		t.Error("the check doesn't find the signals of cmd/daemon")
	}
}

// TestViolationsAreFound checks the check: each import added to the clean graph
// has to be reported.
func TestViolationsAreFound(t *testing.T) {
	const helper = module + "/internal/helper"
	clean := graph{
		domain:                         {"context"},
		module + "/internal/schedules": {"net/url", domain, "github.com/Work-Fort/Proto/wire"},
		module + "/internal/daemon":    {"net/http", domain, helper, "github.com/danielgtaylor/huma/v2"},
		helper:                         {domain},
		infra + "/sqlite":              {"database/sql", domain},
		module + "/cmd/daemon":         {infra + "/sqlite", module + "/internal/daemon"},
	}
	if v := clean.violations(); len(v) != 0 {
		t.Fatalf("clean graph: %v", v)
	}
	bad := map[string][]string{
		domain: {
			infra + "/sqlite", helper, "database/sql", "net/http", "net/http/httptest", "github.com/jackc/pgx/v5", "modernc.org/sqlite",
			"github.com/danielgtaylor/huma/v2", "github.com/mark3labs/mcp-go/mcp", "github.com/Work-Fort/Proto/wire",
			"github.com/Work-Fort/Proto/gen/go/workfort/flow/v1", "google.golang.org/protobuf/proto",
			"github.com/google/cel-go/cel", "github.com/robfig/cron/v3", "github.com/google/uuid",
		},
		module + "/internal/schedules":  {"net/http", infra},
		module + "/internal/daemon":     {infra + "/hive"},
		module + "/internal/daemon/sub": {infra + "/hive"},
		helper:                          {infra + "/hive"}, // reached from the daemon
	}
	for pkg, imports := range bad {
		for _, i := range imports {
			g := maps.Clone(clean)
			g[pkg] = append(slices.Clone(g[pkg]), i)
			if v := g.violations(); len(v) == 0 {
				t.Errorf("%s may import %s", pkg, i)
			}
		}
	}
}
