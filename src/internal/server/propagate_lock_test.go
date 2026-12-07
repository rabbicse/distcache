package server

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"strings"
	"testing"
)

// TestPropagatorLock_OnlyThroughHelpers fails when any non-test file in the
// package locks, unlocks or try-locks the propagator's mu directly instead
// of going through propagator.lock and propagator.unlock. Calls inside the
// helpers themselves (lock, unlock, tryDrain) are allowed. The check is
// textual on the AST: the receiver of mu must be p, or an expression ending
// in "propagator", so r.mu, sh.mu and ackMu are never flagged.
func TestPropagatorLock_OnlyThroughHelpers(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{"lock": true, "unlock": true, "tryDrain": true}
	methods := map[string]bool{"Lock": true, "Unlock": true, "TryLock": true, "RLock": true, "RUnlock": true}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			if fd.Recv != nil && allowed[fd.Name.Name] {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || !methods[sel.Sel.Name] {
					return true
				}
				mu, ok := sel.X.(*ast.SelectorExpr)
				if !ok || mu.Sel.Name != "mu" {
					return true
				}
				x := types.ExprString(mu.X)
				if x == "p" || strings.HasSuffix(x, "propagator") {
					t.Errorf("%s: %s.mu.%s called directly; use %s.lock/unlock",
						fset.Position(call.Pos()), x, sel.Sel.Name, x)
				}
				return true
			})
		}
	}
}
