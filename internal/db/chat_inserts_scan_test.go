package db

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// chatMessageInsert matches an INSERT into chat_messages in Go source.
var chatMessageInsert = regexp.MustCompile(`(?i)\bINSERT\s+(?:OR\s+\w+\s+)?INTO\s+chat_messages\b`)

// chatInsertsLinkedElsewhere are the writers allowed to insert without
// LinkChatRowTx: the main chat's insertMessageTx links its rows itself
// (parent_id in the insert, the leaf moved by its caller) and never writes a
// Watchman chat (requireMainChat).
var chatInsertsLinkedElsewhere = map[string]bool{
	"chatstore/store.go:insertMessageTx": true,
}

// unlinkedChatInserts parses one Go file and answers the functions that
// insert into chat_messages more often than they call LinkChatRowTx,
// keyed "<rel>:<func>", and every inserting function it saw.
func unlinkedChatInserts(t *testing.T, rel string, src []byte) (unlinked, inserting []string) {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, rel, src, 0)
	require.NoError(t, err, rel)
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		inserts, links := 0, 0
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.BasicLit:
				if x.Kind == token.STRING && chatMessageInsert.MatchString(x.Value) {
					inserts++
				}
			case *ast.CallExpr:
				var name string
				switch fun := x.Fun.(type) {
				case *ast.Ident:
					name = fun.Name
				case *ast.SelectorExpr:
					name = fun.Sel.Name
				}
				if name == "LinkChatRowTx" {
					links++
				}
			}
			return true
		})
		if inserts == 0 {
			continue
		}
		key := rel + ":" + fn.Name.Name
		inserting = append(inserting, key)
		if links < inserts && !chatInsertsLinkedElsewhere[key] {
			unlinked = append(unlinked, key)
		}
	}
	return unlinked, inserting
}

// TestChatMessageInserts_AllLink scans the Go tree (internal/ and cmd/,
// tests left out) for every INSERT INTO chat_messages: each function that
// writes one calls LinkChatRowTx at least as often, so a Watchman chat's
// row always joins the tree in its insert's transaction (#3014 D1b). A new
// writer that does not link fails here.
func TestChatMessageInserts_AllLink(t *testing.T) {
	var unlinked, inserting []string
	for _, dir := range []string{"internal", "cmd"} {
		root := filepath.Join("..", "..", dir)
		require.NoError(t, filepath.WalkDir(root, func(p string, de fs.DirEntry, err error) error {
			if err != nil || de.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return err
			}
			src, err := os.ReadFile(p) //nolint:gosec // the test reads the repo's own source tree
			if err != nil {
				return err
			}
			if !chatMessageInsert.Match(src) {
				return nil
			}
			rel, err := filepath.Rel(filepath.Join("..", ".."), p)
			require.NoError(t, err)
			rel = strings.TrimPrefix(filepath.ToSlash(rel), "internal/")
			u, i := unlinkedChatInserts(t, rel, src)
			unlinked = append(unlinked, u...)
			inserting = append(inserting, i...)
			return nil
		}))
	}
	assert.Empty(t, unlinked, "an INSERT INTO chat_messages with no LinkChatRowTx in its function")
	for _, writer := range []string{
		"chatstore/embedded.go:beginEmbedded",
		"chatstore/commands.go:chatMessageAppend",
		"db/watchman_chat_note.go:InsertWatchmanChatNoteTx",
		"chatstore/store.go:insertMessageTx",
	} {
		assert.True(t, slices.Contains(inserting, writer), "the scan no longer sees %s", writer)
	}
}

// TestChatMessageInserts_ScanCatchesAnUnlinkedWriter: the scan's own check
// fails a function with two inserts and one link, and passes one that links
// both.
func TestChatMessageInserts_ScanCatchesAnUnlinkedWriter(t *testing.T) {
	src := []byte("package x\n" +
		"func bad(tx T) { tx.Exec(`INSERT INTO chat_messages (a) VALUES (1)`); db.LinkChatRowTx(tx, 1, 1, nil)\n" +
		"\ttx.Exec(`insert into chat_messages (a) values (2)`) }\n" +
		"func good(tx T) { tx.Exec(\"INSERT INTO chat_messages (a) VALUES (1)\"); LinkChatRowTx(tx, 1, 1, nil) }\n")
	unlinked, inserting := unlinkedChatInserts(t, "x/x.go", src)
	assert.Equal(t, []string{"x/x.go:bad"}, unlinked)
	assert.Equal(t, []string{"x/x.go:bad", "x/x.go:good"}, inserting)
}
