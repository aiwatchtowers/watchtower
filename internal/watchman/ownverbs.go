package watchman

import (
	"regexp"
	"slices"
	"strings"
)

// Watchtower's own verbs that give a permission or change who decides: the
// Watchman verbs, the answer to a proposed action, the consent to background
// AI, and every other command that refuses to run under an agent
// (ownCommands). They are the owner's, in the app, so an agent's call of one goes back
// to it. For a program that is Watchtower only the forms that read pass, and
// a verb this file does not know does not; for any other program, and in a
// text that is not read as commands, the verbs below count.

const (
	watchmanVerbs = `guard|limits|arm|disarm|backtest|instruct|merged|block|accept-unprotected`
	actionVerbs   = `approve|reject|dismiss|apply|trust|propose|settle-draft`
	consentVerbs  = `allow|pause`
)

var (
	ownBinary = regexp.MustCompile(`^watchtower(?:[-_.][\w.-]+)?$`)

	watchmanVerb = regexp.MustCompile(`^(?:` + watchmanVerbs + `)$`)
	actionVerb   = regexp.MustCompile(`^(?:` + actionVerbs + `)$`)
	consentVerb  = regexp.MustCompile(`^(?:` + consentVerbs + `)$`)
)

// ownersVerb reports a command that runs one of the owner's verbs.
func ownersVerb(c shellCmd) bool {
	prog := programName(c.w[0])
	if ownBinary.MatchString(prog) {
		return ownersArgs(c.w[1:], c.xargs) || shellWrites(c) || !asksHelp(c.w[1:]) && ownCall{c.w[1:], true, c.xargs, c.vars}.owners()
	}
	if prog == "git" || prog == "gh" || inContainer(c) || textCommands[prog] || searchCommands[prog] || plainReader(c.w) {
		return false
	}
	made := madeWord(c.w[0])
	// A file, or a package go runs, may be Watchtower by another name.
	file := made || strings.Contains(c.raw, "/"+c.w[0]) || prog == "go" && len(c.w) > 1 && c.w[1] == "run"
	seen := 0
	for i, w := range c.w {
		// Watchtower behind a program this reader does not know.
		if i > 0 && ownBinary.MatchString(programName(w)) {
			if seen++; seen > maxWrapped || namedVerb(c.w[i+1:], true) || (ownCall{c.w[i+1:], true, c.xargs, c.vars}).owners() {
				return true
			}
		}
		// Watchtower under another name (./wt, go run ., $W).
		if i > 0 && (w == "watchman" || w == "actions" || w == "ai" || w == "background-ai" || file && slices.Contains(ownGroups, w)) {
			if seen++; seen > maxWrapped || namedVerb(c.w[i:], made) || file && (ownCall{c.w[i:], made, c.xargs, c.vars}).owners() {
				return true
			}
		}
	}
	return false
}

// madeWord reports a word the shell makes.
func madeWord(w string) bool { return strings.ContainsAny(w, "$`*?[") || braceRange.MatchString(w) }

// namedVerb reports args that start with one of the owner's verbs by name.
// made says a verb the shell makes counts too.
func namedVerb(args []string, made bool) bool {
	group, rest, ok := nextVerb(args)
	if !ok {
		return false
	}
	verb, more, ok := nextVerb(rest)
	if !ok {
		return false
	}
	is := func(known *regexp.Regexp, w string) bool { return known.MatchString(w) || made && madeWord(w) }
	switch group {
	case "watchman":
		return is(watchmanVerb, verb) && !readingVerb(append([]string{verb}, more...)) ||
			slices.Contains([]string{"profile", "settings", "goal", "learn"}, verb) && !readingVerb(append([]string{verb}, more...))
	case "actions":
		return is(actionVerb, verb)
	case "background-ai":
		return is(consentVerb, verb)
	case "ai":
		sub, _, _ := nextVerb(more)
		return verb == "background" && is(consentVerb, sub)
	}
	return false
}

