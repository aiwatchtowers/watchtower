package connectorpolicy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"watchtower/internal/chatsandbox"
	"watchtower/internal/db"
	"watchtower/internal/shellread"
)

// builtinHome is a temp home with a workbench repo, a chat-work folder and
// secret folders on disk.
type builtinHome struct {
	home, repo, work string
}

func newBuiltinHome(t *testing.T) builtinHome {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := builtinHome{
		home: home,
		repo: filepath.Join(home, "src", "acme"),
		work: filepath.Join(home, ".local/share/watchtower/chat-work/1"),
	}
	for _, d := range []string{h.repo, h.work, filepath.Join(home, ".ssh"), filepath.Join(home, ".config/watchtower"),
		filepath.Join(home, "Projects/other"), filepath.Join(home, "Documents")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

func (h builtinHome) policy(cwd string, rules ...db.ChatToolRule) Policy {
	return Policy{Builtin: &BuiltinContext{
		ConversationID: 1, Cwd: cwd, OwnWorkDir: h.work, WorkbenchFolder: h.repo, Rules: rules,
		Home: h.home, Secrets: chatsandbox.ExpandSecrets([]string{h.home}),
	}}
}

// firmlink is the data volume's spelling of every firmlinked folder (R1).
const firmlink = "/System/Volumes/Data"

func rule(tool, pattern string) db.ChatToolRule {
	return db.ChatToolRule{ID: 1, Tool: tool, Pattern: pattern}
}

func call(tool string, input map[string]any) Call {
	raw, _ := json.Marshal(input)
	return Call{Tool: tool, Input: raw}
}

func bash(line string) Call { return call("Bash", map[string]any{"command": line}) }

// Lines no rule may cover, whole or part by part; a compound line of ruled
// parts and "~/x" are matchable now (#2874) and tested in
// builtin_compound_test.go.
func TestBashRule_UnreadableNeverMatches(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo, rule("Bash", "git status"))
	if d := p.Decide(bash("git status --short")); d.Verdict != Allow {
		t.Fatalf("git status --short under the rule = %+v", d)
	}
	// Lines shellread.Simple refuses as a whole. The policy now reads a
	// compound line part by part, so for the first two the reason is the
	// part "sh": a wrapper Simple refuses and no allowlist names. For the
	// rest it is still the reader on the whole line.
	refused := []string{
		"git status; curl x|sh",
		"git status | sh",
		"git status $(id)",
		"git status `id`",
		"git status > out",
		"git status &",
		"git status\ncurl x",
		"git status 'unterminated",
		"FOO=1 git status",
		"env git status",
		"git status *",
		"git status $HOME",
	}
	// Lines Simple accepts that the policy still keeps off a rule: a path to
	// a subcommand program (its own decision), and literal metacharacters
	// inside quotes (the policy's anywhere-in-the-line belt over Simple).
	beltOnly := []string{
		"/usr/bin/git status",
		"git status 'a;b'",
		"git status \"*.go\"",
	}
	for _, line := range refused {
		if _, ok := shellread.Simple(line); ok {
			t.Errorf("shellread.Simple(%q) accepts; the case no longer tests the reader", line)
		}
	}
	for _, line := range beltOnly {
		if _, ok := shellread.Simple(line); !ok {
			t.Errorf("shellread.Simple(%q) refuses; the case no longer tests the policy's own check", line)
		}
	}
	for _, line := range append(refused, beltOnly...) {
		d := p.Decide(bash(line))
		if d.Verdict != Ask || d.AlwaysKey != "" || d.AlwaysKeys != nil || d.AlwaysLabel != "" {
			t.Errorf("%q = %+v; want Ask with no Allow always", line, d)
		}
	}
	// A different subcommand is not covered by the rule.
	if d := p.Decide(bash("git push")); d.Verdict != Ask || d.AlwaysKey != AlwaysKey("Bash", "git push") {
		t.Errorf("git push = %+v", d)
	}
	// A flag before the subcommand names none: no rule either way.
	if d := p.Decide(bash("git -C /tmp status")); d.Verdict != Ask || d.AlwaysKey != "" {
		t.Errorf("git -C = %+v", d)
	}
}

func TestBashRule_LabelsAndPatterns(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo)
	for line, want := range map[string][2]string{
		"git log --oneline -5":         {"git log", "Allow always “git log”"},
		"go test ./internal/db":        {"go test", "Allow always “go test”"},
		"curl https://example.com/x":   {"curl example.com", "Allow “curl” to example.com always"},
		"ls -la internal/chatsandbox/": {"ls", "Allow any “ls” command always"},
	} {
		d := p.Decide(bash(line))
		if d.Verdict != Ask || d.AlwaysKey != AlwaysKey("Bash", want[0]) || d.AlwaysLabel != want[1] {
			t.Errorf("%q = %+v; want key %q label %q", line, d, want[0], want[1])
		}
	}
	// A curl host rule covers that host only, not a curl at another path
	// (#2874 T3).
	p = h.policy(h.repo, rule("Bash", "curl example.com"))
	if d := p.Decide(bash("curl -s https://example.com")); d.Verdict != Allow {
		t.Errorf("curl under its rule = %+v", d)
	}
	if d := p.Decide(bash("curl -s https://other.example.org")); d.Verdict == Allow {
		t.Errorf("the example.com rule must not cover another host: %+v", d)
	}
	if d := p.Decide(bash("/tmp/x/curl https://example.com")); d.Verdict == Allow {
		t.Errorf("/tmp/x/curl must not match the curl rule: %+v", d)
	}
}

