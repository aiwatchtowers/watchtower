package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/fsutil"
	"watchtower/internal/harness"
	"watchtower/internal/sessionagent"
)

const secret = "sk-very-secret-key"

// prepareHome points the owner's config folder at a temp one, never the real
// ~/.config/opencode, and returns it (not created) with a session's input.
func prepareHome(t *testing.T) (owner string, in harness.PrepareInput) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("OPENCODE_CONFIG_DIR", "")
	ws := t.TempDir()
	return filepath.Join(home, ".config", "opencode"), harness.PrepareInput{
		Workspace: ws, DBPath: filepath.Join(ws, "it's acme.db"), Row: 12, SessionID: testSession, HookBinary: "/bin/watchtower",
		MCPArgs: []string{"mcp", "--workbench", "7", "--agent", "opencode"}}
}

func put(t *testing.T, path, body string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(body), 0o644))
}

func prepare(t *testing.T, in harness.PrepareInput) (dir string, env []string) {
	t.Helper()
	env, err := module{}.PrepareSession(t.Context(), in)
	require.NoError(t, err)
	dir = filepath.Join(in.Workspace, "sessions", "12", "opencode")
	require.Equal(t, exportsFor(dir, in), env[0])
	return dir, env
}

// exportsFor is the environment entry that names the session's config
// folder and id to the start command and marks the run.
func exportsFor(dir string, in harness.PrepareInput) string {
	return harness.LaunchExportsEnv + "=export OPENCODE_CONFIG_DIR=" + sessionagent.ShellQuote(dir) +
		" WATCHTOWER_SESSION_ID=" + sessionagent.ShellQuote(in.SessionID) + "; " + sessionagent.ShellQuote(in.HookBinary) +
		" workbench run-started --row " + strconv.FormatInt(in.Row, 10) + " --session " + sessionagent.ShellQuote(in.SessionID) + " --db " + sessionagent.ShellQuote(in.DBPath) + " || exit 119"
}

// noticeOf is the line env has for the owner, "" for none.
func noticeOf(env []string) string {
	for _, e := range env {
		if n, ok := strings.CutPrefix(e, "WATCHTOWER_LAUNCH_NOTICE="); ok {
			return n
		}
	}
	return ""
}

func readConfig(t *testing.T, dir string) map[string]any {
	t.Helper()
	return readJSON(t, filepath.Join(dir, "opencode.json"))
}

func readJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var m map[string]any
	require.NoError(t, json.Unmarshal(data, &m), string(data))
	return m
}

// snapshot is every path under root with its mode and its content or target.
func snapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	require.NoError(t, filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		body := ""
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			body, err = os.Readlink(p)
		case d.Type().IsRegular():
			var b []byte
			b, err = os.ReadFile(p) //nolint:gosec // G122: the test's own temp folder
			body = string(b)
		}
		out[p] = info.Mode().String() + " " + body
		return err
	}))
	return out
}

// failWrites makes the write of a file named name fail after doing half of
// what do does.
func failWrites(t *testing.T, name string, do func(path string)) {
	t.Helper()
	write := writeFile
	t.Cleanup(func() { writeFile = write })
	writeFile = func(path string, data []byte, perm os.FileMode) error {
		if filepath.Base(path) == name {
			if do != nil {
				do(path)
			}
			return &fs.PathError{Op: "write", Path: path, Err: errors.New("no space left on device")}
		}
		return write(path, data, perm)
	}
}

func TestOpenCodeSessionConfigDefaultAsk(t *testing.T) {
	owner, in := prepareHome(t)
	dir, env := prepare(t, in)
	assert.Len(t, env, 1, "no owner config is not worth a line")
	assert.NoDirExists(t, owner)
	c := readConfig(t, dir)
	ask := func(a string) any { return map[string]any{"action": a, "resource": "*", "effect": "ask"} }
	assert.Equal(t, []any{ask("shell"), ask("edit"), ask("write")}, c["permissions"])
	assert.Equal(t, []any{"./plugins/watchtower"}, c["plugins"])
	assert.Equal(t, map[string]any{"servers": map[string]any{"watchtower-workbench": map[string]any{
		"type": "local", "command": []any{"/bin/watchtower", "mcp", "--workbench", "7", "--agent", "opencode"}}}}, c["mcp"])

	put(t, filepath.Join(owner, "opencode.json"), `{"permissions": []}`)
	prepare(t, in)
	assert.Equal(t, []any{}, readConfig(t, dir)["permissions"], "the owner's own rules stand, an empty list too")
	put(t, filepath.Join(owner, "opencode.json"), `{"permissions": null}`)
	prepare(t, in)
	assert.Len(t, readConfig(t, dir)["permissions"], 3)
}

