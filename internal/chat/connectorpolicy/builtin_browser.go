package connectorpolicy

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/bidi"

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
// the line to decideBash's usual course, but for secret: a browser verb whose
// words name a secret, which that course may not see (a "$" in quotes).
//
// run is what the shell is given: line, with a bare "watchtower" replaced by
// the running binary's quoted path. The shell may know another program by
// that name, unseen from here: Claude Code (2.1.352) keeps the aliases and
// functions of the owner's rc files, and falls back to a login shell with
// its own PATH when an rc file exits or hangs.
func (b *BuiltinContext) browserCall(line string) (run string, secret, ok bool) {
	if b.ConversationID <= 0 {
		return "", false, false
	}
	prog, rest, words, ok := plainBrowserCall(line)
	if !ok {
		return "", false, false
	}
	self, err := selfBinary()
	if err != nil {
		return "", false, false
	}
	run = line
	if prog == "watchtower" {
		// cutProgram took the word at the first non-blank.
		lead := line[:len(line)-len(prog)-len(rest)]
		prog, run = self, lead+shellQuoted(self)+rest
	}
	if !b.isSelf(prog, self) {
		return "", false, false
	}
	// The program's own path is checked by now and may lie in the data
	// folder, which is a secret place: only the words after it count.
	plain := "watchtower" + rest
	if b.overCandidateBudget(plain) {
		return "", false, false
	}
	// bashTouchesSecrets reads the line as any command's and skips a "$".
	if b.bashTouchesSecrets(plain) || slices.ContainsFunc(words, b.wordTouchesSecrets) {
		return "", true, false
	}
	return run, false, true
}

// plainBrowserCall reads a line that is exactly one plain browser verb, by
// its words alone: whose program it is, and whether a word names a secret,
// is the gate's to say.
func plainBrowserCall(line string) (prog, rest string, words []string, ok bool) {
	if prog, rest, ok = cutProgram(line); !ok {
		return "", "", nil, false
	}
	if words, ok = plainBrowserWords(prog, rest); !ok {
		return "", "", nil, false
	}
	return prog, rest, words, true
}

// plainBrowserWords are the words after the program word of such a line.
func plainBrowserWords(prog, rest string) (words []string, ok bool) {
	if words, ok = browserWords(rest); !ok || !browserVerbLine(prog, words) {
		return nil, false
	}
	return words, true
}

// BrowserVerb is the verb (browserVerbs) of a Bash call's input whose whole
// command is one plain "watchtower browser <verb>", as the gate reads it
// (plainBrowserCall); "" for any other, and never another word of it. It is a
// label: it decides nothing and touches no file, so it tells the program by
// its path's last part, and a line the gate then refuses still has its verb.
func BrowserVerb(input json.RawMessage) string {
	in, err := parseObject(input)
	if err != nil {
		return ""
	}
	line, ok, err := in.str("command")
	if err != nil || !ok {
		return ""
	}
	// The name first: the line of any other program is not read.
	prog, rest, ok := cutProgram(line)
	if !ok || prog != "watchtower" &&
		(!filepath.IsAbs(prog) || filepath.Clean(prog) != prog || filepath.Base(prog) != "watchtower") {
		return ""
	}
	words, ok := plainBrowserWords(prog, rest)
	if !ok {
		return ""
	}
	return words[1] // plainBrowserWords: one of browserVerbs
}

// browserVerbLine reports a program word and the words after it as one plain
// "browser <verb>" call with no flag but browserFlags.
func browserVerbLine(prog string, words []string) bool {
	if strings.ContainsAny(prog, unplainChars) || len(words) < 2 || words[0] != "browser" || !slices.Contains(browserVerbs, words[1]) {
		return false
	}
	for _, w := range words[2:] {
		name, _, _ := strings.Cut(w, "=")
		if strings.HasPrefix(w, "-") && !slices.Contains(browserFlags, name) {
			return false
		}
	}
	return true
}