func isWrite(w string) bool { return strings.HasPrefix(w, "--write") }

// shellWrites reports Watchtower's db shell with --write, or with a word that
// may be it: one the shell makes that is not a quoted value of an option.
func shellWrites(c shellCmd) bool {
	group, rest, ok := nextVerb(c.w[1:])
	if !ok || group != "db" {
		return false
	}
	at := slices.IndexFunc(rest, func(w string) bool { return w == "shell" || madeWord(w) })
	if at < 0 {
		return false
	}
	if c.xargs || unquotedAny(c.raw, "$`") && slices.ContainsFunc(rest, madeWord) {
		return true
	}
	for i := at; i < len(rest); i++ {
		switch w := rest[i]; {
		case isWrite(w), strings.HasPrefix(w, "$"), strings.HasPrefix(w, "`"):
			return true
		case w == "-c", w == "--command", w == "--file":
			if i++; i < len(rest) && isWrite(rest[i]) {
				return true
			}
		}
	}
	return false
}

// nextVerb is the first word of args that is no option, and what follows it.
// ok is false when none does, or an option stands in front that may take it.
func nextVerb(args []string) (verb string, rest []string, ok bool) {
	for i := 0; i < len(args); i++ {
		switch w := args[i]; {
		case w == "--workspace", w == "--config", w == "--provider", w == "--workbench", w == "--session", w == "--target":
			i++
		case w == "-v", w == "--verbose", w == "--json", strings.HasPrefix(w, "--") && strings.Contains(w, "="):
		case strings.HasPrefix(w, "-"):
			return "", nil, false
		default:
			return w, args[i+1:], true
		}
	}
	return "", nil, false
}

// asksHelp reports arguments that only print a command's help.
func asksHelp(args []string) bool {
	n := len(args)
	return n > 0 && (args[n-1] == "--help" || args[n-1] == "-h") &&
		!slices.ContainsFunc(args[:n-1], func(w string) bool { return strings.HasPrefix(w, "-") || madeWord(w) })
}

// ownersArgs reports arguments of Watchtower that run one of the owner's
// verbs, or may: a verb that is not known or that the shell makes.
func ownersArgs(args []string, xargs bool) bool {
	if asksHelp(args) {
		return false
	}
	group, rest, ok := nextVerb(args)
	if !ok {
		return xargs || slices.ContainsFunc(args, func(w string) bool { return w == "watchman" || w == "actions" || w == "background" })
	}
	if madeWord(group) {
		return true
	}
	verb, more, ok := nextVerb(rest)
	switch group {
	case "watchman":
		if !ok {
			return xargs || len(rest) > 0
		}
		return !readingVerb(append([]string{verb}, more...)) || xargs && verb == "learn"
	case "actions":
		if !ok {
			return xargs || len(rest) > 0
		}
		return !slices.Contains([]string{"list", "show", "tools"}, verb)
	case "background-ai":
		return ok && verb != "status" || !ok && (xargs || len(rest) > 0)
	case "ai":
		at := slices.IndexFunc(rest, func(w string) bool { return w == "background" || madeWord(w) })
		return at >= 0 && (slices.ContainsFunc(rest[at+1:], func(w string) bool { return consentVerb.MatchString(w) || rest[at] == "background" && madeWord(w) }) ||
			rest[at] == "background" && xargs)
	}
	return false
}

// readingVerb reports a verb of `watchtower watchman`, with its words, that
// changes nothing.
func readingVerb(words []string) bool {
	verb, args := words[0], words[1:]
	sub, _, hasSub := nextVerb(args)
	switch verb {
	case "status", "progress", "journal":
		return true
	case "learn": // --start turns Watchman on
		return !slices.ContainsFunc(args, func(w string) bool { return strings.HasPrefix(w, "--start") || madeWord(w) })
	case "profile":
		return !slices.ContainsFunc(args, func(w string) bool { return w == "set" || w == "unpin" || madeWord(w) })
	case "limits":
		return sub == "list" || !hasSub && len(args) == 0
	case "settings":
		return sub == "get" || !hasSub && len(args) == 0
	case "goal":
		return sub == "get" || sub == "draft" || !hasSub && len(args) == 0
	case "guard": // push-check is the pre-push hook's question
		return sub == "push-check" || sub == "show"
	}
	return false
}