// The owner's two files stay two: OpenCode reads both, and its own merge
// keeps every list and the order of the rules. Watchtower's entries are in
// the later one.
func TestOpenCodeSessionConfigCarriesOwnerConfig(t *testing.T) {
	owner, in := prepareHome(t)
	in.SkillDirs = []string{"/skills"}
	put(t, filepath.Join(owner, "opencode.json"), `{"model": "a/one", "theme": "x", "plugins": ["./plugins/one", "./plugins/watchtower"],
		"permissions": [{"action":"shell","resource":"rm*","effect":"deny"}]}`)
	put(t, filepath.Join(owner, "opencode.jsonc"), "\xef\xbb\xbf"+`{
  // a comment with "quotes" and , }
  "model": "a/two", /* and
  another */
  "provider": {"p": {"b": 3, "key": "{env:SOME_KEY}", "url": "https://example.com//x", "n": 12345678901234567890},},
  "mcp": {"timeout": 5, "servers": {"mine": {"type": "local", "command": ["x"]}, "watchtower-workbench": {"old": true}}},
  "plugins": ["./plugins/mine", "./plugins/watchtower",],
  "skills": ["{file:./s}"],
  "permissions": [{"action":"shell","resource":"z*","effect":"allow"},{"action":"shell","resource":"a*","effect":"deny"}],
}`)
	dir, env := prepare(t, in)
	assert.Empty(t, noticeOf(env))
	first := readConfig(t, dir)
	assert.Equal(t, map[string]any{"model": "a/one", "theme": "x", "plugins": []any{"./plugins/one"},
		"permissions": []any{map[string]any{"action": "shell", "resource": "rm*", "effect": "deny"}}}, first)
	c := readJSON(t, filepath.Join(dir, "opencode.jsonc"))
	data, err := os.ReadFile(filepath.Join(dir, "opencode.jsonc"))
	require.NoError(t, err)
	assert.Contains(t, string(data), "12345678901234567890", "a value is carried as it was written")
	assert.Equal(t, "a/two", c["model"])
	p := c["provider"].(map[string]any)["p"].(map[string]any)
	assert.Equal(t, []any{3.0, "{env:SOME_KEY}", "https://example.com//x"}, []any{p["b"], p["key"], p["url"]})
	mcp := c["mcp"].(map[string]any)
	assert.Equal(t, 5.0, mcp["timeout"])
	servers := mcp["servers"].(map[string]any)
	assert.Contains(t, servers, "mine")
	assert.Equal(t, "local", servers["watchtower-workbench"].(map[string]any)["type"])
	assert.Equal(t, []any{"./plugins/mine", "./plugins/watchtower"}, c["plugins"])
	assert.Equal(t, []any{"{file:./s}", "/skills"}, c["skills"])
	assert.Equal(t, "z*", c["permissions"].([]any)[0].(map[string]any)["resource"], "rule order is the owner's")

	// One file left: it is the session's only one, Watchtower's entries in it.
	require.NoError(t, os.Remove(filepath.Join(owner, "opencode.json")))
	prepare(t, in)
	assert.NoFileExists(t, filepath.Join(dir, "opencode.jsonc"))
	c = readConfig(t, dir)
	assert.Equal(t, "a/two", c["model"])
	assert.Contains(t, c["mcp"].(map[string]any)["servers"], "watchtower-workbench")
}

func rule(action, resource, effect string) any {
	return map[string]any{"action": action, "resource": resource, "effect": effect}
}

var askRules = []any{rule("shell", "*", "ask"), rule("edit", "*", "ask"), rule("write", "*", "ask")}

// The default question is only for an owner with no rules at all: OpenCode
// still reads the first version's keys, and the last matching rule wins.
func TestOpenCodeDefaultAskNeverOverridesOwnerRules(t *testing.T) {
	for name, body := range map[string]string{
		"permission string": `{"permission": "deny"}`,
		"permission object": `{"permission": {"edit": "deny", "bash": {"*": "ask", "git push*": "deny"}}}`,
		"tools":             `{"tools": {"write": false}}`,
	} {
		for _, file := range []string{"opencode.json", "opencode.jsonc"} {
			t.Run(name+" "+file, func(t *testing.T) {
				owner, in := prepareHome(t)
				put(t, filepath.Join(owner, file), body)
				put(t, filepath.Join(owner, "AGENTS.md"), "x")
				dir, env := prepare(t, in)
				assert.Empty(t, noticeOf(env))
				c := readConfig(t, dir)
				assert.NotContains(t, c, "permissions")
				var want map[string]any
				require.NoError(t, json.Unmarshal([]byte(body), &want))
				for k, v := range want {
					assert.Equal(t, v, c[k])
				}
			})
		}
	}
	t.Run("the other file", func(t *testing.T) {
		owner, in := prepareHome(t)
		put(t, filepath.Join(owner, "opencode.json"), `{"model": "m"}`)
		put(t, filepath.Join(owner, "opencode.jsonc"), `{"tools": {"bash": false}}`)
		dir, _ := prepare(t, in)
		assert.NotContains(t, readConfig(t, dir), "permissions")
		assert.NotContains(t, readJSON(t, filepath.Join(dir, "opencode.jsonc")), "permissions")
	})
	t.Run("null sets nothing", func(t *testing.T) {
		owner, in := prepareHome(t)
		put(t, filepath.Join(owner, "opencode.json"), `{"tools": null, "permission": null, "permissions": null}`)
		dir, _ := prepare(t, in)
		assert.Equal(t, askRules, readConfig(t, dir)["permissions"])
	})
}

