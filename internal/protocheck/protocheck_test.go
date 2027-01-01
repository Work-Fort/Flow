// SPDX-License-Identifier: Apache-2.0
package protocheck

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite untyped.txt")

const (
	allowlist = "untyped.txt"
	humaPath  = "github.com/danielgtaylor/huma/v2"
	wirePath  = "github.com/Work-Fort/Proto/wire"
	svcPath   = "github.com/Work-Fort/Flow/internal/infra/svcclient"
)

// notServices are the files (path prefixes) whose HTTP calls don't go to
// another WorkFort service.
var notServices = []string{
	"internal/audit/",        // S3
	"internal/auth/",         // OIDC issuer
	"internal/media/",        // S3
	"internal/infra/github/", // GitHub
	"internal/schedules/",    // signed webhooks to any receiver
	"internal/webhookout/",   // signed webhooks to any receiver
	"internal/infra/runtime/docker/account.go",
	"internal/infra/runtime/docker/agent.go",
	"internal/infra/runtime/docker/driver.go",
	"internal/infra/runtime/docker/engine.go", // container engine
	"internal/infra/runtime/docker/inspect.go",
	"internal/infra/runtime/docker/provider_check.go",
	"internal/infra/runtime/docker/signin.go",
	"pkg/client/",    // calls Flow itself: its routes are checked
	"cmd/mcpbridge/", // forwards MCP to Flow
}

// nonJSONRoutes are the operations that answer with text or a file instead of
// JSON, so there is nothing to type (Proto's docs/service-calls.md, "None: not
// JSON"). Each must return a huma.StreamResponse; its request is still checked.
var nonJSONRoutes = []string{
	"get-worker-job-log", // text/plain
	"sample-stream",      // testdata/sample
	"sample-not-a-stream",
}

// noBodyRoutes are plain handlers that neither read a body nor answer a success
// with one.
var noBodyRoutes = []string{
	"DELETE /v1/me/push-registrations/{registration_id}", // 204
	"GET /healthz", // the status code is the answer
	"GET /readyz",
}

// typedRequests are the packages whose request bodies all have a Proto type.
// There, only the listed functions may make a request with a body, and nothing
// may write JSON by hand. A finding can't go in untyped.txt. A body that has no
// Proto type yet needs an entry here with the work item that adds the type.
var typedRequests = map[string][]string{
	"internal/infra/sharkfin": {
		"restClient.send",          // takes only a proto.Message
		"Adapter.UploadAttachment", // the body is the file
	},
	"internal/protocheck/testdata/requests": {"do"},
}

// requestKey starts the findings in typedRequests.
const requestKey = "request "

const allowlistHead = `# Flow routes and service calls whose bodies have no Proto type yet.
# See doc.go. Lines are only ever removed; a call that occurs twice in a
# function is listed twice.
#
#   route <operation ID> request|response    a Huma operation's body
#   route <pattern>                          a plain handler
#   client <package>.<function> <type>       a body sent to or read from a service
`

