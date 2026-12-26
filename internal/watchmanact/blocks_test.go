package watchmanact

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/watchmanblock"
)

// blocksEnv is stallEnv at the time of the database's own stamps (a status
// change is recorded by a trigger), its session on the task e.target.
type blocksEnv struct {
	*stallEnv
	t0 time.Time
}

func newBlocksEnv(t *testing.T) *blocksEnv {
	e := &blocksEnv{newStallEnv(t), time.Now().UTC().Truncate(time.Second)}
	e.now = e.t0
	e.stop(e.t0)
	e.exec(`UPDATE targets SET status = 'in_progress', branch = 'feature/x' WHERE id = ?`, e.target)
	return e
}

func (e *blocksEnv) exec(query string, args ...any) int64 {
	e.t.Helper()
	res, err := e.db.Exec(query, args...)
	e.must(err)
	id, err := res.LastInsertId()
	e.must(err)
	return id
}

func (e *blocksEnv) task(text string, parent int64) int64 {
	e.t.Helper()
	return e.exec(`INSERT INTO targets (text, level, custom_label, period_start, period_end, source_type, project_id, parent_id, status)
		VALUES (?, 'custom', 'project', '2026-11-21', '2026-11-21', 'chat', ?, NULLIF(?, 0), 'in_progress')`, text, e.wb, parent)
}

// block is actor's move of task to blocked at at, with step unless it is nil.
func (e *blocksEnv) block(task int64, actor string, at time.Time, step *db.TargetBlock) {
	e.t.Helper()
	e.exec(`UPDATE targets SET status_actor = ?, status = 'blocked' WHERE id = ?`, actor, task)
	e.exec(`UPDATE target_status_history SET changed_at = ? WHERE id = (SELECT MAX(id) FROM target_status_history WHERE target_id = ?)`, at.Format(time.RFC3339), task)
	e.step(task, at, step)
}

func (e *blocksEnv) step(task int64, at time.Time, step *db.TargetBlock) {
	e.t.Helper()
	if step != nil {
		step.At = &at
		e.must(e.db.WithTx(func(tx *sql.Tx) error { return e.db.SetTargetBlockTx(tx, task, step) }))
	}
}

func (e *blocksEnv) status(task int64) (s string) {
	e.t.Helper()
	e.must(e.db.QueryRow(`SELECT status FROM targets WHERE id = ?`, task).Scan(&s))
	return s
}

func (e *blocksEnv) blockedAt(task int64) (at string) {
	e.t.Helper()
	e.must(e.db.QueryRow(`SELECT COALESCE(blocked_at, '') FROM targets WHERE id = ?`, task).Scan(&at))
	return at
}

// owner is the stamp of task, "" for none, and its text.
func (e *blocksEnv) owner(task int64) (at, text string) {
	e.t.Helper()
	e.must(e.db.QueryRow(`SELECT COALESCE(needs_owner_at, ''), needs_owner_text FROM targets WHERE id = ?`, task).Scan(&at, &text))
	return at, text
}

func (e *blocksEnv) held(task int64) watchmanblock.Block {
	e.t.Helper()
	tx, err := e.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	e.must(err)
	defer func() { _ = tx.Rollback() }()
	b, held, err := blockNow(context.Background(), tx, task, e.clock())
	e.must(err)
	require.True(e.t, held, "nothing holds the task")
	return b
}

// pass is one pass after since t0; it returns the lines typed by it.
func (e *blocksEnv) pass(after time.Duration) []string {
	e.t.Helper()
	e.mu.Lock()
	e.now = e.t0.Add(after)
	e.mu.Unlock()
	n := len(e.port.delivered())
	e.twin.CheckBlocks(context.Background())
	return e.port.delivered()[n:]
}

func (e *blocksEnv) disarm() {
	e.t.Helper()
	_, err := e.db.DeleteWatchmanArming("session", e.session)
	e.must(err)
}

func (e *blocksEnv) hideBlocked() {
	e.t.Helper()
	def, err := e.db.GetBoardColumns(e.wb)
	e.must(err)
	def.Hidden = []string{"blocked"}
	_, err = e.db.ReplaceBoardColumns(e.wb, def)
	e.must(err)
}

func waitFor(on int64) *db.TargetBlock {
	return &db.TargetBlock{Who: "task", On: on, Step: "Wait for the checklist", Why: "It names the version."}
}

const wayOut = "rm -r /elsewhere/trial-export"

// stopped parks a stopped command of the session at at.
func (e *blocksEnv) stopped(task int64, command string, at time.Time) int64 {
	e.t.Helper()
	e.must(e.db.ParkWatchmanGuard(db.WatchmanItem{WorkbenchID: e.wb, SessionID: e.session, TargetID: task,
		Question: "delete_outside — Bash: " + command, ParkReason: "delete_outside", GuardKey: "key " + command, GuardText: command, GuardBranch: "feature/x"}, at))
	var id int64
	e.must(e.db.QueryRow(`SELECT MAX(id) FROM watchman_items`).Scan(&id))
	return id
}

// allowed is the owner's yes to the stop, its line typed at once.
func (e *blocksEnv) allowed(stop int64, at time.Time) {
	e.t.Helper()
	res, err := allowStop(context.Background(), e.db, nil, stop, at)
	e.must(err)
	require.False(e.t, res.Settled)
	e.exec(`UPDATE watchman_lines SET delivered_at = ?, delivery = 'submitted' WHERE delivered_at IS NULL`, at.Format(time.RFC3339))
}

// ask is an open ask on the task.
func (e *blocksEnv) ask() int64 {
	e.t.Helper()
	return e.exec(`INSERT INTO owner_asks (project_id, target_id, kind, title, status, answer) VALUES (?, ?, 'question', 'Which folder?', 'open', '')`, e.wb, e.target)
}

