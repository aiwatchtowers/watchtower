package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// fixedNoon is noon, local time, of 2026-12-01 plus days: the feed folds by
// the local day.
func fixedNoon(days int) time.Time { return time.Date(2026, 12, 1+days, 12, 0, 0, 0, time.Local) }

func at(days, hour, minute, second int) time.Time {
	return time.Date(2026, 12, 1+days, hour, minute, second, 0, time.Local)
}

func ids(entries []Entry) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.ID
	}
	return out
}

func newMergeItem(t *testing.T, d *db.DB, wb, session int64, created, since time.Time) int64 {
	t.Helper()
	tgt := newTarget(t, d, wb, "Billing", "in_review")
	return exec(t, d, `INSERT INTO watchman_items (workbench_id, session_id, target_id, kind, ref_kind, ref_id, state,
		created_at, owner_merge_since, owner_merge_card) VALUES (?, ?, ?, 'merge', 'target', ?, 'queued', ?, ?, ?)`,
		wb, session, tgt, tgt, stamp(created), stamp(since),
		`{"pr":12,"base":"main","branch":"feature/billing","title":"Billing","has_ci":true}`)
}

func TestOrchestratorFeed_Merges(t *testing.T) {
	d := db.OpenTestDB(t)
	wb, other := newWorkbench(t, d), newWorkbench(t, d)
	s1, s2 := newSession(t, d, wb, "Build billing", 0), newSession(t, d, wb, "Docs", 0)
	conv := newChat(t, d, wb)

	coach := newCoach(t, d, wb, "Shorter briefs", at(0, 8, 0, 0))
	declined := newCoach(t, d, wb, "Declined one", at(0, 8, 0, 0))
	exec(t, d, `UPDATE coach_proposals SET status = 'declined' WHERE id = ?`, declined)
	i1 := newItem(t, d, wb, s1, "Use EUR?", at(0, 10, 0, 0))
	i2 := newItem(t, d, wb, s1, "Ship it?", at(0, 11, 0, 0))
	dec := newDecision(t, d, wb, s1, "Kept the old API", at(0, 12, 0, 0))
	exec(t, d, `INSERT INTO session_decisions (workbench_id, session_id, decided_by, decision, created_at)
		VALUES (?, ?, 'owner', 'Owner said so', ?)`, wb, s1, stamp(at(0, 12, 30, 0)))
	newItem(t, d, wb, s2, "Which page?", at(0, 10, 30, 0))
	newItem(t, d, wb, s1, "Retry?", at(1, 10, 0, 0))
	cleared := newAction(t, d, conv, wb, "move_target", "turn-0", at(1, 15, 0, 0))
	m1 := newMessage(t, d, conv, "user", "Stop the docs session", "turn-1", at(2, 9, 0, 0))
	kept := newAction(t, d, conv, wb, "stop_session", "turn-1", at(2, 9, 0, 30))
	m2 := newMessage(t, d, conv, "assistant", "Stopped #2", "turn-1", at(2, 9, 1, 0))
	arm(t, d, "session", s1)
	merge := newMergeItem(t, d, wb, s1, at(2, 8, 0, 0), at(2, 10, 0, 0))

	// Another workbench's rows of every kind.
	osess := newSession(t, d, other, "Other", 0)
	oconv := newChat(t, d, other)
	newMessage(t, d, oconv, "user", "elsewhere", "turn-9", at(2, 9, 0, 0))
	newAction(t, d, oconv, other, "stop_session", "turn-9", at(2, 9, 0, 0))
	newItem(t, d, other, osess, "elsewhere", at(0, 10, 0, 0))
	newDecision(t, d, other, osess, "elsewhere", at(0, 10, 0, 0))
	newCoach(t, d, other, "Elsewhere", at(0, 8, 0, 0))
	arm(t, d, "session", osess)
	newMergeItem(t, d, other, osess, at(2, 8, 0, 0), at(2, 10, 0, 0))

	day := func(days int) string { return at(days, 12, 0, 0).Format(time.DateOnly) }
	entries, err := Feed(context.Background(), d, wb, time.Time{})
	require.NoError(t, err)
	assert.Equal(t, []string{
		fmt.Sprintf("coach-%d", coach),
		fmt.Sprintf("watchman-%d-%s", s2, day(0)),
		fmt.Sprintf("watchman-%d-%s", s1, day(0)),
		fmt.Sprintf("watchman-%d-%s", s1, day(1)),
		fmt.Sprintf("action-%d", cleared),
		fmt.Sprintf("watchman-%d-%s", s1, day(2)),
		fmt.Sprintf("message-%d", m1),
		fmt.Sprintf("action-%d", kept),
		fmt.Sprintf("message-%d", m2),
		fmt.Sprintf("merge-%d", merge),
	}, ids(entries))

	byID := map[string]Entry{}
	for _, e := range entries {
		byID[e.ID] = e
	}
	group := byID[fmt.Sprintf("watchman-%d-%s", s1, day(0))]
	require.NotNil(t, group.Watchman)
	assert.Equal(t, EntryWatchman, group.Kind)
	assert.Equal(t, "Build billing", group.Watchman.SessionTitle)
	assert.True(t, group.At.Equal(at(0, 12, 0, 0)), "a group stands at its newest entry")
	require.Len(t, group.Watchman.Items, 3)
	assert.Equal(t, []int64{i1, i2, dec}, []int64{group.Watchman.Items[0].ID, group.Watchman.Items[1].ID, group.Watchman.Items[2].ID})
	assert.Equal(t, "decision", group.Watchman.Items[2].Source)
	assert.Equal(t, "Kept the old API", group.Watchman.Items[2].Decision)
	assert.Equal(t, "Use EUR?", group.Watchman.Items[0].Question)

	assert.True(t, byID[fmt.Sprintf("action-%d", cleared)].Action.Cleared, "its messages were cleared")
	assert.False(t, byID[fmt.Sprintf("action-%d", kept)].Action.Cleared)
	assert.Equal(t, "stop_session", byID[fmt.Sprintf("action-%d", kept)].Action.Tool)
	assert.Equal(t, "Stopped #2", byID[fmt.Sprintf("message-%d", m2)].Message.Text)
	assert.Equal(t, "Shorter briefs", byID[fmt.Sprintf("coach-%d", coach)].Coach.Title)
	mc := byID[fmt.Sprintf("merge-%d", merge)].Merge
	require.NotNil(t, mc)
	assert.Equal(t, 12, mc.Card.PR)
	assert.Equal(t, "feature/billing", mc.Card.Branch)

	// since drops the older events; open cards stay whatever their age.
	recent, err := Feed(context.Background(), d, wb, at(2, 0, 0, 0))
	require.NoError(t, err)
	assert.Equal(t, []string{
		fmt.Sprintf("coach-%d", coach),
		fmt.Sprintf("watchman-%d-%s", s1, day(2)),
		fmt.Sprintf("message-%d", m1),
		fmt.Sprintf("action-%d", kept),
		fmt.Sprintf("message-%d", m2),
		fmt.Sprintf("merge-%d", merge),
	}, ids(recent))
}

