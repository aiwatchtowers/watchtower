package cmd

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/automations/automationstest"
	"watchtower/internal/config"
	"watchtower/internal/daemon"
	"watchtower/internal/db"
)

// The daemon's runners index the personal folder <WorkspaceDir>/automations
// (spec §20 D8) and the executor leaves an unconfirmed recipe alone.
func TestNewDaemonAutomations_IndexesPersonalFolder(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "acme"}
	dir := automations.PersonalDir(cfg.WorkspaceDir())
	require.NoError(t, os.MkdirAll(dir, 0o755))
	recipe := "---\nname: Morning note\ntrigger:\n  schedule: \"0 9 * * 1-5\"\npermissions:\n  - llm:light\noutputs: [inbox]\n---\n\n```js\noutput.inbox({ title: \"Hi\", body: llm(\"Say hi\") });\n```\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "morning-note.md"), []byte(recipe), 0o644))

	database := db.OpenTestDB(t)
	gen := &automationstest.FakeGenerator{}
	sched, exec := newDaemonAutomations(cfg, database, gen, log.New(io.Discard, "", 0), nil, nil, nil)

	require.NoError(t, sched.Tick(context.Background(), time.Now()))
	list, err := database.ListAutomations(db.AutomationFilter{})
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, "morning-note", list[0].Slug)
	assert.False(t, list[0].Runnable(), "a new recipe waits for the owner's confirmation")

	started, err := exec.Step(context.Background())
	require.NoError(t, err)
	assert.Zero(t, started)
	assert.Zero(t, gen.CallCount())
}

// TestRunSyncDaemon_WiresAutomations pins the one call that gives the daemon
// its scheduler and executor, the board #671 upgrade step that must run
// before it, and the fail-closed gate: every wireAutomations call sits inside
// an `if <ok>` whose condition is the ident the step's result is assigned to
// (the TestRunSyncDaemon_CallsTheJiraFeatureKeyMigration precedent:
// runSyncDaemon cannot run in a test, so its body is parsed with comments
// discarded — a commented-out call reads as missing).
func TestRunSyncDaemon_WiresAutomations(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "sync.go", nil, 0)
	require.NoError(t, err)
	isCall := func(n ast.Node, name string) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return false
		}
		id, ok := call.Fun.(*ast.Ident)
		return ok && id.Name == name
	}
	var called, upgradeFirst bool
	var okName string
	var calls, gated int
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Name.Name != "runSyncDaemon" {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if as, ok := n.(*ast.AssignStmt); ok && len(as.Lhs) == 1 && len(as.Rhs) == 1 && isCall(as.Rhs[0], "runAutomationsUpgradeStep") {
				if id, ok := as.Lhs[0].(*ast.Ident); ok {
					okName = id.Name
				}
			}
			switch {
			case isCall(n, "runAutomationsUpgradeStep"):
				upgradeFirst = !called
			case isCall(n, "wireAutomations"):
				called = true
				calls++
			}
			return true
		})
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			ifs, ok := n.(*ast.IfStmt)
			if !ok || okName == "" {
				return true
			}
			if cond, ok := ifs.Cond.(*ast.Ident); !ok || cond.Name != okName {
				return true
			}
			ast.Inspect(ifs.Body, func(m ast.Node) bool {
				if isCall(m, "wireAutomations") {
					gated++
				}
				return true
			})
			return false
		})
	}
	assert.True(t, called, "runSyncDaemon must call wireAutomations")
	assert.True(t, upgradeFirst, "runSyncDaemon must run runAutomationsUpgradeStep before wireAutomations")
	require.NotEmpty(t, okName, "runSyncDaemon must assign runAutomationsUpgradeStep's result to a variable")
	assert.Equal(t, calls, gated, "every wireAutomations call must sit inside `if %s { … }` (fail closed)", okName)
}

// wireAutomations always gives the daemon its event bus beside the runners
// (board #671: there is no feature switch to leave it off).
func TestDaemon_AutomationsWiredWithBus(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	database := db.OpenTestDB(t)
	cfg := &config.Config{ActiveWorkspace: "acme"}
	d := daemon.New(cfg)
	wireAutomations(d, cfg, database, &automationstest.FakeGenerator{}, log.New(io.Discard, "", 0))
	assert.True(t, d.HasAutomationEvents())
}
