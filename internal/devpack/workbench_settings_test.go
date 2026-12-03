package devpack

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"watchtower/internal/gitdir"
)

const testHookCmd = "/tmp/acme bin/watchtower workbench brief --workbench 7"

func settingsFile(dir string) string {
	return filepath.Join(dir, ".claude", "settings.local.json")
}

func writeTestFile(t *testing.T, file, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", file, err)
	}
}

func readTestFile(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read %s: %v", file, err)
	}
	return string(b)
}

func decodeSettings(t *testing.T, dir string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(readTestFile(t, settingsFile(dir))), &m); err != nil {
		t.Fatalf("settings are not valid JSON after the merge: %v", err)
	}
	return m
}

// sessionStartGroups digs out hooks.SessionStart as decoded JSON.
func sessionStartGroups(t *testing.T, m map[string]any) []any {
	t.Helper()
	hooks, ok := m["hooks"].(map[string]any)
	if !ok {
		t.Fatalf("hooks is missing or not an object: %#v", m["hooks"])
	}
	groups, ok := hooks["SessionStart"].([]any)
	if !ok {
		t.Fatalf("hooks.SessionStart is missing or not an array: %#v", hooks["SessionStart"])
	}
	return groups
}

// countCommand counts hook objects running exactly command, across groups.
func countCommand(groups []any, command string) int {
	n := 0
	for _, g := range groups {
		gm, _ := g.(map[string]any)
		hs, _ := gm["hooks"].([]any)
		for _, h := range hs {
			if hm, _ := h.(map[string]any); hm["command"] == command {
				n++
			}
		}
	}
	return n
}

func TestInstallSessionStartHookCreatesTheSettingsFile(t *testing.T) {
	dir := t.TempDir()
	changed, err := InstallSessionStartHook(dir, testHookCmd, 7)
	if err != nil || !changed {
		t.Fatalf("install on a fresh folder: changed=%v err=%v", changed, err)
	}
	groups := sessionStartGroups(t, decodeSettings(t, dir))
	if len(groups) != 1 {
		t.Fatalf("expected one group, got %d", len(groups))
	}
	g := groups[0].(map[string]any)
	if _, hasMatcher := g["matcher"]; hasMatcher {
		t.Fatalf("our group must omit the matcher so it fires on every SessionStart source")
	}
	h := g["hooks"].([]any)[0].(map[string]any)
	if h["type"] != "command" || h["command"] != testHookCmd || h["timeout"] != float64(10) {
		t.Fatalf("unexpected hook object: %#v", h)
	}
}

func TestProj04_InstallKeepsOwnerSettingsKeysAndHooks(t *testing.T) {
	dir := t.TempDir()
	owner := `{
  "permissions": {"allow": ["Bash(make test)"], "deny": []},
  "env": {"RATIO": 1.50, "NOTE": "<b>&</b> ünïcode"},
  "hooks": {
    "SessionStart": [
      {"matcher": "startup", "hooks": [{"type": "command", "command": "echo owner-start"}]}
    ],
    "PreToolUse": [
      {"matcher": "Bash", "hooks": [{"type": "command", "command": "echo guard"}]}
    ]
  },
  "model": "sonnet"
}`
	writeTestFile(t, settingsFile(dir), owner)

	changed, err := InstallSessionStartHook(dir, testHookCmd, 7)
	if err != nil || !changed {
		t.Fatalf("install: changed=%v err=%v", changed, err)
	}

	raw := readTestFile(t, settingsFile(dir))
	for _, verbatim := range []string{`1.50`, `<b>&</b> ünïcode`} {
		if !strings.Contains(raw, verbatim) {
			t.Fatalf("owner value %q was rewritten; file now:\n%s", verbatim, raw)
		}
	}
	got := decodeSettings(t, dir)
	var want map[string]any
	if err := json.Unmarshal([]byte(owner), &want); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	for _, key := range []string{"permissions", "env", "model"} {
		gb, _ := json.Marshal(got[key])
		wb, _ := json.Marshal(want[key])
		if string(gb) != string(wb) {
			t.Fatalf("PROJ-04: owner key %q changed: got %s want %s", key, gb, wb)
		}
	}
	hooks := got["hooks"].(map[string]any)
	pb, _ := json.Marshal(hooks["PreToolUse"])
	wpb, _ := json.Marshal(want["hooks"].(map[string]any)["PreToolUse"])
	if string(pb) != string(wpb) {
		t.Fatalf("PROJ-04: the owner's PreToolUse hooks changed: %s", pb)
	}
	groups := sessionStartGroups(t, got)
	if len(groups) != 2 || countCommand(groups, "echo owner-start") != 1 || countCommand(groups, testHookCmd) != 1 {
		t.Fatalf("expected the owner's SessionStart group kept and ours appended, got %#v", groups)
	}
}

