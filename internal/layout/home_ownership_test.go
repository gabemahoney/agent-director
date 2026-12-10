package layout_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// b.n81: every production HOME resolver belongs to layout. Parse all platform
// sources, without build-tag filtering, so a Darwin-only resolver cannot escape.
func TestN81HomeResolutionOwnership(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "node_modules" || d.Name() == "vendor" || rel == "test" || rel == "tickets" || rel == "internal/testsupport" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		count++
		for _, site := range n81HomeReads(t, rel, string(data)) {
			t.Errorf("HOME resolved outside layout resolver: %s", site)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if count == 0 {
		t.Fatal("source ownership scan found no production Go files")
	}
}

// n81HomeReads uses import identities and AST parents, not matching comments,
// diagnostics, writes or an entire package allowlist. Resolver names define
// the sole ownership boundary; its source file may change during refactoring.
func n81HomeReads(t *testing.T, path, source string) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, source, 0)
	if err != nil {
		t.Fatal(err)
	}
	osNames := map[string]bool{}
	for _, imp := range f.Imports {
		if imp.Path.Value == `"os"` {
			name := "os"
			if imp.Name != nil {
				name = imp.Name.Name
			}
			osNames[name] = true
		}
	}
	str := func(e ast.Expr) string {
		if lit, ok := e.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			s, _ := strconv.Unquote(lit.Value)
			return s
		}
		return ""
	}
	var sites []string
	for _, decl := range f.Decls {
		fn, isFunc := decl.(*ast.FuncDecl)
		if isFunc && filepath.ToSlash(filepath.Dir(path)) == "internal/layout" && fn.Recv == nil && (fn.Name.Name == "HomeDir" || fn.Name.Name == "HomeDirFrom" || fn.Name.Name == "ValidateHome") {
			continue
		}
		var stack []ast.Node
		ast.Inspect(decl, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return false
			}
			var parent ast.Node
			if len(stack) > 0 {
				parent = stack[len(stack)-1]
			}
			stack = append(stack, n)
			forbidden := false
			switch node := n.(type) {
			case *ast.CallExpr:
				name := ""
				if sel, ok := node.Fun.(*ast.SelectorExpr); ok {
					if id, ok := sel.X.(*ast.Ident); ok && osNames[id.Name] {
						name = sel.Sel.Name
					}
				} else if id, ok := node.Fun.(*ast.Ident); ok && osNames["."] {
					name = id.Name
				}
				forbidden = name == "UserHomeDir" || (name == "Getenv" || name == "LookupEnv") && len(node.Args) == 1 && str(node.Args[0]) == "HOME"
				// The sole approved raw process-HOME comparison: Cursor MCP scope.
				if forbidden && name == "Getenv" && path == "cmd/agent-director/serve_cmd.go" && isFunc && fn.Name.Name == "cursorMCPScope" {
					if cmp, ok := parent.(*ast.BinaryExpr); ok && cmp.Op == token.NEQ && cmp.X == node {
						if sel, ok := cmp.Y.(*ast.SelectorExpr); ok && sel.Sel.Name == "Home" {
							if id, ok := sel.X.(*ast.Ident); ok && id.Name == "scope" {
								forbidden = false
							}
						}
					}
				}
			case *ast.IndexExpr:
				// Composed environment reads must use the resolver too. Assigning
				// HOME into a child environment is deliberately permitted.
				forbidden = str(node.Index) == "HOME"
				if assign, ok := parent.(*ast.AssignStmt); ok && assign.Tok == token.ASSIGN {
					for _, lhs := range assign.Lhs {
						if lhs == node {
							forbidden = false
						}
					}
				}
			}
			if forbidden {
				sites = append(sites, fmt.Sprintf("%s:%d", path, fset.Position(n.Pos()).Line))
			}
			return true
		})
	}
	return sites
}

// b.n81: negative controls prove aliases, platform files and composed HOME
// reads fail, while scope comparison, env writes and fixed strings pass.
func TestN81HomeOwnershipControls(t *testing.T) {
	for _, tc := range []struct {
		name, path, source string
		want               int
	}{
		{"aliased-os", "internal/example/home_darwin.go", `package x; import sys "os"; func f() { _, _ = sys.UserHomeDir(); _ = sys.Getenv("HOME"); _, _ = sys.LookupEnv("HOME") }`, 3},
		{"dot-os", "internal/example/home.go", `package x; import . "os"; func f() { _, _ = UserHomeDir() }`, 1},
		{"composed", "internal/example/home.go", `package x; func f(env map[string]string) { _ = env["HOME"] }`, 1},
		{"writes-and-strings", "internal/example/home.go", `package x; import "os"; func f(env map[string]string) { env["HOME"] = "/selected"; _ = os.Setenv("HOME", "/selected"); _ = "HOME must be absolute"; _ = os.Getenv("CODEX_HOME") }`, 0},
		{"resolver", "internal/layout/home.go", `package layout; import "os"; func HomeDir() { _, _ = os.UserHomeDir() }; func HomeDirFrom(env map[string]string) { _ = env["HOME"] }`, 0},
		{"other-layout-function", "internal/layout/tilde.go", `package layout; import "os"; func ExpandTilde() { _ = os.Getenv("HOME") }`, 1},
		{"exact-scope", "cmd/agent-director/serve_cmd.go", `package main; import "os"; func cursorMCPScope() { if os.Getenv("HOME") != scope.Home {} }`, 0},
		{"scope-extra-read", "cmd/agent-director/serve_cmd.go", `package main; import "os"; func cursorMCPScope() { _ = os.Getenv("HOME") }`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := n81HomeReads(t, tc.path, tc.source); len(got) != tc.want {
				t.Errorf("sites=%v; want %d", got, tc.want)
			}
		})
	}
}
