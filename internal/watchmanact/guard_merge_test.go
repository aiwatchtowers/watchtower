package watchmanact

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

const (
	headOne = "1111111111111111111111111111111111111111"
	headTwo = "2222222222222222222222222222222222222222"
)

// onePR is GitHub with one pull request of acme/x.
type onePR struct {
	head, state, title, base string
	methods                  string // the allowed ones, by their first letters
	err                      error
	calls                    []string
}

func (g *onePR) run(_ context.Context, _, name string, args ...string) ([]byte, error) {
	line := name + " " + strings.Join(args, " ")
	g.calls = append(g.calls, line)
	switch {
	case g.err != nil:
		return nil, g.err
	case strings.HasPrefix(line, "gh pr view 48 -R acme/x "):
		return json.Marshal(map[string]any{"number": 48, "state": g.state, "title": g.title, "headRefOid": g.head, "baseRefName": g.base})
	case strings.HasPrefix(line, "gh repo view acme/x "):
		return json.Marshal(map[string]any{"defaultBranchRef": map[string]string{"name": "main"}, "mergeCommitAllowed": strings.Contains(g.methods, "m"),
			"squashMergeAllowed": strings.Contains(g.methods, "s"), "rebaseMergeAllowed": strings.Contains(g.methods, "r")})
	}
	return nil, fmt.Errorf("unexpected command: %s", line)
}

// allowStop is the owner's press, confirmed.
func allowStop(ctx context.Context, d *db.DB, run RunFunc, id int64, now time.Time) (AllowResult, error) {
	res, _, err := AllowGuardStop(ctx, d, run, func(string) error { return nil }, id, "", "", func() time.Time { return now })
	return res, err
}

func newOnePR() *onePR {
	return &onePR{head: headOne, state: "OPEN", title: "Add the export", methods: "msr", base: "main"}
}

