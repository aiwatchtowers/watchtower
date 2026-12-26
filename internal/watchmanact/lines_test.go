package watchmanact

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/watchmanblock"
)

func (e *stallEnv) storeLine(line string, at time.Time) {
	e.t.Helper()
	e.must(e.db.WithTx(func(tx *sql.Tx) error { return e.db.AddWatchmanLineTx(tx, e.session, e.target, line, at) }))
}

// lineRow is the newest line's delivery, and whether it still waits.
func (e *stallEnv) lineRow() (delivery string, waits bool) {
	e.t.Helper()
	e.must(e.db.QueryRow(`SELECT delivery, delivered_at IS NULL FROM watchman_lines ORDER BY id DESC LIMIT 1`).Scan(&delivery, &waits))
	return delivery, waits
}

// "Go on" says nothing to an agent whose task is held again since; what the
// owner did, cannot do or wrote beside it still does.
func TestGoOnLine_OverUnderANewBlock(t *testing.T) {
	for name, c := range map[string]struct {
		verb BlockVerb
		note string
		over bool
	}{
		"unblock":             {BlockUnblock, "", true},
		"go on":               {BlockGoOn, "", true},
		"unblock with a note": {BlockUnblock, "Use the test account.", false},
		"go on with a note":   {BlockGoOn, "Use the test account.", false},
		"done":                {BlockDone, "", false},
		"cannot":              {BlockCant, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			d := db.OpenTestDB(t)
			res, err := d.Exec(`INSERT INTO targets (text, status, period_start, period_end) VALUES ('A task', 'in_progress', '2026-12-25', '2026-12-25')`)
			require.NoError(t, err)
			task, err := res.LastInsertId()
			require.NoError(t, err)
			at := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
			line := c.verb.line(task, watchmanblock.Block{Row: watchmanblock.RowStep, Lines: []string{"Sign in"}}, c.note)
			require.NoError(t, d.WithTx(func(tx *sql.Tx) error { return d.AddWatchmanLineTx(tx, 0, task, line, at) }))
			over := func() bool {
				lines, err := d.WaitingWatchmanLines(context.Background(), at, at)
				require.NoError(t, err)
				require.Len(t, lines, 1)
				return lines[0].Over
			}
			block := func(b *db.TargetBlock) {
				require.NoError(t, d.WithTx(func(tx *sql.Tx) error { return d.SetTargetBlockTx(tx, task, b) }))
			}
			assert.False(t, over(), "the task is free")
			block(&db.TargetBlock{Who: "owner", Step: "Pay the invoice", At: &at})
			assert.False(t, over(), "not a newer one")
			later := at.Add(time.Minute)
			block(&db.TargetBlock{Who: "owner", Step: "Pay the invoice", At: &later})
			assert.Equal(t, c.over, over())
			block(nil)
			_, err = d.Exec(`UPDATE targets SET status = 'blocked' WHERE id = ?`, task)
			require.NoError(t, err)
			_, err = d.Exec(`INSERT INTO target_status_history (target_id, from_status, to_status, changed_at, actor) VALUES (?, 'in_progress', 'blocked', ?, 'agent')`,
				task, later.Format(time.RFC3339))
			require.NoError(t, err)
			assert.Equal(t, c.over, over(), "blocked with no step")
		})
	}
}

