package connectorpolicy

import (
	"encoding/json"
	"errors"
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

// ranCommand is the command d lets run: line as sent, or its replacement.
func ranCommand(t *testing.T, line string, d Decision) string {
	t.Helper()
	if d.UpdatedInput == nil {
		return line
	}
	var in struct{ Command string }
	if err := json.Unmarshal(d.UpdatedInput, &in); err != nil {
		t.Fatal(err)
	}
	return in.Command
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

// sameOnDisk reports whether other, another spelling of the existing folder
// dir, opens dir on this disk; false when nothing has that name.
func sameOnDisk(t *testing.T, dir, other string) bool {
	t.Helper()
	di, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	oi, err := os.Stat(other)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	return os.SameFile(di, oi)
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
		"watchtower browser eval a;b",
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
		d := p.Decide(bash(line))
		wantNoKeys(t, line, d)
		if d.UpdatedInput != nil {
			t.Errorf("%q: a card carries the rewritten input %s", line, d.UpdatedInput)
		}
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
		d := p.Decide(bash(line))
		wantNoKeys(t, line, d)
		if d.UpdatedInput != nil {
			t.Errorf("%q: rewritten in a one-shot run: %s", line, d.UpdatedInput)
		}
	}
}

// A bare watchtower becomes the running binary's quoted path, so neither
// PATH nor the owner's aliases and functions pick the program; every other
// byte of the command, and every other field, stays as sent.
func TestBashRules_CompoundBrowserVerbRunsSelf(t *testing.T) {
	h := newBuiltinHome(t)
	for _, tc := range []struct{ name, bin, quoted string }{
		{"a plain path", h.home + "/plain/watchtower", "'" + h.home + "/plain/watchtower'"},
		{"a path with a space", h.home + "/App Support/watchtower", "'" + h.home + "/App Support/watchtower'"},
		{"a path with a quote", h.home + "/it's mine/watchtower", "'" + h.home + `/it'\''s mine/watchtower'`},
		{"a path with shell characters", h.home + "/a$(id)`b`\"/watchtower", "'" + h.home + "/a$(id)`b`\"/watchtower'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			putProgram(t, tc.bin)
			pinSelf(t, tc.bin)
			p := h.policy(h.repo)
			for _, args := range []string{
				" browser read", "\tbrowser  read\t--json  ", ` browser act o3 type "two  words"`,
				" browser act o3 type 'watchtower  it'", " browser open https://example.com/watchtower",
			} {
				for _, lead := range []string{"", " \t"} {
					line := lead + "watchtower" + args
					d := p.Decide(bash(line))
					wantBrowserAllowed(t, line, d)
					if got, want := ranCommand(t, line, d), lead+tc.quoted+args; got != want {
						t.Errorf("%q runs %q; want %q", line, got, want)
					}
				}
			}
		})
	}
	bin := browserBin(t, h)
	p := h.policy(h.repo, rule("Bash", "git status"))
	raw := `{"timeout":12345678901234567890,"command":"watchtower browser read","description":"<a> & b","run_in_background":true,"x":{"b":[1.50,null]}}`
	d := p.Decide(Call{Tool: "Bash", Input: json.RawMessage(raw)})
	var sent, got map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &sent) != nil || json.Unmarshal(d.UpdatedInput, &got) != nil {
		t.Fatalf("UpdatedInput = %s", d.UpdatedInput)
	}
	if c := string(got["command"]); c != `"'`+bin+`' browser read"` {
		t.Errorf("command = %s", c)
	}
	for k, v := range sent {
		if k != "command" && string(got[k]) != string(v) {
			t.Errorf("%s = %s; want %s", k, got[k], v)
		}
	}
	if len(got) != len(sent) {
		t.Errorf("fields = %s; want those of %s", d.UpdatedInput, raw)
	}
	// Already the binary's own path, or no browser call: as sent.
	for _, line := range []string{"'" + bin + "' browser read", `"` + bin + `" browser read`, "git status"} {
		if d := p.Decide(bash(line)); d.Verdict != Allow || d.UpdatedInput != nil {
			t.Errorf("%q = %+v; want Allow as sent", line, d)
		}
	}
}

// Whatever "watchtower" PATH would supply, the chat's own included, is not
// what runs.
func TestBashRules_CompoundBrowserVerbIgnoresPATH(t *testing.T) {
	h := newBuiltinHome(t)
	bin := browserBin(t, h)
	stray := filepath.Join(h.home, "stray")
	putProgram(t, filepath.Join(stray, "watchtower"))
	putProgram(t, filepath.Join(h.repo, "watchtower"))
	const line = "watchtower browser read"
	for _, path := range []string{stray + ":/usr/bin", h.repo + ":" + filepath.Dir(bin), "/usr/bin:/bin", "node_modules/.bin:/bin", "/bin:"} {
		pinChildPATH(t, path)
		d := h.policy(h.repo).Decide(bash(line))
		wantBrowserAllowed(t, line, d)
		if got := ranCommand(t, line, d); got != "'"+bin+"' browser read" {
			t.Errorf("PATH %q: runs %q; want the running binary", path, got)
		}
	}
}

