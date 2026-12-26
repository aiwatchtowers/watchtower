package tools

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/watchmanblock"
)

// ownerBlock is a valid blocked field that waits for the owner.
const ownerBlock = `{"who":"owner","step":"Sign in to the test account","why":"The page needs a login"}`

// storedBlock is a target's stored step.
type storedBlock struct {
	Who, Step, Why, Until, At string
	On                        int64
}

func readBlock(t *testing.T, d *db.DB, id int64) storedBlock {
	t.Helper()
	var b storedBlock
	require.NoError(t, d.QueryRow(`SELECT blocked_who, COALESCE(blocked_on, 0), blocked_step, blocked_why, COALESCE(blocked_until, ''), COALESCE(blocked_at, '')
		FROM targets WHERE id = ?`, id).Scan(&b.Who, &b.On, &b.Step, &b.Why, &b.Until, &b.At))
	return b
}

// PROJ-19: an agent's move to `blocked` names who unblocks the task and by
// which step; the owner's own move needs neither.
func TestProj19_BlockedNeedsAStep(t *testing.T) {
	setup := func(t *testing.T, hidden ...string) (workbenchFixture, *Registry, func(rest string) string) {
		fx := newWorkbenchFixture(t)
		_, err := fx.d.ReplaceBoardColumns(fx.a, db.BoardColumns{Hidden: hidden})
		require.NoError(t, err)
		return fx, workbenchRegistry(t, fx.d), func(rest string) string {
			return fmt.Sprintf(`{"target_id":%d,"reason":"r",%s}`, fx.aTarget, rest)
		}
	}
	task := func(id int64) string {
		return fmt.Sprintf(`{"who":"task","target_id":%d,"step":"Merge the parser","why":"The importer reads it"}`, id)
	}

	t.Run("refused without the field, by status and by column", func(t *testing.T) {
		fx, reg, args := setup(t)
		for _, move := range []string{`"status":"blocked"`, `"column":"Blocked"`, `"status":"blocked","blocked":null`, `"status":"blocked","blocked":{}`} {
			msg := columnRefusal(t, reg, fx.a, args(move))
			assert.Contains(t, msg, "missing: who, step, why", move)
			assert.Contains(t, msg, `"who": "owner" | "task" | "outside"`, "the shape")
		}
		msg := columnRefusal(t, reg, fx.a, args(`"status":"blocked","blocked":{"who":"owner","step":"  ","why":"w"}`))
		assert.Contains(t, msg, "missing: step.")
		msg = columnRefusal(t, reg, fx.a, args(`"status":"blocked","blocked":{"who":"task","step":"s"}`))
		assert.Contains(t, msg, "missing: target_id, why.")
		status, _ := targetColumn(t, fx.d, fx.aTarget)
		assert.Equal(t, "todo", status, "nothing is written")
	})

	t.Run("stored with the status, by status and by column", func(t *testing.T) {
		for _, move := range []string{`"status":"blocked"`, `"column":"Blocked"`} {
			fx, reg, args := setup(t)
			before := time.Now().Add(-time.Second)
			mustApply(t, reg, fx.a, "update_target", args(move+`,"blocked":`+ownerBlock))
			status, _ := targetColumn(t, fx.d, fx.aTarget)
			assert.Equal(t, "blocked", status)
			b := readBlock(t, fx.d, fx.aTarget)
			at, err := time.Parse(time.RFC3339, b.At)
			require.NoError(t, err)
			assert.True(t, at.After(before.Truncate(time.Second).Add(-time.Second)), "blocked_at is now")
			b.At = ""
			assert.Equal(t, storedBlock{Who: "owner", Step: "Sign in to the test account", Why: "The page needs a login"}, b)

			// The status is already blocked: a new step replaces the old one.
			mustApply(t, reg, fx.a, "update_target", args(`"blocked":{"who":"outside","step":"The store approves the build","why":"w","until":"`+
				time.Now().Add(time.Hour).UTC().Format(time.RFC3339)+`"}`))
			b = readBlock(t, fx.d, fx.aTarget)
			assert.Equal(t, "outside", b.Who)
			assert.NotEmpty(t, b.Until)

			mustApply(t, reg, fx.a, "update_target", args(`"status":"in_progress"`))
			assert.Equal(t, storedBlock{}, readBlock(t, fx.d, fx.aTarget), "going on empties it")
		}
	})

	t.Run("a bad field", func(t *testing.T) {
		fx, reg, args := setup(t)
		for name, c := range map[string]struct{ field, want string }{
			"unknown who":             {`{"who":"reviewer","step":"s","why":"w"}`, "who must be owner, task or outside"},
			"long step":               {`{"who":"owner","step":"` + strings.Repeat("я", 121) + `","why":"w"}`, "step must be at most 120 characters"},
			"long why":                {`{"who":"owner","step":"s","why":"` + strings.Repeat("я", 301) + `"}`, "why must be at most 300 characters"},
			"task id without a task":  {`{"who":"owner","target_id":3,"step":"s","why":"w"}`, "target_id goes with who task"},
			"until without outside":   {`{"who":"owner","step":"s","why":"w","until":"2999-01-01T00:00:00Z"}`, "until goes with who outside"},
			"a field it has not":      {`{"who":"owner","step":"s","why":"w","when":"soon"}`, "when"},
			"a wait for itself":       {task(fx.aTarget), "cannot wait for itself"},
			"a task of another bench": {task(fx.bTarget), "not in this workbench"},
		} {
			assert.Contains(t, columnRefusal(t, reg, fx.a, args(`"status":"blocked","blocked":`+c.field)), c.want, name)
		}
		mustApply(t, reg, fx.a, "update_target", args(`"status":"blocked","blocked":{"who":"owner","step":"`+strings.Repeat("я", 120)+
			`","why":"`+strings.Repeat("я", 300)+`"}`))
	})

	t.Run("a circle of waits", func(t *testing.T) {
		fx, reg, args := setup(t)
		other := db.SeedTestWorkbenchTarget(t, fx.d, fx.a, sql.NullInt64{}, "Parser")
		mustApply(t, reg, fx.a, "update_target", args(`"status":"blocked","blocked":`+task(other)))
		assert.Equal(t, other, readBlock(t, fx.d, fx.aTarget).On)
		msg := columnRefusal(t, reg, fx.a, fmt.Sprintf(`{"target_id":%d,"reason":"r","status":"blocked","blocked":%s}`, other, task(fx.aTarget)))
		assert.Contains(t, msg, "circle")

		for _, status := range []string{"done", "dismissed"} {
			_, err := fx.d.Exec(`UPDATE targets SET status = ? WHERE id = ?`, status, other)
			require.NoError(t, err)
			msg = columnRefusal(t, reg, fx.a, args(`"blocked":`+task(other)))
			assert.Contains(t, msg, fmt.Sprintf("target %d is %s", other, status))
		}
	})

	t.Run("another status", func(t *testing.T) {
		fx, reg, args := setup(t)
		msg := columnRefusal(t, reg, fx.a, args(`"status":"in_progress","blocked":`+ownerBlock))
		assert.Contains(t, msg, `goes with status "blocked"`)
		msg = columnRefusal(t, reg, fx.a, args(`"blocked":`+ownerBlock))
		assert.Contains(t, msg, `goes with status "blocked"`, "the status the task has")

		fx, reg, args = setup(t, "blocked")
		mustApply(t, reg, fx.a, "update_target", args(`"status":"in_progress","blocked":`+ownerBlock))
		status, _ := targetColumn(t, fx.d, fx.aTarget)
		assert.Equal(t, "in_progress", status)
		assert.Equal(t, "owner", readBlock(t, fx.d, fx.aTarget).Who, "stored after the status, which empties it")
		tg, err := fx.d.GetTargetByID(int(fx.aTarget))
		require.NoError(t, err)
		assert.True(t, tg.Held)
		msg = columnRefusal(t, reg, fx.a, args(`"status":"done","blocked":`+ownerBlock))
		assert.Contains(t, msg, "done")
	})

	t.Run("the turned-off status sends the step on", func(t *testing.T) {
		fx, reg, args := setup(t, "blocked", "in_review")
		plain := hiddenStatusRefusal("blocked").Error()
		for _, move := range []string{`"status":"blocked"`, `"column":"Blocked"`} {
			msg := columnRefusal(t, reg, fx.a, args(move+`,"blocked":`+ownerBlock))
			assert.True(t, strings.HasPrefix(msg, plain), msg)
			assert.Contains(t, msg, "send the same `blocked` field with the target's current status", move)
			assert.Equal(t, plain, columnRefusal(t, reg, fx.a, args(move)), "nothing to send on")
			assert.Equal(t, plain, columnRefusal(t, reg, fx.a, args(move+`,"blocked":null`)), "nothing to send on")
		}
		msg := columnRefusal(t, reg, fx.a, args(`"status":"in_review","blocked":`+ownerBlock))
		assert.Equal(t, hiddenStatusRefusal("in_review").Error(), msg, "another turned-off status")
		mustApply(t, reg, fx.a, "update_target", args(`"blocked":`+ownerBlock))
		assert.Equal(t, "owner", readBlock(t, fx.d, fx.aTarget).Who, "the call the refusal asks for")
	})

	t.Run("a target with sub-targets", func(t *testing.T) {
		for _, hidden := range [][]string{nil, {"blocked"}} {
			fx, reg, args := setup(t, hidden...)
			child := db.SeedTestWorkbenchTarget(t, fx.d, fx.a, sql.NullInt64{Int64: fx.aTarget, Valid: true}, "Parser")
			call := args(`"status":"blocked","blocked":` + ownerBlock)
			if hidden != nil {
				call = args(`"blocked":` + ownerBlock)
			}
			assert.Contains(t, columnRefusal(t, reg, fx.a, call), "name the step on the sub-target that is held")
			assert.Equal(t, storedBlock{}, readBlock(t, fx.d, fx.aTarget))

			_, err := fx.d.Exec(`UPDATE targets SET status = 'dismissed' WHERE id = ?`, child)
			require.NoError(t, err)
			_, err = fx.d.Exec(`UPDATE targets SET status = 'todo' WHERE id = ?`, fx.aTarget) // the derived status was dismissed
			require.NoError(t, err)
			mustApply(t, reg, fx.a, "update_target", call)
		}
	})

	t.Run("a wait for its own ancestor", func(t *testing.T) {
		fx, reg, _ := setup(t)
		child := db.SeedTestWorkbenchTarget(t, fx.d, fx.a, sql.NullInt64{Int64: fx.aTarget, Valid: true}, "Parser")
		msg := columnRefusal(t, reg, fx.a, fmt.Sprintf(`{"target_id":%d,"reason":"r","status":"blocked","blocked":%s}`, child, task(fx.aTarget)))
		assert.Contains(t, msg, "a circle of waits never ends")
	})

	t.Run("the same block again is the same block", func(t *testing.T) {
		until := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Second)
		field := func(step, until string) string {
			return `"blocked":{"who":"outside","step":"` + step + `","why":"w","until":"` + until + `"}`
		}
		stamps := func(fx workbenchFixture) (got [4]string) {
			require.NoError(t, fx.d.QueryRow(`SELECT COALESCE(blocked_at, ''), COALESCE(blocked_asked_at, ''), COALESCE(needs_owner_at, ''), needs_owner_text
				FROM targets WHERE id = ?`, fx.aTarget).Scan(&got[0], &got[1], &got[2], &got[3]))
			return got
		}
		old := [4]string{"2026-12-01T10:00:00Z", "2026-12-01T10:30:00Z", "2026-12-01T11:00:00Z", "Ask the store"}
		for _, hidden := range [][]string{nil, {"blocked"}} {
			status := "blocked"
			if hidden != nil {
				status = "in_progress"
			}
			fx, reg, args := setup(t, hidden...)
			first := field("The store approves", until.Format(time.RFC3339))
			mustApply(t, reg, fx.a, "update_target", args(`"status":"`+status+`",`+first))
			age := func() {
				_, err := fx.d.Exec(`UPDATE targets SET blocked_at = ?, blocked_asked_at = ?, needs_owner_at = ?, needs_owner_text = ? WHERE id = ?`,
					old[0], old[1], old[2], old[3], fx.aTarget)
				require.NoError(t, err)
			}
			age()
			mustApply(t, reg, fx.a, "update_target", args(first))
			mustApply(t, reg, fx.a, "update_target", args(`"status":"`+status+`",`+
				field("  The store   approves ", until.In(time.FixedZone("", 7200)).Format(time.RFC3339))))
			assert.Equal(t, old, stamps(fx), "the same words and the same moment")

			for _, other := range []string{
				field("The store rejects", until.Format(time.RFC3339)),
				field("The store approves", until.Add(time.Hour).Format(time.RFC3339)),
				`"blocked":{"who":"outside","step":"The store approves","why":"w"}`,
				`"blocked":` + ownerBlock,
			} {
				mustApply(t, reg, fx.a, "update_target", args(first))
				age()
				mustApply(t, reg, fx.a, "update_target", args(other))
				got := stamps(fx)
				assert.NotEqual(t, old[0], got[0], other)
				assert.Equal(t, [3]string{}, [3]string(got[1:]), other)
			}
		}
	})

	t.Run("the same wait after Watchman's question starts anew", func(t *testing.T) {
		fx, reg, args := setup(t)
		same := args(`"status":"blocked","blocked":{"who":"outside","step":"The store approves","why":"w"}`)
		mustApply(t, reg, fx.a, "update_target", same)
		for _, asked := range []bool{false, true} {
			_, err := fx.d.Exec(`UPDATE targets SET blocked_at = '2026-12-01T10:00:00Z', blocked_asked_at = CASE WHEN ? THEN '2026-12-02T10:00:00Z' END,
				needs_owner_at = '2026-12-02T10:30:00Z', needs_owner_text = 'x' WHERE id = ?`, asked, fx.aTarget)
			require.NoError(t, err)
			mustApply(t, reg, fx.a, "update_target", same)
			var fresh, emptied bool
			require.NoError(t, fx.d.QueryRow(`SELECT blocked_at > '2026-12-01T10:00:00Z', blocked_asked_at IS NULL AND needs_owner_at IS NULL AND needs_owner_text = ''
				FROM targets WHERE id = ?`, fx.aTarget).Scan(&fresh, &emptied))
			assert.Equal(t, []bool{asked, asked}, []bool{fresh, emptied}, "asked %v", asked)
		}
	})

	t.Run("the status moved since the check", func(t *testing.T) {
		fx, _, _ := setup(t)
		require.NoError(t, fx.d.UpdateTargetStatus(int(fx.aTarget), "blocked"))
		stale, err := fx.d.GetTargetByID(int(fx.aTarget))
		require.NoError(t, err)
		require.NoError(t, fx.d.UpdateTargetStatus(int(fx.aTarget), "in_progress"))
		a := updateTargetArgs{TargetID: fx.aTarget, Blocked: &blockedArg{Who: "owner", Step: "s", Why: "w"}}
		err = fx.d.WithTx(func(tx *sql.Tx) error {
			_, err := applyTargetFields(fx.d, tx, stale, a, nil)
			return err
		})
		var refusal *ValidationError
		require.ErrorAs(t, err, &refusal)
		assert.Contains(t, err.Error(), "is in_progress now, not blocked")
		assert.Equal(t, storedBlock{}, readBlock(t, fx.d, fx.aTarget))
	})

	t.Run("get_target returns it", func(t *testing.T) {
		fx, reg, args := setup(t, "blocked")
		get := func() map[string]json.RawMessage {
			var out map[string]json.RawMessage
			raw, err := reg.CallRead(context.Background(), "get_target", json.RawMessage(fmt.Sprintf(`{"id":%d}`, fx.aTarget)), Binding{WorkbenchID: fx.a})
			require.NoError(t, err)
			b, err := json.Marshal(raw)
			require.NoError(t, err)
			require.NoError(t, json.Unmarshal(b, &out))
			return out
		}
		assert.NotContains(t, get(), "blocked")
		mustApply(t, reg, fx.a, "update_target", args(`"status":"in_progress","blocked":`+ownerBlock))
		assert.JSONEq(t, ownerBlock, string(get()["blocked"]), "in the shape update_target takes")
		mustApply(t, reg, fx.a, "update_target", args(`"blocked":null`))
		assert.NotContains(t, get(), "blocked")
	})

	t.Run("null empties it", func(t *testing.T) {
		fx, reg, args := setup(t, "blocked")
		mustApply(t, reg, fx.a, "update_target", args(`"status":"in_progress","blocked":`+ownerBlock))
		mustApply(t, reg, fx.a, "update_target", args(`"text":"Alpha two"`))
		assert.Equal(t, "owner", readBlock(t, fx.d, fx.aTarget).Who, "a call without the field leaves it")
		mustApply(t, reg, fx.a, "update_target", args(`"blocked":null`))
		assert.Equal(t, storedBlock{}, readBlock(t, fx.d, fx.aTarget))
		status, _ := targetColumn(t, fx.d, fx.aTarget)
		assert.Equal(t, "in_progress", status)
	})

	t.Run("the owner's drag needs none", func(t *testing.T) {
		fx, _, _ := setup(t)
		require.NoError(t, fx.d.WithTx(func(tx *sql.Tx) error {
			return fx.d.SetTargetColumnTx(tx, fx.aTarget, "blocked", nil, db.ActorOwner)
		}))
		require.NoError(t, fx.d.UpdateTargetStatus(int(fx.bTarget), "blocked"))
		status, _ := targetColumn(t, fx.d, fx.aTarget)
		assert.Equal(t, "blocked", status)
		assert.Equal(t, storedBlock{}, readBlock(t, fx.d, fx.aTarget))
	})
}

