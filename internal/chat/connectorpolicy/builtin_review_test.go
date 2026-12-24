package connectorpolicy

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Regression tests for the Task 6 review, round 1 (R = reviewer, C =
// codex). Each reproduces a bypass the review found.

func wantCardNoAlways(t *testing.T, what string, d Decision) {
	t.Helper()
	if d.Verdict != Ask || d.AlwaysKey != "" || d.AlwaysLabel != "" {
		t.Errorf("%s = %+v; want a card with no Allow always", what, d)
	}
}

// R1: the /System/Volumes/Data spelling of a home path is that path.
func TestReview_R1_FirmlinkReadAndWrite(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo, rule("Read", h.home), rule("Edit", h.home))
	for _, c := range []Call{
		call("Read", map[string]any{"file_path": firmlink + h.home + "/.config/watchtower/config.yaml"}),
		call("Write", map[string]any{"file_path": firmlink + h.home + "/.ssh/authorized_keys", "content": "x"}),
	} {
		if d := p.Decide(c); d.Verdict != Deny {
			t.Errorf("%s %s = %+v; want Deny", c.Tool, c.Input, d)
		}
	}
	// No Allow always over the whole home through its firmlink spelling.
	d := h.policy(h.repo).Decide(call("Read", map[string]any{"file_path": firmlink + h.home + "/notes.txt"}))
	if d.Verdict == Allow || d.AlwaysKey != "" {
		t.Errorf("firmlink read of a home file = %+v", d)
	}
}

// R2: a rule for a watchtower verb would let the model approve its own
// cards; watchtower is never ruled, an existing rule included.
func TestReview_R2_WatchtowerNeverRuled(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo, rule("Bash", "watchtower actions"), rule("Bash", "watchtower"))
	for _, line := range []string{"watchtower actions approve 5 --always", "watchtower actions list", "watchtower chat-rules list"} {
		wantCardNoAlways(t, line, p.Decide(bash(line)))
	}
	// #3215 spec §9.2: the browser verbs are the one exception (the owner's
	// grant is their guard): no card, and still no rule.
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"watchtower browser read", "'" + bin + "' browser act o3 click"} {
		if d := p.Decide(bash(line)); d.Verdict != Allow || d.AlwaysKey != "" || d.AlwaysKeys != nil {
			t.Errorf("%q = %+v; want Allow with no rule", line, d)
		}
	}
}

// R3: an edit rule never covers files that make code run.
func TestReview_R3_EditRuleSkipsCodeRunningFiles(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo, rule("Edit", h.repo))
	for _, rel := range []string{".git/hooks/pre-commit", ".git/config", ".claude/settings.json", "sub/.claude/settings.local.json",
		".mcp.json", ".vscode/tasks.json", ".idea/workspace.xml", ".GIT/config"} {
		wantCardNoAlways(t, rel, p.Decide(call("Write", map[string]any{"file_path": filepath.Join(h.repo, rel), "content": "x"})))
	}
	// The chat's own folder too: its .claude would configure the next run.
	wantCardNoAlways(t, "own .claude", p.Decide(call("Write", map[string]any{"file_path": filepath.Join(h.work, ".claude/settings.json")})))
	if d := p.Decide(call("Write", map[string]any{"file_path": filepath.Join(h.repo, "src/main.go")})); d.Verdict != Allow {
		t.Errorf("an ordinary file under the rule = %+v", d)
	}
}

// R4: an option glued to its path is scanned like the path.
func TestReview_R4_GluedOptionPath(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo, rule("Bash", "sort"))
	if d := p.Decide(bash("sort -T" + h.home + " a.txt")); !d.TouchesCredentials || d.AlwaysKey != "" {
		t.Errorf("sort -T<home> = %+v; want a credentials card", d)
	}
	wantCardNoAlways(t, "sort -T<outside>", p.Decide(bash("sort -T"+filepath.Join(h.home, "Projects/other")+" a.txt")))
}

// R5: the gate places relative words against the chat's folder, not the
// shell's: a folder change never gets Allow always.
func TestReview_R5_CdNeverAlways(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo, rule("Bash", "cd"))
	for _, line := range []string{"cd ..", "cd src", "pushd src", "popd"} {
		wantCardNoAlways(t, line, p.Decide(bash(line)))
	}
}

// R6: a program named by a path can be rewritten by the model.
func TestReview_R6_ProgramPathNeverAlways(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo, rule("Bash", "./build.sh"))
	for _, line := range []string{"./build.sh", "./build.sh release", "/usr/bin/curl https://example.com", h.work + "/run.sh"} {
		wantCardNoAlways(t, line, p.Decide(bash(line)))
	}
}

