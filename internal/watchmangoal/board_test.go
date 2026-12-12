package watchmangoal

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

// countingConnector counts the queries of the connections it opens.
type countingConnector struct {
	driver.Connector
	n *atomic.Int64
}

func (c countingConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return countingConn{conn, c.n}, nil
}

// countingConn offers only Prepare and BeginTx, so every statement passes
// through it.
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

func TestGoalBoard_OneQuery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "board.db")
	d, err := db.Open(path)
	require.NoError(t, err)
	wb, err := d.CreateWorkbench("acme", t.TempDir())
	require.NoError(t, err)
	other, err := d.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	exec(t, d, `INSERT INTO watchman_workbenches (workbench_id, enabled_at, learned_through) VALUES (?, 'x', 'x')`, wb)

	working, stuck, reached := newTarget(t, d, wb, 0), newTarget(t, d, wb, 0), newTarget(t, d, wb, 0)
	blocked := newTarget(t, d, wb, stuck)
	foreign := newTarget(t, d, other, 0)
	judge(t, d, mustSet(t, d, working, 0, "a", "b", "c").Criteria[1].ID, "met")
	mustSet(t, d, stuck, 0, "a")
	mustSet(t, d, reached, 0, "a")
	mustSet(t, d, foreign, 0, "a")
	exec(t, d, `UPDATE targets SET status = 'blocked' WHERE id = ?`, blocked)
	exec(t, d, `UPDATE watchman_goals SET reached_at = 'x', judge_failures = 3 WHERE target_id = ?`, reached)
	s1, s2, idle := newSession(t, d, wb, "claude", working), newSession(t, d, wb, "codex", working), newSession(t, d, wb, "claude", working)
	under := newSession(t, d, wb, "claude", blocked)
	for _, id := range []int64{s2, s1} {
		exec(t, d, `INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('session', ?, 'x', 'cli')`, id)
	}
	exec(t, d, `INSERT INTO watchman_arming (scope, ref_id, armed_at, armed_by) VALUES ('target', ?, 'x', 'cli')`, stuck)
	require.NotZero(t, idle)
	require.NoError(t, d.Close())

	var n atomic.Int64
	pool := sql.OpenDB(countingConnector{&sqlcipher.Connector{Path: "file:" + path, Params: "mode=rw"}, &n})
	defer pool.Close()
	counted := &db.DB{DB: pool}
	require.NoError(t, pool.Ping())
	n.Store(0)
	rows, err := GoalBoard(context.Background(), counted, wb)
	require.NoError(t, err)
	assert.EqualValues(t, 1, n.Load())
	assert.Equal(t, []GoalRow{
		{TargetID: working, Goal: "ship it", Revision: 1, Met: 1, Total: 3, State: "working", Sessions: []int64{s1, s2}},
		{TargetID: stuck, Goal: "ship it", Revision: 1, Total: 1, State: "stuck", Sessions: []int64{under}},
		{TargetID: reached, Goal: "ship it", Revision: 1, Total: 1, State: "goal_reached", Sessions: []int64{}},
	}, rows)

	// Three failed judge runs are stuck too; Watchman not on (or still
	// learning) is learning.
	exec(t, counted, `UPDATE watchman_goals SET judge_failures = 3 WHERE target_id = ?`, working)
	rows, err = GoalBoard(context.Background(), counted, wb)
	require.NoError(t, err)
	assert.Equal(t, "stuck", rows[0].State)
	rows, err = GoalBoard(context.Background(), counted, other)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "learning", rows[0].State)
}