// A program the chat could have written runs only behind a card: the running
// binary in the chat's folders or under an owner's Edit rule, or reached
// through a step that is. By name and by path alike.
func TestBashRules_CompoundBrowserVerbWritableProgram(t *testing.T) {
	h := newBuiltinHome(t)
	tools, clean := filepath.Join(h.home, "tools"), filepath.Join(h.home, "clean")
	into, linked := filepath.Join(h.home, "into"), filepath.Join(h.home, "linked")
	own, ruled := filepath.Join(h.repo, "watchtower"), filepath.Join(clean, "watchtower")
	putProgram(t, own)
	putProgram(t, ruled)
	putProgram(t, filepath.Join(h.work, "watchtower"))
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
	ruleLink := filepath.Join(h.home, "rulelink")
	symlink(t, clean, ruleLink)
	selfLink := filepath.Join(h.home, "selflink")
	putLink(t, ruled, filepath.Join(selfLink, "watchtower"))
	for _, tc := range []struct {
		name, dir string
		rules     []db.ChatToolRule
		allow     bool
	}{
		{"the owner's folder", clean, nil, true},
		{"a link to the running binary", selfLink, nil, true},
		{"an Edit rule elsewhere", clean, []db.ChatToolRule{rule("Edit", tools)}, true},
		{"the chat's folder", h.repo, nil, false},
		{"a folder of the chat's not made yet", filepath.Join(h.repo, "new/bin"), nil, false},
		{"the chat's own folder", h.work, nil, false},
		{"a link into the chat's folder", into, nil, false},
		{"a program linked into the chat's folder", linked, nil, false},
		{"a link of the chat's back out", outDir, nil, false},
		{"a link through a file link of the chat's", midFile, nil, false},
		{"a link through a folder link of the chat's", midDir, nil, false},
		{"the chat's folder in another case", upper, nil, false},
		{"an Edit rule's folder", clean, []db.ChatToolRule{rule("Edit", clean)}, false},
		{"an Edit rule's folder in another case", clean, []db.ChatToolRule{rule("Edit", filepath.Join(h.home, "CLEAN"))}, false},
		{"an Edit rule's missing folder in another case", filepath.Join(h.home, "soon"), []db.ChatToolRule{rule("Edit", filepath.Join(h.home, "SOON"))}, false},
		{"an Edit rule on a link to the folder", clean, []db.ChatToolRule{rule("Edit", ruleLink)}, false},
		{"a folder the gate may not touch", filepath.Join(h.home, "Documents/bin"), nil, false},
		{"a relative path", "bin", nil, false},
		{"a path with ..", clean + "/../clean", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := tc.dir + "/watchtower"
			pinSelf(t, bin)
			for _, line := range []string{"watchtower browser read", bin + " browser read"} {
				d := h.policy(h.repo, tc.rules...).Decide(bash(line))
				if tc.allow {
					wantBrowserAllowed(t, line, d)
				} else {
					wantNoKeys(t, line, d)
				}
			}
		})
	}
	// Another spelling of the running binary that goes through the chat's.
	pinSelf(t, ruled)
	for _, dir := range []string{outDir, midFile, midDir, upper} {
		line := filepath.Join(dir, "watchtower") + " browser read"
		wantNoKeys(t, line, h.policy(h.repo).Decide(bash(line)))
	}
	// The other form names the chat's folder on a disk that takes the two for one
	// name (macOS). On one that keeps them apart (most of Linux) it is a folder of
	// its own, where the chat may not write: the program there is the owner's.
	decomposed := filepath.Join(h.home, "src", "cafe\u0301")
	sameFolder := sameOnDisk(t, cafe, decomposed)
	if !sameFolder {
		putProgram(t, filepath.Join(decomposed, "watchtower"))
	}
	pinSelf(t, filepath.Join(decomposed, "watchtower"))
	d := h.policy(cafe).Decide(bash("watchtower browser read"))
	if sameFolder {
		wantNoKeys(t, "another Unicode form", d)
	} else {
		wantBrowserAllowed(t, "a folder apart in another Unicode form", d)
		write := call("Write", map[string]any{"file_path": filepath.Join(decomposed, "watchtower"), "content": "x"})
		if w := h.policy(cafe).Decide(write); w.Verdict == Allow {
			t.Errorf("a write to the folder apart = %+v; want no Allow", w)
		}
	}
	selfBinary = func() (string, error) { return "", os.ErrNotExist }
	for _, line := range []string{"watchtower browser read", ruled + " browser read"} {
		wantNoKeys(t, line, h.policy(h.repo).Decide(bash(line)))
	}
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
		d := p.Decide(bash(line))
		wantNoKeys(t, line, d)
		if d.UpdatedInput != nil {
			t.Errorf("%q: rewritten in a one-shot run: %s", line, d.UpdatedInput)
		}
	}
}