// Rules OpenCode would skip in silence: the owner is told, and the question
// goes in front of the rules that do hold, so none of them gets weaker.
func TestOpenCodeMalformedRulesAskAndSaySo(t *testing.T) {
	deny := rule("shell", "rm*", "deny")
	for name, tc := range map[string]struct {
		body, notice string
		want         []any
	}{
		"object":      {`{"permissions": {"shell": "deny"}}`, `"permissions" in your`, askRules},
		"string":      {`{"permissions": "deny"}`, `"permissions" in your`, askRules},
		"element":     {`{"permissions": [{"action":"shell","resource":"rm*","effect":"deny"}, "x"]}`, `A rule in "permissions"`, append(slices.Clone(askRules), deny, "x")},
		"no resource": {`{"permissions": [{"action":"shell","effect":"deny"}]}`, `A rule in "permissions"`, append(slices.Clone(askRules), map[string]any{"action": "shell", "effect": "deny"})},
		"effect":      {`{"permissions": [{"action":"shell","resource":"*","effect":"never"}]}`, `A rule in "permissions"`, append(slices.Clone(askRules), rule("shell", "*", "never"))},
		"v1 shape":    {`{"permission": 5}`, `"permission" in your`, askRules},
		"v1 effect":   {`{"permission": {"bash": "never"}}`, `A rule in "permission"`, askRules},
		"v1 pattern":  {`{"permission": {"bash": {"*": 1}}}`, `A rule in "permission"`, askRules},
		"tools shape": {`{"tools": ["bash"]}`, `"tools" in your`, askRules},
		"tools value": {`{"tools": {"bash": "no"}}`, `A rule in "tools"`, askRules},
		// OpenCode reads the first version's keys before "permissions", so a
		// question there would win over them: none for what they already rule.
		"beside v1 bash": {`{"permission": {"bash": "deny"}, "permissions": {}}`, `"permissions" in your`, askRules[1:]},
		// OpenCode maps the exact names write, patch and apply_patch to edit
		// (bash to shell), then matches with only * and ? as wildcards, case
		// kept: a v1 "write" rules edit, not the write action.
		"beside v1 patch":   {`{"tools": {"apply_patch": false}, "permissions": {}}`, `"permissions" in your`, []any{askRules[0], askRules[2]}},
		"beside v1 write":   {`{"tools": {"write": false}, "permissions": {}}`, `"permissions" in your`, []any{askRules[0], askRules[2]}},
		"beside v1 edit":    {`{"permission": {"edit": "deny"}, "permissions": {}}`, `"permissions" in your`, []any{askRules[0], askRules[2]}},
		"beside v1 *rite":   {`{"permission": {"*rite": "deny"}, "permissions": {}}`, `"permissions" in your`, askRules[:2]},
		"beside v1 sh?ll":   {`{"permission": {"sh?ll": "deny"}, "permissions": {}}`, `"permissions" in your`, askRules[1:]},
		"beside v1 sh[e]ll": {`{"permission": {"sh[e]ll": "deny"}, "permissions": {}}`, `"permissions" in your`, askRules},
		"beside v1 Bash":    {`{"permission": {"Bash": "deny"}, "permissions": {}}`, `"permissions" in your`, askRules},
		"beside v1 ba*":     {`{"permission": {"ba*": "deny"}, "permissions": 1}`, `"permissions" in your`, askRules},
		"beside v1 all":     {`{"permission": "deny", "permissions": 1}`, `"permissions" in your`, []any{}},
		"beside v1 glob":    {`{"permission": {"*": "deny"}, "permissions": 1}`, `"permissions" in your`, []any{}},
		"beside v1 mcp_*":   {`{"tools": {"mcp_*": false}, "permissions": 1}`, `"permissions" in your`, askRules},
		"beside v1 web*":    {`{"permission": {"web*": "deny"}, "permissions": 1}`, `"permissions" in your`, askRules},
	} {
		t.Run(name, func(t *testing.T) {
			owner, in := prepareHome(t)
			put(t, filepath.Join(owner, "opencode.json"), tc.body)
			dir, env := prepare(t, in)
			assert.Contains(t, noticeOf(env), tc.notice)
			assert.Equal(t, tc.want, readConfig(t, dir)["permissions"])
		})
	}
	t.Run("in the second file", func(t *testing.T) {
		owner, in := prepareHome(t)
		put(t, filepath.Join(owner, "opencode.json"), `{"permissions": [{"action":"shell","resource":"rm*","effect":"deny"}]}`)
		put(t, filepath.Join(owner, "opencode.jsonc"), `{"permissions": 1, "tools": {"edit": false}}`)
		dir, env := prepare(t, in)
		assert.Contains(t, noticeOf(env), `"permissions" in your`)
		assert.Equal(t, append(slices.Clone(askRules), deny), readConfig(t, dir)["permissions"], "in front of every rule of both files")
		second := readJSON(t, filepath.Join(dir, "opencode.jsonc"))
		assert.Equal(t, []any{}, second["permissions"])
		assert.Equal(t, map[string]any{"edit": false}, second["tools"])
	})
}

// A reference OpenCode resolves against the config file's folder still names
// the owner's file when it leaves that folder; what stays inside is linked.
func TestOpenCodeReferencesOutOfTheConfigFolder(t *testing.T) {
	owner, in := prepareHome(t)
	up := filepath.Dir(owner)
	put(t, filepath.Join(owner, "opencode.json"), `{
  // "{file:../commented}"
  "plugins": ["../shared/p", "./in/p", "./../shared/q", "npm-package", "-x", {"package": "../shared/o", "options": {"path": "../kept"}}],
  "plugin": ["../v1", ["../v1/tuple", {"a": "../kept"}]],
  "reference": {"v1": "../v1docs"},
  "references": {"a": "../docs", "b": {"path": "./../more"}, "c": "./here"},
  "instructions": ["../project-relative.md"],
  "skills": ["../project-relative"],
  "x": "{file:../secrets/key} {file:./in} {file:~/k} {file:/abs} {file:sub/../../y}",
}`)
	dir, env := prepare(t, in)
	assert.Empty(t, noticeOf(env))
	c := readConfig(t, dir)
	assert.Equal(t, []any{up + "/shared/p", "./in/p", up + "/shared/q", "npm-package", "-x",
		map[string]any{"package": up + "/shared/o", "options": map[string]any{"path": "../kept"}}, "./plugins/watchtower"}, c["plugins"])
	assert.Equal(t, []any{up + "/v1", []any{up + "/v1/tuple", map[string]any{"a": "../kept"}}}, c["plugin"])
	assert.Equal(t, map[string]any{"v1": up + "/v1docs"}, c["reference"])
	assert.Equal(t, map[string]any{"a": up + "/docs", "b": map[string]any{"path": up + "/more"}, "c": "./here"}, c["references"])
	assert.Equal(t, []any{"../project-relative.md"}, c["instructions"], "OpenCode looks for these in the project")
	assert.Equal(t, []any{"../project-relative"}, c["skills"])
	assert.Equal(t, "{file:"+up+"/secrets/key} {file:./in} {file:~/k} {file:/abs} {file:"+up+"/y}", c["x"])
}

