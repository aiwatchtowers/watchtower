package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"watchtower/internal/fsutil"
	"watchtower/internal/harness"
)

const (
	configDirEnv = "OPENCODE_CONFIG_DIR"
	sessionIDEnv = "WATCHTOWER_SESSION_ID"
	// tempMark is in the name of every file fsutil.WriteFileAtomic writes
	// before its rename.
	tempMark = ".tmp-"
	// lockWait bounds the wait for another launcher preparing the same
	// session: its work is a few small files.
	lockWait = 30 * time.Second
)

// writeFile is the write of every file of the session folder (0600 from its
// creation, temp + rename); a seam for the tests of a write that fails.
var writeFile = fsutil.WriteFileAtomic

// PrepareSession writes the session's OpenCode config folder,
// <workspace>/sessions/<row>/opencode (spec P9): links to the owner's global
// config entries, the plugin, then opencode.json last, so a config never
// names a plugin that is not there. Two launchers of one row take turns
// (prepare.lock) and write the same content; one that died half-way is
// repaired by the next. The plugin's events.jsonl and plugin.log are never
// touched, nor is anything in the owner's folder.
func (module) PrepareSession(ctx context.Context, s harness.PrepareInput) ([]string, error) {
	if !filepath.IsAbs(s.Workspace) || s.Row <= 0 {
		return nil, errors.New("opencode session: no workspace or session row")
	}
	if !sessionIDFormat.Valid(s.SessionID) {
		return nil, errors.New("opencode session: the session id is not an OpenCode one")
	}
	dir := s.Workspace
	for _, name := range []string{"sessions", strconv.FormatInt(s.Row, 10)} {
		dir = filepath.Join(dir, name)
		if err := ensureDir(dir); err != nil {
			return nil, err
		}
	}
	lockCtx, cancel := context.WithTimeout(ctx, lockWait)
	defer cancel()
	unlock, err := fsutil.LockFile(lockCtx, filepath.Join(dir, "prepare.lock"))
	if err != nil {
		return nil, fmt.Errorf("opencode session: waiting for another launch of it: %w", errClean(err))
	}
	defer unlock()
	dir = filepath.Join(dir, bareName)
	notices, err := writeSessionFiles(dir, ownerConfigDir(), s)
	if err != nil {
		return nil, fmt.Errorf("opencode session: %w", err)
	}
	env := []string{configDirEnv + "=" + dir, sessionIDEnv + "=" + s.SessionID}
	if len(notices) > 0 {
		env = append(env, harness.LaunchNoticeEnv+"="+strings.Join(notices, " "))
	}
	return env, nil
}

// writeSessionFiles writes dir's content, under the session's lock.
func writeSessionFiles(dir, owner string, s harness.PrepareInput) (notices []string, err error) {
	plugins := filepath.Join(dir, pluginsDir)
	own := filepath.Join(plugins, pluginName)
	plugin, err := renderPlugin(pluginParams{Binary: s.HookBinary, SessionID: s.SessionID, Dir: dir})
	if err != nil {
		return nil, errors.New("the plugin could not be made: no watchtower binary or a path that is not text")
	}
	for _, d := range []string{dir, plugins, own} {
		if err := ensureDir(d); err != nil {
			return nil, err
		}
		if err := removeTemps(d); err != nil {
			return nil, err
		}
	}
	unread, err := linkOwnerEntries(owner, dir, ownNames)
	if err != nil {
		return nil, err
	}
	if !unread {
		ownerPlugins := ""
		if owner != "" {
			ownerPlugins = filepath.Join(owner, pluginsDir)
			// A plugins entry that is no folder has no plugins.
			if info, serr := os.Stat(ownerPlugins); serr == nil && !info.IsDir() {
				ownerPlugins = ""
			}
		}
		unread, err = linkOwnerEntries(ownerPlugins, plugins, []string{pluginName})
		if err != nil {
			return nil, err
		}
	}
	if unread {
		notices = append(notices, "Your OpenCode config folder "+displayPath(owner)+" could not be read in full, so this session may miss settings from it.")
	}
	if err := writeFile(filepath.Join(own, "index.ts"), plugin, 0o600); err != nil {
		return nil, fmt.Errorf("installing the plugin: %w", errClean(err))
	}
	cfg, more := ownerConfig(owner)
	notices = append(notices, more...)
	data, more, err := sessionConfig(cfg, s)
	if err != nil {
		return nil, err
	}
	notices = append(notices, more...)
	if err := writeFile(filepath.Join(dir, configName), data, 0o600); err != nil {
		return nil, fmt.Errorf("writing the config: %w", errClean(err))
	}
	return notices, nil
}

