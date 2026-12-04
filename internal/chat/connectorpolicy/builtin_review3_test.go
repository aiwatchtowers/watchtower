package connectorpolicy

import (
	"path/filepath"
	"strings"
	"testing"

	"watchtower/internal/chatsandbox"
)

// Regression tests for the Task 6 review, round 3: controller rulings R-H
// to R-M of task-6-findings-r3.md.

// R-H: a short option glues its value even when that value holds "=", so
// the value is still placed and must stay in scope.
func TestReview3_RH_GluedShortOptionWithEquals(t *testing.T) {
	h := newBuiltinHome(t)
	for _, tc := range []struct{ rule, line string }{
		{"curl", "curl -o" + h.home + "/Library/LaunchAgents/evil=.plist https://example.com"},
		{"tar", "tar -xf a.tar -C" + h.home + "/Projects/other=x"},
		{"curl", "curl -o/abs/path/report=v2.txt https://example.com"},
	} {
		if d := h.policy(h.repo, rule("Bash", tc.rule)).Decide(bash(tc.line)); d.Verdict == Allow {
			t.Errorf("%s = %+v; want the card", tc.line, d)
		}
	}
	// A glued value with "=" inside the chat's folder is still covered.
	if d := h.policy(h.repo, rule("Bash", "curl")).Decide(bash("curl -oout=v2.txt https://example.com")); d.Verdict != Allow {
		t.Errorf("glued in-folder value = %+v; want Allow under the rule", d)
	}
}

// R-I: a trusted folder that is a home, "/" or an ancestor of a protected
// folder opens nothing protected.
func TestReview3_RI_TrustedAncestorExemptsNothing(t *testing.T) {
	h := newBuiltinHome(t)
	mkdirs(t, filepath.Join(h.home, "Library", "Containers", "x"))
	for _, cwd := range []string{h.home, "/", filepath.Join(h.home, "Library")} {
		p := h.policy(cwd)
		p.Builtin.WorkbenchFolder = cwd
		for _, path := range []string{
			filepath.Join(h.home, "Documents", "x.txt"),
			filepath.Join(h.home, "Library", "Containers", "x", "a"),
		} {
			if d := p.Decide(call("Read", map[string]any{"file_path": path})); d.Verdict != Deny {
				t.Errorf("cwd %s: read %s = %+v; want Deny", cwd, path, d)
			}
		}
	}
}

// R-I: a workbench under a protected folder is also open through the other
// spelling of a symlinked home, its siblings are not.
func TestReview3_RI_WorkbenchUnderSymlinkedHome(t *testing.T) {
	h := newBuiltinHome(t)
	realHome := filepath.Join(h.home, "realHome")
	mkdirs(t, filepath.Join(realHome, "Documents", "acme"), filepath.Join(realHome, "Documents", "other"))
	link := filepath.Join(h.home, "homelink")
	symlink(t, realHome, link)
	wb := filepath.Join(link, "Documents", "acme")
	p := Policy{Builtin: &BuiltinContext{Cwd: wb, WorkbenchFolder: wb, OwnWorkDir: h.work, Home: link,
		Secrets: chatsandbox.ExpandSecrets([]string{link})}}
	if d := p.Decide(call("Read", map[string]any{"file_path": filepath.Join(realHome, "Documents", "acme", "main.go")})); d.Verdict != Allow {
		t.Errorf("read through the resolved home = %+v; want Allow", d)
	}
	if d := p.Decide(call("Read", map[string]any{"file_path": filepath.Join(realHome, "Documents", "other", "x")})); d.Verdict != Deny {
		t.Errorf("read of a sibling = %+v; want Deny", d)
	}
}