func TestOpenCodeSkillsV1Object(t *testing.T) {
	owner, in := prepareHome(t)
	in.SkillDirs = []string{"/ours"}
	put(t, filepath.Join(owner, "opencode.json"), `{"skills": {"paths": ["~/mine"], "urls": ["https://example.com/s"]}}`)
	dir, env := prepare(t, in)
	assert.Empty(t, noticeOf(env))
	assert.Equal(t, []any{"~/mine", "https://example.com/s", "/ours"}, readConfig(t, dir)["skills"])
	put(t, filepath.Join(owner, "opencode.json"), `{"skills": {"paths": "x"}}`)
	_, env = prepare(t, in)
	assert.Contains(t, noticeOf(env), `"skills.paths" in your OpenCode config`)
	assert.Equal(t, []any{"/ours"}, readConfig(t, dir)["skills"])
	// The valid field stays; only the malformed one is left out and named.
	put(t, filepath.Join(owner, "opencode.json"), `{"skills": {"paths": "x", "urls": ["https://example.com/s"]}}`)
	_, env = prepare(t, in)
	assert.Contains(t, noticeOf(env), `"skills.paths" in your OpenCode config`)
	assert.NotContains(t, noticeOf(env), `"skills.urls"`)
	assert.Equal(t, []any{"https://example.com/s", "/ours"}, readConfig(t, dir)["skills"])
	put(t, filepath.Join(owner, "opencode.json"), `{"skills": {"paths": ["~/mine"], "urls": 1}}`)
	_, env = prepare(t, in)
	assert.Contains(t, noticeOf(env), `"skills.urls" in your OpenCode config`)
	assert.Equal(t, []any{"~/mine", "/ours"}, readConfig(t, dir)["skills"])
	put(t, filepath.Join(owner, "opencode.json"), `{"skills": 3}`)
	_, env = prepare(t, in)
	assert.Contains(t, noticeOf(env), `"skills" in your OpenCode config`)
	assert.Equal(t, []any{"/ours"}, readConfig(t, dir)["skills"])
}

// A config that cannot be used never stops the session and never shows its
// content: one line names the file and the place.
func TestOpenCodeSessionConfigUnusableOwnerConfig(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"syntax":   {"{\n  \"key\": \"" + secret + "\",\n  \"é\": oops " + secret + "\n}", "~/.config/opencode/opencode.json is not valid JSON at line 3, column 8,"},
		"cut":      {"{\"key\": \"" + secret, "is not valid JSON at line 1,"},
		"comment":  {"{} /* " + secret, "is not valid JSON at line 1, column 4,"},
		"list":     {"\n[\"" + secret + "\"]", "is not valid JSON at line 2, column 1,"},
		"shape":    {`{"plugins": "` + secret + `"}`, `"plugins" in your OpenCode config is not in the form`},
		"mcpshape": {`{"mcp": {"servers": ["` + secret + `"]}}`, `"mcp.servers" in your OpenCode config is not in the form`},
	} {
		t.Run(name, func(t *testing.T) {
			owner, in := prepareHome(t)
			put(t, filepath.Join(owner, "opencode.json"), tc.body)
			before := snapshot(t, owner)
			dir, env := prepare(t, in)
			require.Len(t, env, 2)
			assert.True(t, strings.HasPrefix(env[1], "WATCHTOWER_LAUNCH_NOTICE="))
			assert.Contains(t, env[1], tc.want)
			assert.NotContains(t, env[1], secret)
			assert.NotContains(t, env[1], "\n")
			assert.Equal(t, []any{"./plugins/watchtower"}, readConfig(t, dir)["plugins"])
			assert.Contains(t, readConfig(t, dir)["mcp"].(map[string]any)["servers"], "watchtower-workbench")
			assert.Equal(t, before, snapshot(t, owner), "never fixed")
		})
	}
	t.Run("not a file", func(t *testing.T) {
		owner, in := prepareHome(t)
		require.NoError(t, os.MkdirAll(filepath.Join(owner, "opencode.json"), 0o755))
		put(t, filepath.Join(owner, "opencode.jsonc"), `{"model": "m"}`)
		dir, env := prepare(t, in)
		assert.Contains(t, env[1], "could not be read (it is not a file)")
		assert.Equal(t, "m", readConfig(t, dir)["model"], "the other file is still used")
		assert.NoFileExists(t, filepath.Join(dir, "opencode.jsonc"))
	})
	t.Run("too large", func(t *testing.T) {
		owner, in := prepareHome(t)
		put(t, filepath.Join(owner, "opencode.json"), strings.Repeat(" ", maxOwnerConfig+1))
		_, env := prepare(t, in)
		assert.Contains(t, env[1], "it is too large")
	})
	t.Run("empty", func(t *testing.T) {
		owner, in := prepareHome(t)
		put(t, filepath.Join(owner, "opencode.json"), "// nothing yet\n")
		_, env := prepare(t, in)
		assert.Len(t, env, 1)
	})
}

func TestOpenCodeSessionConfigSymlinksOwnerDirs(t *testing.T) {
	owner, in := prepareHome(t)
	put(t, filepath.Join(owner, "AGENTS.md"), "mine")
	put(t, filepath.Join(owner, "skills", "s", "SKILL.md"), "skill")
	put(t, filepath.Join(owner, "events.jsonl"), "owner's")
	put(t, filepath.Join(owner, "plugins", "mine.ts"), "mine")
	put(t, filepath.Join(owner, "plugins", "watchtower", "index.ts"), "the owner's own plugin")
	before := snapshot(t, owner)
	dir, _ := prepare(t, in)
	link := func(rel string) string {
		l, err := os.Readlink(filepath.Join(dir, rel))
		require.NoError(t, err)
		return l
	}
	assert.Equal(t, filepath.Join(owner, "AGENTS.md"), link("AGENTS.md"))
	assert.Equal(t, filepath.Join(owner, "skills"), link("skills"))
	assert.Equal(t, filepath.Join(owner, "plugins", "mine.ts"), link("plugins/mine.ts"))
	assert.NoFileExists(t, filepath.Join(dir, "events.jsonl"))
	info, err := os.Lstat(filepath.Join(dir, "plugins", "watchtower"))
	require.NoError(t, err)
	assert.True(t, info.IsDir(), "ours, not a link to the owner's")
	assert.Equal(t, before, snapshot(t, owner))

	// Ours of an entry the owner removed go; what we did not make stays.
	require.NoError(t, os.Remove(filepath.Join(owner, "AGENTS.md")))
	require.NoError(t, os.Remove(filepath.Join(owner, "plugins", "mine.ts")))
	put(t, filepath.Join(dir, "note.txt"), "opencode wrote it")
	require.NoError(t, os.Symlink("elsewhere", filepath.Join(dir, "other")))
	put(t, filepath.Join(owner, "note.txt"), "the owner's")
	prepare(t, in)
	for _, gone := range []string{"AGENTS.md", "plugins/mine.ts"} {
		_, err := os.Lstat(filepath.Join(dir, gone))
		assert.ErrorIs(t, err, fs.ErrNotExist, gone)
	}
	assert.Equal(t, "elsewhere", link("other"))
	b, err := os.ReadFile(filepath.Join(dir, "note.txt"))
	require.NoError(t, err)
	assert.Equal(t, "opencode wrote it", string(b))
	assert.Equal(t, filepath.Join(owner, "skills"), link("skills"))

	// The whole folder gone: no links are left, the session still starts.
	require.NoError(t, os.RemoveAll(owner))
	prepare(t, in)
	_, err = os.Lstat(filepath.Join(dir, "skills"))
	assert.ErrorIs(t, err, fs.ErrNotExist)
}