func (e *blocksEnv) answer(ask int64, status string, at time.Time) {
	e.t.Helper()
	e.exec(`UPDATE owner_asks SET status = ?, answer = '{}', answered_at = ? WHERE id = ?`, status, at.Format(time.RFC3339), ask)
}

// noPaste makes the session refuse pastes; it returns how many lines went to
// the clipboard.
func (e *blocksEnv) noPaste() *int {
	copied := 0
	e.answerer.SetHooks(askanswer.Hooks{NoPasteMode: func(string) string { copied++; return "copied" }})
	e.port.set(askanswer.DeliverNoPasteMode, nil)
	return &copied
}

// also puts the session on task too.
func (e *blocksEnv) also(task int64) {
	e.t.Helper()
	e.exec(`INSERT INTO terminal_session_targets (session_id, target_id, first_at, last_at, status_at) VALUES (?, ?, 'x', 'x', 'x')`, e.session, task)
}

func (e *blocksEnv) inJournal(stop int64) (waits bool) {
	e.t.Helper()
	e.must(e.db.QueryRow(`SELECT `+db.WatchmanWaitingClause+` FROM watchman_items WHERE id = ?`, stop).Scan(&waits))
	return waits
}

func TestCheckBlocks_AwaitedTask(t *testing.T) {
	t.Run("merged", func(t *testing.T) {
		e := newBlocksEnv(t)
		other := e.task("Release checklist", 0)
		e.exec(`UPDATE targets SET status = 'in_review' WHERE id = ?`, e.target)
		e.block(e.target, "agent", e.t0, waitFor(other))
		assert.Empty(t, e.pass(time.Minute), "it waits")
		e.exec(`UPDATE targets SET status = 'done' WHERE id = ?`, other)
		assert.Equal(t, []string{fmt.Sprintf("Watchman: #%d is finished. Go on with #%d.", other, e.target)}, e.pass(2*time.Minute))
		assert.Equal(t, "in_review", e.status(e.target), "the stage it was blocked in")
		var actor string
		e.must(e.db.QueryRow(`SELECT actor FROM target_status_history WHERE target_id = ? ORDER BY id DESC LIMIT 1`, e.target).Scan(&actor))
		assert.Equal(t, db.ActorSystem, actor)
		assert.Empty(t, e.pass(3*time.Minute))
	})
	t.Run("dismissed or deleted", func(t *testing.T) {
		for _, gone := range []string{`UPDATE targets SET status = 'dismissed' WHERE id = ?`, `DELETE FROM targets WHERE id = ?`} {
			e := newBlocksEnv(t)
			other := e.task("Release checklist", 0)
			e.block(e.target, "agent", e.t0.Add(-time.Hour), waitFor(other))
			e.exec(gone, other)
			assert.Equal(t, []string{fmt.Sprintf("Watchman: #%d, the task #%d waits for, is gone. Go on with #%d, or name a new step with update_target.", other, e.target, e.target)},
				e.pass(time.Minute))
			assert.Equal(t, "blocked", e.status(e.target))
			b := e.held(e.target)
			assert.Equal(t, watchmanblock.RowNoWords, b.Row)
			assert.False(t, b.NeedsOwner)
			at, _ := e.owner(e.target)
			assert.Empty(t, at)
			assert.Empty(t, e.pass(30*time.Minute), "told once")
			assert.Empty(t, e.pass(time.Minute+BlockAnswerWait))
			_, text := e.owner(e.target)
			assert.Equal(t, "The agent cannot say what it needs. What should it do?", text)
		}
	})
	t.Run("dismissed while the agent cannot take a line", func(t *testing.T) {
		e := newBlocksEnv(t)
		other := e.task("Release checklist", 0)
		e.block(e.target, "agent", e.t0.Add(-time.Hour), waitFor(other))
		e.exec(`UPDATE targets SET status = 'dismissed' WHERE id = ?`, other)
		e.state("approval", e.t0)
		assert.Empty(t, e.pass(5*time.Minute))
		at, _ := e.owner(e.target)
		assert.Empty(t, at, "Watchman has ten minutes from then to tell the agent")
		assert.Empty(t, e.pass(watchmanblock.AskWait+time.Minute))
		_, text := e.owner(e.target)
		assert.Equal(t, fmt.Sprintf("#%d, the task it waits for, is gone.", other), text)
	})
	t.Run("the agent cannot take a line now", func(t *testing.T) {
		e := newBlocksEnv(t)
		other := e.task("Release checklist", 0)
		e.block(e.target, "agent", e.t0, waitFor(other))
		e.exec(`UPDATE targets SET status = 'done' WHERE id = ?`, other)
		e.state("approval", e.t0)
		assert.Empty(t, e.pass(time.Minute))
		assert.Equal(t, "blocked", e.status(e.target), "it ends with its line")
		e.port.live[e.session] = false
		e.stop(e.t0)
		assert.Empty(t, e.pass(2*time.Minute))
		assert.Equal(t, "blocked", e.status(e.target))
		e.port.live[e.session] = true
		assert.Len(t, e.pass(3*time.Minute), 1)
		assert.Equal(t, "in_progress", e.status(e.target))
	})
	t.Run("the line is lost after the block ended", func(t *testing.T) {
		e := newBlocksEnv(t)
		other := e.task("Release checklist", 0)
		e.block(e.target, "agent", e.t0, waitFor(other))
		e.exec(`UPDATE targets SET status = 'done' WHERE id = ?`, other)
		e.port.set(askanswer.DeliverHeld, nil)
		e.pass(time.Minute)
		assert.Equal(t, "in_progress", e.status(e.target))
		e.port.set("", nil)
		n := len(e.port.delivered())
		e.answerer.DeliverHeld(context.Background())
		assert.Len(t, e.port.delivered()[n:], 1, "tried again")
	})
	t.Run("a lost line is dropped once it is stale", func(t *testing.T) {
		for name, change := range map[string]func(*blocksEnv){
			"blocked again": func(e *blocksEnv) {
				e.block(e.target, "agent", e.t0, &db.TargetBlock{Who: "owner", Step: "Sign in", Why: "A login."})
			},
			"finished":   func(e *blocksEnv) { e.exec(`UPDATE targets SET status = 'done' WHERE id = ?`, e.target) },
			"taken back": func(e *blocksEnv) { e.disarm() },
		} {
			e := newBlocksEnv(t)
			other := e.task("Release checklist", 0)
			e.block(e.target, "agent", e.t0, waitFor(other))
			e.exec(`UPDATE targets SET status = 'done' WHERE id = ?`, other)
			e.port.set(askanswer.DeliverHeld, nil)
			e.pass(time.Minute)
			change(e)
			e.port.set("", nil)
			n := len(e.port.delivered())
			e.answerer.DeliverHeld(context.Background())
			assert.Empty(t, e.port.delivered()[n:], name)
		}
	})
	t.Run("a session that cannot take a paste", func(t *testing.T) {
		e := newBlocksEnv(t)
		other := e.task("Release checklist", 0)
		e.block(e.target, "agent", e.t0, waitFor(other))
		e.exec(`UPDATE targets SET status = 'done' WHERE id = ?`, other)
		copied := e.noPaste()
		assert.Len(t, e.pass(time.Minute), 1, "tried once")
		e.answerer.DeliverHeld(context.Background())
		assert.Empty(t, e.pass(2*time.Minute))
		assert.Len(t, e.port.delivered(), 1)
		assert.Zero(t, *copied)
	})
	t.Run("one task's error does not stop the others", func(t *testing.T) {
		e := newBlocksEnv(t)
		other, second := e.task("Release checklist", 0), e.task("Second", 0)
		e.also(second)
		e.block(e.target, "agent", e.t0, waitFor(other))
		e.block(second, "agent", e.t0, waitFor(other))
		e.exec(`UPDATE targets SET status = 'done' WHERE id = ?`, other)
		e.exec(fmt.Sprintf(`CREATE TRIGGER no_write BEFORE UPDATE ON targets WHEN OLD.id = %d BEGIN SELECT RAISE(ABORT, 'the disk is full'); END`, e.target))
		assert.Equal(t, []string{fmt.Sprintf("Watchman: #%d is finished. Go on with #%d.", other, second)}, e.pass(time.Minute))
		assert.Equal(t, "in_progress", e.status(second))

		e.exec(`DROP TRIGGER no_write`)
		e.block(second, "agent", e.t0, waitFor(other))
		e.exec(`UPDATE targets SET blocked_at = 'garbled' WHERE id = ?`, e.target)
		assert.Len(t, e.pass(2*time.Minute), 1, "one that cannot be read")
		assert.Equal(t, "in_progress", e.status(second))
	})
}

