package media

import (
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

// bannedHTTP are the net/http selectors that build or send a request.
// http.DetectContentType (image.go sniffs bytes it already holds) and the
// other parsing helpers stay allowed.
var bannedHTTP = map[string]bool{
	"Client": true, "Transport": true, "DefaultClient": true, "DefaultTransport": true,
	"Get": true, "Head": true, "Post": true, "PostForm": true,
	"NewRequest": true, "NewRequestWithContext": true,
}

// bannedNet reports a net selector that dials or resolves; net.ParseIP and
// the other parsers stay allowed.
func bannedNet(sel string) bool {
	switch sel {
	case "Dial", "DialTCP", "DialUDP", "DialIP", "DialUnix", "DialTimeout",
		"Dialer", "Resolver", "DefaultResolver":
		return true
	}
	return strings.HasPrefix(sel, "Lookup")
}

// TestKB04_NoMediaPackageOpensArbitraryURLs pins KB-04 (Watchtower never
// opens a link from synced content): no non-test Go file under
// internal/media builds or sends an HTTP request, dials or resolves, and
// the web fetcher package is gone.
func TestKB04_NoMediaPackageOpensArbitraryURLs(t *testing.T) {
	if _, err := os.Stat("webfetch"); !os.IsNotExist(err) {
		t.Errorf("internal/media/webfetch exists (stat err %v); KB-04 removed the web fetcher", err)
	}
	fset := token.NewFileSet()
	scanned := 0
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		scanned++
		// The local names the file gives net/http and net.
		names := map[string]string{}
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if p != "net/http" && p != "net" {
				continue
			}
			name := filepath.Base(p)
			if imp.Name != nil {
				name = imp.Name.Name
			}
			if name == "_" {
				continue
			}
			if name == "." {
				t.Errorf("%s dot-imports %s; the scan cannot see its calls", path, p)
				continue
			}
			names[name] = p
		}
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			id, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			switch names[id.Name] {
			case "net/http":
				if bannedHTTP[sel.Sel.Name] {
					t.Errorf("%s: uses http.%s; internal/media never makes a network request (KB-04)", fset.Position(sel.Pos()), sel.Sel.Name)
				}
			case "net":
				if bannedNet(sel.Sel.Name) {
					t.Errorf("%s: uses net.%s; internal/media never dials or resolves (KB-04)", fset.Position(sel.Pos()), sel.Sel.Name)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scanned == 0 {
		t.Fatal("scanned no Go file: the walk does not start in internal/media")
	}
}
