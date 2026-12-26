package sessionstart

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmanblock"
)

// What the owner answered while no session could be told opens the task's new
// session, once.
func TestWorkOnIt_CarriesPendingLines(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	tid, other := w.target("Ship the thing"), w.target("Another")
	running, err := Start(ctx, w.deps(), handlers.StartRequest{Workbench: w.wb, Brief: "lead", Place: "folder"})
	require.NoError(t, err)
	w.launched(running.SessionID)
	store := func(session, target int64, line string) {
		require.NoError(t, w.db.WithTx(func(tx *sql.Tx) error { return w.db.AddWatchmanLineTx(tx, session, target, line, time.Now()) }))
	}
	const did = "The owner did it: Sign in. Go on with #7."
	store(0, tid, did)
	store(0, tid, "The owner on #7: Take the next one")
	store(running.SessionID, tid, "for the session that runs")
	store(0, tid, db.WatchmanAllowedLine+"a pass belongs to one session")
	store(0, other, "another task's")
	waiting := func() (n int) {
		require.NoError(t, w.db.QueryRow(`SELECT COUNT(*) FROM watchman_lines WHERE delivered_at IS NULL`).Scan(&n))
		return n
	}

	// A start that does not run leaves them for the next one.
	broken := w.deps()
	broken.Socket = filepath.Join(t.TempDir(), "none.sock")
	_, err = Start(ctx, broken, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), Place: "folder"})
	require.Error(t, err)
	assert.Equal(t, 5, waiting())

	argv := func(r handlers.StartRequest) string {
		r.Workbench, r.Place = w.wb, "folder"
		res, err := Start(ctx, w.deps(), r)
		require.NoError(t, err)
		w.launched(res.SessionID)
		return w.stubFile("argv", res.SessionID)[len("--session-id\n"+w.row(res.SessionID).claudeID+"\n"):]
	}
	assert.Equal(t, WorkOnPrompt(tid, false, true)+"\n\n"+did+"\nThe owner on #7: Take the next one\n\nImages: /u/a.png",
		argv(handlers.StartRequest{Target: ptr(tid), Images: []string{"/u/a.png"}}))
	assert.Equal(t, 3, waiting())
	assert.Equal(t, WorkOnPrompt(tid, false, true), argv(handlers.StartRequest{Target: ptr(tid)}), "once")
	// The line of a session that worked on this target, about a target under it.
	res, err := w.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id, target_id, finished_at) VALUES (?, 'claude', 'Lead', '/tmp/x', 'uuid-lead', ?, '2026-12-01T10:00:00Z')`, w.wb, tid)
	require.NoError(t, err)
	lead, err := res.LastInsertId()
	require.NoError(t, err)
	_, err = w.db.Exec(`INSERT INTO watchman_lines (session_id, target_id, line, created_at) VALUES (?, ?, 'about its part', '2026-12-01T10:00:00Z')`, lead, w.target("A part"))
	require.NoError(t, err)
	assert.Equal(t, WorkOnPrompt(tid, false, true)+"\n\nabout its part", argv(handlers.StartRequest{Target: ptr(tid)}))
	assert.Equal(t, "no task", argv(handlers.StartRequest{Brief: "no task"}))
}

// What the owner pressed on a task whose session has ended is in the next
// session's first message, once.
func TestWorkOnIt_CarriesAPressedAnswer(t *testing.T) {
	ctx := context.Background()
	past := time.Now().Add(-time.Hour)
	step := func(who, text string) *db.TargetBlock {
		return &db.TargetBlock{Who: who, Step: text, Why: "w", At: &past}
	}
	outside := step("outside", "The vendor answers")
	outside.Until = &past
	for name, c := range map[string]struct {
		verb  watchmanact.BlockVerb
		actor string
		step  *db.TargetBlock
		note  string
		want  string // %d is the task
		start bool   // the verb is the one Start the agent again runs first
	}{
		"cannot do the step": {verb: watchmanact.BlockCant, actor: db.ActorAgent, step: step("owner", "Sign in"), note: "Use the test account", want: "The owner cannot do it: Sign in. Use the test account. Find another way."},
		"said what to do":    {verb: watchmanact.BlockSend, actor: db.ActorAgent, note: "Take the next one", want: "The owner on #%d: Take the next one"},
		"ended the wait":     {verb: watchmanact.BlockGoOn, actor: db.ActorAgent, step: outside, want: "The owner says: go on with #%d.", start: true},
		"took his hold off":  {verb: watchmanact.BlockGoOn, actor: db.ActorOwner, want: "The owner says: go on with #%d.", start: true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			tid := w.target("Ship the thing")
			_, err := w.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id, target_id, finished_at)
				VALUES (?, 'claude', 'Ended', '/tmp/x', 'uuid-ended', ?, '2026-12-01T10:00:00Z')`, w.wb, tid)
			require.NoError(t, err)
			_, err = w.db.Exec(`UPDATE targets SET status_actor = ?, status = 'blocked' WHERE id = ?`, c.actor, tid)
			require.NoError(t, err)
			require.NoError(t, w.db.WithTx(func(tx *sql.Tx) error { return w.db.SetTargetBlockTx(tx, tid, c.step) }))
			card := func() (b watchmanblock.Block, held bool) {
				tx, err := w.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
				require.NoError(t, err)
				defer func() { _ = tx.Rollback() }()
				blocks, err := watchmanblock.Load(ctx, tx, []int64{tid}, time.Now())
				require.NoError(t, err)
				b, held = blocks[tid]
				return b, held
			}
			b, held := card()
			require.True(t, held)
			assert.Contains(t, b.Buttons, watchmanblock.ButtonStartAgain)
			if c.start {
				assert.Equal(t, string(c.verb), b.StartVerb)
			}
			res, err := watchmanact.PressBlock(ctx, w.db, func(string) error { return nil }, c.verb, tid, c.note, b.Key, time.Now)
			require.NoError(t, err)
			require.True(t, res.Stored)
			_, held = card()
			assert.False(t, held, "the press ended the block")

			want := c.want
			if strings.Contains(want, "%d") {
				want = fmt.Sprintf(want, tid)
			}
			opens := func() string {
				res, err := Start(ctx, w.deps(), handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), Place: "folder"})
				require.NoError(t, err)
				w.launched(res.SessionID)
				return w.stubFile("argv", res.SessionID)
			}
			assert.Equal(t, 1, strings.Count(opens(), want), want)
			assert.NotContains(t, opens(), want, "once")
		})
	}
}

