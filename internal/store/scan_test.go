package store

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEveryQueryChecksRowsErr(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(filepath.Clean(name))
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			fn, ok := n.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				return true
			}
			var queries []token.Pos
			var hasRowsErr bool
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				switch sel.Sel.Name {
				case "Query", "QueryContext":
					queries = append(queries, sel.Sel.Pos())
				case "Err":
					if id, ok := sel.X.(*ast.Ident); ok && (id.Name == "rows" || strings.Contains(strings.ToLower(id.Name), "row")) {
						hasRowsErr = true
					}
				}
				return true
			})
			if len(queries) > 0 && !hasRowsErr {
				t.Errorf("%s:%s queries without rows.Err() in the same function", name, fn.Name.Name)
			}
			return true
		})
	}
}
