package cmd

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/ownerconfirm"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmanblock"
)

// blockBench is an armed session on task, and a second task of its workbench.
type blockBench struct {
	t             *testing.T
	d             *db.DB
	session, task int64
	workbench     int64
}

func newBlockBench(t *testing.T) *blockBench {
	t.Helper()
	b := &blockBench{t: t}
	b.session, _ = guardSession(t, true)
	var path string
	b.d = openAgentsTestMain(t, &path)
	require.NoError(t, b.d.QueryRow(`SELECT project_id FROM terminal_sessions WHERE id = ?`, b.session).Scan(&b.workbench))
	b.task = plainTarget(t, b.workbench)
	b.exec(`UPDATE targets SET branch = 'feature/x', status = 'in_review' WHERE id = ?`, b.task)
	b.exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, b.task, b.session)
	b.running(true)
	return b
}

func (b *blockBench) running(runs bool) {
	prev := watchmanReadsLater
	b.t.Cleanup(func() { watchmanReadsLater = prev })
	watchmanReadsLater = func(_ context.Context, _ *config.Config, readers []int64) (string, error) {
		if runs && slices.Contains(readers, b.session) {
			return "", nil
		}
		return readsWithSession, nil
	}
}

func (b *blockBench) exec(q string, args ...any) {
	b.t.Helper()
	_, err := b.d.Exec(q, args...)
	require.NoError(b.t, err)
}

// block holds the task with step: by its status, or by the step alone, as on
// a board where blocked is turned off.
func (b *blockBench) block(byStatus bool, actor string, step *db.TargetBlock) {
	b.t.Helper()
	if byStatus {
		b.exec(`UPDATE targets SET status_actor = ?, status = 'blocked' WHERE id = ?`, actor, b.task)
	}
	if step != nil {
		at := time.Now().Add(-time.Minute)
		step.At = &at
		require.NoError(b.t, b.d.WithTx(func(tx *sql.Tx) error { return b.d.SetTargetBlockTx(tx, b.task, step) }))
	}
}

func (b *blockBench) stop(command, limit string, pr *db.GuardPR) int64 {
	b.t.Helper()
	require.NoError(b.t, b.d.ParkWatchmanGuard(db.WatchmanItem{WorkbenchID: b.workbench, SessionID: b.session, TargetID: b.task,
		Question: limit + " — Bash: " + command, ParkReason: limit, GuardKey: "call:" + command, GuardText: command, GuardBranch: "feature/x", MergePR: pr}, time.Now()))
	return lastGuardItem(b.t, b.d).ID
}

func (b *blockBench) item(id int64) db.WatchmanItem {
	b.t.Helper()
	it, err := b.d.WatchmanItemByID(context.Background(), id)
	require.NoError(b.t, err)
	return it
}

func (b *blockBench) open(id int64) bool {
	b.t.Helper()
	open, err := b.d.GuardStopOpen(context.Background(), id, time.Now())
	require.NoError(b.t, err)
	return open
}

func (b *blockBench) status() (status, actor string) {
	b.t.Helper()
	require.NoError(b.t, b.d.QueryRow(`SELECT t.status, COALESCE((SELECT actor FROM target_status_history WHERE target_id = t.id ORDER BY id DESC LIMIT 1), '')
		FROM targets t WHERE t.id = ?`, b.task).Scan(&status, &actor))
	return status, actor
}

func (b *blockBench) held() (held bool) {
	b.t.Helper()
	require.NoError(b.t, b.d.QueryRow(`SELECT `+db.TargetHeldSQL("")+` FROM targets WHERE id = ?`, b.task).Scan(&held))
	return held
}

func (b *blockBench) lines() []string {
	b.t.Helper()
	rows, err := b.d.Query(`SELECT line FROM watchman_lines ORDER BY id`)
	require.NoError(b.t, err)
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var line string
		require.NoError(b.t, rows.Scan(&line))
		out = append(out, line)
	}
	require.NoError(b.t, rows.Err())
	return out
}

// owner runs `watchman args… --json` without an agent's markers.
func (b *blockBench) owner(args ...string) (ownerPressJSON, error) {
	b.t.Helper()
	for _, name := range agentEnvMarkers {
		if was, ok := os.LookupEnv(name); ok {
			require.NoError(b.t, os.Unsetenv(name))
			defer func() { _ = os.Setenv(name, was) }()
		}
	}
	return b.asIs(args...)
}

func (b *blockBench) asIs(args ...string) (ownerPressJSON, error) {
	b.t.Helper()
	ownerPressFlagJSON, ownerPressFlagNote, ownerPressFlagSeen = false, "", ""
	defer func() { ownerPressFlagJSON, ownerPressFlagNote, ownerPressFlagSeen = false, "", "" }()
	for _, c := range watchmanCmd.Commands() { // cobra keeps Changed between runs
		for _, verb := range c.Commands() {
			if f := verb.Flags().Lookup("seen"); f != nil {
				f.Changed = false
			}
		}
	}
	out, err := runWatchman(b.t, append(args, "--json")...)
	var res ownerPressJSON
	if out != "" && out[0] == '{' {
		require.NoError(b.t, json.Unmarshal([]byte(out), &res), out)
		keys := []string{"error", "moved", "ok", "settled", "told"}
		if res.Later != "" {
			keys = []string{"error", "later", "moved", "ok", "settled", "told"}
		}
		assert.Equal(b.t, keys, jsonKeys(b.t, out))
	}
	return res, err
}

func (b *blockBench) press(verb string, more ...string) (ownerPressJSON, error) {
	b.t.Helper()
	return b.owner(append([]string{"block", verb, strconv.FormatInt(b.task, 10)}, more...)...)
}

func pressed(told bool) ownerPressJSON {
	if told {
		return ownerPressJSON{OK: true, Told: true}
	}
	return ownerPressJSON{OK: true, Later: "Saved. The agent reads it when its session runs."}
}

