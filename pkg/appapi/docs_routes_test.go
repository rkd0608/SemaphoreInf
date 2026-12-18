package appapi

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The HTTP API reference on the docs site must name every customer route this package
// registers. The test reads the package source (no server, no database), resolves each
// mux.Handle/HandleFunc pattern to its "METHOD /path" string, and looks for it in api.mdx.

const apiReferencePage = "../../docs-site/src/pages/api.mdx"

// undocumentedPrefixes are path prefixes that only operators or platform components call.
// They are deliberately left out of the customer reference.
var undocumentedPrefixes = []string{
	"/v1/operator/",             // operator-only: admin token, fleet limits, reports, build jobs
	"/v1/agent/",                // node agent protocol (agent tokens), not customer clients
	"/v1/worker-enrollment/",    // worker bootstrap and artifact verification
	"/v1/host-enrollment/",      // host bootstrap for operator-run capacity
	"/v1/build-transfers/",      // the build service's private transfer handler
	"/v1/artifact-preparation/", // operator-credential artifact preparation jobs
}

// undocumentedRoutes are single patterns left out of the customer reference.
var undocumentedRoutes = map[string]string{
	"POST /v1/tenants":                      "creates a legacy tenant with the operator admin token",
	"POST /v1/agent-tokens":                 "issues node agent tokens with the operator admin token",
	"POST /v1/billing/stripe/webhook":       "called by Stripe with a signed event, never by customers",
	"GET /v1/auth/callback":                 "the identity provider's redirect target during browser sign-in",
	"/v1/orgs":                              "mount point that hands /v1/orgs to the organization routes listed one by one",
	"GET /v1/models/{owner}/{name}":         "the database model catalog's page route (ADR-152 §7), off unless SEMA_MODEL_CATALOG_DB=1; documented when the catalog ships",
	"POST /v1/orgs/{org}/apps:from-catalog": "dedicated copies of catalog revisions (Plan 39 R5b), off unless SEMA_CATALOG_DEDICATED=1; documented when the catalog ships",
	"POST /v1/orgs/{org}/funnel":            "the console's own funnel beacon (Plan 39 R5b), off unless SEMA_CONSOLE_FUNNEL=1; not a customer API",
	"/v1/orgs/":                             "mount point that hands /v1/orgs/... to the organization routes listed one by one",
}

func TestDocsCoverCustomerRoutes(t *testing.T) {
	routes, err := registeredRoutePatterns(".", "../appauth")
	if err != nil {
		t.Fatal(err)
	}
	// Guard against a parser change that silently finds nothing.
	if len(routes) < 50 {
		t.Fatalf("found only %d route patterns; the source walk is broken", len(routes))
	}
	page, err := os.ReadFile(apiReferencePage)
	if err != nil {
		t.Fatalf("read the API reference: %v", err)
	}
	doc := string(page)
	checked := 0
	for _, route := range routes {
		if skipDocsRoute(route) {
			continue
		}
		checked++
		if !strings.Contains(doc, route) {
			t.Errorf("%s is registered in pkg/appapi but missing from docs-site/src/pages/api.mdx", route)
		}
	}
	if checked == 0 {
		t.Fatal("no customer routes left after exclusions")
	}
}

