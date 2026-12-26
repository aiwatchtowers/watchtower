package connectorpolicy

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/net/idna"
	"golang.org/x/sys/unix"

	"watchtower/internal/chatsandbox"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/shellread"
)

// BuiltinContext is what the built-in branch of the gate knows about one
// chat (spec 2026-12-03-chat-workbench-parity §2). A Policy with a nil
// Builtin keeps the claude.ai-only table: every built-in but the publish-dir
// file tools and Artifact is denied.
type BuiltinContext struct {
	// ConversationID is the chat the child's environment names (the warm
	// session's agentbrowser.ChatEnv). 0 = none, as for a one-shot run, which
	// inherits its environment: the browser verbs then keep their card.
	ConversationID int64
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

	// memo holds what one decision looks up more than once (the homes, the
	// trusted folders walked); decideBuiltin sets it on its per-decision
	// copy, so nothing outlives the decision (R-L).
	memo *decisionMemo
}

type decisionMemo struct {
	homes []string
	dirs  map[string]string
}

// noCardTools need no card (P5): they name no path and run nothing on the
// Mac by themselves. Sub-agent calls of the gated tools still reach the
// gate. Skill is not one of them (P5 amended by the owner, ask #2119): a
// skill's own allowed-tools run without a card once it is active, so the
// Skill call itself gets the card (decideSkill).
var noCardTools = map[string]bool{"ToolSearch": true, "WebSearch": true, "TodoWrite": true, "Agent": true}

// SkillCardWarning is the card's line under a Skill call's name (ask #2119).
const SkillCardWarning = "This skill can run its own allowed tools without asking again."

// The Bash programs a rule may cover (ruling R-A, Task 6 review round 2):
// an allowlist matched exactly as written, lowercase, so "Git" or
// "WATCHTOWER" (the same program on a case-insensitive volume) only ever get
// the card. subcommandPrograms are ruled per subcommand ("git log"),
// plainPrograms as a whole ("ls"), hostPrograms per host ("curl
// example.com", hostRule). Everything else — interpreters,
// Watchtower's own CLI (it could approve its own cards; its browser verbs
// alone pass before the rules, browserCall), cd and the like, a
// program named by a path — gets the card every time. The spec's list
// named watchtower; review round 1 (R2) took it out. rm, rmdir, mv, cp,
// chmod, ln (delete or overwrite), tar, zip (run code: --to-command, -TT)
// and unzip (writes where its archive says) are on no list (D5, #2874 T3).
var subcommandPrograms = map[string]bool{
	"git": true, "go": true, "gh": true, "npm": true, "pnpm": true, "yarn": true,
	"cargo": true, "swift": true, "make": true, "docker": true, "kubectl": true,
	"brew": true, "xcodebuild": true,
}

var plainPrograms = map[string]bool{
	"ls": true, "cat": true, "head": true, "tail": true, "wc": true, "grep": true, "rg": true, "fd": true,
	"jq": true, "diff": true, "sort": true, "uniq": true, "echo": true, "pwd": true, "which": true,
	"date": true, "du": true, "df": true, "tree": true, "file": true, "stat": true,
	"mkdir": true, "touch": true, "gzip": true, "gunzip": true,
}

// hostPrograms are ruled per host of the one URL they fetch (D5, D5a,
// #2874 T3): "curl example.com", as WebFetch is.
var hostPrograms = map[string]bool{"curl": true, "wget": true}

// optionSet is a program's refused options in each spelling: short
// letters, long names without the dashes, and whether its parser takes an
// unambiguous prefix of a long name (GNU getopt_long, git's parse-options).
type optionSet struct {
	short  string
	long   []string
	abbrev bool
}

// refusedOptions keep a part off a rule (D5, #2874 T3), keyed by program
// or by subcommand pattern ("git grep"): options that run a program
// (rg --pre / --pre-glob / --hostname-bin, fd -x / -X, sort
// --compress-program, git grep -O, ugrep's --filter / --pager / --view /
// -Q / --query) or write a file through git (--output on any subcommand).
// curl and wget take an allowlist instead (hostOptions, T3 review round 3).
var refusedOptions = map[string]optionSet{
	"fd":       {short: "xX", long: []string{"exec", "exec-batch"}},
	"rg":       {long: []string{"pre", "pre-glob", "hostname-bin"}},
	"sort":     {long: []string{"compress-program"}, abbrev: true},
	"git":      {long: []string{"output"}, abbrev: true},
	"git grep": {short: "O", long: []string{"open-files-in-pager"}, abbrev: true},
	"grep":     {short: "Q", long: []string{"filter", "pager", "view", "query"}, abbrev: true},
}

// refusesOption reports a word of words (after the program) that is one of
// key's refusedOptions: a single-dash word holding a refused short letter
// anywhere (a cluster or a glued value may hide it: -nO<cmd>), or a
// --name[=value] word whose name is a refused long option or, where the
// program takes abbreviations, a prefix of one. Every word is scanned,
// "--" included: it may be an option's value, and getopt and git go on
// parsing options after it. A false hit costs a card.
func refusesOption(key string, words []string) bool {
	set, ok := refusedOptions[key]
	if !ok {
		return false
	}
	for _, w := range words[1:] {
		if name, long := strings.CutPrefix(w, "--"); long {
			name, _, _ = strings.Cut(name, "=")
			if name != "" && slices.ContainsFunc(set.long, func(opt string) bool {
				return name == opt || set.abbrev && strings.HasPrefix(opt, name)
			}) {
				return true
			}
			continue
		}
		if len(w) > 1 && w[0] == '-' && strings.ContainsAny(w[1:], set.short) {
			return true
		}
	}
	return false
}

// hostOptionSet is the complete allowlist of a host program's options
// (T3 review round 3): short letters that take no value (flags) and that
// take one (values), and long names, each true when it takes a value.
type hostOptionSet struct {
	flags, values string
	long          map[string]bool
}

// hostOptions are the only options a curl or wget part may carry and keep
// its host rule (T3 review round 3), chosen for fetching a page or an API
// and checked against curl 8.7 --help all and GNU Wget 1.25 --help. Any
// other option word, an abbreviation, a --no- form, an unknown cluster
// letter, gets no rule: an option the gate does not know may take a value
// and shift every later word (curl --ciphers -o evil.example.org …), or
// send, read or write past what the line shows. Besides these, curl takes
// -q / --disable as its first word only and wget its leading wgetLead
// words and -nv as a whole word. curl -w / --write-out is left out: its
// useful formats need braces, which no plain word carries, and
// %output{file} (curl 8.3) writes a file no word places. Spelling, per the tool: curl long names
// stand alone with the value in the next word (curl has no --name=value);
// wget's take --name=value or the next word; a cluster of flags may end in
// one value letter whose value is the rest of the word or the next word.
var hostOptions = map[string]hostOptionSet{
	"curl": {flags: "sSfiIvG", values: "oXHdAem", long: map[string]bool{
		"silent": false, "show-error": false, "fail": false, "fail-with-body": false, "include": false,
		"head": false, "verbose": false, "get": false, "compressed": false,
		"output": true, "request": true, "header": true, "data": true, "data-raw": true, "data-urlencode": true,
		"json": true, "user-agent": true, "referer": true, "max-time": true, "connect-timeout": true,
		"retry": true,
	}},
	"wget": {flags: "qS", values: "OTUt", long: map[string]bool{
		"quiet": false, "no-verbose": false, "server-response": false, "spider": false,
		"output-document": true, "timeout": true, "header": true, "user-agent": true, "tries": true,
	}},
}

// proxyEnv are the variables in the gate's own environment that send curl
// or wget past the one host their rule names (a proxy), or make curl write
// a file no word of the line shows (SSLKEYLOGFILE): with any set, no curl /
// wget part gets a key (T3 review round 2). The chat's child keeps them.
var proxyEnv = []string{"http_proxy", "HTTP_PROXY", "https_proxy", "HTTPS_PROXY", "all_proxy", "ALL_PROXY",
	"SSLKEYLOGFILE"}

// hostEnv are every variable of the gate's own environment hostPartSafe
// reads: the config file places, then proxyEnv.
var hostEnv = append([]string{"CURL_HOME", "XDG_CONFIG_HOME", "WGETRC", "SYSTEM_WGETRC"}, proxyEnv...)

// wgetLead are the words a wget part may open with, in any order, before
// any other word: in that place each is wget's own option, never another
// option's value (T3 review round 1).
var wgetLead = []string{"--max-redirect=0", "--no-config"}

// hostHeader matches a word that may set the Host or HTTP/2 :authority
// header (-H 'Host: x', --header=HOST : x), in any case. Loose on purpose:
// a false hit costs a card.
var hostHeader = regexp.MustCompile(`(?i)(host|authority)\s*:`)

