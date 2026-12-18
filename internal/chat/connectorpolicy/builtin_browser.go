package connectorpolicy

import (
	"errors"
	"io/fs"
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

// browserCallAllowed is the one exception to Watchtower's own CLI always
// getting the card (#3215 spec §9.2): a line that is exactly one plain
// browser verb, names no secret, and runs a program the chat could not have
// written. Only in a chat whose child carries its conversation id: another
// run would act as whatever its environment names. False leaves the line to
// decideBash's usual course.
func (b *BuiltinContext) browserCallAllowed(line string) bool {
	if b.ConversationID <= 0 {
		return false
	}
	self, err := selfBinary()
	if err != nil {
		self = ""
	}
	if !b.browserVerbLine(line, self) {
		return false
	}
	// The program's own path is checked by now and may lie in the data
	// folder, which is a secret place: only the words after it count.
	_, rest, _ := cutProgram(line)
	plain := "watchtower" + rest
	return !b.overCandidateBudget(plain) && !b.bashTouchesSecrets(plain)
}

// browserVerbLine reports a line that is one plain "browser <verb>" call
// (shellread.Simple and the unplainChars belt: no wrapper, environment
// prefix, redirect, compound or expansion) of a bare watchtower or of self,
// compared after links are resolved.
func (b *BuiltinContext) browserVerbLine(line, self string) bool {
	prog, rest, ok := cutProgram(line)
	if !ok || strings.ContainsAny(prog+rest, unplainChars) {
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
	if prog == "watchtower" {
		return b.bareIsSelf(self)
	}
	return b.isSelf(prog, self)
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

// bareIsSelf reports that the first "watchtower" a search of the child's PATH
// finds is the running binary, and that no folder searched up to it is one
// the chat can write without a card. The chat's own folder is searched only
// when PATH names it. Found nowhere is let through: nothing runs.
//
// The PATH is childPATH's, the one the child is started with. Claude Code
// 2.1.352 runs a Bash command after sourcing its shell snapshot, whose last
// line exports that same PATH over whatever the owner's rc files set. When
// no snapshot could be made (an rc file that exits or hangs) it starts a
// login shell instead, whose PATH can differ; a snapshot also keeps the rc
// files' aliases and functions. Neither is visible here.
func (b *BuiltinContext) bareIsSelf(self string) bool {
	if relativePATH() {
		return false
	}
	for _, dir := range strings.Split(childPATH(), ":") {
		prog := filepath.Join(dir, "watchtower")
		if strings.TrimSuffix(dir, "/")+"/watchtower" != prog {
			return false // "..": Join would drop what the shell walks
		}
		p, ok := b.ownersProgram(prog)
		if !ok {
			return false
		}
		info, err := os.Stat(p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return false
		case info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0:
			return b.isSelf(prog, self)
		}
	}
	return true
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