func TestOrchestratorFeed_MergeCardOnlyWhileArmed(t *testing.T) {
	d := db.OpenTestDB(t)
	wb := newWorkbench(t, d)
	s := newSession(t, d, wb, "Build billing", 0)
	arm(t, d, "session", s)
	merge := newMergeItem(t, d, wb, s, at(0, 8, 0, 0), at(0, 10, 0, 0))

	entries, err := Feed(context.Background(), d, wb, time.Time{})
	require.NoError(t, err)
	assert.Contains(t, ids(entries), fmt.Sprintf("merge-%d", merge))

	exec(t, d, `DELETE FROM watchman_arming WHERE scope = 'session' AND ref_id = ?`, s) // take-back
	entries, err = Feed(context.Background(), d, wb, time.Time{})
	require.NoError(t, err)
	for _, e := range entries {
		assert.NotEqual(t, EntryMerge, e.Kind)
	}
}

// A merged-away workbench's chat moved here keeps its actions: they show,
// marked with the workbench they acted on.
func TestOrchestratorFeed_MovedChatKeepsItsActions(t *testing.T) {
	d := db.OpenTestDB(t)
	wb, gone := newWorkbench(t, d), newWorkbench(t, d)
	conv := newChat(t, d, gone)
	newMessage(t, d, conv, "user", "Move it", "turn-1", at(0, 9, 0, 0))
	act := newAction(t, d, conv, gone, "move_target", "turn-1", at(0, 9, 0, 1))
	exec(t, d, `UPDATE chat_conversations SET context_id = CAST(? AS TEXT) WHERE id = ?`, wb, conv)

	entries, err := Feed(context.Background(), d, wb, time.Time{})
	require.NoError(t, err)
	require.Len(t, entries, 2)
	require.NotNil(t, entries[1].Action)
	assert.Equal(t, fmt.Sprintf("action-%d", act), entries[1].ID)
	assert.Equal(t, gone, entries[1].Action.MovedFrom)

	own := newAction(t, d, conv, wb, "move_target", "turn-1", at(0, 9, 0, 2))
	entries, err = Feed(context.Background(), d, wb, time.Time{})
	require.NoError(t, err)
	require.Len(t, entries, 3)
	assert.Equal(t, fmt.Sprintf("action-%d", own), entries[2].ID)
	assert.Zero(t, entries[2].Action.MovedFrom)
}