func TestMergeTarget(t *testing.T) {
	const origin = "acme/x"
	for command, want := range map[string]db.GuardPR{
		"gh pr merge 48": {Repo: origin, Number: 48},
		"gh pr merge '#48' --squash --delete-branch":                        {Repo: origin, Number: 48, Method: "squash"},
		"gh pr merge -sd 48":                                                {Repo: origin, Number: 48, Method: "squash"},
		"gh pr merge 48 -r -R other/y":                                      {Repo: "other/y", Number: 48, Method: "rebase"},
		"gh pr merge 48 -Rother/y -m":                                       {Repo: "other/y", Number: 48, Method: "merge"},
		"gh pr -R github.com/other/y merge 48":                              {Repo: "other/y", Number: 48},
		"gh pr merge 48 --repo=https://github.com/other/y":                  {Repo: "other/y", Number: 48},
		"GH_REPO=other/y gh pr merge 48":                                    {Repo: "other/y", Number: 48},
		"export GH_REPO=other/y && gh pr merge 48":                          {Repo: "other/y", Number: 48},
		"GH_REPO=other/y gh pr merge 48 -R third/z":                         {Repo: "third/z", Number: 48},
		"gh pr merge https://github.com/other/y/pull/48 -R third/z":         {Repo: "other/y", Number: 48},
		"gh pr merge https://github.com/other/y/pull/48/files":              {Repo: "other/y", Number: 48},
		"gh pr merge 48 -t 'Merge 49' -b '50' --admin":                      {Repo: origin, Number: 48},
		"gh pr merge 48 --match-head-commit " + headTwo:                     {Repo: origin, Number: 48},
		"gh api -X PUT repos/other/y/pulls/48/merge":                        {Repo: "other/y", Number: 48},
		"gh api -X PUT repos/other/y/pulls/48/merge -f merge_method=squash": {Repo: "other/y", Number: 48, Method: "squash"},
		"gh api -X PUT 'repos/{owner}/{repo}/pulls/48/merge'":               {Repo: origin, Number: 48},
		"curl -X PUT https://api.github.com/repos/other/y/pulls/48/merge":   {Repo: "other/y", Number: 48},
		"gh pr merge 48 && git pull":                                        {Repo: origin, Number: 48},
	} {
		got, ok := MergeTarget(bashAsk(command, "/wt"), origin)
		assert.True(t, ok, command)
		assert.Equal(t, want, got, command)
	}
	for _, command := range []string{
		"gh pr merge", "gh pr merge --squash", "gh pr merge feature/x", "gh pr merge 48 49", "gh pr merge 48 --squash --rebase", "gh pr merge 48 --disable-auto",
		"gh pr merge 48 --unknown 5", "gh pr merge 48 -R git.example.com/acme/x", "GH_HOST=git.example.com gh pr merge 48",
		"gh pr merge https://git.example.com/other/y/pull/48", "gh api --hostname git.example.com -X PUT repos/other/y/pulls/48/merge",
		"curl -X PUT https://git.example.com/api/v3/repos/other/y/pulls/48/merge", "hub merge https://github.com/other/y/pull/48",
		"gh api graphql -f query='mutation { mergePullRequest(input: {pullRequestId: \"PR_1\"}) { clientMutationId } }'",
		"gh pr merge 48 -R $R", "gh pr merge 0", "git push origin main", "gh pr view 48",
	} {
		_, ok := MergeTarget(bashAsk(command, "/wt"), origin)
		assert.False(t, ok, command)
	}
	_, ok := MergeTarget(bashAsk("gh pr merge 48", "/wt"), "")
	assert.False(t, ok, "no repository known")

	tool := func(name, input string) watchman.PermissionAsk {
		return watchman.PermissionAsk{Tool: name, Summary: input, Input: json.RawMessage(input)}
	}
	got, ok := MergeTarget(tool("mcp__github__merge_pull_request", `{"owner":"other","repo":"y","pullNumber":48,"merge_method":"squash"}`), origin)
	assert.True(t, ok)
	assert.Equal(t, db.GuardPR{Repo: "other/y", Number: 48, Method: "squash"}, got)
	for name, input := range map[string]string{
		"mcp__github__merge_pull_request":   `{"repo":"y","pullNumber":48}`,
		"mcp__gitlab__accept_merge_request": `{"owner":"other","repo":"y","merge_request_iid":48}`,
		"mcp__github__update_pull_request":  `{"owner":"other","repo":"y","pullNumber":48}`,
	} {
		_, ok := MergeTarget(tool(name, input), origin)
		assert.False(t, ok, name)
	}
}

func TestOriginRepo(t *testing.T) {
	r := newHookRepo(t)
	read := func() string {
		repo, err := OriginRepo(context.Background(), localGit(t), r.work)
		require.NoError(t, err)
		return repo
	}
	assert.Empty(t, read(), "a folder is no GitHub repository")
	for address, want := range map[string]string{
		"git@github.com:acme/x.git": "acme/x", "ssh://git@github.com/acme/x": "acme/x", "https://user@github.com/acme/x.git": "acme/x", // leak-check:allow: test git remote URL, not an email
		"https://git.example.com/acme/x": "", "git@work:acme/x.git": "",
	} {
		gitT(t, r.work, "remote", "set-url", "origin", address)
		assert.Equal(t, want, read(), address)
	}
	gitT(t, r.work, "remote", "set-url", "origin", "git@github.com:me/x.git") // leak-check:allow: test git remote URL, not an email
	gitT(t, r.work, "remote", "add", "upstream", "git@github.com:acme/x.git") // leak-check:allow: test git remote URL, not an email
	assert.Equal(t, "acme/x", read(), "gh takes upstream first")
	gitT(t, r.work, "config", "remote.origin.gh-resolved", "base")
	assert.Equal(t, "me/x", read(), "gh repo set-default")
	for _, dir := range []string{t.TempDir(), "/nowhere/at/all"} {
		repo, err := OriginRepo(context.Background(), localGit(t), dir)
		require.NoError(t, err)
		assert.Empty(t, repo)
	}
	late, cancel := context.WithTimeout(context.Background(), -time.Second)
	defer cancel()
	_, err := OriginRepo(late, localGit(t), r.work)
	assert.Error(t, err, "no answer is not the answer that there is none")
}