// R7: a rule covers a program inside the chat's folders, never a path
// outside them, and never an interpreter.
func TestReview_R7_RulesStayInScope(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo, rule("Bash", "git log"), rule("Bash", "go test"), rule("Bash", "python3"),
		rule("Bash", "node"), rule("Bash", "go run"), rule("Bash", "cat"))
	for _, line := range []string{
		"git log --output=" + h.home + "/.zshrc",
		"go test -c -o " + h.home + "/.local/bin/git",
		"go test -c -o" + h.home + "/.local/bin/git",
		"cat ../../Projects/other/a.go",
		"cat /etc/hosts",
		"python3 x.py",
		"python3.12 x.py",
		"node x.js",
		"go run .",
		"ruby -e x",
		"npx x",
		"osascript x.scpt",
	} {
		wantCardNoAlways(t, line, p.Decide(bash(line)))
	}
	// A symlink in the folder pointing out counts as outside.
	if err := os.Symlink(filepath.Join(h.home, "Projects/other"), filepath.Join(h.repo, "out")); err != nil {
		t.Fatal(err)
	}
	wantCardNoAlways(t, "cat out/a.go", p.Decide(bash("cat out/a.go")))
	// Inside the folders the rules still work, and make/npm/go test keep Always.
	for _, line := range []string{"go test -c -o out.test", "go test ./...", "cat " + h.repo + "/main.go", "cat " + h.work + "/notes.md"} {
		if d := p.Decide(bash(line)); d.Verdict != Allow {
			t.Errorf("%q under its rule = %+v", line, d)
		}
	}
	q := h.policy(h.repo)
	for line, key := range map[string]string{"make test": "make test", "npm test": "npm test", "go test ./...": "go test"} {
		if d := q.Decide(bash(line)); d.AlwaysKey != AlwaysKey("Bash", key) {
			t.Errorf("%q = %+v; want Allow always %q", line, d, key)
		}
	}
}

// R8 + C3: a Glob's fixed folders are walked; a ".." after a wildcard or a
// subfolder linked out of the folder is a card without Allow always.
func TestReview_R8_GlobEscapes(t *testing.T) {
	h := newBuiltinHome(t)
	if err := os.Symlink(filepath.Join(h.home, "Projects/other"), filepath.Join(h.repo, "sub")); err != nil {
		t.Fatal(err)
	}
	p := h.policy(h.repo)
	wantCardNoAlways(t, "*/../../*", p.Decide(call("Glob", map[string]any{"pattern": "*/../../*"})))
	wantCardNoAlways(t, "sub/*.go", p.Decide(call("Glob", map[string]any{"pattern": "sub/*.go"})))
	if d := p.Decide(call("Glob", map[string]any{"pattern": "src/**/*.go"})); d.Verdict != Allow {
		t.Errorf("Glob inside = %+v", d)
	}
}

// R9: "~user" is another home: refused, never read as a relative path.
func TestReview_R9_TildeUserDenied(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo)
	for _, c := range []Call{
		call("Read", map[string]any{"file_path": "~root/.ssh/x"}),
		call("Read", map[string]any{"file_path": "~root/notes"}),
		call("Write", map[string]any{"file_path": "~other/x"}),
	} {
		if d := p.Decide(c); d.Verdict != Deny {
			t.Errorf("%s %s = %+v; want Deny", c.Tool, c.Input, d)
		}
	}
}

// R10: no Allow always for a local or IP host or a non-default port; the
// rule and its label name the host in punycode.
func TestReview_R10_FetchHosts(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo, rule("WebFetch", "localhost"), rule("WebFetch", "example.com"), rule("WebFetch", "127.0.0.1"))
	for _, u := range []string{"http://localhost:8080/x", "http://localhost/x", "http://127.0.0.1/", "http://10.0.0.1/",
		"http://[::1]/", "http://169.254.169.254/latest", "http://printer.local/", "https://example.com:8443/x", "http://intranet/"} {
		wantCardNoAlways(t, u, p.Decide(call("WebFetch", map[string]any{"url": u})))
	}
	if d := p.Decide(call("WebFetch", map[string]any{"url": "https://example.com:443/x"})); d.Verdict != Allow {
		t.Errorf("default port spelled out = %+v", d)
	}
	d := p.Decide(call("WebFetch", map[string]any{"url": "https://bücher.example/x"}))
	if d.AlwaysKey != AlwaysKey("WebFetch", "xn--bcher-kva.example") || d.AlwaysLabel != "Allow xn--bcher-kva.example always" {
		t.Errorf("IDN host = %+v", d)
	}
}

