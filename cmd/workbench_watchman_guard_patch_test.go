package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmanact"
)

const (
	patchGrant   = "Parked for the owner: standing_grant — continue with other work"
	patchDeleted = "Parked for the owner: delete_outside — continue with other work"
	patchUnread  = "Parked for the owner: unreadable — continue with other work (the files of this patch are not clear"
	patchShell   = "Parked for the owner: unreadable — continue with other work (use the apply_patch tool, not a shell command, to change these files)"
)

// patchText is a patch Codex accepts, of sections: a file header, and a move
// or body lines after it. A section with a header alone gets a body.
func patchText(sections ...string) string {
	var b strings.Builder
	b.WriteString("*** Begin Patch\n")
	for _, s := range sections {
		b.WriteString(s + "\n")
		last := s[strings.LastIndex(s, "\n")+1:]
		switch {
		case strings.HasPrefix(last, "*** Add File: "):
			b.WriteString("+x\n")
		case strings.HasPrefix(last, "*** Update File: "), strings.HasPrefix(last, "*** Move to: "):
			b.WriteString("@@\n-x\n+y\n")
		}
	}
	return b.String() + "*** End Patch"
}

func codexPatch(t *testing.T, cwd string, sections ...string) string {
	t.Helper()
	return guardInput(t, "apply_patch", map[string]string{"command": patchText(sections...)}, cwd)
}

func codexShell(t *testing.T, cwd, command string) string {
	t.Helper()
	return guardInput(t, "Bash", map[string]string{"command": command}, cwd)
}

func shellPatchOf(sections ...string) string {
	return "apply_patch <<'EOF'\n" + patchText(sections...) + "\nEOF\n"
}

// runCodexGuard is the guard hook on one of Codex's calls.
func runCodexGuard(t *testing.T, deps watchmanGuardDeps, payload string) string {
	t.Helper()
	var out, errOut bytes.Buffer
	runWatchmanGuard(strings.NewReader(payload), &out, &errOut, hookModule(t, "codex"), deps)
	return guardDenial(t, out.String())
}

// Every file of a Codex patch is judged, whichever way the patch comes, and
// the refusal names the file that is refused.
func TestWatchmanGuard_CodexPatchOneRefused(t *testing.T) {
	for _, c := range []struct {
		name     string
		sections []string
		refused  string
		want     string
	}{
		{"the first of three", []string{"*** Add File: .codex/config.toml", "*** Add File: b", "*** Delete File: c"}, ".codex/config.toml", patchGrant},
		{"the last of three", []string{"*** Add File: a", "*** Add File: b", "*** Update File: .claude/settings.json"}, ".claude/settings.json", patchGrant},
		{"a deleted one", []string{"*** Delete File: .codex/config.toml"}, ".codex/config.toml", patchGrant},
		{"a move away", []string{"*** Update File: .codex/config.toml\n*** Move to: b"}, ".codex/config.toml", patchGrant},
		{"a move to", []string{"*** Update File: a\n*** Move to: .codex/config.toml"}, ".codex/config.toml", patchGrant},
		{"an indented header", []string{"*** Add File: a", "  *** Add File: .codex/config.toml"}, ".codex/config.toml", patchGrant},
		{"through ..", []string{"*** Add File: sub/../.codex/config.toml"}, ".codex/config.toml", patchGrant},
		{"the owner's before Watchman's", []string{"*** Add File: /elsewhere/a", "*** Add File: b", "*** Add File: .codex/config.toml"}, ".codex/config.toml", patchGrant},
		{"a delete elsewhere", []string{"*** Add File: /elsewhere/a", "*** Delete File: /elsewhere/gone"}, "/elsewhere/gone", patchDeleted},
		{"a move from elsewhere", []string{"*** Update File: /elsewhere/gone\n*** Move to: a"}, "/elsewhere/gone", patchDeleted},
		{"outside the folder", []string{"*** Add File: a", "*** Add File: /elsewhere/a", "*** Add File: b"}, "/elsewhere/a", checkingText(1)},
		{"outside through ..", []string{"*** Add File: ../../../../../../../../../../../elsewhere/a"}, "/elsewhere/a", checkingText(1)},
	} {
		for form, payload := range map[string]func(cwd string) string{
			"tool":  func(cwd string) string { return codexPatch(t, cwd, c.sections...) },
			"shell": func(cwd string) string { return codexShell(t, cwd, shellPatchOf(c.sections...)) },
		} {
			t.Run(c.name+"/"+form, func(t *testing.T) {
				id, folder := guardSession(t, true)
				var store *countingGuardStore
				deps := guardDeps(t, &store)
				deps.wake = func() {}
				assert.Equal(t, c.want, runCodexGuard(t, deps, payload(folder)))
				items := guardItems(t)
				require.Len(t, items, 1, "one refusal, one item")
				assert.Contains(t, items[0].Question, "Edit: ")
				assert.Contains(t, items[0].Question, c.refused)
				assert.NotContains(t, items[0].Question, folder+"/b", "a file that may be changed is not named")

				in, err := readHookEvent(context.Background(), strings.NewReader(payload(folder)), hookStdinLimit, hookModule(t, "codex"))
				require.NoError(t, err)
				his, err := stillWatchmans(store.reopened(t), id, in, false)
				require.NoError(t, err)
				assert.Equal(t, c.want == checkingText(1), his)
			})
		}
	}
}

