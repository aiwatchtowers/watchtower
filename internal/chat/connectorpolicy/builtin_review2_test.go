package connectorpolicy

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"watchtower/internal/chatsandbox"
)

// Regression tests for the Task 6 review, round 2: controller rulings R-A
// to R-G and findings 1–15 of task-6-findings-r2.md.

func mkdirs(t *testing.T, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// R-A, findings 1, 2, 15: only the allowlisted programs, spelled exactly in
// lowercase, are ever ruled.
func TestReview2_RA_BashAllowlistExactCase(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo, rule("Bash", "watchtower"), rule("Bash", "WATCHTOWER"), rule("Bash", "git log"),
		rule("Bash", "GIT log"), rule("Bash", "Python3"), rule("Bash", "tclsh"), rule("Bash", "make"))
	for _, line := range []string{
		"WATCHTOWER actions approve 5 --always", "Watchtower actions list", "GIT log", "Git log",
		"Python3 x.py", "PYTHON x.py", "tclsh x.tcl", "awk x", "make", "Cat main.go",
	} {
		wantCardNoAlways(t, line, p.Decide(bash(line)))
	}
	for line, key := range map[string]string{"cat main.go": "cat", "git log": "git log", "curl https://example.com": "curl example.com"} {
		if d := h.policy(h.repo).Decide(bash(line)); d.AlwaysKey != AlwaysKey("Bash", key) {
			t.Errorf("%q = %+v; want Always %q", line, d, key)
		}
	}
}

// R-C: a wrapper in capitals passes no rule.
func TestReview2_RC_WrapperCaseFolded(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo, rule("Bash", "BASH"), rule("Bash", "bash"))
	for _, line := range []string{"BASH -c ls", "Env cat main.go"} {
		wantCardNoAlways(t, line, p.Decide(bash(line)))
	}
}

// R-D, finding 2: a file operand the rule never named is a card.
func TestReview2_RD_FileOperandsCardOnly(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo, rule("Bash", "curl example.com"))
	for _, line := range []string{
		"curl -d @/etc/hosts https://example.com",
		"curl -d @notes.txt https://example.com",
		"curl --data-binary=@notes.txt https://example.com",
		"curl file:///etc/hosts",
		"curl FILE:///etc/hosts",
	} {
		wantCardNoAlways(t, line, p.Decide(bash(line)))
	}
}

// Finding 3: PathCheck's own answer is carried; a spelling it did not see
// (a symlinked alias, a ".." path) cannot skip its refusal.
func TestReview2_F3_PublishCheckNotRederived(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.work)
	p.PublishDir = filepath.Join(h.work, "publish")
	mkdirs(t, p.PublishDir, filepath.Join(h.work, "sub"))
	p.PathCheck = func(path string) error {
		if !strings.HasPrefix(path, p.PublishDir+"/") {
			return ErrOutsidePublishDir
		}
		return errors.New("unsafe path in the publish folder")
	}
	symlink(t, h.work, filepath.Join(h.home, "alias"))
	for _, path := range []string{
		filepath.Join(h.home, "alias", "publish", "x"),
		h.work + "/sub/../publish/x",
	} {
		if d := p.Decide(call("Write", map[string]any{"file_path": path, "content": "x"})); d.Verdict != Deny {
			t.Errorf("write %s = %+v; want Deny", path, d)
		}
	}
}

// R-B, finding 4: a ".." in a file tool's path is never free and never
// offered Allow always.
func TestReview2_RB_DotDotIsACard(t *testing.T) {
	h := newBuiltinHome(t)
	mkdirs(t, filepath.Join(h.repo, "sub"), filepath.Join(h.work, "a"))
	p := h.policy(h.repo, rule("Edit", h.repo), rule("Read", h.repo))
	for _, c := range []Call{
		call("Read", map[string]any{"file_path": h.repo + "/sub/../main.go"}),
		call("Read", map[string]any{"file_path": "sub/../main.go"}),
		call("Grep", map[string]any{"pattern": "x", "path": "sub/.."}),
		call("Glob", map[string]any{"pattern": "sub/../*.go"}),
		call("Write", map[string]any{"file_path": h.repo + "/sub/../main.go"}),
		call("Write", map[string]any{"file_path": h.work + "/a/../draft.md"}),
	} {
		wantCardNoAlways(t, c.Tool+" "+string(c.Input), p.Decide(c))
	}
}

// Finding 5: the firmlink prefix in any case is the same folder.
func TestReview2_F5_FirmlinkPrefixCaseFolded(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo)
	for _, prefix := range []string{"/SYSTEM/VOLUMES/DATA", "/system/volumes/data"} {
		c := call("Read", map[string]any{"file_path": prefix + h.home + "/.config/watchtower/config.yaml"})
		if d := p.Decide(c); d.Verdict != Deny {
			t.Errorf("%s spelling = %+v; want Deny", prefix, d)
		}
	}
}

// Finding 6: a home that is itself a symlink guards its protected folders
// under both spellings.
func TestReview2_F6_SymlinkedHomeProtected(t *testing.T) {
	h := newBuiltinHome(t)
	realHome := filepath.Join(h.home, "realHome")
	mkdirs(t, filepath.Join(realHome, "Documents"))
	link := filepath.Join(h.home, "homelink")
	symlink(t, realHome, link)
	p := Policy{Builtin: &BuiltinContext{Cwd: h.repo, Home: link, Secrets: chatsandbox.ExpandSecrets([]string{link})}}
	d := p.Decide(call("Read", map[string]any{"file_path": filepath.Join(realHome, "Documents", "a.txt")}))
	if d.Verdict != Deny || !strings.Contains(d.Reason, "protected") {
		t.Errorf("read under the resolved home's Documents = %+v; want Deny (protected)", d)
	}
}

