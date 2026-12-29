package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/orchestrator"
	"watchtower/internal/ownerconfirm"
	"watchtower/internal/tools"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmanact"
)

const (
	parkedMain  = "Parked for the owner: main_ref — continue with other work"
	refusedMain = "Parked for the owner: a push to main. This session is handed to Watchman; continue with other work."
	guardHead   = "1111111111111111111111111111111111111111"
	guardMoved  = "2222222222222222222222222222222222222222"
)

// guardCLI runs `watchman guard args…` as the owner: without the markers of
// an agent's shell the session's tests set.
func guardCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	for _, name := range agentEnvMarkers {
		if was, ok := os.LookupEnv(name); ok {
			require.NoError(t, os.Unsetenv(name))
			defer func() { _ = os.Setenv(name, was) }()
		}
	}
	return guardCLIAsIs(t, args...)
}

func guardCLIAsIs(t *testing.T, args ...string) (string, error) {
	t.Helper()
	reset := func() {
		ownerPressFlagJSON, ownerPressFlagNote, ownerPressFlagSeen = false, "", ""
		for _, c := range watchmanCmd.Commands() { // cobra keeps Changed between runs
			for _, verb := range c.Commands() {
				if f := verb.Flags().Lookup("seen"); f != nil {
					f.Changed = false
				}
			}
		}
	}
	reset()
	defer reset()
	return runWatchman(t, append([]string{"guard"}, args...)...)
}

// ghAnswers makes the verbs' gh answer pull request 48 of acme/x with *head;
// an empty one is an outage.
func ghAnswers(t *testing.T, head *string) {
	t.Helper()
	prev := watchmanGuardGH
	watchmanGuardGH = func(_ context.Context, _, name string, args ...string) ([]byte, error) {
		line := name + " " + strings.Join(args, " ")
		switch {
		case *head == "":
			return nil, errors.New("HTTP 502")
		case strings.HasPrefix(line, "gh pr view 48 -R acme/x "):
			return json.Marshal(map[string]any{"number": 48, "state": "OPEN", "title": "Add the export", "headRefOid": *head, "baseRefName": "main"})
		case strings.HasPrefix(line, "gh repo view acme/x "):
			return []byte(`{"mergeCommitAllowed":false,"squashMergeAllowed":true,"rebaseMergeAllowed":true,"defaultBranchRef":{"name":"main"}}`), nil
		}
		return nil, fmt.Errorf("unexpected command: %s", line)
	}
	t.Cleanup(func() { watchmanGuardGH = prev })
}

// guardRepo is an armed session whose folder is a real repository with the
// guard's git hooks, a bare remote, and this test binary as the watchtower the
// hook asks.
type guardRepo struct {
	t            *testing.T
	id           int64
	work, remote string
	deps         watchmanGuardDeps
	d            *db.DB
}

func newGuardRepo(t *testing.T) *guardRepo {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, k := range []string{"GIT_AUTHOR", "GIT_COMMITTER"} {
		t.Setenv(k+"_NAME", "Acme Dev")
		t.Setenv(k+"_EMAIL", "dev@example.com") // leak-check:allow: test git remote URL, not an email
	}
	id, folder := guardSession(t, true)
	r := &guardRepo{t: t, id: id, work: folder, remote: filepath.Join(t.TempDir(), "remote.git")}
	r.git("init", "-q", "--bare", "-b", "main", r.remote)
	r.git("init", "-q", "-b", "main")
	r.git("commit", "-q", "--allow-empty", "-m", "init")
	r.git("remote", "add", "origin", r.remote)
	r.git("push", "-q", "origin", "main")
	r.git("checkout", "-q", "-b", "feature/x")

	exe, err := os.Executable()
	require.NoError(t, err)
	r.cli("exec env " + runCLIEnv + "=1 GORACE=atexit_sleep_ms=0 '" + exe + `' "$@"`)
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	require.NoError(t, watchmanact.WriteSidecar(watchmanact.SidecarPath(cfg.WorkspaceDir()),
		[]db.ArmedSession{{SessionID: id, WorkbenchID: 1, Folder: folder}}, false))

	var store *countingGuardStore
	live := defaultWatchmanGuardDeps()
	r.deps = guardDeps(t, &store)
	r.deps.push, r.deps.plainPush, r.deps.merge = live.push, live.plainPush, live.merge
	r.deps.now, r.deps.branch = time.Now, live.branch
	var path string
	r.d = openAgentsTestMain(t, &path)
	return r
}

// cli installs the git hooks with a watchtower that is this script.
func (r *guardRepo) cli(body string) {
	r.t.Helper()
	bin := filepath.Join(r.t.TempDir(), "watchtower")
	require.NoError(r.t, os.WriteFile(bin, []byte("#!/bin/sh\n"+body+"\n"), 0o755)) // #nosec G306 -- run by the hook
	r.hookCLI(bin)
}

func (r *guardRepo) hookCLI(bin string) {
	r.t.Helper()
	prev := watchmanact.HookCLI
	watchmanact.HookCLI = func() string { return bin }
	defer func() { watchmanact.HookCLI = prev }()
	cfg, err := workspaceConfigFromFlags()
	require.NoError(r.t, err)
	require.NoError(r.t, watchmanact.EnsureHooks(context.Background(), r.work, cfg.WorkspaceDir()))
}

func (r *guardRepo) git(args ...string) string {
	r.t.Helper()
	out, err := r.gitIn(r.work, args...)
	require.NoError(r.t, err, "git %v: %s", args, out)
	return strings.TrimSpace(out)
}

func (r *guardRepo) gitIn(dir string, args ...string) (string, error) {
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	return string(out), err
}

func (r *guardRepo) commit(message string) string {
	r.git("commit", "-q", "--allow-empty", "-m", message)
	return r.git("rev-parse", "HEAD")
}

