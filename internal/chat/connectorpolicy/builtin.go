package connectorpolicy

import (
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"watchtower/internal/chatsandbox"
	"watchtower/internal/db"
	"watchtower/internal/shellread"
)

// BuiltinContext is what the built-in branch of the gate knows about one
// chat (spec 2026-12-03-chat-workbench-parity §2). A Policy with a nil
// Builtin keeps the claude.ai-only table: every built-in but the publish-dir
// file tools and Artifact is denied.
type BuiltinContext struct {
	// Cwd is the chat's folder: reads inside it need no card. "" places no
	// relative path (a relative path is then refused).
	Cwd string
	// OwnWorkDir is the chat's own chat-work/<id> ("" when it has none):
	// edits inside it need no card, and it is the one part of the data
	// folder that is not a secret.
	OwnWorkDir string
	// WorkbenchFolder is the bound workbench's folder ("" when unbound):
	// the one folder an edit card offers Allow always for.
	WorkbenchFolder string
	// Rules are the owner's Allow always rules (chat_tool_rules).
	Rules []db.ChatToolRule
	// Home expands "~" and $HOME; "" means the process's $HOME. Secrets is
	// the secret list; nil means chatsandbox.SecretPaths. Tests set both.
	Home    string
	Secrets []chatsandbox.SecretPath
}

// noCardTools need no card (P5): they name no path and run nothing on the
// Mac by themselves. Sub-agent and skill calls of the gated tools still
// reach the gate.
var noCardTools = map[string]bool{"ToolSearch": true, "WebSearch": true, "TodoWrite": true, "Agent": true, "Skill": true}

// subcommandPrograms get a rule per subcommand ("git log"), any other
// program one rule for all its uses ("curl").
var subcommandPrograms = map[string]bool{
	"git": true, "go": true, "gh": true, "npm": true, "pnpm": true, "yarn": true,
	"cargo": true, "swift": true, "make": true, "docker": true, "kubectl": true,
	"brew": true, "xcodebuild": true, "watchtower": true,
}

// ruleWord is a program or subcommand word a rule may name.
var ruleWord = regexp.MustCompile(`^[A-Za-z0-9_./][A-Za-z0-9._+:@/-]*$`)

// unplainChars are characters a rule-matching command line may not carry
// anywhere, quoted or not: expansions, globs, escapes, separators. Such a
// line gets the card every time. It is the set shellread.Simple's allowlist
// refuses outside plain quotes; this belt over it, defence in depth, also
// refuses them inside quotes (a literal "a;b" only loses Allow always).
const unplainChars = "$`\\\n~*?[]{}();&|<>#!"

// AlwaysKey joins a rule's table tool and pattern: "<tool>\x00<pattern>".
func AlwaysKey(tool, pattern string) string { return tool + "\x00" + pattern }

func credentialsReason(what string) Decision {
	return Decision{Verdict: Ask, Reason: what + " touches Watchtower's or the assistant's credentials", TouchesCredentials: true}
}

// decideBuiltin classifies a built-in call of a chat with tools: the no-card
// set passes, path-scoped tools are placed against the chat's folders and
// the secret lists, Bash and WebFetch ask unless an owner rule matches, and
// anything outside the chat set is denied.
func (p Policy) decideBuiltin(c Call) Decision {
	b := p.Builtin
	if noCardTools[c.Tool] {
		return Decision{Verdict: Allow, Reason: "needs no card"}
	}
	switch c.Tool {
	case "Read", "Grep", "Glob", "LS":
		return b.decideRead(c)
	case "Edit", "Write", "NotebookEdit":
		return b.decideEdit(c)
	case "Bash":
		return b.decideBash(c)
	case "BashOutput", "KillShell":
		return Decision{Verdict: Ask, Reason: c.Tool + " acts on a running command"}
	case "WebFetch":
		return b.decideFetch(c)
	}
	return deny("%s is not available in this chat", c.Tool)
}

func (b *BuiltinContext) home() string {
	if b.Home != "" {
		return b.Home
	}
	h, _ := os.UserHomeDir()
	return h
}

func (b *BuiltinContext) secrets() []chatsandbox.SecretPath {
	if b.Secrets != nil {
		return b.Secrets
	}
	return chatsandbox.SecretPaths
}

// place makes a tool's path absolute without cleaning it, so Resolve still
// walks a ".." after a symlink physically. ok is false for a path that
// cannot be placed (relative with no chat folder, empty).
func (b *BuiltinContext) place(raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	home := b.home()
	if home == "" && strings.HasPrefix(raw, "~") {
		return "", false // no home to expand it against
	}
	p := chatsandbox.ExpandHome(raw, home)
	if !filepath.IsAbs(p) {
		if !filepath.IsAbs(b.Cwd) {
			return "", false
		}
		p = strings.TrimSuffix(b.Cwd, "/") + "/" + p
	}
	return p, true
}