// hostRule is the host a curl or wget command's rule names and the index
// of its URL word (D5, D5a). Every option word must be in hostOptions,
// spelled as the tool reads it (T3 review round 3), and the word after a
// value option, whatever it looks like, is its value. Every other word is
// a URL, a bare "example.org" included, so exactly one is allowed, and it
// must be an http(s) URL on its scheme's default port to a host that is no
// local name or IP literal (ruledHost, as WebFetch), with no path segment
// an edit would card (sensitiveNames: wget saves under the last one). ok
// is false otherwise, and for:
//   - a "--" word anywhere: both read every later word as a URL (T3 review
//     round 1);
//   - wget without --max-redirect=0 among its leading words (wgetLead);
//   - a curl word besides the URL holding "@" (a value read from a file:
//     -d @f, -H @f, --data-urlencode n@f); the URL word is skipped by its
//     index, never by its text (T3 review rounds 1-2);
//   - a word besides the URL naming a Host or :authority header
//     (hostHeader), which sends the request to another site's name.
//
// named reports a wget part whose -O / --output-document was read as an
// option, never as another option's value.
func hostRule(prog string, words []string) (host string, at int, named, ok bool) {
	if slices.Contains(words[1:], "--") {
		return "", 0, false, false
	}
	lead := 1
	switch prog {
	case "curl":
		if len(words) > 1 && (words[1] == "-q" || words[1] == "--disable") {
			lead = 2
		}
	case "wget":
		for lead < len(words) && slices.Contains(wgetLead, words[lead]) {
			lead++
		}
		if !slices.Contains(words[1:lead], "--max-redirect=0") {
			return "", 0, false, false
		}
	}
	opts := hostOptions[prog]
	for i := lead; i < len(words); i++ {
		w := words[i]
		switch {
		case prog == "wget" && w == "-nv":
		case strings.HasPrefix(w, "--"):
			name, _, glued := strings.Cut(w[2:], "=")
			takes, known := opts.long[name]
			if !known || glued && (prog == "curl" || !takes) {
				return "", 0, false, false
			}
			named = named || name == "output-document"
			if takes && !glued {
				if i++; i == len(words) {
					return "", 0, false, false
				}
			}
		case len(w) > 1 && w[0] == '-':
			for k := 1; k < len(w); k++ {
				if strings.IndexByte(opts.flags, w[k]) >= 0 {
					continue
				}
				if strings.IndexByte(opts.values, w[k]) < 0 {
					return "", 0, false, false
				}
				named = named || prog == "wget" && w[k] == 'O'
				if k == len(w)-1 {
					if i++; i == len(words) {
						return "", 0, false, false
					}
				}
				break
			}
		default:
			if at != 0 {
				return "", 0, false, false
			}
			at = i
		}
	}
	if at == 0 {
		return "", 0, false, false
	}
	for i, w := range words[1:] {
		if i+1 != at && (prog == "curl" && strings.Contains(w, "@") || hostHeader.MatchString(w)) {
			return "", 0, false, false
		}
	}
	u, err := url.Parse(words[at])
	if err != nil {
		return "", 0, false, false
	}
	if host, ok = ruledHost(u); !ok {
		return "", 0, false, false
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if slices.ContainsFunc(sensitiveNames, func(name string) bool { return strings.EqualFold(seg, name) }) {
			return "", 0, false, false
		}
	}
	return host, at, named, true
}

// hostPartSafe reports a curl or wget part the gate may offer its host
// rule for, past hostRule (T3 review round 1):
//   - no proxyEnv variable is set in the gate's own environment (T3
//     review round 2);
//   - no word besides the URL names a place an edit would card
//     (sensitive: .git, .claude, .mcp.json … in any spelling, through
//     links);
//   - a wget part without -O (named) saves the URL's last segment, or
//     index.html, in the part's folder: that name is placed as an -O word
//     is (locate, through links, protected-aware), must land in the chat's
//     folders (inScope), be no sensitive name, and be absent. A name
//     already there gets the card: wget would write name.1 (a name no word
//     shows) or, with -c / -N, write through the old file (T3 review
//     round 2);
//   - curl carries -q / --disable as its first word or finds no curlrc
//     ($CURL_HOME/.curlrc, $XDG_CONFIG_HOME/curlrc, ~/.config/curlrc,
//     ~/.curlrc); wget carries --no-config among its leading words or
//     WGETRC and SYSTEM_WGETRC are unset and ~/.wgetrc absent. With no
//     home (HOME unset) only -q / --disable or --no-config pass: both
//     tools then read the password database's home (#2874 review). Each
//     candidate is looked up through the protected-aware walk (mayExist). Such a file can turn on
//     redirects, recursion or a proxy no word of the line shows. The gate
//     reads its own environment: a variable the chat's shell sets apart
//     from it is a limit, as for GREP_OPTIONS.
func (b *BuiltinContext) hostPartSafe(p bashPart) bool {
	if slices.ContainsFunc(proxyEnv, func(v string) bool { return os.Getenv(v) != "" }) {
		return false
	}
	for i, w := range p.words[1:] {
		if i+1 == p.url {
			continue
		}
		cands, ok := pathCandidates(w)
		if !ok {
			return false
		}
		for _, cand := range cands {
			if b.sensitive(b.locateIn(cand, p.dir)) {
				return false
			}
		}
	}
	home := b.home()
	switch p.words[0] {
	case "curl":
		if p.words[1] == "-q" || p.words[1] == "--disable" {
			return true
		}
		var files []string
		for _, v := range []string{"CURL_HOME", "XDG_CONFIG_HOME"} {
			d := os.Getenv(v)
			if hasDotDot(d) {
				return false // curl follows a link before "..", a lexical join folds it away
			}
			if d != "" {
				files = append(files, filepath.Join(d, ".curlrc"), filepath.Join(d, "curlrc"))
			}
		}
		if home == "" {
			return false // curl falls back to the password database's home
		}
		files = append(files, filepath.Join(home, ".config", "curlrc"), filepath.Join(home, ".curlrc"))
		return !slices.ContainsFunc(files, b.mayExist)
	case "wget":
		if !p.named {
			// wget names the file from the URL as written, not decoded
			// (a%2Fb saves a%2Fb): a "%" leaves the name unknown (T3 review
			// round 4).
			if strings.Contains(p.words[p.url], "%") {
				return false
			}
			name := "index.html"
			if u, err := url.Parse(p.words[p.url]); err == nil && u.Path != "" && !strings.HasSuffix(u.Path, "/") {
				name = u.Path[strings.LastIndex(u.Path, "/")+1:]
			}
			s := b.locateIn(name, p.dir)
			if s.err != nil || !b.inScope(s.resolved) || b.sensitive(s) || b.mayExist(s.lexical) {
				return false
			}
		}
		lead := p.words[1:]
		for i, w := range lead {
			if !slices.Contains(wgetLead, w) {
				lead = lead[:i]
				break
			}
		}
		if slices.Contains(lead, "--no-config") {
			return true
		}
		for _, v := range []string{"WGETRC", "SYSTEM_WGETRC"} {
			if _, set := os.LookupEnv(v); set {
				return false
			}
		}
		// With no home wget too falls back to the password database's.
		return home != "" && !b.mayExist(filepath.Join(home, ".wgetrc"))
	}
	return true
}

// mayExist reports a path the gate cannot show absent: a relative one (it
// would be read from a folder the gate does not know), one the
// protected-aware walk refuses (locate: a protected folder, through a
// link too, is never touched; a dangling link), or one whose walked
// spelling exists or cannot be looked up for any reason but absence. A
// false hit costs a card (T3 review round 2).
func (b *BuiltinContext) mayExist(p string) bool {
	if !filepath.IsAbs(p) {
		return true
	}
	s := b.locate(p)
	if s.err != nil {
		return true
	}
	_, err := os.Lstat(s.resolved)
	return !errors.Is(err, fs.ErrNotExist)
}

// readOnlyPrograms are the rule patterns whose commands only read files:
// they change nothing a later part of the line could see (D8), and Read
// rules reach them (D4, #2874 T2).
var readOnlyPrograms = map[string]bool{
	"ls": true, "cat": true, "head": true, "tail": true, "wc": true, "grep": true, "stat": true, "file": true,
	"du": true, "diff": true,
	"git log": true, "git show": true, "git diff": true, "git status": true, "git blame": true, "git grep": true,
}

// isReadOnly reports a rule pattern whose commands only read files.
func isReadOnly(pattern string) bool { return readOnlyPrograms[pattern] }

// nonWriters change no file and are no read-only program for D4: D8 does
// not count them as writers.
var nonWriters = map[string]bool{"echo": true, "pwd": true, "which": true, "date": true, "df": true}

// canWrite reports a part D8 counts as changing files: not read-only and
// not a nonWriter. A read-only git pattern given an option that writes a
// file or runs a program (--output, git grep -O) never becomes a part:
// refusesOption keeps it off a rule (#2874 T3).
func canWrite(p bashPart) bool {
	return !isReadOnly(p.pattern) && !nonWriters[p.pattern]
}

// longOptionPrefix reports a word GNU-style option parsing reads as opt:
// opt or an abbreviation of it down to three bytes ("--o"), with or
// without "=value" (an ambiguous abbreviation only loses Allow always).
func longOptionPrefix(w, opt string) bool {
	name, _, _ := strings.Cut(w, "=")
	return len(name) >= len("--x") && strings.HasPrefix(opt, name)
}

// shortCluster reports a single-dash word holding the short option letter
// anywhere in it (-f, -bf, -flist): a cluster or a glued value may hide it,
// and counting both only loses Allow always.
func shortCluster(w string, letter byte) bool {
	return len(w) > 1 && w[0] == '-' && w[1] != '-' && strings.IndexByte(w[1:], letter) >= 0
}

// writerBesidePath reports a line of several parts where one part can
// change files (canWrite) and another part takes arguments (D8, ask
// #2442): the first may move or relink a file the second reads after the
// gate placed it, so no rule covers the line.
func writerBesidePath(parts []bashPart) bool {
	for i, w := range parts {
		if !canWrite(w) {
			continue
		}
		for j, p := range parts {
			if j != i && hasArguments(p.words) {
				return true
			}
		}
	}
	return false
}

// headTailCount is a head/tail count glued to its option or alone: -5,
// -n5, -c10.
var headTailCount = regexp.MustCompile(`^-[nc]?[0-9]+$`)

// hasArguments reports a command with any word after its program (and
// after a subcommand program's subcommand): which option takes a file is
// not guessed (grep -f5, git diff -O5, du -X5 all name one). The one
// exemption is a head/tail count (-5, -n5, -n 5, -c10, -c 10), so
// "go test ./... 2>&1 | tail -5" stays ruled.
func hasArguments(words []string) bool {
	start := 1
	if subcommandPrograms[words[0]] {
		start = 2
	}
	rest := words[min(start, len(words)):]
	if words[0] != "head" && words[0] != "tail" {
		return len(rest) > 0
	}
	for i := 0; i < len(rest); i++ {
		switch {
		case headTailCount.MatchString(rest[i]):
		case (rest[i] == "-n" || rest[i] == "-c") && i+1 < len(rest) && isDigits(rest[i+1]):
			i++
		default:
			return true
		}
	}
	return false
}

