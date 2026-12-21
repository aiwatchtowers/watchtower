package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/dbkey"
	"watchtower/internal/dbkey/dbkeytest"
	"watchtower/internal/sessionagent"
)

// keyHookCase is one hook command line of the install specs.
type keyHookCase struct {
	kind  agentkind.Kind
	event string
	argv  []string
}

// keyHookCases is every distinct hook command line the claude and codex
// session adapters install (devpack's hook specs read these rows): the
// claude ones with a workbench id and their flags, the codex ones as is.
func keyHookCases() []keyHookCase {
	seen := map[string]bool{}
	var out []keyHookCase
	for _, kind := range []agentkind.Kind{agentkind.Claude, agentkind.Codex} {
		for _, h := range sessionagent.MustFor(kind).HookSpecs() {
			line := h.Subcommand
			if kind == agentkind.Claude {
				line += " 1" + h.Flags
			}
			if seen[h.Event+" "+line] {
				continue
			}
			seen[h.Event+" "+line] = true
			out = append(out, keyHookCase{kind: kind, event: h.Event, argv: strings.Fields(line)})
		}
	}
	return out
}

// input is the hook's stdin, shaped so the hook reaches its database
// open: its event, a session, the ask tool for a PreToolUse, a final message
// for a Stop, a notification type, a typed subagent for a subagent's turn,
// and for the outside-bench hook a file read in another repository
// (outside).
func (c keyHookCase) input(t *testing.T, cwd, outside string) string {
	t.Helper()
	tool, toolInput := "AskUserQuestion", map[string]any{}
	switch {
	case c.kind == agentkind.Codex:
		tool = "request_user_input"
	case slices.Contains(c.argv, "outside-touch"):
		tool, toolInput = "Read", map[string]any{"file_path": filepath.Join(outside, "main.go")}
	}
	in := map[string]any{
		"hook_event_name": c.event, "session_id": "sess-1", "cwd": cwd,
		"tool_name": tool, "tool_input": toolInput, "tool_response": map[string]any{"ok": true},
		"last_assistant_message": "Shall I go on?", "turn_id": "turn-1",
		"notification_type": "permission_prompt", "message": "Claude needs your permission",
	}
	if c.event == "SubagentStart" || c.event == "SubagentStop" {
		in["agent_id"], in["agent_type"] = "agent-1", "general-purpose"
	}
	data, err := json.Marshal(in)
	require.NoError(t, err)
	return string(data)
}

// unavailableError is the brief's open-failure line, its error text set
// aside for the comparison.
var unavailableError = regexp.MustCompile(`(?m)(is unavailable: ).*$`)

var keyHookCmds = []*cobra.Command{workbenchBriefCmd, workbenchCheckCmd, workbenchAskGuardCmd,
	workbenchWatchmanGuardCmd, workbenchPermissionWaitCmd, workbenchSessionStateCmd, workbenchOutsideTouchCmd}