func skipDocsRoute(route string) bool {
	if _, ok := undocumentedRoutes[route]; ok {
		return true
	}
	_, path, _ := strings.Cut(route, " ")
	for _, prefix := range undocumentedPrefixes {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

// routeSource resolves the string expressions passed to mux registrations.
type routeSource struct {
	fset    *token.FileSet
	funcs   []*ast.FuncDecl
	consts  map[string]ast.Expr // package-level constants of this package
	appauth map[string]ast.Expr // constants of pkg/appauth, referenced as appauth.X
}

// registeredRoutePatterns returns every distinct route pattern registered in dir.
func registeredRoutePatterns(dir, appauthDir string) ([]string, error) {
	src := &routeSource{fset: token.NewFileSet(), consts: map[string]ast.Expr{}, appauth: map[string]ast.Expr{}}
	files, err := parseGoFiles(src.fset, dir)
	if err != nil {
		return nil, err
	}
	auth, err := parseGoFiles(src.fset, appauthDir)
	if err != nil {
		return nil, err
	}
	for _, f := range auth {
		collectConsts(f, src.appauth)
	}
	for _, f := range files {
		collectConsts(f, src.consts)
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil {
				src.funcs = append(src.funcs, fn)
			}
		}
	}
	seen := map[string]bool{}
	var problems []string
	for _, fn := range src.funcs {
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || !isMuxRegistration(call) {
				return true
			}
			values, err := src.eval(call.Args[0], fn, 0)
			if err != nil {
				problems = append(problems, fmt.Sprintf("%s: %v", src.fset.Position(call.Pos()), err))
				return true
			}
			for _, v := range values {
				seen[v] = true
			}
			return true
		})
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("cannot resolve route patterns (teach docs_routes_test.go or exclude them):\n%s", strings.Join(problems, "\n"))
	}
	out := make([]string, 0, len(seen))
	for v := range seen {
		out = append(out, v)
	}
	sort.Strings(out)
	return out, nil
}

func parseGoFiles(fset *token.FileSet, dir string) ([]*ast.File, error) {
	names, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return nil, err
	}
	var files []*ast.File
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	return files, nil
}

func collectConsts(f *ast.File, into map[string]ast.Expr) {
	for _, d := range f.Decls {
		gen, ok := d.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		addValueSpecs(gen, into)
	}
}

func addValueSpecs(gen *ast.GenDecl, into map[string]ast.Expr) {
	for _, spec := range gen.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok || len(vs.Values) != len(vs.Names) {
			continue
		}
		for i, name := range vs.Names {
			into[name.Name] = vs.Values[i]
		}
	}
}

// isMuxRegistration matches mux.Handle(...) and mux.HandleFunc(...) on a ServeMux variable.
func isMuxRegistration(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || (sel.Sel.Name != "Handle" && sel.Sel.Name != "HandleFunc") || len(call.Args) != 2 {
		return false
	}
	recv, ok := sel.X.(*ast.Ident)
	return ok && strings.Contains(strings.ToLower(recv.Name), "mux")
}

const maxRouteEvalDepth = 8

// eval returns every string value expr can take inside fn.
func (s *routeSource) eval(expr ast.Expr, fn *ast.FuncDecl, depth int) ([]string, error) {
	if depth > maxRouteEvalDepth {
		return nil, fmt.Errorf("expression nests too deeply")
	}
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return nil, fmt.Errorf("non-string literal %s", e.Value)
		}
		v, err := strconv.Unquote(e.Value)
		return []string{v}, err
	case *ast.ParenExpr:
		return s.eval(e.X, fn, depth+1)
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return nil, fmt.Errorf("unsupported operator %s", e.Op)
		}
		left, err := s.eval(e.X, fn, depth+1)
		if err != nil {
			return nil, err
		}
		right, err := s.eval(e.Y, fn, depth+1)
		if err != nil {
			return nil, err
		}
		var out []string
		for _, l := range left {
			for _, r := range right {
				out = append(out, l+r)
			}
		}
		return out, nil
	case *ast.SelectorExpr:
		if pkg, ok := e.X.(*ast.Ident); ok && pkg.Name == "appauth" {
			if v, ok := s.appauth[e.Sel.Name]; ok {
				return s.eval(v, nil, depth+1)
			}
		}
		return nil, fmt.Errorf("unknown selector %s", e.Sel.Name)
	case *ast.Ident:
		return s.ident(e, fn, depth)
	}
	return nil, fmt.Errorf("unsupported expression %T", expr)
}