// isDigits reports a non-empty word of ASCII digits only.
func isDigits(w string) bool {
	return w != "" && strings.Trim(w, "0123456789") == ""
}

// pipeFilters are the programs a part after a "|" may be ruled for: ones
// that only read their input and write their output, taking nothing from
// stdin as code, config, a URL or a file list and writing no file (so not
// sort -o, uniq's output operand, rg --pre, tar -T -, curl -K -).
var pipeFilters = map[string]bool{"cat": true, "head": true, "tail": true, "wc": true, "grep": true, "jq": true}

// unruledOption reports an option that keeps prog off a rule:
//   - one by which prog reads a list of file names from a file or stdin,
//     names no word of the line carries, so bashPathsInScope could never
//     place them: --files0-from (GNU sort, wc, du), file's -f / --files-from;
//   - file's -C / --compile, which writes a compiled magic file, and
//     -m / -M / --magic-file, whose value is a colon-separated list of
//     magic files, each read with a compiled ".mgc" beside it;
//   - jq's --run-tests, which reads jq programs from its input;
//   - tail's -F and --follow (any value): following by name reopens the
//     file, so one swapped for a link after the check is read too.
//
// Long options count in any abbreviation down to three bytes, short ones
// anywhere in a cluster (-bf, -flist, -bC). Every word is scanned, "--"
// included: it may be an option's value (sort -T --, file -m --), and
// getopt goes on parsing options after it.
func unruledOption(prog, w string) bool {
	switch prog {
	case "sort", "wc", "du":
		return longOptionPrefix(w, "--files0-from")
	case "file":
		return longOptionPrefix(w, "--files-from") || shortCluster(w, 'f') ||
			longOptionPrefix(w, "--compile") || shortCluster(w, 'C') ||
			longOptionPrefix(w, "--magic-file") || shortCluster(w, 'm') || shortCluster(w, 'M') ||
			longOptionPrefix(w, "--preserve-date") || shortCluster(w, 'p')
	case "jq":
		return longOptionPrefix(w, "--run-tests")
	case "tail":
		return shortCluster(w, 'F') || longOptionPrefix(w, "--follow")
	case "grep":
		// ugrep (Claude Code's grep): --config[=FILE] and ---FILE load
		// options from a file, --save-config writes one.
		return longOptionPrefix(w, "--config") || longOptionPrefix(w, "--save-config") || strings.HasPrefix(w, "---")
	}
	return false
}

// neverRuledSub are program + subcommand pairs that run arbitrary code.
var neverRuledSub = map[string]bool{"go run": true}

// subcommandWord is a subcommand a rule may name ("log", "test"): no file
// name ("swift x.swift" runs a script).
var subcommandWord = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// unplainChars are characters a rule-matching command line may not carry
// anywhere, quoted or not: expansions, globs, escapes, separators. Such a
// line gets the card every time. It is the set shellread.Simple's allowlist
// refuses outside plain quotes; this belt over it, defence in depth, also
// refuses them inside quotes (a literal "a;b" only loses Allow always).
const unplainChars = "$`\\\n~*?[]{}();&|<>#!"

// sensitiveNames are files and folders an edit in them can make code run
// (git hooks and config, Claude Code and editor settings, MCP servers):
// an edit there always gets the card, never Allow always, never a rule (R3).
var sensitiveNames = []string{".git", ".claude", ".mcp.json", ".vscode", ".idea"}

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
	if noCardTools[c.Tool] {
		return Decision{Verdict: Allow, Reason: "needs no card"}
	}
	switch c.Tool {
	case "BashOutput", "KillShell":
		return Decision{Verdict: Ask, Reason: c.Tool + " acts on a running command"}
	case "WebFetch":
		return p.Builtin.decideFetch(c)
	case "Skill":
		return p.Builtin.decideSkill(c)
	case "Read", "Grep", "Glob", "LS", "Edit", "Write", "NotebookEdit", "Bash":
	default:
		return deny("%s is not available in this chat", c.Tool)
	}
	// A path tool: a copy per decision, its secret list carrying where each
	// secret's symlinks lead now (a link made after start is seen), walked
	// with the same scoped permission the decision uses (R-I).
	bc := *p.Builtin
	bc.memo = &decisionMemo{homes: bc.homes(), dirs: map[string]string{}}
	bc.Secrets = chatsandbox.WithAliases(bc.secrets(), bc.homes(), bc.trusted()...)
	b := &bc
	switch c.Tool {
	case "Read", "Grep", "Glob", "LS":
		return b.decideRead(c)
	case "Edit", "Write", "NotebookEdit":
		return b.decideEdit(c)
	}
	return b.decideBash(c)
}

func (b *BuiltinContext) home() string {
	if b.Home != "" {
		return b.Home
	}
	h, _ := os.UserHomeDir()
	return h
}

// homes are the folders whose protected places are never touched.
func (b *BuiltinContext) homes() []string {
	if b.memo != nil && b.memo.homes != nil {
		return b.memo.homes
	}
	homes := chatsandbox.AccountHomes()
	if h := b.home(); h != "" && !slices.Contains(homes, h) {
		homes = append(homes, h)
	}
	return homes
}

func (b *BuiltinContext) secrets() []chatsandbox.SecretPath {
	if b.Secrets != nil {
		return b.Secrets
	}
	return chatsandbox.SecretPaths
}

var (
	errUnplaced  = errors.New("cannot be placed: use an absolute path")
	errTildeUser = errors.New("names another user's home")
)

// spot is a model-named path placed for a decision: lexical is the
// spelling as written (cleaned, firmlink folded), resolved the walked one
// ("" when err is set).
type spot struct {
	lexical, resolved string
	err               error
}

// locate places raw: "~" and "~/" expand by prefix only, "~user" is
// refused (errTildeUser), a relative path joins the chat's folder. A path
// in a macOS-protected folder is refused lexically before any file is
// touched (chatsandbox.ErrProtected) unless it lies in the chat's own
// trusted folders (a workbench under ~/Documents: the chat already works
// there); otherwise it is walked through its symlinks (chatsandbox.Walk),
// which may enter those trusted folders only.
func (b *BuiltinContext) locate(raw string) spot {
	if raw == "" {
		return spot{err: errUnplaced}
	}
	home := b.home()
	if strings.HasPrefix(raw, "~") && raw != "~" && !strings.HasPrefix(raw, "~/") {
		return spot{err: errTildeUser}
	}
	if strings.HasPrefix(raw, "~") && home == "" {
		return spot{err: errUnplaced}
	}
	p := chatsandbox.ExpandHome(raw, home)
	if !filepath.IsAbs(p) {
		if !filepath.IsAbs(b.Cwd) {
			return spot{err: errUnplaced}
		}
		p = strings.TrimSuffix(b.Cwd, "/") + "/" + p
	}
	s := spot{lexical: chatsandbox.Lexical(p)}
	if b.untouchable(s.lexical) {
		s.err = chatsandbox.ErrProtected
		return s
	}
	s.resolved, s.err = chatsandbox.Walk(p, b.homes(), b.trusted()...)
	return s
}

// untouchable reports a path the gate must not touch: a protected (TCC)
// one, unless it lies in a trusted folder that opens it. Only a trusted
// folder lying inside a protected folder does; a home or "/" as the chat's
// folder opens nothing (R-I).
func (b *BuiltinContext) untouchable(p string) bool {
	return chatsandbox.Protected(p, b.homes()) && !slices.ContainsFunc(chatsandbox.Exempt(b.trusted(), b.homes()), func(t string) bool {
		return chatsandbox.Within(p, t, false)
	})
}

// trusted are the chat's own folders, cleaned: its cwd, its own folder and
// its workbench.
func (b *BuiltinContext) trusted() []string {
	var out []string
	for _, d := range []string{b.Cwd, b.OwnWorkDir, b.WorkbenchFolder} {
		if filepath.IsAbs(d) {
			out = append(out, chatsandbox.Lexical(d))
		}
	}
	return out
}

// resolveDir is a trusted folder (the chat's cwd, its own folder, the
// workbench) walked through its symlinks.
func (b *BuiltinContext) resolveDir(dir string) string {
	if dir == "" {
		return ""
	}
	if b.memo != nil {
		if r, ok := b.memo.dirs[dir]; ok {
			return r
		}
	}
	r := chatsandbox.Resolve(dir, b.homes(), dir)
	if b.memo != nil {
		b.memo.dirs[dir] = r
	}
	return r
}

// within reports whether the resolved p lies in a trusted folder (either
// of its spellings), case-sensitively: it grants, so it never widens.
func (b *BuiltinContext) within(p, dir string) bool {
	if dir == "" || p == "" {
		return false
	}
	return chatsandbox.Within(p, filepath.Clean(dir), false) || chatsandbox.Within(p, b.resolveDir(dir), false)
}

// inScope reports a resolved path inside the chat's folder, its own
// folder or its workbench.
func (b *BuiltinContext) inScope(p string) bool {
	return b.within(p, b.Cwd) || b.within(p, b.OwnWorkDir) || b.within(p, b.WorkbenchFolder)
}

// isSecret reports a secret under either spelling of s, the chat's own
// chat-work folder excepted (a spelling inside it is skipped, so a symlink
// there pointing out is still caught by its resolved spelling).
func (b *BuiltinContext) isSecret(s spot) bool {
	for _, p := range []string{s.lexical, s.resolved} {
		if p == "" || b.within(p, b.OwnWorkDir) {
			continue
		}
		if _, ok := chatsandbox.MatchSecret(b.secrets(), p); ok {
			return true
		}
	}
	return false
}

// holdsSecret reports a folder (either spelling) that contains a secret,
// the chat's own folder excepted.
func (b *BuiltinContext) holdsSecret(s spot) bool {
	for _, p := range []string{s.lexical, s.resolved} {
		if p == "" || b.within(p, b.OwnWorkDir) {
			continue
		}
		if _, ok := chatsandbox.ContainsSecret(b.secrets(), p); ok {
			return true
		}
	}
	return false
}

