package connectorpolicy

import (
	"strings"
	"testing"
)

// BrowserVerb is the gate's own reading of a line as one plain browser call,
// and says its verb alone: what the gate refuses to read, a compound line and
// another program have none.
func TestBrowserVerb(t *testing.T) {
	h := newBuiltinHome(t)
	bin := browserBin(t, h)
	p := h.policy(h.repo)
	for line, want := range map[string]string{
		"watchtower browser open https://example.com/a/b":              "open",
		"  watchtower browser read\t--json  ":                          "read",
		"watchtower browser read --mode text --max-chars=500":          "read",
		"watchtower browser act o3 type 'two words'":                   "act",
		"watchtower browser eval 'document.querySelector(\"a\").href'": "eval",
		"watchtower browser login example.com":                         "login",
		"'" + bin + "' browser screenshot":                             "screenshot",
	} {
		if got := BrowserVerb(bash(line).Input); got != want {
			t.Errorf("%q: verb %q, want %q", line, got, want)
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
		if got := BrowserVerb(bash(line).Input); got != "" {
			t.Errorf("%q is not one plain browser call, got %q", line, got)
		}
	}
	for _, input := range []string{"", "{}", "[]", "null", "not json", `{"command":null}`, `{"command":["watchtower browser read"]}`} {
		if BrowserVerb([]byte(input)) != "" {
			t.Errorf("input %q has no command to read", input)
		}
	}
}

// TestBrowserVerb_OtherProgramIsNotScanned: every open Bash step asks for its
// verb on each feed read, so a line of another program ends at its name: a
// long one costs no more than a short one. Reading the JSON is counted off: from
// Go 1.27 on it allocates once more for a long string.
func TestBrowserVerb_OtherProgramIsNotScanned(t *testing.T) {
	allocs := func(words int) float64 {
		input := bash("cat" + strings.Repeat(" a", words)).Input
		reading := testing.AllocsPerRun(100, func() {
			in, err := parseObject(input)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok, err := in.str("command"); err != nil || !ok {
				t.Fatalf("no command: %v", err)
			}
		})
		return testing.AllocsPerRun(100, func() {
			if got := BrowserVerb(input); got != "" {
				t.Fatalf("verb %q of another program", got)
			}
		}) - reading
	}
	if short, long := allocs(1), allocs(5000); long > short {
		t.Errorf("a long line of another program is scanned: %v allocations, a short one %v", long, short)
	}
}