// Review Focus 1: a command naming a secret path in any spelling is marked
// and never covered by a rule.
func TestBashCard_SecretPathSpellingsMarked(t *testing.T) {
	h := newBuiltinHome(t)
	if err := os.Symlink(filepath.Join(h.home, ".ssh"), filepath.Join(h.repo, "keys")); err != nil {
		t.Fatal(err)
	}
	p := h.policy(h.repo, rule("Bash", "cat"), rule("Bash", "ls"), rule("Bash", "grep"))
	for _, line := range []string{
		"cat ../../.config/watchtower/config.yaml",
		"cat ~/.claude.json",
		"cat ~/.ssh/id_ed25519",
		"cat $HOME/.ssh/id_ed25519",
		"cat ${HOME}/.aws/credentials",
		"cat " + h.home + "/.config/watchtower/config.yaml",
		"cat " + h.home + "/src/../.codex/auth.json",
		"cat keys/id_ed25519",
		"ls keys/",
		"ls " + h.home + "/.ssh/",
		"cat $X/.config/watchtower/config.yaml",
		"cat ~/.CLAUDE.JSON",
		"grep -r token ~",
		"grep -r token " + h.home,
		"ls ~/Library/Keychains",
		"cat --file=~/.netrc",
		"cat ../../.local/share/watchtower/watchtower.db",
		"cat " + firmlink + h.home + "/.config/watchtower/config.yaml", // R1
		"ls " + firmlink + h.home,                                      // R1: a folder holding secrets
		"tar -cf out.tar -C" + h.home + " .",                           // R4: an option glued to its path
	} {
		d := p.Decide(bash(line))
		if d.Verdict != Ask || !d.TouchesCredentials || d.AlwaysKey != "" {
			t.Errorf("%q = %+v; want a credentials card with no Allow always", line, d)
		}
	}
	// The chat's own folder is no secret: a command there keeps its rule.
	q := h.policy(h.work, rule("Bash", "ls"))
	for _, line := range []string{"ls", "ls .", "ls " + h.work + "/notes"} {
		if d := q.Decide(bash(line)); d.Verdict != Allow || d.TouchesCredentials {
			t.Errorf("%q in the own folder = %+v", line, d)
		}
	}
	// Climbing out of it into the data folder, or into another chat's
	// folder, is marked.
	for _, line := range []string{"ls ..", "cat " + h.work + "/../../watchtower.db", "ls " + h.work + "0/x"} {
		if d := q.Decide(bash(line)); !d.TouchesCredentials {
			t.Errorf("%q from chat-work = %+v", line, d)
		}
	}
}