// alwaysOffered reports whether a resolved folder may carry an Allow
// always: never "/", a folder directly under it, a home, a protected
// folder or a folder holding a secret — one press never opens a whole home
// or volume.
func (b *BuiltinContext) alwaysOffered(dir string) bool {
	d := filepath.Clean(dir)
	if d == "/" || filepath.Dir(d) == "/" {
		return false
	}
	var trusted []string
	for _, t := range b.trusted() {
		trusted = append(trusted, t, b.resolveDir(t))
	}
	if chatsandbox.Protected(d, b.homes()) && !slices.ContainsFunc(chatsandbox.Exempt(trusted, b.homes()), func(t string) bool {
		return chatsandbox.Within(d, t, false)
	}) {
		return false
	}
	for _, h := range b.homes() {
		if strings.EqualFold(d, filepath.Clean(h)) || strings.EqualFold(d, b.resolveDir(h)) {
			return false
		}
	}
	_, holds := chatsandbox.ContainsSecret(b.secrets(), d)
	return !holds
}

// ruleCovers reports whether one of the owner's folder rules for tool holds
// the resolved path p. The stored folder was resolved when the owner
// pressed; it is compared as stored, never walked again, so a folder later
// replaced by a symlink widens nothing (C4).
func (b *BuiltinContext) ruleCovers(tool, p string) bool {
	for _, r := range b.Rules {
		if r.Tool == tool && filepath.IsAbs(r.Pattern) && chatsandbox.Within(p, filepath.Clean(r.Pattern), false) {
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
	for _, h := range []string{b.home(), b.resolveDir(b.home())} {
		if h != "" && chatsandbox.Within(p, h, false) {
			return "~" + strings.TrimPrefix(p, strings.TrimSuffix(h, "/"))
		}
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
// path searches the chat's folder; a Glob pattern's fixed leading folders
// are a root of their own (they may be a symlink out of the search root).
// noAlways is set for a Glob whose ".." follows a wildcard: where it
// lands cannot be placed.
func readPaths(c Call, in fields) (roots []readRoot, noAlways bool, err error) {
	switch c.Tool {
	case "Read":
		p, ok, err := in.str("file_path")
		if err != nil || !ok {
			return nil, false, fmt.Errorf("no file_path")
		}
		return []readRoot{{path: p}}, false, nil
	case "LS":
		p, ok, err := in.str("path")
		if err != nil || !ok {
			return nil, false, fmt.Errorf("no path")
		}
		return []readRoot{{path: p, root: true}}, false, nil
	}
	p, ok, err := in.str("path")
	if err != nil {
		return nil, false, err
	}
	if !ok || p == "" {
		p = "."
	}
	roots = []readRoot{{path: p, root: true}}
	if c.Tool == "Glob" {
		pattern, _, err := in.str("pattern")
		if err != nil {
			return nil, false, err
		}
		prefix, literal, dotDotAfterWildcard := globPrefix(pattern, p)
		if prefix != p {
			// A pattern with no wildcard names one path: checked whole,
			// its folder carries the rule.
			roots = append(roots, readRoot{path: prefix, root: !literal})
		}
		noAlways = dotDotAfterWildcard
	}
	return roots, noAlways, nil
}

// globPrefix is a pattern's leading folders before its first wildcard —
// or, with no wildcard, the whole literal path (literal) — joined to base
// when relative (kept unclean, so a ".." is walked), and whether a ".."
// comes after a wildcard.
func globPrefix(pattern, base string) (prefix string, literal, dotDotAfterWildcard bool) {
	parts := strings.Split(pattern, "/")
	i := 0
	for i < len(parts) && !strings.ContainsAny(parts[i], "*?[{") {
		i++
	}
	literal = i == len(parts)
	dotDotAfterWildcard = slices.Contains(parts[i:], "..")
	prefix = strings.Join(parts[:i], "/")
	switch {
	case prefix == "" && strings.HasPrefix(pattern, "/"):
		return "/", literal, dotDotAfterWildcard
	case prefix == "":
		return base, false, dotDotAfterWildcard
	case filepath.IsAbs(prefix) || strings.HasPrefix(prefix, "~"):
		return prefix, literal, dotDotAfterWildcard
	}
	return strings.TrimSuffix(base, "/") + "/" + prefix, literal, dotDotAfterWildcard
}

func (b *BuiltinContext) decideRead(c Call) Decision {
	in, err := parseObject(c.Input)
	if err != nil {
		return deny("%s input: %v", c.Tool, err)
	}
	roots, noAlways, err := readPaths(c, in)
	if err != nil {
		return deny("%s input: %v", c.Tool, err)
	}
	// Every path is placed and checked for a secret before anything else
	// decides: one secret among several paths denies the whole call. A
	// ".." anywhere is walked for the denials, then gets a card (R-B).
	spots := make([]spot, len(roots))
	for i, r := range roots {
		if hasDotDot(r.path) {
			noAlways = true
		}
		s := b.locate(r.path)
		switch {
		case errors.Is(s.err, errUnplaced) || errors.Is(s.err, errTildeUser):
			return deny("%s path %q %v", c.Tool, r.path, s.err)
		case b.isSecret(s):
			return deny("%s may not read %s: it holds credentials", c.Tool, r.path)
		case errors.Is(s.err, chatsandbox.ErrDangling):
			noAlways = true // a card: the owner sees the path
		case s.err != nil:
			return deny("%s may not read %s: %v", c.Tool, r.path, s.err)
		case hardLinked(s.resolved):
			// Another name of the file may be a secret the path lists
			// cannot see (a hard link to ~/.ssh/id_rsa): a card, as the
			// publish check refuses one (checkPublishEntry).
			noAlways = true
		}
		spots[i] = s
	}
	inside, covered := !noAlways, !noAlways // fixed here: a card for a dangling link or a ".."
	var scopes []string
	lexicalOK := true // each scope's spelling as written may carry a rule too (/etc is /private/etc)
	for i, r := range roots {
		s := spots[i]
		if s.err != nil {
			continue
		}
		if r.root && b.holdsSecret(s) {
			return credentialsReason(c.Tool + " of " + r.path)
		}
		if !b.within(s.resolved, b.Cwd) && !b.within(s.resolved, b.OwnWorkDir) {
			inside = false
		}
		if !b.ruleCovers("Read", s.resolved) {
			covered = false
		}
		// A Glob's fixed folders inside its search root add no scope of
		// their own: the root is the one folder the rule names.
		if c.Tool == "Glob" && i == 1 && spots[0].err == nil {
			if !chatsandbox.Within(s.resolved, spots[0].resolved, false) {
				noAlways = true // the rule would name one folder and read another
			}
			continue
		}
		scope, lexical := s.resolved, s.lexical
		if !r.root {
			scope, lexical = filepath.Dir(scope), filepath.Dir(lexical)
		}
		lexicalOK = lexicalOK && b.alwaysOffered(lexical)
		if !slices.Contains(scopes, scope) {
			scopes = append(scopes, scope)
		}
	}
	switch {
	case inside:
		return Decision{Verdict: Allow, Reason: "inside the chat's folder"}
	case covered:
		return Decision{Verdict: Allow, Reason: "the owner allowed reads there always"}
	}
	d := Decision{Verdict: Ask, Reason: c.Tool + " outside the chat's folder"}
	if !noAlways && lexicalOK && len(scopes) == 1 && b.alwaysOffered(scopes[0]) {
		d.AlwaysKey = AlwaysKey("Read", scopes[0])
		d.AlwaysKeys = []string{d.AlwaysKey}
		d.AlwaysLabel = "Allow reads in " + b.tildePath(scopes[0]) + " always"
	}
	return d
}

// hardLinked reports whether p is a regular file with more than one name.
func hardLinked(p string) bool {
	info, err := os.Lstat(p)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Nlink > 1
}

// isTrustedRoot reports dir is exactly one of the chat's trusted folders,
// as written or walked (case-sensitive: it grants a skip).
func (b *BuiltinContext) isTrustedRoot(dir string) bool {
	for _, t := range b.trusted() {
		if dir == t || dir == b.resolveDir(t) {
			return true
		}
	}
	return false
}

// sensitive reports whether an edit target has a component that can make
// code run when edited (sensitiveNames, case folded) anywhere in the whole
// path, whatever the trusted folder (a workbench at ~/.claude still cards
// its settings.json). The only part skipped is a session worktree's own
// .claude/worktrees/<name> prefix when that worktree is a trusted root, so
// files in the chat's worktree checkout are not all "assistant settings"
// (R-K, R-P).
func (b *BuiltinContext) sensitive(s spot) bool {
	for _, p := range []string{s.lexical, s.resolved} {
		if p == "" {
			continue
		}
		parts := strings.Split(p, "/")
		for i := 0; i < len(parts); i++ {
			part := parts[i]
			// A session worktree the chat works in (.claude/worktrees/<name>
			// is one of its trusted roots) is a checkout, not assistant
			// config: its ".claude" and "worktrees" are skipped, <name> and
			// everything below still checked (R-K, R-P). A sibling worktree
			// gets no skip.
			if strings.EqualFold(part, ".claude") && i+2 < len(parts) && strings.EqualFold(parts[i+1], "worktrees") &&
				b.isTrustedRoot(strings.Join(parts[:i+3], "/")) {
				i++
				continue
			}
			for _, name := range sensitiveNames {
				if strings.EqualFold(part, name) {
					return true
				}
			}
		}
	}
	return false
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
	s := b.locate(raw)
	switch {
	case errors.Is(s.err, errUnplaced) || errors.Is(s.err, errTildeUser):
		return deny("%s path %q %v", c.Tool, raw, s.err)
	case b.isSecret(s):
		return deny("%s may not write %s: it holds credentials", c.Tool, raw)
	case s.err != nil:
		return deny("%s may not write %s: %v", c.Tool, raw, s.err)
	case b.sensitive(s):
		return Decision{Verdict: Ask, Reason: c.Tool + " changes a file that can make code run (git hooks, editor or assistant settings)"}
	case hasDotDot(raw):
		return Decision{Verdict: Ask, Reason: c.Tool + " path climbs with \"..\": each edit needs the owner's OK"}
	case b.within(s.resolved, b.OwnWorkDir):
		return Decision{Verdict: Allow, Reason: "inside the chat's own folder"}
	case b.ruleCovers("Edit", s.resolved):
		return Decision{Verdict: Allow, Reason: "the owner allowed edits there always"}
	}
	d := Decision{Verdict: Ask, Reason: c.Tool + " changes a file"}
	if folder := b.resolveDir(b.WorkbenchFolder); folder != "" && b.within(s.resolved, b.WorkbenchFolder) && b.alwaysOffered(folder) {
		d.AlwaysKey = AlwaysKey("Edit", folder)
		d.AlwaysKeys = []string{d.AlwaysKey}
		d.AlwaysLabel = "Allow edits in " + filepath.Base(filepath.Clean(b.WorkbenchFolder)) + " always"
	}
	return d
}

// localHost reports a host no Allow always is offered for: an IP literal
// (loopback, private, link-local and public alike: a rule names a site) or
// a local name.
func localHost(host string) bool {
	if net.ParseIP(host) != nil || numericHost(host) {
		return true
	}
	return host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") ||
		strings.HasSuffix(host, ".internal") || !strings.Contains(host, ".")
}

// numericHost reports a host the resolver may read as an address although
// net.ParseIP does not (inet_aton forms: 127.1, 2130706433, 0x7f.0.0.1).
func numericHost(host string) bool {
	// inet_aton's forms: every label decimal, octal (leading 0) or hex
	// (0x…). One named label makes it a name (0xdocs.example.com) (R-M).
	for _, part := range strings.Split(strings.TrimSuffix(host, "."), ".") {
		digits := "0123456789"
		if hex, ok := strings.CutPrefix(part, "0x"); ok {
			part, digits = hex, "0123456789abcdef"
		} else if part == "" {
			return false
		}
		if strings.Trim(part, digits) != "" {
			return false
		}
	}
	return true
}

// webSchemes are the URL schemes WebFetch, curl and wget are ruled for.
var webSchemes = map[string]bool{"http": true, "https": true}

// ruledHost is the host a per-host rule names for u (WebFetch, curl,
// wget): its host name through idna, lowercased, "" when idna refuses it.
// ruled is false for a scheme other than http(s), no host, a port other
// than the scheme's default, an IP literal or a local name.
func ruledHost(u *url.URL) (host string, ruled bool) {
	if !webSchemes[u.Scheme] || u.Hostname() == "" {
		return "", false
	}
	host, err := idna.Lookup.ToASCII(strings.TrimSuffix(u.Hostname(), "."))
	if err != nil {
		return "", false
	}
	host = strings.ToLower(host)
	// A rule covers the scheme's default port only.
	defaultPort := u.Port() == ""
	if !defaultPort {
		std, err := net.LookupPort("tcp", u.Scheme)
		defaultPort = err == nil && u.Port() == strconv.Itoa(std)
	}
	return host, defaultPort && !localHost(host)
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
	if err != nil || !webSchemes[u.Scheme] || u.Hostname() == "" {
		return deny("WebFetch url %q is not an http(s) address", raw)
	}
	host, ruled := ruledHost(u)
	if host == "" {
		return Decision{Verdict: Ask, Reason: "WebFetch sends a request to " + u.Hostname()}
	}
	if ruled && b.hasRule("WebFetch", host) {
		return Decision{Verdict: Allow, Reason: "the owner allowed " + host + " always"}
	}
	d := Decision{Verdict: Ask, Reason: "WebFetch sends a request to " + u.Host}
	if ruled {
		d.AlwaysKey = AlwaysKey("WebFetch", host)
		d.AlwaysKeys = []string{d.AlwaysKey}
		d.AlwaysLabel = "Allow " + host + " always"
	}
	return d
}

// decideSkill asks before a skill becomes active: the card names the skill
// and warns that its own allowed tools then run without a card. An owner
// rule keys on the skill name exactly as the model sent it, so Allow always
// for one skill never covers another (ask #2119).
func (b *BuiltinContext) decideSkill(c Call) Decision {
	in, err := parseObject(c.Input)
	if err != nil {
		return deny("Skill input: %v", err)
	}
	name, ok, err := in.str("skill")
	if err != nil || !ok || strings.TrimSpace(name) == "" {
		return deny("Skill has no skill name")
	}
	if b.hasRule("Skill", name) {
		return Decision{Verdict: Allow, Reason: "the owner allowed skill " + name + " always"}
	}
	key := AlwaysKey("Skill", name)
	return Decision{
		Verdict:     Ask,
		Reason:      "runs the skill “" + name + "”. " + SkillCardWarning,
		AlwaysKey:   key,
		AlwaysKeys:  []string{key},
		AlwaysLabel: "Allow skill “" + name + "” always",
	}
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
	run, secret, ok := b.browserCall(line)
	if secret {
		return credentialsReason("the command")
	}
	if ok {
		d := Decision{Verdict: Allow, Reason: "drives the chat's own browser, under the owner's browser grant"}
		if run != line {
			if d.UpdatedInput, err = withCommand(in, run); err != nil {
				return deny("Bash input: %v", err)
			}
		}
		return d
	}
	if b.overCandidateBudget(line) {
		if b.mentionsSecret(line) {
			return credentialsReason("the command")
		}
		return Decision{Verdict: Ask, Reason: "not one plain command a rule may cover: each run needs the owner's OK"}
	}
	if b.bashTouchesSecrets(line) {
		return credentialsReason("the command")
	}
	// bashTouchesSecrets placed relative words in the chat's folder; the
	// parts after a leading cd read them from the cd folder. Checked before
	// a shape refusal, so such a line still gets the credentials card.
	if b.cdPlacedSecret(line) {
		return credentialsReason("the command")
	}
	parts, ok := b.bashRules(line)
	if !ok {
		return Decision{Verdict: Ask, Reason: "not one plain command a rule may cover: each run needs the owner's OK"}
	}
	if writerBesidePath(parts) {
		return Decision{Verdict: Ask, Reason: "not one plain command a rule may cover: an earlier part may change what a later path points to, so each run needs the owner's OK"}
	}
	for _, p := range parts {
		words := p.words
		if p.url > 0 { // a ruled host's URL is no path of the Mac's
			words = slices.Delete(slices.Clone(words), p.url, p.url+1)
		}
		inside, viaRead := b.bashPathsInScope(words, p.dir, readsOnly(p))
		if !inside {
			return Decision{Verdict: Ask, Reason: "names a path outside the chat's folders: each run needs the owner's OK"}
		}
		if p.url > 0 && !b.hostPartSafe(p) {
			return Decision{Verdict: Ask, Reason: "may write a protected file or read a config file the line does not show: each run needs the owner's OK"}
		}
		if viaRead && (slices.ContainsFunc(p.words[1:], func(w string) bool { return walkOption(p.words[0], w) }) ||
			b.diffNotFiles(p) || b.gitPastRule(p)) {
			return Decision{Verdict: Ask, Reason: "may read past the folder an owner Read rule covers: each run needs the owner's OK"}
		}
	}
	var patterns, missing []string
	label := ""
	for _, p := range parts {
		if slices.Contains(patterns, p.pattern) {
			continue
		}
		patterns = append(patterns, p.pattern)
		if !b.hasRule("Bash", p.pattern) {
			missing = append(missing, p.pattern)
			label = p.label
		}
	}
	if len(missing) == 0 {
		return Decision{Verdict: Allow, Reason: "the owner allowed " + quotedList(patterns) + " always"}
	}
	keys := make([]string, len(missing))
	for i, pattern := range missing {
		keys[i] = AlwaysKey("Bash", pattern)
	}
	if len(missing) > 1 {
		label = "Allow always " + quotedList(missing)
	}
	return Decision{Verdict: Ask, Reason: "runs a command", AlwaysKey: keys[0], AlwaysKeys: keys, AlwaysLabel: label}
}

// maxOptionWord is the longest single-dash word a ruled line may carry:
// pathCandidates gives every tail of such a word, quadratic in its length.
const maxOptionWord = 1024

// maxLineCandidates caps the path candidates of a whole line, as any one
// reading sees its words: each candidate is placed and walked (locate) by
// several checks, so many words under maxOptionWord would still cost
// seconds.
const maxLineCandidates = 1024

// overCandidateBudget reports a line that one of the gate's readings of its
// words (split on blanks; per part as SplitWords, else on blanks, which is
// also what shellread.Split gives; per part as plainWords) gives more than
// maxLineCandidates path candidates, or a single-dash word past
// maxOptionWord. Such a line gets the card before any candidate is placed,
// so every later check stays bounded whatever words it reads.
func (b *BuiltinContext) overCandidateBudget(line string) bool {
	readings := [][]string{strings.Fields(line), nil, nil}
	for _, sp := range shellread.SplitCommands(line) {
		words, ok := shellread.SplitWords(sp.Text)
		if !ok {
			words = strings.Fields(sp.Text)
		}
		readings[1] = append(readings[1], words...)
		if plain, ok := b.plainWords(sp.Text); ok {
			readings[2] = append(readings[2], plain...)
		}
	}
	for _, words := range readings {
		n := 0
		for _, w := range words {
			cands, ok := pathCandidates(w)
			if n += len(cands); !ok || n > maxLineCandidates {
				return true
			}
		}
	}
	return false
}

// quotedList is “a”, “b”: the patterns a Bash card or reason names.
func quotedList(patterns []string) string {
	quoted := make([]string, len(patterns))
	for i, p := range patterns {
		quoted[i] = "“" + p + "”"
	}
	return strings.Join(quoted, ", ")
}

// maxBashParts is the most commands one line a rule may cover can hold.
const maxBashParts = 8

// nullRedirects are the redirects a rule-matching line may carry, each as a
// whole word outside quotes (D3): they discard or merge output and name no
// file of the Mac's.
var nullRedirects = []string{"2>/dev/null", ">/dev/null", "1>/dev/null", "2>&1"}

// bashPart is one command of a line a rule may cover: its rule pattern, the
// button label for that rule alone, its words, the folder its relative
// words are placed against ("" = the chat's folder), and for curl / wget
// the index in words of the one URL its host rule names (0 = none).
type bashPart struct {
	pattern, label string
	words          []string
	dir            string
	url            int
	// named: a wget part names its output file (-O), so it never writes
	// the URL's default name (hostRule).
	named bool
}

// bashRules reads a line as commands joined by && || ; | (D1), each of
// which a rule may cover. ok is false when any part is not one: a newline
// separator, an empty part, more than maxBashParts parts, a comment (the
// splitter drops it, so the belt would never see it), a part after a pipe
// whose program is not in pipeFilters (anything else there — git apply,
// curl -K -, tar -T -, zip -@, wget -i - — would take what the pipe feeds
// it as code, config, a URL list or a file list), or a part failing the single-command checks: after its
// nullRedirects are dropped and a leading "~" cut for the check (D3; kept,
// so the belt refuses it, when the home is not an absolute path), the
// unplainChars belt (which refuses a separator inside quotes too),
// shellread.Simple and bashPartRule. A leading cd is consumed instead
// (cdFolder, D2): it is no part and no rule key, the later parts carry its
// folder as their dir, and when only a Read rule covers that folder every
// later part must be readsOnly. After it every separator is && or | (a
// failed cd skips only the && list it heads: a later ; or || part would
// run in the chat's folder, where the gate did not place it). Any other cd
// is refused.
func (b *BuiltinContext) bashRules(line string) (parts []bashPart, ok bool) {
	if strings.ContainsRune(line, '#') {
		return nil, false
	}
	split := shellread.SplitCommands(line)
	if len(split) > maxBashParts {
		return nil, false
	}
	dir, outside := "", false
	for i, sp := range split {
		if sp.Sep == "\n" || strings.TrimSpace(sp.Text) == "" {
			return nil, false
		}
		if dir != "" && sp.Sep != "&&" && sp.Sep != "|" {
			return nil, false
		}
		words, ok := b.plainWords(sp.Text)
		if !ok {
			return nil, false
		}
		if sp.Sep == "|" && !pipeFilters[words[0]] {
			return nil, false
		}
		if words[0] == "cd" {
			if i != 0 || len(split) < 2 || split[1].Sep != "&&" {
				return nil, false
			}
			if dir, outside, ok = b.cdFolder(words); !ok {
				return nil, false
			}
			continue
		}
		part, ok := bashPartRule(words)
		if !ok {
			return nil, false
		}
		part.dir = dir
		if outside && !readsOnly(part) {
			return nil, false
		}
		parts = append(parts, part)
	}
	return parts, true
}

// plainWords is one part's words as the rule checks read them: the
// nullRedirects dropped and a leading "~" cut (checkedPartWords), the
// unplainChars belt, shellread.Simple reading the same words the check saw,
// then the chat's home put back (withHome). ok is false for a part that
// fails any of these.
func (b *BuiltinContext) plainWords(text string) ([]string, bool) {
	raw, tilde := checkedPartWords(text, filepath.IsAbs(b.home()))
	checked := strings.Join(raw, " ")
	if strings.ContainsAny(checked, unplainChars) {
		return nil, false
	}
	cmd, ok := shellread.Simple(checked)
	if !ok || len(cmd.Words) == 0 || len(cmd.Words) != len(raw) {
		return nil, false // the reader saw other words than the check
	}
	return b.withHome(cmd.Words, tilde), true
}

// cdFolder places the operand of a leading "cd <dir> &&" (D2): exactly one
// word, no option, not "-" and no ".." (bash's cd reads ".." logically,
// after a symlink, the gate physically), placed against the chat's folder
// and walked through its symlinks. The folder must exist as a folder now:
// a failed cd would leave later parts in the chat's folder. ok is false
// unless it is inside the chat's folders or under an owner Read rule
// (readRuleCovers); outside is true for the latter. dir is the walked folder, as the
// shell's later parts open relative paths from it. The cd part writes
// nothing and runs before every later part, so no part of the line can
// change what its operand names before it runs: it is no writer and its
// operand no argument for D8 (writerBesidePath never sees it). A relative
// or empty PATH entry (relativePATH) refuses every cd.
func (b *BuiltinContext) cdFolder(words []string) (dir string, outside, ok bool) {
	if len(words) != 2 || strings.HasPrefix(words[1], "-") || hasDotDot(words[1]) || relativePATH() {
		return "", false, false
	}
	s := b.locate(words[1])
	if s.err != nil {
		return "", false, false
	}
	if info, err := os.Stat(s.resolved); err != nil || !info.IsDir() {
		return "", false, false
	}
	switch {
	case b.inScope(s.resolved):
		return s.resolved, false, true
	case b.readRuleCovers(words[1], s):
		return s.resolved, true, true
	}
	return "", false, false
}

// relativePATH reports an empty or relative entry in the gate's own PATH
// or in the rich PATH the chat's child is built from (childPATH; an empty
// PATH is one empty entry): after a cd a bare program name ("ls") may then
// run a file in the cd folder. The launchers already hand a gated child only
// the absolute entries (claude.AbsolutePATH); this is the belt if one ever
// does not.
func relativePATH() bool {
	for _, path := range []string{os.Getenv("PATH"), childPATH()} {
		if slices.ContainsFunc(strings.Split(path, ":"), func(d string) bool { return !filepath.IsAbs(d) }) {
			return true
		}
	}
	return false
}

// childPATH is the PATH the chat's child is built from; a variable so tests
// pin it (the real one reads the owner's login shell once per process).
var childPATH = gatedChildPATH

// gatedChildPATH joins the PATH of every harness whose chat child this gate
// answers for (harness.GatedChild). With none registered it is empty, which
// relativePATH reports: the gate then trusts no bare program name.
func gatedChildPATH() string {
	var paths []string
	for _, h := range harness.With[harness.GatedChild]() {
		g, _ := harness.As[harness.GatedChild](h)
		paths = append(paths, g.GatedChildPATH())
	}
	return strings.Join(paths, ":")
}

// readsOnly reports a part Read rules reach (D4): a read-only program
// given no option that writes a file or runs one (canWrite). A git log
// --output part loses the reach for all its words.
func readsOnly(p bashPart) bool { return isReadOnly(p.pattern) && !canWrite(p) }

// readRuleCovers reports a placed path an owner Read rule holds, as
// decideRead allows one: no ".." in its spelling and not a file with
// several names (another may be a secret the lists cannot see).
func (b *BuiltinContext) readRuleCovers(raw string, s spot) bool {
	return s.err == nil && !hasDotDot(raw) && !hardLinked(s.resolved) && b.ruleCovers("Read", s.resolved)
}

// locateIn is locate with a relative word placed against dir (a leading
// cd's walked folder) instead of the chat's folder; "" places as locate.
func (b *BuiltinContext) locateIn(raw, dir string) spot {
	if dir == "" || raw == "" || filepath.IsAbs(raw) || strings.HasPrefix(raw, "~") {
		return b.locate(raw)
	}
	return b.locate(strings.TrimSuffix(dir, "/") + "/" + raw)
}

// cdPlacedSecret reports a line led by a cd cdFolder accepts (its words
// read by plainWords, as bashRules reads them, so a null redirect hides
// nothing) whose later
// words (every part, whatever its shape or separator), placed against the
// cd folder, are a secret or a folder holding one. A word the shell would
// expand ("$…") is left to bashTouchesSecrets' name check.
func (b *BuiltinContext) cdPlacedSecret(line string) bool {
	split := shellread.SplitCommands(line)
	if len(split) < 2 {
		return false
	}
	first, ok := b.plainWords(split[0].Text)
	if !ok || first[0] != "cd" {
		return false
	}
	dir, _, ok := b.cdFolder(first)
	if !ok {
		return false
	}
	for _, sp := range split[1:] {
		words, ok := shellread.SplitWords(sp.Text)
		if !ok {
			words = strings.Fields(sp.Text)
		}
		for _, w := range words {
			cands, ok := pathCandidates(w)
			if !ok {
				return true
			}
			for _, cand := range cands {
				if strings.Contains(cand, "$") {
					continue
				}
				if s := b.locateIn(cand, dir); b.isSecret(s) || b.holdsSecret(s) {
					return true
				}
			}
		}
	}
	return false
}

// walkOption reports an option by which a read-only program walks a folder
// tree or follows a symlink, so it may read past the folder a Read rule
// names (R/keys -> ~/.ssh). It is refused only where a Read rule is what
// placed the part (bashPathsInScope's viaRead): grep's -r -R -S -O -d, a
// digit in a short cluster (ugrep's -1 … -N depth; GNU grep's -NUM context
// is refused with it) (BSD grep, GNU grep, and ugrep, which Claude Code's
// shell may run as grep) and --recursive, --dereference-recursive,
// --dereference, --directories, --depth;
// diff -r / --recursive; ls -R -L -H and --recursive, --dereference,
// --dereference-command-line…; du -L -H -D and --dereference,
// --dereference-args; file and stat -L / --dereference. Short options
// count anywhere in a cluster, long ones in any abbreviation down to three
// bytes, every word scanned: a false hit costs a card.
func walkOption(prog, w string) bool {
	short, long := "", []string(nil)
	switch prog {
	case "grep":
		// ugrep reads -1 … -N (in any cluster) as a depth to walk to.
		if strings.HasPrefix(w, "-") && !strings.HasPrefix(w, "--") && strings.ContainsAny(w, "0123456789") {
			return true
		}
		short, long = "rRSOd", []string{"--recursive", "--dereference-recursive", "--dereference", "--directories",
			"--depth"}
	case "diff":
		short, long = "r", []string{"--recursive"}
	case "ls":
		short, long = "RLH", []string{"--recursive", "--dereference", "--dereference-command-line",
			"--dereference-command-line-symlink-to-dir"}
	case "du":
		short, long = "LHD", []string{"--dereference", "--dereference-args"}
	case "file", "stat":
		short, long = "L", []string{"--dereference"}
	}
	for i := range len(short) {
		if shortCluster(w, short[i]) {
			return true
		}
	}
	return slices.ContainsFunc(long, func(opt string) bool { return longOptionPrefix(w, opt) })
}

// gitRepoEnv are the variables by which git takes its repository, work
// tree or objects from elsewhere than the folder it runs in.
// GIT_CEILING_DIRECTORIES may stop git's search for a repository before
// the one gitRoot finds.
var gitRepoEnv = []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY",
	"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_INDEX_FILE", "GIT_CEILING_DIRECTORIES"}

// gitPastRule reports a git part a Read rule placed (bashPathsInScope's
// viaRead) that may read past that rule. --no-index diffs what it is given
// as given, folders included, and --recurse-submodules, --submodule and
// --ignore-submodules make git look into submodules' repositories and work
// trees, so they refuse, and so does a gitRepoEnv
// variable set in the environment the chat's CLI inherits. Run in a folder
// only a Read rule reaches, git reads the whole repository gitRoot finds
// from there (none refuses), so its root must be in the chat's folders or
// under a Read rule. git diff given a path outside the repository it runs
// in (from the cd folder, else the chat's folder) runs as --no-index, so
// every path a git diff word names must lie inside that repository. Other
// git subcommands stop on such a path ("outside repository"). git stops
// its search at a device boundary (unless GIT_DISCOVERY_ACROSS_FILESYSTEM),
// so a root on another device than the run folder refuses too.
// core.worktree and alternates in a repository's config stay a limit.
func (b *BuiltinContext) gitPastRule(p bashPart) bool {
	if p.words[0] != "git" {
		return false
	}
	if slices.ContainsFunc(p.words[1:], func(w string) bool {
		return longOptionPrefix(w, "--no-index") || longOptionPrefix(w, "--recurse-submodules") ||
			longOptionPrefix(w, "--submodule") || longOptionPrefix(w, "--ignore-submodules")
	}) {
		return true
	}
	if slices.ContainsFunc(gitRepoEnv, func(v string) bool { return os.Getenv(v) != "" }) {
		return true
	}
	outside := p.dir != "" && !b.inScope(p.dir)
	if !outside && p.pattern != "git diff" {
		return false
	}
	run := p.dir
	if run == "" {
		run = b.resolveDir(b.Cwd)
	}
	root, ok := b.gitRoot(run)
	if !ok || outside && !b.inScope(root) && !b.ruleCovers("Read", root) {
		return true
	}
	runInfo, err := b.probe(run)
	if err != nil {
		return true
	}
	if rootInfo, err := b.probe(root); err != nil || !sameDevice(runInfo, rootInfo) {
		return true
	}
	if p.pattern != "git diff" {
		return false
	}
	for _, w := range p.words[1:] {
		cands, ok := pathCandidates(w)
		if !ok {
			return true
		}
		for _, cand := range cands {
			if s := b.locateIn(cand, p.dir); s.err != nil || !b.within(s.resolved, root) {
				return true
			}
		}
	}
	return false
}

// gitRoot is the work tree of the repository git finds from run: the
// nearest folder up holding ".git", which must be a valid repository
// folder (validGitDir) with no commondir. ok is false when git might take
// another: a folder on the way up, the root included, that may be a bare
// repository (looksLikeRepo) or holds a commondir (a linked worktree's
// admin folder, whose objects live elsewhere), a ".git" file (a repository elsewhere), an invalid
// ".git" (git skips it for one higher up), one that cannot be checked (a
// protected folder the probe refuses to touch included), or no repository
// up to "/".
func (b *BuiltinContext) gitRoot(run string) (root string, ok bool) {
	for d := run; ; d = filepath.Dir(d) {
		if b.looksLikeRepo(d) || b.exists(filepath.Join(d, "commondir")) {
			return "", false
		}
		gitDir := filepath.Join(d, ".git")
		info, err := b.probe(gitDir)
		switch {
		case err == nil && info.IsDir():
			return d, b.validGitDir(gitDir) && !b.exists(filepath.Join(gitDir, "commondir"))
		case err == nil || !errors.Is(err, fs.ErrNotExist):
			return "", false
		}
		if d == filepath.Dir(d) {
			return "", false
		}
	}
}

// probe is os.Lstat for gitRoot's lookups, refused with
// chatsandbox.ErrProtected and no syscall for a path locate would refuse
// (untouchable): a lookup there from Watchtower's process can raise a
// macOS privacy prompt in its name.
func (b *BuiltinContext) probe(p string) (fs.FileInfo, error) {
	if b.untouchable(p) {
		return nil, chatsandbox.ErrProtected
	}
	return os.Lstat(p)
}

// sameDevice reports two lookups on one device; a variable so a test can
// stand in a device boundary.
var sameDevice = func(a, b fs.FileInfo) bool {
	sa, okA := a.Sys().(*syscall.Stat_t)
	sb, okB := b.Sys().(*syscall.Stat_t)
	return okA && okB && sa.Dev == sb.Dev
}

// looksLikeRepo reports a folder git may take as a bare repository: HEAD,
// objects and refs are there, or cannot be checked. Loose on purpose: a
// false hit costs a card.
func (b *BuiltinContext) looksLikeRepo(d string) bool {
	return b.exists(filepath.Join(d, "HEAD")) && b.exists(filepath.Join(d, "objects")) && b.exists(filepath.Join(d, "refs"))
}

// validGitDir reports a ".git" folder git takes as a repository: HEAD is a
// symlink into refs/ or a file holding "ref: refs/…" or a 40/64-hex object
// id, and objects and refs are folders (not symlinks: the probe never
// follows one) it can search (git skips a ".git" it cannot). Strict on purpose: any doubt (a lookup error included)
// makes it invalid, which refuses.
func (b *BuiltinContext) validGitDir(d string) bool {
	head := filepath.Join(d, "HEAD")
	info, err := b.probe(head)
	if err != nil {
		return false
	}
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		target, err := os.Readlink(head)
		if err != nil || !strings.HasPrefix(target, "refs/") {
			return false
		}
	case info.Mode().IsRegular():
		if !validHead(head) {
			return false
		}
	default:
		return false
	}
	for _, sub := range []string{"objects", "refs"} {
		p := filepath.Join(d, sub)
		if info, err := b.probe(p); err != nil || !info.IsDir() || unix.Access(p, unix.X_OK) != nil {
			return false
		}
	}
	return true
}

// validHead reports a HEAD file as git reads one: "ref: refs/…" or a
// 40- or 64-hex object id, trailing white space ignored. The caller probed
// path as a regular file first.
func validHead(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 512)
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return false
	}
	text := strings.TrimRight(string(buf[:n]), " \t\r\n")
	if ref, ok := strings.CutPrefix(text, "ref:"); ok {
		return strings.HasPrefix(strings.TrimLeft(ref, " \t"), "refs/")
	}
	return (len(text) == 40 || len(text) == 64) && strings.Trim(text, "0123456789abcdef") == ""
}

