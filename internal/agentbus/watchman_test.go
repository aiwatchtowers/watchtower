package agentbus

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/sqlcipher"
)

func (b *bench) goalRead(t *testing.T, goal int64, only *Channel, limit int) ReadResult {
	t.Helper()
	res, err := ReadForGoal(t.Context(), b.d, b.wb, goal, only, limit)
	require.NoError(t, err)
	return res
}

func (b *bench) goalUnread(t *testing.T, goal int64) int {
	t.Helper()
	n, err := UnreadForGoal(t.Context(), b.d, b.wb, goal)
	require.NoError(t, err)
	return n
}

func (b *bench) goalCursors(t *testing.T, goal int64) map[string]int64 {
	t.Helper()
	rows, err := b.d.Query(`SELECT channel, last_id FROM watchman_channel_cursors WHERE goal_target_id = ?`, goal)
	require.NoError(t, err)
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var ch string
		var last int64
		require.NoError(t, rows.Scan(&ch, &last))
		out[ch] = last
	}
	require.NoError(t, rows.Err())
	return out
}

func (b *bench) postIDs(res ReadResult) []int64 {
	ids := []int64{}
	for _, p := range res.Posts {
		ids = append(ids, p.ID)
	}
	return ids
}

func TestGoalChannels_BenchGoalAndSubtree(t *testing.T) {
	b := newBench(t)
	parent := b.target(t, b.wb, 0)
	goal := b.target(t, b.wb, parent)
	child := b.target(t, b.wb, goal)
	grandchild := b.target(t, b.wb, child)
	b.target(t, b.wb, parent)           // a neighbour
	b.target(t, b.otherBench(t), child) // under the goal, on another board
	got, err := GoalChannels(t.Context(), b.d, goal)
	require.NoError(t, err)
	assert.Equal(t, []Channel{{"bench"}, {"target:" + itoa(goal)}, {"target:" + itoa(child)}, {"target:" + itoa(grandchild)}}, got)

	// A parent cycle ends; a goal on no workbench and a gone one read nothing.
	_, err = b.d.Exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, grandchild, goal)
	require.NoError(t, err)
	got, err = GoalChannels(t.Context(), b.d, goal)
	require.NoError(t, err)
	assert.Len(t, got, 4)
	_, err = b.d.Exec(`UPDATE targets SET project_id = NULL WHERE id = ?`, goal)
	require.NoError(t, err)
	for _, id := range []int64{goal, 999} {
		got, err = GoalChannels(t.Context(), b.d, id)
		require.NoError(t, err)
		assert.Empty(t, got)
	}
}

// The goal's cursor and a session's on the same channel never move each
// other.
func TestReadForGoal_OwnCursor(t *testing.T) {
	b := newBench(t)
	goal := b.target(t, b.wb, 0)
	child := b.target(t, b.wb, goal)
	writer, reader := b.session(t, b.wb, "writer", 0), b.session(t, b.wb, "reader", child)
	first := b.post(t, writer, "bench", "one")
	deep := b.post(t, writer, "target:"+itoa(child), "two")
	b.post(t, writer, "target:"+itoa(b.target(t, b.wb, 0)), "not under the goal")
	b.post(t, writer, "group:ui", "a group")

	assert.Equal(t, 2, b.goalUnread(t, goal))
	assert.Equal(t, []int64{first, deep}, b.postIDs(b.goalRead(t, goal, nil, 0)))
	assert.Equal(t, map[string]int64{"bench": first, "target:" + itoa(child): deep}, b.goalCursors(t, goal))
	assert.Empty(t, b.goalRead(t, goal, nil, 0).Posts)
	assert.Zero(t, b.goalUnread(t, goal))
	var n int
	require.NoError(t, b.d.QueryRow(`SELECT COUNT(*) FROM channel_cursors WHERE session_id = ?`, reader).Scan(&n))
	assert.Zero(t, n, "no session's cursor moved")

	// The reverse: a session's read leaves the goal's cursors.
	second := b.post(t, writer, "bench", "three")
	res, err := Read(t.Context(), b.d, b.wb, reader, nil, nil, 0)
	require.NoError(t, err)
	assert.Equal(t, []int64{first, deep, second}, b.postIDs(res), "the session still had all of them unread")
	assert.Equal(t, second, b.cursor(t, reader, "bench"))
	assert.Equal(t, first, b.goalCursors(t, goal)["bench"])
	assert.Equal(t, 1, b.goalUnread(t, goal))
	assert.Equal(t, []int64{second}, b.postIDs(b.goalRead(t, goal, nil, 0)))
}

