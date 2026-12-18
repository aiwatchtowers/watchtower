package connectorpolicy

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// quotedBrowserLines are lines a single-quoted argument lets through
// (ask #2758), with the words the CLI must get.
var quotedBrowserLines = []struct {
	line  string
	words []string
}{
	{"watchtower browser eval 'a;b'", []string{"eval", "a;b"}},
	{"watchtower browser open 'https://example.com/?q=1&x=2#top'", []string{"open", "https://example.com/?q=1&x=2#top"}},
	{"watchtower browser eval 'document.querySelectorAll(\"a\").length; $(id) `id`'", []string{"eval", "document.querySelectorAll(\"a\").length; $(id) `id`"}},
	{`watchtower browser eval 'x => !x && /\d+\'  --json`, []string{"eval", `x => !x && /\d+\`, "--json"}},
	{"watchtower browser eval 'a | b > f < g >> h 2>&1 & c'", []string{"eval", "a | b > f < g >> h 2>&1 & c"}},
	{"watchtower browser eval '!! !$ !x ${HOME} {a,b} [c] *.go ~ =ls ^x # note'", []string{"eval", "!! !$ !x ${HOME} {a,b} [c] *.go ~ =ls ^x # note"}},
	{"watchtower 'browser' 'read'  --find \"a b\" --mode=text", []string{"read", "--find", "a b", "--mode=text"}},
	{"watchtower browser eval '=ls'", []string{"eval", "=ls"}},
	{"watchtower browser act o3 type 'Привет, мир — «ё» 100 €'", []string{"act", "o3", "type", "Привет, мир — «ё» 100 €"}},
	{"watchtower browser act o3 type '日本語 😀'", []string{"act", "o3", "type", "日本語 😀"}},
	{"watchtower browser act 'o3' 'type' ''", []string{"act", "o3", "type", ""}},
	{"watchtower browser act o3 type ' a  b '\t", []string{"act", "o3", "type", " a  b "}},
	{"watchtower browser act o3 type \"it's\" 'a;b'", []string{"act", "o3", "type", "it's", "a;b"}},
	{"watchtower browser read --find 'a (b)?' '--json'", []string{"read", "--find", "a (b)?", "--json"}},
	{"watchtower browser act o3 type '@f'", []string{"act", "o3", "type", "@f"}},
	{"watchtower browser eval '" + strings.Repeat("a;b ", 200) + "'", []string{"eval", strings.Repeat("a;b ", 200)}},
}

// ask #2758: an argument that is one whole single-quoted word may hold any
// printable character.
func TestBashRules_CompoundBrowserVerbQuotedAllows(t *testing.T) {
	h := newBuiltinHome(t)
	bin := browserBin(t, h)
	p := h.policy(h.repo)
	for _, tc := range quotedBrowserLines {
		args := strings.TrimPrefix(tc.line, "watchtower")
		for _, line := range []string{tc.line, "'" + bin + "'" + args} {
			d := p.Decide(bash(line))
			wantBrowserAllowed(t, line, d)
			if got := ranCommand(t, line, d); got != "'"+bin+"'"+args {
				t.Errorf("%q runs %q", line, got)
			}
		}
	}
}

// Around and inside the quotes, everything else keeps its card.
func TestBashRules_CompoundBrowserVerbQuotedCards(t *testing.T) {
	h := newBuiltinHome(t)
	browserBin(t, h)
	p := h.policy(h.repo, rule("Bash", "watchtower browser"), rule("Bash", "watchtower"))
	for _, args := range []string{
		// A second command, a redirect or anything glued after the quote.
		"eval 'x';id", "eval 'x'&&id", "eval 'x' ; id", "eval 'x'|sh", "eval 'x' > f", "eval 'x' & id", "eval 'x'>f",
		"eval 'x'&", "eval 'x' # y", "eval 'x'\nid", "eval 'x'$(id)", "eval 'x'`id`", "eval 'x' $(id)", "eval ';' \"$(id)\"",
		// Quotes glued to other text, and open ones.
		"eval a'b'", "eval 'a'b", "eval 'a''b'", `eval 'a'\''b'`, "eval 'a'\"b\"", "eval \"a\"'b'",
		"eval ''''", "eval $'a;b'", "read --find='x'", "read '--find'='x'", "eval 'a;b", "eval '", "eval 'a' '", "eval 'a' 'b;c",
		// The same characters in double quotes or bare.
		`eval "a;b"`, `eval "a?b"`, `eval "a!b"`, "eval \"`id`\"", "eval \"\u0451\"", "eval a;b", "eval a?b", "eval \u0451",
		"open https://example.com/?q=1", `eval "'a;b'"`, `eval "a 'b;c' d"`,
		// What zsh expands bare with an option the owner may have set.
		"eval a^b", "eval a==ls", "eval a=b:=ls",
		// What any zsh expands: a "=" with nothing before it but empty quotes.
		`eval ""=ls`, `eval """"=ls`, `act o3 type ""=ls`,
		// More words than the gate places, each a path to a check.
		"eval '" + strings.Repeat("a ", 1100) + "'",
		// Control characters, line breaks, invalid and invisible text.
		"eval 'a\nb'", "eval 'a\rb'", "eval 'a\x00b'", "eval 'a\tb'", "eval \"a\tb\"", "eval 'a\x1bb'", "eval 'a\x7fb'", "eval 'a\u0085b'",
		"eval 'a\u2028b'", "eval 'a\u2029b'", "eval 'a\u202eb'", "eval 'a\u2066b'", "eval 'a\u200bb'", "eval 'a\u200db'", "eval 'a\ufeffb'",
		"eval 'a\u00adb'", "eval 'a\u00a0b'", "eval 'a\u3000b'", "eval 'a\u3164b'", "eval 'a\u034fb'", "eval 'a\ufe0fb'", "eval 'a\U000e0101b'",
		"eval 'a\U000e0041b'", "eval 'a\ue000b'", "eval 'a\ufffdb'", "eval 'a\u2800b'", "eval '\u05d0'", "eval '\u0627'", "eval '\u0661'",
		"eval '\u0301a'",
		// Flags, quoted: the CLI sees no quotes.
		"read '--config=f.yaml'", "read '--config' f.yaml", "read '--workspace' 'acme'", "eval '-v'", "eval '--'", "eval '-'",
		"eval '--help;x'", "read --find '--config=f;x'",
		// The verb stays one of the six.
		"enable 'a;b'", "'enable' 'a'", "'read;x'", "'' read 'a;b'", "'' 'read' 'a;b'",
	} {
		line := "watchtower browser " + args
		d := p.Decide(bash(line))
		wantNoKeys(t, line, d)
		if d.UpdatedInput != nil {
			t.Errorf("%q: a card carries a rewritten input", line)
		}
	}
	// Go reads invalid UTF-8 and a lone surrogate in JSON as U+FFFD, while
	// the CLI would run what was sent.
	for _, raw := range []string{"{\"command\":\"watchtower browser eval 'a\xffb'\"}", `{"command":"watchtower browser eval 'a\ud800b'"}`} {
		wantNoKeys(t, raw, p.Decide(Call{Tool: "Bash", Input: json.RawMessage(raw)}))
	}
	if words, ok := browserWords(" browser eval 'a\xffb'"); ok {
		t.Errorf("invalid UTF-8 read as %q", words)
	}
}

// The secret check reads what the quotes hold.
func TestBashRules_CompoundBrowserVerbQuotedSecrets(t *testing.T) {
	h := newBuiltinHome(t)
	browserBin(t, h)
	key := filepath.Join(h.home, ".ssh", "id_rsa")
	writeFile(t, key, "k")
	for _, name := range []string{"notes", "a b;c", "a$b"} {
		symlink(t, key, filepath.Join(h.repo, name))
	}
	p := h.policy(h.repo)
	for _, args := range []string{
		"open 'file://" + key + "?a&b'", "act o3 type '" + key + "'", "act o3 type '~/.ssh/id_rsa'",
		"act o3 type '$HOME/.ssh/id_rsa'", "eval 'read(\"~/.ssh/id_rsa\"); x'", "act o3 type 'notes'", "act o3 type 'a b;c'",
		// A "$" in single quotes is no variable: the name is placed as it stands.
		"act o3 type 'a$b'",
		"read --find '--find=notes'",
	} {
		line := "watchtower browser " + args
		if d := p.Decide(bash(line)); d.Verdict != Ask || !d.TouchesCredentials || d.AlwaysKeys != nil || d.UpdatedInput != nil {
			t.Errorf("%q = %+v; want a credentials card", line, d)
		}
	}
}

// browserShells are the shells on this machine that Claude Code may run a
// command in, each plain and with the options an rc file may have set that
// change how words read. Only zsh may be missing, and not on a Mac.
func browserShells(t testing.TB) [][]string {
	t.Helper()
	return slices.DeleteFunc(slices.Clone(allBrowserShells), func(sh []string) bool {
		_, err := os.Stat(sh[0])
		if err == nil {
			return false
		}
		if sh[0] != "/bin/zsh" || runtime.GOOS == "darwin" || !os.IsNotExist(err) {
			t.Fatalf("%s is needed: %v", sh[0], err)
		}
		t.Logf("left out, not on this machine: %v", sh)
		return true
	})
}

var allBrowserShells = [][]string{
	{"/bin/zsh", "-f", "-c"},
	{
		"/bin/zsh", "-f", "-o", "rcquotes", "-o", "extendedglob", "-o", "interactivecomments", "-o", "cshjunkiequotes",
		"-o", "magicequalsubst", "-o", "globsubst", "-o", "shwordsplit", "-o", "braceccl", "-c",
	},
	{"/bin/bash", "--norc", "--noprofile", "-c"},
	{"/bin/bash", "--norc", "--noprofile", "-O", "extglob", "-O", "nullglob", "-c"},
}

// browserShellLab runs lines in real shells: self prints its arguments, any
// program on PATH leaves a mark, and the working folder must stay empty.
type browserShellLab struct {
	self, path, work string
	shells           [][]string
}

func newBrowserShellLab(t testing.TB) browserShellLab {
	t.Helper()
	root := t.TempDir()
	lab := browserShellLab{self: filepath.Join(root, "it's me", "watchtower"), path: filepath.Join(root, "path"), work: filepath.Join(root, "work"), shells: browserShells(t)}
	for _, d := range []string{filepath.Dir(lab.self), lab.path, lab.work} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	script := func(p, body string) {
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	script(lab.self, `printf '%s\0' "$#" "$@"`)
	for _, name := range []string{"id", "sh", "ls", "cat", "a", "b", "x", "watchtower", "browser"} {
		script(filepath.Join(lab.path, name), "echo ran > "+shellQuoted(filepath.Join(lab.work, "ran")))
	}
	return lab
}

// check fails unless every shell gives self exactly words for line (its
// program word already self's path) and does nothing else.
func (lab browserShellLab) check(t testing.TB, line string, words []string) {
	t.Helper()
	want := strings.Join(append([]string{strconv.Itoa(len(words))}, words...), "\x00") + "\x00"
	for _, sh := range lab.shells {
		// As it stands, and through eval as Claude Code runs it.
		for _, text := range []string{line, "eval " + shellQuoted(line)} {
			if out, err := lab.run(sh, text); err != nil || out != want {
				t.Errorf("%v %q: got %q, %v; want %q", sh, text, out, err, want)
			}
		}
	}
	left, err := os.ReadDir(lab.work)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range left {
		t.Errorf("%q made %s", line, e.Name())
		_ = os.Remove(filepath.Join(lab.work, e.Name()))
	}
}

// run is text in one shell; whatever it started is gone on return.
func (lab browserShellLab) run(sh []string, text string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, sh[0], append(slices.Clone(sh[1:]), text)...)
	cmd.Dir, cmd.Env = lab.work, []string{"PATH=" + lab.path, "HOME=" + lab.work, "LANG=en_US.UTF-8"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	killGroup := func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.Cancel, cmd.WaitDelay = killGroup, time.Second
	out, err := cmd.CombinedOutput()
	if cmd.Process != nil {
		_ = killGroup()
	}
	return string(out), err
}

// Every line let through is one command to a real shell too, with the words
// the gate read.
func TestBashRules_CompoundBrowserVerbShellsAgree(t *testing.T) {
	h := newBuiltinHome(t)
	lab := newBrowserShellLab(t)
	pinSelf(t, lab.self)
	p := h.policy(h.repo)
	for _, tc := range quotedBrowserLines {
		d := p.Decide(bash(tc.line))
		wantBrowserAllowed(t, tc.line, d)
		want := append([]string{"browser"}, tc.words...)
		if got, ok := browserWords(strings.TrimPrefix(tc.line, "watchtower")); !ok || !slices.Equal(got, want) {
			t.Errorf("%q read as %q, %v; want %q", tc.line, got, ok, want)
		}
		lab.check(t, ranCommand(t, tc.line, d), want)
	}
	// The check itself sees a second command, a made file and other words.
	for _, bad := range []string{"; id", "$(id)", "> f", "a b"} {
		rec := &recordingTB{TB: t}
		lab.check(rec, shellQuoted(lab.self)+" browser eval "+bad, []string{"browser", "eval", bad})
		if !rec.failed {
			t.Errorf("the shell check passed %q", bad)
		}
	}
}

// recordingTB notes a failure instead of failing the test.
type recordingTB struct {
	testing.TB
	failed bool
}

func (r *recordingTB) Errorf(string, ...any) { r.failed = true }

// Whatever mixture of quotes, blanks and special characters the rule lets
// through, the shells read the same words.
func FuzzBrowserWordsMatchShells(f *testing.F) {
	pieces := []string{
		"'", "'", "'", " ", " ", " '", "' ", "\"", "\t", "a", "b", "id", "--json", "--find", "=", "==ls", ":=ls", "$", "$(id)", "`id`", "`",
		"\\", ";", "&", "|", ">f", "<", "#", "!", "!!", "?", "*", "~", "^", "{a,b}", "[a]", "(", ")", "%", "-", "@", "/", ",", "\n", "\r",
		"\u0451", "\U0001f600", "\u202e", "\xff", "=ls", "$'",
	}
	for _, seed := range [][]string{
		{"'", "$(id)", "`id`", ";", "'"},
		{"'", "a", "\\", "' ", "\"", "b", "\""},
		{"--find", " '", "!!", "\u0451", "#", "'"},
		{"a", "^", "b"},
		{"a", "==ls"},
		{"\"", "\"", "=ls"},
		{"\"", "\"", "\"", "\"", "=ls"},
		{"\"", "a", "\"", "=ls"},
		{"a", "=", "b", ":=ls"},
		{"'", "'", "'", "'"},
		{"\"", "a", " '", ";", "' ", "\""},
	} {
		data := make([]byte, len(seed))
		for i, p := range seed {
			data[i] = byte(slices.Index(pieces, p))
		}
		f.Add(data)
	}
	lab := newBrowserShellLab(f)
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 40 {
			return
		}
		rest := " browser eval "
		for _, b := range data {
			rest += pieces[int(b)%len(pieces)]
		}
		if words, ok := browserWords(rest); ok {
			lab.check(t, shellQuoted(lab.self)+rest, words)
		}
	})
}