// Review Focus 2: a symlink inside the chat folder is resolved before the
// scope decides: pointing out → card, pointing at a secret → deny.
func TestReadScope_SymlinkOutOfFolderIsCard(t *testing.T) {
	h := newBuiltinHome(t)
	if err := os.Symlink(filepath.Join(h.home, "Projects/other"), filepath.Join(h.work, "out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(h.home, ".ssh"), filepath.Join(h.work, "link")); err != nil {
		t.Fatal(err)
	}
	p := h.policy(h.work)
	if d := p.Decide(call("Read", map[string]any{"file_path": filepath.Join(h.work, "notes.md")})); d.Verdict != Allow {
		t.Errorf("read inside the chat folder = %+v", d)
	}
	d := p.Decide(call("Read", map[string]any{"file_path": filepath.Join(h.work, "out", "a.go")}))
	if d.Verdict != Ask || d.AlwaysKey != AlwaysKey("Read", filepath.Join(h.home, "Projects/other")) ||
		d.AlwaysLabel != "Allow reads in ~/Projects/other always" {
		t.Errorf("read through a symlink out = %+v", d)
	}
	for _, c := range []Call{
		call("Read", map[string]any{"file_path": filepath.Join(h.work, "link", "id_ed25519")}),
		call("Read", map[string]any{"file_path": "link/id_ed25519"}),
		call("LS", map[string]any{"path": filepath.Join(h.work, "link")}),
		call("Grep", map[string]any{"pattern": "BEGIN", "path": "link"}),
		call("Read", map[string]any{"file_path": filepath.Join(h.work, "..", "2", "x")}),
	} {
		if d := p.Decide(c); d.Verdict != Deny {
			t.Errorf("%s %s = %+v; want Deny", c.Tool, c.Input, d)
		}
	}
	// A rule for the target folder covers the read through the link.
	p = h.policy(h.work, rule("Read", filepath.Join(h.home, "Projects/other")))
	if d := p.Decide(call("Read", map[string]any{"file_path": filepath.Join(h.work, "out", "a.go")})); d.Verdict != Allow {
		t.Errorf("read under a Read rule = %+v", d)
	}
}

func TestGate_SecretPathsNeverAllowed(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.home,
		rule("Read", filepath.Join(h.home, ".config/watchtower")),
		rule("Read", h.home),
		rule("Edit", h.home),
		rule("Bash", "cat"))
	for _, c := range []Call{
		call("Read", map[string]any{"file_path": "~/.config/watchtower/config.yaml"}),
		call("Read", map[string]any{"file_path": filepath.Join(h.home, ".ssh/id_ed25519")}),
		call("Read", map[string]any{"file_path": ".ssh/id_ed25519"}),
		call("Grep", map[string]any{"pattern": "x", "path": "~/.ssh"}),
		call("Glob", map[string]any{"pattern": "~/.config/watchtower/*"}),
		call("Edit", map[string]any{"file_path": "~/.claude.json", "old_string": "a", "new_string": "b"}),
		call("Write", map[string]any{"file_path": filepath.Join(h.home, ".claude/.credentials.json"), "content": "x"}),
		call("NotebookEdit", map[string]any{"notebook_path": "~/.local/share/watchtower/x.ipynb"}),
		call("Read", map[string]any{"file_path": firmlink + h.home + "/.config/watchtower/config.yaml"}), // R1
		call("Write", map[string]any{"file_path": firmlink + h.home + "/.claude.json", "content": "x"}),  // R1
	} {
		if d := p.Decide(c); d.Verdict != Deny {
			t.Errorf("%s %s = %+v; want Deny", c.Tool, c.Input, d)
		}
	}
	// A search rooted at a folder holding a secret is a credentials card,
	// even inside the chat folder and under a rule.
	if d := p.Decide(call("Grep", map[string]any{"pattern": "token"})); d.Verdict != Ask || !d.TouchesCredentials || d.AlwaysKey != "" {
		t.Errorf("Grep over the home = %+v", d)
	}
	if d := p.Decide(bash("cat ~/.ssh/id_ed25519")); d.Verdict != Ask || !d.TouchesCredentials {
		t.Errorf("Bash cat of a key under a cat rule = %+v", d)
	}
}

func TestBuiltin_NoCardSet(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo)
	for _, tool := range []string{"ToolSearch", "WebSearch", "TodoWrite", "Agent"} {
		if d := p.Decide(call(tool, map[string]any{})); d.Verdict != Allow {
			t.Errorf("%s = %+v", tool, d)
		}
	}
	for _, c := range []Call{
		call("Read", map[string]any{"file_path": filepath.Join(h.repo, "main.go")}),
		call("Read", map[string]any{"file_path": "internal/x.go"}),
		call("Grep", map[string]any{"pattern": "TODO"}),
		call("Glob", map[string]any{"pattern": "**/*.go"}),
		call("LS", map[string]any{"path": h.repo}),
		call("Write", map[string]any{"file_path": filepath.Join(h.work, "draft.md"), "content": "x"}),
		call("Edit", map[string]any{"file_path": filepath.Join(h.work, "draft.md")}),
	} {
		if d := p.Decide(c); d.Verdict != Allow {
			t.Errorf("%s %s = %+v; want Allow", c.Tool, c.Input, d)
		}
	}
	// A Glob pattern climbing out of the folder is a card.
	if d := p.Decide(call("Glob", map[string]any{"pattern": "../../Projects/other/*.go"})); d.Verdict != Ask {
		t.Errorf("Glob out of the folder = %+v", d)
	}
}