// within reports whether the resolved p lies in dir (either of dir's
// spellings), case-sensitively: it grants, so it never widens.
func within(p, dir string) bool {
	if dir == "" {
		return false
	}
	return chatsandbox.Within(p, filepath.Clean(dir), false) || chatsandbox.Within(p, chatsandbox.Resolve(dir), false)
}

// isSecret reports a secret under either spelling of p, the chat's own
// chat-work folder excepted (a spelling inside it is skipped, so a symlink
// there pointing out is still caught by its resolved spelling).
func (b *BuiltinContext) isSecret(p string) bool {
	for _, s := range []string{filepath.Clean(p), chatsandbox.Resolve(p)} {
		if within(s, b.OwnWorkDir) {
			continue
		}
		if _, ok := chatsandbox.MatchSecret(b.secrets(), s); ok {
			return true
		}
	}
	return false
}

// alwaysOffered reports whether a folder may carry an Allow always: never
// "/", a folder directly under it, a home, a TCC-guarded root
// (~/Documents, ~/Desktop, ~/Downloads) or a folder holding a secret — one
// press never opens a whole home or volume.
func (b *BuiltinContext) alwaysOffered(dir string) bool {
	for _, d := range []string{filepath.Clean(dir), chatsandbox.Resolve(dir)} {
		if d == "/" || filepath.Dir(d) == "/" {
			return false
		}
		homes := append(chatsandbox.AccountHomes(), b.home())
		for _, h := range homes {
			if h == "" {
				continue
			}
			for _, root := range []string{h, filepath.Join(h, "Documents"), filepath.Join(h, "Desktop"), filepath.Join(h, "Downloads")} {
				if strings.EqualFold(d, filepath.Clean(root)) || strings.EqualFold(d, chatsandbox.Resolve(root)) {
					return false
				}
			}
		}
		if _, ok := chatsandbox.ContainsSecret(b.secrets(), d); ok {
			return false
		}
	}
	return true
}

// ruleCovers reports whether one of the owner's rules for tool holds the
// resolved path p (Read and Edit rules are folders).
func (b *BuiltinContext) ruleCovers(tool, p string) bool {
	for _, r := range b.Rules {
		if r.Tool == tool && filepath.IsAbs(r.Pattern) && within(p, r.Pattern) {
			return true
		}
	}
	return false
}

func (b *BuiltinContext) hasRule(tool, pattern string) bool {
	return slices.ContainsFunc(b.Rules, func(r db.ChatToolRule) bool { return r.Tool == tool && r.Pattern == pattern })
}

// tildePath abbreviates a home prefix to "~" for a label.
func (b *BuiltinContext) tildePath(p string) string {
	if h := b.home(); h != "" && chatsandbox.Within(p, h, false) {
		return "~" + strings.TrimPrefix(p, strings.TrimSuffix(h, "/"))
	}
	return p
}

// readRoot is one path a read tool names; root marks a search or listing
// root (its rule folder is itself) as opposed to a file (its parent).
type readRoot struct {
	path string
	root bool
}

// readPaths lists every path a read tool names. A Grep or Glob without a
// path searches the chat's folder; a Glob pattern that leaves it (absolute,
// "~", "..") adds its fixed leading folders.
func readPaths(c Call, in fields) ([]readRoot, error) {
	switch c.Tool {
	case "Read":
		p, ok, err := in.str("file_path")
		if err != nil || !ok {
			return nil, fmt.Errorf("no file_path")
		}
		return []readRoot{{path: p}}, nil
	case "LS":
		p, ok, err := in.str("path")
		if err != nil || !ok {
			return nil, fmt.Errorf("no path")
		}
		return []readRoot{{path: p, root: true}}, nil
	}
	p, ok, err := in.str("path")
	if err != nil {
		return nil, err
	}
	if !ok || p == "" {
		p = "."
	}
	out := []readRoot{{path: p, root: true}}
	if c.Tool == "Glob" {
		pattern, _, err := in.str("pattern")
		if err != nil {
			return nil, err
		}
		if filepath.IsAbs(pattern) || strings.HasPrefix(pattern, "~") || hasDotDot(pattern) {
			out = append(out, readRoot{path: globPrefix(pattern, p), root: true})
		}
	}
	return out, nil
}