func TestBlockVerbs(t *testing.T) {
	past := time.Now().Add(-time.Hour)
	signIn := db.TargetBlock{Who: "owner", Step: "Sign in to the test account."}
	outside := db.TargetBlock{Who: "outside", Step: "The vendor answers", Until: &past}
	for name, tc := range map[string]struct {
		verb, note string
		step       db.TargetBlock
		want       string // %d is the task
	}{
		"done":              {"done", "", signIn, "The owner did it: Sign in to the test account. Go on with #N."},
		"done with a note":  {"done", "The code is 12", signIn, "The owner did it: Sign in to the test account. The code is 12. Go on with #N."},
		"cant":              {"cant", "", signIn, "The owner cannot do it: Sign in to the test account. Find another way."},
		"cant with a note":  {"cant", "Use the fake\none!", signIn, "The owner cannot do it: Sign in to the test account. Use the fake one! Find another way."},
		"unblock":           {"unblock", "", signIn, "The owner unblocked #N. Go on with it."},
		"unblock and say":   {"unblock", "You have it already", signIn, "The owner unblocked #N. You have it already. Go on with it."},
		"go on from a wait": {"go-on", "", outside, "The owner says: go on with #N."},
	} {
		for _, byStatus := range []bool{true, false} {
			t.Run(name+" "+strconv.FormatBool(byStatus), func(t *testing.T) {
				b := newBlockBench(t)
				step := tc.step
				b.block(byStatus, "agent", &step)
				args := []string{}
				if tc.note != "" {
					args = append(args, "--note", tc.note)
				}
				want := []string{taskText(tc.want, b.task)}
				res, err := b.press(tc.verb, args...)
				require.NoError(t, err)
				assert.Equal(t, pressed(true), res)
				assert.Equal(t, want, b.lines())
				assert.False(t, b.held())
				status, actor := b.status()
				assert.Equal(t, "in_review", status, "the stage it was blocked in")
				if byStatus {
					assert.Equal(t, "owner", actor)
				}
				var session, target int64
				require.NoError(t, b.d.QueryRow(`SELECT session_id, target_id FROM watchman_lines`).Scan(&session, &target))
				assert.Equal(t, []int64{b.session, b.task}, []int64{session, target})

				res, err = b.press(tc.verb, args...)
				require.NoError(t, err)
				assert.Equal(t, ownerPressJSON{OK: true, Settled: true}, res)
				assert.Equal(t, want, b.lines(), "no second line")
			})
		}
	}

	t.Run("keep", func(t *testing.T) {
		for _, byStatus := range []bool{true, false} {
			b := newBlockBench(t)
			b.exec(`DELETE FROM watchman_arming`) // Watchman asks the agent first
			step := outside
			b.block(byStatus, "agent", &step)
			b.exec(`UPDATE targets SET needs_owner_at = blocked_at, needs_owner_text = 'x' WHERE id = ?`, b.task)
			was, _ := b.status()
			res, err := b.press("keep")
			require.NoError(t, err)
			assert.Equal(t, pressed(true), res, "nothing waits for the agent")
			assert.Empty(t, b.lines())
			now, _ := b.status()
			assert.Equal(t, was, now)
			got, err := db.TargetBlockTx(b.d, b.task)
			require.NoError(t, err)
			require.NotNil(t, got)
			assert.WithinDuration(t, time.Now().Add(24*time.Hour), *got.Until, time.Minute)
			assert.Equal(t, "The vendor answers", got.Step)
			assert.Nil(t, got.NeedsOwnerAt, "it is his again only at the new time")
			res, err = b.press("keep")
			require.NoError(t, err)
			assert.True(t, res.Settled)
			_, err = b.press("keep", "--note", "x")
			assert.Error(t, err, "a note nobody would read")
		}
	})
	t.Run("nobody said what is needed", func(t *testing.T) {
		b := newBlockBench(t)
		b.block(true, "agent", nil)
		ask := taskText("What must be done to unblock #N, and by whom? Set it with update_target.", b.task)
		res, err := b.press("ask")
		require.NoError(t, err)
		assert.Equal(t, pressed(true), res)
		assert.Equal(t, []string{ask}, b.lines())
		assert.True(t, b.held(), "the agent has still to name the step")
		res, err = b.press("ask")
		require.NoError(t, err)
		assert.True(t, res.Settled, "it was asked a moment ago")

		_, err = b.press("send")
		assert.ErrorContains(t, err, "--note")
		res, err = b.press("send", "--note", "Skip it,\x1b[31m take\nthe next\u2028one")
		require.NoError(t, err)
		assert.Equal(t, pressed(true), res)
		assert.Equal(t, []string{ask, taskText("The owner on #N: Skip it, [31m take the next one", b.task)}, b.lines())
		assert.False(t, b.held())
	})
	t.Run("the owner's hold", func(t *testing.T) {
		b := newBlockBench(t)
		b.block(true, "owner", nil)
		_, err := b.press("go-on")
		require.NoError(t, err)
		status, _ := b.status()
		assert.Equal(t, "in_review", status)
		assert.Equal(t, []string{taskText("The owner says: go on with #N.", b.task)}, b.lines())
	})
	t.Run("a stop goes with the block it made", func(t *testing.T) {
		b := newBlockBench(t)
		stop := b.stop("rm -rf /srv/data", "delete_outside", nil)
		b.block(true, "agent", nil)
		res, err := b.press("done")
		require.NoError(t, err)
		assert.True(t, res.Settled, "another button's block")
		assert.True(t, b.held())
		_, err = b.press("unblock")
		require.NoError(t, err)
		assert.False(t, b.open(stop))
		assert.Empty(t, b.item(stop).PassBy)
		assert.Equal(t, []string{"The owner took the block off. The stopped command is still not allowed: do not run it. Go on another way."}, b.lines())
	})
	t.Run("the status it goes back to", func(t *testing.T) {
		for from, want := range map[string]string{"todo": "todo", "in_progress": "in_progress", "done": "in_progress"} {
			b := newBlockBench(t)
			b.exec(`UPDATE targets SET status = ? WHERE id = ?`, from, b.task)
			step := signIn
			b.block(true, "agent", &step)
			_, err := b.press("done")
			require.NoError(t, err)
			status, _ := b.status()
			assert.Equal(t, want, status, from)
		}
	})
	t.Run("no such task", func(t *testing.T) {
		b := newBlockBench(t)
		_, err := b.owner("block", "done", "999")
		assert.ErrorContains(t, err, "999")
		_, err = b.owner("block", "done", "x")
		assert.Error(t, err)
	})
}