// A client that fills the fields it does not use with null changes no step: null
// counts alone or beside the status or column.
func TestUpdateTarget_StrayNullKeepsTheStep(t *testing.T) {
	setup := func(t *testing.T, hidden ...string) (workbenchFixture, *Registry, func(rest string) string) {
		fx := newWorkbenchFixture(t)
		_, err := fx.d.ReplaceBoardColumns(fx.a, db.BoardColumns{Hidden: hidden})
		require.NoError(t, err)
		return fx, workbenchRegistry(t, fx.d), func(rest string) string {
			return fmt.Sprintf(`{"target_id":%d,"reason":"r",%s}`, fx.aTarget, rest)
		}
	}
	for _, hidden := range [][]string{nil, {"blocked"}} {
		fx, reg, args := setup(t, hidden...)
		status := `"status":"blocked"`
		if hidden != nil {
			status = `"status":"in_progress"`
		}
		mustApply(t, reg, fx.a, "update_target", args(status+`,"blocked":`+ownerBlock))
		want := readBlock(t, fx.d, fx.aTarget)
		for _, other := range []string{`"priority":"high"`, `"text":"Alpha two"`, `"intent":"i"`, `"branch":"feature/x"`, `"pr":"12"`, `"progress":0.5`, `"parent_id":0`} {
			mustApply(t, reg, fx.a, "update_target", args(other+`,"blocked":null`))
			assert.Equal(t, want, readBlock(t, fx.d, fx.aTarget), other)
		}
	}

	t.Run("alone on a task that stays blocked", func(t *testing.T) {
		fx, reg, args := setup(t)
		mustApply(t, reg, fx.a, "update_target", args(`"status":"blocked","blocked":`+ownerBlock))
		assert.Contains(t, columnRefusal(t, reg, fx.a, args(`"blocked":null`)), "to go on, send the status it goes on in")
		assert.Equal(t, "owner", readBlock(t, fx.d, fx.aTarget).Who)
	})
	t.Run("beside the status the task has", func(t *testing.T) {
		fx, reg, args := setup(t, "blocked")
		mustApply(t, reg, fx.a, "update_target", args(`"status":"in_progress","blocked":`+ownerBlock))
		mustApply(t, reg, fx.a, "update_target", args(`"status":"in_progress","progress":0.5,"blocked":null`))
		assert.Equal(t, storedBlock{}, readBlock(t, fx.d, fx.aTarget), "it goes on")
	})
}