// TestHooks_KeyUnavailableFailOpen: every hook, on a workspace whose key
// is locked, missing, or held for the signed app, and on an encrypted file
// with no key source installed, exits and prints exactly as it does on a
// missing database file: the hooks fail open.
func TestHooks_KeyUnavailableFailOpen(t *testing.T) {
	// No real model call: the Stop guard's classifier fails at once.
	useAskGuardGen(t, &stubAskGuardGen{err: assert.AnError})
	// Every mount local, no skip dir: the outside-bench hook counts a read
	// in another repository under the temp dir.
	stubOutsideEnv(t, nil, func(string) bool { return true })
	outside := repoDir(t, "other")

	type keyCase struct {
		name  string
		setup func(t *testing.T, w keyWorkspace) *dbkeytest.FakeKeychain
	}
	keyCases := []keyCase{
		{"locked", func(t *testing.T, w keyWorkspace) *dbkeytest.FakeKeychain {
			kc := w.macWorkspace(t)
			kc.Fail("GetWrapped", dbkey.ErrLocked)
			withTestKeyStore(t, dbkey.NewStore(kc))
			return kc
		}},
		{"key missing", func(t *testing.T, w keyWorkspace) *dbkeytest.FakeKeychain {
			kc := w.macWorkspace(t)
			kc.Wipe()
			withTestKeyStore(t, dbkey.NewStore(kc))
			return kc
		}},
		{"no entitlement", func(t *testing.T, w keyWorkspace) *dbkeytest.FakeKeychain {
			w.macWorkspace(t)
			withTestKeyStore(t, devKeyStore())
			return nil
		}},
		{"no key source", func(t *testing.T, w keyWorkspace) *dbkeytest.FakeKeychain {
			w.writeEncrypted(t, devKeyStore(), "watchtower.db")
			withTestKeyStore(t, nil)
			return nil
		}},
	}

	run := func(t *testing.T, c keyHookCase, w keyWorkspace) (int, string) {
		t.Helper()
		t.Setenv(terminalSessionEnv, "1")
		if c.kind == agentkind.Codex {
			t.Setenv("CODEX_THREAD_ID", "thread-1")
		}
		code, stdout, _ := execKeyCLI(t, keyHookCmds, c.input(t, w.dir, outside), c.argv...)
		return code, stdout
	}

	for _, c := range keyHookCases() {
		t.Run(c.event+" "+strings.Join(c.argv, " "), func(t *testing.T) {
			// The same hook on a missing database file. The claude brief
			// creates a missing database (db.Open) and reports the
			// workbench gone; its contract for a database that does not
			// open is one "workbench N is unavailable: <error>" line, so its
			// baseline is a file that cannot be opened (a directory in its
			// place), the error text set aside.
			missing := newKeyWorkspace(t)
			if c.kind == agentkind.Claude && slices.Contains(c.argv, "brief") {
				require.NoError(t, os.Mkdir(missing.dbPath, 0o700))
			}
			withTestKeyStore(t, nil)
			wantCode, wantOut := run(t, c, missing)
			wantOut = unavailableError.ReplaceAllString(wantOut, "${1}<error>")

			for _, k := range keyCases {
				t.Run(k.name, func(t *testing.T) {
					w := newKeyWorkspace(t)
					kc := k.setup(t, w)
					code, stdout := run(t, c, w)
					stdout = unavailableError.ReplaceAllString(stdout, "${1}<error>")
					assert.Equal(t, wantCode, code, "exit code as on a missing database")
					assert.Equal(t, wantOut, stdout, "output as on a missing database")
					if kc != nil {
						assert.Positive(t, keychainCalls(kc, "GetWrapped"), "the hook reached its database open")
					}
				})
			}
		})
	}
}

// TestWorkbenchBrief_KeyErrorShowsTheSentence: on a key failure the brief
// says the workbench is unavailable with the key's sentence, never the
// opener's text with the database path, and still exits 0.
func TestWorkbenchBrief_KeyErrorShowsTheSentence(t *testing.T) {
	cases := []struct {
		name, want string
		setup      func(t *testing.T, w keyWorkspace)
	}{
		{"locked", keySentenceLocked, func(t *testing.T, w keyWorkspace) {
			kc := w.macWorkspace(t)
			kc.Fail("GetWrapped", dbkey.ErrLocked)
			withTestKeyStore(t, dbkey.NewStore(kc))
		}},
		{"key missing", keySentenceKeyMissing, func(t *testing.T, w keyWorkspace) {
			kc := w.macWorkspace(t)
			kc.Wipe()
			withTestKeyStore(t, dbkey.NewStore(kc))
		}},
		{"no key source", keySentenceNoKeySource, func(t *testing.T, w keyWorkspace) {
			w.writeEncrypted(t, devKeyStore(), "watchtower.db")
			withTestKeyStore(t, nil)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newKeyWorkspace(t)
			c.setup(t, w)
			code, stdout, _ := execKeyCLI(t, keyHookCmds, "", "workbench", "brief", "--workbench", "1")
			assert.Equal(t, 0, code)
			assert.Contains(t, stdout, "workbench 1 is unavailable: "+c.want)
			assert.NotContains(t, stdout, w.home)
			assert.NotContains(t, stdout, "watchtower.db")
		})
	}
}