func TestInstallSessionStartHookTwiceKeepsOneEntry(t *testing.T) {
	dir := t.TempDir()
	if _, err := InstallSessionStartHook(dir, testHookCmd, 7); err != nil {
		t.Fatalf("first install: %v", err)
	}
	before := readTestFile(t, settingsFile(dir))

	changed, err := InstallSessionStartHook(dir, testHookCmd, 7)
	if err != nil {
		t.Fatalf("second install: %v", err)
	}
	if changed {
		t.Fatalf("a second install must report no change")
	}
	if after := readTestFile(t, settingsFile(dir)); after != before {
		t.Fatalf("a second install must not rewrite the file")
	}
	if n := countCommand(sessionStartGroups(t, decodeSettings(t, dir)), testHookCmd); n != 1 {
		t.Fatalf("expected exactly one entry after two installs, got %d", n)
	}
}

func TestProj04_MalformedSettingsLeftByteIdentical(t *testing.T) {
	cases := map[string]string{
		"invalid JSON":             `{"permissions": {"allow": [}`,
		"trailing garbage":         `{"model": "sonnet"} {"x": 1}`,
		"top level is an array":    `[{"hooks": {}}]`,
		"hooks is a string":        `{"hooks": "none"}`,
		"SessionStart is a object": `{"hooks": {"SessionStart": {"hooks": []}}}`,
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeTestFile(t, settingsFile(dir), content)

			if _, err := InstallSessionStartHook(dir, testHookCmd, 7); !errors.Is(err, ErrMalformedSettings) {
				t.Fatalf("install: expected ErrMalformedSettings, got %v", err)
			}
			if _, err := RemoveSessionStartHook(dir, 7); !errors.Is(err, ErrMalformedSettings) {
				t.Fatalf("remove: expected ErrMalformedSettings, got %v", err)
			}
			if _, err := HasSessionStartHook(dir, 7); !errors.Is(err, ErrMalformedSettings) {
				t.Fatalf("has: expected ErrMalformedSettings, got %v", err)
			}
			if got := readTestFile(t, settingsFile(dir)); got != content {
				t.Fatalf("PROJ-04: a malformed settings file was modified:\n%s", got)
			}
		})
	}
}

func TestProj04_RemoveDeletesOnlyOurHook(t *testing.T) {
	dir := t.TempDir()
	// The owner has their own SessionStart group, and has also added a hook
	// of theirs to the group we wrote. Only our hook object may go.
	writeTestFile(t, settingsFile(dir), `{
  "model": "sonnet",
  "hooks": {
    "SessionStart": [
      {"matcher": "startup", "hooks": [{"type": "command", "command": "echo owner-start"}]},
      {"hooks": [
        {"type": "command", "command": "`+testHookCmd+`", "timeout": 10},
        {"type": "command", "command": "echo owner-added"}
      ]}
    ]
  }
}`)

	changed, err := RemoveSessionStartHook(dir, 7)
	if err != nil || !changed {
		t.Fatalf("remove: changed=%v err=%v", changed, err)
	}
	got := decodeSettings(t, dir)
	if got["model"] != "sonnet" {
		t.Fatalf("PROJ-04: an unrelated key was lost: %#v", got)
	}
	groups := sessionStartGroups(t, got)
	if countCommand(groups, testHookCmd) != 0 {
		t.Fatalf("our hook is still there: %#v", groups)
	}
	if countCommand(groups, "echo owner-start") != 1 || countCommand(groups, "echo owner-added") != 1 {
		t.Fatalf("PROJ-04: an owner hook was removed: %#v", groups)
	}
	if len(groups) != 2 {
		t.Fatalf("a group still holding an owner hook must survive, got %d groups", len(groups))
	}

	again, err := RemoveSessionStartHook(dir, 7)
	if err != nil || again {
		t.Fatalf("a second remove must be a no-op: changed=%v err=%v", again, err)
	}
	assertAskGuardRemovalKeepsOwnerStopHooks(t)
}

