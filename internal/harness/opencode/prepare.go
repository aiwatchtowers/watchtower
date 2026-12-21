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
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"watchtower/internal/fsutil"
	"watchtower/internal/harness"
	"watchtower/internal/sessionagent"
)

const (
	configDirEnv = "OPENCODE_CONFIG_DIR"
	lockName     = "prepare.lock"
	linkedName   = "linked.json"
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
// config entries, the plugin, then the config files, so a config never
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
	lock := filepath.Join(dir, lockName)
	if info, lerr := os.Lstat(lock); lerr == nil && info.Mode()&fs.ModeSymlink != 0 {
		_ = os.Remove(lock) // never ours
	}
	unlock, err := lockNoFollow(lockCtx, lock)
	if err != nil {
		return nil, err
	}
	defer unlock()
	dir = filepath.Join(dir, bareName)
	notices, err := writeSessionFiles(dir, ownerConfigDir(s.LoginEnv), s)
	if err != nil {
		return nil, fmt.Errorf("opencode session: %w", err)
	}
	// Exported by the start command after the login profile, which may set
	// either name itself.
	env := []string{harness.LaunchExportsEnv + "=export " + configDirEnv + "=" + sessionagent.ShellQuote(dir) +
		" " + sessionIDEnv + "=" + sessionagent.ShellQuote(s.SessionID)}
	if len(notices) > 0 {
		env = append(env, harness.LaunchNoticeEnv+"="+strings.Join(notices, " "))
	}
	return env, nil
}

// lockPoll is how often lockNoFollow tries the lock another launch holds.
const lockPoll = 25 * time.Millisecond

// lockNoFollow takes the exclusive flock on the file it opens at path
// without following a link: the descriptor checked is the one locked, so a
// link put there after the check is never what the lock is taken on. It
// waits for another holder until ctx ends.
func lockNoFollow(ctx context.Context, path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("opencode session: the launch lock: %w", errClean(err))
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				_ = f.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			_ = f.Close()
			return nil, fmt.Errorf("opencode session: the launch lock: %w", errClean(err))
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, fmt.Errorf("opencode session: waiting for another launch of it: %w", ctx.Err())
		case <-time.After(lockPoll):
		}
	}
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
	made, err := linkedFolders(filepath.Join(filepath.Dir(dir), linkedName), owner)
	if err != nil {
		return nil, err
	}
	unread, err := linkOwnerEntries(owner, dir, ownNames, made)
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
		for i := range made {
			made[i] = filepath.Join(made[i], pluginsDir)
		}
		unread, err = linkOwnerEntries(ownerPlugins, plugins, []string{pluginName}, made)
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
	docs, more := ownerConfig(owner)
	notices = append(notices, more...)
	docs, more = sessionConfig(docs, s)
	notices = append(notices, more...)
	// The first file goes last: OpenCode is started only when all are there.
	for _, d := range slices.Backward(docs) {
		var out bytes.Buffer
		if json.Indent(&out, d.cfg.raw(), "", "  ") != nil {
			// No cause: encoding/json quotes what it could not take.
			return nil, errors.New("the session's config could not be made")
		}
		out.WriteByte('\n')
		if err := writeFile(filepath.Join(dir, d.name), out.Bytes(), 0o600); err != nil {
			return nil, fmt.Errorf("writing the config: %w", errClean(err))
		}
	}
	if len(docs) == 1 { // the owner's second file is gone
		if err := os.Remove(filepath.Join(dir, ownerConfigFiles[1])); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("removing an old config: %w", errClean(err))
		}
	}
	return notices, nil
}

// linkedFolders is every owner folder this session was ever linked to, with
// owner added to the record at path before any link to it is made: a link to
// one of them is ours, any other is not. A record that cannot be read
// counts as none: at worst an old link stays.
func linkedFolders(path, owner string) ([]string, error) {
	var folders []string
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &folders)
	}
	if owner == "" || slices.Contains(folders, owner) {
		return folders, nil
	}
	folders = append(folders, owner)
	data, err := json.Marshal(folders)
	if err == nil {
		err = writeFile(path, data, 0o600)
	}
	if err != nil {
		return nil, fmt.Errorf("recording the config folder: %w", errClean(err))
	}
	return folders, nil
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