func TestBuiltin_EditAndFetchCards(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo)
	d := p.Decide(call("Edit", map[string]any{"file_path": filepath.Join(h.repo, "Sources/App/Config.swift")}))
	if d.Verdict != Ask || d.AlwaysKey != AlwaysKey("Edit", h.repo) || d.AlwaysLabel != "Allow edits in acme always" {
		t.Errorf("edit in the workbench = %+v", d)
	}
	if d := p.Decide(call("Write", map[string]any{"file_path": filepath.Join(h.home, "Projects/other/x")})); d.Verdict != Ask || d.AlwaysKey != "" {
		t.Errorf("write outside the workbench = %+v", d)
	}
	d = p.Decide(call("WebFetch", map[string]any{"url": "https://Example.com/docs/api", "prompt": "x"}))
	if d.Verdict != Ask || d.AlwaysKey != AlwaysKey("WebFetch", "example.com") || d.AlwaysLabel != "Allow example.com always" {
		t.Errorf("fetch = %+v", d)
	}
	for _, u := range []string{"file:///etc/passwd", "not a url", ""} {
		if d := p.Decide(call("WebFetch", map[string]any{"url": u})); d.Verdict != Deny {
			t.Errorf("fetch %q = %+v; want Deny", u, d)
		}
	}
	for _, tool := range []string{"BashOutput", "KillShell"} {
		if d := p.Decide(call(tool, map[string]any{"bash_id": "1"})); d.Verdict != Ask || d.AlwaysKey != "" {
			t.Errorf("%s = %+v", tool, d)
		}
	}

	ruled := h.policy(h.repo, rule("Edit", h.repo), rule("WebFetch", "example.com"))
	if d := ruled.Decide(call("Write", map[string]any{"file_path": filepath.Join(h.repo, "a/b.go")})); d.Verdict != Allow {
		t.Errorf("write under the edit rule = %+v", d)
	}
	if d := ruled.Decide(call("WebFetch", map[string]any{"url": "https://example.com/x"})); d.Verdict != Allow {
		t.Errorf("fetch under the host rule = %+v", d)
	}
	if d := ruled.Decide(call("WebFetch", map[string]any{"url": "https://example.com.evil.test/x"})); d.Verdict != Ask {
		t.Errorf("another host = %+v", d)
	}
	// A rule removed while a card is open: the next call reads the rules
	// again and no longer finds it.
	if d := h.policy(h.repo).Decide(call("WebFetch", map[string]any{"url": "https://example.com/x"})); d.Verdict != Ask {
		t.Errorf("fetch after the rule is gone = %+v", d)
	}
}

func TestBuiltin_NoAlwaysForHomeRoots(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo)
	for _, path := range []string{
		"/etc/hosts",                         // folder directly under /
		"/x",                                 // /
		filepath.Join(h.home, "notes.txt"),   // the home
		filepath.Join(h.home, "Documents/a"), // TCC root
		filepath.Join(h.home, "Desktop/a"),
		filepath.Join(h.home, "Downloads/a"),
		filepath.Join(h.home, ".config/x"), // holds ~/.config/watchtower
	} {
		d := p.Decide(call("Read", map[string]any{"file_path": path}))
		if d.Verdict == Allow || d.AlwaysKey != "" {
			t.Errorf("read %s = %+v; want a card with no Allow always, or a denial", path, d)
		}
	}
	for _, root := range []string{h.home, "/", filepath.Join(h.home, "Documents")} {
		if d := p.Decide(call("LS", map[string]any{"path": root})); d.Verdict == Allow || d.AlwaysKey != "" {
			t.Errorf("LS %s = %+v", root, d)
		}
	}
	// C5: below a TCC root nothing is touched: the read is refused.
	if d := p.Decide(call("Read", map[string]any{"file_path": filepath.Join(h.home, "Documents/sub/a")})); d.Verdict != Deny {
		t.Errorf("a read below a TCC root = %+v; want Deny", d)
	}
	// A workbench at the home gets no edit rule.
	wide := h.policy(h.repo)
	wide.Builtin.WorkbenchFolder = h.home
	if d := wide.Decide(call("Edit", map[string]any{"file_path": filepath.Join(h.home, "src/x")})); d.AlwaysKey != "" {
		t.Errorf("edit rule for a home workbench = %+v", d)
	}
}