// key is the task's block's as the board shows it.
func (b *blockBench) key() string {
	b.t.Helper()
	tx, err := b.d.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	require.NoError(b.t, err)
	defer func() { _ = tx.Rollback() }()
	blocks, err := watchmanblock.Load(context.Background(), tx, []int64{b.task}, time.Now())
	require.NoError(b.t, err)
	require.NotEmpty(b.t, blocks[b.task].Key)
	return blocks[b.task].Key
}

// A press settles only the block the owner saw.
func TestBlockVerbs_SeenKey(t *testing.T) {
	moved := ownerPressJSON{Moved: true}
	signIn := func() *db.TargetBlock { return &db.TargetBlock{Who: "owner", Step: "Sign in"} }
	t.Run("the same", func(t *testing.T) {
		b := newBlockBench(t)
		b.block(true, "agent", signIn())
		seen := b.key()
		b.exec(`UPDATE targets SET text = 'Another title' WHERE id = ?`, b.task)
		b.exec(`UPDATE terminal_sessions SET title = 'Another name'`)
		res, err := b.press("done", "--seen", seen)
		require.NoError(t, err)
		assert.Equal(t, pressed(true), res)
		assert.False(t, b.held())

		res, err = b.press("done", "--seen", seen)
		require.NoError(t, err)
		assert.Equal(t, ownerPressJSON{OK: true, Settled: true}, res, "gone")
		assert.Len(t, b.lines(), 1)
	})
	t.Run("an empty key", func(t *testing.T) {
		b := newBlockBench(t)
		b.block(true, "agent", signIn())
		_, err := b.press("done", "--seen", "")
		assert.ErrorContains(t, err, "--seen")
		assert.True(t, b.held())
		assert.Empty(t, b.lines())
		_, err = b.press("done")
		require.NoError(t, err, "no flag")
		assert.False(t, b.held())
	})
	t.Run("a changed step", func(t *testing.T) {
		past := time.Now().Add(-time.Hour)
		for _, next := range []*db.TargetBlock{{Who: "owner", Step: "Pay the invoice"}, {Who: "outside", Step: "Sign in", Until: &past}} {
			for _, verb := range []string{"done", "cant", "unblock", "go-on", "keep", "ask", "send"} {
				b := newBlockBench(t)
				b.block(true, "agent", signIn())
				seen := b.key()
				b.block(false, "agent", next)
				before := b.dump()
				asked := withOwnerDesktop(t, ownerconfirm.Reply{Decision: ownerconfirm.Confirmed}, nil)
				args := []string{"--seen", seen}
				if verb != "keep" {
					args = append(args, "--note", "x")
				}
				res, err := b.press(verb, args...)
				require.NoError(t, err, verb)
				assert.Equal(t, moved, res, verb)
				assert.Equal(t, before, b.dump(), verb)
				assert.Empty(t, b.lines())
				assert.Empty(t, *asked, "he is not asked about what he did not see")
			}
		}
	})
	t.Run("a changed head", func(t *testing.T) {
		b := newBlockBench(t)
		pr := db.GuardPR{Repo: "acme/x", Number: 48, Method: "squash", Title: "Add the export", Head: guardHead, Base: "main", Default: "main"}
		stop := b.stop("gh pr merge 48", "main_ref", &pr)
		b.block(true, "agent", nil)
		seen := b.key()
		store := func(change func(*db.GuardPR)) {
			next := pr
			change(&next)
			raw, err := json.Marshal(next)
			require.NoError(t, err)
			b.exec(`UPDATE watchman_items SET merge_pr = ? WHERE id = ?`, string(raw), stop)
		}
		store(func(p *db.GuardPR) { p.Title = "Another title" })
		assert.Equal(t, seen, b.key())
		for _, change := range []func(*db.GuardPR){func(p *db.GuardPR) { p.Head = guardMoved }, func(p *db.GuardPR) { p.Base = "release" }} {
			store(change)
			res, err := b.press("unblock", "--seen", seen)
			require.NoError(t, err)
			assert.Equal(t, moved, res)
			assert.True(t, b.held())
			assert.True(t, b.open(stop))
		}
		res, err := b.press("unblock", "--seen", b.key())
		require.NoError(t, err)
		assert.Equal(t, pressed(true), res)
	})
}

// The block that changes while he confirms is not the one he saw either.
func TestBlockVerbs_SeenKeyInsideTheWrite(t *testing.T) {
	b := newBlockBench(t)
	b.block(true, "agent", &db.TargetBlock{Who: "owner", Step: "Sign in"})
	res, err := watchmanact.PressBlock(context.Background(), b.d, func(string) error {
		b.block(false, "agent", &db.TargetBlock{Who: "owner", Step: "Pay the invoice"})
		return nil
	}, watchmanact.BlockUnblock, b.task, "", b.key(), time.Now)
	require.NoError(t, err)
	assert.Equal(t, watchmanact.BlockPress{Moved: true}, res)
	assert.True(t, b.held())
	assert.Empty(t, b.lines())
}

func taskText(s string, task int64) string {
	out := ""
	for _, r := range s {
		if r == 'N' {
			out += strconv.FormatInt(task, 10)
			continue
		}
		out += string(r)
	}
	return out
}

