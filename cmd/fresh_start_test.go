package cmd

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFreshStart_BeforeTheBuiltins (quiet start §1.7): the step of the hold is
// the clearing (Daemon.FreshStart), and it runs before the built-ins and the
// automations are wired, the hub starts and the loop runs; the link is known by
// then. runSyncDaemon cannot run in a test, so its body is parsed (the
// TestRunSyncDaemon_WiresAutomations precedent).
func TestFreshStart_BeforeTheBuiltins(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "sync.go", nil, 0)
	require.NoError(t, err)
	var order []string
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Name.Name != "runSyncDaemon" {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			name := ""
			switch f := call.Fun.(type) {
			case *ast.Ident:
				name = f.Name
			case *ast.SelectorExpr:
				name = f.Sel.Name
			}
			switch name {
			case "SetOnLeaseHeld":
				step, ok := call.Args[0].(*ast.SelectorExpr)
				require.True(t, ok)
				order = append(order, name+" "+step.Sel.Name)
			case "useWorkspaceLink", "SetDB", "RunLeaseHeldStep", "wireBuiltins", "wireAutomations", "withChatAndHub", "Run":
				order = append(order, name)
			}
			return true
		})
	}
	assert.Equal(t, []string{"useWorkspaceLink", "SetDB", "SetOnLeaseHeld FreshStart", "RunLeaseHeldStep", "wireBuiltins", "wireAutomations", "withChatAndHub", "Run"}, order)
}
