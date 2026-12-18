package connectorpolicy

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"watchtower/internal/chatsandbox"
	"watchtower/internal/shellread"
)

// browserVerbs are the verbs of "watchtower browser" an agent drives its own
// browser with; the owner's grant (internal/agentbrowser) guards them. The
// owner's own verbs (enable, disable, status, log) are not here.
var browserVerbs = []string{"open", "read", "act", "eval", "screenshot", "login"}

// browserFlags are the flags a browser verb may carry without a card. The
// CLI's global flags are valid after the verb too and stay out: --config
// would point it at a file the chat wrote, another workspace included.
var browserFlags = []string{"--json", "--mode", "--find", "--offset", "--max-chars"}

// selfBinary is the running binary's path; a variable so tests pin it.
var selfBinary = os.Executable

// browserCall is the one exception to Watchtower's own CLI always getting
// the card (#3215 spec §9.2): a line that is exactly one plain browser verb,
// names no secret, and runs the running binary, which the chat could not
// have written. Only in a chat whose child carries its conversation id:
// another run would act as whatever its environment names. ok false leaves
// the line to decideBash's usual course.
//
// run is what the shell is given: line, with a bare "watchtower" replaced by
// the running binary's quoted path. The shell may know another program by
// that name, unseen from here: Claude Code (2.1.352) keeps the aliases and
// functions of the owner's rc files, and falls back to a login shell with
// its own PATH when an rc file exits or hangs.
func (b *BuiltinContext) browserCall(line string) (run string, ok bool) {
	if b.ConversationID <= 0 {
		return "", false
	}
	prog, rest, ok := cutProgram(line)
	if !ok || !browserVerbLine(prog, rest) {
		return "", false
	}
	self, err := selfBinary()
	if err != nil {
		return "", false
	}
	run = line
	if prog == "watchtower" {
		// cutProgram took the word at the first non-blank.
		lead := line[:len(line)-len(prog)-len(rest)]
		prog, run = self, lead+"'"+strings.ReplaceAll(self, "'", `'\''`)+"'"+rest
	}
	if !b.isSelf(prog, self) {
		return "", false
	}
	// The program's own path is checked by now and may lie in the data
	// folder, which is a secret place: only the words after it count.
	plain := "watchtower" + rest
	return run, !b.overCandidateBudget(plain) && !b.bashTouchesSecrets(plain)
}

// browserVerbLine reports a program word and the rest of its line as one
// plain "browser <verb>" call (shellread.Simple and the unplainChars belt: no
// wrapper, environment prefix, redirect, compound or expansion).
func browserVerbLine(prog, rest string) bool {
	if strings.ContainsAny(prog+rest, unplainChars) {
		return false
	}
	// Simple refuses a quoted program word, and the installed CLI's path
	// needs quotes: cutProgram read that word, Simple reads the others.
	cmd, ok := shellread.Simple("watchtower" + rest)
	if !ok || len(cmd.Words) < 3 || cmd.Words[1] != "browser" || !slices.Contains(browserVerbs, cmd.Words[2]) {
		return false
	}
	for _, w := range cmd.Words[3:] {
		name, _, _ := strings.Cut(w, "=")
		if strings.HasPrefix(w, "-") && !slices.Contains(browserFlags, name) {
			return false
		}
	}
	return true
}

// cutProgram splits a line into its program word and the rest, the blank
// between them kept. The word is bare characters, or an absolute path wholly
// in one pair of quotes; ok is false for any other spelling.
func cutProgram(line string) (prog, rest string, ok bool) {
	line = strings.TrimLeft(line, " \t")
	if line == "" {
		return "", "", false
	}
	if q := line[0]; q == '\'' || q == '"' {
		end := strings.IndexByte(line[1:], q) + 1
		if end == 0 {
			return "", "", false
		}
		prog, rest = line[1:end], line[end+1:]
		if !filepath.IsAbs(prog) {
			return "", "", false
		}
	} else {
		end := strings.IndexAny(line, " \t")
		if end < 0 {
			return "", "", false
		}
		prog, rest = line[:end], line[end:]
		if strings.ContainsAny(prog, `'"`) {
			return "", "", false
		}
	}
	return prog, rest, strings.HasPrefix(rest, " ") || strings.HasPrefix(rest, "\t")
}

// isSelf reports prog as a clean absolute path of the running binary that
// the chat cannot repoint or write without a card.
func (b *BuiltinContext) isSelf(prog, self string) bool {
	if !filepath.IsAbs(self) || !filepath.IsAbs(prog) || filepath.Clean(prog) != prog {
		return false
	}
	p, ok := b.ownersProgram(prog)
	s := b.locate(self)
	return ok && s.err == nil && p == s.resolved
}

// ownersProgram walks the program path p to its end, refused when the chat
// may write any step of the way without a card: the folders, every link
// between them (the chat could repoint it) and the file itself.
func (b *BuiltinContext) ownersProgram(p string) (resolved string, ok bool) {
	s := b.locate(p)
	if s.err != nil || b.chatWritable(s.lexical) {
		return "", false
	}
	_, visited, err := chatsandbox.WalkVisited(p, b.homes(), b.trusted()...)
	if err != nil || slices.ContainsFunc(visited, b.chatWritable) {
		return "", false
	}
	return s.resolved, true
}

// chatWritable reports a path that is, or lies in, a folder the chat's file
// tools may write without a card: its own folders and an owner's Edit rules.
// Unlike inScope it refuses, so it matches wide: either spelling, any case,
// and the same folder on disk under another name (a Unicode form). p's
// parents are not looked at; the caller asks about each step it walks.
func (b *BuiltinContext) chatWritable(p string) bool {
	var dirs []string
	for _, d := range b.trusted() {
		dirs = append(dirs, d, b.resolveDir(d))
	}
	for _, r := range b.Rules {
		if r.Tool == "Edit" && filepath.IsAbs(r.Pattern) {
			s := b.locate(r.Pattern)
			dirs = append(dirs, s.lexical)
			if s.err == nil {
				dirs = append(dirs, s.resolved)
			}
		}
	}
	return slices.ContainsFunc(dirs, func(d string) bool {
		return chatsandbox.Within(chatsandbox.Lexical(p), d, true) || b.sameFile(p, d)
	})
}

// sameFile reports p and d as one existing file; a protected path is not
// touched.
func (b *BuiltinContext) sameFile(p, d string) bool {
	if b.untouchable(p) || b.untouchable(d) {
		return false
	}
	pi, perr := os.Lstat(p)
	di, derr := os.Lstat(d)
	return perr == nil && derr == nil && os.SameFile(pi, di)
}

// withCommand is the input in with its command replaced, every other field
// as sent.
func withCommand(in fields, command string) (json.RawMessage, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(command); err != nil {
		return nil, err
	}
	in["command"] = bytes.Clone(buf.Bytes())
	buf.Reset()
	if err := enc.Encode(map[string]json.RawMessage(in)); err != nil {
		return nil, err
	}
	return bytes.TrimSpace(buf.Bytes()), nil
}