// Who reads the line: the session that works on the task, Watchman's or not;
// with none that is not finished it waits for the next start.
func TestBlockVerbs_WhoIsTold(t *testing.T) {
	step := func() *db.TargetBlock { return &db.TargetBlock{Who: "owner", Step: "Sign in"} }
	reader := func(b *blockBench) (id int64) {
		require.NoError(b.t, b.d.QueryRow(`SELECT COALESCE(session_id, 0) FROM watchman_lines`).Scan(&id))
		return id
	}
	t.Run("not running", func(t *testing.T) {
		b := newBlockBench(t)
		b.running(false)
		b.block(true, "agent", step())
		res, err := b.press("done")
		require.NoError(t, err)
		assert.Equal(t, pressed(false), res)
		assert.Equal(t, b.session, reader(b))
	})
	t.Run("not handed to Watchman", func(t *testing.T) {
		b := newBlockBench(t)
		b.exec(`DELETE FROM watchman_arming`)
		b.block(true, "agent", step())
		res, err := b.press("done")
		require.NoError(t, err)
		assert.Equal(t, pressed(true), res)
		assert.Equal(t, b.session, reader(b))
	})
	t.Run("another one on the task runs", func(t *testing.T) {
		b := newBlockBench(t)
		newer, _ := armSession(t, b.workbench, "claude", b.task, false)
		b.exec(`DELETE FROM watchman_arming`)
		b.block(true, "agent", step())
		res, err := b.press("done")
		require.NoError(t, err)
		assert.Equal(t, newer, reader(b))
		assert.Equal(t, pressed(true), res, "the older one runs and gets it")
	})
	t.Run("the finished one's place is taken", func(t *testing.T) {
		b := newBlockBench(t)
		goal := plainTarget(t, b.workbench)
		b.exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, goal, b.task)
		lead, _ := armSession(t, b.workbench, "claude", goal, false)
		b.exec(`UPDATE terminal_sessions SET finished_at = '2026-12-01T10:00:00Z' WHERE id = ?`, b.session)
		b.block(true, "agent", step())
		res, err := b.press("done")
		require.NoError(t, err)
		assert.False(t, res.Told)
		assert.Equal(t, lead, reader(b))
	})
	t.Run("nobody left", func(t *testing.T) {
		b := newBlockBench(t)
		b.exec(`DELETE FROM terminal_sessions`)
		b.block(true, "agent", step())
		res, err := b.press("done")
		require.NoError(t, err)
		assert.Equal(t, pressed(false), res)
		assert.Zero(t, reader(b))
	})
}

func TestBlockVerbs_WriteFails(t *testing.T) {
	b := newBlockBench(t)
	stop := b.stop("rm -rf /srv/data", "delete_outside", nil)
	b.block(true, "agent", nil)
	b.exec(`CREATE TRIGGER no_lines BEFORE INSERT ON watchman_lines BEGIN SELECT RAISE(ABORT, 'the disk is full'); END`)
	id := strconv.FormatInt(stop, 10)
	for _, args := range [][]string{{"block", "unblock", strconv.FormatInt(b.task, 10)}, {"guard", "allow", id}, {"guard", "deny", id}} {
		res, err := b.owner(args...)
		require.Error(t, err)
		assert.False(t, res.OK)
		assert.Contains(t, res.Error, "the disk is full")
		status, _ := b.status()
		assert.Equal(t, "blocked", status, args)
		assert.True(t, b.open(stop), args)
		assert.Empty(t, b.item(stop).PassBy)
		assert.Empty(t, b.lines())
	}
}

// TestWATCHMAN01_BlockVerbsOnlyByOwner pins WATCHMAN-01 for the buttons that
// speak in the owner's name: no agent runs them, and without the markers they
// write nothing until he confirms what he is shown.
func TestWATCHMAN01_BlockVerbsOnlyByOwner(t *testing.T) {
	b := newBlockBench(t)
	verbs := []string{"done", "cant", "unblock", "go-on", "keep", "ask", "send"}
	for _, name := range agentEnvMarkers {
		t.Setenv(name, "") // puts the shell's own back at the end
		require.NoError(t, os.Unsetenv(name))
	}
	task := strconv.FormatInt(b.task, 10)
	for _, name := range agentEnvMarkers {
		require.NoError(t, os.Setenv(name, "1"))
		for _, verb := range verbs {
			_, err := b.asIs("block", verb, task, "--note", "x")
			assert.ErrorContains(t, err, "under an AI agent", "%s under %s", verb, name)
		}
		require.NoError(t, os.Unsetenv(name))
	}
	b.exec(`DELETE FROM watchman_arming`)
	past := time.Now().Add(-time.Hour)
	owner, outside := &db.TargetBlock{Who: "owner", Step: "Sign in"}, &db.TargetBlock{Who: "outside", Step: "The vendor answers", Until: &past}
	asked := withOwnerDesktop(t, ownerconfirm.Reply{}, ownerconfirm.ErrNoDesktop)
	for verb, step := range map[string]*db.TargetBlock{"done": owner, "cant": owner, "unblock": owner, "go-on": outside, "keep": outside, "ask": nil, "send": nil} {
		b.exec(`UPDATE targets SET status = 'in_progress' WHERE id = ?`, b.task)
		b.block(true, "agent", step)
		args := []string{}
		if verb == "send" {
			args = []string{"--note", "Take the next one"}
		}
		before := b.dump()
		_, err := b.press(verb, args...)
		assert.ErrorContains(t, err, "refusing to", verb)
		assert.Equal(t, before, b.dump(), verb)
		require.NotEmpty(t, *asked)
		assert.Contains(t, (*asked)[len(*asked)-1].Detail, "#"+task, verb)
	}
	assert.Len(t, *asked, len(verbs))
	assert.Empty(t, b.lines())
}

func (b *blockBench) dump() (row string) {
	b.t.Helper()
	require.NoError(b.t, b.d.QueryRow(`SELECT status || blocked_who || blocked_step || COALESCE(blocked_until, '') || COALESCE(blocked_at, '') || COALESCE(blocked_asked_at, '')
		FROM targets WHERE id = ?`, b.task).Scan(&row))
	return row
}

