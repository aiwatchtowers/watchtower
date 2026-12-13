package coach

import (
	"errors"
	"fmt"

	"watchtower/internal/agentkind"
	"watchtower/internal/harness"
)

// CodexRules is the Codex rules-file dialect the coach's DestCodexRulesAllow
// edits are made and checked with: where the file lives, how Codex appends a
// rule and which rules are safe. It lives in the Codex harness module
// (internal/harness/codex), which imports this package, so the coach finds it
// through the harness registry instead of importing it.
type CodexRules interface {
	// CoachRulesRel is the rules file below the Codex home.
	CoachRulesRel() string
	// CoachAppendRules is text with the lines of add appended, each
	// newline-terminated as Codex appends them.
	CoachAppendRules(text, add string) string
	// CoachValidateRules checks a new text of the rules file: the old text
	// plus whole lines, each a safe rule the file does not have yet.
	CoachValidateRules(before, after string) error
	// CoachRemoveRules is text without one occurrence (the last) of each line
	// of rules; every other byte stays.
	CoachRemoveRules(text string, rules []string) string
}

// ErrNoCodexModule is a Codex rules edit in a binary without the Codex
// harness module registered: the edit is refused, never guessing the dialect.
var ErrNoCodexModule = errors.New("coach: the codex harness module is not registered")

var errCodexRulesMissing = errors.New("the Codex rules file does not exist")

var codexRulesKind = textFile{label: "default.rules", tmp: ".default.rules.coach-*",
	notRegular: fmt.Errorf("default.rules %w", errUnsafeFile), tooBig: fmt.Errorf("default.rules %w", errUnsafeFile),
	changed: errors.New("default.rules changed while it was being written"), missing: errCodexRulesMissing}

// codexRules is the registered Codex module's rules dialect.
func codexRules() (CodexRules, error) {
	h, err := harness.Lookup(harness.ID(agentkind.Codex))
	if err != nil {
		return nil, ErrNoCodexModule
	}
	d, ok := harness.As[CodexRules](h)
	if !ok {
		return nil, ErrNoCodexModule
	}
	return d, nil
}