// assertAskGuardRemovalKeepsOwnerStopHooks covers the Stop ask guard half of
// PROJ-04's remove: the command entry and a leftover marker prompt of
// workbench 7 go; the owner's hook beside the prompt, another workbench's
// prompt and the marker off the first line stay.
func assertAskGuardRemovalKeepsOwnerStopHooks(t *testing.T) {
	t.Helper()
	stopDir := t.TempDir()
	ours := WorkbenchAskGuardStopHookCommand("/tmp/acme bin/watchtower", 7)
	writeTestFile(t, settingsFile(stopDir), `{
  "model": "sonnet",
  "hooks": {
    "Stop": [
      {"hooks": [{"type": "command", "command": "`+ours+`", "timeout": 30}]},
      {"hooks": [
        {"type": "prompt", "prompt": "[watchtower-workbench ask-guard 7]\nleft over", "timeout": 30},
        {"type": "command", "command": "echo owner-stop"}
      ]},
      {"hooks": [{"type": "prompt", "prompt": "[watchtower-workbench ask-guard 8]\nanother workbench"}]},
      {"hooks": [{"type": "prompt", "prompt": "Done? [watchtower-workbench ask-guard 7]"}]}
    ]
  }
}`)
	before := eventGroups(t, decodeSettings(t, stopDir), "Stop")
	if changed, err := RemoveAskGuardHooks(stopDir, 7); err != nil || !changed {
		t.Fatalf("remove the ask guard: changed=%v err=%v", changed, err)
	}
	got := decodeSettings(t, stopDir)
	stop := eventGroups(t, got, "Stop")
	if got["model"] != "sonnet" || countCommand(stop, ours) != 0 || len(promptHooks(stop)) != 2 {
		t.Fatalf("PROJ-04: only our command entry and marker prompt may go, got %#v", got)
	}
	if len(stop) != 3 || countCommand(stop[:1], "echo owner-stop") != 1 || len(stop[0].(map[string]any)["hooks"].([]any)) != 1 ||
		!reflect.DeepEqual(stop[1:], before[2:]) {
		t.Fatalf("PROJ-04: the owner's Stop hooks must stay as they were, got %#v", stop)
	}
	if again, err := RemoveAskGuardHooks(stopDir, 7); err != nil || again {
		t.Fatalf("a second remove must be a no-op: changed=%v err=%v", again, err)
	}
}

func TestRemoveSessionStartHookDeletesAFileItLeavesEmpty(t *testing.T) {
	dir := t.TempDir()
	if _, err := InstallSessionStartHook(dir, testHookCmd, 7); err != nil {
		t.Fatalf("install: %v", err)
	}
	if changed, err := RemoveSessionStartHook(dir, 7); err != nil || !changed {
		t.Fatalf("remove: changed=%v err=%v", changed, err)
	}
	if _, err := os.Stat(settingsFile(dir)); !os.IsNotExist(err) {
		t.Fatalf("a settings file holding nothing but our hook must be deleted, stat err=%v", err)
	}
}

func TestRemoveSessionStartHookWithoutAFileIsANoop(t *testing.T) {
	dir := t.TempDir()
	changed, err := RemoveSessionStartHook(dir, 7)
	if err != nil || changed {
		t.Fatalf("remove with no file: changed=%v err=%v", changed, err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".claude")); !os.IsNotExist(err) {
		t.Fatalf("remove must not create .claude/")
	}
}

