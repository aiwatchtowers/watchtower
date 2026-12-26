package watchmanblock

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// After the owner answered an ask on the task the agent has AnswerWait to act:
// until then what it said before is no question to him.
func TestLoad_AnsweredAsk(t *testing.T) {
	past := blockedAt.Add(time.Minute)
	for name, c := range map[string]struct {
		step func(b bench) *db.TargetBlock
		row  int
	}{
		"a step of the owner": {func(bench) *db.TargetBlock { return ownerStep() }, RowStep},
		"nobody said":         {func(bench) *db.TargetBlock { return nil }, RowNoWords},
		"a wait that is over": {func(bench) *db.TargetBlock {
			return &db.TargetBlock{Who: "outside", Step: "The vendor answers", Why: "w", Until: &past}
		}, RowWait},
	} {
		for _, armed := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, armed %v", name, armed), func(t *testing.T) {
				b := newBench(t)
				task := b.task(c.step(b))
				session := b.session(task, 0)
				if armed {
					b.arm(session)
				}
				answered := now.Add(-time.Minute)
				b.exec(`UPDATE owner_asks SET answered_at = ? WHERE id = ?`, stamp(answered), b.ask(task, "Which folder?", "answered"))
				want := Block{Row: c.row, Lines: []string{"You answered. The agent goes on."}, Buttons: []Button{}, Since: &blockedAt}
				if armed && c.row == RowWait { // Watchman asks about it after that
					want.Lines = []string{"Waits: The vendor answers."}
				}
				for _, at := range []time.Time{now, answered.Add(AnswerWait - time.Second)} {
					got := b.loadAt(at, task)[task]
					got.AgentWords = ""
					assert.Equal(t, want, got)
				}
				// Armed, Watchman has its own time to ask after that (AskWait).
				later := b.loadAt(answered.Add(AnswerWait+AskWait), task)[task]
				assert.True(t, later.NeedsOwner)
				assert.NotEmpty(t, later.Buttons)

				b.finish(session)
				ended := b.one(task)
				assert.True(t, ended.NeedsOwner, "nobody goes on")
				assert.NotContains(t, ended.Lines, "You answered. The agent goes on.")
			})
		}
	}
	t.Run("a wait that goes on says what it waits for", func(t *testing.T) {
		b := newBench(t)
		task := b.task(&db.TargetBlock{Who: "task", On: b.target(0, "Release checklist"), Step: "Wait", Why: "w"})
		b.arm(b.session(task, 0))
		b.exec(`UPDATE owner_asks SET answered_at = ? WHERE id = ?`, stamp(now), b.ask(task, "Which folder?", "answered"))
		assert.Contains(t, b.one(task).Lines[0], "Release checklist")
	})
	t.Run("a finished wait is asked about", func(t *testing.T) {
		b := newBench(t)
		on := b.target(0, "Release checklist")
		task := b.task(&db.TargetBlock{Who: "task", On: on, Step: "Wait", Why: "w"})
		b.session(task, 0)
		b.exec(`UPDATE targets SET status = 'done' WHERE id = ?`, on)
		b.exec(`UPDATE owner_asks SET answered_at = ? WHERE id = ?`, stamp(now), b.ask(task, "Which folder?", "answered"))
		tx, err := b.d.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		held, err := LoadHeld(context.Background(), tx, []int64{task}, now)
		require.NoError(t, err)
		got := held[task]
		assert.Equal(t, []string{fmt.Sprintf("#%d is finished. Go on?", on)}, got.Lines)
		assert.Equal(t, []Button{ButtonGoOn}, got.Buttons)
		assert.False(t, got.Quiet, "the notice does not wait either")
	})
}