// The same step for another reason is the same block: the owner is not told
// twice, and he reads the newest reason.
func TestUpdateTarget_AnotherReasonIsTheSameBlock(t *testing.T) {
	for _, hidden := range [][]string{nil, {"blocked"}} {
		fx := newWorkbenchFixture(t)
		_, err := fx.d.ReplaceBoardColumns(fx.a, db.BoardColumns{Hidden: hidden})
		require.NoError(t, err)
		reg, status := workbenchRegistry(t, fx.d), "blocked"
		if hidden != nil {
			status = "in_progress"
		}
		say := func(step, why string) {
			mustApply(t, reg, fx.a, "update_target", fmt.Sprintf(
				`{"target_id":%d,"reason":"r","status":%q,"blocked":{"who":"owner","step":%q,"why":%q}}`, fx.aTarget, status, step, why))
		}
		row := func() (got [5]string) {
			require.NoError(t, fx.d.QueryRow(`SELECT blocked_why, COALESCE(blocked_at, ''), COALESCE(blocked_asked_at, ''), COALESCE(needs_owner_at, ''), needs_owner_text
				FROM targets WHERE id = ?`, fx.aTarget).Scan(&got[0], &got[1], &got[2], &got[3], &got[4]))
			return got
		}
		say("Sign in", "The page needs a login")
		told := [5]string{"The page needs a login", "2026-12-01T10:00:00Z", "2026-12-01T10:30:00Z", "2026-12-01T11:00:00Z", "Sign in"}
		_, err = fx.d.Exec(`UPDATE targets SET blocked_at = ?, blocked_asked_at = ?, needs_owner_at = ?, needs_owner_text = ? WHERE id = ?`,
			told[1], told[2], told[3], told[4], fx.aTarget)
		require.NoError(t, err)
		say("Sign in", "The session ran out")
		told[0] = "The session ran out"
		assert.Equal(t, told, row(), status)
		say("Connect the share", "The session ran out")
		assert.Empty(t, row()[3], "another step is another block")
	}
}