func TestProj04_InstallAndRemovePreserveTheSettingsFileMode(t *testing.T) {
	dir := t.TempDir()
	file := settingsFile(dir)
	writeTestFile(t, file, `{"model": "sonnet"}`)
	if err := os.Chmod(file, 0o600); err != nil {
		t.Fatalf("chmod: %v", err)
	}

	if _, err := InstallSessionStartHook(dir, testHookCmd, 7); err != nil {
		t.Fatalf("install: %v", err)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatalf("stat after install: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("install must preserve the file mode, got %v", info.Mode().Perm())
	}

	if _, err := RemoveSessionStartHook(dir, 7); err != nil {
		t.Fatalf("remove: %v", err)
	}
	info2, err := os.Stat(file)
	if err != nil {
		t.Fatalf("stat after remove: %v", err)
	}
	if info2.Mode().Perm() != 0o600 {
		t.Fatalf("remove must preserve the file mode, got %v", info2.Mode().Perm())
	}
}

// PROJ-04: a settings file managed as a symlink (e.g. by a dotfiles tool)
// must stay a symlink after install/remove — the write lands on its target,
// never replacing the link with a plain file. The target lies inside the
// folder; one outside it is refused (TestProj04_SymlinkOutsideTheFolderIsRefused).
func TestProj04_InstallAndRemoveThroughASymlinkKeepTheLink(t *testing.T) {
	dir := t.TempDir()
	realSettings := filepath.Join(dir, "dotfiles", "real-settings.json")
	writeTestFile(t, realSettings, `{"model": "sonnet"}`)
	link := settingsFile(dir)
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Symlink(realSettings, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	changed, err := InstallSessionStartHook(dir, testHookCmd, 7)
	if err != nil || !changed {
		t.Fatalf("install: changed=%v err=%v", changed, err)
	}
	info, err := os.Lstat(link)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the settings symlink must survive the install, lstat mode=%v err=%v", info.Mode(), err)
	}
	targetContent := readTestFile(t, realSettings)
	if !strings.Contains(targetContent, `"model": "sonnet"`) || !strings.Contains(targetContent, testHookCmd) {
		t.Fatalf("the symlink target must hold both the owner's key and our hook:\n%s", targetContent)
	}

	if _, err := RemoveSessionStartHook(dir, 7); err != nil {
		t.Fatalf("remove: %v", err)
	}
	info2, err := os.Lstat(link)
	if err != nil || info2.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the settings symlink must survive the remove, lstat mode=%v err=%v", info2.Mode(), err)
	}
	after := readTestFile(t, realSettings)
	if !strings.Contains(after, `"model": "sonnet"`) || strings.Contains(after, testHookCmd) {
		t.Fatalf("remove must drop our hook from the linked target: %s", after)
	}
}

