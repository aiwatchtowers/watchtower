package codex

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"watchtower/internal/coach"
)

var ruleCat = CodexRuleLine([]string{"cat"})

func TestCodexSafeAllowTable_EqualsClaudeTable(t *testing.T) {
	claude := map[string]bool{}
	for _, v := range coach.SafeAllowVerbs() {
		claude[strings.Join(strings.Fields(v), " ")] = true
	}
	codex := map[string]bool{}
	for _, p := range codexSafeAllowPatterns {
		codex[strings.Join(p, " ")] = true
	}
	assert.Equal(t, claude, codex)
	assert.Len(t, codexSafeAllowPatterns, len(codex), "no repeats")
}

func TestCodexRuleLine_Format(t *testing.T) {
	// Codex's own serialization (execpolicy amend.rs): JSON tokens joined by ", ".
	assert.Equal(t, `prefix_rule(pattern=["go", "test"], decision="allow")`, CodexRuleLine([]string{"go", "test"}))
	assert.Equal(t, `prefix_rule(pattern=["cat"], decision="allow")`, CodexRuleLine([]string{"cat"}))
}

func TestCodexSafeAllowRule(t *testing.T) {
	for _, p := range codexSafeAllowPatterns {
		assert.True(t, CodexSafeAllowRule(CodexRuleLine(p)), p)
	}
	for _, l := range []string{
		`prefix_rule(pattern=["rm"], decision="allow")`,
		`prefix_rule(pattern=["go", "test", "-exec"], decision="allow")`,
		`prefix_rule(pattern=["go", "test"], decision="prompt")`,
		`prefix_rule(pattern=["go",  "test"], decision="allow")`,
		` prefix_rule(pattern=["go", "test"], decision="allow")`,
		`prefix_rule(pattern=["make"], decision="allow")`,
		"",
	} {
		assert.False(t, CodexSafeAllowRule(l), l)
	}
}

func TestRemoveCodexRules(t *testing.T) {
	assert.Equal(t, "a\nb\n", removeCodexRules("a\n"+ruleCat+"\nb\n", []string{ruleCat}))
	assert.Equal(t, "a\n", removeCodexRules("a\n"+ruleCat, []string{ruleCat}))
	assert.Equal(t, ruleCat+"\n", removeCodexRules(ruleCat+"\n"+ruleCat+"\n", []string{ruleCat}), "one occurrence")
	assert.Equal(t, "a\n", removeCodexRules("a\n", []string{ruleCat}), "missing line skipped")
}