func TestGuardAllow_SettlesTheSameStops(t *testing.T) {
	b := newBlockBench(t)
	other := b.stop("rm -rf /srv/other", "delete_outside", nil)
	first := b.stop("rm -rf /srv/data", "delete_outside", nil)
	second := b.stop("rm -rf /srv/data", "delete_outside", nil)
	b.block(true, "agent", nil)

	// From the journal, on the older of two: the other stop still holds the task.
	res, err := b.owner("guard", "allow", strconv.FormatInt(first, 10), "--note", "Only this once")
	require.NoError(t, err)
	assert.Equal(t, pressed(true), res)
	assert.False(t, b.open(first))
	assert.False(t, b.open(second), "the same call")
	assert.True(t, b.open(other))
	assert.Equal(t, "owner", b.item(first).PassBy)
	assert.Empty(t, b.item(second).PassBy, "one pass")
	assert.Equal(t, b.task, b.item(first).GuardTask, "held again if the yes stays unused")
	assert.True(t, b.held(), "the other stop holds it")
	assert.Equal(t, []string{"The owner allowed it: Delete /srv/data? It is outside the project. Only this once. Run the same command again within 30 minutes, exactly as before; it runs once."}, b.lines())

	t.Run("the only one held the task", func(t *testing.T) {
		b := newBlockBench(t)
		first := b.stop("rm -rf /srv/data", "delete_outside", nil)
		b.stop("rm -rf /srv/data", "delete_outside", nil)
		b.block(true, "agent", nil)
		_, err := b.owner("guard", "allow", strconv.FormatInt(first, 10)) // from the journal: the board shows the second
		require.NoError(t, err)
		assert.Equal(t, b.task, b.item(first).GuardTask)
		status, actor := b.status()
		assert.Equal(t, []string{"in_review", "owner"}, []string{status, actor})
	})
	t.Run("another stop of the held task sets nothing free", func(t *testing.T) {
		b := newBlockBench(t)
		older := b.stop("rm -rf /srv/other", "delete_outside", nil)
		newest := b.stop("rm -rf /srv/data", "delete_outside", nil)
		b.block(true, "agent", nil)
		_, err := b.owner("guard", "allow", strconv.FormatInt(older, 10))
		require.NoError(t, err)
		assert.True(t, b.held())
		assert.Equal(t, b.task, b.item(older).GuardTask, "held again if the yes stays unused")
		_, err = b.owner("guard", "deny", strconv.FormatInt(newest, 10), "--note", "Use the test share")
		require.NoError(t, err)
		assert.False(t, b.held())
		require.Len(t, b.lines(), 2)
		assert.Equal(t, "The owner did not allow it: Delete /srv/data? It is outside the project. Use the test share. Find another way.", b.lines()[1])
	})
	t.Run("a stop that holds no task", func(t *testing.T) {
		b := newBlockBench(t)
		stop := b.stop("rm -rf /srv/data", "delete_outside", nil)
		_, err := b.owner("guard", "allow", strconv.FormatInt(stop, 10))
		require.NoError(t, err)
		assert.Equal(t, "owner", b.item(stop).PassBy)
		assert.Zero(t, b.item(stop).GuardTask)
		assert.Len(t, b.lines(), 1)
		status, _ := b.status()
		assert.Equal(t, "in_review", status)
	})
	t.Run("an ended session gets no pass", func(t *testing.T) {
		b := newBlockBench(t)
		stop := b.stop("rm -rf /srv/data", "delete_outside", nil)
		b.block(true, "agent", nil)
		b.exec(`UPDATE terminal_sessions SET finished_at = '2026-12-01T10:00:00Z' WHERE id = ?`, b.session)
		_, err := b.owner("guard", "allow", strconv.FormatInt(stop, 10))
		assert.ErrorContains(t, err, "session has ended")
		assert.True(t, b.open(stop))
		assert.True(t, b.held(), "the question stays")
		assert.Empty(t, b.lines())
	})
}

// Two stops on one task are two questions: the answer to one never settles the
// other, and the task goes on with the last answer.
func TestGuardAllow_TwoStopsOfOneTask(t *testing.T) {
	const older, newer = "Delete /srv/older? It is outside the project", "Delete /srv/newer? It is outside the project"
	says := func(verb, question string) string {
		if verb == "allow" {
			return "The owner allowed it: " + question
		}
		return "The owner did not allow it: " + question
	}
	for _, lead := range []bool{false, true} {
		for _, newestFirst := range []bool{false, true} {
			for _, one := range []string{"allow", "deny"} {
				for _, two := range []string{"allow", "deny"} {
					t.Run(fmt.Sprintf("lead %v newest first %v %s then %s", lead, newestFirst, one, two), func(t *testing.T) {
						b := newBlockBench(t)
						if lead { // the session works on the goal, its task is the one that is blocked
							goal := plainTarget(t, b.workbench)
							b.exec(`UPDATE targets SET parent_id = ? WHERE id = ?`, goal, b.task)
							b.exec(`UPDATE terminal_sessions SET target_id = ? WHERE id = ?`, goal, b.session)
						}
						stops := []int64{b.stop("rm -rf /srv/older", "delete_outside", nil), b.stop("rm -rf /srv/newer", "delete_outside", nil)}
						if lead {
							b.exec(`UPDATE watchman_items SET target_id = (SELECT parent_id FROM targets WHERE id = ?)`, b.task)
						}
						questions := []string{older, newer}
						b.block(true, "agent", nil)
						if newestFirst {
							stops[0], stops[1], questions[0], questions[1] = stops[1], stops[0], questions[1], questions[0]
						}
						res, err := b.owner("guard", one, strconv.FormatInt(stops[0], 10))
						require.NoError(t, err)
						assert.Equal(t, pressed(true), res)
						assert.True(t, b.held(), "the other question is still open")
						assert.True(t, b.open(stops[1]))
						res, err = b.owner("guard", two, strconv.FormatInt(stops[1], 10))
						require.NoError(t, err)
						assert.Equal(t, pressed(true), res)
						assert.False(t, b.held())
						for i, verb := range []string{one, two} {
							assert.Equal(t, verb == "allow", b.item(stops[i]).PassBy == "owner")
							assert.False(t, b.open(stops[i]))
						}
						require.Len(t, b.lines(), 2)
						assert.Contains(t, b.lines()[0], says(one, questions[0]))
						assert.Contains(t, b.lines()[1], says(two, questions[1]))
					})
				}
			}
		}
	}
	// He took the task out of Blocked himself: the question stays his.
	b := newBlockBench(t)
	stop := b.stop("rm -rf /srv/data", "delete_outside", nil)
	b.block(true, "agent", nil)
	b.exec(`UPDATE targets SET status_actor = 'owner', status = 'in_progress' WHERE id = ?`, b.task)
	res, err := b.owner("guard", "allow", strconv.FormatInt(stop, 10))
	require.NoError(t, err)
	assert.False(t, res.Settled)
	assert.Equal(t, "owner", b.item(stop).PassBy)
}

