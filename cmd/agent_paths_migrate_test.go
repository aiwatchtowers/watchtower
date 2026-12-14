package cmd

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"log"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRunSyncDaemon_CallsTheAgentPathMigration: daemon start is the only
// place claude_path/codex_path are copied into agents.<id>.path (Load never
// writes), so the call in runSyncDaemon is load-bearing.
func TestRunSyncDaemon_CallsTheAgentPathMigration(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "sync.go", nil, 0)
	require.NoError(t, err)
	called := false
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Name.Name != "runSyncDaemon" {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "migrateAgentPaths" {
					called = true
				}
			}
			return true
		})
	}
	assert.True(t, called, "runSyncDaemon must call migrateAgentPaths")
}

// TestMigrateAgentPaths_DaemonStep: the step copies the legacy key, and a
// failure (an unreadable file) is logged, never fatal.
func TestMigrateAgentPaths_DaemonStep(t *testing.T) {
	old := flagConfig
	t.Cleanup(func() { flagConfig = old })
	var buf bytes.Buffer
	logger := log.New(&buf, "", 0)

	flagConfig = filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(flagConfig, []byte("claude_path: /opt/old-claude\n"), 0o600))
	migrateAgentPaths(logger)
	data, err := os.ReadFile(flagConfig)
	require.NoError(t, err)
	assert.Contains(t, string(data), "agents:")
	assert.Contains(t, string(data), "claude_path: /opt/old-claude")
	assert.Empty(t, buf.String())

	if os.Geteuid() != 0 {
		require.NoError(t, os.Chmod(flagConfig, 0))
		t.Cleanup(func() { _ = os.Chmod(flagConfig, 0o600) })
		migrateAgentPaths(logger)
		assert.Contains(t, buf.String(), "agent path migration error")
	}
}
