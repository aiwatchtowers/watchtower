package connectorpolicy

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const unplainReason = "not one plain command a rule may cover"

// D1: a compound line of ruled parts runs without a card.
func TestBashRules_CompoundAllRuledAllows(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo, rule("Bash", "git log"), rule("Bash", "head"))
	for _, line := range []string{
		"git log --oneline | head -5",
		"git log && head a.txt 2>/dev/null",
		"git log 2>&1 | head -5",
		"git log >/dev/null || head a.txt 1>/dev/null",
	} {
		if d := p.Decide(bash(line)); d.Verdict != Allow {
			t.Errorf("%q = %+v; want Allow", line, d)
		}
	}
}

// D1, Review Focus 2 and 4: the card offers the missing parts' keys, once
// each, in line order; a part no rule may cover means no Allow always.
func TestBashRules_CompoundOffersMissingKeys(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo, rule("Bash", "git log"))
	d := p.Decide(bash("git log | head -5 && wc -l a.txt"))
	want := []string{AlwaysKey("Bash", "head"), AlwaysKey("Bash", "wc")}
	if d.Verdict != Ask || !slices.Equal(d.AlwaysKeys, want) || d.AlwaysKey != want[0] ||
		d.AlwaysLabel != "Allow always “head”, “wc”" || d.Reason != "runs a command" {
		t.Errorf("missing head and wc = %+v", d)
	}

	p = h.policy(h.repo)
	d = p.Decide(bash("git status && git status"))
	if d.Verdict != Ask || !slices.Equal(d.AlwaysKeys, []string{AlwaysKey("Bash", "git status")}) ||
		d.AlwaysLabel != "Allow always “git status”" {
		t.Errorf("duplicate part = %+v; want one key", d)
	}

	for _, line := range []string{"cat a | sh", "git log | xargs rm"} {
		d = p.Decide(bash(line))
		if d.Verdict != Ask || d.AlwaysKeys != nil || d.AlwaysKey != "" || d.AlwaysLabel != "" ||
			!strings.HasPrefix(d.Reason, unplainReason) {
			t.Errorf("%q = %+v; want Ask, no keys, reason %q…", line, d, unplainReason)
		}
	}

	// A single plain command keeps today's key and label, in both fields.
	d = p.Decide(bash("ls -la"))
	if !slices.Equal(d.AlwaysKeys, []string{AlwaysKey("Bash", "ls")}) || d.AlwaysKey != AlwaysKey("Bash", "ls") ||
		d.AlwaysLabel != "Allow any “ls” command always" {
		t.Errorf("ls -la = %+v", d)
	}
}

// D1: shapes the reader cannot follow, too many parts, empty parts and
// redirects other than the allowed ones get no Allow always.
func TestBashRules_HiddenPartsRefused(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo)
	nine := strings.TrimSuffix(strings.Repeat("ls && ", 9), " && ")
	for _, line := range []string{
		"ls $(id)", "ls `id`", "(ls)", "{ ls; }", "ls &", "ls\nwc", "ls > out", "ls ;; ls", "ls;", nine,
		"ls # && rm x", "ls && ls # x",
	} {
		d := p.Decide(bash(line))
		if d.Verdict != Ask || d.AlwaysKeys != nil || d.AlwaysKey != "" {
			t.Errorf("%q = %+v; want Ask with no Allow always", line, d)
		}
	}
	// Eight parts is the limit, not past it.
	eight := strings.TrimSuffix(strings.Repeat("ls && ", 8), " && ")
	if d := p.Decide(bash(eight)); !slices.Equal(d.AlwaysKeys, []string{AlwaysKey("Bash", "ls")}) {
		t.Errorf("eight parts = %+v", d)
	}
}

// D3: "~/" at the start of a word is the chat's home for the check, and
// only the whole-word /dev/null redirects are dropped.
func TestBashRules_TildeAndNullRedirect(t *testing.T) {
	h := newBuiltinHome(t)
	x := filepath.Join(h.home, "x")
	if err := os.MkdirAll(x, 0o700); err != nil {
		t.Fatal(err)
	}
	p := h.policy(x)
	for _, line := range []string{"ls ~/x", "ls ~/x 2>/dev/null", "ls -la ~/x/"} {
		if d := p.Decide(bash(line)); d.Verdict != Ask || !slices.Equal(d.AlwaysKeys, []string{AlwaysKey("Bash", "ls")}) {
			t.Errorf("%q = %+v; want the ls key", line, d)
		}
	}
	if d := h.policy(x, rule("Bash", "ls")).Decide(bash("ls ~/x")); d.Verdict != Allow {
		t.Errorf("ls ~/x under the ls rule = %+v", d)
	}
	for _, line := range []string{
		"ls ~other/x", "ls 2> /dev/null", "ls >/dev/nullx", "ls \"2>/dev/null\"", "ls '>/dev/null'",
		"ls \"~/x\"", "ls --dir=~/x", "ls ~/../acme-outside",
	} {
		if d := p.Decide(bash(line)); d.AlwaysKeys != nil || d.AlwaysKey != "" || d.Verdict == Allow {
			t.Errorf("%q = %+v; want no Allow always", line, d)
		}
	}
	// "~/" outside the chat's folders is still out of scope.
	if d := p.Decide(bash("ls ~/Documents")); d.AlwaysKeys != nil || d.Verdict == Allow {
		t.Errorf("ls ~/Documents = %+v; want out of scope", d)
	}
}

// The secret check runs over the whole line before any part is read.
func TestBashRules_CompoundSecretMarked(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo, rule("Bash", "ls"), rule("Bash", "cat"))
	for _, line := range []string{
		"ls && cat " + filepath.Join(h.home, ".ssh", "id_rsa"),
		"ls | cat ~/.ssh/id_rsa",
	} {
		d := p.Decide(bash(line))
		if d.Verdict != Ask || !d.TouchesCredentials || d.AlwaysKeys != nil || d.AlwaysKey != "" {
			t.Errorf("%q = %+v; want a credentials card with no keys", line, d)
		}
	}
}

// Review Focus 1: a separator inside quotes is not split on, and the belt
// still refuses it there.
func TestBashRules_QuotedSeparatorNotSplit(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo, rule("Bash", "grep"), rule("Bash", "ls"))
	for _, line := range []string{`grep "a|b" f.txt && ls`, `grep 'a && b' f.txt`, `grep "a;b" f.txt | ls`} {
		d := p.Decide(bash(line))
		if d.Verdict != Ask || d.AlwaysKeys != nil || d.AlwaysKey != "" {
			t.Errorf("%q = %+v; want Ask with no Allow always", line, d)
		}
	}
}