// C1: a symlink to a missing target fails closed: a write is refused, a
// read is a card without Allow always.
func TestReview_C1_DanglingSymlink(t *testing.T) {
	h := newBuiltinHome(t)
	link := filepath.Join(h.work, "out")
	if err := os.Symlink(filepath.Join(h.home, "nowhere", "file"), link); err != nil {
		t.Fatal(err)
	}
	p := h.policy(h.work)
	if d := p.Decide(call("Write", map[string]any{"file_path": link, "content": "x"})); d.Verdict != Deny {
		t.Errorf("write through a dangling link = %+v; want Deny", d)
	}
	wantCardNoAlways(t, "read through a dangling link", p.Decide(call("Read", map[string]any{"file_path": link})))
}

// C2: PathCheck's refusal of a path inside the publish dir stays a denial
// even when the built-in table would allow it.
func TestReview_C2_UnsafePublishPathStaysDenied(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.work)
	p.PublishDir = filepath.Join(h.work, "publish")
	p.PathCheck = func(path string) error {
		if !strings.HasPrefix(path, p.PublishDir+"/") {
			return ErrOutsidePublishDir
		}
		return errors.New("unsafe path in the publish folder: x is a symlink")
	}
	if d := p.Decide(call("Write", map[string]any{"file_path": filepath.Join(p.PublishDir, "x"), "content": "x"})); d.Verdict != Deny {
		t.Errorf("unsafe publish path = %+v; want Deny", d)
	}
	// Outside the publish dir the built-in table still decides.
	if d := p.Decide(call("Write", map[string]any{"file_path": filepath.Join(h.work, "draft.md"), "content": "x"})); d.Verdict != Allow {
		t.Errorf("own folder write = %+v", d)
	}
}

// C4: a rule's folder is compared as stored; a moved repository whose old
// path became a symlink widens nothing.
func TestReview_C4_MovedRepoOldPathSymlink(t *testing.T) {
	h := newBuiltinHome(t)
	old := filepath.Join(h.home, "old")
	if err := os.Symlink(h.home, old); err != nil {
		t.Fatal(err)
	}
	p := h.policy(h.repo, rule("Edit", old), rule("Read", old))
	for _, path := range []string{filepath.Join(h.home, "notes.txt"), filepath.Join(old, "notes.txt")} {
		if d := p.Decide(call("Write", map[string]any{"file_path": path, "content": "x"})); d.Verdict == Allow {
			t.Errorf("write %s under a moved rule = %+v", path, d)
		}
		if d := p.Decide(call("Read", map[string]any{"file_path": path})); d.Verdict == Allow {
			t.Errorf("read %s under a moved rule = %+v", path, d)
		}
	}
	// The edit card stores the walked folder.
	d := h.policy(h.repo).Decide(call("Edit", map[string]any{"file_path": filepath.Join(h.repo, "a.go")}))
	if d.AlwaysKey != AlwaysKey("Edit", h.repo) {
		t.Errorf("edit key = %q", d.AlwaysKey)
	}
}

// C5: a protected folder is decided by its spelling, through a link too.
func TestReview_C5_ProtectedNotTouched(t *testing.T) {
	h := newBuiltinHome(t)
	if err := os.Symlink(filepath.Join(h.home, "Documents"), filepath.Join(h.repo, "docs")); err != nil {
		t.Fatal(err)
	}
	p := h.policy(h.repo, rule("Bash", "cat"))
	for _, c := range []Call{
		call("Read", map[string]any{"file_path": "~/Documents/a.txt"}),
		call("Read", map[string]any{"file_path": filepath.Join(h.repo, "docs", "a.txt")}),
		call("LS", map[string]any{"path": "/Volumes/x"}),
	} {
		d := p.Decide(c)
		if d.Verdict != Deny || !strings.Contains(d.Reason, "protected") {
			t.Errorf("%s %s = %+v; want Deny (protected)", c.Tool, c.Input, d)
		}
	}
	wantCardNoAlways(t, "cat docs/a.txt", p.Decide(bash("cat docs/a.txt")))
}

// C7: "~/" is expanded by prefix, so "~/hop/.." climbs from where the link
// leads.
func TestReview_C7_TildeDotDotAfterLink(t *testing.T) {
	h := newBuiltinHome(t)
	sub := filepath.Join(h.home, ".config/watchtower/sub")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sub, filepath.Join(h.home, "hop")); err != nil {
		t.Fatal(err)
	}
	p := h.policy(h.repo)
	if d := p.Decide(call("Read", map[string]any{"file_path": "~/hop/../config.yaml"})); d.Verdict != Deny {
		t.Errorf("~/hop/../config.yaml = %+v; want Deny", d)
	}
	if d := p.Decide(bash("cat " + h.home + "/hop/../config.yaml")); !d.TouchesCredentials {
		t.Errorf("bash through the link = %+v", d)
	}
}