func TestCheckBlocks_NobodySaid(t *testing.T) {
	question := func(e *blocksEnv) string {
		return fmt.Sprintf("What must be done to unblock #%d, and by whom? Set it with update_target.", e.target)
	}
	t.Run("asked once, then the owner's", func(t *testing.T) {
		e := newBlocksEnv(t)
		e.block(e.target, "agent", e.t0, nil)
		assert.Equal(t, []string{question(e)}, e.pass(0))
		assert.Empty(t, e.pass(BlockAnswerWait-time.Second))
		at, _ := e.owner(e.target)
		assert.Empty(t, at)
		assert.Empty(t, e.pass(BlockAnswerWait))
		at, text := e.owner(e.target)
		assert.Equal(t, e.t0.Add(BlockAnswerWait).Format(time.RFC3339), at)
		assert.Equal(t, "The agent cannot say what it needs. What should it do?", text)
		assert.Empty(t, e.pass(24*time.Hour))
	})
	t.Run("an answer in between", func(t *testing.T) {
		e := newBlocksEnv(t)
		e.block(e.target, "agent", e.t0, nil)
		assert.Len(t, e.pass(0), 1)
		until := e.t0.Add(48 * time.Hour)
		e.step(e.target, e.t0.Add(5*time.Minute), &db.TargetBlock{Who: "outside", Step: "The vendor sends the key", Why: "No key yet.", Until: &until})
		assert.Empty(t, e.pass(time.Hour))
		at, _ := e.owner(e.target)
		assert.Empty(t, at)
	})
	t.Run("a question surely not typed is asked again", func(t *testing.T) {
		e := newBlocksEnv(t)
		e.block(e.target, "agent", e.t0, nil)
		e.port.set("", askanswer.ErrDeliverNotSent)
		e.pass(0)
		e.port.set("", nil)
		assert.Equal(t, []string{question(e)}, e.pass(time.Minute))
		assert.Empty(t, e.pass(2*time.Minute))
	})
	t.Run("one the session cannot take is final", func(t *testing.T) {
		e := newBlocksEnv(t)
		e.block(e.target, "agent", e.t0, nil)
		copied := e.noPaste()
		assert.Len(t, e.pass(0), 1)
		assert.Empty(t, e.pass(time.Minute))
		assert.Empty(t, e.pass(2*time.Minute))
		assert.Zero(t, *copied)
		e.pass(BlockAnswerWait)
		at, _ := e.owner(e.target)
		assert.NotEmpty(t, at)
	})
	t.Run("one question for a session in a pass", func(t *testing.T) {
		e := newBlocksEnv(t)
		tasks := []int64{e.target, e.task("Second", 0), e.task("Third", 0)}
		for i, id := range tasks {
			if i > 0 {
				e.also(id)
			}
			e.block(id, "agent", e.t0.Add(-48*time.Hour), nil)
		}
		for i, id := range tasks {
			lines := e.pass(time.Duration(i) * time.Minute)
			require.Len(t, lines, 1)
			assert.Contains(t, lines[0], fmt.Sprintf("#%d,", id))
			for _, id := range tasks {
				at, _ := e.owner(id)
				assert.Empty(t, at, "its turn comes")
			}
		}
		for i := range tasks {
			assert.Empty(t, e.pass(BlockAnswerWait+time.Duration(i)*time.Minute))
			for j, id := range tasks {
				at, _ := e.owner(id)
				assert.Equal(t, j <= i, at != "", "30 minutes from its own question")
			}
		}
	})
	t.Run("an unsure one is not", func(t *testing.T) {
		e := newBlocksEnv(t)
		e.block(e.target, "agent", e.t0, nil)
		e.port.set("", fmt.Errorf("the connection was lost"))
		e.pass(0)
		e.port.set("", nil)
		assert.Empty(t, e.pass(time.Minute))
	})
}