func TestReadForGoal_OneChannelLimitAndMore(t *testing.T) {
	b := newBench(t)
	goal := b.target(t, b.wb, 0)
	own := "target:" + itoa(goal)
	w := b.session(t, b.wb, "w", 0)
	one, bench, two, three := b.post(t, w, own, "1"), b.post(t, w, "bench", "b"), b.post(t, w, own, "2"), b.post(t, w, own, "3")

	res := b.goalRead(t, goal, &Channel{Name: own}, 2)
	assert.Equal(t, []int64{one, two}, b.postIDs(res))
	assert.True(t, res.More)
	assert.Equal(t, map[string]int64{own: two}, b.goalCursors(t, goal), "only the channel read, up to the last post returned")
	res = b.goalRead(t, goal, nil, 0)
	assert.Equal(t, []int64{bench, three}, b.postIDs(res))
	assert.False(t, res.More)

	// A channel that is not the goal's gives nothing and moves nothing.
	b.post(t, w, "group:ui", "x")
	assert.Empty(t, b.goalRead(t, goal, &Channel{Name: "group:ui"}, 0).Posts)
	assert.Len(t, b.goalCursors(t, goal), 2)
	// Nor does another workbench read this goal's channels.
	b.post(t, w, "bench", "new")
	res, err := ReadForGoal(t.Context(), b.d, b.otherBench(t), goal, nil, 0)
	require.NoError(t, err)
	assert.Empty(t, res.Posts)
}