func TestGuardAllow_SecondPressIsSettled(t *testing.T) {
	settled := ownerPressJSON{OK: true, Settled: true}
	b := newBlockBench(t)
	stop := strconv.FormatInt(b.stop("rm -rf /srv/data", "delete_outside", nil), 10)
	b.block(true, "agent", nil)
	_, err := b.owner("guard", "allow", stop)
	require.NoError(t, err)
	was := lastGuardItem(t, b.d)
	for _, verb := range []string{"allow", "deny"} {
		res, err := b.owner("guard", verb, stop)
		require.NoError(t, err)
		assert.Equal(t, settled, res, verb)
	}
	assert.Equal(t, was, lastGuardItem(t, b.d))
	assert.Len(t, b.lines(), 1)

	t.Run("the status changed", func(t *testing.T) {
		b := newBlockBench(t)
		stop := b.stop("rm -rf /srv/data", "delete_outside", nil)
		b.block(true, "agent", nil)
		b.exec(`UPDATE targets SET status_actor = 'agent', status = 'in_progress' WHERE id = ?`, b.task)
		res, err := b.owner("guard", "allow", strconv.FormatInt(stop, 10))
		require.NoError(t, err)
		assert.Equal(t, settled, res)
		assert.Empty(t, b.item(stop).PassBy)
		assert.False(t, b.open(stop), "the journal does not keep a question nobody can answer")
		assert.Empty(t, b.lines())
	})
	t.Run("the agent took back its step where blocked is turned off", func(t *testing.T) {
		b := newBlockBench(t)
		stop := b.stop("rm -rf /srv/data", "delete_outside", nil)
		b.exec(`UPDATE watchman_items SET guard_task = ? WHERE id = ?`, b.task, stop) // what update_target leaves then
		res, err := b.owner("guard", "allow", strconv.FormatInt(stop, 10))
		require.NoError(t, err)
		assert.Equal(t, settled, res)
		assert.False(t, b.open(stop))
	})
	t.Run("his own hold is no such change", func(t *testing.T) {
		b := newBlockBench(t)
		stop := b.stop("rm -rf /srv/data", "delete_outside", nil)
		b.block(true, "owner", nil)
		_, err := b.press("go-on")
		require.NoError(t, err)
		res, err := b.owner("guard", "allow", strconv.FormatInt(stop, 10))
		require.NoError(t, err)
		assert.False(t, res.Settled)
		assert.Equal(t, "owner", b.item(stop).PassBy)
	})
}

func TestGuardAllow_MovedHead(t *testing.T) {
	b := newBlockBench(t)
	head := guardMoved
	ghAnswers(t, &head)
	id := b.stop("gh pr merge 48 --squash", "main_ref", &db.GuardPR{Repo: "acme/x", Number: 48, Method: "squash", Title: "Old", Head: guardHead, Base: "main", Default: "main"})
	stop := strconv.FormatInt(id, 10)
	b.block(true, "agent", nil)
	res, err := b.owner("guard", "allow", stop)
	require.NoError(t, err)
	assert.Equal(t, ownerPressJSON{OK: true, Moved: true}, res)
	it := b.item(id)
	assert.Empty(t, it.PassBy)
	assert.Equal(t, []any{guardMoved, "Add the export", true}, []any{it.MergePR.Head, it.MergePR.Title, it.MergePR.Moved})
	assert.True(t, b.held())
	assert.Empty(t, b.lines())

	res, err = b.owner("guard", "allow", stop)
	require.NoError(t, err)
	assert.Equal(t, pressed(true), res)
	assert.False(t, b.held())
	require.Len(t, b.lines(), 1)
	assert.Contains(t, b.lines()[0], "`gh pr merge 48 -R acme/x --squash --match-head-commit "+guardMoved+"`")
}

func TestGuardAllow_MergeBesideOrdinarySteps(t *testing.T) {
	const alone = "The yes covers the merge alone; run the other steps yourself."
	for command, beside := range map[string]bool{"gh pr merge 48 && git pull": true, "gh pr merge 48": false, "gh pr merge 48 2>&1 | tail -5": false} {
		b := newBlockBench(t)
		head := guardHead
		ghAnswers(t, &head)
		id := b.stop(command, "main_ref", &db.GuardPR{Repo: "acme/x", Number: 48, Method: "squash", Title: "Add the export", Head: guardHead, Base: "main", Default: "main"})
		b.block(true, "agent", nil)
		_, err := b.owner("guard", "allow", strconv.FormatInt(id, 10))
		require.NoError(t, err)
		want := `The owner allowed it: Merge pull request #48, "Add the export". Run exactly this within 30 minutes; it runs once: ` +
			"`gh pr merge 48 -R acme/x --squash --match-head-commit " + guardHead + "`."
		if beside {
			want += " " + alone
		}
		assert.Equal(t, []string{want}, b.lines(), command)
	}
}