func TestCheckBlocks_Outside(t *testing.T) {
	for _, named := range []bool{true, false} {
		t.Run(fmt.Sprintf("until named %v", named), func(t *testing.T) {
			e := newBlocksEnv(t)
			step := &db.TargetBlock{Who: "outside", Step: "The vendor sends the test key", Why: "No key yet."}
			look := OutsideWaitDefault
			if named {
				look = 48 * time.Hour
				until := e.t0.Add(look)
				step.Until = &until
			}
			e.block(e.target, "agent", e.t0, step)
			assert.Empty(t, e.pass(look-time.Second))
			assert.Equal(t, []string{fmt.Sprintf("Watchman: does #%d still wait for this: The vendor sends the test key? If it does, set blocked again with update_target and a new until. "+
				"If the owner must act, name the step he must take. Else go on with #%d.", e.target, e.target)}, e.pass(look))
			assert.Empty(t, e.pass(look+BlockAnswerWait-time.Second))
			at, _ := e.owner(e.target)
			assert.Empty(t, at)
			assert.Empty(t, e.pass(look+BlockAnswerWait))
			at, text := e.owner(e.target)
			assert.NotEmpty(t, at)
			assert.Equal(t, "Is this still waiting? The vendor sends the test key", text)

			_, err := PressBlock(context.Background(), e.db, func(string) error { return nil }, BlockKeep, e.target, "", "", e.clock)
			e.must(err)
			at, _ = e.owner(e.target)
			assert.Empty(t, at)
			assert.Len(t, e.pass(look+BlockAnswerWait+OutsideWaitDefault), 1, "kept waiting: asked again a day later")
		})
	}
}