// TestHooks_KeyFailureSaysItsSentence: a hook whose database open meets a
// key failure says the key's sentence on stderr — never silence, never the
// opener's text with the database path — and keeps its exit code and empty
// stdout (TestHooks_KeyUnavailableFailOpen pins those).
func TestHooks_KeyFailureSaysItsSentence(t *testing.T) {
	useAskGuardGen(t, &stubAskGuardGen{err: assert.AnError})
	stubOutsideEnv(t, nil, func(string) bool { return true })
	outside := repoDir(t, "other")
	for _, c := range keyHookCases() {
		t.Run(c.event+" "+strings.Join(c.argv, " "), func(t *testing.T) {
			w := newKeyWorkspace(t)
			kc := w.macWorkspace(t)
			kc.Wipe()
			withTestKeyStore(t, dbkey.NewStore(kc))
			t.Setenv(terminalSessionEnv, "1")
			if c.kind == agentkind.Codex {
				t.Setenv("CODEX_THREAD_ID", "thread-1")
			}
			_, stdout, stderr := execKeyCLI(t, keyHookCmds, c.input(t, w.dir, outside), c.argv...)
			assert.NotContains(t, stderr, w.home, "no database path")
			if c.kind == agentkind.Claude && slices.Contains(c.argv, "brief") {
				// The brief says it on stdout (TestWorkbenchBrief_KeyErrorShowsTheSentence).
				assert.Contains(t, stdout, keySentenceKeyMissing)
				return
			}
			if slices.Contains(c.argv, "--pre-tool-use") {
				// PROJ-13: silent, Claude and Codex alike
				// (TestProj13_PreToolUseKeyFailurePrintsNothing,
				// TestProj13_CodexPreToolUseSilentOnFailure).
				assert.Empty(t, stderr)
				return
			}
			assert.Contains(t, stderr, "watchtower: ", "a hook line")
			assert.Contains(t, stderr, keySentenceKeyMissing)
		})
	}
}

// TestProj13_PreToolUseKeyFailurePrintsNothing: PROJ-13's PreToolUse ask
// guard, whose database open meets a key failure (locked, missing, no key
// source), prints nothing on stdout or stderr and exits 0, as on a missing
// or locked database: the tool runs.
func TestProj13_PreToolUseKeyFailurePrintsNothing(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(t *testing.T, w keyWorkspace)
	}{
		{"locked", func(t *testing.T, w keyWorkspace) {
			kc := w.macWorkspace(t)
			kc.Fail("GetWrapped", dbkey.ErrLocked)
			withTestKeyStore(t, dbkey.NewStore(kc))
		}},
		{"key missing", func(t *testing.T, w keyWorkspace) {
			kc := w.macWorkspace(t)
			kc.Wipe()
			withTestKeyStore(t, dbkey.NewStore(kc))
		}},
		{"no key source", func(t *testing.T, w keyWorkspace) {
			w.writeEncrypted(t, devKeyStore(), "watchtower.db")
			withTestKeyStore(t, nil)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newKeyWorkspace(t)
			c.setup(t, w)
			in := `{"hook_event_name":"PreToolUse","session_id":"sess-1","tool_name":"AskUserQuestion","tool_input":{}}`
			code, stdout, stderr := execKeyCLI(t, keyHookCmds, in, "workbench", "ask-guard", "--workbench", "1", "--pre-tool-use")
			assert.Equal(t, 0, code)
			assert.Empty(t, stdout, "PROJ-13: the tool runs")
			assert.Empty(t, stderr, "PROJ-13: nothing on stderr")
		})
	}
}
