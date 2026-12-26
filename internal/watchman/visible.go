package watchman

import (
	"regexp"
	"slices"
	"strings"
)

// A text that is not read as commands still shows most programs: git at the
// start of a command, with its own command as a plain word behind it. Then an
// owner's action is git and that word in one command. A program that is named
// in any other way (G=gh, alias g=git, ['git', …], git $V) may meet its
// action anywhere in the text.

// shellString is the start of a string a shell runs: its text is commands.
var shellString = regexp.MustCompile(`\b(?:ba|z|da|k)?sh\s+(?:-\S+\s+)*-[A-Za-z]*c\s+["']`)

// openStrings is text with the strings shells run opened up.
func openStrings(text string) string { return shellString.ReplaceAllString(text, "; ") }

// textCommandsOf splits a text where a shell may start another command. A $
// stays where the value of `…` goes, as it does for $(…).
func textCommandsOf(text string) []string {
	if strings.Contains(text, "`") {
		var out strings.Builder
		for i, part := range strings.Split(text, "`") {
			if i%2 == 1 {
				out.WriteByte('$')
			}
			if i > 0 {
				out.WriteByte('`')
			}
			out.WriteString(part)
		}
		text = out.String()
	}
	return strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune(";|&()\n`", r) })
}

var (
	// startWords stand in front of a command's program.
	startWords = []string{"do", "then", "else", "elif", "if", "while", "until", "!", "{", "time", "exec", "command", "builtin", "nohup", "sudo", "env"}
	assignment = regexp.MustCompile(`^\w+=`)
	// gitFolder is git -C <folder>: no option of a git command.
	gitFolder   = regexp.MustCompile(`((?:^|[^A-Za-z0-9_/.-])git)(?:\s+-C\s+\S+)+`)
	literalVerb = regexp.MustCompile(`^[a-z][a-z-]*$`)
	aliases     = regexp.MustCompile(`(?i)\balias(?:es)?\b`)
	// optionFilled is a command whose class an option decides, with a word
	// the shell fills in: the option may stand anywhere in the text (git
	// config $G, gh pr edit $A).
	optionFilled = regexp.MustCompile("(?i)\\b(?:git\\b.*\\b(?:branch|checkout|switch|config)|gh\\b.*\\b(?:edit|create|new))\\b.*[$`]")
)

// hidesAction reports a text whose git or gh may meet its action outside one
// command.
//
// quoted says the text still has its quotes: without them a shell may split
// the value of a global option of git.
func hidesAction(text string, quoted bool) bool {
	return aliases.MatchString(text) || slices.ContainsFunc(textCommandsOf(text), func(c string) bool {
		return (gitWord.MatchString(c) || ghWord.MatchString(c)) && !visibleProgram(c, quoted)
	})
}

// visibleProgram reports a command of a text that starts with git or gh, a
// plain word for its command, and names neither again.
func visibleProgram(command string, quoted bool) bool {
	words := strings.Fields(command)
	for len(words) > 0 && (slices.Contains(startWords, words[0]) || assignment.MatchString(words[0]) && !gitWord.MatchString(words[0]) && !ghWord.MatchString(words[0])) {
		words = words[1:]
	}
	if len(words) == 0 || optionFilled.MatchString(command) {
		return false
	}
	for i := range words {
		words[i] = strings.Trim(words[i], `"'`)
	}
	var verbs []string
	at := 0
	switch programName(words[0]) {
	case "git":
		at, _ = gitGlobals(words)
		if at >= len(words) || quoted && splitsGlobals(command, words[min(at, len(words)-1)]) {
			return false
		}
		verbs = words[at : at+1]
	case "gh":
		at = ghGlobals(words)
		verbs = words[min(at, len(words)):min(at+2, len(words))]
	case "hub":
		verbs = words[1:min(2, len(words))]
	}
	if len(verbs) == 0 || slices.ContainsFunc(verbs, func(v string) bool { return !literalVerb.MatchString(v) }) {
		return false
	}
	rest := strings.Join(words[at:], " ")
	return !gitWord.MatchString(rest) && !ghWord.MatchString(rest)
}