// Links that lead into the owner's folder where our own folders and files
// go: the link goes, nothing is written through it.
func TestOpenCodeSessionConfigNeverWritesThroughALink(t *testing.T) {
	owner, in := prepareHome(t)
	put(t, filepath.Join(owner, "opencode.json"), `{"model":"m"}`)
	put(t, filepath.Join(owner, "plugins", "watchtower", "index.ts"), "the owner's")
	before := snapshot(t, owner)
	row := filepath.Join(in.Workspace, "sessions", "12")
	dir := filepath.Join(row, "opencode")
	for name, plant := range map[string]func(){
		"dir": func() { require.NoError(t, os.MkdirAll(row, 0o700)); require.NoError(t, os.Symlink(owner, dir)) },
		"plugins": func() {
			require.NoError(t, os.MkdirAll(dir, 0o700))
			require.NoError(t, os.Symlink(filepath.Join(owner, "plugins"), filepath.Join(dir, "plugins")))
		},
		"plugin": func() {
			require.NoError(t, os.MkdirAll(filepath.Join(dir, "plugins"), 0o700))
			require.NoError(t, os.Symlink(filepath.Join(owner, "plugins", "watchtower"), filepath.Join(dir, "plugins", "watchtower")))
		},
		"files": func() {
			require.NoError(t, os.MkdirAll(filepath.Join(dir, "plugins", "watchtower"), 0o700))
			require.NoError(t, os.Symlink(filepath.Join(owner, "opencode.json"), filepath.Join(dir, "opencode.json")))
			require.NoError(t, os.Symlink(filepath.Join(owner, "plugins", "watchtower", "index.ts"), filepath.Join(dir, "plugins", "watchtower", "index.ts")))
		},
	} {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, os.RemoveAll(filepath.Join(in.Workspace, "sessions")))
			plant()
			prepare(t, in)
			assert.Equal(t, before, snapshot(t, owner))
			for _, f := range []string{"opencode.json", "plugins/watchtower/index.ts"} {
				info, err := os.Lstat(filepath.Join(dir, f))
				require.NoError(t, err)
				assert.True(t, info.Mode().IsRegular(), f)
			}
		})
	}
}

// A link someone else put into the session's folder stays, also when its
// target has the link's name; ours to a folder the owner moved away from goes.
func TestOpenCodeRemovesOnlyItsOwnLinks(t *testing.T) {
	owner, in := prepareHome(t)
	put(t, filepath.Join(owner, "AGENTS.md"), "a")
	put(t, filepath.Join(owner, "plugins", "mine.ts"), "a")
	dir, _ := prepare(t, in)
	foreign := filepath.Join(t.TempDir(), "notes.md")
	require.NoError(t, os.Symlink(foreign, filepath.Join(dir, "notes.md")))
	require.NoError(t, os.Symlink(foreign, filepath.Join(dir, "plugins", "notes.md")))

	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	put(t, filepath.Join(xdg, "opencode", "AGENTS.md"), "b")
	prepare(t, in)
	for name, want := range map[string]string{
		"notes.md": foreign, "plugins/notes.md": foreign, "AGENTS.md": filepath.Join(xdg, "opencode", "AGENTS.md"),
	} {
		got, err := os.Readlink(filepath.Join(dir, name))
		require.NoError(t, err, name)
		assert.Equal(t, want, got)
	}
	_, err := os.Lstat(filepath.Join(dir, "plugins", "mine.ts"))
	assert.ErrorIs(t, err, fs.ErrNotExist)
}

// A link in the lock's place is never opened through.
func TestOpenCodePrepareLockIsNoLink(t *testing.T) {
	_, in := prepareHome(t)
	row := filepath.Join(in.Workspace, "sessions", "12")
	require.NoError(t, os.MkdirAll(row, 0o700))
	elsewhere := filepath.Join(t.TempDir(), "made")
	require.NoError(t, os.Symlink(elsewhere, filepath.Join(row, "prepare.lock")))
	prepare(t, in)
	assert.NoFileExists(t, elsewhere)
}

func TestOpenCodePluginInstalled(t *testing.T) {
	_, in := prepareHome(t)
	dir, _ := prepare(t, in)
	index := filepath.Join(dir, "plugins", "watchtower", "index.ts")
	want, err := renderPlugin(pluginParams{Binary: in.HookBinary, Dir: dir})
	require.NoError(t, err)
	got, err := os.ReadFile(index)
	require.NoError(t, err)
	assert.Equal(t, string(want), string(got))

	// The next launch replaces what an older build, or a hand, left there.
	require.NoError(t, os.WriteFile(index, []byte("old"), 0o600))
	in.HookBinary = "/new/watchtower"
	prepare(t, in)
	got, err = os.ReadFile(index)
	require.NoError(t, err)
	assert.Contains(t, string(got), "/new/watchtower")
}

