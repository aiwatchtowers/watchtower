package opencode

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// The owner's global OpenCode config, carried into a session (spec P9):
// OPENCODE_CONFIG_DIR replaces ~/.config/opencode, so the session's folder
// links to everything in it and holds a copy of its config file with
// Watchtower's keys added. The owner's folder is only ever read.

const (
	configName = "opencode.json"
	pluginsDir = "plugins"
	pluginName = "watchtower"
	mcpName    = "watchtower-workbench"
	// maxOwnerConfig bounds the read of an owner's config file.
	maxOwnerConfig = 4 << 20
)

// ownerConfigFiles are the owner's config files, in the order OpenCode reads them.
var ownerConfigFiles = []string{configName, "opencode.jsonc"}

// ownNames are the session folder's own files: an owner's entry of such a
// name is never linked there. events.jsonl, plugin.log and
// guard-lost are the plugin's.
var ownNames = append([]string{pluginsDir, "events.jsonl", "plugin.log", guardLostName, briefName}, ownerConfigFiles...)

// ownName compares without case: the Mac's file system does.
func ownName(name string, own []string) bool {
	return slices.ContainsFunc(own, func(o string) bool { return strings.EqualFold(o, name) })
}

// ownerConfigDir is OpenCode's global config folder, as the session's shell
// would find it (loginEnv, see harness.PrepareInput.LoginEnv): an absolute
// OPENCODE_CONFIG_DIR that is no Watchtower session's folder, else
// $XDG_CONFIG_HOME/opencode when absolute, else ~/.config/opencode; "" when
// there is no home folder.
func ownerConfigDir(loginEnv func() map[string]string) string {
	get := os.Getenv
	if loginEnv != nil {
		if m := loginEnv(); m != nil {
			get = func(name string) string { return m[name] }
		}
	}
	if dir := movedConfigDir(get); dir != "" {
		return dir
	}
	home := get("HOME")
	if !filepath.IsAbs(home) {
		var err error
		if home, err = os.UserHomeDir(); err != nil {
			return ""
		}
	}
	return defaultConfigDir(home)
}

func defaultConfigDir(home string) string { return filepath.Join(home, ".config", bareName) }

// movedConfigDir is the config folder the environment names, "" for the
// default one.
func movedConfigDir(get func(string) string) string {
	if v := get(configDirEnv); filepath.IsAbs(v) && !sessionFolder(v) {
		return filepath.Clean(v)
	}
	if v := get("XDG_CONFIG_HOME"); filepath.IsAbs(v) {
		return filepath.Join(v, bareName)
	}
	return ""
}

// sessionFolder reports a path that is, or links to, a config folder of ours:
// a session's, <workspace>/sessions/<row>/opencode, or that of an AI call,
// <workspace>/harness/opencode-llm…. A process started inside one inherits it
// as OPENCODE_CONFIG_DIR.
func sessionFolder(path string) bool {
	is := func(p string) bool {
		p = filepath.Clean(p)
		if filepath.Base(filepath.Dir(p)) == "harness" && strings.HasPrefix(filepath.Base(p), configDirs[noTools]) {
			return true
		}
		row := filepath.Dir(p)
		_, err := strconv.ParseInt(filepath.Base(row), 10, 64)
		return strings.EqualFold(filepath.Base(p), bareName) && err == nil &&
			filepath.Base(filepath.Dir(row)) == "sessions"
	}
	if is(path) {
		return true
	}
	resolved, err := filepath.EvalSymlinks(path)
	return err == nil && is(resolved)
}

// linkOwnerEntries makes dir's links to the entries of owner match what is
// there now, leaving out own. A link of ours (to the entry of its own name in
// one of made, the owner folders the session was linked to) whose entry is
// gone goes; whatever else is in dir stays, also in place of a link. A
// missing owner folder has no entries. unread reports an owner folder that could not be
// listed: its links are left as they are.
func linkOwnerEntries(owner, dir string, own, made []string) (unread bool, err error) {
	var entries []os.DirEntry
	if owner != "" {
		entries, err = os.ReadDir(owner)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return true, nil
		}
	}
	want := map[string]string{}
	for _, e := range entries {
		if !ownName(e.Name(), own) {
			want[e.Name()] = filepath.Join(owner, e.Name())
		}
	}
	have, err := os.ReadDir(dir)
	if err != nil {
		return false, fmt.Errorf("reading the session's config folder: %w", errClean(err))
	}
	for _, e := range have {
		name := e.Name()
		if e.Type()&fs.ModeSymlink == 0 {
			delete(want, name)
			continue
		}
		target, err := os.Readlink(filepath.Join(dir, name))
		if err != nil {
			return false, fmt.Errorf("reading a link of the session's config folder: %w", errClean(err))
		}
		if target == want[name] {
			delete(want, name)
			continue
		}
		if !slices.ContainsFunc(made, func(from string) bool { return target == filepath.Join(from, name) }) {
			delete(want, name)
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			return false, fmt.Errorf("removing a stale link of the session's config folder: %w", errClean(err))
		}
	}
	for name, target := range want {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			return false, fmt.Errorf("linking the owner's OpenCode settings: %w", errClean(err))
		}
	}
	return false, nil
}