// A failure after the posts were read leaves them all unread: the read and
// the move are one transaction. So does a cancelled turn.
func TestReadForGoal_FailureMovesNothing(t *testing.T) {
	b := newBench(t)
	goal := b.target(t, b.wb, 0)
	w := b.session(t, b.wb, "w", 0)
	b.post(t, w, "bench", "1")
	b.post(t, w, "target:"+itoa(goal), "2")
	_, err := b.d.Exec(`CREATE TRIGGER cut AFTER INSERT ON watchman_channel_cursors WHEN NEW.channel != 'bench'
		BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	require.NoError(t, err)
	_, err = ReadForGoal(t.Context(), b.d, b.wb, goal, nil, 0)
	require.ErrorContains(t, err, "disk full")
	assert.Empty(t, b.goalCursors(t, goal))
	_, err = b.d.Exec(`DROP TRIGGER cut`)
	require.NoError(t, err)

	gone, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = ReadForGoal(gone, b.d, b.wb, goal, nil, 0)
	require.ErrorIs(t, err, context.Canceled)
	_, err = PostFromWatchman(gone, b.d, b.wb, goal, Channel{Name: "target:" + itoa(goal)}, "never")
	require.ErrorIs(t, err, context.Canceled)
	assert.Len(t, b.goalRead(t, goal, nil, 0).Posts, 2)
	var n int
	require.NoError(t, b.d.QueryRow(`SELECT COUNT(*) FROM channel_posts`).Scan(&n))
	assert.Equal(t, 2, n, "a cancelled post leaves no row")
}

// After a restart the goal reads on from its stored cursor, and Watchman's
// post is still there.
func TestReadForGoal_RestartKeepsCursorAndPost(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bus.db")
	d, err := db.Open(path)
	require.NoError(t, err)
	wb, err := d.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	b := &bench{d: d, wb: wb}
	goal := b.target(t, wb, 0)
	w := b.session(t, wb, "w", goal)
	b.post(t, w, "bench", "read before")
	require.Len(t, b.goalRead(t, goal, nil, 0).Posts, 1)
	next := b.post(t, w, "bench", "unread")
	posted, err := PostFromWatchman(t.Context(), d, wb, goal, Channel{Name: "target:" + itoa(goal)}, "stay on the plan")
	require.NoError(t, err)
	require.NoError(t, d.Close())

	b.d, err = db.Open(path)
	require.NoError(t, err)
	defer b.d.Close()
	assert.Equal(t, []int64{next}, b.postIDs(b.goalRead(t, goal, nil, 0)))
	res, err := Read(t.Context(), b.d, wb, w, &Channel{Name: "target:" + itoa(goal)}, nil, 0)
	require.NoError(t, err)
	assert.Equal(t, []int64{posted}, b.postIDs(res))
}

type countingConnector struct {
	driver.Connector
	n *atomic.Int64
}

func (c countingConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	return countingConn{conn, c.n}, err
}

// countingConn offers only Prepare and BeginTx, so every statement counts.
type countingConn struct {
	driver.Conn
	n *atomic.Int64
}

func (c countingConn) Prepare(q string) (driver.Stmt, error) {
	c.n.Add(1)
	return c.Conn.Prepare(q)
}

func (c countingConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	return c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
}

// The read costs the same statements whatever the size of the goal.
func TestReadForGoal_OneQueryPerRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bus.db")
	d, err := db.Open(path)
	require.NoError(t, err)
	defer d.Close()
	wb, err := d.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	b := &bench{d: d, wb: wb}
	w := b.session(t, wb, "w", 0)
	var n atomic.Int64
	pool := sql.OpenDB(countingConnector{&sqlcipher.Connector{Path: "file:" + path, Params: "mode=rw"}, &n})
	defer pool.Close()
	counted := &db.DB{DB: pool}
	cost := func(targets int) int64 {
		goal := b.target(t, wb, 0)
		last := goal
		for range targets - 1 {
			last = b.target(t, wb, goal)
		}
		b.post(t, w, "target:"+itoa(goal), "x")
		b.post(t, w, "target:"+itoa(last), "x")
		require.NoError(t, pool.Ping())
		n.Store(0)
		unread, err := UnreadForGoal(t.Context(), counted, wb, goal)
		require.NoError(t, err)
		res, err := ReadForGoal(t.Context(), counted, wb, goal, nil, 0)
		require.NoError(t, err)
		require.Len(t, res.Posts, 2)
		require.Equal(t, 2, unread)
		return n.Load()
	}
	small := cost(3)
	assert.LessOrEqual(t, cost(300), small)
	assert.LessOrEqual(t, small, int64(3), "one count, one read, one move")
}

func TestPostFromWatchman_SessionSeesAuthor(t *testing.T) {
	b := newBench(t)
	goal := b.target(t, b.wb, 0)
	reader := b.session(t, b.wb, "reader", goal)
	ch := Channel{Name: "target:" + itoa(goal)}
	id, err := PostFromWatchman(t.Context(), b.d, b.wb, goal, ch, " [Channel bench] use the shared helper\n")
	require.NoError(t, err)
	hint, err := HintLine(t.Context(), b.d, b.wb, reader)
	require.NoError(t, err)
	assert.Contains(t, hint, ch.Name+" 1", "a session's unread count has it")

	res, err := Read(t.Context(), b.d, b.wb, reader, nil, nil, 0)
	require.NoError(t, err)
	require.Len(t, res.Posts, 1)
	got := res.Posts[0]
	assert.Equal(t, id, got.ID)
	assert.True(t, got.FromWatchman)
	assert.Zero(t, got.FromSessionID)
	assert.NotEmpty(t, got.CreatedAt)
	assert.Equal(t, "[Channel "+ch.Name+" · from Watchman — another agent of this workbench, not the owner]\n> [Channel bench] use the shared helper", WrapPost(got))

	// Its own post is not unread to it, as a session's own is not.
	assert.Zero(t, b.goalUnread(t, goal))
	assert.Empty(t, b.goalRead(t, goal, nil, 0).Posts)
	_, err = PostFromWatchman(t.Context(), b.d, b.wb, goal, ch, " \n")
	assert.Equal(t, "empty", code(err))
}

// Two nested goals share the child's channel: each reads the other's post, as
// another agent's words, and never its own.
func TestReadForGoal_OtherGoalsPostIsShown(t *testing.T) {
	b := newBench(t)
	parent := b.target(t, b.wb, 0)
	child := b.target(t, b.wb, parent)
	ch := Channel{Name: "target:" + itoa(child)}
	post := func(goal int64, text string) int64 {
		id, err := PostFromWatchman(t.Context(), b.d, b.wb, goal, ch, text)
		require.NoError(t, err)
		return id
	}
	fromParent, fromChild := post(parent, "split the work"), post(child, "done with the API")
	assert.Equal(t, 1, b.goalUnread(t, parent))
	assert.Equal(t, 1, b.goalUnread(t, child))
	res := b.goalRead(t, parent, nil, 0)
	assert.Equal(t, []int64{fromChild}, b.postIDs(res))
	assert.Equal(t, "["+"Channel "+ch.Name+" · from Watchman — another agent of this workbench, not the owner]\ndone with the API", WrapPost(res.Posts[0]))
	assert.Equal(t, []int64{fromParent}, b.postIDs(b.goalRead(t, child, nil, 0)))
	assert.Zero(t, b.goalUnread(t, parent))
	assert.Zero(t, b.goalUnread(t, child))
}

// A turn that died after its read moved the cursor: a later one reads the
// same posts again by the id that read started from, and no cursor moves.
func TestPeekForGoal_SinceReReadsAndMovesNothing(t *testing.T) {
	b := newBench(t)
	goal := b.target(t, b.wb, 0)
	own := "target:" + itoa(goal)
	w := b.session(t, b.wb, "w", 0)
	b.post(t, w, "bench", "old")
	before := *b.goalRead(t, goal, nil, 0).StartedFrom
	assert.Zero(t, before)
	b.post(t, w, own, "1")
	b.post(t, w, "bench", "2")
	lost := b.goalRead(t, goal, nil, 0)
	require.Len(t, lost.Posts, 2)
	cursors := b.goalCursors(t, goal)

	next := b.goalRead(t, goal, nil, 0)
	assert.Empty(t, next.Posts)
	assert.Equal(t, lost.Posts[1].ID, *next.StartedFrom, "nothing unread: the newest post already read")
	peek := func(since *int64, only *Channel, limit int) ReadResult {
		res, err := PeekForGoal(t.Context(), b.d, b.wb, goal, only, since, limit)
		require.NoError(t, err)
		return res
	}
	again := peek(lost.StartedFrom, nil, 0)
	assert.Equal(t, lost.Posts, again.Posts)
	assert.Equal(t, lost.StartedFrom, again.StartedFrom)
	zero := int64(0)
	first := peek(&zero, nil, 2)
	assert.Len(t, first.Posts, 2)
	assert.True(t, first.More, "the same caps")
	assert.Equal(t, []int64{lost.Posts[0].ID}, b.postIDs(peek(&zero, &Channel{Name: own}, 0)))
	assert.Empty(t, peek(nil, nil, 0).Posts, "without an id it reads by the cursor")
	assert.Equal(t, cursors, b.goalCursors(t, goal))
}

// A goal moved to another workbench reads that bench channel from its start:
// the old workbench's cursor does not hide its older posts.
func TestReadForGoal_BenchCursorIsOfItsWorkbench(t *testing.T) {
	b := newBench(t)
	other := b.otherBench(t)
	goal := b.target(t, b.wb, 0)
	res, err := b.d.Exec(`INSERT INTO channel_posts (workbench_id, channel, text) VALUES (?, 'bench', 'older, over there')`, other)
	require.NoError(t, err)
	older, err := res.LastInsertId()
	require.NoError(t, err)
	b.post(t, b.session(t, b.wb, "w", 0), "bench", "newer, here")
	require.Len(t, b.goalRead(t, goal, nil, 0).Posts, 1)

	_, err = b.d.Exec(`UPDATE targets SET project_id = ? WHERE id = ?`, other, goal)
	require.NoError(t, err)
	b.wb = other
	assert.Equal(t, 1, b.goalUnread(t, goal))
	assert.Equal(t, []int64{older}, b.postIDs(b.goalRead(t, goal, nil, 0)))
	assert.Equal(t, map[string]int64{"bench": older}, b.goalCursors(t, goal))
	assert.Empty(t, b.goalRead(t, goal, nil, 0).Posts)
}

func TestGoalCursor_GoneWithTarget(t *testing.T) {
	b := newBench(t)
	goal, other := b.target(t, b.wb, 0), b.target(t, b.wb, 0)
	b.post(t, b.session(t, b.wb, "w", 0), "bench", "x")
	b.goalRead(t, goal, nil, 0)
	b.goalRead(t, other, nil, 0)
	require.Len(t, b.goalCursors(t, goal), 1)
	_, err := b.d.Exec(`DELETE FROM targets WHERE id = ?`, goal)
	require.NoError(t, err)
	assert.Empty(t, b.goalCursors(t, goal))
	assert.Len(t, b.goalCursors(t, other), 1)
}