func TestCheckBlocks_AllowedButNotRun(t *testing.T) {
	const asks = "Delete /elsewhere/trial-export? It is outside the project."
	for _, c := range []struct {
		name   string
		before time.Duration // how long before the press the command was stopped
		hidden bool
		late   time.Duration // how long the daemon was off
	}{
		{name: "fresh"}, {name: "stopped eight hours before", before: 8 * time.Hour}, {name: "blocked is turned off", hidden: true},
		{name: "the daemon was off for the night", late: 9 * time.Hour},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newBlocksEnv(t)
			made := e.t0.Add(-c.before)
			if c.hidden {
				e.hideBlocked()
				e.step(e.target, made, &db.TargetBlock{Who: "owner", Step: "Let me delete it", Why: "It is old."})
			} else {
				e.block(e.target, "agent", made, nil)
			}
			stop := e.stopped(e.target, wayOut, made)
			e.pass(0)
			first, text := e.owner(e.target)
			require.NotEmpty(t, first)
			assert.Equal(t, asks, text)
			pressed := e.held(e.target).Key

			e.allowed(stop, e.t0)
			require.Equal(t, "in_progress", e.status(e.target))
			at, _ := e.owner(e.target)
			require.Empty(t, at)
			assert.False(t, e.inJournal(stop))
			if c.late == 0 {
				assert.Empty(t, e.pass(AllowReminderAfter-time.Second))
				assert.Equal(t, []string{"Watchman: the owner allowed this and you have not run it. Run it within 20 minutes, exactly as before; it runs once: " + wayOut}, e.pass(AllowReminderAfter))
				assert.Empty(t, e.pass(AllowReminderAfter+time.Minute), "once")
				e.twin = e.newTwin()
				assert.Empty(t, e.pass(AllowReminderAfter+2*time.Minute), "a restart does not repeat it")
				assert.Equal(t, "in_progress", e.status(e.target))
			}

			back := 31*time.Minute + c.late
			e.pass(back)
			if c.late != 0 { // the database stamps a status change with its own clock
				e.exec(`UPDATE target_status_history SET changed_at = ? WHERE id = (SELECT MAX(id) FROM target_status_history WHERE target_id = ?)`, e.clock().Format(time.RFC3339), e.target)
			}
			assert.True(t, e.inJournal(stop))
			want := "blocked"
			if c.hidden {
				want = "in_progress"
			}
			assert.Equal(t, want, e.status(e.target))
			b := e.held(e.target)
			assert.Equal(t, watchmanblock.RowStop, b.Row)
			assert.Equal(t, stop, b.ItemID)
			assert.Equal(t, "The agent did not use it in time.", b.Note)
			assert.NotEqual(t, pressed, b.Key, "a press on the card from before does not answer it")
			assert.Equal(t, []watchmanblock.Button{watchmanblock.ButtonAllow, watchmanblock.ButtonDeny}, b.Buttons)
			assert.Empty(t, b.AgentWords, "the agent said nothing")
			var who, step string
			e.must(e.db.QueryRow(`SELECT blocked_who, blocked_step FROM targets WHERE id = ?`, e.target).Scan(&who, &step))
			assert.Equal(t, []string{"owner", asks}, []string{who, step})
			at, text = e.owner(e.target)
			assert.Equal(t, e.t0.Add(back).Format(time.RFC3339), at)
			assert.Equal(t, asks, text)
			assert.Empty(t, e.pass(back+time.Minute))

			e.allowed(stop, e.clock())
			assert.Equal(t, "in_progress", e.status(e.target))
			assert.Len(t, e.pass(back+time.Minute+AllowReminderAfter), 1, "a second yes has its own reminder")
		})
	}
	setup := func(t *testing.T) (*blocksEnv, int64) {
		e := newBlocksEnv(t)
		e.block(e.target, "agent", e.t0, nil)
		stop := e.stopped(e.target, wayOut, e.t0)
		e.allowed(stop, e.t0)
		return e, stop
	}
	t.Run("a task closed meanwhile", func(t *testing.T) {
		for _, status := range []string{"done", "dismissed"} {
			e, stop := setup(t)
			e.exec(`UPDATE targets SET status = ? WHERE id = ?`, status, e.target)
			assert.Empty(t, e.pass(AllowReminderAfter))
			e.pass(31 * time.Minute)
			assert.Equal(t, status, e.status(e.target))
			assert.True(t, e.inJournal(stop))
		}
	})
	t.Run("a stop with no task", func(t *testing.T) {
		e := newBlocksEnv(t)
		stop := e.stopped(e.target, wayOut, e.t0)
		e.allowed(stop, e.t0)
		e.pass(31 * time.Minute)
		assert.True(t, e.inJournal(stop))
		assert.Equal(t, "in_progress", e.status(e.target))
	})
	t.Run("the one of two stops answered first", func(t *testing.T) {
		const second = "rm -r /elsewhere/second"
		for _, answer := range []string{"allow", "deny"} {
			e := newBlocksEnv(t)
			e.block(e.target, "agent", e.t0, nil)
			first, other := e.stopped(e.target, wayOut, e.t0), e.stopped(e.target, second, e.t0)
			e.allowed(first, e.t0)
			require.Equal(t, "blocked", e.status(e.target), "the other one holds it")
			if answer == "allow" {
				e.allowed(other, e.t0)
				_, err := e.db.TakeGuardPass(e.session, []string{"key " + second}, db.GuardByOwner, e.t0.Add(time.Minute))
				e.must(err)
			} else {
				_, err := DenyGuardStop(context.Background(), e.db, func(string) error { return nil }, other, "", "", e.clock)
				e.must(err)
			}
			require.Equal(t, "in_progress", e.status(e.target), answer)
			e.pass(31 * time.Minute)
			assert.True(t, e.inJournal(first), answer)
			assert.Equal(t, "blocked", e.status(e.target), answer)
			assert.Equal(t, first, e.held(e.target).ItemID, answer)
			at, _ := e.owner(e.target)
			assert.NotEmpty(t, at, answer)
		}
	})
	t.Run("the first yes runs out while the second stop holds the task", func(t *testing.T) {
		e := newBlocksEnv(t)
		e.block(e.target, "agent", e.t0, nil)
		first, other := e.stopped(e.target, wayOut, e.t0), e.stopped(e.target, "rm -r /elsewhere/second", e.t0)
		e.allowed(first, e.t0)
		e.pass(time.Minute)
		_, text := e.owner(e.target)
		assert.Equal(t, "Delete /elsewhere/second? It is outside the project.", text)
		e.pass(31 * time.Minute)
		assert.True(t, e.inJournal(first))
		assert.True(t, e.inJournal(other))
		assert.Equal(t, "blocked", e.status(e.target))
		assert.Equal(t, first, e.held(e.target).ItemID, "the newest question")
		at, text := e.owner(e.target)
		assert.Equal(t, e.t0.Add(31*time.Minute).Format(time.RFC3339), at, "the owner is told anew")
		assert.Equal(t, asks, text)
	})
	t.Run("a push that ran used the yes up", func(t *testing.T) {
		for name, urls := range map[string][]string{"every address": {"u"}, "one of two": {"u", "v"}} {
			e := newBlocksEnv(t)
			e.block(e.target, "agent", e.t0, nil)
			stop := e.stopped(e.target, "git push origin main", e.t0)
			push := db.GuardPush{Remote: "origin", URLs: urls, GitDir: "/r/.git", Refs: []db.GuardRef{{Ref: "refs/heads/main", Commit: "aa"}}}
			text, err := push.Encode()
			e.must(err)
			e.exec(`UPDATE watchman_items SET push_refs = ? WHERE id = ?`, text, stop)
			e.allowed(stop, e.t0)
			push.URLs = urls[:1]
			ok, err := e.db.TakePushPass(push, e.t0.Add(time.Minute))
			e.must(err)
			require.True(t, ok)
			assert.Empty(t, e.pass(AllowReminderAfter), name)
			assert.Empty(t, e.pass(31*time.Minute), name)
			assert.False(t, e.inJournal(stop), name)
			assert.Equal(t, "in_progress", e.status(e.target), name)
		}
	})
	t.Run("a hook that took its time just before the end still counts", func(t *testing.T) {
		e, stop := setup(t)
		e.pass(db.GuardPassFor + 9*time.Second)
		assert.False(t, e.inJournal(stop))
		assert.Equal(t, "in_progress", e.status(e.target))
		state, err := e.db.TakeGuardPass(e.session, []string{"key " + wayOut}, db.GuardByOwner, e.t0.Add(db.GuardPassFor-time.Second))
		e.must(err)
		require.True(t, state.Passed)
		e.pass(db.GuardPassFor + time.Minute)
		assert.False(t, e.inJournal(stop))

		e, stop = setup(t)
		e.pass(db.GuardPassFor + 10*time.Second)
		assert.True(t, e.inJournal(stop))
	})
	t.Run("a reminder the session cannot take is final", func(t *testing.T) {
		e, _ := setup(t)
		copied := e.noPaste()
		assert.Len(t, e.pass(AllowReminderAfter), 1)
		assert.Empty(t, e.pass(AllowReminderAfter+time.Minute))
		assert.Zero(t, *copied)
	})
	t.Run("one minute left", func(t *testing.T) {
		e, _ := setup(t)
		lines := e.pass(29 * time.Minute)
		require.Len(t, lines, 1)
		assert.Contains(t, lines[0], "within 1 minute, ")
	})
	t.Run("stops that cannot be read do not stand in the way", func(t *testing.T) {
		e := newBlocksEnv(t)
		wb, err := e.db.CreateWorkbench("other", t.TempDir())
		e.must(err)
		for i := range stopsPerPass {
			e.exec(`INSERT INTO watchman_items (workbench_id, kind, ref_kind, ref_id, question, created_at, guard_key, guard_text, pass_by, pass_until, owner_done_at)
				VALUES (?, 'guard', 'guard', ?, 'q', 'garbled', 'k', 'x', 'owner', ?, ?)`, wb, -1000+i, e.t0.Format(time.RFC3339), e.t0.Add(-time.Hour).Format(time.RFC3339))
		}
		stop := e.stopped(e.target, wayOut, e.t0)
		e.allowed(stop, e.t0)
		e.pass(31 * time.Minute)
		e.pass(32 * time.Minute)
		assert.True(t, e.inJournal(stop))
	})
	t.Run("the stop and its task come back together", func(t *testing.T) {
		e, stop := setup(t)
		e.exec(`CREATE TRIGGER no_block BEFORE UPDATE ON targets WHEN NEW.status = 'blocked' BEGIN SELECT RAISE(ABORT, 'the disk is full'); END`)
		e.pass(31 * time.Minute)
		assert.False(t, e.inJournal(stop), "neither is written")
		e.exec(`DROP TRIGGER no_block`)
		e.pass(32 * time.Minute)
		assert.True(t, e.inJournal(stop))
		assert.Equal(t, "blocked", e.status(e.target))
	})
	t.Run("used in time", func(t *testing.T) {
		e, stop := setup(t)
		_, err := e.db.TakeGuardPass(e.session, []string{"key " + wayOut}, db.GuardByOwner, e.t0.Add(time.Minute))
		e.must(err)
		assert.Empty(t, e.pass(AllowReminderAfter))
		e.pass(31 * time.Minute)
		assert.False(t, e.inJournal(stop))
		assert.Equal(t, "in_progress", e.status(e.target))
	})
	t.Run("a merge names the pinned command", func(t *testing.T) {
		e, stop := setup(t)
		pr := db.GuardPR{Repo: "acme/x", Number: 48, Method: "squash", Head: headOne}
		e.exec(`UPDATE watchman_items SET merge_pr = json_object('repo', ?, 'number', ?, 'method', ?, 'head', ?) WHERE id = ?`, pr.Repo, pr.Number, pr.Method, pr.Head, stop)
		assert.Equal(t, []string{"Watchman: the owner allowed this and you have not run it. Run exactly this within 20 minutes; it runs once: `" + PinnedMerge(pr) + "`"}, e.pass(AllowReminderAfter))
	})
	t.Run("the line about the yes comes first", func(t *testing.T) {
		e, _ := setup(t)
		e.exec(`UPDATE watchman_lines SET delivered_at = NULL, delivery = ''`)
		assert.Empty(t, e.pass(AllowReminderAfter))
		e.exec(`UPDATE watchman_lines SET delivered_at = ?, delivery = 'submitted'`, e.t0.Add(AllowReminderAfter).Format(time.RFC3339))
		assert.Empty(t, e.pass(AllowReminderAfter+time.Minute))
		assert.Len(t, e.pass(2*AllowReminderAfter), 1)
	})
	t.Run("the agent ended its step itself: no pass", func(t *testing.T) {
		e := newBlocksEnv(t)
		stop := e.stopped(e.target, wayOut, e.t0)
		e.exec(`UPDATE watchman_items SET guard_task = ? WHERE id = ?`, e.target, stop)
		assert.Empty(t, e.pass(AllowReminderAfter))
		assert.Empty(t, e.pass(time.Hour))
		assert.Equal(t, "in_progress", e.status(e.target))
		assert.True(t, e.inJournal(stop))
	})
	t.Run("the agent named another step since", func(t *testing.T) {
		e, stop := setup(t)
		e.block(e.target, "agent", e.t0.Add(5*time.Minute), &db.TargetBlock{Who: "owner", Step: "Sign in", Why: "A login."})
		e.pass(6 * time.Minute)
		first, _ := e.owner(e.target)
		require.NotEmpty(t, first)
		e.pass(31 * time.Minute)
		assert.Equal(t, stop, e.held(e.target).ItemID)
		var step string
		e.must(e.db.QueryRow(`SELECT blocked_step FROM targets WHERE id = ?`, e.target).Scan(&step))
		assert.Equal(t, "Sign in", step, "the agent's own step stays")
		at, text := e.owner(e.target)
		assert.NotEqual(t, first, at)
		assert.Equal(t, asks, text)
	})
}

