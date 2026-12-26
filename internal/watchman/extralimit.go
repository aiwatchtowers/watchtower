package watchman

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"watchtower/internal/db"
	"watchtower/internal/shellread"
)

// LimitOwner is a limit the owner added (watchman_extra_limits, spec §5:
// the owner can add to the table, never remove a built-in row).
const LimitOwner HardLimit = "owner"

// The kinds of an owner's limit.
const (
	ExtraLimitCommand = "command" // a shell command whose words start with the pattern's words
	ExtraLimitTool    = "tool"    // a tool by name, or an MCP tool by its name after the last "__"
)

// BuiltinLimits lists the built-in rows that are the owner's, in the table's
// order; none can be removed. CheckedLimits are the others.
func BuiltinLimits() []HardLimit {
	out := make([]HardLimit, 0, len(hardLimits))
	for _, row := range hardLimits {
		if !slices.Contains(CheckedLimits(), row.limit) {
			out = append(out, row.limit)
		}
	}
	return out
}

// CheckLimits is Classify for a caller that only stops or lets through: the
// limit of any verdict that does not pass. The owner's rows count beside the
// built-in ones: a command row stops a Bash request with a command (wrappers
// stripped, the program by its base name) whose words start with the
// pattern's words; a tool row stops a tool whose name equals the pattern or
// ends with "__<pattern>" (an agent's flat name: flatToolNamed).
func CheckLimits(r PermissionAsk, extra []db.WatchmanExtraLimit) (HardLimit, bool) {
	v := Classify(r, extra)
	return v.Limit, v.Class != ClassPass
}

// ownerTool reports a tool one of the owner's limits names.
func ownerTool(r PermissionAsk, extra []db.WatchmanExtraLimit) bool {
	return slices.ContainsFunc(extra, func(e db.WatchmanExtraLimit) bool {
		return e.Kind == ExtraLimitTool && e.Pattern != "" &&
			(r.Tool == e.Pattern || strings.HasSuffix(r.Tool, "__"+e.Pattern) || r.FlatTool != "" && flatToolNamed(r.FlatTool, e.Pattern))
	})
}

// notFlat are the characters OpenCode replaces with _ in a server's and a
// tool's name.
var notFlat = regexp.MustCompile(`[^A-Za-z0-9_-]`)

// flatToolNamed reports a flat name, <server>_<tool>, that an owner's pattern
// may mean: the tool's name, or both as <server>__<tool>, with or without
// mcp__ before it. It stops too much (a limit post stops blog_post) rather
// than too little.
func flatToolNamed(flat, pattern string) bool {
	pattern = strings.Replace(strings.TrimPrefix(pattern, "mcp__"), "__", "_", 1)
	pattern = notFlat.ReplaceAllString(pattern, "_")
	return flat == pattern || strings.HasSuffix(flat, "_"+pattern)
}

// limitPatternWords are the words of an owner's command limit; nil for another kind
// and for a pattern that cannot be split (the CLI refuses one,
// ValidateLimitPattern).
func limitPatternWords(e db.WatchmanExtraLimit) []string {
	want, ok := shellread.SplitWords(e.Pattern)
	if e.Kind != ExtraLimitCommand || !ok || len(want) == 0 {
		return nil
	}
	want[0] = path.Base(want[0])
	return want
}

// ownerCommand checks a command against an owner's limit: it starts with the
// pattern's words. ok is false for a limit that names no command.
func ownerCommand(e db.WatchmanExtraLimit) (hits func(shellCmd) bool, ok bool) {
	want := limitPatternWords(e)
	return func(c shellCmd) bool {
		return len(c.w) >= len(want) && slices.Equal(c.w[:len(want)], want)
	}, want != nil
}

// ValidateLimitPattern checks an owner's limit before it is stored: one
// line, a known kind, a command pattern with at least one word and its
// quotes closed, a tool name without blanks.
func ValidateLimitPattern(kind, pattern string) error {
	if strings.ContainsAny(pattern, "\r\n") { // the arm sidecar keeps one limit per line
		return errors.New("the pattern must be one line")
	}
	switch kind {
	case ExtraLimitCommand:
		words, ok := shellread.SplitWords(pattern)
		if !ok {
			return errors.New("the command pattern has an unclosed quote")
		}
		if len(words) == 0 {
			return errors.New("the command pattern is empty")
		}
	case ExtraLimitTool:
		if pattern == "" || strings.ContainsAny(pattern, " \t\r\n") {
			return errors.New("the tool pattern must be one tool name without blanks")
		}
	default:
		return fmt.Errorf("unknown limit kind %q (command or tool)", kind)
	}
	return nil
}