// browserWords are the words after the program word, as zsh and bash read
// them; ok is false for a line with anything in it but plain words: a
// wrapper, redirect, compound, expansion or glob.
//
// Past the verb a word may be one pair of single quotes around any
// printable text (ask #2758): no shell reads anything in them. The rest of
// the line, each such word put as "x", is held to what every plain command
// is: shellread.Simple and the unplainChars belt. Single quotes next to
// other text are refused: with RC_QUOTES zsh reads two of them inside a
// quoted word as a literal one.
func browserWords(rest string) (words []string, ok bool) {
	var plain strings.Builder
	quoted := map[int]string{} // by word
	n := 0
	for i := 0; i < len(rest); {
		if isBlank(rest[i]) {
			plain.WriteByte(rest[i])
			i++
			continue
		}
		if rest[i] == '\'' {
			text, _, closed := strings.Cut(rest[i+1:], "'")
			end := i + len(text) + 2
			if !closed || end < len(rest) && !isBlank(rest[end]) || !showsAsItIs(text) {
				return nil, false
			}
			if n < 2 { // "browser" and the verb
				plain.WriteString(rest[i:end])
			} else {
				quoted[n] = text
				plain.WriteByte('x')
			}
			i = end
		} else {
			end := plainWordEnd(rest, i)
			if end < 0 {
				return nil, false
			}
			plain.WriteString(rest[i:end])
			i = end
		}
		n++
	}
	if strings.ContainsAny(plain.String(), unplainChars) {
		return nil, false
	}
	// Simple refuses a quoted program word, and the installed CLI's path
	// needs quotes: cutProgram read that word, Simple reads the others.
	cmd, simple := shellread.Simple("watchtower" + plain.String())
	if !simple || len(cmd.Words) != n+1 {
		return nil, false
	}
	words = slices.Clone(cmd.Words[1:])
	for i, text := range quoted {
		words[i] = text
	}
	return words, true
}

// plainWordEnd is the end of the bare or double-quoted word at start, or -1
// for one that holds single quotes as quotes, a control character in double
// quotes, an open quote, or a "=" zsh reads as a command's path: one after
// nothing but empty quotes (""=ls), and a second one under
// MAGIC_EQUAL_SUBST. A bare "^" globs under EXTENDED_GLOB; an rc file may set
// both options.
func plainWordEnd(line string, start int) int {
	var inQuotes bool
	equals := 0
	for i := start; i < len(line); i++ {
		c := line[i]
		switch {
		case c == '"':
			inQuotes = !inQuotes
		case c < ' ' && inQuotes:
			return -1
		case inQuotes:
		case isBlank(c):
			return i
		case c == '\'' || c == '^':
			return -1
		case c == '=':
			if equals++; equals > 1 || strings.Trim(line[start:i], `"`) == "" {
				return -1
			}
		}
	}
	if inQuotes {
		return -1
	}
	return len(line)
}

func isBlank(c byte) bool { return c == ' ' || c == '\t' }

// showsAsItIs reports text a person reads off the screen as it is: valid
// UTF-8 with no control, format or invisible character, no blank but the
// space, and nothing written right to left, which would change places with
// the quotes around it.
func showsAsItIs(text string) bool {
	if !utf8.ValidString(text) {
		return false
	}
	for i, r := range text {
		if !unicode.IsPrint(r) || r == utf8.RuneError || r == '\u2800' || // blank Braille
			unicode.In(r, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector) ||
			i == 0 && unicode.IsMark(r) { // sits on the quote
			return false
		}
		p, _ := bidi.LookupRune(r)
		if c := p.Class(); c == bidi.R || c == bidi.AL || c == bidi.AN {
			return false
		}
	}
	return true
}

// wordTouchesSecrets is bashTouchesSecrets for a word the shell passes on as
// it stands, a "$" in it included.
func (b *BuiltinContext) wordTouchesSecrets(w string) bool {
	cands, ok := pathCandidates(w)
	if !ok {
		return true
	}
	for _, cand := range cands {
		if s := b.locate(cand); b.mentionsSecret(cand) || b.isSecret(s) || b.holdsSecret(s) {
			return true
		}
	}
	return false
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

// shellQuoted is s as one single-quoted shell word.
func shellQuoted(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