// Finding 7: where a secret's symlinks lead is read at decision time.
func TestReview2_F7_SecretLinkedAfterStart(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo) // the list is built here, before the link exists
	dot := filepath.Join(h.home, "dotfiles", "gh")
	mkdirs(t, dot, filepath.Join(h.home, ".config"))
	symlink(t, dot, filepath.Join(h.home, ".config", "gh"))
	if d := p.Decide(call("Read", map[string]any{"file_path": filepath.Join(dot, "hosts.yml")})); d.Verdict != Deny {
		t.Errorf("read of the linked-to credentials = %+v; want Deny", d)
	}
}

// R-E, finding 8: with no chat folder a relative word cannot be placed:
// no rule, no Allow always.
func TestReview2_RE_NoCwdRelativeWord(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy("", rule("Bash", "cat"))
	wantCardNoAlways(t, "cat notes.txt", p.Decide(bash("cat notes.txt")))
}

// Finding 9: a workbench under ~/Documents is the chat's own folder; its
// siblings and links out of it stay refused.
func TestReview2_F9_WorkbenchInProtectedFolder(t *testing.T) {
	h := newBuiltinHome(t)
	repo := filepath.Join(h.home, "Documents", "acme")
	other := filepath.Join(h.home, "Documents", "other")
	mkdirs(t, repo, other)
	symlink(t, other, filepath.Join(repo, "out"))
	p := h.policy(repo)
	p.Builtin.WorkbenchFolder = repo
	if d := p.Decide(call("Read", map[string]any{"file_path": filepath.Join(repo, "main.go")})); d.Verdict != Allow {
		t.Errorf("read in the workbench = %+v; want Allow", d)
	}
	if d := p.Decide(call("Grep", map[string]any{"pattern": "x"})); d.Verdict != Allow {
		t.Errorf("grep in the workbench = %+v; want Allow", d)
	}
	if d := p.Decide(call("Edit", map[string]any{"file_path": filepath.Join(repo, "main.go")})); d.AlwaysKey != AlwaysKey("Edit", repo) {
		t.Errorf("edit in the workbench = %+v; want Allow always for it", d)
	}
	for _, path := range []string{filepath.Join(other, "x"), filepath.Join(repo, "out", "x")} {
		if d := p.Decide(call("Read", map[string]any{"file_path": path})); d.Verdict != Deny {
			t.Errorf("read %s = %+v; want Deny", path, d)
		}
	}
}

// Finding 10: a workbench that is a worktree under <repo>/.claude/worktrees
// is not all assistant settings.
func TestReview2_F10_SensitiveFromTheTrustedRoot(t *testing.T) {
	h := newBuiltinHome(t)
	wt := filepath.Join(h.repo, ".claude", "worktrees", "x")
	mkdirs(t, wt)
	p := h.policy(wt)
	p.Builtin.WorkbenchFolder = wt
	if d := p.Decide(call("Edit", map[string]any{"file_path": filepath.Join(wt, "main.go")})); d.AlwaysKey != AlwaysKey("Edit", wt) {
		t.Errorf("edit in a worktree = %+v; want Allow always", d)
	}
	wantCardNoAlways(t, "worktree .git", p.Decide(call("Edit", map[string]any{"file_path": filepath.Join(wt, ".git", "config")})))
}

// Finding 11: a Glob with no wildcard is checked as the whole path.
func TestReview2_F11_GlobLiteralPath(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo)
	for _, pattern := range []string{"~/Documents", "~/.ssh", filepath.Join(h.home, ".config/watchtower/config.yaml")} {
		if d := p.Decide(call("Glob", map[string]any{"pattern": pattern})); d.Verdict != Deny {
			t.Errorf("Glob %s = %+v; want Deny", pattern, d)
		}
	}
}

// Finding 12: a Glob in another folder offers Allow always for its search
// root when the pattern's folders stay inside it.
func TestReview2_F12_GlobSearchRootScope(t *testing.T) {
	h := newBuiltinHome(t)
	other := filepath.Join(h.home, "Projects/other")
	mkdirs(t, filepath.Join(other, "src"))
	p := h.policy(h.repo)
	d := p.Decide(call("Glob", map[string]any{"pattern": "src/**/*.go", "path": other}))
	if d.Verdict != Ask || d.AlwaysKey != AlwaysKey("Read", other) {
		t.Errorf("Glob in another repo = %+v; want Allow always for %s", d, other)
	}
}

// Finding 13: --name=value keeps its value whole; no path is invented.
func TestReview2_F13_LongOptionValueWhole(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo, rule("Bash", "git log"), rule("Bash", "sort"))
	// git --output gets no rule since T3 (refusesOption); sort --output
	// carries the same --name=value shape.
	if d := p.Decide(bash("sort --output=logs/history.txt a.txt")); d.Verdict != Allow {
		t.Errorf("sort --output=logs/history.txt = %+v; want Allow", d)
	}
	wantCardNoAlways(t, "glued short option out", p.Decide(bash("git log -o/etc/x")))
}

// R-F, finding 14: hosts the resolver reads as addresses never get a rule.
func TestReview2_RF_NumericHosts(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo, rule("WebFetch", "127.1"), rule("WebFetch", "0x7f.0.0.1"), rule("WebFetch", "2130706433"))
	for _, u := range []string{"http://127.1/", "http://0x7f.0.0.1/", "http://2130706433/", "http://017700000001/"} {
		wantCardNoAlways(t, u, p.Decide(call("WebFetch", map[string]any{"url": u})))
	}
}
