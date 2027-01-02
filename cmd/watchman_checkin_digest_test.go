package cmd

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/daemon"
	"watchtower/internal/db"
	"watchtower/internal/ownerlines"
	"watchtower/internal/sessionhost"
	"watchtower/internal/watchmangoal"
)

// digestFixture is a goal with one armed session in a git repository on
// branch feature/search, whose PR the stub reader answers.
type digestFixture struct {
	*checkinFixture
	session int64
	repo    string
	pr      *checkinPR
	prErr   error
	asked   []string // the branches the PR reader was asked for
	dead    int64    // the session the host does not run; it runs the others
}

func newDigestFixture(t *testing.T) *digestFixture {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	f := &digestFixture{checkinFixture: newCheckinFixture(t), repo: t.TempDir(),
		pr: &checkinPR{State: "OPEN", CI: "pending", Review: "REVIEW_REQUIRED", Comments: 1}}
	gitIn(t, f.repo, "init", "-q", "-b", "feature/search")
	f.commit(t)
	f.session = f.addSession(t, f.repo)
	return f
}

func (f *digestFixture) commit(t *testing.T) {
	t.Helper()
	gitIn(t, f.repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "x")
}

func (f *digestFixture) addSession(t *testing.T, folder string) int64 {
	t.Helper()
	res, err := f.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, agent_session_id, target_id)
		VALUES (?, 'claude', 'Search', ?, ?, ?)`, f.wb, folder, "uuid-"+folder, f.goal)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func (f *digestFixture) digestHost() checkinHost {
	h := f.host(nil)
	h.pr = func(_ context.Context, _, branch string) (*checkinPR, error) {
		f.asked = append(f.asked, branch)
		return f.pr, f.prErr
	}
	h.live = func(context.Context) (map[int64]bool, error) {
		rows, err := f.d.Query(`SELECT id FROM terminal_sessions WHERE id <> ?`, f.dead)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		running := map[int64]bool{}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return nil, err
			}
			running[id] = true
		}
		return running, rows.Err()
	}
	return h
}

func (f *digestFixture) digestAt(t *testing.T, now time.Time) string {
	t.Helper()
	got, err := checkinDigest(context.Background(), f.d, f.digestHost(), f.goal, now)
	require.NoError(t, err)
	require.Len(t, got, 64)
	return got
}

func (f *digestFixture) digest(t *testing.T) string { t.Helper(); return f.digestAt(t, checkinRunNow) }

func (f *digestFixture) seen(t *testing.T) map[int64]string {
	t.Helper()
	seen, _, err := f.d.WatchmanCheckinPRSeen(context.Background(), f.goal)
	require.NoError(t, err)
	return seen
}

func TestCheckinDigest_StableWithoutTime(t *testing.T) {
	f := newDigestFixture(t)
	_, err := f.d.Exec(`UPDATE terminal_sessions SET agent_state = 'working', last_active_at = '2026-12-14T10:59:00Z' WHERE id = ?`, f.session)
	require.NoError(t, err)
	first := f.digest(t)
	assert.Equal(t, first, f.digestAt(t, checkinRunNow.Add(time.Minute)))
	assert.Equal(t, first, f.digestAt(t, checkinRunNow.Add(26*time.Hour)), "a new day alone changes nothing")

	_, err = f.d.Exec(`UPDATE terminal_sessions SET last_active_at = '2026-12-14T11:01:00Z' WHERE id = ?`, f.session)
	require.NoError(t, err)
	assert.Equal(t, first, f.digest(t), "the age of a turn is no event")
}

// A new reply of an armed session is an event, by its text and by its time. A
// reply that was not read, whatever the cause, is one fixed mark: it costs one
// turn and not one a slot, and the rest of the digest stands.
func TestCheckinDigest_LastReplyChangesIt(t *testing.T) {
	f := newDigestFixture(t)
	at := checkinRunNow.Add(-time.Hour)
	digest := func(read watchmangoal.RepliesFunc) (string, error) {
		h := f.digestHost()
		h.replies = func(*db.DB) watchmangoal.RepliesFunc { return read }
		return checkinDigest(context.Background(), f.d, h, f.goal, checkinRunNow)
	}
	says := func(text string, at time.Time) string {
		t.Helper()
		got, err := digest(func(context.Context, int64) ([]watchmangoal.Reply, error) {
			return []watchmangoal.Reply{{At: at, Text: text}}, nil
		})
		require.NoError(t, err)
		return got
	}
	first := says("Tests pass.", at)
	assert.Equal(t, first, says("Tests pass.", at))
	assert.NotEqual(t, first, says("Tests fail.", at))
	assert.NotEqual(t, first, says("Tests pass.", at.Add(time.Minute)))

	assert.NotEqual(t, first, f.digest(t), "no reply at all")
	fails := func(err error) string {
		t.Helper()
		got, err := digest(func(context.Context, int64) ([]watchmangoal.Reply, error) { return nil, err })
		require.NoError(t, err)
		return got
	}
	failed := fails(errors.New("gone"))
	assert.NotEqual(t, first, failed)
	assert.Equal(t, failed, fails(errors.New("gone again")))
	assert.Equal(t, failed, fails(context.DeadlineExceeded), "the cause is no event")
}

// One session whose reply is not read in time does not keep the slots of an
// unchanged goal running, nor hide what the others say; its new reply wakes
// the slot once it can be read.
func TestCheckinDigest_UnreadReplyKeepsTheSlotQuiet(t *testing.T) {
	f := newDigestFixture(t)
	slow, other := f.session, f.addSession(t, f.repo)
	said := map[int64]string{other: "Tests pass."}
	slot := func() (daemon.CheckinResult, int) {
		t.Helper()
		h := f.digestHost()
		h.replies = func(*db.DB) watchmangoal.RepliesFunc {
			return func(_ context.Context, id int64) ([]watchmangoal.Reply, error) {
				if said[id] == "" {
					return nil, fmt.Errorf("reading /secret/path: %w", context.DeadlineExceeded)
				}
				return []watchmangoal.Reply{{At: checkinRunNow.Add(-time.Hour), Text: said[id]}}, nil
			}
		}
		c := &fakeCompose{d: f.d, reply: "All on track."}
		res, err := f.runWith(context.Background(), h, c)
		require.NoError(t, err)
		return res, c.calls
	}
	turn := func(why string) {
		t.Helper()
		res, calls := slot()
		assert.Equal(t, daemon.CheckinDone, res.Outcome, why)
		assert.Equal(t, 1, calls, why)
		f.finishAndClaimNext(t, res)
	}
	quiet := func(why string) {
		t.Helper()
		res, calls := slot()
		assert.Equal(t, daemon.CheckinQuiet, res.Outcome, why)
		assert.Zero(t, calls, why) // the claim is still held: the next slot runs on it
	}
	turn("the first report")
	quiet("the same reply is unread")
	said[other] = "Tests fail."
	turn("the other session spoke")
	quiet("nothing new")
	said[slow] = "Left: the import."
	turn("the reply can be read now")
	quiet("nothing new")
	assert.NotContains(t, strings.Join(f.logs, "\n"), "secret", "ids only (FILES-01)")
}

// What the owner wrote in a session is an event: the slot is not quiet. A
// session that stays unread is one fixed mark, and the same lines are none.
func TestCheckinDigest_OwnerLineChangesIt(t *testing.T) {
	f := newDigestFixture(t)
	digest := func(err error, texts ...string) string {
		t.Helper()
		h := f.digestHost()
		h.lines = func(_ context.Context, id int64) (ownerlines.Read, error) {
			r := ownerlines.Read{SessionID: id}
			for i, text := range texts {
				r.Lines = append(r.Lines, db.OwnerLine{At: checkinRunNow.Add(time.Duration(i) * time.Second), Text: text})
			}
			return r, err
		}
		got, derr := checkinDigest(context.Background(), f.d, h, f.goal, checkinRunNow)
		require.NoError(t, derr)
		return got
	}
	none, one := digest(nil), digest(nil, "do not merge yet")
	assert.NotEqual(t, none, one)
	assert.Equal(t, one, digest(nil, "do not merge yet"))
	assert.NotEqual(t, one, digest(nil, "do not merge yet", "merge it now"))
	unread := digest(ownerlines.ErrUnread)
	assert.NotEqual(t, none, unread, "a failed read is never no lines")
	assert.Equal(t, unread, digest(ownerlines.ErrGone, "left of another conversation"))
	assert.NotNil(t, watchmanCheckinHost(&config.Config{}, f.d, "", nil).lines, "the daemon reads them")
}

// Two sessions on one task take turns: the block names the one active last,
// which is no event.
func TestCheckinDigest_SessionsOfATaskTakeTurns(t *testing.T) {
	f := newDigestFixture(t)
	task, err := f.d.Exec(`INSERT INTO targets (text, period_start, period_end, project_id, parent_id) VALUES ('Index the pages', '2026-12-14', '2026-12-14', ?, ?)`, f.wb, f.goal)
	require.NoError(t, err)
	id, err := task.LastInsertId()
	require.NoError(t, err)
	a, b := f.addSession(t, filepath.Join(f.repo, "a")), f.addSession(t, filepath.Join(f.repo, "b"))
	turns := func(aAt, bAt string) {
		t.Helper()
		for s, at := range map[int64]string{a: aAt, b: bAt} {
			_, err := f.d.Exec(`UPDATE terminal_sessions SET target_id = ?, last_active_at = ?, agent_state = ? WHERE id = ?`,
				id, at, map[int64]string{a: "working", b: "waiting"}[s], s)
			require.NoError(t, err)
		}
	}
	turns("2026-12-14T10:50:00Z", "2026-12-14T10:51:00Z")
	first := f.digest(t)
	turns("2026-12-14T10:52:00Z", "2026-12-14T10:51:00Z")
	assert.Equal(t, first, f.digest(t))
}

func TestCheckinDigest_BoardChangesIt(t *testing.T) {
	f := newDigestFixture(t)
	seen := map[string]string{f.digest(t): "nothing"}
	for _, c := range []struct{ name, query string }{
		{"the goal's text", `UPDATE watchman_goals SET goal = 'Ship it on Monday' WHERE target_id = ?`},
		{"a session at work", `UPDATE terminal_sessions SET agent_state = 'working' WHERE target_id = ?`},
		{"an owner's instruction", `INSERT INTO watchman_instructions (scope, ref_id, text, updated_at) VALUES ('target', ?, 'Tests first', '2026-12-14T11:00:00Z')`},
	} {
		_, err := f.d.Exec(c.query, f.goal)
		require.NoError(t, err, c.name)
		got := f.digest(t)
		assert.NotContains(t, seen, got, c.name)
		seen[got] = c.name
	}
}

// What the chat proposed is in the block once the goal has a
// chat, and reading for a digest opens none.
func TestCheckinDigest_ChatProposalsChangeIt(t *testing.T) {
	f := newDigestFixture(t)
	bare := f.digest(t)
	var chats int
	require.NoError(t, f.d.QueryRow(`SELECT COUNT(*) FROM chat_conversations`).Scan(&chats))
	assert.Zero(t, chats)

	var conv int64
	require.NoError(t, f.d.WithTx(func(tx *sql.Tx) (err error) {
		conv, err = watchmangoal.ConversationFor(tx, f.goal)
		return err
	}))
	assert.Equal(t, bare, f.digest(t), "an empty chat is no event")
	_, err := f.d.Exec(`INSERT INTO agent_actions (conversation_id, turn_id, tool, args_json, status, surface) VALUES (?, 't1', 'agent_line', '{}', 'pending', ?)`,
		conv, watchmangoal.ChatSurface)
	require.NoError(t, err)
	assert.NotEqual(t, bare, f.digest(t))
}

func TestCheckinDigest_ChecksChangeIt(t *testing.T) {
	f := newDigestFixture(t)
	first := f.digest(t)
	f.pr = &checkinPR{State: "OPEN", CI: "red", Review: "REVIEW_REQUIRED", Comments: 1}
	assert.NotEqual(t, first, f.digest(t))
	assert.Equal(t, []string{"feature/search", "feature/search"}, f.asked)
}

func TestCheckinDigest_CommentCountChangesIt(t *testing.T) {
	f := newDigestFixture(t)
	first := f.digest(t)
	f.pr = &checkinPR{State: "OPEN", CI: "pending", Review: "REVIEW_REQUIRED", Comments: 2}
	assert.NotEqual(t, first, f.digest(t))
}

func TestCheckinDigest_BranchHeadChangesIt(t *testing.T) {
	f := newDigestFixture(t)
	first := f.digest(t)
	f.commit(t)
	assert.NotEqual(t, first, f.digest(t))
}

func TestCheckinDigest_GhFailureDoesNotChangeIt(t *testing.T) {
	f := newDigestFixture(t)
	good := f.digest(t)
	assert.Equal(t, map[int64]string{f.session: "OPEN|pending|REVIEW_REQUIRED|1"}, f.seen(t))

	pr := f.pr
	f.pr, f.prErr = nil, errors.New("gh: no network")
	assert.Equal(t, good, f.digest(t))
	assert.Len(t, f.seen(t), 1, "a failure forgets nothing")

	f.pr, f.prErr = pr, nil
	assert.Equal(t, good, f.digest(t), "nor does the recovery")
}

func TestCheckinDigest_NoPRReplacesTheOldLine(t *testing.T) {
	f := newDigestFixture(t)
	good := f.digest(t)
	f.pr = nil
	none := f.digest(t)
	assert.NotEqual(t, good, none)
	assert.Empty(t, f.seen(t))

	f.prErr = errors.New("gh: no network")
	assert.Equal(t, none, f.digest(t), "a later failure does not bring the closed line back")
}

// A gh that hangs is waited for once: the other sessions keep their stored
// lines.
func TestCheckinDigest_HangingGhIsAskedOnce(t *testing.T) {
	f := newDigestFixture(t)
	other := t.TempDir()
	gitIn(t, other, "init", "-q", "-b", "feature/index")
	f.addSession(t, other)
	good := f.digest(t)
	assert.Len(t, f.seen(t), 2)

	f.asked, f.prErr = nil, context.DeadlineExceeded
	assert.Equal(t, good, f.digest(t))
	assert.Len(t, f.asked, 1)
}

// A session whose worktree is gone, or whose folder is no repository, has no
// head and no PR; it is no reason to fail.
func TestCheckinDigest_SessionWithoutARepository(t *testing.T) {
	f := newDigestFixture(t)
	f.addSession(t, filepath.Join(f.repo, "gone"))
	first := f.digest(t)
	assert.Equal(t, first, f.digest(t))
	assert.Len(t, f.seen(t), 1)
}

// The worktree of a finished session is removed, its branch stays: the head
// is then read from the workbench's folder.
func TestCheckinDigest_RemovedWorktreeReadsItsBranch(t *testing.T) {
	f := newDigestFixture(t)
	_, err := f.d.Exec(`UPDATE projects SET folder_path = ? WHERE id = ?`, f.repo, f.wb)
	require.NoError(t, err)
	_, err = f.d.Exec(`UPDATE terminal_sessions SET folder_path = ?, worktree_branch = 'feature/search' WHERE id = ?`,
		filepath.Join(f.repo, "gone"), f.session)
	require.NoError(t, err)
	first := f.digest(t)
	assert.Equal(t, []string{"feature/search"}, f.asked)
	f.commit(t)
	assert.NotEqual(t, first, f.digest(t))
}

// An agent whose process died writes no row: only the session host knows, and
// the turn would show the session as stopped.
func TestCheckinDigest_DeadSessionChangesIt(t *testing.T) {
	f := newDigestFixture(t)
	_, err := f.d.Exec(`UPDATE terminal_sessions SET agent_state = 'working' WHERE id = ?`, f.session)
	require.NoError(t, err)
	first := f.digest(t)
	f.dead = f.session
	assert.NotEqual(t, first, f.digest(t))
}

func TestCheckinDigest_HostFailureIsAnError(t *testing.T) {
	f := newDigestFixture(t)
	h := f.digestHost()
	down := errors.New("host down")
	h.live = func(context.Context) (map[int64]bool, error) { return nil, down }
	_, err := checkinDigest(context.Background(), f.d, h, f.goal, checkinRunNow)
	require.ErrorIs(t, err, down)
}

// The real reader over a socket: a host that is there but does not answer the
// hello is not "nothing runs"; no socket file and a socket nobody serves are.
func TestCheckinDigest_HostThatDoesNotAnswerIsAnError(t *testing.T) {
	f := newDigestFixture(t)
	h := f.digestHost()
	cfg := &config.Config{ActiveWorkspace: "acme"}
	h.live = func(ctx context.Context) (map[int64]bool, error) { return checkinRuns(ctx, cfg) }
	digest := func() error {
		_, err := checkinDigest(context.Background(), f.d, h, f.goal, checkinRunNow)
		return err
	}
	socket := filepath.Join(shortTempDir(t), "h.sock")
	t.Setenv(sessionhost.SocketEnv, socket)
	require.NoError(t, digest(), "no socket file")

	l, err := net.Listen("unix", socket)
	require.NoError(t, err)
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	served := make(chan struct{})
	go func() {
		defer close(served)
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	t.Cleanup(func() { _ = l.Close(); <-served })
	require.ErrorContains(t, digest(), "reading which sessions")

	require.NoError(t, l.Close())
	require.NoError(t, digest(), "a socket nobody serves")
}

func TestCheckinDigest_BrokenRepositoryIsAnError(t *testing.T) {
	f := newDigestFixture(t)
	broken := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(broken, ".git"), []byte("not a gitfile\n"), 0o600))
	id := f.addSession(t, broken)
	_, err := checkinDigest(context.Background(), f.d, f.digestHost(), f.goal, checkinRunNow)
	require.ErrorContains(t, err, fmt.Sprintf("reading the branch of session %d", id))
}

func TestCheckinDigest_Errors(t *testing.T) {
	f := newDigestFixture(t)
	h := f.digestHost()
	_, err := checkinDigest(context.Background(), f.d, h, f.goal+1000, checkinRunNow)
	require.ErrorIs(t, err, watchmangoal.ErrNotAGoalChat)

	// The daemon stops while gh runs: no digest, and no line written.
	ctx, cancel := context.WithCancel(context.Background())
	h.pr = func(ctx context.Context, _, _ string) (*checkinPR, error) { cancel(); return nil, ctx.Err() }
	_, err = checkinDigest(ctx, f.d, h, f.goal, checkinRunNow)
	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, f.seen(t))
}

// ghDigestAnswers is a RunFunc that answers `gh pr view` with view and `gh api` with
// lines; an empty lines fails that read.
func ghDigestAnswers(view, lines string, viewErr error) func(context.Context, string, string, ...string) ([]byte, error) {
	return func(_ context.Context, _, _ string, args ...string) ([]byte, error) {
		if len(args) > 0 && args[0] == "pr" {
			return []byte(view), viewErr
		}
		if lines == "" {
			return nil, errors.New("gh api: HTTP 502")
		}
		return []byte(lines), nil
	}
}

const checkinPRView = `{"number":7,"url":"https://github.com/acme/web/pull/7","state":"OPEN","reviewDecision":"CHANGES_REQUESTED",
"statusCheckRollup":[],"reviews":[],"comments":[{"author":{"login":"colleague"},"body":"one","createdAt":"2026-12-01T10:00:00Z"}]}`

func TestReadCheckinPR_TakesTheFourFields(t *testing.T) {
	lines := `[{"user":{"login":"colleague"},"body":"on a line","path":"a.go","created_at":"2026-12-01T11:00:00Z"}]`
	pr, err := readCheckinPRWith(context.Background(), ghDigestAnswers(checkinPRView, lines, nil), t.TempDir(), "feature/search")
	require.NoError(t, err)
	require.NotNil(t, pr)
	assert.Equal(t, "OPEN", pr.State)
	assert.Equal(t, "CHANGES_REQUESTED", pr.Review)
	assert.Equal(t, 2, pr.Comments)
	assert.NotEmpty(t, pr.CI)
}

func TestReadCheckinPR_NoPRIsNil(t *testing.T) {
	pr, err := readCheckinPRWith(context.Background(),
		ghDigestAnswers("", "[]", errors.New(`no pull requests found for branch "feature/search"`)), t.TempDir(), "feature/search")
	require.NoError(t, err)
	assert.Nil(t, pr)
}

// A gh that fails, on the PR or only on its line comments, is an error: the
// digest then keeps the line it read last instead of a short count.
func TestReadCheckinPR_FailedReadsAreErrors(t *testing.T) {
	_, err := readCheckinPRWith(context.Background(), ghDigestAnswers("", "[]", errors.New("gh: HTTP 502")), t.TempDir(), "feature/search")
	require.Error(t, err)

	_, err = readCheckinPRWith(context.Background(), ghDigestAnswers(checkinPRView, "", nil), t.TempDir(), "feature/search")
	require.Error(t, err)
}
