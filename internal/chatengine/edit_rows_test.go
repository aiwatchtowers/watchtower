package chatengine

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat"
	"watchtower/internal/chatstore"
	"watchtower/internal/db"
	"watchtower/internal/tools"
)

// editNow is the clock of these tests.
var editNow = time.Date(2026, 5, 4, 12, 0, 0, 0, time.UTC)

func dbStamp(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05Z") }

func mustExec(t *testing.T, d *db.DB, query string, args ...any) int64 {
	t.Helper()
	res, err := d.Exec(query, args...)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

// editAnswer is a chat whose only message is the assistant's answer of turn t1.
func editAnswer(t *testing.T, d *db.DB, status string) (conv, msg int64) {
	t.Helper()
	conv = newConversation(t, d)
	msg = mustExec(t, d, `INSERT INTO chat_messages (conversation_id, role, text, created_at, turn_id, status)
		VALUES (?, 'assistant', 'Changed it.', 1, 't1', ?)`, conv, status)
	mustExec(t, d, `UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, msg, conv)
	return conv, msg
}

// addArtifact adds one version; passages nil = a full text.
func addArtifact(t *testing.T, d *db.DB, conv, msg int64, key, title string, version int, passages any, edited int) {
	t.Helper()
	mustExec(t, d, `INSERT INTO chat_artifacts (conversation_id, message_id, artifact_key, version, kind, title, content, edited, created_at, edit_passages)
		VALUES (?, ?, ?, ?, 'document', ?, 'text', ?, 1, ?)`, conv, msg, key, version, title, edited, passages)
}

// addEditRow adds an agent_actions row of turn t1; decided zero = undecided.
func addEditRow(t *testing.T, d *db.DB, conv int64, tool, status string, created, decided time.Time) int64 {
	t.Helper()
	at := ""
	if !decided.IsZero() {
		at = dbStamp(decided)
	}
	return mustExec(t, d, `INSERT INTO agent_actions (tool, args_json, surface, conversation_id, turn_id, status, created_at, decided_at)
		VALUES (?, '{"key":"q4","base_version":3,"edits":[{"old_text":"a","new_text":"b"}]}', 'main', ?, 't1', ?, ?, ?)`,
		tool, conv, status, dbStamp(created), at)
}

func editFeed(t *testing.T, d *db.DB, conv int64, now time.Time) Feed {
	t.Helper()
	f, err := ReadFeed(context.Background(), d, conv, 0, now, nil)
	require.NoError(t, err)
	return f
}

// TestFeed_EditedArtifacts: an answer lists the versions it made by passage;
// an owner's version and a full text are not on the list, at most 20 are.
func TestFeed_EditedArtifacts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "w.db")
	d, err := db.Open(path)
	require.NoError(t, err)
	defer func() { _ = d.Close() }()
	conv, msg := editAnswer(t, d, "complete")
	before := editFeed(t, d, conv, editNow)
	addArtifact(t, d, conv, msg, "full", "Full", 1, nil, 0)
	addArtifact(t, d, conv, msg, "q4", "Q4 "+strings.Repeat("x", 300), 4, 2, 0)
	addArtifact(t, d, conv, msg, "q4", "Q4 plan", 5, 1, 1) // the owner's save
	f := editFeed(t, d, conv, editNow)
	title, _ := clipText("Q4 "+strings.Repeat("x", 300), maxLabel)
	want := []FeedEditedArtifact{{Key: "q4", Kind: "document", Title: title, Version: 4, Passages: 2}}
	require.Len(t, f.Messages, 1)
	assert.Equal(t, want, f.Messages[0].EditedArtifacts)
	assert.Equal(t, before.Messages[0].Parts, f.Messages[0].Parts, "the edited artifacts are not a part")

	b, err := json.Marshal(before.Messages[0])
	require.NoError(t, err)
	assert.NotContains(t, string(b), "edited_artifacts")
	b, err = json.Marshal(f.Messages[0].EditedArtifacts[0])
	require.NoError(t, err)
	assert.JSONEq(t, fmt.Sprintf(`{"key":"q4","kind":"document","title":%q,"version":4,"passages":2}`, title), string(b))

	// The engine restarts: the list is read from the rows.
	require.NoError(t, d.Close())
	d, err = db.Open(path)
	require.NoError(t, err)
	assert.Equal(t, want, editFeed(t, d, conv, editNow).Messages[0].EditedArtifacts)

	// An older page has it too.
	next := mustExec(t, d, `INSERT INTO chat_messages (conversation_id, parent_id, role, text, created_at, turn_id)
		VALUES (?, ?, 'user', 'thanks', 2, 't2')`, conv, msg)
	mustExec(t, d, `UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, next, conv)
	page, err := ReadFeed(context.Background(), d, conv, next, editNow, nil)
	require.NoError(t, err)
	require.Len(t, page.Messages, 1)
	assert.Equal(t, want, page.Messages[0].EditedArtifacts)

	many, answer := editAnswer(t, d, "complete")
	for i := range 21 {
		addArtifact(t, d, many, answer, fmt.Sprintf("k%02d", i), "T", 2, 1, 0)
	}
	got := editFeed(t, d, many, editNow).Messages[0].EditedArtifacts
	require.Len(t, got, 20)
	assert.Equal(t, "k00", got[0].Key)
	assert.Equal(t, "k19", got[19].Key)
}

// TestFeed_EditedArtifactOfStoppedAnswer: a stopped answer still says what it
// had already changed.
func TestFeed_EditedArtifactOfStoppedAnswer(t *testing.T) {
	d := openDB(t)
	conv, msg := editAnswer(t, d, "partial")
	addArtifact(t, d, conv, msg, "q4", "Q4 plan", 4, 1, 0)
	m := editFeed(t, d, conv, editNow).Messages[0]
	assert.Equal(t, "partial", m.Status)
	assert.Equal(t, []FeedEditedArtifact{{Key: "q4", Kind: "document", Title: "Q4 plan", Version: 4, Passages: 1}}, m.EditedArtifacts)
}

// TestFeed_InterruptedEdit: an artifact_edit still applying 10 minutes after
// its decision is interrupted; no other tool's row and no other status is.
func TestFeed_InterruptedEdit(t *testing.T) {
	const tool = "artifact_edit"
	hour := editNow.Add(-time.Hour)
	for name, tc := range map[string]struct {
		tool, status     string
		created, decided time.Time
		want             bool
	}{
		"9 min 59 s":               {tool, "executing", hour, editNow.Add(-10*time.Minute + time.Second), false},
		"10 min":                   {tool, "executing", hour, editNow.Add(-10 * time.Minute), true},
		"approved, 10 min":         {tool, "approved", hour, editNow.Add(-10 * time.Minute), true},
		"no decision time, 10 min": {tool, "executing", editNow.Add(-10 * time.Minute), time.Time{}, true},
		"another tool":             {"create_jira_issue", "executing", hour, hour, false},
		"pending":                  {tool, "pending", hour, time.Time{}, false},
		"applied":                  {tool, "applied", hour, hour, false},
		"failed":                   {tool, "failed", hour, hour, false},
	} {
		t.Run(name, func(t *testing.T) {
			d := openDB(t)
			conv, _ := editAnswer(t, d, "complete")
			addEditRow(t, d, conv, tc.tool, tc.status, tc.created, tc.decided)
			f := editFeed(t, d, conv, editNow)
			require.Len(t, f.Actions, 1)
			assert.Equal(t, tc.want, f.Actions[0].Interrupted)
			b, err := json.Marshal(f.Actions[0])
			require.NoError(t, err)
			assert.Equal(t, tc.want, strings.Contains(string(b), `"interrupted":true`))
		})
	}
}

// TestFeed_InterruptedEditPart: the approval part says it too, on the newest
// page and on an older one, which has no flat actions: there the part is the
// only place the card reads.
func TestFeed_InterruptedEditPart(t *testing.T) {
	for name, tc := range map[string]struct {
		status string
		age    time.Duration
		want   bool
		tail   string
	}{
		"executing, 10 min": {"executing", 10 * time.Minute, true, " — interrupted"},
		"approved, 10 min":  {"approved", 10 * time.Minute, true, " — interrupted"},
		"9 min 59 s":        {"executing", 10*time.Minute - time.Second, false, " — executing"},
	} {
		t.Run(name, func(t *testing.T) {
			d := openDB(t)
			conv, msg := editAnswer(t, d, "complete")
			decided := editNow.Add(-tc.age)
			addEditRow(t, d, conv, "artifact_edit", tc.status, decided, decided)
			check := func(f Feed) {
				t.Helper()
				require.Len(t, f.Messages, 1)
				var part *Part
				for i := range f.Messages[0].Parts {
					if f.Messages[0].Parts[i].Kind == PartApproval {
						part = &f.Messages[0].Parts[i]
					}
				}
				require.NotNil(t, part)
				assert.Equal(t, tc.want, strings.Contains(string(part.Payload), `"interrupted":true`))
				assert.Equal(t, tc.want, strings.Contains(string(part.Payload), "interrupted"), "only when true")
				assert.True(t, strings.HasSuffix(part.Fallback.Text, tc.tail), part.Fallback.Text)
			}
			check(editFeed(t, d, conv, editNow))

			next := mustExec(t, d, `INSERT INTO chat_messages (conversation_id, parent_id, role, text, created_at, turn_id)
				VALUES (?, ?, 'user', 'thanks', 2, 't2')`, conv, msg)
			mustExec(t, d, `UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?`, next, conv)
			page, err := ReadFeed(context.Background(), d, conv, next, editNow, nil)
			require.NoError(t, err)
			assert.Empty(t, page.Actions)
			check(page)
		})
	}
}

// editRig is an engine whose reads go through their own handle, so a test
// can close it and see whether a check reads; its ticker is kept off, the
// test calls checkEditRows itself.
type editRig struct {
	*rig
	read  *db.DB
	other *db.DB // another process
}

func newEditRig(t *testing.T) *editRig {
	t.Helper()
	g := newRig(t, fakeOpts{})
	open := func() *db.DB {
		var path string
		require.NoError(t, g.d.QueryRow(`SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&path))
		d, err := db.Open(path)
		require.NoError(t, err)
		t.Cleanup(func() { _ = d.Close() })
		return d
	}
	e := &editRig{rig: g, read: open(), other: open()}
	require.NoError(t, g.r.Close(context.Background()))
	g.cfg.Read = e.read
	g.cfg.Clock = func() time.Time { return editNow }
	g.r = g.newEngine()
	g.r.editRowsTicking = true // no ticker: the test is the only caller
	return e
}

// subscribed waits for the subscription's snapshot.
func (g *editRig) subscribed(t *testing.T, conv int64) *Subscription {
	t.Helper()
	sub := g.r.Subscribe(Target{Conversation: conv}, Client{})
	t.Cleanup(sub.Close)
	ev := <-sub.Events
	require.Equal(t, EventSnapshot, ev.Type)
	return sub
}

func (g *editRig) woken(conv int64) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.dirty[conv]
}

// TestEngine_LateApprovalWakesFeed: a card another process settles wakes its
// conversation once; a chat nobody watches and a stranded row cost no read.
func TestEngine_LateApprovalWakesFeed(t *testing.T) {
	const tool = "artifact_edit"
	t.Run("settled by another process", func(t *testing.T) {
		g := newEditRig(t)
		conv, _ := editAnswer(t, g.d, "complete")
		id := addEditRow(t, g.d, conv, tool, "pending", editNow.Add(-time.Hour), time.Time{})
		g.subscribed(t, conv)
		require.NoError(t, g.r.checkEditRows(editNow))
		assert.Zero(t, g.woken(conv), "still pending after an hour")
		// Approved now: its age counts from the decision.
		mustExec(t, g.other, `UPDATE agent_actions SET status = 'executing', decided_at = ? WHERE id = ?`, dbStamp(editNow), id)
		require.NoError(t, g.r.checkEditRows(editNow.Add(time.Second)))
		assert.Zero(t, g.woken(conv), "still applying")
		mustExec(t, g.other, `UPDATE agent_actions SET status = 'applied' WHERE id = ?`, id)
		require.NoError(t, g.r.checkEditRows(editNow.Add(2*time.Second)))
		assert.Equal(t, 1, g.woken(conv))
		require.NoError(t, g.r.checkEditRows(editNow.Add(3*time.Second)))
		assert.Equal(t, 1, g.woken(conv))
	})
	t.Run("two rows settled together wake once", func(t *testing.T) {
		g := newEditRig(t)
		conv, _ := editAnswer(t, g.d, "complete")
		addEditRow(t, g.d, conv, tool, "pending", editNow, time.Time{})
		addEditRow(t, g.d, conv, tool, "executing", editNow, editNow)
		g.subscribed(t, conv)
		mustExec(t, g.other, `UPDATE agent_actions SET status = 'failed'`)
		require.NoError(t, g.r.checkEditRows(editNow))
		assert.Equal(t, 1, g.woken(conv))
	})
	t.Run("a deleted row wakes", func(t *testing.T) {
		g := newEditRig(t)
		conv, _ := editAnswer(t, g.d, "complete")
		addEditRow(t, g.d, conv, tool, "pending", editNow, time.Time{})
		g.subscribed(t, conv)
		mustExec(t, g.other, `DELETE FROM agent_actions`)
		require.NoError(t, g.r.checkEditRows(editNow))
		assert.Equal(t, 1, g.woken(conv))
	})
	t.Run("a watched row is read, a failed read keeps it", func(t *testing.T) {
		g := newEditRig(t)
		conv, _ := editAnswer(t, g.d, "complete")
		addEditRow(t, g.d, conv, tool, "pending", editNow, time.Time{})
		g.subscribed(t, conv)
		require.NoError(t, g.read.Close())
		require.Error(t, g.r.checkEditRows(editNow))
		require.Error(t, g.r.checkEditRows(editNow), "still watched")
		assert.Zero(t, g.woken(conv))
	})
	t.Run("no subscriber, no read", func(t *testing.T) {
		g := newEditRig(t)
		conv, _ := editAnswer(t, g.d, "complete")
		addEditRow(t, g.d, conv, tool, "pending", editNow, time.Time{})
		require.NoError(t, g.read.Close())
		require.NoError(t, g.r.checkEditRows(editNow))
	})
	t.Run("a closed subscription is no longer watched", func(t *testing.T) {
		g := newEditRig(t)
		conv, _ := editAnswer(t, g.d, "complete")
		addEditRow(t, g.d, conv, tool, "pending", editNow, time.Time{})
		g.subscribed(t, conv).Close()
		require.NoError(t, g.read.Close())
		require.NoError(t, g.r.checkEditRows(editNow))
	})
	t.Run("only a stranded row or another tool's, no read", func(t *testing.T) {
		g := newEditRig(t)
		conv, _ := editAnswer(t, g.d, "complete")
		addEditRow(t, g.d, conv, tool, "executing", editNow.Add(-time.Hour), editNow.Add(-10*time.Minute))
		addEditRow(t, g.d, conv, "create_jira_issue", "pending", editNow, time.Time{})
		g.subscribed(t, conv)
		require.NoError(t, g.read.Close())
		require.NoError(t, g.r.checkEditRows(editNow))
		assert.Zero(t, g.woken(conv))
	})
	t.Run("a row that strands wakes once and is left", func(t *testing.T) {
		g := newEditRig(t)
		conv, _ := editAnswer(t, g.d, "complete")
		addEditRow(t, g.d, conv, tool, "executing", editNow, editNow)
		g.subscribed(t, conv)
		require.NoError(t, g.r.checkEditRows(editNow.Add(10*time.Minute-time.Second)))
		assert.Zero(t, g.woken(conv))
		require.NoError(t, g.read.Close())
		require.NoError(t, g.r.checkEditRows(editNow.Add(10*time.Minute)))
		assert.Equal(t, 1, g.woken(conv), "the card now says Interrupted")
		require.NoError(t, g.r.checkEditRows(editNow.Add(11*time.Minute)))
		assert.Equal(t, 1, g.woken(conv))
	})
}

// TestEngine_EditRowsTicker: the once-a-second reader brings a settled card
// to the subscriber, stops when nothing is watched, starts again with the
// next open row, and ends with the engine.
func TestEngine_EditRowsTicker(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newRig(t, fakeOpts{})
		ticking := func() bool { g.r.subMu.Lock(); defer g.r.subMu.Unlock(); return g.r.editRowsTicking }
		conv, _ := editAnswer(t, g.d, "complete")
		sub := g.r.Subscribe(Target{Conversation: conv}, Client{})
		rec := record(sub)
		synctest.Wait()
		assert.False(t, ticking(), "no open row")

		id := addEditRow(t, g.d, conv, "artifact_edit", "pending", time.Now(), time.Time{})
		g.r.changed(conv)
		time.Sleep(time.Second)
		synctest.Wait()
		assert.True(t, ticking())
		mustExec(t, g.d, `UPDATE agent_actions SET status = 'rejected' WHERE id = ?`, id)
		time.Sleep(2 * time.Second)
		synctest.Wait()
		snaps := rec.of(EventSnapshot)
		last := snaps[len(snaps)-1].ev.Snapshot
		require.Len(t, last.Actions, 1)
		assert.Equal(t, "rejected", last.Actions[0].Status)
		assert.False(t, ticking(), "nothing left to watch")

		addEditRow(t, g.d, conv, "artifact_edit", "pending", time.Now(), time.Time{})
		g.r.changed(conv)
		time.Sleep(time.Second)
		synctest.Wait()
		assert.True(t, ticking(), "started again")
		// The host closes with a card still open: Close waits for the reader,
		// and the bubble fails if a goroutine is left.
		require.NoError(t, g.r.Close(context.Background()))
		assert.False(t, ticking())
		<-rec.done

		// The host is back: the first read of a new subscription watches it.
		g.r = g.newEngine()
		rec = record(g.r.Subscribe(Target{Conversation: conv}, Client{}))
		synctest.Wait()
		assert.True(t, ticking())
		mustExec(t, g.d, `UPDATE agent_actions SET status = 'rejected'`)
		time.Sleep(2 * time.Second)
		synctest.Wait()
		snaps = rec.of(EventSnapshot)
		last = snaps[len(snaps)-1].ev.Snapshot
		assert.Equal(t, "rejected", last.Actions[1].Status)
		require.NoError(t, g.r.Close(context.Background()))
		<-rec.done
	})
}

// TestLIVE01_ArtifactEditLeavesNoTextInActions: however an edit ends, no
// column of its agent_actions row and of its step, the chat's or a helper's,
// holds the text of it: that text may be Slack Live's, and none of the tables
// is marked or purged with the chat (BEHAVIOR LIVE-01 — see docs/inventory/chat.md).
func TestLIVE01_ArtifactEditLeavesNoTextInActions(t *testing.T) {
	const marker = "LIVE-MARKER"
	call := func(base int, old string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"key":"q4","base_version":%d,"edits":[{"old_text":%q,"new_text":%q}],"reason":%q}`,
			base, old, marker+" new", marker+" reason"))
	}
	for name, tc := range map[string]struct {
		trust, status string
		old           string
		end           func(*testing.T, *db.DB, *tools.Registry, int64)
		attribute     string // set on the call when not empty
	}{
		"applied": {"execute", "applied", marker + " old", nil, ""},
		"failed":  {"execute", "failed", marker + " missing", nil, ""},
		// The owner is told what is allowed, never the name the model wrote.
		"unknown attribute": {"execute", "failed", marker + " old", nil, marker + " attribute"},
		"rejected": {"ask", "rejected", marker + " old", func(t *testing.T, _ *db.DB, reg *tools.Registry, id int64) {
			ok, err := reg.Reject(id)
			require.NoError(t, err)
			require.True(t, ok)
		}, ""},
		"7-day close": {"ask", "failed", marker + " old", func(t *testing.T, d *db.DB, _ *tools.Registry, _ int64) {
			closed, err := d.CloseStaleAgentActions(time.Now().Add(8 * 24 * time.Hour))
			require.NoError(t, err)
			require.Len(t, closed.Expired, 1)
		}, ""},
		"--force": {"ask", "failed", marker + " old", func(t *testing.T, d *db.DB, _ *tools.Registry, id int64) {
			mustExec(t, d, `UPDATE agent_actions SET status = 'executing' WHERE id = ?`, id)
			ok, err := d.TransitionAgentAction(id, []string{"executing"}, "failed", "", "reclaimed after an interrupted apply")
			require.NoError(t, err)
			require.True(t, ok)
		}, ""},
		"scrub": {"ask", "executing", marker + " old", func(t *testing.T, d *db.DB, _ *tools.Registry, id int64) {
			mustExec(t, d, `UPDATE agent_actions SET status = 'executing' WHERE id = ?`, id)
			n, err := d.ScrubStrandedArtifactEdits(time.Now().Add(time.Hour))
			require.NoError(t, err)
			require.EqualValues(t, 1, n)
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			d := openDB(t)
			reg := tools.New(d)
			require.NoError(t, reg.Register(tools.NewArtifactEdit()))
			mustExec(t, d, `INSERT INTO tool_trust (tool, surface, trust) VALUES ('artifact_edit', 'main', ?)
				ON CONFLICT (tool, surface) DO UPDATE SET trust = excluded.trust`, tc.trust)
			conv, earlier := editAnswer(t, d, "complete")
			mustExec(t, d, `INSERT INTO chat_artifacts (conversation_id, message_id, artifact_key, version, kind, title, content, created_at)
				VALUES (?, ?, 'q4', 3, 'document', 'Q4 plan', ?, 1)`, conv, earlier, marker+" old\nrest\n")
			store := chatstore.New(d, db.ChatLeaseHub, "h")
			st, err := store.Start(context.Background(), chatstore.StartRequest{ConversationID: conv, Mode: chatstore.ModeSend, Text: "change it"})
			require.NoError(t, err)
			args := call(3, tc.old)
			if tc.attribute != "" {
				args = json.RawMessage(fmt.Sprintf(`{"attributes":{%q:%q},`, tc.attribute, marker+" value") + string(args[1:]))
			}
			turn := store.Turn(st)
			require.NoError(t, turn.Apply(chat.Event{Type: chat.EventToolStart, TurnID: st.TurnID, ID: "e1",
				Name: "mcp__watchtower__artifact_edit", Args: args}))
			require.NoError(t, turn.Apply(chat.Event{Type: chat.EventHelperToolStart, TurnID: st.TurnID, HelperID: "agent-1", ID: "he1",
				Name: "mcp__watchtower__artifact_edit", Args: args}))
			rc, err := reg.Propose(context.Background(), "artifact_edit", args,
				tools.Binding{Surface: "main", ConversationID: conv, TurnID: st.TurnID})
			require.NoError(t, err)
			if tc.end != nil {
				require.Equal(t, "pending", rc.Status)
				require.Contains(t, dumpRows(t, d, "agent_actions"), marker, "the waiting card shows the text")
				tc.end(t, d, reg, rc.ActionID)
			}
			row, err := d.GetAgentAction(rc.ActionID)
			require.NoError(t, err)
			assert.Equal(t, tc.status, row.Status, row.Error)
			assert.NotContains(t, dumpRows(t, d, "agent_actions"), marker)
			steps := dumpRows(t, d, "chat_turn_steps")
			assert.NotContains(t, steps, marker)
			assert.Contains(t, steps, `"edit_count":1`)
			assert.NotContains(t, dumpRows(t, d, "chat_turn_helpers"), marker)
			helperSteps := dumpRows(t, d, "chat_turn_helper_events")
			assert.NotContains(t, helperSteps, marker)
			assert.Contains(t, helperSteps, `"edit_count":1`)
		})
	}
}

// dumpRows is every column of every row of table, as text.
func dumpRows(t *testing.T, d *db.DB, table string) string {
	t.Helper()
	rows, err := d.Query(`SELECT * FROM ` + table)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	cols, err := rows.Columns()
	require.NoError(t, err)
	var out strings.Builder
	for rows.Next() {
		vals := make([]sql.NullString, len(cols))
		dest := make([]any, len(cols))
		for i := range vals {
			dest[i] = &vals[i]
		}
		require.NoError(t, rows.Scan(dest...))
		for i, v := range vals {
			fmt.Fprintf(&out, "%s=%s\n", cols[i], v.String)
		}
	}
	require.NoError(t, rows.Err())
	return out.String()
}