func TestStoppedMerge_GitDidNotAnswer(t *testing.T) {
	late, cancel := context.WithTimeout(context.Background(), -time.Second)
	defer cancel()
	slow := func(ctx context.Context, _, _ string, _ ...string) ([]byte, error) { return nil, ctx.Err() }
	_, err := StoppedMerge(late, slow, "/wt", bashAsk("gh pr merge 48", "/wt"))
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	for _, command := range []string{"git push origin main", "gh pr merge 48 -R acme/x"} {
		_, err := StoppedMerge(late, slow, "/wt", bashAsk(command, "/wt"))
		assert.NoError(t, err, "%s does not need git", command)
	}
}

// With GH_HOST in the environment gh reads a bare owner/name on that host: the
// pull request is read there, and the pinned command names it.
func TestStoppedMerge_Host(t *testing.T) {
	r := newHookRepo(t)
	gitT(t, r.work, "remote", "set-url", "origin", "git@github.com:acme/x.git") // leak-check:allow: test git remote URL, not an email
	tool := watchman.PermissionAsk{Tool: "mcp__github__merge_pull_request", Input: json.RawMessage(`{"owner":"acme","repo":"x","pullNumber":48}`)}
	for _, c := range []struct {
		env  string
		ask  watchman.PermissionAsk
		host string
	}{
		{"", bashAsk("gh pr merge 48 -R acme/x", r.work), ""},
		{"github.com", bashAsk("gh pr merge 48 -R acme/x", r.work), ""},
		{"git.example.com", bashAsk("gh pr merge 48 -R acme/other", r.work), "git.example.com"},
		{"git.example.com", bashAsk("gh api -X PUT repos/acme/other/pulls/48/merge", r.work), "git.example.com"},
		{"git.example.com", bashAsk("gh pr merge 48 -R github.com/acme/other", r.work), "github.com"},
		{"git.example.com", bashAsk("GH_HOST=github.com gh pr merge 48 -R acme/other", r.work), "github.com"},
		{"git.example.com", bashAsk("gh pr merge 48", r.work), "github.com"}, // the folder's remote is there
		{"git.example.com", tool, "github.com"},
	} {
		t.Setenv("GH_HOST", c.env)
		pr, err := StoppedMerge(context.Background(), localGit(t), r.work, c.ask)
		require.NoError(t, err)
		require.NotNil(t, pr, c.ask.Summary)
		assert.Equal(t, c.host, pr.Host, "%s with %q", c.ask.Summary, c.env)
	}
	t.Setenv("GH_HOST", "git.example.com; ls")
	pr, err := StoppedMerge(context.Background(), localGit(t), r.work, bashAsk("gh pr merge 48 -R acme/other", r.work))
	require.NoError(t, err)
	assert.Nil(t, pr, "no host")

	pr = &db.GuardPR{Repo: "acme/x", Number: 48, Host: "git.example.com", Method: "merge", Head: headOne}
	assert.Equal(t, "gh pr merge 48 -R git.example.com/acme/x --merge --match-head-commit "+headOne, PinnedMerge(*pr))
	var calls []string
	_, _ = ReadGuardPR(context.Background(), func(_ context.Context, _, name string, args ...string) ([]byte, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		if args[0] == "pr" {
			return json.Marshal(map[string]any{"number": 48, "state": "OPEN", "headRefOid": headOne, "baseRefName": "main"})
		}
		return []byte(`{}`), nil
	}, *pr)
	require.Len(t, calls, 2)
	assert.Contains(t, calls[0], "gh pr view 48 -R git.example.com/acme/x ")
	assert.Contains(t, calls[1], "gh repo view git.example.com/acme/x ")
	assert.Equal(t, watchman.ClassOwner, watchman.Classify(bashAsk(PinnedMerge(*pr), "/wt"), nil).Class)
}