// The config is written last and both files are replaced whole: a launch that
// dies at any step leaves the folder as it was or with no config that names
// a missing plugin, and the next one repairs it.
func TestOpenCodeSessionConfigAtomic(t *testing.T) {
	for _, failing := range []string{"index.ts", "opencode.json"} {
		t.Run(failing, func(t *testing.T) {
			owner, in := prepareHome(t)
			put(t, filepath.Join(owner, "opencode.json"), `{"key": "`+secret+`"}`)
			put(t, filepath.Join(owner, "AGENTS.md"), "a")
			before := snapshot(t, owner)
			dir := filepath.Join(in.Workspace, "sessions", "12", "opencode")
			fail := func() {
				failWrites(t, failing, func(path string) { // the host killed in mid-write
					require.NoError(t, os.WriteFile(path+".tmp-1", []byte(secret), 0o600))
				})
				env, err := module{}.PrepareSession(t.Context(), in)
				require.ErrorContains(t, err, "no space left on device")
				assert.Nil(t, env)
				assert.NotContains(t, err.Error(), secret)
				assert.NotContains(t, err.Error(), dir)
				writeFile = fsutil.WriteFileAtomic
			}
			fail()
			assert.NoFileExists(t, filepath.Join(dir, "opencode.json"))
			prepare(t, in)
			assert.Equal(t, secret, readConfig(t, dir)["key"])
			good := snapshot(t, dir)
			for p := range good {
				assert.NotContains(t, p, ".tmp-", "an unfinished copy of the keys")
			}
			put(t, filepath.Join(owner, "opencode.json"), `{"key": "`+secret+`"}`)
			fail()
			cfg := filepath.Join(dir, "opencode.json")
			assert.Equal(t, good[cfg], snapshot(t, dir)[cfg], "the config of the last good launch stands")
			prepare(t, in)
			assert.Equal(t, good, snapshot(t, dir))
			assert.Equal(t, before, snapshot(t, owner))
		})
	}
	t.Run("two files", func(t *testing.T) {
		owner, in := prepareHome(t)
		put(t, filepath.Join(owner, "opencode.json"), `{"key": "`+secret+`"}`)
		put(t, filepath.Join(owner, "opencode.jsonc"), `{"other": "`+secret+`"}`)
		dir := filepath.Join(in.Workspace, "sessions", "12", "opencode")
		failWrites(t, "opencode.jsonc", func(path string) {
			require.NoError(t, os.WriteFile(path+".tmp-1", []byte(secret), 0o600))
		})
		_, err := module{}.PrepareSession(t.Context(), in)
		require.ErrorContains(t, err, "no space left on device")
		writeFile = fsutil.WriteFileAtomic
		prepare(t, in)
		for p, body := range snapshot(t, dir) {
			assert.NotContains(t, p, ".tmp-")
			if strings.Contains(body, secret) {
				assert.True(t, strings.HasPrefix(body, "-rw------- "), p)
			}
		}
		assert.Equal(t, secret, readJSON(t, filepath.Join(dir, "opencode.jsonc"))["other"])
	})
	t.Run("something in the way", func(t *testing.T) {
		_, in := prepareHome(t)
		put(t, filepath.Join(in.Workspace, "sessions", "12", "opencode"), "a file")
		_, err := module{}.PrepareSession(t.Context(), in)
		require.ErrorContains(t, err, "something else is in its place")
		assert.NotContains(t, err.Error(), in.Workspace)
	})
}

func TestOpenCodeSessionConfigModes(t *testing.T) {
	owner, in := prepareHome(t)
	put(t, filepath.Join(owner, "opencode.json"), `{"key": "`+secret+`"}`)
	dir := filepath.Join(in.Workspace, "sessions", "12", "opencode")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "plugins"), 0o755))
	put(t, filepath.Join(dir, "opencode.json"), "{}") // 0644
	prepare(t, in)
	for p, mode := range map[string]os.FileMode{
		filepath.Dir(filepath.Dir(dir)): 0o700, filepath.Dir(dir): 0o700, dir: 0o700,
		filepath.Join(dir, "plugins"): 0o700, filepath.Join(dir, "plugins", "watchtower"): 0o700,
		filepath.Join(dir, "opencode.json"): 0o600, filepath.Join(dir, "plugins", "watchtower", "index.ts"): 0o600,
	} {
		info, err := os.Stat(p)
		require.NoError(t, err)
		assert.Equal(t, mode, info.Mode().Perm(), p)
	}
}

func TestOpenCodePrepareKeepsEventLog(t *testing.T) {
	_, in := prepareHome(t)
	dir, _ := prepare(t, in)
	for _, f := range []string{"events.jsonl", "plugin.log"} {
		put(t, filepath.Join(dir, f), "line\n")
	}
	prepare(t, in)
	for _, f := range []string{"events.jsonl", "plugin.log"} {
		b, err := os.ReadFile(filepath.Join(dir, f))
		require.NoError(t, err)
		assert.Equal(t, "line\n", string(b))
	}
}

func TestOpenCodeTwoSessionsSameFolder(t *testing.T) {
	_, in := prepareHome(t)
	a, _ := prepare(t, in)
	first := snapshot(t, a)
	other := in
	other.Row, other.SessionID = 13, "ses_"+strings.Repeat("Z", 26)
	env, err := module{}.PrepareSession(t.Context(), other)
	require.NoError(t, err)
	assert.Equal(t, exportsFor(filepath.Join(in.Workspace, "sessions", "13", "opencode"), other), env[0])
	assert.Equal(t, first, snapshot(t, a), "a second session of the folder leaves the first's files alone")
}

// Two launchers of one row at once: both succeed with the same environment
// and the folder is whole.
func TestOpenCodePrepareConcurrent(t *testing.T) {
	owner, in := prepareHome(t)
	put(t, filepath.Join(owner, "opencode.json"), `{"key": "`+secret+`"}`)
	put(t, filepath.Join(owner, "plugins", "mine.ts"), "x")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			env, err := module{}.PrepareSession(context.Background(), in)
			assert.NoError(t, err)
			assert.Len(t, env, 1)
		})
	}
	wg.Wait()
	dir := filepath.Join(in.Workspace, "sessions", "12", "opencode")
	got := snapshot(t, dir)
	assert.Len(t, got, 6, "%v", got)
	prepare(t, in)
	assert.Equal(t, got, snapshot(t, dir))
}