// WATCHMAN-04: nothing is typed into a session that is not handed over, and
// its tasks keep their status.
func TestCheckBlocks_NotArmed(t *testing.T) {
	t.Run("no line and no status change", func(t *testing.T) {
		until := func(e *blocksEnv) *db.TargetBlock {
			at := e.t0.Add(time.Minute)
			return &db.TargetBlock{Who: "outside", Step: "The vendor answers", Why: "x", Until: &at}
		}
		for name, step := range map[string]func(*blocksEnv) *db.TargetBlock{
			"awaited": func(e *blocksEnv) *db.TargetBlock {
				other := e.task("Release checklist", 0)
				e.exec(`UPDATE targets SET status = 'done' WHERE id = ?`, other)
				return waitFor(other)
			},
			"gone":    func(*blocksEnv) *db.TargetBlock { return waitFor(9999) },
			"nobody":  func(*blocksEnv) *db.TargetBlock { return nil },
			"outside": until,
		} {
			e := newBlocksEnv(t)
			e.disarm()
			e.block(e.target, "agent", e.t0, step(e))
			assert.Empty(t, e.pass(time.Hour), name)
			assert.Equal(t, "blocked", e.status(e.target), name)
			at, _ := e.owner(e.target)
			assert.NotEmpty(t, at, "%s: the owner has the button instead", name)
		}
	})
	t.Run("an unused yes only returns to the journal", func(t *testing.T) {
		e := newBlocksEnv(t)
		e.block(e.target, "agent", e.t0, nil)
		stop := e.stopped(e.target, wayOut, e.t0)
		e.allowed(stop, e.t0)
		e.disarm()
		assert.Empty(t, e.pass(AllowReminderAfter))
		assert.Empty(t, e.pass(31*time.Minute))
		assert.Equal(t, "in_progress", e.status(e.target))
		assert.True(t, e.inJournal(stop))
	})
	t.Run("taken back right before the line", func(t *testing.T) {
		e := newBlocksEnv(t)
		e.block(e.target, "agent", e.t0, nil)
		e.port.onLive = e.disarm
		assert.Empty(t, e.pass(time.Minute))
		var asked sql.NullString
		e.must(e.db.QueryRow(`SELECT blocked_asked_at FROM targets WHERE id = ?`, e.target).Scan(&asked))
		assert.False(t, asked.Valid)
	})
	t.Run("the owner's hold", func(t *testing.T) {
		e := newBlocksEnv(t)
		e.block(e.target, "owner", e.t0, nil)
		assert.Empty(t, e.pass(time.Hour))
		assert.Empty(t, e.pass(48*time.Hour))
		assert.Equal(t, "blocked", e.status(e.target))
		at, _ := e.owner(e.target)
		assert.Empty(t, at)
	})
	t.Run("the owner's hold with an agent's step on it", func(t *testing.T) {
		e := newBlocksEnv(t)
		other := e.task("Release checklist", 0)
		e.block(e.target, "owner", e.t0, waitFor(other))
		assert.Empty(t, e.held(e.target).Note, "it does not go on by itself")
		e.exec(`UPDATE targets SET status = 'done' WHERE id = ?`, other)
		assert.Empty(t, e.pass(time.Minute))
		assert.Equal(t, "blocked", e.status(e.target))
		assert.Equal(t, []watchmanblock.Button{watchmanblock.ButtonGoOn}, e.held(e.target).Buttons, "he ends it")

		e.block(e.target, "owner", e.t0, &db.TargetBlock{Who: "outside", Step: "The vendor answers", Why: "x"})
		assert.Empty(t, e.pass(OutsideWaitDefault+time.Minute))
	})
}