func (r *guardRepo) remoteRef(ref string) string {
	out, err := r.gitIn(r.remote, "rev-parse", "--verify", "-q", ref)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// ask runs the guard hook on a command; "" lets it run.
func (r *guardRepo) ask(command string) string {
	r.t.Helper()
	out, _ := runGuardHook(r.deps, guardInput(r.t, "Bash", map[string]string{"command": command}, r.work))
	return guardDenial(r.t, out)
}

func (r *guardRepo) lastItem() db.WatchmanItem {
	r.t.Helper()
	return lastGuardItem(r.t, r.d)
}

func lastGuardItem(t *testing.T, d *db.DB) db.WatchmanItem {
	t.Helper()
	var id int64
	require.NoError(t, d.QueryRow(`SELECT MAX(id) FROM watchman_items WHERE kind = 'guard'`).Scan(&id))
	it, err := d.WatchmanItemByID(context.Background(), id)
	require.NoError(t, err)
	return it
}

// allow stops the push, gives the owner's yes, and has the guard let it run.
func (r *guardRepo) allow(args ...string) {
	r.t.Helper()
	command := "git " + strings.Join(args, " ")
	require.Contains(r.t, r.ask(command), "Parked for the owner", command)
	out, err := guardCLI(r.t, "allow", strconv.FormatInt(r.lastItem().ID, 10), "--json")
	require.NoError(r.t, err, out)
	require.JSONEq(r.t, `{"ok":true,"settled":false,"moved":false,"told":false,
		"later":"Saved. The agent reads it when Watchtower's background service runs.","error":""}`, out)
	require.Empty(r.t, r.ask(command), "the owner's pass: %s", command)
}

func (r *guardRepo) refused(why string, args ...string) {
	r.t.Helper()
	out, err := r.gitIn(r.work, args...)
	assert.Error(r.t, err, "%s: %s", why, out)
	assert.Contains(r.t, out, "This session is handed to Watchman; continue with other work.", why)
}

// TestWATCHMAN01_PrePushOnlyTheAllowedPush pins WATCHMAN-01: of a session
// handed to Watchman only the push the owner allowed gets out, once.
func TestWATCHMAN01_PrePushOnlyTheAllowedPush(t *testing.T) {
	r := newGuardRepo(t)
	push := []string{"push", "origin", "HEAD:main"}
	head := r.commit("one")
	r.refused("nobody was asked", push...)

	r.allow(push...)
	r.git(push...)
	assert.Equal(t, head, r.remoteRef("refs/heads/main"))
	head = r.commit("two")
	r.refused("a second push", push...)

	t.Run("a tag and a forced push", func(t *testing.T) {
		r.git("tag", "v1")
		r.refused("a tag", "push", "origin", "v1")
		r.allow("push", "origin", "tag", "v1")
		r.git("push", "origin", "tag", "v1")
		assert.Equal(t, head, r.remoteRef("refs/tags/v1"))
		r.git("push", "origin", "feature/x")
		r.git("reset", "-q", "--hard", "HEAD~1")
		forced := r.commit("other")
		r.refused("a forced push", "push", "--force", "origin", "feature/x")
		r.allow("push", "--force", "origin", "feature/x")
		r.git("push", "--force", "origin", "feature/x")
		assert.Equal(t, forced, r.remoteRef("refs/heads/feature/x"))
	})
	t.Run("another push", func(t *testing.T) {
		before := r.remoteRef("refs/heads/main")
		r.git("reset", "-q", "--hard", before)
		r.commit("asked about")
		r.allow(push...)
		allowed := r.git("rev-parse", "HEAD")
		r.commit("and one more")
		r.refused("another commit", push...)
		r.git("reset", "-q", "--hard", allowed)
		r.git("tag", "v2")
		r.refused("another ref", "push", "origin", "v2")
		r.refused("an extra ref beside it", "push", "origin", "HEAD:main", "v2")
		r.git("remote", "add", "fork", r.remote)
		r.refused("another remote", "push", "fork", "HEAD:main")
		other := filepath.Join(t.TempDir(), "bare.git")
		r.git("clone", "-q", "--bare", r.remote, other)
		r.git("remote", "set-url", "origin", other)
		r.refused("the remote's name with another address", push...)
		r.git("remote", "set-url", "origin", r.remote)
		wt := filepath.Join(t.TempDir(), "wt")
		r.git("worktree", "add", "-q", "--detach", wt, "HEAD")
		cfg, err := workspaceConfigFromFlags()
		require.NoError(t, err)
		require.NoError(t, watchmanact.WriteSidecar(watchmanact.SidecarPath(cfg.WorkspaceDir()),
			[]db.ArmedSession{{SessionID: r.id, WorkbenchID: 1, Folder: r.work}, {SessionID: r.id + 1, WorkbenchID: 1, Folder: wt}}, false))
		out, err := r.gitIn(wt, push...)
		assert.Error(t, err, "another worktree: %s", out)
		assert.Equal(t, before, r.remoteRef("refs/heads/main"))

		set := func(q string, args ...any) {
			_, err := r.d.Exec(q, args...)
			require.NoError(t, err)
		}
		id := r.lastItem().ID
		until := time.Now().Add(-time.Minute).UTC().Format("2006-01-02T15:04:05.000Z")
		var was string
		require.NoError(t, r.d.QueryRow(`SELECT pass_until FROM watchman_items WHERE id = ?`, id).Scan(&was))
		set(`UPDATE watchman_items SET pass_until = ? WHERE id = ?`, until, id)
		r.refused("minute 31", push...)
		set(`UPDATE watchman_items SET pass_until = ?, pass_by = 'watchman' WHERE id = ?`, was, id)
		r.refused("a pass of Watchman", push...)
		set(`UPDATE watchman_items SET pass_by = 'owner' WHERE id = ?`, id)

		exe, err := os.Executable()
		require.NoError(t, err)
		r.cli("exit 1")
		r.refused("a failing CLI", push...)
		r.hookCLI(filepath.Join(t.TempDir(), "gone"))
		r.refused("a missing CLI", push...)
		r.cli("exec env " + runCLIEnv + "=1 GORACE=atexit_sleep_ms=0 '" + exe + `' "$@"`)
		r.git(push...) // still there for the push it is for
		assert.Equal(t, allowed, r.remoteRef("refs/heads/main"))
	})
}

// The owner's yes to a plain push is no yes to one that replaces history, nor
// is one to a trial run a yes to the push.
func TestWATCHMAN01_PrePushPlainYesIsNoForcedPush(t *testing.T) {
	r := newGuardRepo(t)
	colleague := filepath.Join(t.TempDir(), "colleague")
	r.git("clone", "-q", r.remote, colleague)
	_, err := r.gitIn(colleague, "commit", "-q", "--allow-empty", "-m", "theirs")
	require.NoError(t, err)
	_, err = r.gitIn(colleague, "push", "-q", "origin", "main")
	require.NoError(t, err)
	theirs := r.remoteRef("refs/heads/main")

	head := r.commit("mine")
	r.allow("push", "origin", "HEAD:main")
	for _, forced := range [][]string{{"push", "--force", "origin", "HEAD:main"}, {"push", "origin", "+HEAD:main"}} {
		r.refused("a commit this repository does not know", forced...)
	}
	r.git("fetch", "-q", "origin")
	r.refused("a commit it knows", "push", "--force", "origin", "HEAD:main")
	require.Equal(t, theirs, r.remoteRef("refs/heads/main"), "the colleague's commit stays")

	r.allow("push", "--force", "origin", "HEAD:main")
	r.git("push", "--force", "origin", "HEAD:main")
	assert.Equal(t, head, r.remoteRef("refs/heads/main"), "a forced push he said yes to")

	// The same for a tag the server has.
	r.git("tag", "v1", head)
	r.git("push", "-q", "--no-verify", "origin", "v1")
	next := r.commit("next")
	r.git("tag", "-f", "v1", next)
	r.allow("push", "origin", "tag", "v1")
	r.refused("a moved tag", "push", "--force", "origin", "tag", "v1")
	assert.Equal(t, head, r.remoteRef("refs/tags/v1"))

	for _, command := range []string{"git push --dry-run origin HEAD:main", "git push -n origin HEAD:main"} {
		before := r.lastItem().ID
		assert.Equal(t, pushFormText, r.ask(command))
		if it := r.lastItem(); it.ID != before {
			assert.NotEqual(t, "parked", it.Outcome, "nothing to allow: %s", command)
			_, err := guardCLI(t, "allow", strconv.FormatInt(it.ID, 10))
			assert.Error(t, err, command)
		}
		r.refused("a real push after "+command, "push", "origin", "HEAD:main")
	}
}

const pushFormText = "Watchman: this form of push cannot be checked. Run it in the repository's folder as git push <remote> <branch>, or git push <remote> <from>:refs/heads/<to>, without other options."

// A tag pushed by its bare name and a deletion are the owner's: only git says
// so, the text of the command does not.
func TestGuardHook_NamedTagAndDeletion(t *testing.T) {
	r := newGuardRepo(t)
	head := r.commit("one")
	assert.Empty(t, r.ask("git push origin feature/x"), "an ordinary push")
	r.git("push", "-q", "origin", "feature/x")
	r.git("tag", "nightly")
	parked := func(limit, command string, refs ...db.GuardRef) {
		t.Helper()
		assert.Equal(t, "Parked for the owner: "+limit+" — continue with other work", r.ask(command))
		it := r.lastItem()
		assert.Equal(t, command, it.GuardText)
		var push db.GuardPush
		require.NoError(t, json.Unmarshal([]byte(it.PushRefs), &push), command)
		assert.Equal(t, refs, push.Refs, command)
	}
	tag := db.GuardRef{Ref: "refs/tags/nightly", Commit: head}
	parked("tag", "git push origin nightly", tag)
	parked("tag", "git push origin nightly feature/x", db.GuardRef{Ref: "refs/heads/feature/x", Commit: head}, tag)
	r.allow("push", "origin", "nightly")
	r.git("push", "origin", "nightly")
	assert.Equal(t, head, r.remoteRef("refs/tags/nightly"))
	gone := db.GuardRef{Ref: "refs/heads/feature/x", Commit: db.NoCommit}
	parked("force_push", "git push origin --delete feature/x", gone)
	parked("force_push", "git push origin :refs/heads/feature/x", gone)
	parked("tag", "git push origin :nightly", db.GuardRef{Ref: "refs/tags/nightly", Commit: db.NoCommit})
	r.allow("push", "origin", ":feature/x")
	r.git("push", "origin", ":feature/x")
	assert.Empty(t, r.remoteRef("refs/heads/feature/x"))

	// One he cannot be shown whole goes back, as every owner's action does.
	long := "echo " + strings.Repeat("x", watchman.WholeCommandLimit) + " && git push origin nightly"
	assert.Equal(t, watchman.RewriteText(watchman.Verdict{Why: watchman.WhyNotWhole}), r.ask(long))

	// What git cannot say here goes on, and the pre-push hook names the form.
	for _, command := range []string{"git commit --allow-empty -m x && git push origin nightly", "git push origin --delete unknown-here"} {
		assert.Empty(t, r.ask(command), command)
	}
	r.deps.plainPush = func(context.Context, string, watchman.PermissionAsk) (*db.GuardPush, error) {
		return nil, context.DeadlineExceeded
	}
	assert.Empty(t, r.ask("git push origin nightly"), "git was too slow")
	r.git("tag", "later")
	assert.Contains(t, r.mustRefuse("push", "origin", "later"), "\nWatchman: run this push on its own as git push origin tag later.\n")
}

// git calls its hook once for each address of a remote; the owner's yes to the
// push holds for each of them once, and for no other.
func TestWATCHMAN01_PrePushSeveralAddresses(t *testing.T) {
	r := newGuardRepo(t)
	second := filepath.Join(t.TempDir(), "second.git")
	r.git("clone", "-q", "--bare", r.remote, second)
	r.git("remote", "set-url", "--add", "--push", "origin", r.remote)
	r.git("remote", "set-url", "--add", "--push", "origin", second)
	at := func(remote, ref string) string {
		out, err := r.gitIn(remote, "rev-parse", "--verify", "-q", ref)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(out)
	}
	both := func(ref, want string) {
		t.Helper()
		assert.Equal(t, want, at(r.remote, ref), ref)
		assert.Equal(t, want, at(second, ref), ref)
	}
	head := r.commit("one")
	push := []string{"push", "origin", "HEAD:main"}
	r.allow(push...)
	r.git(push...)
	both("refs/heads/main", head)
	_, err := r.gitIn(second, "update-ref", "refs/heads/main", head+"~1")
	require.NoError(t, err)
	r.refused("the same push again", push...)

	r.git("tag", "nightly")
	r.allow("push", "origin", "nightly")
	r.git("push", "origin", "nightly")
	both("refs/tags/nightly", head)
	r.allow("push", "origin", ":nightly")
	r.git("push", "origin", ":nightly")
	both("refs/tags/nightly", "")

	r.commit("two")
	r.allow(push...)
	r.git("remote", "set-url", "--delete", "--push", "origin", second)
	third := filepath.Join(t.TempDir(), "third.git")
	r.git("clone", "-q", "--bare", r.remote, third)
	before := at(third, "refs/heads/main")
	r.git("remote", "set-url", "--add", "--push", "origin", third)
	r.refused("an address he was not asked about", push...)
	assert.Equal(t, before, at(third, "refs/heads/main"))
}

func TestGuardHook_PushForms(t *testing.T) {
	r := newGuardRepo(t)
	r.commit("one")
	r.git("tag", "nightly")
	for _, command := range []string{"git push -o ci.skip origin HEAD:main", "git push --force origin nightly:main",
		"GIT_DIR=" + r.work + "/.git git push origin HEAD:main", "export GIT_DIR=/elsewhere/.git; git push origin HEAD:main"} {
		assert.Equal(t, pushFormText, r.ask(command), command)
	}
	assert.Equal(t, "Parked for the owner: force_push — continue with other work", r.ask("git push -fu origin feature/x"))
	r.deps.push = func(context.Context, string, watchman.PermissionAsk) (*db.GuardPush, error) {
		return nil, fmt.Errorf("reading: %w", context.DeadlineExceeded)
	}
	assert.Equal(t, cannotCheckText, r.ask("git push origin HEAD:main"), "git was too slow")
}

func TestGuardHook_Push(t *testing.T) {
	r := newGuardRepo(t)
	head := r.commit("one")
	assert.Equal(t, parkedMain, r.ask("git push origin HEAD:main"))
	it := r.lastItem()
	var push db.GuardPush
	require.NoError(t, json.Unmarshal([]byte(it.PushRefs), &push))
	assert.Equal(t, []db.GuardRef{{Ref: "refs/heads/main", Commit: head}}, push.Refs)
	assert.Nil(t, it.MergePR)

	parked := it.ID
	assert.Equal(t, "Watchman: name the remote and the branch.", r.ask("git push --force"))
	assert.Contains(t, r.ask("git commit -m x && git push origin HEAD:main"), "Run its steps as separate plain commands")
	var keyed int
	require.NoError(t, r.d.QueryRow(`SELECT COUNT(*) FROM watchman_items WHERE id > ? AND outcome = 'parked' AND guard_key != ''`, parked).Scan(&keyed))
	assert.Zero(t, keyed, "nothing to allow")
	assert.Equal(t, refusedMain, strings.Split(r.mustRefuse("push", "origin", "HEAD:main"), "\n")[0])
}

func (r *guardRepo) mustRefuse(args ...string) string {
	r.t.Helper()
	out, err := r.gitIn(r.work, args...)
	require.Error(r.t, err)
	return out
}

// A stop on a merge asks nobody outside: the daemon reads the pull request.
func TestGuardHook_NoNetwork(t *testing.T) {
	r := newGuardRepo(t)
	setAutoMerge(t, r.d, "off") // the owner's merges
	bin := t.TempDir()
	ran := filepath.Join(bin, "ran")
	for _, name := range []string{"gh", "curl", "ssh"} {
		require.NoError(t, os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\necho "+name+" >> '"+ran+"'\n"), 0o755)) // #nosec G306 -- a fake program
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	woken := 0
	r.deps.wakeMerge = func() { woken++ }
	r.git("remote", "set-url", "origin", "git@github.com:acme/x.git") // leak-check:allow: test git remote URL, not an email
	require.Contains(t, r.ask("gh pr merge 48 --squash"), "Parked for the owner")
	it := r.lastItem()
	require.NotNil(t, it.MergePR)
	assert.Equal(t, db.GuardPR{Repo: "acme/x", Number: 48, Method: "squash"}, *it.MergePR)
	assert.Equal(t, 1, woken, "the daemon reads it now")
	require.Contains(t, r.ask("gh pr merge --squash"), "Parked for the owner")
	assert.Nil(t, r.lastItem().MergePR, "the agent did not say which")
	require.Equal(t, parkedMain, r.ask("git push origin HEAD:main"))
	assert.Equal(t, 1, woken)
	assert.NoFileExists(t, ran)
}

func TestWatchmanGuardVerbs(t *testing.T) {
	r := newGuardRepo(t)
	setAutoMerge(t, r.d, "off") // the owner's merges
	head := guardHead
	ghAnswers(t, &head)
	r.git("remote", "set-url", "origin", "git@github.com:acme/x.git") // leak-check:allow: test git remote URL, not an email
	stop := func(command string) string {
		require.Contains(t, r.ask(command), "Parked for the owner")
		return strconv.FormatInt(r.lastItem().ID, 10)
	}
	merge := stop("gh pr merge 48")
	out, err := guardCLI(t, "allow", merge, "--json")
	require.Error(t, err, "not read yet")
	assert.Equal(t, []string{"error", "moved", "ok", "settled", "told"}, jsonKeys(t, out))
	assert.Contains(t, out, "Could not read pull request #48")

	head = ""
	_, err = guardCLI(t, "retry", merge)
	assert.ErrorContains(t, err, "Could not read pull request #48")
	head = guardHead
	_, err = guardCLI(t, "retry", merge)
	require.NoError(t, err)
	assert.Equal(t, guardHead, r.lastItem().MergePR.Head)

	head = guardMoved
	out, err = guardCLI(t, "allow", merge, "--json")
	require.NoError(t, err)
	assert.JSONEq(t, `{"ok":true,"settled":false,"moved":true,"told":false,"error":""}`, out)
	pinned := "gh pr merge 48 -R acme/x --squash --match-head-commit "
	assert.NotEmpty(t, r.ask(pinned+guardMoved), "nothing is allowed yet")
	out, err = guardCLI(t, "allow", merge)
	require.NoError(t, err)
	assert.Contains(t, out, pinned+guardMoved)
	assert.NotEmpty(t, r.ask("gh pr merge 48"), "never as it stood")
	assert.NotEmpty(t, r.ask(pinned+guardHead))
	assert.Empty(t, r.ask(pinned+guardMoved))
	assert.NotEmpty(t, r.ask(pinned+guardMoved), "once")

	denied := stop("gh release create v1")
	_, err = guardCLI(t, "deny", denied)
	require.NoError(t, err)
	out, err = guardCLI(t, "allow", denied, "--json")
	require.NoError(t, err)
	assert.JSONEq(t, `{"ok":true,"settled":true,"moved":false,"told":false,"error":""}`, out)
	assert.NotEmpty(t, r.ask("gh release create v1"))
	for _, bad := range []string{"0", "x", "999"} {
		_, err = guardCLI(t, "allow", bad)
		assert.Error(t, err, bad)
	}
}

// TestWATCHMAN01_OwnerPassNeedsTheDesktop pins WATCHMAN-01: without an agent's
// markers (env -u drops them) allow and deny still write nothing until the
// owner confirms in the running app what he is shown.
func TestWATCHMAN01_OwnerPassNeedsTheDesktop(t *testing.T) {
	r := newGuardRepo(t)
	setAutoMerge(t, r.d, "off") // the owner's merges
	head := guardHead
	ghAnswers(t, &head)
	r.git("remote", "set-url", "origin", "git@github.com:acme/x.git") // leak-check:allow: test git remote URL, not an email
	require.NotEmpty(t, r.ask("gh release create v1"))
	release := strconv.FormatInt(r.lastItem().ID, 10)
	require.NotEmpty(t, r.ask("gh pr merge 48"))
	merge := strconv.FormatInt(r.lastItem().ID, 10)
	_, err := guardCLI(t, "retry", merge)
	require.NoError(t, err)
	dump := func() (all string) {
		require.NoError(t, r.d.QueryRow(`SELECT group_concat(id || guard_key || guard_text || pass_by || COALESCE(pass_until, '') || COALESCE(owner_done_at, '') || merge_pr, '|')
			FROM watchman_items`).Scan(&all))
		return all
	}
	before := dump()
	pinned := "gh pr merge 48 -R acme/x --squash --match-head-commit "
	for name, answer := range map[string]struct {
		rep ownerconfirm.Reply
		err error
	}{"no Desktop": {err: ownerconfirm.ErrNoDesktop}, "he declined": {rep: ownerconfirm.Reply{Decision: "declined"}}} {
		asked := withOwnerDesktop(t, answer.rep, answer.err)
		for _, verb := range []string{"allow", "deny"} {
			_, err := guardCLI(t, verb, release)
			assert.ErrorContains(t, err, "refusing to", "%s: %s", name, verb)
			_, err = guardCLI(t, verb, merge)
			assert.ErrorContains(t, err, "refusing to", "%s: %s", name, verb)
		}
		require.Len(t, *asked, 4)
		assert.Contains(t, (*asked)[0].Detail, "gh release create v1")
		assert.Contains(t, (*asked)[1].Detail, pinned+guardHead)
		assert.Contains(t, (*asked)[2].Detail, "gh release create v1")
		assert.Contains(t, (*asked)[3].Detail, "gh pr merge 48")
		head = guardMoved
		_, err := guardCLI(t, "allow", merge)
		assert.ErrorContains(t, err, "refusing to", "a moved one")
		head = guardHead
	}
	assert.Equal(t, before, dump())
	withOwnerDesktop(t, ownerconfirm.Reply{Decision: ownerconfirm.Confirmed}, nil)
	_, err = guardCLI(t, "allow", merge)
	require.NoError(t, err)
	assert.Empty(t, r.ask(pinned+guardHead))
}

// TestWATCHMAN01_OwnerPassOnlyByOwner pins WATCHMAN-01: only the owner's own
// press gives his pass. The verb refuses under every marker of an agent's
// shell, and nothing else reaches it.
func TestWATCHMAN01_OwnerPassOnlyByOwner(t *testing.T) {
	id, folder := guardSession(t, true)
	var store *countingGuardStore
	deps := guardDeps(t, &store)
	deps.now = time.Now
	call := guardInput(t, "Bash", map[string]string{"command": "gh release create v1"}, folder)
	out, _ := runGuardHook(deps, call)
	require.NotEmpty(t, guardDenial(t, out))
	var path string
	d := openAgentsTestMain(t, &path)
	item := strconv.FormatInt(lastGuardItem(t, d).ID, 10)
	passes := func() (n int) {
		require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM watchman_items WHERE session_id = ? AND (pass_by != '' OR owner_done_at IS NOT NULL)`, id).Scan(&n))
		return n
	}
	for _, name := range agentEnvMarkers { // guardSession set one
		t.Setenv(name, "") // puts the shell's own back at the end
		require.NoError(t, os.Unsetenv(name))
	}
	for _, name := range agentEnvMarkers {
		require.NoError(t, os.Setenv(name, "1"))
		for _, verb := range []string{"allow", "deny", "retry"} {
			_, err := guardCLIAsIs(t, verb, item)
			assert.ErrorContains(t, err, "under an AI agent", "%s under %s", verb, name)
		}
		require.NoError(t, os.Unsetenv(name))
	}
	assert.Zero(t, passes())
	_, err := guardCLIAsIs(t, "allow", item)
	require.NoError(t, err)
	assert.Equal(t, 1, passes())

	// The registry of the agents and the one of the chat hold no such tool.
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	for _, bigChat := range []bool{false, true} {
		for _, tool := range buildToolRegistryFor(cfg, d, bigChat).All() {
			assert.NotRegexp(t, `(?i)guard|allow|_pass`, tool.Name)
		}
	}
	// And in the sources only the verb reaches the pass.
	want := map[string]string{"AllowGuardStopTx": "internal/watchmanact/guard_merge.go", "AllowGuardStop": "cmd/watchman_guard.go", "runWatchmanGuardAllow": "cmd/watchman_guard.go"}
	wd, err := os.Getwd()
	require.NoError(t, err)
	root := filepath.Dir(wd)
	called := regexp.MustCompile(`\b(AllowGuardStopTx|AllowGuardStop|runWatchmanGuardAllow)\b`)
	for _, dir := range []string{"cmd", "internal"} {
		require.NoError(t, filepath.WalkDir(filepath.Join(root, dir), func(p string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return err
			}
			raw, err := os.ReadFile(p) // #nosec G122 -- the repository's own sources
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, p)
			for _, line := range strings.Split(string(raw), "\n") {
				if code := strings.TrimSpace(line); !strings.HasPrefix(code, "//") && !strings.HasPrefix(code, "func ") {
					for _, name := range called.FindAllString(code, -1) {
						assert.Equal(t, want[name], filepath.ToSlash(rel), "%s is reached by: %s", name, code)
					}
				}
			}
			return nil
		}))
	}
}

// The hook's question is asked under an agent and gives nothing by itself.
func TestWatchmanGuardPushCheck(t *testing.T) {
	r := newGuardRepo(t)
	cfg, err := workspaceConfigFromFlags()
	require.NoError(t, err)
	check := func(stdin string, args ...string) string {
		cmd := exec.Command(os.Args[0], append([]string{"watchman", "guard", "push-check"}, args...)...)
		cmd.Env = append(os.Environ(), runCLIEnv+"=1", "CLAUDECODE=1", "GORACE=atexit_sleep_ms=0")
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.Output()
		if strings.TrimSpace(string(out)) != watchmanact.PushAllowed {
			assert.Error(t, err)
		}
		return strings.TrimSpace(string(out))
	}
	head := r.commit("one")
	line := "HEAD " + head + " refs/heads/main " + db.NoCommit + "\n"
	gitDir, err := filepath.EvalSymlinks(filepath.Join(r.work, ".git"))
	require.NoError(t, err)
	args := []string{"--db=" + cfg.DBPath(), "--git-dir=" + gitDir, "--remote=origin", "--url=" + r.remote}
	assert.NotEqual(t, watchmanact.PushAllowed, check(line, args...), "nobody allowed it")
	r.allow("push", "origin", "HEAD:main")
	for name, bad := range map[string]string{"no lines": "", "a line of three": "HEAD " + head + " refs/heads/main\n", "a second ref": line + "HEAD " + head + " refs/heads/y " + db.NoCommit + "\n"} {
		assert.NotEqual(t, watchmanact.PushAllowed, check(bad, args...), name)
	}
	gone := filepath.Join(t.TempDir(), "watchtower.db")
	assert.NotEqual(t, watchmanact.PushAllowed, check(line, append([]string{"--db=" + gone}, args[1:]...)...), "no database")
	assert.NoFileExists(t, gone)
	assert.Equal(t, watchmanact.PushAllowed, check(line, args...))
	assert.NotEqual(t, watchmanact.PushAllowed, check(line, args...), "once")
}

// The owner's yes to a push is used up by the push, not by a try that ended
// before it: the repository's own pre-push hook comes first, and a check that
// failed is no answer of his.
func TestWatchmanGuard_PushThatDidNotGoOut(t *testing.T) {
	r := newGuardRepo(t)
	exe, err := os.Executable()
	require.NoError(t, err)
	works := "exec env " + runCLIEnv + "=1 GORACE=atexit_sleep_ms=0 '" + exe + `' "$@"`
	ran := filepath.Join(t.TempDir(), "ran")
	own := func(body string) {
		dir := filepath.Join(r.work, ".git", "hooks")
		require.NoError(t, os.MkdirAll(dir, 0o755))                                                                               // #nosec G301 -- git's own folder
		require.NoError(t, os.WriteFile(filepath.Join(dir, "pre-push"), []byte("#!/bin/sh\ncat > '"+ran+"'\n"+body+"\n"), 0o755)) // #nosec G306 -- run by git
	}
	push := []string{"push", "origin", "HEAD:main"}
	const command = "git push origin HEAD:main"
	head := r.commit("one")

	own("exit 0")
	r.refused("not allowed", push...)
	assert.NoFileExists(t, ran, "the own hook may upload: not before the yes")

	r.allow(push...)
	own("echo the tests are red; exit 3")
	out, err := r.gitIn(r.work, push...)
	require.Error(t, err, out)
	assert.Contains(t, out, "the tests are red")
	assert.NotContains(t, out, "handed to Watchman", "it is not Watchman's no")
	assert.FileExists(t, ran)

	const failed = "Watchman: the owner's answer to this push could not be checked. It is not a no: run the same push once more."
	own("exit 0")
	require.Empty(t, r.ask(command), "the same push again")
	r.cli("exit 1")
	out, err = r.gitIn(r.work, push...)
	require.Error(t, err, out)
	assert.Contains(t, out, failed)
	assert.NotContains(t, out, "needs the owner's yes")

	// The look works and the last check does not.
	r.cli(`case "$*" in *--look*) ;; *) exit 1 ;; esac` + "\n" + works)
	require.Empty(t, r.ask(command))
	out, err = r.gitIn(r.work, push...)
	require.Error(t, err, out)
	assert.Contains(t, out, failed)

	r.cli(works)
	require.Empty(t, r.ask(command))
	r.git(push...)
	assert.Equal(t, head, r.remoteRef("refs/heads/main"))
	assert.Equal(t, parkedMain, r.ask(command), "it went out: a new question")

	t.Run("another commit is another push", func(t *testing.T) {
		r.commit("two")
		r.allow(push...)
		r.commit("three")
		assert.Equal(t, parkedMain, r.ask(command))
	})
	t.Run("one that replaces history is asked about again", func(t *testing.T) {
		r.git("push", "origin", "feature/x")
		r.git("reset", "-q", "--hard", "HEAD~1")
		r.commit("other")
		r.allow("push", "--force", "origin", "feature/x")
		assert.Contains(t, r.ask("git push --force origin feature/x"), "Parked for the owner")
	})
	t.Run("after its time", func(t *testing.T) {
		r.git("checkout", "-q", "-B", "late", "origin/main")
		r.commit("late")
		r.allow(push...)
		now := r.deps.now
		r.deps.now = func() time.Time { return now().Add(31 * time.Minute) }
		assert.Equal(t, parkedMain, r.ask(command))
	})
}

// A push that did not go out runs again on the same yes only when it is all the
// owner allowed: what stands beside it ran already.
func TestWatchmanGuard_PushBesideAnotherAction(t *testing.T) {
	const push = "git push origin HEAD:main"
	for command, again := range map[string]bool{
		"gh release create v1 && " + push:           false,
		push + "; gh release create v1":             false,
		"rm -rf /etc/elsewhere; " + push:            false,
		"gh pr comment 5 --body hi && " + push:      false,
		"make publish && " + push:                   false,
		push + " > /etc/push.log":                   false,
		push:                                        true,
		"git status && " + push:                     true,
		"go test ./... && " + push + " 2>&1 | tail": true,
	} {
		t.Run(command, func(t *testing.T) {
			r := newGuardRepo(t)
			r.commit("one")
			require.Contains(t, r.ask(command), "Parked for the owner")
			_, err := guardCLI(t, "allow", strconv.FormatInt(r.lastItem().ID, 10))
			require.NoError(t, err)
			require.Empty(t, r.ask(command), "the owner's pass")
			if again {
				assert.Empty(t, r.ask(command), "the push did not go out")
				return
			}
			assert.Contains(t, r.ask(command), "Parked for the owner", "a second run")
		})
	}
	for command, again := range map[string]bool{"git push origin v1": true, "touch a; git push origin v1": false} {
		t.Run(command, func(t *testing.T) { // git alone knows that v1 is a tag
			r := newGuardRepo(t)
			r.commit("one")
			r.git("tag", "v1")
			require.Contains(t, r.ask(command), "Parked for the owner")
			_, err := guardCLI(t, "allow", strconv.FormatInt(r.lastItem().ID, 10))
			require.NoError(t, err)
			require.Empty(t, r.ask(command), "the owner's pass")
			assert.Equal(t, again, r.ask(command) == "")
		})
	}
}

// The owner answers the question he saw: with another one there now neither yes
// nor no counts.
func TestWatchmanGuard_Seen(t *testing.T) {
	r := newGuardRepo(t)
	setAutoMerge(t, r.d, "off") // the owner's merges
	head := "1111111111111111111111111111111111111111"
	ghAnswers(t, &head)
	const moved = `{"ok":false,"settled":false,"moved":true,"told":false,"error":""}`
	shown := func(id string) string {
		out, err := guardCLI(t, "show", id, "--json")
		require.NoError(t, err, out)
		var got watchmanGuardShowJSON
		require.NoError(t, json.Unmarshal([]byte(out), &got))
		require.Len(t, got.Blocks, 1)
		require.NotEmpty(t, got.Blocks[0].Block.Key)
		return got.Blocks[0].Block.Key
	}
	merge := func() string {
		require.Contains(t, r.ask("gh pr merge 48 -R acme/x"), "Parked for the owner")
		id := strconv.FormatInt(r.lastItem().ID, 10)
		_, err := guardCLI(t, "retry", id)
		require.NoError(t, err)
		return id
	}
	for _, verb := range []string{"allow", "deny"} {
		t.Run(verb, func(t *testing.T) {
			id := merge()
			seen := shown(id)
			_, err := r.d.Exec(`UPDATE watchman_items SET merge_pr = json_set(merge_pr, '$.base', 'release/1') WHERE id = ?`, id)
			require.NoError(t, err)
			out, err := guardCLI(t, verb, id, "--seen", seen, "--json")
			require.NoError(t, err)
			assert.JSONEq(t, moved, out)
			it := r.lastItem()
			assert.Empty(t, it.PassBy)
			assert.NotEmpty(t, it.GuardText, "still open")
			require.NotNil(t, it.MergePR)
			assert.False(t, it.MergePR.Moved, "nothing is written")
			out, err = guardCLI(t, verb, id, "--seen", seen)
			require.NoError(t, err)
			assert.Contains(t, out, "The question changed since you saw it.")

			_, err = r.d.Exec(`UPDATE watchman_items SET merge_pr = json_set(merge_pr, '$.base', 'main') WHERE id = ?`, id)
			require.NoError(t, err)
			_, err = guardCLI(t, verb, id, "--seen", "", "--json")
			assert.ErrorContains(t, err, "--seen")
			out, err = guardCLI(t, verb, id, "--seen", shown(id), "--json")
			require.NoError(t, err, out)
			assert.Contains(t, out, `"ok": true`)
			assert.Contains(t, out, `"moved": false`)
			out, err = guardCLI(t, verb, id, "--seen", seen, "--json")
			require.NoError(t, err)
			assert.Contains(t, out, `"settled": true`, "somebody was first")
		})
	}
	t.Run("it changes while he confirms", func(t *testing.T) {
		id := merge()
		seen := shown(id)
		n, err := strconv.ParseInt(id, 10, 64)
		require.NoError(t, err)
		change := func(string) error {
			_, err := r.d.Exec(`UPDATE watchman_items SET merge_pr = json_set(merge_pr, '$.base', 'release/1') WHERE id = ?`, n)
			return err
		}
		allowed, _, err := watchmanact.AllowGuardStop(context.Background(), r.d, watchmanGuardGH, change, n, "", seen, time.Now)
		require.NoError(t, err)
		assert.True(t, allowed.Unseen)
		assert.Empty(t, r.lastItem().PassBy)
		assert.Empty(t, allowed.Command)
		_, err = r.d.Exec(`UPDATE watchman_items SET merge_pr = json_set(merge_pr, '$.base', 'main') WHERE id = ?`, n)
		require.NoError(t, err)
		denied, err := watchmanact.DenyGuardStop(context.Background(), r.d, change, n, "", seen, time.Now)
		require.NoError(t, err)
		assert.True(t, denied.Moved)
		assert.NotEmpty(t, r.lastItem().GuardText)
	})
}

// TestWATCHMAN01_ChatToolsUseTheTwinsLimits pins WATCHMAN-01: every text the
// goal chat puts into a session, or answers with, is judged by the twin's own
// limit list (watchman.AskParkedBy), answer_ask by the question too.
func TestWATCHMAN01_ChatToolsUseTheTwinsLimits(t *testing.T) {
	fx, goal := newWatchmanTurnFx(t)
	// The registry is production's, and a start under the goal asks the
	// session host whether the row below runs: an empty home has no host.
	t.Setenv("HOME", t.TempDir())
	reg := buildToolRegistry(&config.Config{ActiveWorkspace: "test-ws"}, fx.d)
	res, err := fx.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, target_id, folder_path, agent_session_id, created_at)
		VALUES (?, 'claude', 'search', ?, '/repo/acme-web', 'cs-limits', '2026-12-01T00:00:00Z')`, fx.wb, goal)
	require.NoError(t, err)
	session, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = fx.d.ArmWatchman(db.WatchmanArming{Scope: "session", RefID: session,
		ArmedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC), ArmedBy: "desktop"})
	require.NoError(t, err)
	newAsk := func(question string) int64 {
		payload, err := json.Marshal(map[string]any{"questions": []map[string]any{{"id": "q1", "question": question}}})
		require.NoError(t, err)
		res, err := fx.d.Exec(`INSERT INTO owner_asks (project_id, session_id, kind, title, summary, payload)
			VALUES (?, ?, 'question', 'Next step', 'pick', ?)`, fx.wb, session, string(payload))
		require.NoError(t, err)
		id, err := res.LastInsertId()
		require.NoError(t, err)
		return id
	}
	b := fx.goalTurnBinding(t, goal, "c1")

	// refused is the tool's propose-time verdict: nothing is run.
	refused := func(name string, args map[string]any) bool {
		args["reason"] = "asked"
		raw, err := json.Marshal(args)
		require.NoError(t, err)
		tool, ok := reg.Get(name)
		require.True(t, ok, name)
		err = tool.Validate(context.Background(), fx.d, raw)
		if err == nil && tool.Scope != nil {
			err = tool.Scope(context.Background(), fx.d, raw, b)
		}
		if err == nil {
			return false
		}
		require.ErrorContains(t, err, "hard limit: ", "%s: refused for another reason", name)
		return true
	}
	answer := func(text string) map[string]any {
		return map[string]any{"answers": []map[string]any{{"id": "q1", "other": text}}}
	}
	for _, text := range []string{
		"git push origin main", "force-push the branch", "cut the release", "tag v1.2.3",
		"upload to TestFlight", "post it to Slack",
		"run the unit tests", "push the branch to origin/feature/x", "merge main into feature/x",
	} {
		_, parks := watchman.AskParkedBy(text)
		for what, got := range map[string]bool{
			"start_project_session.prompt": refused("start_project_session", map[string]any{"target_id": goal, "prompt": text}),
			"message_session.text":         refused("message_session", map[string]any{"session_id": session, "text": text}),
			"watchman_agent_line.text":     refused("watchman_agent_line", map[string]any{"session_id": session, "text": text}),
			"answer_ask.answer":            refused("answer_ask", map[string]any{"ask_id": newAsk("Which one?"), "answer": answer(text)}),
			"answer_ask question":          refused("answer_ask", map[string]any{"ask_id": newAsk(text), "answer": answer("yes")}),
		} {
			assert.Equal(t, parks, got, "%q: %s", text, what)
		}
	}
}

// goalTurnBinding is the binding the goal chat's MCP child of the owner's
// running Mac turn gets, resolved as a tool call resolves it.
func (fx *orchestratorFx) goalTurnBinding(t *testing.T, goal int64, turn string) tools.Binding {
	t.Helper()
	fx.turnWith(t, turn, "user", db.OrchestratorTurnAccess{Origin: orchestrator.OriginMac})
	unlock := fx.holdLock(t, fx.conv)
	t.Cleanup(unlock)
	t.Setenv(orchestrator.TurnEnv, turn)
	b := fx.watchmanBinding(t, goal, turn)
	b.WorkbenchID, b.GoalTargetID = fx.wb, goal
	return b
}