// An action's created_at keeps whole seconds; its turn's message a fraction.
// The action still follows its request, and ids order numerically.
func TestOrchestratorFeed_TurnOrder(t *testing.T) {
	d := db.OpenTestDB(t)
	wb := newWorkbench(t, d)
	conv := newChat(t, d, wb)
	ask := newMessage(t, d, conv, "user", "Stop it", "turn-1", at(0, 9, 0, 0).Add(700*time.Millisecond))
	act := newAction(t, d, conv, wb, "stop_session", "turn-1", at(0, 9, 0, 0))
	reply := newMessage(t, d, conv, "assistant", "Stopped", "turn-1", at(0, 9, 0, 1))
	var same []string
	for range 10 {
		same = append(same, fmt.Sprintf("message-%d", newMessage(t, d, conv, "user", "x", "turn-2", at(0, 10, 0, 0))))
	}
	entries, err := Feed(context.Background(), d, wb, time.Time{})
	require.NoError(t, err)
	want := append([]string{fmt.Sprintf("message-%d", ask), fmt.Sprintf("action-%d", act), fmt.Sprintf("message-%d", reply)}, same...)
	assert.Equal(t, want, ids(entries))
}

func TestOrchestratorFeed_SessionlessItemsFoldByTarget(t *testing.T) {
	d := db.OpenTestDB(t)
	wb := newWorkbench(t, d)
	a, b := newTarget(t, d, wb, "A", "todo"), newTarget(t, d, wb, "B", "todo")
	ia := newItem(t, d, wb, 0, "On A?", at(0, 10, 0, 0))
	ib := newItem(t, d, wb, 0, "On B?", at(0, 11, 0, 0))
	exec(t, d, `UPDATE watchman_items SET target_id = ? WHERE id = ?`, a, ia)
	exec(t, d, `UPDATE watchman_items SET target_id = ? WHERE id = ?`, b, ib)
	entries, err := Feed(context.Background(), d, wb, time.Time{})
	require.NoError(t, err)
	day := at(0, 0, 0, 0).Format(time.DateOnly)
	assert.Equal(t, []string{fmt.Sprintf("watchman-target-%d-%s", a, day), fmt.Sprintf("watchman-target-%d-%s", b, day)}, ids(entries))
	assert.Equal(t, a, entries[0].Watchman.TargetID)
}