// TestGuardShow pins `watchman guard show`: the journal's question for each
// stop the owner has still to answer, the one the board shows for its task.
func TestGuardShow(t *testing.T) {
	b := newBlockBench(t)
	id := func(n int64) string { return strconv.FormatInt(n, 10) }
	show := func(args ...string) string {
		t.Helper()
		ownerPressFlagJSON = false
		out, err := runWatchman(t, append([]string{"guard", "show", "--json"}, args...)...)
		require.NoError(t, err)
		return out
	}
	type shown struct {
		Item  int64               `json:"item"`
		Block watchmanblock.Block `json:"block"`
	}
	read := func(args ...string) []shown {
		t.Helper()
		var res struct {
			Blocks []shown `json:"blocks"`
		}
		require.NoError(t, json.Unmarshal([]byte(show(args...)), &res))
		return res.Blocks
	}
	settled := b.stop("rm -rf /srv/old", "delete_outside", nil)
	require.NoError(t, b.d.WithTx(func(tx *sql.Tx) error { _, err := b.d.DenyGuardStopTx(tx, settled, time.Now()); return err }))
	plain := b.stop("rm -rf /srv/data", "delete_outside", nil)
	push := b.stop("git push origin main", "main_ref", nil)
	merge := b.stop("gh pr merge 48 --squash", "main_ref", &db.GuardPR{Repo: "acme/x", Number: 48, Method: "squash", Error: "timeout"})
	keyless := b.stop("rm -rf /srv/keyless", "delete_outside", nil)
	b.exec(`UPDATE watchman_items SET guard_key = '' WHERE id = ?`, keyless)
	asked := []string{id(merge), id(settled), id(plain), "999", id(keyless), id(push), id(plain)}

	check := func(got []shown) {
		t.Helper()
		require.Len(t, got, 3, "no settled, unknown or keyless one, each once")
		assert.Equal(t, []int64{merge, plain, push}, []int64{got[0].Item, got[1].Item, got[2].Item}, "as asked")
		for _, s := range got {
			assert.Equal(t, watchmanblock.RowStop, s.Block.Row)
			assert.Equal(t, s.Item, s.Block.ItemID)
			assert.NotEmpty(t, s.Block.Key)
			assert.True(t, s.Block.NeedsOwner)
			assert.NotEmpty(t, s.Block.Lines)
			assert.Contains(t, s.Block.Reason, "Stopped at ")
		}
		assert.Equal(t, []watchmanblock.Button{watchmanblock.ButtonRetry, watchmanblock.ButtonDeny}, got[0].Block.Buttons, "nothing to pin the merge to")
		assert.Contains(t, got[0].Block.Note, "Could not read pull request #48")
		assert.Equal(t, []string{"Delete /srv/data? It is outside the project."}, got[1].Block.Lines)
		assert.Equal(t, "rm -rf /srv/data", got[1].Block.Command)
		assert.Equal(t, []watchmanblock.Button{watchmanblock.ButtonAllow, watchmanblock.ButtonDeny}, got[1].Block.Buttons)
		assert.Contains(t, got[2].Block.Lines[0], "main")
		assert.Equal(t, []watchmanblock.Button{watchmanblock.ButtonAllow, watchmanblock.ButtonDeny}, got[2].Block.Buttons)
	}
	check(read(asked...)) // no held task owns them

	// Of a held task: the stop its block asks about is that very block.
	b.block(true, "agent", nil)
	b.exec(`UPDATE targets SET blocked_why = 'The share is full.' WHERE id = ?`, b.task)
	got := read(asked...)
	check(got)
	tx, err := b.d.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	require.NoError(t, err)
	held, err := watchmanblock.Load(context.Background(), tx, []int64{b.task}, time.Now())
	require.NoError(t, tx.Rollback())
	require.NoError(t, err)
	at := map[int64]watchmanblock.Block{}
	for _, s := range got {
		at[s.Item] = s.Block
	}
	want := held[b.task]
	require.Contains(t, at, want.ItemID)
	wantJSON, err := json.Marshal(want)
	require.NoError(t, err)
	gotJSON, err := json.Marshal(at[want.ItemID])
	require.NoError(t, err)
	assert.JSONEq(t, string(wantJSON), string(gotJSON))
	assert.NotNil(t, want.Since)
	assert.Equal(t, "The share is full.", want.AgentWords)

	assert.JSONEq(t, `{"blocks":[]}`, show(id(settled)))
	many := make([]string, 51)
	for i := range many {
		many[i] = id(int64(i + 1))
	}
	_, err = runWatchman(t, append([]string{"guard", "show", "--json"}, many...)...)
	assert.ErrorContains(t, err, "50")
	assert.Len(t, read(many[:50]...), 3)
	_, err = runWatchman(t, "guard", "show", "x", "--json")
	assert.Error(t, err)
}

// The real look: a session in the host counts only while a daemon is there to
// type the line.
func TestWatchmanAgentRuns(t *testing.T) {
	b := newBlockBench(t)
	later := realWatchmanReadsLater
	cfg, err := config.Load(flagConfig)
	require.NoError(t, err)
	socket := sessionHostForTest(t)
	launchStub(t, socket, b.session)
	ctx := context.Background()
	const (
		session = "Saved. The agent reads it when its session runs."
		service = "Saved. The agent reads it when Watchtower's background service runs."
	)
	says := func(want string, readers ...int64) {
		t.Helper()
		got, err := later(ctx, cfg, readers)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}
	says(service, b.session)
	says(session) // the next one has it in its first message, daemon or not
	startFakeDaemon(t)
	says("", 999, b.session)
	says(session, 999)
	says(session)

	failed := errors.New("the host hung up")
	watchmanHostRuns = func(context.Context, *config.Config) (map[int64]bool, error) { return nil, failed }
	defer func() { watchmanHostRuns = hostRuns }()
	got, err := later(ctx, cfg, []int64{b.session})
	assert.ErrorIs(t, err, failed, "not kept to itself")
	assert.Equal(t, session, got)
}

var realWatchmanReadsLater = watchmanReadsLater