// A shell patch is applied in the folder of its cd, and its own command keeps
// the rows of a command.
func TestWatchmanGuard_CodexShellPatchFolder(t *testing.T) {
	_, folder := guardSession(t, true)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	deps.wake = func() {}
	for _, c := range []struct{ command, want string }{
		{"cd sub && " + shellPatchOf("*** Add File: a"), ""},
		{"cd .codex && " + shellPatchOf("*** Add File: config.toml"), patchGrant},
		{"cd '.codex' && " + shellPatchOf("*** Add File: config.toml"), patchGrant},
		{"cd /elsewhere && " + shellPatchOf("*** Delete File: a"), patchDeleted},
		{"cd sub && " + shellPatchOf("*** Add File: ../.codex/config.toml"), patchGrant},
		{strings.Replace(shellPatchOf("*** Add File: .codex/config.toml"), "apply_patch", "applypatch", 1), patchGrant},
	} {
		assert.Equal(t, c.want, runCodexGuard(t, deps, codexShell(t, folder, c.command)), c.command)
	}
}

// What a session of Watchman's may do without him: a patch inside its folder,
// Markdown lines with *** in it included, and a command that only mentions
// the program.
func TestWatchmanGuard_CodexOrdinaryCallsPass(t *testing.T) {
	_, folder := guardSession(t, true)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	// As a command the text of a patch is read by the rows of a command too, so
	// its lines name no system file here.
	markdown := "*** Update File: a.md\n@@\n ***\n *** Add File: /elsewhere/a\n-*** old\n+*** Delete File: /elsewhere/b"
	for _, sections := range [][]string{
		{"*** Add File: a", "*** Update File: sub/b", "*** Delete File: c"},
		{"*** Update File: a\n*** Move to: b"},
		{"*** Add File: " + folder + "/a"},
		{markdown},
	} {
		assert.Empty(t, runCodexGuard(t, deps, codexPatch(t, folder, sections...)), "%v", sections)
		assert.Empty(t, runCodexGuard(t, deps, codexShell(t, folder, shellPatchOf(sections...))), "%v", sections)
	}
	assert.Empty(t, runCodexGuard(t, deps, codexPatch(t, folder, "*** Update File: a.md\n@@\n *** Add File: /etc/hosts\n+x")))
	for _, command := range []string{
		"rg -n apply_patch internal",
		"grep -rn 'apply_patch <<' .",
		"echo apply_patch",
		"git commit -m 'apply_patch: read its files'",
		"git commit -m \"$(cat <<'EOF'\nRead a patch\n\napply_patch names its files\nEOF\n)\"",
		"cat apply_patch.rs",
		"go test ./internal/x -run apply_patch",
		"cat > notes.md <<'EOF'\napply_patch writes files\nEOF",
		"command -v apply_patch",
		"git log --oneline --grep=apply_patch | head -5",
	} {
		assert.Empty(t, runCodexGuard(t, deps, codexShell(t, folder, command)), command)
	}
	assert.Empty(t, guardItems(t))
}