func TestNoNewUntypedCalls(t *testing.T) {
	found := scan(t, "../..")
	if len(found) == 0 {
		t.Fatal("found no routes or calls at all: the scan is broken")
	}
	found = slices.DeleteFunc(found, func(f finding) bool {
		if !strings.HasPrefix(f.key, requestKey) {
			return false
		}
		t.Errorf("%s: %q: every request body of this package must be a Proto type, written by its client (see typedRequests).", f.pos, f.key)
		return true
	})
	if *update {
		if err := os.WriteFile(allowlist, []byte(allowlistHead+strings.Join(lines(found), "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	data, err := os.ReadFile(allowlist)
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string]int{}
	for l := range strings.Lines(string(data)) {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			allowed[l]++
		}
	}
	for _, f := range found {
		if allowed[f.key]--; allowed[f.key] < 0 {
			t.Errorf("%s: %q has no Proto type. Use the generated type (add it to Proto first if there is none).", f.pos, f.key)
		}
	}
	for key, n := range allowed {
		if n > 0 {
			t.Errorf("%s: %q is typed or gone now: remove its line", allowlist, key)
		}
	}
}

// TestScan checks the scanner itself on a small package.
func TestScan(t *testing.T) {
	got := lines(scan(t, "testdata/sample"))
	want := []string{
		"client internal/protocheck/testdata/sample.Client.Get struct",
		"client internal/protocheck/testdata/sample.Client.Post map[string]string",
		"route POST /plain",
		"route sample-not-a-stream response",
		"route unlisted-stream response",
		"route untyped-op request",
		"route untyped-op response",
	}
	if !slices.Equal(got, want) {
		t.Errorf("scan =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestScanTypedRequests checks the stricter rule for typedRequests.
func TestScanTypedRequests(t *testing.T) {
	got := lines(scan(t, "testdata/requests"))
	const pkg = "request internal/protocheck/testdata/requests."
	want := []string{
		pkg + "Encodes json.NewEncoder",
		pkg + "Marshals json.Marshal",
		pkg + "Posts http.Post",
		pkg + "Requests http.NewRequest",
	}
	if !slices.Equal(got, want) {
		t.Errorf("scan =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestTypedRequestsExist fails when an entry of typedRequests names a package
// or function that is gone, which would switch the rule off unnoticed.
func TestTypedRequestsExist(t *testing.T) {
	for dir, funcs := range typedRequests {
		pkgs, err := filepath.Glob(filepath.Join("../..", dir, "*.go"))
		if err != nil || len(pkgs) == 0 {
			t.Errorf("%s: no Go files (%v)", dir, err)
		}
		declared := map[string]bool{}
		for _, name := range pkgs {
			f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range f.Decls {
				declared[declName(d)] = true
			}
		}
		for _, fn := range funcs {
			if !declared[fn] {
				t.Errorf("%s has no function %s", dir, fn)
			}
		}
	}
}

type finding struct{ key, pos string }

func lines(fs []finding) []string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = f.key
	}
	slices.Sort(out)
	return out
}

type listedPackage struct {
	ImportPath, Dir, Export string
	GoFiles                 []string
	Module                  *struct {
		Main bool
		Dir  string
	}
}

// scan type-checks the main module in dir and returns its untyped bodies.
func scan(t *testing.T, dir string) []finding {
	t.Helper()
	cmd := exec.Command("go", "list", "-export", "-deps", "-json=ImportPath,Dir,Export,GoFiles,Module", "./...")
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, stderr.String())
	}
	exports := map[string]string{}
	var own []listedPackage
	for dec := json.NewDecoder(bytes.NewReader(out)); ; {
		var p listedPackage
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		exports[p.ImportPath] = p.Export
		if p.Module != nil && p.Module.Main {
			own = append(own, p)
		}
	}
	fset := token.NewFileSet()
	imp := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		if exports[path] == "" {
			return nil, fmt.Errorf("no export data for %s", path)
		}
		return os.Open(exports[path])
	})
	var found []finding
	for _, p := range own {
		rel, _ := filepath.Rel(p.Module.Dir, p.Dir)
		if strings.HasSuffix(rel, "/storetest") { // fake services for tests
			continue
		}
		s := &scanner{fset: fset, dir: filepath.ToSlash(rel), root: p.Module.Dir, funcs: map[types.Object]*ast.FuncDecl{},
			info: &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Uses: map[*ast.Ident]types.Object{}, Defs: map[*ast.Ident]types.Object{}}}
		for _, name := range p.GoFiles {
			f, err := parser.ParseFile(fset, filepath.Join(p.Dir, name), nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			s.files = append(s.files, f)
		}
		if s.pkg, err = (&types.Config{Importer: imp}).Check(p.ImportPath, fset, s.files, s.info); err != nil {
			t.Fatalf("type-check %s: %v", p.ImportPath, err)
		}
		found = append(found, s.scan()...)
	}
	return found
}

type scanner struct {
	fset      *token.FileSet
	dir, root string
	pkg       *types.Package
	files     []*ast.File
	info      *types.Info
	funcs     map[types.Object]*ast.FuncDecl
	found     []finding
}

func (s *scanner) add(n ast.Node, format string, args ...any) {
	pos := s.fset.Position(n.Pos())
	rel, _ := filepath.Rel(s.root, pos.Filename)
	s.found = append(s.found, finding{fmt.Sprintf(format, args...), fmt.Sprintf("%s:%d", filepath.ToSlash(rel), pos.Line)})
}

func (s *scanner) scan() []finding {
	for _, f := range s.files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok {
				s.funcs[s.info.Defs[fd.Name]] = fd
			}
		}
	}
	// Files that make HTTP calls, and in an adapter all files of its package.
	client := map[string]bool{}
	adapter := false
	for id, o := range s.info.Uses {
		if isFunc(o, "net/http", "NewRequest", "NewRequestWithContext") || (o.Pkg() != nil && o.Pkg().Path() == svcPath) {
			client[s.fset.Position(id.Pos()).Filename] = true
			adapter = strings.HasPrefix(s.dir, "internal/infra/")
		}
	}
	for _, f := range s.files {
		file := s.fset.Position(f.Pos()).Filename
		rel, _ := filepath.Rel(s.root, file)
		calls := (adapter || client[file]) && !slices.ContainsFunc(notServices, func(p string) bool { return strings.HasPrefix(filepath.ToSlash(rel), p) })
		for _, d := range f.Decls {
			ast.Inspect(d, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				s.route(d, call)
				s.typedRequest(d, call)
				if calls {
					s.clientCall(d, call)
				}
				return true
			})
		}
	}
	return s.found
}