// exists reports a path that is there or cannot be checked (a protected
// one included).
func (b *BuiltinContext) exists(p string) bool {
	_, err := b.probe(p)
	return !errors.Is(err, fs.ErrNotExist)
}

// diffNotFiles reports a diff part one of whose operands is not a regular
// file, or that carries an option off diffOption's allowlist: given a
// folder, diff compares the folder's children (following a symlinked one)
// even without -r, and "diff file R" compares with R/<name>, so where a
// Read rule placed it (viaRead) diff reads past the rule. Only options that
// take no argument in BSD and GNU diff pass, so no option can take the next
// word as its value and hide a folder operand ("--from-file -d a.txt").
// Every other word must stat as a regular file. "--" refuses: after it a
// word starting with "-" (a folder named "-d") is an operand too, and so
// does a POSIXLY_CORRECT in the gate's environment (set to anything), under
// which GNU diff takes every word after the first operand as an operand.
func (b *BuiltinContext) diffNotFiles(p bashPart) bool {
	if p.words[0] != "diff" {
		return false
	}
	if _, set := os.LookupEnv("POSIXLY_CORRECT"); set {
		return true // GNU diff then reads every word after the first operand as one
	}
	for _, w := range p.words[1:] {
		if w == "-" {
			continue
		}
		if strings.HasPrefix(w, "-") {
			if !diffOption(w) {
				return true // "--" included: later words are operands even when they start with "-"
			}
			continue
		}
		s := b.locateIn(w, p.dir)
		if s.err != nil {
			return true
		}
		if info, err := os.Stat(s.resolved); err != nil || !info.Mode().IsRegular() {
			return true
		}
	}
	return false
}