// R-I: alias discovery walks with the decision's scoped permission, so a
// secret linked into a workbench under ~/Documents is a secret there.
func TestReview3_RI_SecretLinkedIntoProtectedWorkbench(t *testing.T) {
	h := newBuiltinHome(t)
	repo := filepath.Join(h.home, "Documents", "acme")
	keys := filepath.Join(repo, "keys")
	mkdirs(t, keys, filepath.Join(h.home, ".config"))
	symlink(t, keys, filepath.Join(h.home, ".config", "gh"))
	p := h.policy(repo)
	p.Builtin.WorkbenchFolder = repo
	if d := p.Decide(call("Read", map[string]any{"file_path": filepath.Join(keys, "hosts.yml")})); d.Verdict != Deny {
		t.Errorf("read of the linked credentials in the workbench = %+v; want Deny", d)
	}
}

// R-J: a link in the workbench that lands on the protected folder holding
// it is denied, not a card.
func TestReview3_RJ_WalkEndingOnProtectedAncestor(t *testing.T) {
	h := newBuiltinHome(t)
	repo := filepath.Join(h.home, "Documents", "acme")
	mkdirs(t, repo)
	symlink(t, filepath.Join(h.home, "Documents"), filepath.Join(repo, "up"))
	p := h.policy(repo)
	p.Builtin.WorkbenchFolder = repo
	for _, c := range []Call{
		call("Grep", map[string]any{"pattern": "x", "path": "up"}),
		call("LS", map[string]any{"path": filepath.Join(repo, "up")}),
		call("Read", map[string]any{"file_path": filepath.Join(repo, "up", "x.txt")}),
	} {
		if d := p.Decide(c); d.Verdict != Deny {
			t.Errorf("%s %s = %+v; want Deny", c.Tool, c.Input, d)
		}
	}
}

// R-K: assistant, editor and git config is sensitive whatever the trusted
// root; only a session worktree's own .claude/worktrees/<name> prefix is
// skipped.
func TestReview3_RK_SensitiveWholePath(t *testing.T) {
	h := newBuiltinHome(t)
	cl := filepath.Join(h.home, ".claude")
	mkdirs(t, cl)
	p := h.policy(cl, rule("Edit", cl))
	p.Builtin.WorkbenchFolder = cl
	wantCardNoAlways(t, "workbench ~/.claude settings", p.Decide(call("Edit", map[string]any{"file_path": filepath.Join(cl, "settings.json")})))

	wt := filepath.Join(h.repo, ".claude", "worktrees", "x")
	mkdirs(t, wt)
	q := h.policy(wt)
	q.Builtin.WorkbenchFolder = wt
	if d := q.Decide(call("Edit", map[string]any{"file_path": filepath.Join(wt, "main.go")})); d.AlwaysKey != AlwaysKey("Edit", wt) {
		t.Errorf("edit in a worktree = %+v; want Allow always", d)
	}
	for _, rel := range []string{".claude/settings.json", ".git/hooks/pre-commit", ".mcp.json", ".vscode/tasks.json", ".idea/x.xml"} {
		wantCardNoAlways(t, "worktree "+rel, q.Decide(call("Edit", map[string]any{"file_path": filepath.Join(wt, rel)})))
	}
	// The worktrees folder itself is no exemption for a file directly in it.
	wantCardNoAlways(t, "file in .claude/worktrees", h.policy(h.repo).Decide(call("Edit", map[string]any{"file_path": filepath.Join(h.repo, ".claude", "worktrees", "x.json")})))
}

// R-M: only a wholly numeric host is a numeric address.
func TestReview3_RM_NumericHostWhole(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo)
	d := p.Decide(call("WebFetch", map[string]any{"url": "https://0xdocs.example.com/a"}))
	if d.AlwaysKey == "" || !strings.Contains(d.AlwaysLabel, "0xdocs.example.com") {
		t.Errorf("0xdocs.example.com = %+v; want Allow always offered", d)
	}
	for _, host := range []string{"0x7f.1", "0x7f000001", "127.1", "0177.0.0.1", "1.2.3.4."} {
		wantCardNoAlways(t, host, p.Decide(call("WebFetch", map[string]any{"url": "http://" + host + "/"})))
	}
}