// callee is the function or method a call names, nil for others.
func (s *scanner) callee(call *ast.CallExpr) types.Object {
	fun := ast.Unparen(call.Fun)
	switch x := fun.(type) {
	case *ast.IndexExpr:
		fun = x.X
	case *ast.IndexListExpr:
		fun = x.X
	}
	switch x := fun.(type) {
	case *ast.Ident:
		return s.info.Uses[x]
	case *ast.SelectorExpr:
		return s.info.Uses[x.Sel]
	}
	return nil
}

func isFunc(o types.Object, pkg string, names ...string) bool {
	f, ok := o.(*types.Func)
	return ok && f.Pkg() != nil && f.Pkg().Path() == pkg && slices.Contains(names, f.Name())
}

// ---- routes

func (s *scanner) route(in ast.Decl, call *ast.CallExpr) {
	o := s.callee(call)
	switch {
	case isFunc(o, humaPath, "Register") && len(call.Args) == 3:
		id := s.operationID(in, call.Args[1])
		if id == "" {
			s.add(call, "route %s.%s (operation ID not found)", s.dir, declName(in))
			return
		}
		sig, ok := s.info.TypeOf(call.Args[2]).Underlying().(*types.Signature)
		if !ok {
			return
		}
		reads, writes := s.usesWire(call.Args[2])
		if !bodyTyped(sig.Params().At(1).Type(), s.pkg, reads) {
			s.add(call, "route %s request", id)
		}
		out := sig.Results().At(0).Type()
		if slices.Contains(nonJSONRoutes, id) && isStream(out) {
			return
		}
		if !bodyTyped(out, s.pkg, writes) {
			s.add(call, "route %s response", id)
		}
	case isFunc(o, humaPath, "Get", "Post", "Put", "Patch", "Delete", "Head", "AutoRegister"):
		s.add(call, "route %s.%s (use huma.Register)", s.dir, declName(in))
	case isFunc(o, "net/http", "Handle", "HandleFunc") && len(call.Args) == 2:
		if reads, writes := s.usesWire(call.Args[1]); !reads && !writes {
			pattern := s.constant(call.Args[0])
			if slices.Contains(noBodyRoutes, pattern) {
				return
			}
			if pattern == "" {
				pattern = s.dir + "." + declName(in)
			}
			s.add(call, "route %s", pattern)
		}
	}
}

// isStream reports whether the Huma output t is a huma.StreamResponse.
func isStream(t types.Type) bool {
	n, ok := types.Unalias(deref(t)).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == humaPath && n.Obj().Name() == "StreamResponse"
}

// bodyTyped reports whether the Huma input or output p has no body, or a
// typed one. Raw bytes count as typed when the handler uses Proto's wire package.
func bodyTyped(p types.Type, pkg *types.Package, wire bool) bool {
	for _, name := range []string{"Body", "RawBody"} {
		f, _, _ := types.LookupFieldOrMethod(p, true, pkg, name)
		v, ok := f.(*types.Var)
		if !ok {
			continue
		}
		if isProto(v.Type()) {
			return true
		}
		if isBytes(v.Type()) && wire {
			return true
		}
		return false
	}
	return true
}

// usesWire reports whether the code under n, with the functions of this
// package it refers to, decodes and encodes with Proto's wire package.
func (s *scanner) usesWire(n ast.Node) (reads, writes bool) {
	seen := map[types.Object]bool{}
	var walk func(ast.Node)
	walk = func(n ast.Node) {
		ast.Inspect(n, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if !ok {
				return true
			}
			o := s.info.Uses[id]
			reads = reads || isFunc(o, wirePath, "Unmarshal", "UnmarshalStandardWebhook")
			writes = writes || isFunc(o, wirePath, "Marshal", "MarshalStandardWebhook")
			if fd := s.funcs[o]; o != nil && fd != nil && fd.Body != nil && !seen[o] {
				seen[o] = true
				walk(fd.Body)
			}
			return true
		})
	}
	walk(n)
	return reads, writes
}