// The phone reads unsure from the feed: the Mac reads it from the journal.
func TestOrchestratorFeed_ItemsCarryUnsure(t *testing.T) {
	d := db.OpenTestDB(t)
	wb := newWorkbench(t, d)
	sure := newItem(t, d, wb, 0, "Sure?", at(0, 10, 0, 0))
	unsure := newItem(t, d, wb, 0, "Unsure?", at(0, 11, 0, 0))
	exec(t, d, `UPDATE watchman_items SET unsure = 0 WHERE id = ?`, sure)
	exec(t, d, `UPDATE watchman_items SET unsure = 1 WHERE id = ?`, unsure)
	entries, err := Feed(context.Background(), d, wb, time.Time{})
	require.NoError(t, err)
	require.Len(t, entries, 1)
	got := map[int64]bool{}
	for _, it := range entries[0].Watchman.Items {
		got[it.ID] = it.Unsure
	}
	assert.Equal(t, map[int64]bool{sure: false, unsure: true}, got)
}

// The owner's OK / Correct… reaches the feed: the phone's "decide there" pointer clears on it.
func TestOrchestratorFeed_ItemsCarryFeedback(t *testing.T) {
	d := db.OpenTestDB(t)
	wb := newWorkbench(t, d)
	owed := newItem(t, d, wb, 0, "Owed?", at(0, 10, 0, 0))
	judged := newItem(t, d, wb, 0, "Judged?", at(0, 11, 0, 0))
	exec(t, d, `UPDATE watchman_items SET feedback = 'corrected' WHERE id = ?`, judged)
	entries, err := Feed(context.Background(), d, wb, time.Time{})
	require.NoError(t, err)
	require.Len(t, entries, 1)
	got := map[int64]string{}
	for _, it := range entries[0].Watchman.Items {
		got[it.ID] = it.Feedback
	}
	assert.Equal(t, map[int64]string{owed: "", judged: "corrected"}, got)
}

func TestOrchestratorFeed_FinishedMergeHasNoCard(t *testing.T) {
	d := db.OpenTestDB(t)
	wb := newWorkbench(t, d)
	s := newSession(t, d, wb, "Build billing", 0)
	arm(t, d, "session", s)
	merge := newMergeItem(t, d, wb, s, at(0, 8, 0, 0), at(0, 10, 0, 0))
	exec(t, d, `UPDATE watchman_items SET state = 'done', outcome = 'answered' WHERE id = ?`, merge)
	entries, err := Feed(context.Background(), d, wb, time.Time{})
	require.NoError(t, err)
	for _, e := range entries {
		assert.NotEqual(t, EntryMerge, e.Kind)
	}
}

// A client re-sorting the serialized feed by sort_key alone gets Feed's order.
func TestOrchestratorFeed_SortKeyRecoversTheOrder(t *testing.T) {
	d := db.OpenTestDB(t)
	wb := newWorkbench(t, d)
	s := newSession(t, d, wb, "Build billing", 0)
	conv := newChat(t, d, wb)
	newMessage(t, d, conv, "user", "Stop it", "turn-1", at(0, 9, 0, 0).Add(700*time.Millisecond))
	newAction(t, d, conv, wb, "stop_session", "turn-1", at(0, 9, 0, 0))
	newMessage(t, d, conv, "assistant", "Stopped", "turn-1", at(0, 9, 0, 1))
	for range 10 {
		newMessage(t, d, conv, "user", "x", "turn-2", at(0, 10, 0, 0))
	}
	newItem(t, d, wb, s, "Use EUR?", at(0, 10, 0, 0))
	newCoach(t, d, wb, "Shorter briefs", at(0, 10, 0, 0))
	entries, err := Feed(context.Background(), d, wb, time.Time{})
	require.NoError(t, err)
	require.Len(t, entries, 15)

	raw, err := json.Marshal(entries)
	require.NoError(t, err)
	var got []struct {
		ID      string `json:"id"`
		SortKey string `json:"sort_key"`
	}
	require.NoError(t, json.Unmarshal(raw, &got))
	rand.New(rand.NewPCG(1, 2)).Shuffle(len(got), func(i, j int) { got[i], got[j] = got[j], got[i] })
	sort.Slice(got, func(i, j int) bool { return got[i].SortKey < got[j].SortKey })
	resorted := make([]string, len(got))
	for i, e := range got {
		resorted[i] = e.ID
	}
	assert.Equal(t, ids(entries), resorted)
}