// diffShortFlags are diff's short options that take no argument in both
// BSD and GNU diff and read nothing but the operands (-l runs pr, -r
// recurses: left out).
const diffShortFlags = "uqsabwBiEZNTtypcend"

// diffLongFlags are diff's long options a Read-placed diff may carry, the
// value they may take after "=" (nil: none).
var diffLongFlags = map[string]func(string) bool{
	"--unified": isDigits, "--context": isDigits,
	"--color": func(v string) bool { return v == "never" || v == "always" || v == "auto" },
	"--brief": nil, "--report-identical-files": nil, "--text": nil, "--ignore-case": nil,
	"--ignore-all-space": nil, "--ignore-space-change": nil, "--ignore-blank-lines": nil,
	"--new-file": nil, "--side-by-side": nil, "--normal": nil, "--minimal": nil,
}

// diffOption reports a diff option word on the allowlist: a cluster of
// diffShortFlags, -U<digits> or -C<digits>, or a diffLongFlags name written
// out in full (no abbreviation), with "=value" only where it takes one.
func diffOption(w string) bool {
	if name, v, hasValue := strings.Cut(w, "="); strings.HasPrefix(w, "--") {
		valid, known := diffLongFlags[name]
		if !known {
			return false
		}
		return !hasValue || valid != nil && valid(v)
	}
	if len(w) > 2 && (w[1] == 'U' || w[1] == 'C') {
		return isDigits(w[2:])
	}
	return len(w) > 1 && strings.Trim(w[1:], diffShortFlags) == ""
}

