package connectorpolicy

import "testing"

// IsBrowserCall is the gate's own reading of a line as one plain browser
// call: what it refuses to read, compound lines and other programs are not.
func TestIsBrowserCall(t *testing.T) {
	h := newBuiltinHome(t)
	bin := browserBin(t, h)
	p := h.policy(h.repo)
	for _, line := range []string{
		"watchtower browser open https://example.com/a/b",
		"  watchtower browser read\t--json  ",
		"watchtower browser read --mode text --max-chars=500",
		"watchtower browser act o3 type 'two words'",
		"watchtower browser eval 'document.querySelector(\"a\").href'",
		"watchtower browser login example.com",
		"'" + bin + "' browser screenshot",
	} {
		if !IsBrowserCall(bash(line).Input) {
			t.Errorf("%q is one browser call", line)
		}
		wantBrowserAllowed(t, line, p.Decide(bash(line)))
	}
	for _, line := range []string{
		"", "ls -la", "watchtower browser", "watchtower browser status", "watchtower browser enable", "watchtower browser log --chat 3",
		"watchtower --config x browser read", "watchtower browser read --config x", "watchtower browserread",
		"echo watchtower browser read", "env A=1 watchtower browser read", "mywatchtower browser read",
		"./watchtower browser read", "/usr/bin/other browser read", "/opt/../bin/watchtower browser read",
		"watchtower browser read && echo x", "watchtower browser read; id", "watchtower browser read | head",
		"watchtower browser read > out.txt", "watchtower browser eval $(id)", "watchtower browser eval \"$HOME\"",
		"watchtower browser read\nid", "watchtower browser act o3 type 'open", "watchtower browser act o3 type 'don'\\''t'",
	} {
		if IsBrowserCall(bash(line).Input) {
			t.Errorf("%q is not one plain browser call", line)
		}
	}
	for _, input := range []string{"", "{}", "[]", "null", "not json", `{"command":null}`, `{"command":["watchtower browser read"]}`} {
		if IsBrowserCall([]byte(input)) {
			t.Errorf("input %q has no command to read", input)
		}
	}
}