// A start that died with the lines in hand gave them to nobody: the next one
// has them again, and one that ran keeps them.
func TestWorkOnIt_LinesOfADeadStart(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	tid := w.target("Ship the thing")
	const did = "The owner did it: Sign in."
	require.NoError(t, w.db.WithTx(func(tx *sql.Tx) error { return w.db.AddWatchmanLineTx(tx, 0, tid, did, time.Now()) }))
	died := func(ago time.Duration) {
		_, err := w.db.TakeTargetLines(ctx, tid, func(int64) bool { return false }, time.Now().Add(-ago))
		require.NoError(t, err)
	}
	opens := func() string {
		res, err := Start(ctx, w.deps(), handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), Place: "folder"})
		require.NoError(t, err)
		w.launched(res.SessionID)
		return w.stubFile("argv", res.SessionID)
	}
	died(time.Minute)
	assert.NotContains(t, opens(), did, "that start may still run")
	_, err := w.db.Exec(`UPDATE watchman_lines SET delivered_at = ?`, time.Now().Add(-db.WatchmanOpeningLostAfter).UTC().Format(time.RFC3339))
	require.NoError(t, err)

	broken := w.deps()
	broken.Socket = filepath.Join(t.TempDir(), "none.sock")
	_, err = Start(ctx, broken, handlers.StartRequest{Workbench: w.wb, Target: ptr(tid), Place: "folder"})
	require.Error(t, err)

	assert.Contains(t, opens(), "If you have not seen this yet: "+did)
	_, err = w.db.Exec(`UPDATE watchman_lines SET delivered_at = '2026-12-01T10:00:00Z'`)
	require.NoError(t, err)
	assert.NotContains(t, opens(), did, "that start ran")
	lines, err := w.db.WaitingWatchmanLines(ctx, time.Now(), time.Now())
	require.NoError(t, err)
	assert.Empty(t, lines)
	var delivery string
	var session int64
	require.NoError(t, w.db.QueryRow(`SELECT delivery, session_id FROM watchman_lines`).Scan(&delivery, &session))
	assert.Equal(t, db.WatchmanLineOpened, delivery)
	assert.NotZero(t, session)
}
