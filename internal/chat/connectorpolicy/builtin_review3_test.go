package connectorpolicy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"watchtower/internal/chatsandbox"
)

// Regression tests for the Task 6 review, rounds 3 and 4: controller
// rulings R-H to R-M (task-6-findings-r3.md) and R-N to R-R
// (task-6-findings-r4.md).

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

// Round 4, R-N: a home on a protected root (/Volumes) as the chat's folder
// opens nothing protected.
func TestReview4_RN_HomeOnVolumeExemptsNothing(t *testing.T) {
	h := newBuiltinHome(t)
	vh := "/Volumes/ExtDisk/Users/u"
	p := Policy{Builtin: &BuiltinContext{Cwd: vh, WorkbenchFolder: vh, Home: vh, OwnWorkDir: h.work}}
	if d := p.Decide(call("Read", map[string]any{"file_path": vh + "/Documents/x.txt"})); d.Verdict != Deny {
		t.Errorf("read of Documents with the home on a volume as cwd = %+v; want Deny", d)
	}
}

// Round 4, R-P: the worktree skip is for the chat's own worktree only, and
// never skips a sensitive <name> or what lies below it.
func TestReview4_RP_WorktreeSkipOwnOnly(t *testing.T) {
	h := newBuiltinHome(t)
	wt := filepath.Join(h.repo, ".claude", "worktrees")
	mkdirs(t, filepath.Join(wt, ".git"), filepath.Join(wt, "x"), filepath.Join(wt, "y"))
	p := h.policy(h.repo, rule("Edit", h.repo))
	for _, f := range []string{
		filepath.Join(wt, ".git", "config"),
		filepath.Join(wt, ".claude", "settings.json"),
		filepath.Join(h.repo, ".claude", "WORKTREES", ".git", "config"),
		filepath.Join(wt, "x", "a.go"), // not the chat's worktree
	} {
		if d := p.Decide(call("Edit", map[string]any{"file_path": f})); d.Verdict != Ask {
			t.Errorf("edit %s = %+v; want the card", f, d)
		}
	}
	own := filepath.Join(wt, "x")
	q := h.policy(own, rule("Edit", h.repo))
	q.Builtin.WorkbenchFolder = own
	if d := q.Decide(call("Edit", map[string]any{"file_path": filepath.Join(own, "a.go")})); d.Verdict != Allow {
		t.Errorf("edit in the chat's own worktree = %+v; want Allow", d)
	}
	if d := q.Decide(call("Edit", map[string]any{"file_path": filepath.Join(wt, "y", "a.go")})); d.Verdict != Ask {
		t.Errorf("edit in a sibling worktree = %+v; want the card", d)
	}
	// The skip opens no config inside the chat's own worktree, even under
	// a covering Edit rule.
	for _, rel := range []string{".git/config", ".claude/settings.json"} {
		wantCardNoAlways(t, "own worktree "+rel, q.Decide(call("Edit", map[string]any{"file_path": filepath.Join(own, rel)})))
	}
}

// Round 4, R-Q: a secret whose folder links to a protected folder is still
// found where it lands (~/.config -> ~/Documents, workbench
// ~/Documents/watchtower).
func TestReview4_RQ_ParentWalkFailsKeepsLeaf(t *testing.T) {
	h := newBuiltinHome(t)
	if err := os.RemoveAll(filepath.Join(h.home, ".config")); err != nil {
		t.Fatal(err)
	}
	wb := filepath.Join(h.home, "Documents", "watchtower")
	mkdirs(t, wb)
	symlink(t, filepath.Join(h.home, "Documents"), filepath.Join(h.home, ".config"))
	p := h.policy(wb)
	p.Builtin.WorkbenchFolder = wb
	if d := p.Decide(call("Read", map[string]any{"file_path": filepath.Join(wb, "config.yaml")})); d.Verdict != Deny {
		t.Errorf("read of the linked Watchtower config = %+v; want Deny", d)
	}
}

// Round 4, R-R: a secret linked through a differently-cased spelling of
// the workbench is still a secret (alias discovery folds case; denial
// only).
func TestReview4_RR_CaseFoldedAlias(t *testing.T) {
	h := newBuiltinHome(t)
	repo := filepath.Join(h.home, "Documents", "acme")
	keys := filepath.Join(repo, "keys")
	mkdirs(t, keys)
	if _, err := os.Stat(filepath.Join(h.home, "DOCUMENTS")); err != nil {
		t.Skip("case-sensitive volume")
	}
	symlink(t, filepath.Join(h.home, "documents", "acme", "keys"), filepath.Join(h.home, ".config", "gh"))
	p := h.policy(repo)
	p.Builtin.WorkbenchFolder = repo
	if d := p.Decide(call("Read", map[string]any{"file_path": filepath.Join(keys, "hosts.yml")})); d.Verdict != Deny {
		t.Errorf("read of credentials linked by another case = %+v; want Deny", d)
	}
}

// Gate fix (LLMTRANSPORT-01): the scheme check and the default port come
// from webfetch and the port table, with the same answers: each scheme's
// own default port only, nothing but http(s).
func TestGateFix_FetchDefaultPortPerScheme(t *testing.T) {
	h := newBuiltinHome(t)
	p := h.policy(h.repo, rule("WebFetch", "example.com"))
	for _, u := range []string{"http://example.com:80/x", "https://example.com:443/x", "HTTPS://example.com/x"} {
		if d := p.Decide(call("WebFetch", map[string]any{"url": u})); d.Verdict != Allow {
			t.Errorf("%s = %+v; want Allow under the rule", u, d)
		}
	}
	for _, u := range []string{"http://example.com:443/x", "https://example.com:80/x", "https://example.com:0443/x"} {
		wantCardNoAlways(t, u, p.Decide(call("WebFetch", map[string]any{"url": u})))
	}
	for _, u := range []string{"ftp://example.com/x", "file:///etc/hosts", "ws://example.com/"} {
		if d := p.Decide(call("WebFetch", map[string]any{"url": u})); d.Verdict != Deny {
			t.Errorf("%s = %+v; want Deny", u, d)
		}
	}
}
