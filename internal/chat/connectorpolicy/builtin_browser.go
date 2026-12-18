package connectorpolicy

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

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
// written. False leaves the line to decideBash's usual course.
func (b *BuiltinContext) browserCallAllowed(line string) bool {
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
		return b.bareWatchtowerSafe()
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
// the chat cannot write without a card.
func (b *BuiltinContext) isSelf(prog, self string) bool {
	if !filepath.IsAbs(self) || !filepath.IsAbs(prog) || filepath.Clean(prog) != prog {
		return false
	}
	p, ok := b.ownersProgram(prog)
	s := b.locate(self)
	return ok && s.err == nil && p.resolved == s.resolved
}

// bareWatchtowerSafe reports that the shell's search for a bare "watchtower"
// along the child's PATH meets no folder the chat can write without a card,
// up to and including the program found. The chat's own folder is searched
// only when PATH names it. Found nowhere is safe: nothing runs.
func (b *BuiltinContext) bareWatchtowerSafe() bool {
	if relativePATH() {
		return false
	}
	for _, dir := range strings.Split(childPATH(), ":") {
		p, ok := b.ownersProgram(strings.TrimSuffix(dir, "/") + "/watchtower")
		if !ok {
			return false
		}
		if info, err := os.Stat(p.resolved); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return true
		}
	}
	return true
}

// ownersProgram places the program file p, refused when the chat may write it
// or its folder without a card: through a link into the chat's folder the
// file itself may be a link the chat can replace.
func (b *BuiltinContext) ownersProgram(p string) (spot, bool) {
	dir, s := b.locate(filepath.Dir(p)), b.locate(p)
	return s, dir.err == nil && s.err == nil && !b.chatWritable(dir) && !b.chatWritable(s)
}

// chatWritable reports a placed path the chat's file tools may write without
// a card, under either spelling.
func (b *BuiltinContext) chatWritable(s spot) bool {
	return slices.ContainsFunc([]string{s.lexical, s.resolved}, func(p string) bool {
		return b.inScope(p) || b.ruleCovers("Edit", p)
	})
}