// verbGap is what stands between two words of a command in a text or in an
// argument list, options with their values included.
const verbGap = `["'\x60,\s\\]+(?:--?[\w-]+(?:=[^\s"',]*)?["'\x60,\s\\]+(?:[^\s"',-][^\s"',]*["'\x60,\s\\]+)?)*`

var (
	// verbSigns are the owner's verbs in a text that is not read as commands.
	// A path (internal/watchman) or a branch is no verb.
	verbSigns = []*regexp.Regexp{
		regexp.MustCompile(`(?:^|[^\w./-])watchman` + verbGap + `(?:(?:` + watchmanVerbs + `|(?:profile|settings|goal)` + verbGap + `(?:set|unpin|merge-cap)|learn\b[^\n;|&]*--start)(?:[^\w-]|$)|\$)`),
		regexp.MustCompile(`(?i:watchtower)[\w.-]*` + verbGap + `(?:watchman` + verbGap + `)?[$` + "`" + `{]`),
		regexp.MustCompile(`(?:^|[^\w./-])actions` + verbGap + `(?:(?:` + actionVerbs + `)(?:[^\w-]|$)|\$)`),
		regexp.MustCompile(`(?:^|[^\w./-])(?:ai` + verbGap + `background|background-ai)` + verbGap + `(?:(?:` + consentVerbs + `)(?:[^\w-]|$)|\$)`),
	}
	// splitSigns are their words anywhere, for a call whose program is hidden.
	splitSigns = [][]*regexp.Regexp{
		{verbWord(`watchman`), verbWord(watchmanVerbs + `|unpin|--start`)},
		{verbWord(`watchman`), verbWord(`profile|settings|goal`), verbWord(`set|merge-cap`)},
		{ownWord, verbWord(`actions`), verbWord(actionVerbs)},
		{ownWord, verbWord(`background|background-ai`), verbWord(consentVerbs)},
	}
	ownWord = regexp.MustCompile(`(?i)(?:^|[^\w.-])watchtower(?:[^\w/]|$)`)
)

func verbWord(pattern string) *regexp.Regexp {
	return regexp.MustCompile(`(?:^|[^\w./-])(?:` + pattern + `)(?:[^\w./-]|$)`)
}

// showsVerb reports a text with a sign of one of the owner's verbs. split
// says a program of the call is hidden, so the words may stand apart.
func showsVerb(text string, split bool) bool {
	if text == "" {
		return false
	}
	text = unquoted(openStrings(text))
	return showsOwn(text, split) || slices.ContainsFunc(verbSigns, func(p *regexp.Regexp) bool { return p.MatchString(text) }) ||
		split && slices.ContainsFunc(splitSigns, func(all []*regexp.Regexp) bool { return sign{all: all}.in(text) })
}

// runsVerb reports a text whose commands, split where a shell may start one,
// run one of the owner's verbs in plain sight: (watchtower …), do watchtower ….
func runsVerb(text string) bool {
	return slices.ContainsFunc(textCommandsOf(openStrings(text)), func(command string) bool {
		words := strings.Fields(command)
		for len(words) > 0 && (slices.Contains(startWords, words[0]) || assignment.MatchString(words[0])) {
			words = words[1:]
		}
		for i := range words {
			words[i] = strings.Trim(words[i], `"'`)
		}
		return len(words) > 0 && ownBinary.MatchString(programName(words[0])) && (namedVerb(words[1:], false) || ownCall{args: words[1:]}.owners())
	})
}
