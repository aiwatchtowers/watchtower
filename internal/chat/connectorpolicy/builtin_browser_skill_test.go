package connectorpolicy

import (
	"strings"
	"testing"

	"watchtower/internal/devpack"
)

// What the browser skill tells a chat about cards is what the gate does: the
// commands it shows run without one, also as browser_request names them, and
// the forms it warns of get one.
func TestBashRules_BrowserSkillExamples(t *testing.T) {
	h := newBuiltinHome(t)
	bin := browserBin(t, h)
	p := h.policy(h.repo)
	_, skill := devpack.BrowserSkill()
	for _, tc := range []struct {
		shown, args string // the skill's words, the arguments they stand for
		allowed     bool
	}{
		{"`open 'https://example.com/?q=1&x=2'`", "open 'https://example.com/?q=1&x=2'", true},
		{"`read --find 'sign in'`", "read --find 'sign in'", true},
		{"`eval 'document.title'`", "eval 'document.title'", true},
		{"`act o3 type \"don't\"`", "act o3 type \"don't\"", true},
		{`'don'\''t'`, `act o3 type 'don'\''t'`, false},
		{"plain ASCII and no `;`, `?`, `!` or `$`", "act o3 type \"don't \u0451\"", false},
		{"plain ASCII and no `;`, `?`, `!` or `$`", "act o3 type \"don't;\"", false},
		{"plain ASCII and no `;`, `?`, `!` or `$`", "act o3 type \"don't?\"", false},
		{"plain ASCII and no `;`, `?`, `!` or `$`", "act o3 type \"don't!\"", false},
		{"plain ASCII and no `;`, `?`, `!` or `$`", "act o3 type \"don't $x\"", false},
		{"`--find='sign in'`", "read --find='sign in'", false},
		{"`act o3 type -- -5`", "act o3 type -- -5", false},
	} {
		if !strings.Contains(string(skill), tc.shown) {
			t.Errorf("the skill does not show %s", tc.shown)
		}
		for _, program := range []string{"watchtower browser", devpack.BrowserCommand(bin)} {
			line := program + " " + tc.args
			if d := p.Decide(bash(line)); tc.allowed {
				wantBrowserAllowed(t, line, d)
			} else {
				wantNoKeys(t, line, d)
			}
		}
	}
}