// splitsGlobals reports an expansion outside double quotes in front of git's
// command verb.
func splitsGlobals(command, verb string) bool {
	head, _, _ := strings.Cut(command, " "+verb)
	quoted := false
	for i := 0; i < len(head); i++ {
		switch head[i] {
		case '"':
			quoted = !quoted
		case '$':
			if !quoted {
				return true
			}
		}
	}
	return false
}

// hooksOff reports a command that turns the repository's hooks off: a push
// without them, or core.hooksPath set by git config, git -c or GIT_CONFIG_*.
func hooksOff(c shellCmd) bool {
	if slices.ContainsFunc(append(slices.Clip(c.assigns), exported(c)...), hooksByEnv.MatchString) {
		return true
	}
	if len(c.w) == 0 || c.w[0] != "git" {
		return false
	}
	at, _ := gitGlobals(c.w)
	if slices.ContainsFunc(c.w[1:min(at, len(c.w))], hooksPath.MatchString) {
		return true
	}
	if flags, _, ok := pushArgs(c); ok {
		return slices.ContainsFunc(flags, noVerify.MatchString)
	}
	conf, ok := c.sub("git", "config")
	if !ok || slices.ContainsFunc(conf, configReads.MatchString) {
		return false
	}
	args := (shellCmd{raw: c.raw}).fileWords().args // no redirects
	if conf, ok = (shellCmd{w: args}).sub("git", "config"); !ok {
		return false
	}
	if i := slices.IndexFunc(conf, func(a string) bool { return a == "--remove-section" || a == "--rename-section" }); i >= 0 {
		return i+1 < len(conf) && strings.EqualFold(conf[i+1], "core")
	}
	key := slices.IndexFunc(conf, hooksPath.MatchString)
	return key >= 0 && (key+1 < len(conf) || slices.ContainsFunc(conf[:key], configSets.MatchString))
}

var (
	hooksPath  = regexp.MustCompile(`(?i)core\.hookspath`)
	hooksByEnv = regexp.MustCompile(`(?is)^GIT_CONFIG_\w+=.*core\.hookspath`)
	// noVerify is git push --no-verify, or as much of it as git accepts.
	noVerify   = regexp.MustCompile(`^--no-veri(?:f|fy)?$`)
	configSets = regexp.MustCompile(`^(?:set|unset|--add|--replace-all|--unset(?:-all)?)$`)
	// hooksSet is core.hooksPath with a value behind it, or as the value of a
	// variable, in a text; hooksUnset an option that changes it.
	hooksSet    = regexp.MustCompile(`(?i)=["']?core\.hookspath|core\.hookspath["']?(?:=|\s*,\s*\S|\s+\S)`)
	hooksUnset  = regexp.MustCompile(`(?i)(?:--(?:add|replace-all|unset|unset-all)|\bunset)\b.*core\.hookspath`)
	coreFilled  = regexp.MustCompile("(?i)\\bconfig\\b.*\\bcore\\.\\w*[$`{]")
	configWords = word(`git|config`)
)

// hooksOffIn is hooksOff for one command of a text.
func hooksOffIn(command string) bool {
	if coreFilled.MatchString(command) {
		return true
	}
	if !hooksPath.MatchString(command) {
		return false
	}
	command = noFileRedirect.ReplaceAllString(command, "$1")
	return hooksSet.MatchString(command) || hooksUnset.MatchString(command) && configWords.MatchString(command)
}

// exported are the NAME=value words of a command that sets variables.
func exported(c shellCmd) (out []string) {
	if len(c.w) == 0 || !slices.Contains([]string{"export", "declare", "typeset", "readonly", "local"}, c.w[0]) {
		return nil
	}
	for _, w := range c.w[1:] {
		if assignment.MatchString(w) {
			out = append(out, w)
		}
	}
	return out
}