// errClean is err without the paths of its operation: they name the owner's
// folders and entries.
func errClean(err error) error {
	var pe *fs.PathError
	var le *os.LinkError
	switch {
	case errors.As(err, &pe):
		return pe.Err
	case errors.As(err, &le):
		return le.Err
	}
	return err
}

// document is one config file of the session. OpenCode reads two in a folder,
// opencode.json and opencode.jsonc, as separate documents and joins them
// itself: a list from both keeps both, a rule keeps its place.
type document struct {
	name string
	cfg  object
}

// ownerConfig is the owner's config files that can be used, in OpenCode's
// order, and a line for each that cannot. A line names the file and the
// position, never its content. What leaves the owner's folder with a
// relative path names it in full: the session's copy is in another place.
func ownerConfig(dir string) (docs []document, notices []string) {
	if dir == "" {
		return nil, nil
	}
	for _, name := range ownerConfigFiles {
		path := filepath.Join(dir, name)
		data, err := readOwnerFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			notices = append(notices, fmt.Sprintf("%s could not be read (%v), so this session starts without the settings in it.",
				displayPath(path), errClean(err)))
			continue
		}
		plain := stripJSONC(data)
		if len(bytes.TrimSpace(plain)) == 0 {
			continue // an empty file sets nothing
		}
		if _, off := parseObject(plain); off >= 0 {
			line, col := position(data, off)
			notices = append(notices, fmt.Sprintf("%s is not valid JSON at line %d, column %d, so this session starts without the settings in it.",
				displayPath(path), line, col))
			continue
		}
		cfg, _ := parseObject(rebaseFileRefs(plain, dir))
		docs = append(docs, document{name, rebasePaths(cfg, dir)})
	}
	return docs, notices
}

var fileRef = regexp.MustCompile(`\{file:[^}]+\}`)

// rebaseFileRefs rewrites the {file:…} references that leave dir. OpenCode
// replaces them in the text of the file, before it reads the JSON.
func rebaseFileRefs(src []byte, dir string) []byte {
	return fileRef.ReplaceAllFunc(src, func(ref []byte) []byte {
		path, ok := outside(string(ref[len("{file:"):len(ref)-1]), dir)
		if !ok || strings.ContainsAny(path, "}\"\\") {
			return ref
		}
		return []byte("{file:" + path + "}")
	})
}

// outside is relative path p in full when it leaves dir.
func outside(p, dir string) (string, bool) {
	if filepath.IsAbs(p) || strings.HasPrefix(p, "~") {
		return "", false
	}
	if rel := filepath.Clean(p); rel != ".." && !strings.HasPrefix(rel, "../") {
		return "", false
	}
	return filepath.Join(dir, p), true
}

// rebasePaths rewrites the plugins and references that leave dir, the keys
// OpenCode resolves against the config file's folder ("skills" and
// "instructions" it looks for in the project).
func rebasePaths(cfg object, dir string) object {
	path := func(raw json.RawMessage) json.RawMessage {
		var p string
		if json.Unmarshal(raw, &p) == nil {
			if abs, ok := outside(p, dir); ok {
				return quoteJSON(abs)
			}
		}
		return raw
	}
	// entry is a path alone or in member key of an object.
	entry := func(raw json.RawMessage, key string) json.RawMessage {
		o, off := parseObject(raw)
		if off >= 0 {
			return path(raw)
		}
		if p, ok := o.get(key); ok {
			return o.set(key, path(p)).raw()
		}
		return raw
	}
	for _, key := range []string{"plugin", "plugins"} {
		raw, _ := cfg.get(key)
		items, ok := parseList(raw)
		if !ok {
			continue
		}
		for i, it := range items {
			if pair, ok := parseList(it); ok && len(pair) > 0 { // [path, options]
				pair[0] = path(pair[0])
				items[i] = listJSON(pair)
			} else {
				items[i] = entry(it, "package")
			}
		}
		cfg = cfg.set(key, listJSON(items))
	}
	for _, key := range []string{"reference", "references"} {
		raw, ok := cfg.get(key)
		if !ok {
			continue
		}
		if refs, off := parseObject(raw); off < 0 {
			for i := range refs {
				refs[i].raw = entry(refs[i].raw, "path")
			}
			cfg = cfg.set(key, refs.raw())
		}
	}
	return cfg
}

// readOwnerFile reads a regular file of a sane size (a link to one too).
func readOwnerFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		if _, lerr := os.Lstat(path); lerr == nil {
			return nil, errors.New("its link points nowhere")
		}
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("it is not a file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxOwnerConfig+1))
	if err == nil && len(data) > maxOwnerConfig {
		err = errors.New("it is too large")
	}
	return data, err
}