func (e *twinEnv) parkMerge(command string, pr *db.GuardPR) int64 {
	e.t.Helper()
	e.must(e.db.ParkWatchmanGuard(db.WatchmanItem{WorkbenchID: e.wb, SessionID: e.session, TargetID: e.target, Question: "main_ref — Bash: " + command,
		ParkReason: "main_ref", GuardKey: "call:" + command, GuardText: command, MergePR: pr}, time.Now()))
	var id int64
	e.must(e.db.QueryRow(`SELECT MAX(id) FROM watchman_items`).Scan(&id))
	return id
}

func (e *twinEnv) mergePR(id int64) db.GuardPR {
	e.t.Helper()
	it, err := e.db.WatchmanItemByID(context.Background(), id)
	e.must(err)
	require.NotNil(e.t, it.MergePR)
	return *it.MergePR
}

// TestWATCHMAN01_AllowedMergeIsPinnedToItsHead pins WATCHMAN-01: the owner's
// yes to a merge is for the pull request as it was when he was asked.
func TestWATCHMAN01_AllowedMergeIsPinnedToItsHead(t *testing.T) {
	ctx, now := context.Background(), time.Now().Truncate(time.Second)
	passes := func(e *twinEnv) (n int) {
		e.must(e.db.QueryRow(`SELECT COUNT(*) FROM watchman_items WHERE pass_by != ''`).Scan(&n))
		return n
	}
	t.Run("only the pinned command", func(t *testing.T) {
		e, gh := newTwinEnv(t), newOnePR()
		id := e.parkMerge("gh pr merge 48 --squash && git pull", &db.GuardPR{Repo: "acme/x", Number: 48, Method: "squash", Head: headOne, Base: "main"})
		res, err := allowStop(ctx, e.db, gh.run, id, now)
		require.NoError(t, err)
		pinned := "gh pr merge 48 -R acme/x --squash --match-head-commit " + headOne
		assert.Equal(t, AllowResult{Command: pinned}, res)
		take := func(key string) bool {
			state, err := e.db.TakeGuardPass(e.session, []string{key}, db.GuardByOwner, now)
			require.NoError(t, err)
			return state.Passed
		}
		assert.False(t, take("call:gh pr merge 48 --squash && git pull"), "never as it stood")
		assert.False(t, take(MergePassKey(strings.Replace(pinned, headOne, headTwo, 1))))
		assert.False(t, take(MergePassKey(pinned+" --admin")))
		assert.True(t, take(MergePassKey(pinned)))
		assert.False(t, take(MergePassKey(pinned)))
		v := watchman.Classify(bashAsk(pinned, "/wt"), nil)
		assert.Equal(t, watchman.ClassOwner, v.Class, "the guard looks up the owner's pass for it")
	})
	t.Run("a moved head asks again", func(t *testing.T) {
		e, gh := newTwinEnv(t), newOnePR()
		id := e.parkMerge("gh pr merge 48", &db.GuardPR{Repo: "acme/x", Number: 48, Method: "merge", Head: headOne, Base: "main"})
		gh.head, gh.title = headTwo, "Add the export, again"
		res, err := allowStop(ctx, e.db, gh.run, id, now)
		require.NoError(t, err)
		assert.Equal(t, AllowResult{Moved: true}, res)
		assert.Zero(t, passes(e))
		pr := e.mergePR(id)
		assert.True(t, pr.Moved)
		assert.Equal(t, headTwo, pr.Head)
		assert.Equal(t, "Add the export, again", pr.Title)
		res, err = allowStop(ctx, e.db, gh.run, id, now)
		require.NoError(t, err)
		assert.Equal(t, "gh pr merge 48 -R acme/x --merge --match-head-commit "+headTwo, res.Command)
	})
	t.Run("another base asks again", func(t *testing.T) {
		for _, stored := range []string{"feature/y", ""} { // "": stored before bases were read
			e, gh := newTwinEnv(t), newOnePR()
			id := e.parkMerge("gh pr merge 48", &db.GuardPR{Repo: "acme/x", Number: 48, Method: "merge", Head: headOne, Base: stored})
			res, err := allowStop(ctx, e.db, gh.run, id, now)
			require.NoError(t, err)
			assert.Equal(t, AllowResult{Moved: true}, res)
			assert.Zero(t, passes(e))
			pr := e.mergePR(id)
			assert.Equal(t, "main", pr.Base)
			assert.Equal(t, "main", pr.Default)
			assert.True(t, pr.BaseMoved)
			res, err = allowStop(ctx, e.db, gh.run, id, now)
			require.NoError(t, err)
			assert.NotEmpty(t, res.Command)
		}
		// What changed stays named until he answers: first the base, then the head.
		e, gh := newTwinEnv(t), newOnePR()
		id := e.parkMerge("gh pr merge 48", &db.GuardPR{Repo: "acme/x", Number: 48, Method: "merge", Head: headOne, Base: "feature/y"})
		_, err := allowStop(ctx, e.db, gh.run, id, now)
		require.NoError(t, err)
		assert.False(t, e.mergePR(id).HeadMoved)
		gh.head = headTwo
		res, err := allowStop(ctx, e.db, gh.run, id, now)
		require.NoError(t, err)
		assert.True(t, res.Moved)
		assert.True(t, e.mergePR(id).BaseMoved)
		assert.True(t, e.mergePR(id).HeadMoved)
		gh.base = "release/1"
		_, err = allowStop(ctx, e.db, gh.run, id, now)
		require.NoError(t, err)
		assert.True(t, e.mergePR(id).HeadMoved)
		assert.Equal(t, "release/1", e.mergePR(id).Base)

		e, gh = newTwinEnv(t), newOnePR()
		gh.base = ""
		_, err = allowStop(ctx, e.db, gh.run, e.parkMerge("gh pr merge 48", &db.GuardPR{Repo: "acme/x", Number: 48, Method: "merge", Head: headOne, Base: "main"}), now)
		assert.ErrorContains(t, err, "Could not read pull request #48")
	})
	t.Run("two presses at once", func(t *testing.T) {
		e, gh := newTwinEnv(t), newOnePR()
		id := e.parkMerge("gh pr merge 48", &db.GuardPR{Repo: "acme/x", Number: 48, Method: "merge", Head: headOne, Base: "main"})
		inner := false
		res, err := allowStop(ctx, e.db, func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
			if !inner {
				inner = true
				first, err := allowStop(ctx, e.db, gh.run, id, now)
				require.NoError(t, err)
				require.NotEmpty(t, first.Command)
			}
			return gh.run(ctx, dir, name, args...)
		}, id, now.Add(2*time.Second))
		require.NoError(t, err)
		assert.Equal(t, AllowResult{Settled: true}, res)
		assert.Equal(t, 1, passes(e))
	})
	t.Run("no pass without a head", func(t *testing.T) {
		e, gh := newTwinEnv(t), newOnePR()
		for command, pr := range map[string]*db.GuardPR{"gh pr merge": nil, "gh pr merge 48": {Repo: "acme/x", Number: 48},
			"gh pr merge 48 -d": {Repo: "acme/x", Number: 48, Error: "HTTP 500", Tries: 1}} {
			_, err := allowStop(ctx, e.db, gh.run, e.parkMerge(command, pr), now)
			assert.Error(t, err, command)
		}
		id := e.parkMerge("gh pr merge 48 -m", &db.GuardPR{Repo: "acme/x", Number: 48, Method: "merge", Head: headOne, Base: "main"})
		for name, change := range map[string]func(){
			"GitHub is down": func() { gh.err = errors.New("exit status 1") },
			"merged already": func() { *gh = *newOnePR(); gh.state = "MERGED" },
			"closed":         func() { *gh = *newOnePR(); gh.state = "CLOSED" },
			"no commit":      func() { *gh = *newOnePR(); gh.head = "x; rm -rf /" },
		} {
			change()
			_, err := allowStop(ctx, e.db, gh.run, id, now)
			assert.ErrorContains(t, err, "Could not read pull request #48", name)
		}
		assert.Zero(t, passes(e))
	})
	t.Run("a tool's merge gets the pinned command", func(t *testing.T) {
		e, gh := newTwinEnv(t), newOnePR()
		id := e.parkMerge(`{"tool":"mcp__github__merge_pull_request","cwd":"","word":"","call":"{\"owner\":\"acme\",\"repo\":\"x\",\"pullNumber\":48}"}`,
			&db.GuardPR{Repo: "acme/x", Number: 48, Method: "merge", Head: headOne, Base: "main"})
		res, err := allowStop(ctx, e.db, gh.run, id, now)
		require.NoError(t, err)
		assert.Equal(t, "gh pr merge 48 -R acme/x --merge --match-head-commit "+headOne, res.Command)
		it, err := e.db.WatchmanItemByID(ctx, id)
		require.NoError(t, err)
		assert.Equal(t, MergePassKey(res.Command), it.GuardKey)
	})
	t.Run("the method", func(t *testing.T) {
		for methods, want := range map[string]string{"msr": "merge", "s": "squash", "r": "rebase", "sr": "squash"} {
			gh := newOnePR()
			gh.methods = methods
			pr, err := ReadGuardPR(ctx, gh.run, db.GuardPR{Repo: "acme/x", Number: 48})
			require.NoError(t, err)
			assert.Equal(t, want, pr.Method, methods)
			assert.Equal(t, headOne, pr.Head)
			assert.Equal(t, "Add the export", pr.Title)
		}
		gh := newOnePR()
		gh.methods = "r"
		pr, err := ReadGuardPR(ctx, gh.run, db.GuardPR{Repo: "acme/x", Number: 48, Method: "squash"})
		require.NoError(t, err)
		assert.Equal(t, "squash", pr.Method, "the command's own method stays")
	})
	t.Run("beside another action or another merge", func(t *testing.T) {
		for _, command := range []string{"gh pr merge 48 && git push origin main", "gh pr merge 48 && gh pr merge 49"} {
			v := watchman.Classify(bashAsk(command, "/wt"), nil)
			assert.Equal(t, watchman.ClassRewrite, v.Class, command)
			assert.Equal(t, watchman.WhyMergeBeside, v.Why, command)
			_, ok := MergeTarget(bashAsk(command, "/wt"), "acme/x")
			assert.False(t, ok, command)
		}
	})
}