// A symlinked settings file left with nothing but our hooks keeps its link:
// removing the link would leave the hooks in its (dotfiles) target, firing in
// every folder linking it. The target is emptied to {} instead. The target
// lies inside the folder, the only kind of link followed since 2026-10-14.
func TestProj04_RemoveLeavingNothingThroughASymlinkEmptiesTheTarget(t *testing.T) {
	dir := t.TempDir()
	realSettings := filepath.Join(dir, "dotfiles", "real-settings.json")
	writeTestFile(t, realSettings, `{}`)
	link := settingsFile(dir)
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Symlink(realSettings, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if _, err := InstallSessionStartHook(dir, testHookCmd, 7); err != nil {
		t.Fatalf("install: %v", err)
	}
	if _, err := InstallStopHook(dir, WorkbenchStopHookCommand("/tmp/acme bin/watchtower", 7), 7); err != nil {
		t.Fatalf("install stop: %v", err)
	}

	for _, remove := range []func(string, int64) (bool, error){RemoveSessionStartHook, RemoveStopHook} {
		if changed, err := remove(dir, 7); err != nil || !changed {
			t.Fatalf("remove: changed=%v err=%v", changed, err)
		}
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the settings symlink must survive a remove that leaves nothing, err=%v", err)
	}
	if got := strings.TrimSpace(readTestFile(t, realSettings)); got != "{}" {
		t.Fatalf("the linked target must be emptied of our hooks, got %s", got)
	}
}

// PROJ-04 (owner decision 2026-10-14, ask #109): a settings symlink whose
// target lies outside the folder — e.g. ~/.claude/settings.json, which
// would make our hooks global — is refused by install and remove alike,
// with an error naming the link and its target; the target stays
// byte-identical and the link untouched.
func TestProj04_SymlinkOutsideTheFolderIsRefused(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "settings.json")
	link := settingsFile(dir)
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Symlink(outside, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	ours := `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"` + testHookCmd + `"}]}]},"model":"sonnet"}`
	for _, content := range []string{`{"model": "sonnet"}`, ours} {
		writeTestFile(t, outside, content)
		ops := map[string]func() (bool, error){
			"install":       func() (bool, error) { return InstallSessionStartHook(dir, testHookCmd, 7) },
			"install stop":  func() (bool, error) { return InstallStopHook(dir, testHookCmd, 7) },
			"install state": func() (bool, error) { return InstallStateHooks(dir, "/tmp/acme/watchtower", 7) },
			"remove":        func() (bool, error) { return RemoveSessionStartHook(dir, 7) },
			"remove state":  func() (bool, error) { return RemoveStateHooks(dir, 7) },
		}
		for name, op := range ops {
			changed, err := op()
			if !errors.Is(err, ErrSymlinkOutsideFolder) || changed {
				t.Fatalf("%s through a link leaving the folder: changed=%v err=%v", name, changed, err)
			}
			if msg := err.Error(); !strings.Contains(msg, link) || !strings.Contains(msg, "settings.json") || !strings.Contains(msg, "regular file") {
				t.Fatalf("%s: the error must name the link, its target and the fix: %s", name, msg)
			}
			if got := readTestFile(t, outside); got != content {
				t.Fatalf("%s: the outside target must stay byte-identical, got %s", name, got)
			}
			if target, err := os.Readlink(link); err != nil || target != outside {
				t.Fatalf("%s: the link must be untouched: target=%q err=%v", name, target, err)
			}
		}
	}
	t.Run("directory link", testProj04DirectoryLinkOutsideTheFolderIsRefused)
}

// The same refusal holds when the .claude directory itself is a symlink
// leaving the folder: the settings file under it is a regular file, but a
// write would still land outside (ask #109). Part of
// TestProj04_SymlinkOutsideTheFolderIsRefused.
func testProj04DirectoryLinkOutsideTheFolderIsRefused(t *testing.T) {
	dir := t.TempDir()
	outsideDir := t.TempDir()
	outside := filepath.Join(outsideDir, "settings.local.json")
	if err := os.Symlink(outsideDir, filepath.Join(dir, ".claude")); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	ours := `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"` + testHookCmd + `"}]}]},"model":"sonnet"}`
	for _, content := range []string{"", `{"model": "sonnet"}`, ours} {
		if content == "" {
			_ = os.Remove(outside)
		} else {
			writeTestFile(t, outside, content)
		}
		ops := map[string]func() (bool, error){
			"install": func() (bool, error) { return InstallSessionStartHook(dir, testHookCmd, 7) },
			"remove":  func() (bool, error) { return RemoveSessionStartHook(dir, 7) },
		}
		for name, op := range ops {
			changed, err := op()
			if content == "" && name == "remove" {
				if err != nil || changed {
					t.Fatalf("remove with no settings file: changed=%v err=%v", changed, err)
				}
				continue
			}
			if !errors.Is(err, ErrSymlinkOutsideFolder) || changed {
				t.Fatalf("%s through a .claude link leaving the folder: changed=%v err=%v", name, changed, err)
			}
			if !strings.Contains(err.Error(), filepath.Join(dir, ".claude")) {
				t.Fatalf("%s: the error must name the directory link: %v", name, err)
			}
			if content == "" {
				if _, err := os.Stat(outside); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("%s: nothing may be created outside the folder, stat err=%v", name, err)
				}
			} else if got := readTestFile(t, outside); got != content {
				t.Fatalf("%s: the outside file must stay byte-identical, got %s", name, got)
			}
		}
	}
}

// A dangling symlink can never be safely written through: resolution fails
// before any write, so the link is left exactly as it was.
func TestProj04_InstallThroughADanglingSymlinkErrorsWithoutTouchingIt(t *testing.T) {
	dir := t.TempDir()
	link := settingsFile(dir)
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	missing := filepath.Join(t.TempDir(), "gone.json")
	if err := os.Symlink(missing, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	if _, err := InstallSessionStartHook(dir, testHookCmd, 7); err == nil {
		t.Fatalf("expected an error installing through a dangling symlink")
	}
	info, err := os.Lstat(link)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("a dangling symlink must be left untouched, lstat mode=%v err=%v", info.Mode(), err)
	}
	if target, err := os.Readlink(link); err != nil || target != missing {
		t.Fatalf("the dangling symlink's target must be unchanged: target=%q err=%v", target, err)
	}
}

func TestHasSessionStartHook(t *testing.T) {
	dir := t.TempDir()
	if ok, err := HasSessionStartHook(dir, 7); err != nil || ok {
		t.Fatalf("before install: ok=%v err=%v", ok, err)
	}
	if _, err := InstallSessionStartHook(dir, testHookCmd, 7); err != nil {
		t.Fatalf("install: %v", err)
	}
	if ok, err := HasSessionStartHook(dir, 7); err != nil || !ok {
		t.Fatalf("after install: ok=%v err=%v", ok, err)
	}
	if ok, _ := HasSessionStartHook(dir, 8); ok {
		t.Fatalf("recognition must be scoped to the project id")
	}
}