func TestCheckBlocks_StampsOnce(t *testing.T) {
	signIn := func(step string) *db.TargetBlock { return &db.TargetBlock{Who: "owner", Step: step, Why: "A login."} }
	t.Run("once for a block, again for a new one", func(t *testing.T) {
		e := newBlocksEnv(t)
		e.block(e.target, "agent", e.t0, signIn("Sign in to the test account"))
		assert.Empty(t, e.pass(0))
		at, text := e.owner(e.target)
		// The Desktop orders these two as they are stored.
		assert.Equal(t, e.t0.UTC().Format("2006-01-02T15:04:05Z"), at)
		assert.Equal(t, at, e.blockedAt(e.target))
		assert.Equal(t, "Sign in to the test account", text)
		e.pass(time.Hour)
		again, _ := e.owner(e.target)
		assert.Equal(t, at, again)
		e.step(e.target, e.t0.Add(time.Hour), signIn("Connect the share"))
		e.pass(2 * time.Hour)
		at, text = e.owner(e.target)
		assert.Equal(t, e.t0.Add(2*time.Hour).Format(time.RFC3339), at)
		assert.Equal(t, "Connect the share", text)
	})
	t.Run("with no secret in the notice", func(t *testing.T) {
		e := newBlocksEnv(t)
		e.block(e.target, "agent", e.t0, signIn("Sign in with password=hunter2secret9"))
		e.pass(0)
		_, text := e.owner(e.target)
		assert.Equal(t, "Sign in with password=[secret]", text)
	})
	t.Run("not for an ask, nor right after its answer", func(t *testing.T) {
		for _, status := range []string{"answered", "delivered"} {
			e := newBlocksEnv(t)
			e.block(e.target, "agent", e.t0, signIn("Sign in"))
			ask := e.ask()
			e.pass(0)
			at, text := e.owner(e.target)
			assert.Empty(t, at)
			assert.Empty(t, text)
			e.answer(ask, status, e.t0.Add(time.Minute))
			assert.Empty(t, e.pass(2*time.Minute))
			assert.Empty(t, e.pass(BlockAnswerWait+time.Minute-time.Second))
			at, _ = e.owner(e.target)
			assert.Empty(t, at, "the agent has the answer to act on")
			b := e.held(e.target)
			assert.Equal(t, []string{"You answered. The agent goes on."}, b.Lines)
			res, err := PressBlock(context.Background(), e.db, func(string) error { return nil }, BlockDone, e.target, "", b.Key, e.clock)
			e.must(err)
			assert.True(t, res.Settled, "the card has no such button")
			e.pass(BlockAnswerWait + time.Minute)
			_, text = e.owner(e.target)
			assert.Equal(t, "Sign in", text)
		}
	})
	t.Run("no question right after an answer", func(t *testing.T) {
		e := newBlocksEnv(t)
		e.block(e.target, "agent", e.t0, nil)
		e.answer(e.ask(), "answered", e.t0.Add(time.Minute))
		assert.Empty(t, e.pass(2*time.Minute))
		assert.Empty(t, e.pass(BlockAnswerWait))
		at, _ := e.owner(e.target)
		assert.Empty(t, at)
		assert.Len(t, e.pass(BlockAnswerWait+time.Minute), 1)
		at, _ = e.owner(e.target)
		assert.Empty(t, at)
	})
	t.Run("an answer from before the block does not delay it", func(t *testing.T) {
		e := newBlocksEnv(t)
		e.answer(e.ask(), "answered", e.t0.Add(-time.Minute))
		e.block(e.target, "agent", e.t0, signIn("Sign in"))
		e.pass(0)
		at, _ := e.owner(e.target)
		assert.NotEmpty(t, at)
	})
	t.Run("an answer does not delay a stopped command", func(t *testing.T) {
		e := newBlocksEnv(t)
		e.block(e.target, "agent", e.t0, nil)
		e.answer(e.ask(), "answered", e.t0.Add(time.Minute))
		e.stopped(e.target, wayOut, e.t0.Add(2*time.Minute))
		e.pass(3 * time.Minute)
		at, _ := e.owner(e.target)
		assert.NotEmpty(t, at)
	})
	// A block from before the update has no step and so no blocked_at; its
	// stamp can be told from a new one by that, asked about first or not.
	t.Run("a block from before the update has no blocked_at under its stamp", func(t *testing.T) {
		for _, armed := range []bool{true, false} {
			e := newBlocksEnv(t)
			if !armed {
				e.disarm()
			}
			e.block(e.target, "agent", e.t0.Add(-48*time.Hour), nil)
			e.pass(0)
			e.pass(BlockAnswerWait)
			at, _ := e.owner(e.target)
			require.NotEmpty(t, at)
			var old, asked bool
			e.must(e.db.QueryRow(`SELECT blocked_at IS NULL, blocked_asked_at IS NOT NULL FROM targets WHERE id = ?`, e.target).Scan(&old, &asked))
			assert.True(t, old)
			assert.Equal(t, armed, asked)
		}
	})
	t.Run("a merge after its pull request was read, or could not be", func(t *testing.T) {
		for set, want := range map[string]string{
			`json_set(merge_pr, '$.head', 'abc', '$.title', 'Export settings')`: `Merge pull request #48, "Export settings"?`,
			`json_set(merge_pr, '$.error', 'GitHub does not answer')`:           "Merge pull request #48?",
			`merge_pr`: "", // read by nobody yet
		} {
			e := newBlocksEnv(t)
			e.block(e.target, "agent", e.t0, nil)
			e.must(e.db.ParkWatchmanGuard(db.WatchmanItem{WorkbenchID: e.wb, SessionID: e.session, TargetID: e.target, Question: "main_ref — Bash: gh pr merge 48", ParkReason: "main_ref",
				GuardKey: "k", GuardText: "gh pr merge 48", GuardBranch: "feature/x", MergePR: &db.GuardPR{Repo: "acme/app", Number: 48}}, e.t0))
			e.pass(0)
			at, _ := e.owner(e.target)
			assert.Empty(t, at, "it is being read")
			e.exec(`UPDATE watchman_items SET merge_pr = ` + set)
			e.pass(time.Minute)
			_, text := e.owner(e.target)
			assert.Equal(t, want, text)
			e.pass(watchmanblock.ReadWait)
			_, text = e.owner(e.target)
			assert.Contains(t, text, "Merge pull request #48", "he has Try again then")
		}
	})
	t.Run("more tasks than one pass takes", func(t *testing.T) {
		e := newBlocksEnv(t)
		for i := range blocksPerPass + 5 {
			e.block(e.task(fmt.Sprintf("task %d", i), 0), "agent", e.t0, signIn("Sign in"))
		}
		stamped := func() (n int) {
			e.must(e.db.QueryRow(`SELECT COUNT(*) FROM targets WHERE needs_owner_at IS NOT NULL`).Scan(&n))
			return n
		}
		e.pass(0)
		assert.Equal(t, blocksPerPass, stamped())
		e.pass(time.Minute)
		assert.Equal(t, blocksPerPass+5, stamped())
	})
}