func TestAllowGuardStop_AnotherAction(t *testing.T) {
	e, gh := newTwinEnv(t), newOnePR()
	now := time.Now()
	id := e.parkMerge("git push origin main", nil)
	res, err := allowStop(context.Background(), e.db, gh.run, id, now)
	require.NoError(t, err)
	assert.Equal(t, AllowResult{}, res)
	assert.Empty(t, gh.calls)
	state, err := e.db.TakeGuardPass(e.session, []string{"call:git push origin main"}, db.GuardByOwner, now)
	require.NoError(t, err)
	assert.True(t, state.Passed)
	res, err = allowStop(context.Background(), e.db, gh.run, id, now)
	require.NoError(t, err)
	assert.True(t, res.Settled)
	// The note about failed checks has no key and no Allow.
	e.must(e.db.ParkWatchmanGuard(db.WatchmanItem{WorkbenchID: e.wb, SessionID: e.session, Question: "Watchman cannot check commands: x"}, now))
	_, err = allowStop(context.Background(), e.db, gh.run, id+1, now)
	assert.Error(t, err)
}

func TestGuardMerge_DaemonReads(t *testing.T) {
	ctx := context.Background()
	e, gh := newTwinEnv(t), newOnePR()
	now := time.Now().Truncate(time.Second)
	e.twin.d.Clock = func() time.Time { return now }
	e.twin.d.Run = gh.run
	pass := func() {
		e.twin.ReadGuardPRs(ctx)
		e.twin.Wait()
	}
	views := func() int {
		return len(slices.DeleteFunc(slices.Clone(gh.calls), func(c string) bool { return !strings.HasPrefix(c, "gh pr view") }))
	}
	id := e.parkMerge("gh pr merge 48", &db.GuardPR{Repo: "acme/x", Number: 48})
	gh.err = errors.New("HTTP 502")
	start := now
	for i, at := range []time.Duration{0, time.Minute, 6 * time.Minute, 21 * time.Minute} {
		if at > 0 {
			now = start.Add(at - time.Second)
			pass()
			assert.Equal(t, i, views(), "not yet at %s", at)
		}
		now = start.Add(at)
		pass()
		assert.Equal(t, i+1, views(), "at %s", at)
		pr := e.mergePR(id)
		assert.Equal(t, i+1, pr.Tries)
		assert.Equal(t, "HTTP 502", pr.Error)
		assert.Empty(t, pr.Head)
		_, err := allowStop(ctx, e.db, newOnePR().run, id, now)
		assert.Error(t, err, "no Allow without a head")
	}
	now = start.Add(24 * time.Hour)
	pass()
	assert.Equal(t, 4, views(), "no more by itself")

	require.Error(t, RetryGuardPR(ctx, e.db, gh.run, id, now))
	assert.Equal(t, 5, views(), "Try again reads at once")
	now = now.Add(time.Minute)
	gh.err = nil
	pass() // and starts the daemon's own tries again
	pr := e.mergePR(id)
	assert.Equal(t, headOne, pr.Head)
	assert.Equal(t, "merge", pr.Method)
	assert.Equal(t, "Add the export", pr.Title)
	assert.Empty(t, pr.Error)
	assert.NotNil(t, pr.ReadAt)
	calls := len(gh.calls)
	pass()
	assert.Len(t, gh.calls, calls, "read once")

	second := e.parkMerge("gh pr merge 48 -d", &db.GuardPR{Repo: "acme/x", Number: 48})
	require.NoError(t, RetryGuardPR(ctx, e.db, gh.run, second, now))
	assert.Equal(t, headOne, e.mergePR(second).Head)
	assert.Error(t, RetryGuardPR(ctx, e.db, gh.run, e.parkMerge("gh pr merge", nil), now))

	// A settled stop is left as it is.
	settled := e.parkMerge("gh pr merge 48 -s", &db.GuardPR{Repo: "acme/x", Number: 48})
	_, err := e.db.Exec(`UPDATE watchman_items SET owner_done_at = ?, guard_text = '' WHERE id = ?`, now.UTC().Format(time.RFC3339), settled)
	require.NoError(t, err)
	calls = len(gh.calls)
	require.NoError(t, RetryGuardPR(ctx, e.db, gh.run, settled, now))
	assert.Len(t, gh.calls, calls)
	assert.Empty(t, e.mergePR(settled).Head)
}

