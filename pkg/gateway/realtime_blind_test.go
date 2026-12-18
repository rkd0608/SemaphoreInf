package gateway

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

// The realtime relay path never parses a frame (ADR-151 §13, R3 test list): the session clock
// and hooks import no decoder, and the functions that touch frames call none. Control
// messages are encoded on their own path (realtime_control.go), never from frame bytes.
func TestRealtimeRelayPathImportsNoDecoder(t *testing.T) {
	fset := token.NewFileSet()
	decoders := []string{"encoding/json", "encoding/xml", "encoding/gob", "google.golang.org/protobuf"}
	for _, file := range []string{"realtime_hooks.go", "realtime_session.go"} {
		parsed, err := parser.ParseFile(fset, file, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, spec := range parsed.Imports {
			for _, decoder := range decoders {
				if strings.HasPrefix(strings.Trim(spec.Path.Value, `"`), decoder) {
					t.Errorf("%s imports %s", file, spec.Path.Value)
				}
			}
		}
	}
	frameFunctions := map[string][]string{
		"app_proxy.go":      {"relay", "awaitRelayEnd", "peerClose"},
		"realtime_calls.go": {"exchangeOffer", "holdSignaling"},
	}
	for file, names := range frameFunctions {
		parsed, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		found := 0
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || !contains(names, fn.Name.Name) {
				continue
			}
			found++
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if pkg, ok := sel.X.(*ast.Ident); ok && (pkg.Name == "json" || pkg.Name == "xml" || pkg.Name == "proto") {
					t.Errorf("%s: %s uses %s.%s", file, fn.Name.Name, pkg.Name, sel.Sel.Name)
				}
				return true
			})
		}
		if found != len(names) {
			t.Fatalf("%s: found %d of %v", file, found, names)
		}
	}
}

func contains(list []string, s string) bool {
	for _, item := range list {
		if item == s {
			return true
		}
	}
	return false
}