// After the owner's answer the same step says that the agent still needs him: a
// new block, which the card shows and Watchman tells him about.
func TestUpdateTarget_SameStepAfterAnAnswer(t *testing.T) {
	for _, why := range []string{"The page needs a login", "Still 403 after your answer"} {
		for _, status := range []string{"answered", "delivered"} {
			t.Run(status+", "+why, func(t *testing.T) {
				fx := newWorkbenchFixture(t)
				reg := workbenchRegistry(t, fx.d)
				say := func(why string) {
					mustApply(t, reg, fx.a, "update_target", fmt.Sprintf(
						`{"target_id":%d,"reason":"r","status":"blocked","blocked":{"who":"owner","step":"Sign in","why":%q}}`, fx.aTarget, why))
				}
				exec := func(query string, args ...any) {
					_, err := fx.d.Exec(query, args...)
					require.NoError(t, err)
				}
				now := time.Now().UTC()
				at := func(ago time.Duration) string { return now.Add(-ago).Format(time.RFC3339) }
				card := func() watchmanblock.Block {
					tx, err := fx.d.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
					require.NoError(t, err)
					defer func() { _ = tx.Rollback() }()
					held, err := watchmanblock.Load(context.Background(), tx, []int64{fx.aTarget}, time.Now())
					require.NoError(t, err)
					return held[fx.aTarget]
				}
				stamps := func() (blocked, told string) {
					require.NoError(t, fx.d.QueryRow(`SELECT blocked_at, COALESCE(needs_owner_at, '') || needs_owner_text FROM targets WHERE id = ?`, fx.aTarget).Scan(&blocked, &told))
					return blocked, told
				}
				exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id, target_id) VALUES (?, 'claude', 'New session', '/w/a', 'uuid', ?)`, fx.a, fx.aTarget)
				say("The page needs a login")
				exec(`UPDATE targets SET blocked_at = ?, needs_owner_at = ?, needs_owner_text = 'Sign in' WHERE id = ?`, at(time.Hour), at(time.Hour), fx.aTarget)
				exec(`UPDATE target_status_history SET changed_at = ? WHERE target_id = ?`, at(time.Hour), fx.aTarget)
				exec(`INSERT INTO owner_asks (project_id, target_id, kind, title, status, answer, answered_at) VALUES (?, ?, 'question', 'Which account?', ?, '{}', ?)`,
					fx.a, fx.aTarget, status, at(time.Minute))
				require.Equal(t, []string{"You answered. The agent goes on."}, card().Lines)

				say(why)
				got := card()
				assert.Equal(t, watchmanblock.RowStep, got.Row)
				assert.True(t, got.NeedsOwner)
				assert.Equal(t, []string{"Sign in"}, got.Lines)
				assert.Equal(t, []watchmanblock.Button{watchmanblock.ButtonDone, watchmanblock.ButtonCant}, got.Buttons)
				blocked, told := stamps()
				assert.Greater(t, blocked, at(time.Minute))
				assert.Empty(t, told, "the next pass tells the owner")

				exec(`UPDATE targets SET blocked_at = ?, needs_owner_at = ? WHERE id = ?`, at(time.Second), at(0), fx.aTarget)
				say("Another reason")
				blocked, told = stamps()
				assert.Equal(t, at(time.Second), blocked, "once an answer")
				assert.NotEmpty(t, told)
			})
		}
	}
}

func TestBlockedArg_Until(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	for until, want := range map[string]string{
		"":                          "",
		"2026-12-25T10:00:01Z":      "",
		"2027-01-01T10:00:00Z":      "",
		"2027-01-01T12:00:00+02:00": "",
		"2027-01-01T10:00:01Z":      "at most 7 days ahead",
		"2026-12-25T10:00:00Z":      "in the future",
		"2026-12-24T10:00:00Z":      "in the future",
		"tomorrow":                  "RFC 3339",
		"2026-12-26":                "RFC 3339",
	} {
		b, err := parseBlock(1, &blockedArg{Who: "outside", Step: "s", Why: "w", Until: until}, now)
		if want != "" {
			require.ErrorContains(t, err, want, until)
			continue
		}
		require.NoError(t, err, until)
		assert.Equal(t, until == "", b.Until == nil, until)
		assert.Equal(t, now, *b.At)
	}
}

// Where blocked is turned off no status move tells that the agent took its
// step back, so its open stops keep the task: the owner's late yes to one is
// then no pass (db.GuardStopOvertakenTx).
func TestUpdateTarget_StepTakenBackIsNotedOnItsStops(t *testing.T) {
	for name, tc := range map[string]struct {
		rest  string
		noted bool
	}{
		"taken back":               {`"blocked":null`, true},
		"moved on":                 {`"status":"in_review"`, true},
		"another step":             {`"blocked":{"who":"outside","step":"The vendor answers","why":"w"}`, false},
		"a new stage and its step": {`"status":"in_review","blocked":` + ownerBlock, false},
		"no word of it":            {`"priority":"high"`, false},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newWorkbenchFixture(t)
			_, err := fx.d.ReplaceBoardColumns(fx.a, db.BoardColumns{Hidden: []string{"blocked"}})
			require.NoError(t, err)
			reg := workbenchRegistry(t, fx.d)
			args := func(rest string) string {
				return fmt.Sprintf(`{"target_id":%d,"reason":"r",%s}`, fx.aTarget, rest)
			}
			res, err := fx.d.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id, target_id) VALUES (?, 'claude', 's', '/tmp/x', 'uuid-s', ?)`, fx.a, fx.aTarget)
			require.NoError(t, err)
			session, err := res.LastInsertId()
			require.NoError(t, err)
			stop := func(key string, at time.Time) {
				require.NoError(t, fx.d.ParkWatchmanGuard(db.WatchmanItem{WorkbenchID: fx.a, SessionID: session, TargetID: fx.aTarget, Question: "delete_outside — Bash: rm",
					ParkReason: "delete_outside", GuardKey: key, GuardText: "rm -rf /srv/" + key}, at))
			}
			stop("its", time.Now())
			mustApply(t, reg, fx.a, "update_target", args(`"blocked":`+ownerBlock))
			stop("later", time.Now().Add(2*time.Hour))
			mustApply(t, reg, fx.a, "update_target", args(tc.rest))
			got := map[string]int64{}
			rows, err := fx.d.Query(`SELECT guard_key, COALESCE(guard_task, 0) FROM watchman_items`)
			require.NoError(t, err)
			defer rows.Close()
			for rows.Next() {
				var key string
				var task int64
				require.NoError(t, rows.Scan(&key, &task))
				got[key] = task
			}
			require.NoError(t, rows.Err())
			want := map[string]int64{"its": 0, "later": 0}
			if tc.noted {
				want = map[string]int64{"its": fx.aTarget, "later": fx.aTarget}
			}
			assert.Equal(t, want, got)
		})
	}
}