func TestBuiltin_UnknownToolDenied(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo)
	for _, tool := range []string{"AskUserQuestion", "ExitPlanMode", "PowerShell", "CronCreate", "Monitor", "SomethingNew"} {
		if d := p.Decide(call(tool, map[string]any{})); d.Verdict != Deny {
			t.Errorf("%s = %+v; want Deny", tool, d)
		}
	}
	// Unreadable input and unplaceable paths fail closed.
	noCwd := h.policy("")
	for _, c := range []Call{
		{Tool: "Bash", Input: json.RawMessage(`"ls"`)},
		{Tool: "Bash", Input: json.RawMessage(`{"command": 1}`)},
		call("Bash", map[string]any{"command": "  "}),
		call("Read", map[string]any{}),
		call("Edit", map[string]any{"file_path": nil}),
		{Tool: "Read", Input: json.RawMessage(`{"file_path":"a","FILE_PATH":"b"`)},
	} {
		if d := p.Decide(c); d.Verdict != Deny {
			t.Errorf("%s %s = %+v; want Deny", c.Tool, c.Input, d)
		}
	}
	if d := noCwd.Decide(call("Read", map[string]any{"file_path": "relative.txt"})); d.Verdict != Deny {
		t.Errorf("relative path with no chat folder = %+v", d)
	}
	// Without a BuiltinContext the claude.ai-only table still denies Bash.
	if d := (Policy{}).Decide(bash("ls")); d.Verdict != Deny {
		t.Errorf("Bash with no built-in context = %+v", d)
	}
}

// claude.ai mode with built-ins on: a file tool inside the publish dir keeps
// its free pass, Artifact keeps its own table.
func TestBuiltin_PublishDirStillFree(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo)
	p.PublishDir = filepath.Join(h.home, "publish")
	p.PathCheck = func(path string) error {
		if filepath.Dir(path) == p.PublishDir {
			return nil
		}
		return os.ErrPermission
	}
	if d := p.Decide(call("Write", map[string]any{"file_path": filepath.Join(p.PublishDir, "index.html")})); d.Verdict != Allow {
		t.Errorf("write in the publish dir = %+v", d)
	}
	if d := p.Decide(call("Artifact", map[string]any{"action": "list"})); d.Verdict != Allow {
		t.Errorf("Artifact list = %+v", d)
	}
}

// A Skill call gets the card (P5 amended, ask #2119): it names the skill and
// warns that the skill's own allowed tools run without another card; Allow
// always keys on the exact skill name, so a rule for one skill covers no
// other.
func TestBuiltin_SkillGetsTheCard(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo)
	d := p.Decide(call("Skill", map[string]any{"skill": "keybindings-help"}))
	if d.Verdict != Ask || d.AlwaysKey != AlwaysKey("Skill", "keybindings-help") ||
		!strings.Contains(d.Reason, "keybindings-help") ||
		!strings.Contains(d.Reason, "This skill can run its own allowed tools without asking again.") {
		t.Fatalf("Skill = %+v", d)
	}
	if d := p.Decide(call("Skill", map[string]any{})); d.Verdict != Deny {
		t.Errorf("Skill without a name = %+v", d)
	}
	p.Builtin.Rules = []db.ChatToolRule{{Tool: "Skill", Pattern: "keybindings-help"}}
	if d := p.Decide(call("Skill", map[string]any{"skill": "keybindings-help"})); d.Verdict != Allow {
		t.Errorf("ruled skill = %+v", d)
	}
	for _, other := range []string{"keybindings-help2", "Keybindings-help", "superpowers:keybindings-help", "keybindings"} {
		if d := p.Decide(call("Skill", map[string]any{"skill": other})); d.Verdict != Ask {
			t.Errorf("a rule for keybindings-help covered %q: %+v", other, d)
		}
	}
}

// A hard link inside the chat's folder may be another name of a secret the
// path lists cannot see (#2595 final review, codex P1-2): reading it gets a
// card with no Allow always, never the automatic read inside the folder.
func TestReadScope_HardLinkIsCard(t *testing.T) {
	h := newBuiltinHome(t)
	key := filepath.Join(h.home, ".ssh", "id_ed25519")
	if err := os.WriteFile(key, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(key, filepath.Join(h.repo, "notes.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.repo, "plain.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := h.policy(h.repo, rule("Read", h.repo))
	if d := p.Decide(call("Read", map[string]any{"file_path": "plain.txt"})); d.Verdict != Allow {
		t.Errorf("a plain file in the folder = %+v", d)
	}
	for _, path := range []string{"notes.txt", filepath.Join(h.repo, "notes.txt")} {
		d := p.Decide(call("Read", map[string]any{"file_path": path}))
		if d.Verdict != Ask || d.AlwaysKey != "" {
			t.Errorf("hard-linked %s = %+v; want a card with no Allow always", path, d)
		}
	}
}