// I2: recognition survives a change of which watchtower binary wrote the
// hook — the owner's terminal (bin on PATH) and the Desktop's CLI store
// (a different absolute path) must both be recognised as our hook for the
// same project, so an install from the second binary updates the first
// entry in place instead of adding a second one, and a remove from either
// binary takes it out.
func TestProj04_HookRecognitionSurvivesADifferentWatchtowerBinary(t *testing.T) {
	dir := t.TempDir()
	binA := WorkbenchHookCommand("/usr/local/bin/watchtower", 7)
	binB := WorkbenchHookCommand("/Users/owner/Library/Application Support/Watchtower/bin/watchtower", 7)
	if binA == binB {
		t.Fatalf("fixture bug: the two commands must differ")
	}

	if _, err := InstallSessionStartHook(dir, binA, 7); err != nil {
		t.Fatalf("install with bin A: %v", err)
	}
	changed, err := InstallSessionStartHook(dir, binB, 7)
	if err != nil {
		t.Fatalf("install with bin B: %v", err)
	}
	if !changed {
		t.Fatalf("a different binary path must be treated as an update, not a no-op")
	}
	groups := sessionStartGroups(t, decodeSettings(t, dir))
	if n := countCommand(groups, binA) + countCommand(groups, binB); n != 1 || countCommand(groups, binB) != 1 {
		t.Fatalf("expected exactly one entry, running bin B, got %#v", groups)
	}

	if ok, err := HasSessionStartHook(dir, 7); err != nil || !ok {
		t.Fatalf("has, after the bin change: ok=%v err=%v", ok, err)
	}
	if _, err := RemoveSessionStartHook(dir, 7); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if ok, err := HasSessionStartHook(dir, 7); err != nil || ok {
		t.Fatalf("remove must take out the entry regardless of which bin wrote it: ok=%v err=%v", ok, err)
	}
}

// --- git exclude ---

// fakeRepo makes dir look like a git work tree: .git/info exists, nothing
// is exec'd.
func fakeRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".git", "info"), 0o755); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}
	return dir
}

var testExcludeLines = []string{".claude/skills/watchtower-workbench/", ".claude/settings.local.json"}

func TestEnsureGitExcludeAddsAnchoredBlockOnce(t *testing.T) {
	dir := fakeRepo(t)
	added, err := EnsureGitExclude(t.Context(), dir, testExcludeLines)
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	want := []string{"/.claude/skills/watchtower-workbench/", "/.claude/settings.local.json"}
	if strings.Join(added, "|") != strings.Join(want, "|") {
		t.Fatalf("added = %v, want %v", added, want)
	}
	exclude := filepath.Join(dir, ".git", "info", "exclude")
	content := readTestFile(t, exclude)
	wantContent := excludeBegin + "\n" + want[0] + "\n" + want[1] + "\n" + excludeEnd + "\n"
	if content != wantContent {
		t.Fatalf("exclude file:\n%s\nwant:\n%s", content, wantContent)
	}

	again, err := EnsureGitExclude(t.Context(), dir, testExcludeLines)
	if err != nil || len(again) != 0 {
		t.Fatalf("a second ensure must add nothing: added=%v err=%v", again, err)
	}
	if readTestFile(t, exclude) != wantContent {
		t.Fatalf("a second ensure must not rewrite the file")
	}
}

func TestEnsureGitExcludeKeepsOwnerLinesAndSkipsWhatTheOwnerHas(t *testing.T) {
	dir := fakeRepo(t)
	exclude := filepath.Join(dir, ".git", "info", "exclude")
	owner := "# git ls-files --others --exclude-from=.git/info/exclude\n*.swp\n/.claude/settings.local.json\n"
	writeTestFile(t, exclude, owner)

	added, err := EnsureGitExclude(t.Context(), dir, testExcludeLines)
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if len(added) != 1 || added[0] != "/.claude/skills/watchtower-workbench/" {
		t.Fatalf("only the line the owner lacks may be added, got %v", added)
	}
	content := readTestFile(t, exclude)
	if !strings.HasPrefix(content, owner) {
		t.Fatalf("owner lines must be kept first and verbatim:\n%s", content)
	}

	// Removing ours must not take the owner's identical line with it.
	if err := RemoveGitExclude(t.Context(), dir, testExcludeLines); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if got := readTestFile(t, exclude); got != owner {
		t.Fatalf("after remove the file must be exactly the owner's again:\n%s", got)
	}
}