// TestOrchestratorFeed_SharedCases runs testdata/feed_cases.json, which the
// Desktop's OrchestratorFeedQueriesTests runs too: both reads give the same
// entries in the same order.
func TestOrchestratorFeed_SharedCases(t *testing.T) {
	// The cases' days are UTC days: pin the zone the groups' days are read
	// in, as the Swift side passes UTC (an item at 09:00Z is the day before
	// in UTC-10).
	local := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = local })
	raw, err := os.ReadFile("testdata/feed_cases.json")
	require.NoError(t, err)
	var file struct {
		Cases []struct {
			Name        string   `json:"name"`
			WorkbenchID int64    `json:"workbench_id"`
			Since       string   `json:"since"`
			SQL         []string `json:"sql"`
			Want        []string `json:"want"`
		} `json:"cases"`
	}
	require.NoError(t, json.Unmarshal(raw, &file))
	require.NotEmpty(t, file.Cases)
	for _, c := range file.Cases {
		t.Run(c.Name, func(t *testing.T) {
			d := db.OpenTestDB(t)
			for _, q := range c.SQL {
				_, err := d.Exec(q)
				require.NoError(t, err, q)
			}
			since, err := time.Parse(time.RFC3339Nano, c.Since)
			require.NoError(t, err)
			entries, err := Feed(context.Background(), d, c.WorkbenchID, since)
			require.NoError(t, err)
			assert.Equal(t, c.Want, ids(entries))
		})
	}
}

// TestFeed_MessageCarriesItsFiles: an owner message of the console chat
// lists its bound files (id, name, mime, size) in id order; a message with
// none, and a still-pending file, add nothing; the JSON leaves the key out
// when there are none (#3014 A6).
func TestFeed_MessageCarriesItsFiles(t *testing.T) {
	d := db.OpenTestDB(t)
	wb := newWorkbench(t, d)
	conv := newChat(t, d, wb)
	ask := newMessage(t, d, conv, "user", "Look", "turn-1", at(0, 9, 0, 0))
	reply := newMessage(t, d, conv, "assistant", "Seen", "turn-1", at(0, 9, 0, 1))
	file := func(msg any, name, mime string, size int64) int64 {
		return exec(t, d, `INSERT INTO chat_attachments (conversation_id, message_id, name, mime, size, path, sha256, created_at)
			VALUES (?, ?, ?, ?, ?, '/tmp/x/'||?, 'ab', 0)`, conv, msg, name, mime, size, name)
	}
	shot := file(ask, "shot.png", "image/png", 10)
	notes := file(ask, "notes.md", "text/markdown", 20)
	file(nil, "pending.png", "image/png", 30)

	entries, err := Feed(context.Background(), d, wb, time.Time{})
	require.NoError(t, err)
	require.Len(t, entries, 2)
	assert.Equal(t, []MessageFile{{ID: shot, Name: "shot.png", Mime: "image/png", Size: 10},
		{ID: notes, Name: "notes.md", Mime: "text/markdown", Size: 20}}, entries[0].Message.Attachments)
	assert.Equal(t, reply, entries[1].Message.MessageID)
	assert.Empty(t, entries[1].Message.Attachments)
	b, err := json.Marshal(entries[1].Message)
	require.NoError(t, err)
	assert.NotContains(t, string(b), "attachments")
	b, err = json.Marshal(entries[0].Message)
	require.NoError(t, err)
	assert.Contains(t, string(b), `"attachments":[{"id":`)
}
