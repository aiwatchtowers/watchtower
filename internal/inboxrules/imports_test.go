package inboxrules

import (
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

// internal/db imports this package to match inside its transactions, so
// this package can import nothing of Watchtower.
func TestImportsNoWatchtowerPackage(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), e.Name(), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		checked++
		for _, imp := range f.Imports {
			if strings.HasPrefix(strings.Trim(imp.Path.Value, `"`), "watchtower/") {
				t.Errorf("%s imports %s", e.Name(), imp.Path.Value)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no source file was checked")
	}
}
