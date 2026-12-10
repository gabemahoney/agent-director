package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// b.uc7 option C: pin removal of the private process protocol and job seams.
// AST nodes ignore comments/docs and permit ordinary foreground hook execution.
func TestClaudeStaticWakeNoStandaloneProcess(t *testing.T) {
	root := filepath.Join("..", "..")
	for _, dir := range []string{"internal/hook", "pkg/api", "cmd/agent-director", "internal/clisetup"} {
		files, err := filepath.Glob(filepath.Join(root, dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range files {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, path, data, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(file, func(n ast.Node) bool {
				switch v := n.(type) {
				case *ast.BasicLit:
					if v.Kind == token.STRING {
						value, _ := strconv.Unquote(v.Value)
						if value == "--claude-startup-wake-job" {
							t.Errorf("%s retains the detached wake process protocol", fset.Position(v.Pos()))
						}
					}
				case *ast.Ident:
					if v.Name == "ScheduleClaudeStartupWake" || v.Name == "ClaudeStartupWake" || v.Name == "SetClaudeSendWakeScheduler" ||
						v.Name == "scheduleClaudeSendWake" || v.Name == "ClaudeSendWakeScheduler" || v.Name == "NewClaudeSendWake" {
						t.Errorf("%s retains removed job/seam %s", fset.Position(v.Pos()), v.Name)
					}
				case *ast.GoStmt:
					if strings.HasPrefix(filepath.Base(path), "busy_send") || strings.HasPrefix(filepath.Base(path), "hook_startup_wake") {
						t.Errorf("%s starts detached work in the wake route", fset.Position(v.Pos()))
					}
				}
				return true
			})
		}
	}
}