// TestWATCHMAN01_MergePassHoldsForItsBase pins WATCHMAN-01: gh cannot pin the
// branch a merge goes into, so a pass whose pull request goes elsewhere now is
// taken back within a minute and the owner is asked again.
func TestWATCHMAN01_MergePassHoldsForItsBase(t *testing.T) {
	ctx := context.Background()
	type env struct {
		*twinEnv
		gh  *onePR
		id  int64
		now time.Time
	}
	setup := func(t *testing.T) *env {
		e := &env{twinEnv: newTwinEnv(t), gh: newOnePR(), now: time.Now().Truncate(time.Second)}
		e.gh.base = "feature/y"
		e.twin.d.Clock = func() time.Time { return e.now }
		e.twin.d.Run = e.gh.run
		e.id = e.parkMerge("gh pr merge 48", &db.GuardPR{Repo: "acme/x", Number: 48, Method: "merge", Head: headOne, Base: "feature/y"})
		res, err := allowStop(ctx, e.db, e.gh.run, e.id, e.now)
		require.NoError(t, err)
		require.NotEmpty(t, res.Command)
		return e
	}
	pass := func(e *env, after time.Duration) {
		e.now = e.now.Add(after)
		e.twin.ReadGuardPRs(ctx)
		e.twin.Wait()
	}
	open := func(e *env) bool {
		ok, err := e.db.GuardStopOpen(ctx, e.id, e.now)
		require.NoError(t, err)
		return ok
	}
	take := func(e *env) bool {
		state, err := e.db.TakeGuardPass(e.session, []string{MergePassKey(PinnedMerge(db.GuardPR{Repo: "acme/x", Number: 48, Method: "merge", Head: headOne}))}, db.GuardByOwner, e.now)
		require.NoError(t, err)
		return state.Passed
	}
	t.Run("another base", func(t *testing.T) {
		e := setup(t)
		e.twin.DeliverLines(ctx)
		require.Equal(t, 1, e.port.delivered(), "the owner's yes")
		pass(e, 0)
		assert.False(t, open(e), "the same base: the pass stays")
		e.gh.base = "main"
		pass(e, time.Minute)
		assert.True(t, open(e))
		assert.False(t, take(e))
		pr := e.mergePR(e.id)
		assert.Equal(t, "main", pr.Base)
		assert.True(t, pr.Moved && pr.BaseMoved && !pr.HeadMoved)
		require.Equal(t, 2, e.port.delivered(), "the agent hears it")
		assert.Equal(t, "Watchman: the owner's yes to merge pull request #48 does not count any more: it goes into main now. Do not merge it; the owner is asked again.", e.lines()[1])
		pass(e, time.Minute)
		assert.Equal(t, 2, e.port.delivered())
		res, err := allowStop(ctx, e.db, e.gh.run, e.id, e.now)
		require.NoError(t, err)
		require.NotEmpty(t, res.Command, "he may say yes to the new base")
		assert.True(t, take(e))
	})
	t.Run("before the agent read the yes", func(t *testing.T) {
		e := setup(t)
		e.gh.base = "main"
		pass(e, time.Second)
		e.twin.DeliverLines(ctx)
		assert.Zero(t, e.port.delivered(), "neither the yes nor its end")
	})
	t.Run("not handed over any more", func(t *testing.T) {
		e := setup(t)
		e.twin.DeliverLines(ctx)
		e.disarm()
		e.gh.base = "main"
		pass(e, time.Second)
		assert.True(t, open(e))
		assert.Equal(t, 1, e.port.delivered(), "WATCHMAN-04: nothing is typed by itself")
	})
	t.Run("used", func(t *testing.T) {
		e := setup(t)
		require.True(t, take(e))
		calls := len(e.gh.calls)
		e.gh.base = "main"
		pass(e, time.Minute)
		assert.Len(t, e.gh.calls, calls, "nothing left to take back")
		assert.False(t, open(e))
	})
	t.Run("used while it was read", func(t *testing.T) {
		e := setup(t)
		e.gh.base = "main"
		e.twin.d.Run = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
			take(e)
			return e.gh.run(ctx, dir, name, args...)
		}
		pass(e, time.Minute)
		assert.False(t, open(e))
	})
	t.Run("GitHub is down", func(t *testing.T) {
		e := setup(t)
		e.gh.err = errors.New("HTTP 502")
		pass(e, time.Minute)
		assert.False(t, open(e))
		e.gh.err, e.gh.base = nil, "main"
		pass(e, 10*time.Second)
		assert.False(t, open(e), "at most about once a minute")
		pass(e, 50*time.Second)
		assert.True(t, open(e))
	})
}
