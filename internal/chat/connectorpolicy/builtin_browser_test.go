package connectorpolicy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"watchtower/internal/db"
)

// wantBrowserAllowed fails unless line runs without a card and without a rule.
func wantBrowserAllowed(t *testing.T, line string, d Decision) {
	t.Helper()
	if d.Verdict != Allow || d.AlwaysKey != "" || d.AlwaysKeys != nil {
		t.Errorf("%q = %+v; want Allow with no rule", line, d)
	}
}

// pinSelf makes bin the running binary.
func pinSelf(t *testing.T, bin string) {
	t.Helper()
	saved := selfBinary
	t.Cleanup(func() { selfBinary = saved })
	selfBinary = func() (string, error) { return bin, nil }
}

// pinChildPATH is the PATH a bare program name is looked up in.
func pinChildPATH(t *testing.T, path string) {
	t.Helper()
	saved := childPATH
	t.Cleanup(func() { childPATH = saved })
	childPATH = func() string { return path }
}

func putProgram(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o700); err != nil {
		t.Fatal(err)
	}
}

// putLink is symlink with link's folder made first.
func putLink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	symlink(t, target, link)
}

// browserBin puts an executable named watchtower into a folder under home
// with a space in its name (the installed CLI's has one) and makes it the
// running binary.
func browserBin(t *testing.T, h builtinHome) string {
	t.Helper()
	bin := filepath.Join(h.home, "App Support", "bin", "watchtower")
	putProgram(t, bin)
	pinSelf(t, bin)
	return bin
}

// #3215 spec §9.2: one plain browser verb runs without a card.
func TestBashRules_CompoundBrowserVerbAllows(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo)
	bin := browserBin(t, h)
	link := filepath.Join(h.home, "links", "watchtower")
	putLink(t, bin, link)
	for _, line := range []string{
		"watchtower browser open https://example.com/a/b",
		"watchtower browser read",
		"  watchtower browser read\t--json  ",
		"watchtower browser read --mode text --find 'sign in' --offset 100 --max-chars=500 --json",
		"watchtower browser act o3 click",
		`watchtower browser act o3 type "two words"`,
		"watchtower browser eval document.title",
		"watchtower browser screenshot --json",
		"watchtower browser login example.com",
		"'" + bin + "' browser read",
		`"` + bin + `" browser act o3 click`,
		link + " browser read",
	} {
		wantBrowserAllowed(t, line, p.Decide(bash(line)))
	}
}

// #3215 spec §9.2: anything that is not exactly one plain browser verb keeps
// its card, with no Allow always, whatever rule the owner has.
func TestBashRules_CompoundBrowserVerbCards(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo, rule("Bash", "watchtower browser"), rule("Bash", "watchtower"))
	bin := browserBin(t, h)
	other := filepath.Join(h.home, "other", "watchtower")
	putProgram(t, other)
	for _, line := range []string{
		// Compound lines, redirects, background, here-documents, newlines.
		"watchtower browser read; rm -rf x",
		"watchtower browser read | tee f",
		"watchtower browser read && ls",
		"watchtower browser read || ls",
		"cd sub && watchtower browser read",
		"watchtower browser read > f",
		"watchtower browser read 2>/dev/null",
		"watchtower browser read < f",
		"watchtower browser read &",
		"watchtower browser read\ntouch x",
		"watchtower browser read\r",
		"watchtower browser eval - <<EOF\nx\nEOF",
		"(watchtower browser read)",
		"{ watchtower browser read; }",
		"! watchtower browser read",
		"watchtower browser read # note",
		// Environment prefixes and wrappers.
		"FOO=1 watchtower browser read",
		"env watchtower browser read",
		"command watchtower browser read",
		"nohup watchtower browser read",
		"sh -c 'watchtower browser read'",
		// The owner's verbs, unknown and missing verbs.
		"watchtower browser enable",
		"watchtower browser disable",
		"watchtower browser status",
		"watchtower browser log",
		"watchtower browser close",
		"watchtower browser Read",
		"watchtower browser",
		"watchtower",
		"watchtower browsers read",
		"watchtower read browser",
		"watchtower actions browser read",
		// Global flags, and flags no browser verb has, before and after.
		"watchtower --workspace acme browser read",
		"watchtower --config f.yaml browser read",
		"watchtower browser --json read",
		"watchtower browser read --config f.yaml",
		"watchtower browser read --config=f.yaml",
		"watchtower browser read '--config=f.yaml'",
		"watchtower browser read --workspace acme",
		"watchtower browser read --provider codex",
		"watchtower browser read --verbose",
		"watchtower browser read -v",
		"watchtower browser read --jsonx",
		"watchtower browser read --help",
		"watchtower browser read -- x",
		// Quotes, escapes, expansions, globs.
		`watch\tower browser read`,
		`watchtower browser rea\d`,
		"watch'tower' browser read",
		"'watchtower' browser read",
		"watchtower browser 'read",
		"watchtower $(id) browser read",
		"watchtower browser eval $(id)",
		"watchtower browser eval `id`",
		"watchtower browser open $URL",
		`watchtower browser eval "$URL"`,
		"watchtower browser eval 'a;b'",
		"watchtower browser act o3 type *",
		"watchtower browser act o3 type a?",
		"watchtower browser act o3 type {a,b}",
		"watchtower browser act o3 type [a]",
		"watchtower browser eval =ls",
		"watchtower\u00a0browser read",
		// Other programs.
		"./watchtower browser read",
		"bin/watchtower browser read",
		"Watchtower browser read",
		"watchtower2 browser read",
		other + " browser read",
		"'" + other + "' browser read",
		"'" + bin + "'x browser read",
		"'" + bin + "'",
		"'" + bin + "' --config f.yaml browser read",
		"'" + bin + "' browser enable",
		"'" + bin + "' browser read; ls",
		"'" + bin + "' browser read 'x",
		"'" + filepath.Dir(bin) + "/../bin/watchtower' browser read",
		"'bin/watchtower' browser read",
		strings.ReplaceAll(bin, " ", `\ `) + " browser read",
	} {
		wantNoKeys(t, line, p.Decide(bash(line)))
	}
}

