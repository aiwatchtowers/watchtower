package watchmanact

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

// localGit runs git for ReadGuardPush and fails the test on a command that
// asks the network.
func localGit(t *testing.T) RunFunc {
	return func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		assert.Equal(t, "git", name)
		for _, a := range args {
			assert.NotContains(t, []string{"fetch", "ls-remote", "push", "pull"}, a)
		}
		return GitRead(ctx, dir, name, args...)
	}
}

func bashAsk(command, dir string) watchman.PermissionAsk {
	return watchman.PermissionAsk{Tool: "Bash", Summary: command, Lenient: true, Cwd: dir, WorkbenchFolder: dir, Worktrees: []string{dir},
		Branch: &watchman.BranchInfo{Current: "feature/x"}}
}

func TestReadGuardPush(t *testing.T) {
	r := newHookRepo(t)
	git := func(args ...string) string { return gitT(t, r.work, args...) }
	git("checkout", "-q", "-b", "feature/x")
	git("commit", "-q", "--allow-empty", "-m", "work")
	git("tag", "v1.0", "main")
	git("tag", "-a", "v2.0", "-m", "two")
	git("push", "-q", "origin", "feature/x")
	git("remote", "add", "fork", r.remote)
	git("remote", "add", "two", r.remote)
	git("remote", "set-url", "--add", "--push", "two", r.remote)
	git("remote", "set-url", "--add", "--push", "two", r.remote+"x")
	main, head, v2 := git("rev-parse", "main"), git("rev-parse", "HEAD"), git("rev-parse", "v2.0")
	gitDir, err := absGitDir(context.Background(), r.work)
	require.NoError(t, err)

	branch := func(name, commit string) GuardRef { return GuardRef{Ref: "refs/heads/" + name, Commit: commit} }
	tag := func(name, commit string) GuardRef { return GuardRef{Ref: "refs/tags/" + name, Commit: commit} }
	forced := func(r GuardRef) GuardRef { r.Forced = true; return r }
	for command, want := range map[string][]GuardRef{
		"git push origin main":                              {branch("main", main)},
		"git push -u origin main":                           {branch("main", main)},
		"git push origin HEAD:main":                         {branch("main", head)},
		"git push origin " + head + ":refs/heads/main":      {branch("main", head)},
		"git push origin HEAD~1:main":                       {branch("main", main)},
		"git push --force origin feature/x":                 {forced(branch("feature/x", head))},
		"git push -f origin HEAD":                           {forced(branch("feature/x", head))},
		"git push origin +feature/x":                        {forced(branch("feature/x", head))},
		"git push --force-with-lease origin main feature/x": {forced(branch("feature/x", head)), forced(branch("main", main))},
		"git push -fu origin main":                          {forced(branch("main", main))},
		"git push origin main +feature/x":                   {forced(branch("feature/x", head)), branch("main", main)},
		"git push origin v1.0":                              {tag("v1.0", main)},
		"git push origin tag v2.0":                          {tag("v2.0", v2)},
		"git push origin v2.0":                              {tag("v2.0", v2)},
		"git push origin :refs/tags/v1.0":                   {tag("v1.0", db.NoCommit)},
		"git push origin --delete v1.0":                     {tag("v1.0", db.NoCommit)},
		"git push origin :main":                             {branch("main", db.NoCommit)},
		"git push --tags origin":                            {tag("v1.0", main), tag("v2.0", v2)},
		"git push origin main --follow-tags":                {branch("main", main)},
		"git push --all origin":                             {branch("feature/x", head), branch("main", main)},
		"git status && git push origin main 2>&1":           {branch("main", main)},
		"git push origin main && git commit -m x":           {branch("main", main)},
		"cd " + r.root + " && git -C work push origin main": {branch("main", main)},
		"GIT_SSH_COMMAND='ssh -v' git push origin main":     {branch("main", main)},
	} {
		got, err := ReadGuardPush(context.Background(), localGit(t), r.work, bashAsk(command, r.work))
		if assert.NoError(t, err, command) && assert.NotNil(t, got, command) {
			assert.Equal(t, GuardPush{Remote: "origin", URLs: []string{PushAddress(r.remote)}, GitDir: gitDir, Refs: want}, *got, command)
		}
	}
	got, err := ReadGuardPush(context.Background(), localGit(t), r.work, bashAsk("git push two main", r.work))
	require.NoError(t, err)
	addresses := []string{PushAddress(r.remote), PushAddress(r.remote + "x")}
	slices.Sort(addresses)
	assert.Equal(t, addresses, got.URLs, "each address")
	for _, command := range []string{"git tag v3.0", "git send-pack " + r.remote + " main", "gh release create v1.0", "git reset --hard origin/main"} {
		got, err := ReadGuardPush(context.Background(), localGit(t), r.work, bashAsk(command, r.work))
		assert.NoError(t, err, command)
		assert.Nil(t, got, "no push: %s", command)
	}
	for _, command := range []string{
		"git push --force", "git push -f origin", "git push --tags", "git push --mirror origin", "git push origin --prune main",
		"git push " + r.remote + " main", "git push nowhere main",
		"git push origin v9.9", "git push origin main:v1.0", "git push origin v1.0:main", "git push origin --delete v9.9",
		"git push --receive-pack=x origin main", "git push origin +refs/heads/*:refs/heads/*", `git push origin main "a$B"`,
		"git --git-dir=.git push origin main", "git push --dry-run origin main", "git push -qn origin main", "export GIT_DIR=/x; git push origin main", "git push origin main refs/heads/main",
	} {
		got, err := ReadGuardPush(context.Background(), localGit(t), r.work, bashAsk(command, r.work))
		assert.Error(t, err, command)
		assert.NotErrorIs(t, err, ErrPushNotAlone, command)
		assert.Nil(t, got, command)
	}
	for _, command := range []string{"git commit -m x && git push origin main", "git tag v3.0 && git push origin v3.0",
		"git push origin main && git push origin v1.0", "gh pr checkout 5 && git push origin main"} {
		_, err := ReadGuardPush(context.Background(), localGit(t), r.work, bashAsk(command, r.work))
		assert.ErrorIs(t, err, ErrPushNotAlone, command)
	}
	_, err = ReadGuardPush(context.Background(), localGit(t), t.TempDir(), bashAsk("git push origin main", ""))
	assert.Error(t, err, "no repository")

	// Another worktree of the repository has its own git dir.
	other := filepath.Join(r.root, "other")
	git("worktree", "add", "-q", other, "main")
	got, err = ReadGuardPush(context.Background(), localGit(t), other, bashAsk("git push origin main", other))
	require.NoError(t, err)
	assert.NotEqual(t, gitDir, got.GitDir)
}