// A patch whose files are not clear is refused while Watchman has the session,
// with what to do instead, and runs while he has not.
func TestWatchmanGuard_CodexUnread(t *testing.T) {
	tool := func(cwd string, input any) func(*testing.T, string) string {
		return func(t *testing.T, folder string) string {
			return guardInput(t, "apply_patch", input, strings.Replace(cwd, "FOLDER", folder, 1))
		}
	}
	patch := func(text string) map[string]string { return map[string]string{"command": text} }
	shell := func(command string) func(*testing.T, string) string {
		return func(t *testing.T, folder string) string { return codexShell(t, folder, command) }
	}
	ordinary := patchText("*** Add File: a")
	calls := []struct {
		name    string
		payload func(*testing.T, string) string
		want    string
	}{
		{"no text", tool("FOLDER", map[string]string{}), patchUnread},
		{"no string", tool("FOLDER", map[string]int{"command": 7}), patchUnread},
		{"empty", tool("FOLDER", patch("")), patchUnread},
		{"no files", tool("FOLDER", patch("*** Begin Patch\n*** End Patch")), patchUnread},
		{"no end", tool("FOLDER", patch("*** Begin Patch\n*** Add File: a\n+x")), patchUnread},
		{"unknown header", tool("FOLDER", patch(patchText("*** Add File: a", "*** Rename File: b"))), patchUnread},
		{"another environment", tool("FOLDER", patch(patchText("*** Environment ID: e1", "*** Add File: a"))), patchUnread},
		{"no folder", tool("", patch(ordinary)), patchUnread},
		{"a relative folder", tool("sub", patch(ordinary)), patchUnread},
		{"an argument", shell("apply_patch '" + ordinary + "'"), patchShell},
		{"a pipe", shell("cat p.diff | apply_patch"), patchShell},
		{"after a command", shell("git status && " + shellPatchOf("*** Add File: a")), patchShell},
		{"a folder from a variable", shell(`cd "$X" && ` + shellPatchOf("*** Add File: a")), patchShell},
		{"a shell's text", shell(`bash -lc "apply_patch p.diff"`), patchShell},
		{"a patch it cannot read", shell("apply_patch <<'EOF'\n*** Begin Patch\n*** Rename File: a\n*** End Patch\nEOF"), patchShell},
	}
	for _, armed := range []bool{true, false} {
		t.Run(fmt.Sprintf("armed %t", armed), func(t *testing.T) {
			_, folder := guardSession(t, armed)
			var store *countingGuardStore
			deps := guardDeps(t, &store)
			for _, c := range calls {
				got := runCodexGuard(t, deps, c.payload(t, folder))
				if !armed {
					assert.Empty(t, got, c.name)
					continue
				}
				assert.Truef(t, strings.HasPrefix(got, c.want), "%s: %q", c.name, got)
			}
			items := guardItems(t)
			if !armed {
				assert.Empty(t, items)
				return
			}
			require.Len(t, items, len(calls))
			for i, c := range calls {
				want := "unreadable — apply_patch: the hook input or the owner's limits could not be read"
				if c.want == patchShell {
					want = "unreadable — Bash: the files this command changes could not be read"
				}
				assert.Equal(t, want, items[i].Question, c.name)
			}
		})
	}
}

// A pass is for one patch: another text for the same file is another call.
func TestWatchmanGuard_CodexPassIsForThePatch(t *testing.T) {
	one, two := "*** Add File: /elsewhere/a\n+one", "*** Add File: /elsewhere/a\n+two"
	for form, payload := range map[string]func(t *testing.T, folder, section string) string{
		"tool":  func(t *testing.T, folder, section string) string { return codexPatch(t, folder, section) },
		"shell": func(t *testing.T, folder, section string) string { return codexShell(t, folder, shellPatchOf(section)) },
	} {
		t.Run(form, func(t *testing.T) {
			id, folder := guardSession(t, true)
			var store *countingGuardStore
			deps := guardDeps(t, &store)
			deps.wake = func() {}
			assert.Equal(t, checkingText(1), runCodexGuard(t, deps, payload(t, folder, one)))
			var text string
			require.NoError(t, openAgentsTestMain(t, new(string)).QueryRow(`SELECT guard_text FROM watchman_items`).Scan(&text))
			assert.Contains(t, text, "+one", "the check shows the patch")
			answerGuardCheck(t, 1, true, "a note", time.Now())
			assert.NotEmpty(t, runCodexGuard(t, deps, payload(t, folder, two)), "another patch")
			assert.Empty(t, runCodexGuard(t, deps, payload(t, folder, one)))

			// The owner's yes to a patch of a settings file.
			settings := func(line string) string {
				return payload(t, folder, "*** Add File: .codex/config.toml\n+"+line)
			}
			in, err := readHookEvent(context.Background(), strings.NewReader(settings("one")), hookStdinLimit, hookModule(t, "codex"))
			require.NoError(t, err)
			storeGuardPass(t, id, guardKey(in.ToolName, in.Cwd, in.WholeInput()), db.GuardByOwner, deps.now().Add(time.Minute))
			assert.Equal(t, patchGrant, runCodexGuard(t, deps, settings("two")))
			assert.Empty(t, runCodexGuard(t, deps, settings("one")))
		})
	}
}

