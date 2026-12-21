package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/fsutil"
	"watchtower/internal/harness"
)

const secret = "sk-very-secret-key"

// prepareHome points the owner's config folder at a temp one, never the real
// ~/.config/opencode, and returns it (not created) with a session's input.
func prepareHome(t *testing.T) (owner string, in harness.PrepareInput) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	return filepath.Join(home, ".config", "opencode"), harness.PrepareInput{
		Workspace: t.TempDir(), Row: 12, SessionID: testSession, Folder: "/work", HookBinary: "/bin/watchtower",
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
	require.Equal(t, []string{"OPENCODE_CONFIG_DIR=" + dir, "WATCHTOWER_SESSION_ID=" + in.SessionID}, env[:2])
	return dir, env
}

func readConfig(t *testing.T, dir string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "opencode.json"))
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
	assert.Len(t, env, 2, "no owner config is not worth a line")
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

func TestOpenCodeSessionConfigCarriesOwnerConfig(t *testing.T) {
	owner, in := prepareHome(t)
	in.SkillDirs = []string{"/skills"}
	put(t, filepath.Join(owner, "opencode.json"), `{"model": "a/one", "theme": "x", "provider": {"p": {"a": 1, "b": 2}}}`)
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
	assert.Len(t, env, 2)
	data, err := os.ReadFile(filepath.Join(dir, "opencode.json"))
	require.NoError(t, err)
	assert.Contains(t, string(data), "12345678901234567890", "a value is carried as it was written")
	c := readConfig(t, dir)
	assert.Equal(t, "a/two", c["model"])
	assert.Equal(t, "x", c["theme"])
	p := c["provider"].(map[string]any)["p"].(map[string]any)
	assert.Equal(t, []any{1.0, 3.0, "{env:SOME_KEY}", "https://example.com//x"}, []any{p["a"], p["b"], p["key"], p["url"]})
	mcp := c["mcp"].(map[string]any)
	assert.Equal(t, 5.0, mcp["timeout"])
	servers := mcp["servers"].(map[string]any)
	assert.Contains(t, servers, "mine")
	assert.Equal(t, "local", servers["watchtower-workbench"].(map[string]any)["type"])
	assert.Equal(t, []any{"./plugins/mine", "./plugins/watchtower"}, c["plugins"])
	assert.Equal(t, []any{"{file:./s}", "/skills"}, c["skills"])
	assert.Equal(t, "z*", c["permissions"].([]any)[0].(map[string]any)["resource"], "rule order is the owner's")
	assert.NoFileExists(t, filepath.Join(dir, "opencode.jsonc"), "a second config file would win over ours")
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
			require.Len(t, env, 3)
			assert.True(t, strings.HasPrefix(env[2], "WATCHTOWER_LAUNCH_NOTICE="))
			assert.Contains(t, env[2], tc.want)
			assert.NotContains(t, env[2], secret)
			assert.NotContains(t, env[2], "\n")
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
		assert.Contains(t, env[2], "could not be read (it is not a file)")
		assert.Equal(t, "m", readConfig(t, dir)["model"], "the other file is still used")
	})
	t.Run("too large", func(t *testing.T) {
		owner, in := prepareHome(t)
		put(t, filepath.Join(owner, "opencode.json"), strings.Repeat(" ", maxOwnerConfig+1))
		_, env := prepare(t, in)
		assert.Contains(t, env[2], "it is too large")
	})
	t.Run("empty", func(t *testing.T) {
		owner, in := prepareHome(t)
		put(t, filepath.Join(owner, "opencode.json"), "// nothing yet\n")
		_, env := prepare(t, in)
		assert.Len(t, env, 2)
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

func TestOpenCodePluginInstalled(t *testing.T) {
	_, in := prepareHome(t)
	dir, _ := prepare(t, in)
	index := filepath.Join(dir, "plugins", "watchtower", "index.ts")
	want, err := renderPlugin(pluginParams{Binary: in.HookBinary, SessionID: in.SessionID, Dir: dir})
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
	assert.Equal(t, "OPENCODE_CONFIG_DIR="+filepath.Join(in.Workspace, "sessions", "13", "opencode"), env[0])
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
			assert.Len(t, env, 2)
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
	t.Setenv("XDG_CONFIG_HOME", "/x")
	assert.Equal(t, "/x/opencode", ownerConfigDir())
	t.Setenv("XDG_CONFIG_HOME", "rel")
	assert.Equal(t, "/h/.config/opencode", ownerConfigDir())
}