func TestRemoveGitExcludeRemovesOnlyTheGivenLines(t *testing.T) {
	dir := fakeRepo(t)
	if _, err := EnsureGitExclude(t.Context(), dir, testExcludeLines); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if err := RemoveGitExclude(t.Context(), dir, testExcludeLines[:1]); err != nil {
		t.Fatalf("remove one: %v", err)
	}
	exclude := filepath.Join(dir, ".git", "info", "exclude")
	want := excludeBegin + "\n/.claude/settings.local.json\n" + excludeEnd + "\n"
	if got := readTestFile(t, exclude); got != want {
		t.Fatalf("exclude file:\n%s\nwant:\n%s", got, want)
	}
	if err := RemoveGitExclude(t.Context(), dir, testExcludeLines); err != nil {
		t.Fatalf("remove rest: %v", err)
	}
	if got := readTestFile(t, exclude); got != "" {
		t.Fatalf("an emptied block must lose its markers, got:\n%s", got)
	}
}

// A CRLF-authored exclude file (some owner editors normalize this way) must
// still be recognised: a pre-existing pattern is skipped, not duplicated,
// and the owner's CRLF lines are kept byte-for-byte rather than rewritten.
func TestEnsureGitExcludeRecognizesACRLFOwnerLine(t *testing.T) {
	dir := fakeRepo(t)
	exclude := filepath.Join(dir, ".git", "info", "exclude")
	owner := "*.swp\r\n/.claude/settings.local.json\r\n"
	writeTestFile(t, exclude, owner)

	added, err := EnsureGitExclude(t.Context(), dir, testExcludeLines)
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if len(added) != 1 || added[0] != "/.claude/skills/watchtower-workbench/" {
		t.Fatalf("the CRLF-authored owner line must be recognised as already present, got %v", added)
	}
	content := readTestFile(t, exclude)
	if !strings.HasPrefix(content, owner) {
		t.Fatalf("the owner's CRLF lines must be kept byte-for-byte:\n%q", content)
	}
}

func TestEnsureGitExcludeOutsideAWorkTreeIsANoop(t *testing.T) {
	dir := t.TempDir()
	added, err := EnsureGitExclude(t.Context(), dir, testExcludeLines)
	if err != nil || added != nil {
		t.Fatalf("outside a work tree: added=%v err=%v", added, err)
	}
	if err := RemoveGitExclude(t.Context(), dir, testExcludeLines); err != nil {
		t.Fatalf("remove outside a work tree: %v", err)
	}
}

// A linked worktree's .git is a file; git reads info/exclude from the
// common dir named by the worktree's gitdir/commondir.
func TestEnsureGitExcludeInALinkedWorktreeUsesTheCommonDir(t *testing.T) {
	main := fakeRepo(t)
	wtGitDir := filepath.Join(main, ".git", "worktrees", "wt")
	writeTestFile(t, filepath.Join(wtGitDir, "commondir"), "../..\n")
	wt := t.TempDir()
	writeTestFile(t, filepath.Join(wt, ".git"), "gitdir: "+wtGitDir+"\n")

	if _, err := EnsureGitExclude(t.Context(), wt, testExcludeLines); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	content := readTestFile(t, filepath.Join(main, ".git", "info", "exclude"))
	if !strings.Contains(content, "/.claude/settings.local.json") {
		t.Fatalf("the common dir's exclude was not written:\n%s", content)
	}
}

// A project folder below the work tree's top gets patterns anchored from
// the top, with glob characters in its path escaped.
func TestEnsureGitExcludeInASubfolderAnchorsFromTheTop(t *testing.T) {
	top := fakeRepo(t)
	sub := filepath.Join(top, "apps", "acme [beta] ü")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	added, err := EnsureGitExclude(t.Context(), sub, testExcludeLines[1:])
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	want := `/apps/acme \[beta] ü/.claude/settings.local.json`
	if len(added) != 1 || added[0] != want {
		t.Fatalf("added = %v, want [%s]", added, want)
	}
}