// Tilde marks of a raw word (checkedPartWords): none, a word "~/…", the
// word "~" alone.
const (
	tildeNone byte = iota
	tildeSlash
	tildeAlone
)

// checkedPartWords is one part's raw words as the rule checks read them:
// the nullRedirects dropped, and, when cutTilde (the home is an absolute
// path), a word "~" or starting "~/" with its "~" cut ("~" becomes "/"),
// marked in tilde so withHome puts the chat's home back once the words are
// read. With no usable home the "~" stays and the belt refuses it. The home never enters the checked text,
// so a home holding a blank or a character the belt refuses re-splits
// nothing. A quoted "~/x" or "2>/dev/null" stays one literal word the belt
// refuses. The command the model sent runs unchanged.
func checkedPartWords(text string, cutTilde bool) (raw []string, tilde []byte) {
	for _, w := range rawWords(text) {
		mark := tildeNone
		switch {
		case slices.Contains(nullRedirects, w):
			continue
		case cutTilde && w == "~":
			w, mark = "/", tildeAlone
		case cutTilde && strings.HasPrefix(w, "~/"):
			w, mark = w[1:], tildeSlash
		}
		raw = append(raw, w)
		tilde = append(tilde, mark)
	}
	return raw, tilde
}

// withHome puts the chat's home, exactly as given, in front of each word
// checkedPartWords cut a "~" from.
func (b *BuiltinContext) withHome(words []string, tilde []byte) []string {
	home := b.home()
	for i, mark := range tilde {
		switch mark {
		case tildeAlone:
			words[i] = home
		case tildeSlash:
			words[i] = home + words[i]
		}
	}
	return words
}