// displayPath is path for a terminal line: ~ for the home folder, and no
// character that could end the line or start an escape sequence.
func displayPath(path string) string {
	if home, err := os.UserHomeDir(); err == nil {
		if rel, ok := strings.CutPrefix(path, home+string(filepath.Separator)); ok {
			path = filepath.Join("~", rel)
		}
	}
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return '?'
		}
		return r
	}, path)
}

// position is the 1-based line and column (in characters) of byte off.
func position(data []byte, off int) (line, col int) {
	before := data[:min(off, len(data))]
	line = 1 + bytes.Count(before, []byte{'\n'})
	return line, 1 + len([]rune(string(before[bytes.LastIndexByte(before, '\n')+1:])))
}

// stripJSONC is JSONC as JSON of the same length: a byte order mark,
// comments and trailing commas become spaces, so a position in the result is
// one in the file. Anything else is left for the JSON parser to refuse.
func stripJSONC(src []byte) []byte {
	out := bytes.Clone(src)
	blank := func(from, to int) {
		for i := from; i < to; i++ {
			if out[i] != '\n' && out[i] != '\r' {
				out[i] = ' '
			}
		}
	}
	if bytes.HasPrefix(out, []byte("\xef\xbb\xbf")) {
		blank(0, 3)
	}
	comma := -1 // the last comma with nothing but blanks and comments after it
	for i := 0; i < len(out); i++ {
		switch c := out[i]; {
		case c == '"':
			comma = -1
			for i++; i < len(out) && out[i] != '"' && out[i] != '\n'; i++ {
				if out[i] == '\\' {
					i++
				}
			}
		case c == '/' && i+1 < len(out) && out[i+1] == '/':
			end := len(out)
			if n := bytes.IndexByte(out[i:], '\n'); n >= 0 {
				end = i + n
			}
			blank(i, end)
			i = end - 1
		case c == '/' && i+1 < len(out) && out[i+1] == '*':
			n := bytes.Index(out[i+2:], []byte("*/"))
			if n < 0 {
				return out // never closed: refused where it starts
			}
			blank(i, i+n+4)
			i += n + 3
		case c == ',':
			comma = i
		case c == '}' || c == ']':
			if comma >= 0 {
				out[comma] = ' '
			}
			comma = -1
		case c != ' ' && c != '\t' && c != '\n' && c != '\r':
			comma = -1
		}
	}
	return out
}

// object is a JSON object with its members in order and their values as they
// were written: a rule list keyed by pattern can depend on the order.
type object []member

type member struct {
	key string
	raw json.RawMessage
}

// parseObject reads src as one JSON object; off is -1, or the byte the
// parser stopped at.
func parseObject(src []byte) (o object, off int) {
	var top json.RawMessage
	if err := json.Unmarshal(src, &top); err != nil {
		var se *json.SyntaxError
		if errors.As(err, &se) {
			return nil, max(0, int(se.Offset)-1)
		}
		return nil, 0
	}
	start := len(src) - len(bytes.TrimLeft(src, " \t\r\n"))
	if src[start] != '{' {
		return nil, start
	}
	dec := json.NewDecoder(bytes.NewReader(src))
	_, _ = dec.Token() // {
	o = object{}
	for dec.More() {
		key, _ := dec.Token() // the whole text is known to be valid
		name, _ := key.(string)
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, int(dec.InputOffset())
		}
		o = o.set(name, raw)
	}
	return o, -1
}

// get is key's value; false when it is missing or null.
func (o object) get(key string) (json.RawMessage, bool) {
	for _, m := range o {
		if m.key == key {
			return m.raw, string(m.raw) != "null"
		}
	}
	return nil, false
}

// set replaces key's value in place, or appends it.
func (o object) set(key string, raw json.RawMessage) object {
	for i := range o {
		if o[i].key == key {
			o[i].raw = raw
			return o
		}
	}
	return append(o, member{key, raw})
}

// raw is o as JSON, its values as they were written.
func (o object) raw() json.RawMessage {
	parts := make([][]byte, len(o))
	for i, m := range o {
		parts[i] = slices.Concat(quoteJSON(m.key), []byte{':'}, m.raw)
	}
	return slices.Concat([]byte{'{'}, bytes.Join(parts, []byte{','}), []byte{'}'})
}

// parseList reads raw as a JSON array; false for anything else, null too.
func parseList(raw json.RawMessage) (items []json.RawMessage, ok bool) {
	return items, json.Unmarshal(raw, &items) == nil && items != nil
}

// listJSON is items as a JSON array, each as it was written.
func listJSON(items []json.RawMessage) json.RawMessage {
	parts := make([][]byte, len(items))
	for i, it := range items {
		parts[i] = it
	}
	return slices.Concat([]byte{'['}, bytes.Join(parts, []byte{','}), []byte{']'})
}

// quoteJSON is s as a JSON string with no character escaped that need not
// be: OpenCode replaces {file:…} and {env:…} before it reads the JSON.
func quoteJSON(s string) json.RawMessage {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // a string always encodes
	return bytes.TrimSpace(b.Bytes())
}
