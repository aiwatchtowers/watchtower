package devpack

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// The browser permission (agent browser §12): one `permissions.allow` string
// in .claude/settings.local.json letting the session's agent run
// `watchtower browser …` in auto mode without a prompt. It names exactly the
// absolute binary and the browser subcommand, quoted the way BrowserCommand
// quotes it, so the rule matches the text the agent types. It is written and
// removed with the watchtower-browser skill, beside the cleanup rule, and
// shares its read-modify-write (editCleanupRules).
const (
	browserRulePrefix = "Bash("
	browserRuleSuffix = " browser:*)"
)

// BrowserCommand is the command prefix of every browser verb
// (`<bin> browser`), bin quoted only when it needs it (ShellQuote): the text
// browserAllowRule matches.
func BrowserCommand(bin string) string {
	return ShellQuote(bin) + " browser"
}

// browserAllowRule is the allow rule for bin: Bash(<BrowserCommand>:*).
func browserAllowRule(bin string) string {
	return browserRulePrefix + ShellQuote(bin) + browserRuleSuffix
}

// isOurBrowserRule reports whether rule is a browser allow rule of ours,
// whichever watchtower binary wrote it: an absolute path with the basename
// "watchtower", optionally single-quoted. A bare or relative form is the
// owner's and is never rewritten or removed.
func isOurBrowserRule(rule any) bool {
	s, ok := rule.(string)
	if !ok {
		return false
	}
	rest, ok := strings.CutPrefix(s, browserRulePrefix)
	if !ok {
		return false
	}
	quoted, ok := strings.CutSuffix(rest, browserRuleSuffix)
	if !ok {
		return false
	}
	bin := unquoteShellSingle(quoted)
	return filepath.IsAbs(bin) && filepath.Base(bin) == "watchtower"
}

// InstallBrowserPermission adds the browser allow rule for bin to dir's
// .claude/settings.local.json: appended when none of ours is there, a
// stale-bin rule of ours replaced in place, a duplicate of ours dropped. The
// owner's rules and every other key are never touched; an exact match is a
// no-op, and a file whose shape is not known is refused and never written.
func InstallBrowserPermission(dir, bin string) (bool, error) {
	want := browserAllowRule(bin)
	return editCleanupRules(dir, func(allow []any) ([]any, bool) {
		return upsertRule(allow, want, isOurBrowserRule)
	}, func(_, target string, settings map[string]any, mode os.FileMode) error {
		return WriteSettings(target, settings, mode)
	})
}

// RemoveBrowserPermission removes every browser allow rule of ours from
// dir's .claude/settings.local.json; the owner's rules stay, and an allow
// list, a permissions object and a file left empty are dropped. A missing
// file stays missing.
func RemoveBrowserPermission(dir string) (bool, error) {
	if _, _, existed, err := readSettings(settingsLocalPath(dir)); err != nil || !existed {
		return false, err
	}
	return editCleanupRules(dir, func(allow []any) ([]any, bool) {
		kept := slices.DeleteFunc(slices.Clone(allow), isOurBrowserRule)
		return kept, len(kept) != len(allow)
	}, writeOrDropSettings)
}

// HasBrowserPermission reports whether a browser allow rule of ours, from
// any watchtower binary, is in dir's .claude/settings.local.json.
func HasBrowserPermission(dir string) (bool, error) {
	file := settingsLocalPath(dir)
	settings, _, existed, err := readSettings(file)
	if err != nil || !existed {
		return false, err
	}
	if err := checkOwnedShapes(settings, file); err != nil {
		return false, err
	}
	_, allow, err := allowRules(settings, file)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(allow, isOurBrowserRule), nil
}