func TestDeliverLines(t *testing.T) {
	ctx := context.Background()
	const line = "The owner did it: Sign in. Go on with #7."
	waiting := func(t *testing.T) *stallEnv {
		e := newStallEnv(t)
		e.stop(stallT0)
		e.storeLine(line, stallT0)
		return e
	}
	t.Run("once", func(t *testing.T) {
		e := waiting(t)
		e.storeLine("second", stallT0)
		for range 3 {
			e.twin.DeliverLines(ctx)
		}
		assert.Equal(t, []string{line, "second"}, e.port.delivered())
		delivery, waits := e.lineRow()
		assert.Equal(t, askanswer.DeliverySubmitted, delivery)
		assert.False(t, waits)
	})
	t.Run("a session that is not handed over", func(t *testing.T) {
		e := waiting(t)
		_, err := e.db.DeleteWatchmanArming("session", e.session)
		e.must(err)
		e.twin.DeliverLines(ctx)
		assert.Equal(t, []string{line}, e.port.delivered())
	})
	t.Run("kept until the session runs, over a restart of the daemon", func(t *testing.T) {
		e := waiting(t)
		e.port.live[e.session] = false
		e.twin.DeliverLines(ctx)
		assert.Empty(t, e.port.delivered())
		_, waits := e.lineRow()
		assert.True(t, waits)

		e.answerer = askanswer.New(askanswer.Deps{DB: e.db, Sessions: e.port, Clock: e.clock})
		e.twin = e.newTwin()
		e.now = stallT0.Add(8 * time.Hour)
		e.port.live[e.session], e.port.startedAt = true, stallT0.Add(7*time.Hour)
		e.twin.DeliverLines(ctx)
		e.twin.DeliverLines(ctx)
		assert.Equal(t, []string{line}, e.port.delivered())
	})
	t.Run("a permission prompt holds the session's lines, in the database alone", func(t *testing.T) {
		e := waiting(t)
		e.storeLine("second", stallT0)
		e.state("approval", stallT0)
		e.twin.DeliverLines(ctx)
		assert.Empty(t, e.port.delivered())
		e.stop(stallT0.Add(time.Minute))
		e.answerer.DeliverHeld(ctx)
		assert.Empty(t, e.port.delivered(), "nothing is kept in memory")
		e.twin.DeliverLines(ctx)
		assert.Equal(t, []string{line, "second"}, e.port.delivered())
	})
	t.Run("an unsure one is not typed again", func(t *testing.T) {
		e := waiting(t)
		e.port.set("", errors.New("the connection was lost"))
		e.twin.DeliverLines(ctx)
		e.port.set("", nil)
		e.twin.DeliverLines(ctx)
		assert.Len(t, e.port.delivered(), 1)
		delivery, waits := e.lineRow()
		assert.Equal(t, "unsure", delivery)
		assert.False(t, waits)
	})
	t.Run("one surely not typed is typed later", func(t *testing.T) {
		for _, set := range []func(*stallPort){
			func(p *stallPort) { p.set("", askanswer.ErrDeliverNotSent) },
			func(p *stallPort) { p.set(askanswer.DeliverHeld, nil) },
			func(p *stallPort) { p.set(askanswer.DeliverNoSession, nil) },
		} {
			e := waiting(t)
			set(e.port)
			e.twin.DeliverLines(ctx)
			_, waits := e.lineRow()
			assert.True(t, waits)
			e.port.set("", nil)
			e.twin.DeliverLines(ctx)
			_, waits = e.lineRow()
			assert.False(t, waits)
			assert.Len(t, e.port.delivered(), 2)
		}
	})
	t.Run("a session that cannot take a paste gets it at its next start", func(t *testing.T) {
		e := waiting(t)
		copied := 0
		e.answerer.SetHooks(askanswer.Hooks{NoPasteMode: func(string) string { copied++; return "copied" }})
		e.port.set(askanswer.DeliverNoPasteMode, nil)
		for range 3 {
			e.twin.DeliverLines(ctx)
		}
		assert.Len(t, e.port.delivered(), 1, "one try for a run")
		assert.Zero(t, copied, "the owner's clipboard is his")
		_, waits := e.lineRow()
		assert.True(t, waits)
		e.port.set("", nil)
		e.port.run = 2
		e.twin.DeliverLines(ctx)
		_, waits = e.lineRow()
		assert.False(t, waits)
		assert.Len(t, e.port.delivered(), 2)
	})
	t.Run("and in that run again after a while, noted once", func(t *testing.T) {
		var out strings.Builder
		log.SetOutput(&out)
		defer log.SetOutput(os.Stderr)
		e := waiting(t)
		e.port.set(askanswer.DeliverNoPasteMode, nil)
		e.twin.DeliverLines(ctx)
		e.now = e.now.Add(5*time.Minute - time.Second)
		e.twin.DeliverLines(ctx)
		assert.Len(t, e.port.delivered(), 1)
		e.now = e.now.Add(time.Second)
		e.twin.DeliverLines(ctx)
		assert.Len(t, e.port.delivered(), 2)
		assert.Equal(t, 1, strings.Count(out.String(), "cannot take a line"), out.String())
		e.port.set("", nil) // one moment with paste mode off
		e.now = e.now.Add(5 * time.Minute)
		e.twin.DeliverLines(ctx)
		_, waits := e.lineRow()
		assert.False(t, waits)
	})
	t.Run("marked before it is typed", func(t *testing.T) {
		e := waiting(t)
		_, err := e.db.Exec(`CREATE TRIGGER no_mark BEFORE UPDATE ON watchman_lines BEGIN SELECT RAISE(ABORT, 'the disk is full'); END`)
		e.must(err)
		e.twin.DeliverLines(ctx)
		assert.Empty(t, e.port.delivered())
	})
	second := func(e *stallEnv) int64 {
		res, err := e.db.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id, target_id)
			VALUES (?, 'claude', 'Second', '/tmp/acme', 'uuid2', ?)`, e.wb, e.target)
		e.must(err)
		id, err := res.LastInsertId()
		e.must(err)
		return id
	}
	runs := func(e *stallEnv, session int64) {
		e.port.live[e.session] = false
		e.port.live[session] = true
		_, err := e.db.Exec(`UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = ? WHERE id = ?`, db.AgentStateStamp(stallT0), session)
		e.must(err)
	}
	t.Run("the task's session that runs gets it", func(t *testing.T) {
		e := waiting(t)
		e.storeLine(db.WatchmanAllowedLine+"x", stallT0)
		e.must(e.db.WithTx(func(tx *sql.Tx) error {
			_, err := tx.Exec(`INSERT INTO watchman_lines (target_id, line, created_at) VALUES (?, 'nobody was left', ?)`, e.target, stallT0.Format(time.RFC3339))
			return err
		}))
		other := second(e)
		runs(e, other)
		e.twin.DeliverLines(ctx)
		e.twin.DeliverLines(ctx)
		assert.Equal(t, []string{line, "nobody was left"}, e.port.delivered(), "the pass belongs to the stopped session")
		var reader int64
		e.must(e.db.QueryRow(`SELECT session_id FROM watchman_lines ORDER BY id LIMIT 1`).Scan(&reader))
		assert.Equal(t, other, reader)
	})
	t.Run("not a session of another task", func(t *testing.T) {
		e := waiting(t)
		other := second(e)
		_, err := e.db.Exec(`UPDATE terminal_sessions SET target_id = NULL WHERE id = ?`, other)
		e.must(err)
		runs(e, other)
		e.twin.DeliverLines(ctx)
		assert.Empty(t, e.port.delivered())
	})
	const again = "If you have not seen this yet: " + line
	died := func(e *stallEnv) { // the daemon marked the line and was gone
		_, err := e.db.Exec(`UPDATE watchman_lines SET delivery = 'sending', delivered_at = ?`, e.clock().UTC().Format(time.RFC3339))
		e.must(err)
	}
	t.Run("marked and never heard of again: once more", func(t *testing.T) {
		for _, restart := range []bool{true, false} {
			e := waiting(t)
			e.twin.DeliverLines(ctx)
			died(e)
			if restart {
				e.twin = e.newTwin()
			} else {
				e.now = e.now.Add(2*time.Minute - time.Second)
				e.twin.DeliverLines(ctx)
				assert.Equal(t, []string{line}, e.port.delivered(), "not yet")
				e.now = e.now.Add(time.Second)
			}
			e.twin.DeliverLines(ctx)
			assert.Equal(t, []string{line, again}, e.port.delivered())
			e.twin = e.newTwin()
			e.now = e.now.Add(time.Hour)
			e.twin.DeliverLines(ctx)
			assert.Len(t, e.port.delivered(), 2)
		}
	})
	t.Run("taken for a new session whose start died", func(t *testing.T) {
		e := waiting(t)
		_, err := e.db.TakeTargetLines(ctx, e.target, func(int64) bool { return false }, e.now)
		e.must(err)
		e.twin = e.newTwin() // the start may be another process's: a restart here says nothing about it
		e.twin.DeliverLines(ctx)
		e.now = e.now.Add(2*time.Minute - time.Second)
		e.twin.DeliverLines(ctx)
		assert.Empty(t, e.port.delivered())
		e.now = e.now.Add(time.Second)
		e.twin.DeliverLines(ctx)
		e.twin.DeliverLines(ctx)
		assert.Equal(t, []string{again}, e.port.delivered())
	})
	t.Run("not when the next start took it meanwhile", func(t *testing.T) {
		e := waiting(t)
		none := func(int64) bool { return false }
		_, err := e.db.TakeTargetLines(ctx, e.target, none, e.now)
		e.must(err)
		e.now = e.now.Add(db.WatchmanOpeningLostAfter)
		read, err := e.db.WaitingWatchmanLines(ctx, e.now, e.now)
		e.must(err)
		require.Len(t, read, 1)
		taken, err := e.db.TakeTargetLines(ctx, e.target, none, e.now)
		e.must(err)
		require.Len(t, taken, 1)
		marked, err := e.db.MarkWatchmanLine(read[0], e.now)
		e.must(err)
		assert.False(t, marked)
	})
	t.Run("and never a third time", func(t *testing.T) {
		e := waiting(t)
		died(e)
		e.port.live[e.session] = false
		e.twin = e.newTwin()
		e.twin.DeliverLines(ctx)
		assert.Empty(t, e.port.delivered())
		e.port.live[e.session] = true
		e.now = e.now.Add(2 * time.Minute)
		e.port.set("", askanswer.ErrDeliverNotSent)
		e.twin.DeliverLines(ctx) // surely not typed: it is still owed
		e.port.set("", nil)
		_, err := e.db.Exec(`CREATE TRIGGER no_note BEFORE UPDATE ON watchman_lines WHEN NEW.delivery = 'submitted' BEGIN SELECT RAISE(ABORT, 'the disk is full'); END`)
		e.must(err)
		for range 3 { // typed, and how it went cannot be stored
			e.now = e.now.Add(3 * time.Minute)
			e.twin = e.newTwin()
			e.twin.DeliverLines(ctx)
		}
		assert.Equal(t, []string{again, again}, e.port.delivered())
	})
	t.Run("a failed unmark", func(t *testing.T) {
		e := waiting(t)
		_, err := e.db.Exec(`CREATE TRIGGER no_unmark BEFORE UPDATE ON watchman_lines WHEN NEW.delivered_at IS NULL BEGIN SELECT RAISE(ABORT, 'the disk is full'); END`)
		e.must(err)
		e.port.set("", askanswer.ErrDeliverNotSent)
		e.twin.DeliverLines(ctx)
		e.port.set("", nil)
		e.twin.DeliverLines(ctx)
		assert.Len(t, e.port.delivered(), 1)
		e.now = e.now.Add(2 * time.Minute)
		e.twin.DeliverLines(ctx)
		assert.Equal(t, []string{line, again}, e.port.delivered())
	})
	t.Run("what nobody needs to read any more", func(t *testing.T) {
		e := newStallEnv(t)
		e.stop(stallT0)
		block := func(actor, to string) {
			_, err := e.db.Exec(`UPDATE targets SET status_actor = ?, status = ? WHERE id = ?`, actor, to, e.target)
			e.must(err)
		}
		press := func(verb BlockVerb) {
			_, err := PressBlock(ctx, e.db, func(string) error { return nil }, verb, e.target, "", "", time.Now)
			e.must(err)
		}
		e.port.live[e.session] = false
		block("agent", "blocked")
		press(BlockAsk)
		press(BlockUnblock)
		e.port.live[e.session] = true
		e.now = time.Now()
		e.stop(e.now)
		e.twin.DeliverLines(ctx)
		require.Len(t, e.port.delivered(), 1)
		assert.Contains(t, e.port.delivered()[0], "The owner unblocked", "the question is answered")

		e.port.live[e.session] = false
		block("agent", "blocked")
		press(BlockUnblock)
		block("agent", "done")
		e.port.live[e.session] = true
		e.twin.DeliverLines(ctx)
		assert.Len(t, e.port.delivered(), 1, "the task is closed")
		_, waits := e.lineRow()
		assert.False(t, waits)
	})
	t.Run("an allow that ran out is not told", func(t *testing.T) {
		e := newStallEnv(t)
		e.stop(stallT0)
		e.storeLine(db.WatchmanAllowedLine+"x", stallT0.Add(-db.GuardPassFor-time.Second))
		e.twin.DeliverLines(ctx)
		assert.Empty(t, e.port.delivered())
		_, waits := e.lineRow()
		assert.False(t, waits)
		e.storeLine(db.WatchmanAllowedLine+"y", stallT0.Add(-db.GuardPassFor/2))
		e.twin.DeliverLines(ctx)
		assert.Equal(t, []string{db.WatchmanAllowedLine + "y"}, e.port.delivered())
	})
}