// What ReadGuardPush reads is what git tells its pre-push hook.
func TestReadGuardPush_AsGitTellsTheHook(t *testing.T) {
	r := newHookRepo(t)
	git := func(args ...string) string { return gitT(t, r.work, args...) }
	told := filepath.Join(r.root, "told")
	writeHook(t, filepath.Join(r.work, ".git", "hooks"), "pre-push", `{ echo "$1"; echo "$2"; cat; } > '`+told+"'\nexit 1\n")
	git("tag", "-a", "v1.0", "-m", "one")
	git("push", "-q", "--no-verify", "origin", "v1.0", "main:old")
	git("checkout", "-q", "-b", "feature/x")
	git("commit", "-q", "--allow-empty", "-m", "work")
	git("tag", "-a", "v2.0", "-m", "two")
	for _, args := range [][]string{
		{"push", "origin", "HEAD:main"}, {"push", "origin", "v2.0"}, {"push", "--tags", "origin"}, {"push", "origin", ":v1.0"},
		{"push", "--force", "origin", "feature/x:old"}, {"push", "--all", "origin"}, {"push", "--follow-tags", "origin", "feature/x:main"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = r.work
		require.Error(t, cmd.Run(), "%v: the hook refuses", args)
		command := "git"
		for _, a := range args {
			command += " " + a
		}
		got, err := ReadGuardPush(context.Background(), localGit(t), r.work, bashAsk(command, r.work))
		require.NoError(t, err, command)
		require.NotNil(t, got, command)
		lines := splitLines(t, told)
		assert.Equal(t, got.Remote, lines[0], command)
		assert.Equal(t, got.URLs, []string{PushAddress(lines[1])}, command)
		refs, _, err := ParsePushRefs(joinLines(lines[2:]))
		require.NoError(t, err)
		require.NotEmpty(t, refs, command)
		for _, ref := range refs {
			ref.Forced = args[1] == "--force"
			assert.Contains(t, got.Refs, ref, command)
		}
	}
}

func TestParsePushRefs(t *testing.T) {
	refs, _, err := ParsePushRefs("HEAD aa refs/heads/main bb\n(delete) " + db.NoCommit + " refs/tags/v1 cc\n")
	require.NoError(t, err)
	assert.Equal(t, []GuardRef{{Ref: "refs/heads/main", Commit: "aa"}, {Ref: "refs/tags/v1", Commit: db.NoCommit}}, refs)
	long := db.NoCommit + "000000000000000000000000"
	refs, _, err = ParsePushRefs("(delete) " + long + " refs/tags/v1 cc\n")
	require.NoError(t, err)
	assert.Equal(t, db.NoCommit, refs[0].Commit, "a SHA-256 repository")
	for _, bad := range []string{":/fix the bug aa refs/heads/main bb", "aa refs/heads/main bb", "HEAD aa refs/heads/main bb\nx"} {
		_, _, err := ParsePushRefs(bad)
		assert.Error(t, err, bad)
	}
}

func splitLines(t *testing.T, file string) []string {
	t.Helper()
	raw, err := os.ReadFile(file)
	require.NoError(t, err)
	return strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
}

func joinLines(lines []string) string { return strings.Join(lines, "\n") + "\n" }