// operationID finds the ID in a huma.Operation literal, in the first string
// given to a helper that builds one, or where a variable is set to either.
func (s *scanner) operationID(in ast.Decl, e ast.Expr) string {
	switch x := ast.Unparen(e).(type) {
	case *ast.CompositeLit:
		for _, el := range x.Elts {
			if kv, ok := el.(*ast.KeyValueExpr); ok {
				if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "OperationID" {
					return s.constant(kv.Value)
				}
			}
		}
	case *ast.CallExpr:
		for _, a := range x.Args {
			if id := s.constant(a); id != "" {
				return id
			}
			if id := s.operationID(in, a); id != "" {
				return id
			}
		}
	case *ast.Ident:
		id := ""
		ast.Inspect(in, func(n ast.Node) bool {
			as, ok := n.(*ast.AssignStmt)
			if !ok || len(as.Lhs) != len(as.Rhs) {
				return true
			}
			for i, l := range as.Lhs {
				if li, ok := l.(*ast.Ident); ok && id == "" && s.info.Defs[li] != nil && s.info.Defs[li] == s.info.Uses[x] {
					id = s.operationID(in, as.Rhs[i])
				}
			}
			return true
		})
		return id
	}
	return ""
}

func (s *scanner) constant(e ast.Expr) string {
	if v := s.info.Types[e].Value; v != nil && v.Kind() == constant.String {
		return constant.StringVal(v)
	}
	return ""
}

// ---- calls to services

// clientCall flags each body that is neither a Proto message nor raw JSON and
// is given as an `any` to encoding/json or to a function of a client package.
func (s *scanner) clientCall(in ast.Decl, call *ast.CallExpr) {
	f, ok := s.callee(call).(*types.Func)
	if !ok || f.Pkg() == nil {
		return
	}
	if p := f.Pkg().Path(); p != "encoding/json" && p != svcPath && p != s.pkg.Path() {
		return
	}
	sig := f.Type().(*types.Signature)
	for i, a := range call.Args {
		if i >= sig.Params().Len() || (sig.Variadic() && i == sig.Params().Len()-1) {
			break
		}
		if pt, ok := sig.Params().At(i).Type().Underlying().(*types.Interface); !ok || !pt.Empty() {
			continue
		}
		at := s.info.TypeOf(a)
		if b, ok := at.(*types.Basic); ok && b.Kind() == types.UntypedNil {
			continue
		}
		if types.IsInterface(at) || isProto(at) || isRaw(at) {
			continue
		}
		s.add(a, "client %s.%s %s", s.dir, declName(in), typeName(at))
	}
}

// typedRequest flags, in the packages of typedRequests, JSON written by hand
// and requests with a body outside the listed functions.
func (s *scanner) typedRequest(in ast.Decl, call *ast.CallExpr) {
	allowed, ok := typedRequests[s.dir]
	if !ok {
		return
	}
	o := s.callee(call)
	switch {
	case isFunc(o, "encoding/json", "Marshal", "MarshalIndent", "NewEncoder"):
	case slices.Contains(allowed, declName(in)):
		return
	case isFunc(o, "net/http", "NewRequest", "NewRequestWithContext"):
		if s.info.Types[call.Args[len(call.Args)-1]].IsNil() {
			return
		}
	case isFunc(o, "net/http", "Post", "PostForm"): // also the methods of http.Client
	default:
		return
	}
	s.add(call, requestKey+"%s.%s %s.%s", s.dir, declName(in), o.Pkg().Name(), o.Name())
}

func deref(t types.Type) types.Type {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		return p.Elem()
	}
	return t
}

func isProto(t types.Type) bool {
	return types.NewMethodSet(types.NewPointer(deref(t))).Lookup(nil, "ProtoReflect") != nil
}

func isBytes(t types.Type) bool {
	sl, ok := deref(t).Underlying().(*types.Slice)
	if !ok {
		return false
	}
	b, ok := sl.Elem().Underlying().(*types.Basic)
	return ok && b.Kind() == types.Byte
}

// isRaw reports whether t is JSON that is not decoded yet: bytes, a list or map
// of json.RawMessage, or a single string or number.
func isRaw(t types.Type) bool {
	switch u := deref(t).Underlying().(type) {
	case *types.Slice:
		return isBytes(t) || isBytes(u.Elem())
	case *types.Map:
		return isBytes(u.Elem())
	case *types.Basic:
		return true
	}
	return false
}

func typeName(t types.Type) string {
	t = deref(t)
	name := types.TypeString(t, func(p *types.Package) string { return p.Name() })
	if strings.Contains(name, "struct{") {
		return "struct"
	}
	return name
}

func declName(d ast.Decl) string {
	fd, ok := d.(*ast.FuncDecl)
	if !ok {
		return "var"
	}
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return fd.Name.Name
	}
	t := fd.Recv.List[0].Type
	if st, ok := t.(*ast.StarExpr); ok {
		t = st.X
	}
	return types.ExprString(t) + "." + fd.Name.Name
}
