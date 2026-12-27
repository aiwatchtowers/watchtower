package copilot

import (
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every captured hook payload (capture 1.0.125, camelCase and Claude-named)
// normalizes to the pinned generic event.
func TestCopilotNormalizeGolden(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("testdata", "capture-1.0.125", "hooks", "*.stdin.json"))
	require.NoError(t, err)
	require.NotEmpty(t, paths)
	sort.Strings(paths)
	got := map[string]any{}
	for _, p := range paths {
		ev, err := adapter{}.Normalize(captureHook(t, filepath.Base(p)))
		require.NoError(t, err, p)
		got[filepath.Base(p)] = ev
	}
	checkGolden(t, "normalize.golden.json", got)
}

func TestCopilotNormalizeRejectsBadJSON(t *testing.T) {
	_, err := adapter{}.Normalize([]byte(`{"sessionId":`))
	assert.Error(t, err)
}

// A shape no capture has keeps an empty event, which every hook ignores.
func TestCopilotNormalizeUnknownShape(t *testing.T) {
	ev, err := adapter{}.Normalize([]byte(`{"sessionId":"00000000-0000-4000-8000-000000000031","timestamp":0}`))
	require.NoError(t, err)
	assert.Empty(t, ev.Event)
}

// Copilot 1.0.129 fires permissionRequest for our own server's tools too,
// which every launch allows: no dialog, so no event. Any other call has the
// payload of a real dialog and reads as one.
func TestCopilotNormalizeOwnToolAsksNothing(t *testing.T) {
	for tool, want := range map[string]string{
		"watchtower-workbench/workbench_info": "",
		"watchtower-workbench-other/info":     "PermissionRequest",
		"watchtower-workbench":                "PermissionRequest",
		"acme/watchtower-workbench/info":      "PermissionRequest",
		"bash":                                "PermissionRequest",
	} {
		ev, err := adapter{}.Normalize([]byte(`{"hookName":"permissionRequest","sessionId":"` + sid +
			`","timestamp":0,"cwd":"/tmp/acme","toolName":"` + tool + `","toolInput":{},"permissionSuggestions":[]}`))
		require.NoError(t, err)
		assert.Equal(t, want, ev.Event, tool)
	}
}

// A cancelled tool's postToolUse is an Interrupt; any other result a
// PostToolUse (TestCopilotEscInPermissionDialogNotStuckWorking pins the row).
func TestCopilotNormalizeCancelledTool(t *testing.T) {
	var post map[string]any
	require.NoError(t, json.Unmarshal(captureHook(t, "postToolUse.stdin.json"), &post))
	for result, want := range map[string]string{
		`{"resultType":"rejected"}`: "Interrupt",
		`{"resultType":"failure","textResultForLlm":"Operation aborted by user"}`: "Interrupt",
		`{"resultType":"success"}`: "PostToolUse",
		`{"resultType":"success","textResultForLlm":"Operation aborted by user"}`: "PostToolUse",
		`{"resultType":"denied"}`:  "PostToolUse",
		`{"resultType":"failure"}`: "PostToolUse",
		`"not an object"`:          "PostToolUse",
	} {
		post["toolResult"] = json.RawMessage(result)
		raw, err := json.Marshal(post)
		require.NoError(t, err)
		ev, err := adapter{}.Normalize(raw)
		require.NoError(t, err)
		assert.Equal(t, want, ev.Event, result)
	}
}

// The deny JSON has the captured shape (capture 0.2 preToolUse.stdout.json:
// Copilot denies on it) and carries the reason.
func TestCopilotToolDenial(t *testing.T) {
	out := Module{}.ToolDenial(`a "quoted" reason`)
	require.True(t, strings.HasSuffix(string(out), "\n"))
	var got, want map[string]any
	require.NoError(t, json.Unmarshal(out, &got))
	require.NoError(t, json.Unmarshal(captureHook(t, "preToolUse.stdout.json"), &want))
	assert.ElementsMatch(t, keysOf(want), keysOf(got))
	assert.Equal(t, "deny", got["permissionDecision"])
	assert.Equal(t, `a "quoted" reason`, got["permissionDecisionReason"])
}

// agentStop reads as Stop with stop_hook_active; the continued turn's
// agentStop (blocked once) has it set, so the ask guard never blocks twice.
func TestCopilotAskGuardStopInput(t *testing.T) {
	first, err := adapter{}.Normalize(captureHook(t, "agentStop.stdin.json"))
	require.NoError(t, err)
	assert.Equal(t, "Stop", first.Event)
	assert.False(t, first.StopHookActive)
	again, err := adapter{}.Normalize(captureHook(t, "agentStop.blocked-again.stdin.json"))
	require.NoError(t, err)
	assert.Equal(t, "Stop", again.Event)
	assert.True(t, again.StopHookActive)
}

func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
