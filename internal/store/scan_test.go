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
			var queryN, errN, closeN int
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
					queryN++
				case "Err":
					if isRowsRecv(sel.X) {
						errN++
					}
				case "Close":
					if isRowsRecv(sel.X) {
						closeN++
					}
				}
				return true
			})
			if queryN == 0 {
				return true
			}
			if errN < queryN {
				t.Errorf("%s:%s: %d Query/QueryContext but %d rows.Err() (need one per query)", name, fn.Name.Name, queryN, errN)
			}
			if closeN < queryN {
				t.Errorf("%s:%s: %d Query/QueryContext but %d rows.Close() (need one per query)", name, fn.Name.Name, queryN, closeN)
			}
			return true
		})
	}
}

func isRowsRecv(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	if !ok {
		return false
	}
	return id.Name == "rows" || strings.Contains(strings.ToLower(id.Name), "row")
}