// The exception opens no secret: a browser line naming one keeps the
// credentials card, while the installed binary's own folder (in the data
// folder the gate guards) is no reason for one.
func TestBashRules_CompoundBrowserVerbSecrets(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo)
	for _, line := range []string{
		"watchtower browser open file://" + h.home + "/.ssh/id_rsa",
		"watchtower browser act o3 type " + h.home + "/.config/watchtower/config.yaml",
	} {
		if d := p.Decide(bash(line)); d.Verdict != Ask || !d.TouchesCredentials || d.AlwaysKeys != nil {
			t.Errorf("%q = %+v; want a credentials card", line, d)
		}
	}
	bin := filepath.Join(h.home, "Library", "Application Support", "Watchtower", "bin", "watchtower")
	putProgram(t, bin)
	pinSelf(t, bin)
	line := "'" + bin + "' browser read"
	wantBrowserAllowed(t, line, p.Decide(bash(line)))
	for _, line := range []string{"'" + bin + "' browser enable", "'" + bin + "' actions list"} {
		wantNoKeys(t, line, p.Decide(bash(line)))
	}
}

// A program the chat could have written runs only behind a card: a bare
// watchtower that a PATH folder of the chat's would supply, or the running
// binary itself in the chat's folders or under an owner's Edit rule.
func TestBashRules_CompoundBrowserVerbWritableProgram(t *testing.T) {
	h := newBuiltinHome(t)
	const line = "watchtower browser read"
	tools, clean := filepath.Join(h.home, "tools"), filepath.Join(h.home, "clean")
	into, linked := filepath.Join(h.home, "into"), filepath.Join(h.home, "linked")
	own, ruled := filepath.Join(h.repo, "watchtower"), filepath.Join(clean, "watchtower")
	putProgram(t, own)
	putProgram(t, ruled)
	symlink(t, h.repo, into)
	putLink(t, own, filepath.Join(linked, "watchtower"))
	// Out again: the file is the owner's, the link to it the chat's.
	outBin, outDir := filepath.Join(h.repo, "bin"), filepath.Join(h.home, "out")
	putLink(t, ruled, filepath.Join(outBin, "watchtower"))
	symlink(t, outBin, outDir)
	// The middle hop is the chat's: a file link and a folder link.
	midFile, midDir := filepath.Join(h.home, "midfile"), filepath.Join(h.home, "middir")
	putLink(t, filepath.Join(outBin, "watchtower"), filepath.Join(midFile, "watchtower"))
	putLink(t, clean, filepath.Join(h.repo, "hop"))
	symlink(t, filepath.Join(h.repo, "hop"), midDir)
	// The workbench's folder in another case and another Unicode form.
	upper := filepath.Join(h.home, "src", "ACME", "bin")
	cafe := filepath.Join(h.home, "src", "caf\u00e9")
	putLink(t, ruled, filepath.Join(cafe, "watchtower"))
	// An unrelated program, and a file that does not run, in the owner's folders.
	stray, plain := filepath.Join(h.home, "stray"), filepath.Join(h.home, "plain")
	putProgram(t, filepath.Join(stray, "watchtower"))
	if err := os.Mkdir(plain, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(plain, "watchtower"), "x")
	ruleLink := filepath.Join(h.home, "rulelink")
	symlink(t, clean, ruleLink)
	selfLink := filepath.Join(h.home, "selflink")
	putLink(t, ruled, filepath.Join(selfLink, "watchtower"))
	pinSelf(t, ruled)
	for _, tc := range []struct {
		name, path string
		rules      []db.ChatToolRule
		allow      bool
	}{
		{"a file in the chat's folder is not on PATH", "/usr/bin:" + clean, nil, true},
		{"in no PATH folder", "/usr/bin:/bin", nil, true},
		{"the chat's folder first", h.repo + ":" + clean, nil, false},
		{"the chat's folder after the found one", clean + ":" + h.repo, nil, true},
		{"a folder of the chat's not made yet", filepath.Join(h.repo, "new/bin") + ":" + clean, nil, false},
		{"the chat's own folder", h.work + ":" + clean, nil, false},
		{"a link into the chat's folder", into + ":" + clean, nil, false},
		{"a program linked into the chat's folder", linked, nil, false},
		{"a link of the chat's back out", outDir, nil, false},
		{"a link through a file link of the chat's", midFile, nil, false},
		{"a link through a folder link of the chat's", midDir, nil, false},
		{"the chat's folder in another case", upper, nil, false},
		{"an Edit rule's folder in another case", clean, []db.ChatToolRule{rule("Edit", filepath.Join(h.home, "CLEAN"))}, false},
		{"an Edit rule's missing folder in another case", filepath.Join(h.home, "soon") + ":" + clean, []db.ChatToolRule{rule("Edit", filepath.Join(h.home, "SOON"))}, false},
		{"an Edit rule on a link to the folder", clean, []db.ChatToolRule{rule("Edit", ruleLink)}, false},
		{"an unrelated program first", stray + ":" + clean, nil, false},
		{"an unrelated program after the found one", clean + ":" + stray, nil, true},
		{"a link to the running binary", selfLink, nil, true},
		{"a file that does not run, then the running binary", plain + ":" + clean, nil, true},
		{"a file that does not run, then the chat's folder", plain + ":" + h.repo, nil, false},
		{"an Edit rule's folder", tools + ":" + clean, []db.ChatToolRule{rule("Edit", tools)}, false},
		{"a relative entry", "node_modules/.bin:" + clean, nil, false},
		{"an empty entry", clean + ":", nil, false},
		{"a folder the gate may not touch", filepath.Join(h.home, "Documents/bin") + ":" + clean, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pinChildPATH(t, tc.path)
			d := h.policy(h.repo, tc.rules...).Decide(bash(line))
			if tc.allow {
				wantBrowserAllowed(t, line, d)
			} else {
				wantNoKeys(t, line, d)
			}
		})
	}
	pinSelf(t, own)
	wantNoKeys(t, own, h.policy(h.repo).Decide(bash(own+" browser read")))
	pinSelf(t, ruled)
	wantBrowserAllowed(t, ruled, h.policy(h.repo).Decide(bash(ruled+" browser read")))
	wantNoKeys(t, ruled, h.policy(h.repo, rule("Edit", clean)).Decide(bash(ruled+" browser read")))
	for _, dir := range []string{outDir, midFile, midDir, upper} {
		line := filepath.Join(dir, "watchtower") + " browser read"
		wantNoKeys(t, line, h.policy(h.repo).Decide(bash(line)))
	}
	pinChildPATH(t, filepath.Join(h.home, "src", "cafe\u0301"))
	wantNoKeys(t, "another Unicode form", h.policy(cafe).Decide(bash(line)))
	selfBinary = func() (string, error) { return "", os.ErrNotExist }
	wantNoKeys(t, ruled, h.policy(h.repo).Decide(bash(ruled+" browser read")))
}

// The exception is for a chat whose child carries its conversation id: a
// one-shot run inherits its environment and would drive the browser of the
// terminal session it was started from.
func TestBashRules_CompoundBrowserVerbNeedsConversation(t *testing.T) {
	h := newBuiltinHome(t)
	bin := browserBin(t, h)
	p := h.policy(h.repo)
	for _, line := range []string{"watchtower browser read", "'" + bin + "' browser read"} {
		p.Builtin.ConversationID = 1
		wantBrowserAllowed(t, line, p.Decide(bash(line)))
		p.Builtin.ConversationID = 0
		wantNoKeys(t, line, p.Decide(bash(line)))
	}
}
