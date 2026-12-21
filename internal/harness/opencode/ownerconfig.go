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
	"slices"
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

// ownerConfigFiles are the owner's config files, the later one winning.
var ownerConfigFiles = []string{configName, "opencode.jsonc"}

// ownNames are the session folder's own files: an owner's entry of such a
// name is never linked there. events.jsonl and plugin.log are the plugin's.
var ownNames = append([]string{pluginsDir, "events.jsonl", "plugin.log"}, ownerConfigFiles...)

// ownName compares without case: the Mac's file system does.
func ownName(name string, own []string) bool {
	return slices.ContainsFunc(own, func(o string) bool { return strings.EqualFold(o, name) })
}

// ownerConfigDir is OpenCode's global config folder:
// $XDG_CONFIG_HOME/opencode when absolute, else ~/.config/opencode; "" when
// there is no home folder.
func ownerConfigDir() string {
	if v := os.Getenv("XDG_CONFIG_HOME"); filepath.IsAbs(v) {
		return filepath.Join(v, bareName)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".config", bareName)
}

// linkOwnerEntries makes dir's links to the entries of owner match what is
// there now, leaving out own. A link of ours whose entry is gone goes;
// whatever else is in dir stays, also in place of a link. A missing owner
// folder has no entries. unread reports an owner folder that could not be
// listed: its links are left as they are.
func linkOwnerEntries(owner, dir string, own []string) (unread bool, err error) {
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
		// Ours always points at an entry of the link's own name.
		if !filepath.IsAbs(target) || filepath.Base(target) != name {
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

// ownerConfig is the owner's config files merged (nil: none that can be
// read) and a line for each that could not be used. A line names the file
// and the position, never its content.
func ownerConfig(dir string) (cfg object, notices []string) {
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
		o, off := parseObject(plain)
		if off >= 0 {
			line, col := position(data, off)
			notices = append(notices, fmt.Sprintf("%s is not valid JSON at line %d, column %d, so this session starts without the settings in it.",
				displayPath(path), line, col))
			continue
		}
		cfg = mergeObjects(cfg, o)
	}
	return cfg, notices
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

func (o object) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, m := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		key, err := json.Marshal(m.key)
		if err != nil {
			return nil, err
		}
		b.Write(key)
		b.WriteByte(':')
		b.Write(m.raw)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// mergeObjects is a with b's members over it, object by object.
func mergeObjects(a, b object) object {
	for _, m := range b {
		if old, ok := a.get(m.key); ok {
			if oa, off := parseObject(old); off < 0 {
				if ob, off := parseObject(m.raw); off < 0 {
					if raw, err := mergeObjects(oa, ob).MarshalJSON(); err == nil {
						a = a.set(m.key, raw)
						continue
					}
				}
			}
		}
		a = a.set(m.key, m.raw)
	}
	return a
}