// globPrefix is a pattern's leading folders before its first wildcard,
// joined to base when relative.
func globPrefix(pattern, base string) string {
	parts := strings.Split(pattern, "/")
	i := 0
	for i < len(parts) && !strings.ContainsAny(parts[i], "*?[{") {
		i++
	}
	prefix := strings.Join(parts[:i], "/")
	switch {
	case prefix == "" && strings.HasPrefix(pattern, "/"):
		return "/"
	case prefix == "":
		return base
	case filepath.IsAbs(prefix) || strings.HasPrefix(prefix, "~"):
		return prefix
	}
	return strings.TrimSuffix(base, "/") + "/" + prefix
}

func (b *BuiltinContext) decideRead(c Call) Decision {
	in, err := parseObject(c.Input)
	if err != nil {
		return deny("%s input: %v", c.Tool, err)
	}
	roots, err := readPaths(c, in)
	if err != nil {
		return deny("%s input: %v", c.Tool, err)
	}
	// Every path is placed and checked for a secret before anything else
	// decides: one secret among several paths denies the whole call.
	placed := make([]string, len(roots))
	for i, r := range roots {
		p, ok := b.place(r.path)
		if !ok {
			return deny("%s path %q cannot be placed: use an absolute path", c.Tool, r.path)
		}
		if b.isSecret(p) {
			return deny("%s may not read %s: it holds credentials", c.Tool, r.path)
		}
		placed[i] = p
	}
	inside, covered := true, true
	var scopes []string // each rule folder, lexical and resolved spellings joined by \x00
	for i, r := range roots {
		resolved := chatsandbox.Resolve(placed[i])
		if r.root && !within(resolved, b.OwnWorkDir) {
			if _, holds := chatsandbox.ContainsSecret(b.secrets(), resolved); holds {
				return credentialsReason(c.Tool + " of " + r.path)
			}
		}
		if !within(resolved, b.Cwd) && !within(resolved, b.OwnWorkDir) {
			inside = false
		}
		if !b.ruleCovers("Read", resolved) {
			covered = false
		}
		scope, lexical := resolved, filepath.Clean(placed[i])
		if !r.root {
			scope, lexical = filepath.Dir(scope), filepath.Dir(lexical)
		}
		if key := scope + "\x00" + lexical; !slices.Contains(scopes, key) {
			scopes = append(scopes, key)
		}
	}
	switch {
	case inside:
		return Decision{Verdict: Allow, Reason: "inside the chat's folder"}
	case covered:
		return Decision{Verdict: Allow, Reason: "the owner allowed reads there always"}
	}
	d := Decision{Verdict: Ask, Reason: c.Tool + " outside the chat's folder"}
	if len(scopes) == 1 {
		scope, lexical, _ := strings.Cut(scopes[0], "\x00")
		if b.alwaysOffered(scope) && b.alwaysOffered(lexical) {
			d.AlwaysKey = AlwaysKey("Read", scope)
			d.AlwaysLabel = "Allow reads in " + b.tildePath(scope) + " always"
		}
	}
	return d
}

func (b *BuiltinContext) decideEdit(c Call) Decision {
	in, err := parseObject(c.Input)
	if err != nil {
		return deny("%s input: %v", c.Tool, err)
	}
	key := "file_path"
	if c.Tool == "NotebookEdit" {
		key = "notebook_path"
	}
	raw, ok, err := in.str(key)
	if err != nil || !ok {
		return deny("%s has no %s", c.Tool, key)
	}
	placed, ok := b.place(raw)
	if !ok {
		return deny("%s path %q cannot be placed: use an absolute path", c.Tool, raw)
	}
	if b.isSecret(placed) {
		return deny("%s may not write %s: it holds credentials", c.Tool, raw)
	}
	resolved := chatsandbox.Resolve(placed)
	switch {
	case within(resolved, b.OwnWorkDir):
		return Decision{Verdict: Allow, Reason: "inside the chat's own folder"}
	case b.ruleCovers("Edit", resolved):
		return Decision{Verdict: Allow, Reason: "the owner allowed edits there always"}
	}
	d := Decision{Verdict: Ask, Reason: c.Tool + " changes a file"}
	if within(resolved, b.WorkbenchFolder) && b.alwaysOffered(b.WorkbenchFolder) {
		folder := filepath.Clean(b.WorkbenchFolder)
		d.AlwaysKey = AlwaysKey("Edit", folder)
		d.AlwaysLabel = "Allow edits in " + filepath.Base(folder) + " always"
	}
	return d
}