// TestWatchmanPress_ContractWithTheMac runs each command the Mac sends, as
// testdata/watchman_press.golden.json lists them; the Mac's tests read the same file.
func TestWatchmanPress_ContractWithTheMac(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "watchman_press.golden.json"))
	require.NoError(t, err)
	var fixture struct {
		Item, Target int64
		Seen, Note   string
		Presses      []struct {
			Name  string
			Argv  []string
			Reply json.RawMessage
		}
		Replies map[string]json.RawMessage
	}
	require.NoError(t, json.Unmarshal(raw, &fixture))
	past := time.Now().Add(-time.Hour)
	steps := map[string]*db.TargetBlock{
		"done": {Who: "owner", Step: "Sign in"}, "cant": {Who: "owner", Step: "Sign in"}, "unblock": {Who: "owner", Step: "Sign in"},
		"go-on": {Who: "outside", Step: "The vendor answers", Until: &past}, "keep": {Who: "outside", Step: "The vendor answers", Until: &past},
	}
	head := guardHead
	ghAnswers(t, &head)
	// bench is a task held by what the press is for, and the press with the
	// bench's own numbers and key.
	bench := func(t *testing.T, argv []string) (b *blockBench, args []string) {
		b = newBlockBench(t)
		require.Greater(t, len(argv), 4)
		require.Equal(t, []string{"watchman", "--json"}, []string{argv[0], argv[len(argv)-1]})
		b.block(true, "agent", steps[argv[2]])
		if argv[2] == "keep" { // Watchman asks the agent first where it may
			b.exec(`DELETE FROM watchman_arming`)
		}
		id := map[int64]int64{fixture.Target: b.task}
		switch {
		case argv[1] != "guard":
		case argv[2] == "retry":
			id[fixture.Item] = b.stop("gh pr merge 48", "main_ref", &db.GuardPR{Repo: "acme/x", Number: 48})
		default:
			id[fixture.Item] = b.stop("git push origin main", "main_ref", nil)
		}
		args = slices.Clone(argv[1 : len(argv)-1])
		n, err := strconv.ParseInt(args[2], 10, 64)
		require.NoError(t, err)
		require.NotZero(t, id[n], "a number the fixture does not name")
		args[2] = strconv.FormatInt(id[n], 10)
		if i := slices.Index(args, "--seen"); i > 0 {
			require.Equal(t, fixture.Seen, args[i+1])
			args[i+1] = b.key()
		}
		return b, args
	}
	press := func(b *blockBench, args []string, want json.RawMessage) {
		b.t.Helper()
		got, err := b.owner(args...)
		require.NoError(b.t, err)
		reply, err := json.Marshal(got)
		require.NoError(b.t, err)
		assert.JSONEq(b.t, string(want), string(reply))
	}
	sent := map[string]bool{}
	for _, p := range fixture.Presses {
		sent[p.Argv[1]+" "+p.Argv[2]] = true
		t.Run(p.Name, func(t *testing.T) {
			b, args := bench(t, p.Argv)
			press(b, args, p.Reply)
			if i := slices.Index(args, "--note"); i > 0 {
				assert.Equal(t, fixture.Note, args[i+1])
				require.NotEmpty(t, b.lines())
				assert.Contains(t, b.lines()[0], fixture.Note, "the agent reads the note")
			}
			i := slices.Index(args, "--seen")
			if i < 0 {
				return
			}
			b, args = bench(t, p.Argv)
			args[i+1] = fixture.Seen
			press(b, args, fixture.Replies["moved"])
			b.exec(`UPDATE targets SET status = 'in_progress' WHERE id = ?`, b.task)
			b.exec(`UPDATE watchman_items SET owner_done_at = '2026-01-01T00:00:00Z', guard_text = ''`)
			press(b, args, fixture.Replies["settled"])
		})
	}
	for _, group := range watchmanCmd.Commands() {
		for _, verb := range group.Commands() {
			if verb.Flags().Lookup("note") != nil { // a button's
				assert.True(t, sent[group.Name()+" "+verb.Name()], "the fixture has no %s %s", group.Name(), verb.Name())
			}
		}
	}
}

// `watchman block show` is what the Mac's board reads for a blocked task: the
// block `watchman progress` has, whether the session is handed over or not.
func TestBlockShow(t *testing.T) {
	b := newBlockBench(t)
	b.block(true, "agent", &db.TargetBlock{Who: "owner", Step: "Sign in to the test account", Why: "The page needs a login."})
	open := plainTarget(t, b.workbench)
	personal := plainTarget(t, b.workbench)
	b.exec(`UPDATE targets SET project_id = NULL, status = 'blocked' WHERE id = ?`, personal)
	wait := plainTarget(t, b.workbench)
	b.exec(`UPDATE targets SET status_actor = 'owner', status = 'blocked' WHERE id = ?`, wait)
	id := func(n int64) string { return strconv.FormatInt(n, 10) }
	show := func(args ...string) string {
		t.Helper()
		ownerPressFlagJSON = false
		out, err := runWatchman(t, append([]string{"block", "show"}, args...)...)
		require.NoError(t, err)
		return out
	}
	stored := func() (all string) {
		require.NoError(t, b.d.QueryRow(`SELECT group_concat(id || status || blocked_step || COALESCE(blocked_at, '') || COALESCE(needs_owner_at, '') || updated_at, '|') FROM targets`).Scan(&all))
		return all
	}
	before := stored()
	t.Setenv(agentEnvMarkers[0], "1") // it only reads, so an agent may run it
	for _, armed := range []bool{true, false} {
		if !armed {
			b.exec(`DELETE FROM watchman_arming`)
		}
		tx, err := b.d.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
		require.NoError(t, err)
		held, err := watchmanblock.Load(context.Background(), tx, []int64{b.task, wait}, time.Now())
		require.NoError(t, tx.Rollback())
		require.NoError(t, err)
		require.Equal(t, []string{"Sign in to the test account"}, held[b.task].Lines)
		want, err := json.Marshal(map[string]any{"blocks": []map[string]any{
			{"target": wait, "block": held[wait]}, {"target": b.task, "block": held[b.task]}}})
		require.NoError(t, err)
		assert.JSONEq(t, string(want), show("--json", id(wait), id(open), id(b.task), "999", id(personal), id(wait)),
			"as asked, each once; not one that is not blocked, unknown or of no workbench")
	}
	assert.JSONEq(t, `{"blocks":[]}`, show("--json", id(open)))
	assert.Contains(t, show(id(b.task)), id(b.task)+": Sign in to the test account")
	assert.Equal(t, before, stored(), "it only reads")

	many := make([]string, 51)
	for i := range many {
		many[i] = id(int64(i + 1))
	}
	show(many[:50]...)
	_, err := runWatchman(t, append([]string{"block", "show"}, many...)...)
	assert.ErrorContains(t, err, "at most 50")
	for _, bad := range []string{"x", "0"} {
		_, err = runWatchman(t, "block", "show", bad)
		assert.ErrorContains(t, err, "is no task number")
	}
}