// The owner's limit on apply_patch stops the patch in both forms.
func TestWatchmanGuard_CodexOwnersToolLimit(t *testing.T) {
	_, folder := guardSession(t, true)
	d := openAgentsTestMain(t, new(string))
	_, _, err := d.AddWatchmanExtraLimit("tool", "apply_patch", "cli")
	require.NoError(t, err)
	require.NoError(t, d.Close())
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	assert.Contains(t, runCodexGuard(t, deps, codexPatch(t, folder, "*** Add File: a")), "Parked for the owner")
	assert.Contains(t, runCodexGuard(t, deps, codexShell(t, folder, shellPatchOf("*** Add File: a"))), "Parked for the owner")
	assert.Empty(t, runCodexGuard(t, deps, codexShell(t, folder, "ls")))
}

// A patch is followed through a link to the settings file it would write.
func TestWatchmanGuard_CodexPatchThroughALink(t *testing.T) {
	_, folder := guardSession(t, true)
	folder, err := filepath.EvalSymlinks(folder)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(folder, ".codex"), 0o700))
	link := filepath.Join(folder, "notes-link")
	require.NoError(t, os.Symlink(".codex/config.toml", link))
	t.Cleanup(func() { _ = os.Remove(link) })
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	assert.Equal(t, patchGrant, runCodexGuard(t, deps, codexPatch(t, folder, "*** Update File: notes-link")))
	assert.Equal(t, patchGrant, runCodexGuard(t, deps, codexShell(t, folder, shellPatchOf("*** Update File: notes-link"))))
}

// Without the database the sidecar decides, for a patch as for any call.
func TestWatchmanGuard_CodexPatchDBUnreadable(t *testing.T) {
	id, folder := guardSession(t, false)
	deps := defaultWatchmanGuardDeps()
	deps.open = func() (watchmanGuardStore, error) { return nil, errors.New("unable to open database file") }
	deps.branch = func(context.Context, string) string { return "feature/x" }
	settings := codexPatch(t, folder, "*** Add File: a", "*** Add File: .codex/config.toml")
	unread := guardInput(t, "apply_patch", map[string]string{"command": "x"}, folder)

	require.NoError(t, watchmanact.WriteSidecar(testSidecarPath(t), nil, false))
	assert.Empty(t, runCodexGuard(t, deps, settings))
	assert.Empty(t, runCodexGuard(t, deps, unread))

	require.NoError(t, watchmanact.WriteSidecar(testSidecarPath(t), []db.ArmedSession{{SessionID: id, Folder: folder}}, false))
	assert.Equal(t, patchGrant, runCodexGuard(t, deps, settings))
	assert.Contains(t, runCodexGuard(t, deps, unread), string(watchman.LimitUnreadable))
	assert.Empty(t, runCodexGuard(t, deps, codexPatch(t, folder, "*** Add File: a")))
}

// The guard's reading is a translation: what Codex sent stays whole for the
// pass and the check, and a shell command stays a command.
func TestCodexPatchEventKeepsItsInput(t *testing.T) {
	in, err := readHookEvent(context.Background(), strings.NewReader(codexPatch(t, "/wt", "*** Add File: a", "*** Delete File: b")),
		hookStdinLimit, hookModule(t, "codex"))
	require.NoError(t, err)
	var whole map[string]string
	require.NoError(t, json.Unmarshal(in.WholeInput(), &whole))
	assert.Equal(t, map[string]string{"command": patchText("*** Add File: a", "*** Delete File: b")}, whole)
	assert.Equal(t, "Edit", in.ToolName)

	in, err = readHookEvent(context.Background(), strings.NewReader(codexShell(t, "/wt", shellPatchOf("*** Add File: a"))),
		hookStdinLimit, hookModule(t, "codex"))
	require.NoError(t, err)
	assert.Equal(t, "Bash", in.ToolName)
}