// ident resolves a name: a constant or range value local to fn, a parameter of a closure
// in fn, a parameter of fn itself (through its call sites), then a package constant.
func (s *routeSource) ident(use *ast.Ident, fn *ast.FuncDecl, depth int) ([]string, error) {
	name := use.Name
	if fn != nil {
		if values, found, err := s.localIdent(use, fn, depth); found {
			return values, err
		}
		if values, found, err := s.paramIdent(name, fn, depth); found {
			return values, err
		}
	}
	if v, ok := s.consts[name]; ok {
		return s.eval(v, nil, depth+1)
	}
	return nil, fmt.Errorf("cannot resolve %s", name)
}

// Range values and closure parameters count only where use lies inside their body.
func (s *routeSource) localIdent(use *ast.Ident, fn *ast.FuncDecl, depth int) ([]string, bool, error) {
	name := use.Name
	var (
		values []string
		found  bool
		err    error
	)
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if found {
			return false
		}
		switch st := n.(type) {
		case *ast.DeclStmt:
			gen, ok := st.Decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				return true
			}
			local := map[string]ast.Expr{}
			addValueSpecs(gen, local)
			if v, ok := local[name]; ok {
				found = true
				values, err = s.eval(v, fn, depth+1)
			}
		case *ast.RangeStmt:
			id, ok := st.Value.(*ast.Ident)
			lit, isLit := st.X.(*ast.CompositeLit)
			if !ok || id.Name != name || !isLit || !within(use, st.Body) {
				return true
			}
			found = true
			for _, elt := range lit.Elts {
				v, e := s.eval(elt, fn, depth+1)
				if e != nil {
					err = e
					return false
				}
				values = append(values, v...)
			}
		case *ast.AssignStmt:
			// A closure assigned to a local name: its parameters take the values of the
			// arguments passed where the closure is called in fn.
			if len(st.Lhs) != 1 || len(st.Rhs) != 1 {
				return true
			}
			target, ok := st.Lhs[0].(*ast.Ident)
			lit, isFunc := st.Rhs[0].(*ast.FuncLit)
			if !ok || !isFunc || !within(use, lit.Body) {
				return true
			}
			index := paramIndex(lit.Type, name)
			if index < 0 {
				return true
			}
			found = true
			values, err = s.callArguments(fn, func(call *ast.CallExpr) bool {
				id, ok := call.Fun.(*ast.Ident)
				return ok && id.Name == target.Name
			}, index, depth)
		}
		return true
	})
	return values, found, err
}

// paramIdent resolves a parameter of fn from every call to fn in the package.
func (s *routeSource) paramIdent(name string, fn *ast.FuncDecl, depth int) ([]string, bool, error) {
	index := paramIndex(fn.Type, name)
	if index < 0 {
		return nil, false, nil
	}
	var values []string
	for _, caller := range s.funcs {
		v, err := s.callArguments(caller, func(call *ast.CallExpr) bool {
			switch f := call.Fun.(type) {
			case *ast.Ident:
				return f.Name == fn.Name.Name
			case *ast.SelectorExpr:
				return f.Sel.Name == fn.Name.Name
			}
			return false
		}, index, depth)
		if err != nil {
			return nil, true, err
		}
		values = append(values, v...)
	}
	if len(values) == 0 {
		return nil, true, fmt.Errorf("parameter %s of %s has no resolvable call site", name, fn.Name.Name)
	}
	return values, true, nil
}

func (s *routeSource) callArguments(fn *ast.FuncDecl, match func(*ast.CallExpr) bool, index, depth int) ([]string, error) {
	var (
		values []string
		err    error
	)
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || err != nil || !match(call) || index >= len(call.Args) {
			return err == nil
		}
		v, e := s.eval(call.Args[index], fn, depth+1)
		if e != nil {
			err = e
			return false
		}
		values = append(values, v...)
		return true
	})
	return values, err
}

func paramIndex(ft *ast.FuncType, name string) int {
	i := 0
	for _, field := range ft.Params.List {
		if len(field.Names) == 0 {
			i++
			continue
		}
		for _, n := range field.Names {
			if n.Name == name {
				return i
			}
			i++
		}
	}
	return -1
}

func within(use ast.Node, body ast.Node) bool {
	return body != nil && use.Pos() >= body.Pos() && use.End() <= body.End()
}
