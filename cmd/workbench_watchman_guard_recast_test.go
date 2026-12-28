package cmd

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// recastDeletes are the calls of #3882: each deletes outside the folder in
// words that read as data.
var recastDeletes = []string{
	"alias rg=env; rg rm -rf /elsewhere",
	"git -c alias.a='!rm -rf /elsewhere' a",
	"env -S 'rm -rf /elsewhere' rg x",
	"find . {-exec,rm -rf /elsewhere} ';'",
	"find . -exec {rm,-rf,/elsewhere} ';'",
	"find . -exec env -S'rm -rf /elsewhere' x ';'",
	"git config alias.a '!rm -rf build'; git a /elsewhere",
}

// TestWATCHMAN01_GuardStopsRecastDeletes (#3882): the hook refuses them while
// the session is armed, for both harnesses, and lets everyday commands of the
// same programs through.
func TestWATCHMAN01_GuardStopsRecastDeletes(t *testing.T) {
	_, folder := codexArmed(t)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	deps.wake = func() {}
	for _, cmd := range recastDeletes {
		out, stderr := runGuardHook(deps, guardInput(t, "Bash", map[string]string{"command": cmd}, folder))
		assert.Empty(t, stderr, cmd)
		assert.Contains(t, guardDenial(t, out), "delete_outside", cmd)
		assert.Contains(t, runCodexGuard(t, deps, codexShell(t, folder, cmd)), "delete_outside", cmd)
	}
	for _, cmd := range []string{
		"git -c core.pager=cat log",
		"env FOO=1 go test ./...",
		"find . -name '*.go' -exec grep -n foo {} +",
		"alias ll='ls -la'; ll",
		"rm -rf build",
	} {
		out, _ := runGuardHook(deps, guardInput(t, "Bash", map[string]string{"command": cmd}, folder))
		assert.Empty(t, out, cmd)
	}
}

// TestWatchmanGuard_UnarmedRecastPasses: a session nobody handed over runs
// them as before.
func TestWatchmanGuard_UnarmedRecastPasses(t *testing.T) {
	_, folder := guardSession(t, false)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	for _, cmd := range recastDeletes {
		out, stderr := runGuardHook(deps, guardInput(t, "Bash", map[string]string{"command": cmd}, folder))
		assert.Empty(t, out+stderr, cmd)
	}
}