// rawWords splits a command's raw text on blanks outside quotes, keeping
// quotes and backslashes in the words. It does not follow a backslash
// inside double quotes ("a\"b" ends the quote early); that is safe only
// because the unplainChars belt then refuses the text for its backslash
// anyway, so a word boundary it gets wrong never reaches a rule.
func rawWords(text string) []string {
	var words []string
	var cur strings.Builder
	var quote byte
	for i := 0; i < len(text); i++ {
		ch := text[i]
		switch {
		case quote != 0:
			if ch == quote {
				quote = 0
			}
		case ch == '\\' && i+1 < len(text):
			cur.WriteByte(ch)
			i++
			ch = text[i]
		case ch == '"' || ch == '\'':
			quote = ch
		case ch == ' ' || ch == '\t':
			if cur.Len() > 0 {
				words = append(words, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteByte(ch)
	}
	if cur.Len() > 0 {
		words = append(words, cur.String())
	}
	return words
}

// bashPartRule is the rule one plain command's words fall under and its
// button label. ok is false for words no rule may cover: a program outside
// the R-A allowlists (matched exactly, so "Git" or "./build.sh" never
// match), a subcommand program without a plain subcommand word, go run, a
// file operand (R-D: "@file", "file:"), or a list of file names read from
// a file or stdin, file -C, or jq --run-tests (unruledOption), an option
// that runs a program, writes through git or sends curl / wget elsewhere
// (refusesOption), or a curl / wget command without one ruled host
// (hostRule). The part carries words; its dir is the caller's.
func bashPartRule(words []string) (part bashPart, ok bool) {
	if len(words) == 0 {
		return bashPart{}, false
	}
	for _, w := range words[1:] {
		cands, ok := pathCandidates(w)
		if !ok {
			return bashPart{}, false
		}
		for _, cand := range cands {
			if strings.HasPrefix(cand, "@") || strings.Contains(strings.ToLower(cand), "file:") {
				return bashPart{}, false // curl -d @file, file:///…: reads a file the rule never named
			}
		}
	}
	prog := words[0]
	if slices.ContainsFunc(words[1:], func(w string) bool { return unruledOption(prog, w) }) ||
		refusesOption(prog, words) {
		return bashPart{}, false
	}
	if prog == "grep" && os.Getenv("GREP_OPTIONS") != "" {
		return bashPart{}, false // BSD grep prepends it: options no word of the line shows
	}
	if prog == "file" && os.Getenv("MAGIC") != "" {
		return bashPart{}, false // file's magic path, a relative one read from the run folder
	}
	if plainPrograms[prog] {
		return bashPart{pattern: prog, label: "Allow any “" + prog + "” command always", words: words}, true
	}
	if hostPrograms[prog] {
		host, at, named, ok := hostRule(prog, words)
		if !ok {
			return bashPart{}, false
		}
		pattern := prog + " " + host
		return bashPart{pattern: pattern, label: "Allow “" + prog + "” to " + host + " always", words: words, url: at,
			named: named}, true
	}
	if !subcommandPrograms[prog] {
		return bashPart{}, false
	}
	if len(words) < 2 || !subcommandWord.MatchString(words[1]) {
		return bashPart{}, false
	}
	pattern := prog + " " + words[1]
	if neverRuledSub[pattern] || refusesOption(pattern, words) {
		return bashPart{}, false
	}
	return bashPart{pattern: pattern, label: "Allow always “" + pattern + "”", words: words}, true
}

// pathCandidates are the spellings of a path one shell word can carry: the
// word; for a word with "=" (--output=x, VAR=x) the value; for a short
// option cluster glued to its operand (-C/x, -ofile, -xzf/x.tar,
// grep -if<file>) every relative tail after one of its letters and the
// tail from its first "/". ok is false for a short option cluster past
// maxOptionWord: its tails are quadratic in its length, so every caller
// treats it as refused (no key, or a card), whatever words it read.
func pathCandidates(w string) (cands []string, ok bool) {
	out := []string{w}
	// A short option may glue its value whatever that value holds, an "="
	// included (-o/abs/evil=.plist), so it gives its glued value and the
	// tail from its first slash (R-H). The value may follow any letter of
	// a cluster (-if<file> is -i -f <file>), and which letters take one
	// differs per program and version, so every tail counts: a false
	// candidate only costs a card. A later "/" lies inside the value, so a
	// tail from it is no spelling of a path: only relative tails count.
	if strings.HasPrefix(w, "-") && !strings.HasPrefix(w, "--") && len(w) > 2 {
		if len(w) > maxOptionWord {
			return nil, false
		}
		for i := 2; i < len(w); i++ {
			if w[i] != '/' {
				out = append(out, w[i:])
			}
		}
		if i := strings.Index(w, "/"); i >= 2 {
			out = append(out, w[i:])
		}
	}
	if _, v, ok := strings.Cut(w, "="); ok && v != "" {
		out = append(out, v)
	}
	return out, true
}

// bashPathsInScope reports whether every path a ruled command's arguments
// name lies inside the chat's folder, its own folder or its workbench once
// resolved (R7): every word is placed (a relative one in the chat's
// folder, so a symlink there pointing out counts too) and must land there.
// A word that cannot be placed — a relative one with no chat folder
// included (R-E) — fails. A rule's label names a program, never a reach
// beyond those folders. A relative word is placed against dir when set
// (the folder a leading cd moved the part to). For a readOnly part
// (readsOnly) a path under an owner Read rule counts too (D4), as
// decideRead allows it (readRuleCovers). viaRead reports that a Read rule
// placed the part: a path only it covers, or a dir outside the chat's
// folders (a leading cd into a Read-ruled folder).
func (b *BuiltinContext) bashPathsInScope(words []string, dir string, readOnly bool) (inside, viaRead bool) {
	viaRead = dir != "" && !b.inScope(dir)
	for _, w := range words[1:] {
		cands, ok := pathCandidates(w)
		if !ok {
			return false, viaRead
		}
		for _, cand := range cands {
			s := b.locateIn(cand, dir)
			if s.err != nil {
				return false, viaRead
			}
			if b.inScope(s.resolved) {
				continue
			}
			if !readOnly || !b.readRuleCovers(cand, s) {
				return false, viaRead
			}
			viaRead = true
		}
	}
	return true, viaRead
}

// mentionsSecret is chatsandbox.MentionsSecret over text with the chat's own
// folder cut out: it sits in the data folder, and its spelling alone marks
// nothing (a word climbing out of it is still placed and resolved).
func (b *BuiltinContext) mentionsSecret(text string) bool {
	if b.OwnWorkDir != "" {
		for _, own := range []string{filepath.Clean(b.OwnWorkDir), b.resolveDir(b.OwnWorkDir)} {
			text = strings.ReplaceAll(text, own, "")
		}
	}
	return chatsandbox.MentionsSecret(text)
}

// bashTouchesSecrets reports a command line naming a secret path, or a
// folder holding one, in any spelling the gate can see: every path
// candidate of every word (pathCandidates), with "~", $HOME and ${HOME}
// expanded and a relative word placed in the chat's folder, as spelled and
// walked through its symlinks; and, for spellings it cannot expand ($VAR,
// ~user, a quoted glob), the secret paths' names anywhere in the text. A
// false mark only costs a card.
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
		cands, ok := pathCandidates(w)
		if !ok {
			return true
		}
		for _, cand := range cands {
			if b.mentionsSecret(filepath.Clean(cand)) {
				return true
			}
			for _, prefix := range []string{"$HOME", "${HOME}"} {
				if rest, ok := strings.CutPrefix(cand, prefix); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
					cand = home + rest
				}
			}
			if strings.Contains(cand, "$") {
				continue
			}
			s := b.locate(cand)
			if b.isSecret(s) || b.holdsSecret(s) {
				return true
			}
		}
	}
	return false
}