// A launch whose caller gave up while another holds the row's lock writes
// nothing.
func TestOpenCodePrepareWaitsForTheOther(t *testing.T) {
	_, in := prepareHome(t)
	dir, _ := prepare(t, in)
	unlock, err := fsutil.LockFile(t.Context(), filepath.Join(filepath.Dir(dir), "prepare.lock"))
	require.NoError(t, err)
	defer unlock()
	before := snapshot(t, dir)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	in.HookBinary = "/other"
	_, err = module{}.PrepareSession(ctx, in)
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, before, snapshot(t, dir))
}

func TestOpenCodePrepareRefusesBadInput(t *testing.T) {
	_, good := prepareHome(t)
	for name, change := range map[string]func(*harness.PrepareInput){
		"row":       func(in *harness.PrepareInput) { in.Row = 0 },
		"workspace": func(in *harness.PrepareInput) { in.Workspace = "." },
		"database":  func(in *harness.PrepareInput) { in.DBPath = "acme.db" },
		"id":        func(in *harness.PrepareInput) { in.SessionID = "7d3c1e8a-0000-4000-8000-000000000001" },
	} {
		in := good
		change(&in)
		_, err := module{}.PrepareSession(t.Context(), in)
		assert.Error(t, err, name)
	}
	assert.NoDirExists(t, filepath.Join(good.Workspace, "sessions"))
}

func TestOwnerConfigDir(t *testing.T) {
	t.Setenv("HOME", "/h")
	t.Setenv("OPENCODE_CONFIG_DIR", "")
	t.Setenv("XDG_CONFIG_HOME", "/x")
	assert.Equal(t, "/x/opencode", ownerConfigDir(nil))
	t.Setenv("XDG_CONFIG_HOME", "rel")
	assert.Equal(t, "/h/.config/opencode", ownerConfigDir(nil))

	// The owner's own OPENCODE_CONFIG_DIR is the folder OpenCode reads.
	t.Setenv("OPENCODE_CONFIG_DIR", "/mine/oc/")
	assert.Equal(t, "/mine/oc", ownerConfigDir(nil))
	t.Setenv("OPENCODE_CONFIG_DIR", "rel/oc")
	assert.Equal(t, "/h/.config/opencode", ownerConfigDir(nil), "a relative one is not a folder")

	// A Watchtower session's own folder (a process started inside a session
	// inherits it) is never the source, named directly or through a link.
	ws := t.TempDir()
	session := filepath.Join(ws, "sessions", "4", "opencode")
	require.NoError(t, os.MkdirAll(session, 0o700))
	t.Setenv("OPENCODE_CONFIG_DIR", session)
	assert.Equal(t, "/h/.config/opencode", ownerConfigDir(nil))
	link := filepath.Join(t.TempDir(), "oc")
	require.NoError(t, os.Symlink(session, link))
	t.Setenv("OPENCODE_CONFIG_DIR", link)
	assert.Equal(t, "/h/.config/opencode", ownerConfigDir(nil))

	// A login profile's values win over the process's: they are what the
	// session's shell would have; an unread profile leaves the process's.
	t.Setenv("OPENCODE_CONFIG_DIR", "/mine/oc")
	assert.Equal(t, "/profile/oc", ownerConfigDir(func() map[string]string {
		return map[string]string{"OPENCODE_CONFIG_DIR": "/profile/oc"}
	}))
	assert.Equal(t, "/h/.config/opencode", ownerConfigDir(func() map[string]string { return map[string]string{"HOME": "/h"} }),
		"the profile's environment is the whole environment")
	assert.Equal(t, "/mine/oc", ownerConfigDir(func() map[string]string { return nil }))
	// The login shell's HOME, not the process's, is where the owner's folder is.
	assert.Equal(t, "/login-home/.config/opencode", ownerConfigDir(func() map[string]string {
		return map[string]string{"HOME": "/login-home"}
	}))
	assert.Equal(t, "/h/.config/opencode", ownerConfigDir(func() map[string]string {
		return map[string]string{"HOME": "relative"}
	}), "no usable login HOME: the process's")
}

// The owner's config folder named in a login profile only is the source of
// the copy, read through PrepareInput.LoginEnv.
func TestOpenCodeOwnerFolderFromTheLoginProfile(t *testing.T) {
	_, in := prepareHome(t)
	mine := t.TempDir()
	put(t, filepath.Join(mine, "opencode.json"), `{"model":"from-profile"}`)
	in.LoginEnv = func() map[string]string {
		return map[string]string{"HOME": os.Getenv("HOME"), "OPENCODE_CONFIG_DIR": mine}
	}
	dir, _ := prepare(t, in)
	assert.Equal(t, "from-profile", readConfig(t, dir)["model"])
}