func (b *BuiltinContext) decideFetch(c Call) Decision {
	in, err := parseObject(c.Input)
	if err != nil {
		return deny("WebFetch input: %v", err)
	}
	raw, ok, err := in.str("url")
	if err != nil || !ok {
		return deny("WebFetch has no url")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return deny("WebFetch url %q is not an http(s) address", raw)
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if b.hasRule("WebFetch", host) {
		return Decision{Verdict: Allow, Reason: "the owner allowed " + host + " always"}
	}
	return Decision{Verdict: Ask, Reason: "WebFetch sends a request to " + host,
		AlwaysKey: AlwaysKey("WebFetch", host), AlwaysLabel: "Allow " + host + " always"}
}

func (b *BuiltinContext) decideBash(c Call) Decision {
	in, err := parseObject(c.Input)
	if err != nil {
		return deny("Bash input: %v", err)
	}
	line, ok, err := in.str("command")
	if err != nil || !ok || strings.TrimSpace(line) == "" {
		return deny("Bash has no command")
	}
	if b.bashTouchesSecrets(line) {
		return credentialsReason("the command")
	}
	pattern, label, ok := bashRule(line)
	if !ok {
		return Decision{Verdict: Ask, Reason: "not one plain command: each run needs the owner's OK"}
	}
	if b.hasRule("Bash", pattern) {
		return Decision{Verdict: Allow, Reason: "the owner allowed “" + pattern + "” always"}
	}
	return Decision{Verdict: Ask, Reason: "runs a command", AlwaysKey: AlwaysKey("Bash", pattern), AlwaysLabel: label}
}

// bashRule is the rule a plain command falls under and its button label.
// ok is false for a line no rule may cover: not shellread.Simple, any
// unplain character, a subcommand program without a plain subcommand word.
// A program named by a path keeps the path ("./build.sh"), so a rule for
// "curl" never covers /tmp/x/curl; a path to a subcommand program
// (/usr/bin/git log) gets no rule at all.
func bashRule(line string) (pattern, label string, ok bool) {
	if strings.ContainsAny(line, unplainChars) {
		return "", "", false
	}
	cmd, ok := shellread.Simple(line)
	if !ok || len(cmd.Words) == 0 {
		return "", "", false
	}
	prog := cmd.Words[0]
	if !ruleWord.MatchString(prog) || strings.Contains(prog, "/") && subcommandPrograms[path.Base(prog)] {
		return "", "", false
	}
	if !subcommandPrograms[prog] {
		return prog, "Allow any “" + prog + "” command always", true
	}
	if len(cmd.Words) < 2 || strings.HasPrefix(cmd.Words[1], "-") || strings.Contains(cmd.Words[1], "/") || !ruleWord.MatchString(cmd.Words[1]) {
		return "", "", false
	}
	pattern = prog + " " + cmd.Words[1]
	return pattern, "Allow always “" + pattern + "”", true
}

// mentionsSecret is chatsandbox.MentionsSecret over text with the chat's own
// folder cut out: it sits in the data folder, and its spelling alone marks
// nothing (a word climbing out of it is still placed and resolved).
func (b *BuiltinContext) mentionsSecret(text string) bool {
	if b.OwnWorkDir != "" {
		for _, own := range []string{filepath.Clean(b.OwnWorkDir), chatsandbox.Resolve(b.OwnWorkDir)} {
			text = strings.ReplaceAll(text, own, "")
		}
	}
	return chatsandbox.MentionsSecret(text)
}

// bashTouchesSecrets reports a command line naming a secret path, or a
// folder holding one, in any spelling the gate can see: every word (and
// the value after a word's "="), with "~", $HOME and ${HOME} expanded and
// a relative word placed in the chat's folder, resolved through symlinks;
// and, for spellings it cannot expand ($VAR, a quoted glob), the secret
// paths' names anywhere in the text. A false mark only costs a card.
func (b *BuiltinContext) bashTouchesSecrets(line string) bool {
	if b.mentionsSecret(line) {
		return true
	}
	var words []string
	if parts, ok := shellread.Split(line); ok {
		for _, part := range parts {
			words = append(words, part.Words...)
		}
	} else {
		words = strings.Fields(line)
	}
	home := b.home()
	for _, w := range words {
		candidates := []string{w}
		if _, v, ok := strings.Cut(w, "="); ok {
			candidates = append(candidates, v)
		}
		for _, cand := range candidates {
			if b.mentionsSecret(filepath.Clean(cand)) {
				return true
			}
			for _, prefix := range []string{"$HOME", "${HOME}"} {
				if rest, ok := strings.CutPrefix(cand, prefix); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
					cand = home + rest
				}
			}
			placed, ok := b.place(cand)
			if !ok || strings.Contains(placed, "$") {
				continue
			}
			if b.isSecret(placed) {
				return true
			}
			resolved := chatsandbox.Resolve(placed)
			if !within(resolved, b.OwnWorkDir) {
				if _, holds := chatsandbox.ContainsSecret(b.secrets(), resolved); holds {
					return true
				}
			}
		}
	}
	return false
}