func TestCheckBlocks_LeavesOnly(t *testing.T) {
	e := newBlocksEnv(t)
	child := e.task("child", e.target)
	e.block(child, "owner", e.t0, nil)
	require.Equal(t, "blocked", e.status(e.target), "from its child")
	assert.Empty(t, e.pass(time.Hour))
	at, _ := e.owner(e.target)
	assert.Empty(t, at)
	assert.Equal(t, "blocked", e.status(e.target))
}

func TestCheckBlocks_BlockedTurnedOff(t *testing.T) {
	e := newBlocksEnv(t)
	e.hideBlocked()
	e.step(e.target, e.t0, &db.TargetBlock{Who: "owner", Step: "Sign in", Why: "A login."})
	e.pass(0)
	_, text := e.owner(e.target)
	assert.Equal(t, "Sign in", text)

	other := e.task("Release checklist", 0)
	e.step(e.target, e.t0, waitFor(other))
	assert.Empty(t, e.pass(time.Minute))
	e.exec(`UPDATE targets SET status = 'done' WHERE id = ?`, other)
	lines := e.pass(2 * time.Minute)
	require.Len(t, lines, 1)
	assert.True(t, strings.Contains(lines[0], "is finished"))
	assert.Equal(t, "in_progress", e.status(e.target))
	var who string
	e.must(e.db.QueryRow(`SELECT blocked_who FROM targets WHERE id = ?`, e.target).Scan(&who))
	assert.Empty(t, who)
}