// ensureDir makes dir a private folder of the owner's own: created 0700, or
// already there and tightened to it. A link in its place is removed, never
// followed (only the link goes); anything else is refused.
func ensureDir(dir string) error {
	fail := func(err error) error {
		return fmt.Errorf("the session folder %s: %w", filepath.Base(dir), errClean(err))
	}
	info, err := os.Lstat(dir)
	if err == nil && info.Mode()&fs.ModeSymlink != 0 {
		if err := os.Remove(dir); err != nil {
			return fail(err)
		}
		err = fs.ErrNotExist
	}
	if errors.Is(err, fs.ErrNotExist) {
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return fail(err)
		}
		info, err = os.Lstat(dir)
	}
	if err != nil {
		return fail(err)
	}
	if !info.IsDir() {
		return fail(errors.New("something else is in its place"))
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fail(errors.New("it belongs to another user"))
	}
	if info.Mode().Perm() != 0o700 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return fail(err)
		}
	}
	return nil
}

// removeTemps drops the temp files a launcher that died left in dir; one of
// opencode.json holds what the config does.
func removeTemps(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("reading the session folder: %w", errClean(err))
	}
	for _, e := range entries {
		if e.Type().IsRegular() && (strings.HasPrefix(e.Name(), configName+tempMark) || strings.HasPrefix(e.Name(), "index.ts"+tempMark)) {
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
				return fmt.Errorf("removing an unfinished file: %w", errClean(err))
			}
		}
	}
	return nil
}

// sessionConfig is the session's opencode.json: cfg (the owner's) with the
// workbench MCP server, the plugin, the skill folders and, when the owner
// set no permissions, a question before a command or a file change (P14:
// OpenCode's own default allows both). A key of the owner's in a shape
// OpenCode does not take is replaced where ours goes, and a line says so.
func sessionConfig(cfg object, s harness.PrepareInput) (data []byte, notices []string, err error) {
	bad := func(key string) {
		notices = append(notices, `"`+key+`" in your OpenCode config is not in the form OpenCode reads, so this session starts without it.`)
	}
	sub := func(o object, key, name string) object {
		raw, ok := o.get(key)
		if !ok {
			return nil
		}
		v, off := parseObject(raw)
		if off >= 0 {
			bad(name)
			return nil
		}
		return v
	}
	list := func(key string, add ...string) error {
		var items []json.RawMessage
		if raw, ok := cfg.get(key); ok {
			if json.Unmarshal(raw, &items) != nil {
				bad(key)
				items = nil
			}
		}
		for _, a := range add {
			v, err := json.Marshal(a)
			if err != nil {
				return err
			}
			kept := items[:0]
			for _, it := range items {
				if !bytes.Equal(it, v) {
					kept = append(kept, it)
				}
			}
			items = append(kept, v)
		}
		raw, err := json.Marshal(items)
		cfg = cfg.set(key, raw)
		return err
	}
	server, err := json.Marshal(map[string]any{"type": "local", "command": append([]string{s.HookBinary}, s.MCPArgs...)})
	if err != nil {
		return nil, nil, errors.New("the workbench server's entry could not be made")
	}
	mcp := sub(cfg, "mcp", "mcp")
	servers, err := sub(mcp, "servers", "mcp.servers").set(mcpName, server).MarshalJSON()
	if err != nil {
		return nil, nil, errConfig
	}
	rawMCP, err := mcp.set("servers", servers).MarshalJSON()
	if err != nil {
		return nil, nil, errConfig
	}
	cfg = cfg.set("mcp", rawMCP)
	if err := list("plugins", "./"+pluginsDir+"/"+pluginName); err != nil {
		return nil, nil, errConfig
	}
	if len(s.SkillDirs) > 0 {
		if err := list("skills", s.SkillDirs...); err != nil {
			return nil, nil, errConfig
		}
	}
	if _, ok := cfg.get("permissions"); !ok {
		cfg = cfg.set("permissions", json.RawMessage(defaultAsk))
	}
	raw, err := cfg.MarshalJSON()
	if err != nil {
		return nil, nil, errConfig
	}
	var out bytes.Buffer
	if json.Indent(&out, raw, "", "  ") != nil {
		return nil, nil, errConfig
	}
	out.WriteByte('\n')
	return out.Bytes(), notices, nil
}

// errConfig carries no cause: encoding/json quotes what it could not take.
var errConfig = errors.New("the session's config could not be made")

const defaultAsk = `[{"action":"shell","resource":"*","effect":"ask"},` +
	`{"action":"edit","resource":"*","effect":"ask"},{"action":"write","resource":"*","effect":"ask"}]`

var _ harness.SessionPreparer = module{}
