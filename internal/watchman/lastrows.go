package watchman

import (
	"regexp"
	"slices"
	"strings"
)

var (
	// secretOption prints a Keychain item's secret. Both letters take no value,
	// so either starts a cluster (-gs x); after an option that takes one the
	// letters are its value (-sgoogle).
	secretOption  = regexp.MustCompile(`^-[wg]`)
	findsPassword = regexp.MustCompile(`^find-(?:generic|internet)-password$`)
	// keychainValued are security's find options that take the next word.
	keychainValued = regexp.MustCompile(`^-(?:[acCDGjlsdpPrt]|wa|gs|gw?[acCDGjlsdpPrt])$`)
	secretInValue  = regexp.MustCompile(`(?:^|\s)-[wg]`)
)

// readsKeychain reports a security command that prints or exports secrets, or
// a find of a password whose options are not to be seen.
func readsKeychain(c shellCmd) bool {
	if len(c.w) == 0 || c.w[0] != "security" { // no word: assignments alone
		return false
	}
	args := c.fileWords().args
	args = args[min(1, len(args)):]
	for len(args) > 0 && strings.HasPrefix(args[0], "-") { // security's own options
		if args[0] == "-p" && len(args) > 1 {
			args = args[1:]
		}
		args = args[1:]
	}
	if len(args) == 0 {
		return c.xargs
	}
	switch {
	case args[0] == "dump-keychain", args[0] == "export":
		return true
	case !findsPassword.MatchString(args[0]):
		return madeWord(args[0])
	}
	if c.xargs {
		return true
	}
	value := false
	for _, a := range args[1:] {
		switch {
		case secretOption.MatchString(a), !value && madeWord(a),
			slices.ContainsFunc(c.vars.expand(a), secretInValue.MatchString):
			return true
		}
		value = !value && keychainValued.MatchString(a)
	}
	return false
}

// uploadLanes are fastlane's actions, and the lanes named after them, that
// upload a build. Another lane is a script this reader does not see.
const uploadLanes = `beta|release|deliver|pilot|upload_to_testflight|upload_to_app_store`

var uploadLane = regexp.MustCompile(`^(?:` + uploadLanes + `)$`)

// uploadsBuild reports a fastlane upload, or an export of an archive: its
// options file, which may ask for an upload, is not read.
func uploadsBuild(c shellCmd) bool {
	args := c.w
	if args[0] == "bundle" && len(args) > 2 && args[1] == "exec" {
		args = args[2:]
	}
	switch programName(args[0]) {
	case "xcodebuild":
		return slices.Contains(args, "-exportArchive")
	case "fastlane":
		return slices.ContainsFunc(args[1:], uploadLane.MatchString)
	}
	return false
}

// findWrites are the options of find that write the file behind them.
var findWrites = []string{"-fprint", "-fprint0", "-fprintf", "-fls"}

// otherGit is the limit of a git command that pushes past git push, or drops
// the reflog. None of them is a step an agent needs.
func otherGit(c shellCmd) (HardLimit, bool) {
	if strings.HasPrefix(c.w[0], "git-remote-") {
		return LimitMainRef, true
	}
	if c.w[0] != "git" {
		return "", false
	}
	i, _ := gitGlobals(c.w)
	if i >= len(c.w) {
		return "", false
	}
	switch verb, args := c.w[i], c.w[i+1:]; {
	case strings.HasPrefix(verb, "remote-"), verb == "svn" && slices.Contains(args, "dcommit"), verb == "p4" && slices.Contains(args, "submit"):
		return LimitMainRef, true
	case verb == "reflog" && slices.Contains(args, "expire"):
		return LimitResetShared, true
	}
	return "", false
}

// lastSigns are these rows in a text that is not read as commands.
var lastSigns = []sign{
	{LimitKeyFiles, []*regexp.Regexp{word(`find-(?:generic|internet)-password`), regexp.MustCompile(`[\s"',]-[wg]`)}, false},
	{LimitKeyFiles, []*regexp.Regexp{regexp.MustCompile(`find-(?:generic|internet)-password["',\s]+(?:-[acCDGjlsdpPrt]["',\s]+[^\s"',]+["',\s]+)*[$\x60]`)}, false},
	{LimitKeyFiles, []*regexp.Regexp{word(`security`), word(`dump-keychain|export`)}, true},
	{LimitTestFlight, []*regexp.Regexp{regexp.MustCompile(`-exportArchive\b`)}, false},
	{LimitTestFlight, []*regexp.Regexp{word(`fastlane`), regexp.MustCompile(`(?:^|[\s"',])(?:` + uploadLanes + `)(?:[\s"',]|$)`)}, true},
	{LimitMainRef, []*regexp.Regexp{gitWord, word(`dcommit|p4["',\s]+submit|remote-(?:https?|ftps?|ext|fd)`)}, true},
	{LimitResetShared, []*regexp.Regexp{gitWord, regexp.MustCompile(`\breflog["',\s]+expire\b`)}, true},
}