// The workbench brief is a private file of the session's folder, named as the
// last entry of the config's "instructions": OpenCode reads those of every
// config file, in order, after AGENTS.md. The owner's entries and AGENTS.md
// stay as they are.
func TestOpenCodeBrief(t *testing.T) {
	path := func(in harness.PrepareInput) string {
		return filepath.Join(in.Workspace, "sessions", "12", "opencode", briefName)
	}
	read := func(t *testing.T, in harness.PrepareInput) string {
		t.Helper()
		info, err := os.Lstat(path(in))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode(), "a private regular file")
		b, err := os.ReadFile(path(in))
		require.NoError(t, err)
		return string(b)
	}
	t.Run("no owner config", func(t *testing.T) {
		_, in := prepareHome(t)
		in.Brief = "the board"
		dir, env := prepare(t, in)
		assert.Equal(t, "the board\n", read(t, in))
		assert.Equal(t, []any{path(in)}, readConfig(t, dir)["instructions"])
		assert.Empty(t, noticeOf(env))
	})
	t.Run("two owner files", func(t *testing.T) {
		owner, in := prepareHome(t)
		put(t, filepath.Join(owner, "opencode.json"), `{"instructions": ["a.md", "https://example.com/a.md"]}`)
		put(t, filepath.Join(owner, "opencode.jsonc"), `{"instructions": ["~/b.md"]}`)
		put(t, filepath.Join(owner, "AGENTS.md"), "mine")
		before := snapshot(t, owner)
		in.Brief = "the board"
		dir, env := prepare(t, in)
		assert.Equal(t, []any{"a.md", "https://example.com/a.md"}, readConfig(t, dir)["instructions"])
		assert.Equal(t, []any{"~/b.md", path(in)}, readJSON(t, filepath.Join(dir, "opencode.jsonc"))["instructions"])
		target, err := os.Readlink(filepath.Join(dir, "AGENTS.md"))
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(owner, "AGENTS.md"), target)
		assert.Equal(t, before, snapshot(t, owner))
		assert.Empty(t, noticeOf(env))
	})
	t.Run("only the first owner file has instructions", func(t *testing.T) {
		owner, in := prepareHome(t)
		put(t, filepath.Join(owner, "opencode.json"), `{"instructions": ["a.md"]}`)
		put(t, filepath.Join(owner, "opencode.jsonc"), `{}`)
		in.Brief = "the board"
		dir, _ := prepare(t, in)
		assert.Equal(t, []any{"a.md"}, readConfig(t, dir)["instructions"])
		assert.Equal(t, []any{path(in)}, readJSON(t, filepath.Join(dir, "opencode.jsonc"))["instructions"])
	})
	t.Run("instructions that are no list", func(t *testing.T) {
		owner, in := prepareHome(t)
		put(t, filepath.Join(owner, "opencode.json"), `{"instructions": "a.md"}`)
		in.Brief = "the board"
		dir, env := prepare(t, in)
		assert.Equal(t, []any{path(in)}, readConfig(t, dir)["instructions"])
		assert.Contains(t, noticeOf(env), `"instructions" in your OpenCode config`)
	})
	t.Run("each launch replaces it", func(t *testing.T) {
		_, in := prepareHome(t)
		for _, text := range []string{"the board", "is unavailable"} {
			in.Brief = text
			prepare(t, in)
			assert.Equal(t, text+"\n", read(t, in))
		}
	})
	// A caller that has no new brief (the row runs already) leaves the one
	// the running session reads, and the config still names it; with none
	// written yet there is nothing to name.
	t.Run("no new one keeps the last", func(t *testing.T) {
		_, in := prepareHome(t)
		dir, _ := prepare(t, in)
		assert.NoFileExists(t, path(in))
		assert.NotContains(t, readConfig(t, dir), "instructions")
		in.Brief = "the board"
		prepare(t, in)
		in.Brief = ""
		dir, _ = prepare(t, in)
		assert.Equal(t, "the board\n", read(t, in))
		assert.Equal(t, []any{path(in)}, readConfig(t, dir)["instructions"])
	})
	// Neither a link put in its place nor an owner's file of its name is
	// ever written through or read as the brief.
	t.Run("a link in its place", func(t *testing.T) {
		owner, in := prepareHome(t)
		mine := filepath.Join(owner, briefName)
		put(t, mine, "mine")
		require.NoError(t, os.MkdirAll(filepath.Dir(path(in)), 0o700))
		require.NoError(t, os.Symlink(mine, path(in)))
		in.Brief = "the board"
		prepare(t, in)
		assert.Equal(t, "the board\n", read(t, in))
		require.NoError(t, os.Remove(path(in)))
		require.NoError(t, os.Symlink(mine, path(in)))
		in.Brief = ""
		dir, _ := prepare(t, in)
		assert.NoFileExists(t, path(in))
		assert.NotContains(t, readConfig(t, dir), "instructions")
		b, err := os.ReadFile(mine)
		require.NoError(t, err)
		assert.Equal(t, "mine", string(b))
	})
	// The disk fills up while the brief is written: no launch, no config that
	// names a brief that is not there; the next launch repairs the folder.
	t.Run("the brief cannot be written", func(t *testing.T) {
		_, in := prepareHome(t)
		in.Brief = secret
		failWrites(t, briefName, func(path string) {
			require.NoError(t, os.WriteFile(path+".tmp-1", []byte(secret), 0o600))
		})
		env, err := module{}.PrepareSession(t.Context(), in)
		require.ErrorContains(t, err, "no space left on device")
		assert.Nil(t, env)
		assert.NotContains(t, err.Error(), secret)
		assert.NoFileExists(t, filepath.Join(filepath.Dir(path(in)), "opencode.json"))
		writeFile = fsutil.WriteFileAtomic
		dir, _ := prepare(t, in)
		assert.Equal(t, secret+"\n", read(t, in))
		for p := range snapshot(t, dir) {
			assert.NotContains(t, p, ".tmp-", "an unfinished copy of the brief")
		}
	})
	// A launcher that dies between the brief and the config: a first launch
	// leaves no config, a later one the config of the last good launch, which
	// names the same path.
	t.Run("the config cannot be written after it", func(t *testing.T) {
		_, in := prepareHome(t)
		in.Brief = "old"
		dir, _ := prepare(t, in)
		in.Brief = "new"
		failWrites(t, "opencode.json", nil)
		_, err := module{}.PrepareSession(t.Context(), in)
		require.Error(t, err)
		assert.Equal(t, "new\n", read(t, in))
		assert.Equal(t, []any{path(in)}, readConfig(t, dir)["instructions"])
		writeFile = fsutil.WriteFileAtomic
		prepare(t, in)
		assert.Equal(t, "new\n", read(t, in))
	})
	// Two launchers of one row: each writes its own brief under the lock, so
	// the last to write stands, whole.
	t.Run("the last launcher's brief stands", func(t *testing.T) {
		_, in := prepareHome(t)
		var mu sync.Mutex
		last := ""
		writeFile = func(path string, data []byte, perm os.FileMode) error {
			if filepath.Base(path) == briefName {
				mu.Lock()
				defer mu.Unlock()
				last = string(data)
			}
			return fsutil.WriteFileAtomic(path, data, perm)
		}
		t.Cleanup(func() { writeFile = fsutil.WriteFileAtomic })
		var wg sync.WaitGroup
		for i := range 8 {
			mine := in
			mine.Brief = "brief " + strconv.Itoa(i)
			wg.Go(func() {
				_, err := module{}.PrepareSession(context.Background(), mine)
				assert.NoError(t, err)
			})
		}
		wg.Wait()
		assert.Equal(t, last, read(t, in))
		assert.Regexp(t, `^brief \d\n$`, last)
	})
}