// HasOwnGitExclude sees the anchored, escaped pattern EnsureGitExclude wrote
// for a subfolder whose name holds glob characters.
func TestHasOwnGitExclude_EscapedSubfolder(t *testing.T) {
	top := fakeRepo(t)
	sub := filepath.Join(top, "acme [beta]")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if _, err := EnsureGitExclude(t.Context(), sub, []string{AutomationsExcludeLine}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	ok, err := HasOwnGitExclude(sub, AutomationsExcludeLine)
	if err != nil || !ok {
		t.Fatalf("HasOwnGitExclude = %v, %v; want true", ok, err)
	}
	want := excludeBegin + "\n" + `/acme \[beta]/.watchtower/automations/` + "\n" + excludeEnd + "\n"
	if got := readTestFile(t, filepath.Join(top, ".git", "info", "exclude")); got != want {
		t.Fatalf("exclude file:\n%s\nwant:\n%s", got, want)
	}
}

// The owner's identical line outside our block is theirs, not ours.
func TestHasOwnGitExclude_OwnerLineIsNotOurs(t *testing.T) {
	dir := fakeRepo(t)
	exclude := filepath.Join(dir, ".git", "info", "exclude")
	owner := "/.watchtower/automations/\n"
	writeTestFile(t, exclude, owner)
	if ok, err := HasOwnGitExclude(dir, AutomationsExcludeLine); err != nil || ok {
		t.Fatalf("an owner line must not count as ours: ok=%v err=%v", ok, err)
	}
	added, err := EnsureGitExclude(t.Context(), dir, []string{AutomationsExcludeLine})
	if err != nil || len(added) != 0 {
		t.Fatalf("ensure must skip the owner's line: added=%v err=%v", added, err)
	}
	if ok, err := HasOwnGitExclude(dir, AutomationsExcludeLine); err != nil || ok {
		t.Fatalf("still the owner's line after ensure: ok=%v err=%v", ok, err)
	}
	if got := readTestFile(t, exclude); got != owner {
		t.Fatalf("exclude file changed:\n%s", got)
	}
}

func TestHasOwnGitExclude_NotAWorkTree(t *testing.T) {
	ok, err := HasOwnGitExclude(t.TempDir(), AutomationsExcludeLine)
	if err != nil || ok {
		t.Fatalf("outside a work tree: ok=%v err=%v", ok, err)
	}
}

// A writer waiting on the exclude lock gives up with its caller's context
// and writes nothing.
func TestEnsureGitExclude_LockHeldHonoursCallerCtx(t *testing.T) {
	dir := fakeRepo(t)
	exclude := filepath.Join(dir, ".git", "info", "exclude")
	if _, err := EnsureGitExclude(t.Context(), dir, testExcludeLines); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	before := readTestFile(t, exclude)

	unlock, err := gitdir.LockExclude(t.Context(), filepath.Join(dir, ".git"))
	if err != nil {
		t.Fatalf("lock: %v", err)
	}
	defer unlock()
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()

	if _, err := EnsureGitExclude(cancelled, dir, []string{AutomationsExcludeLine}); !errors.Is(err, context.Canceled) {
		t.Fatalf("ensure under a held lock: err=%v, want context.Canceled", err)
	}
	if err := RemoveGitExclude(cancelled, dir, testExcludeLines); !errors.Is(err, context.Canceled) {
		t.Fatalf("remove under a held lock: err=%v, want context.Canceled", err)
	}
	if got := readTestFile(t, exclude); got != before {
		t.Fatalf("exclude file changed while the lock was held:\n%s", got)
	}
}

// Nothing to remove takes no lock: a done ctx still succeeds and no lock
// file is created.
func TestRemoveGitExclude_NothingToRemoveTakesNoLock(t *testing.T) {
	dir := fakeRepo(t)
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := RemoveGitExclude(cancelled, dir, nil); err != nil {
		t.Fatalf("empty remove: %v", err)
	}
	if err := RemoveGitExclude(cancelled, dir, testExcludeLines); err != nil {
		t.Fatalf("remove of absent lines: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git", "info", "watchtower-exclude.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a no-op remove must not create the lock file: %v", err)
	}
}

// Lines already present take no lock: a done ctx still succeeds and no lock
// file is created.
func TestEnsureGitExclude_AlreadyPresentTakesNoLock(t *testing.T) {
	dir := fakeRepo(t)
	writeTestFile(t, filepath.Join(dir, ".git", "info", "exclude"), "/.watchtower/automations/\n")
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	added, err := EnsureGitExclude(cancelled, dir, []string{AutomationsExcludeLine})
	if err != nil || added != nil {
		t.Fatalf("ensure of a present line: added=%v err=%v", added, err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git", "info", "watchtower-exclude.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a no-op ensure must not create the lock file: %v", err)
	}
}