// removeTemps drops the temp files a launcher that died left in dir; one of a
// config file holds what the config does.
func removeTemps(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("reading the session folder: %w", errClean(err))
	}
	for _, e := range entries {
		if e.Type().IsRegular() && (strings.HasPrefix(e.Name(), configName+tempMark) ||
			strings.HasPrefix(e.Name(), configName+"c"+tempMark) || strings.HasPrefix(e.Name(), "index.ts"+tempMark)) {
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
				return fmt.Errorf("removing an unfinished file: %w", errClean(err))
			}
		}
	}
	return nil
}

// sessionConfig is the session's config files: docs (the owner's) with the
// workbench MCP server, the plugin and the skill folders in the last one,
// which wins, and defaultAsk where addDefaultAsk puts it. A key of the
// owner's in a shape OpenCode does not take is replaced where ours goes, and
// a line says so.
func sessionConfig(docs []document, s harness.PrepareInput) ([]document, []string) {
	switch len(docs) {
	case 0:
		docs = []document{{name: configName}}
	case 1:
		docs[0].name = configName
	}
	var notices []string
	bad := func(key string) {
		notices = append(notices, `"`+key+`" in your OpenCode config is not in the form OpenCode reads, so this session starts without it.`)
	}
	ours := quoteJSON("./" + pluginsDir + "/" + pluginName)
	for i, d := range docs {
		// An entry of that path means the owner's own plugin, which the
		// session's folder has no link to.
		raw, there := d.cfg.get("plugins")
		plugins, ok := parseList(raw)
		plugins = slices.DeleteFunc(plugins, func(p json.RawMessage) bool { return bytes.Equal(p, ours) })
		if i == len(docs)-1 {
			if there && !ok {
				bad("plugins")
			}
			docs[i].cfg = d.cfg.set("plugins", listJSON(append(plugins, ours)))
		} else if ok {
			docs[i].cfg = d.cfg.set("plugins", listJSON(plugins))
		}
	}
	last := &docs[len(docs)-1].cfg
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
	command := []json.RawMessage{quoteJSON(s.HookBinary)}
	for _, a := range s.MCPArgs {
		command = append(command, quoteJSON(a))
	}
	server := object{{"type", quoteJSON("local")}, {"command", listJSON(command)}}
	mcp := sub(*last, "mcp", "mcp")
	servers := sub(mcp, "servers", "mcp.servers").set(mcpName, server.raw())
	*last = last.set("mcp", mcp.set("servers", servers.raw()).raw())
	if len(s.SkillDirs) > 0 {
		var skills []json.RawMessage
		if raw, there := last.get("skills"); there {
			var unusable []string
			skills, unusable = ownerSkills(raw)
			for _, key := range unusable {
				bad(key)
			}
		}
		for _, dir := range s.SkillDirs {
			skills = append(skills, quoteJSON(dir))
		}
		*last = last.set("skills", listJSON(skills))
	}
	return docs, append(notices, addDefaultAsk(docs)...)
}

// ownerSkills is the owner's "skills" as a list: OpenCode also takes the
// first version's {"paths": […], "urls": […]}. unusable names what is left
// out ("skills", or the one field of the object that is not a list).
func ownerSkills(raw json.RawMessage) (all []json.RawMessage, unusable []string) {
	if items, ok := parseList(raw); ok {
		return items, nil
	}
	o, off := parseObject(raw)
	if off >= 0 {
		return nil, []string{"skills"}
	}
	for _, key := range []string{"paths", "urls"} {
		if v, there := o.get(key); there {
			items, ok := parseList(v)
			if !ok {
				unusable = append(unusable, "skills."+key)
				continue
			}
			all = append(all, items...)
		}
	}
	return all, unusable
}

var _ harness.SessionPreparer = module{}
