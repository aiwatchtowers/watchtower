package db

import (
	"testing"

	"github.com/stretchr/testify/require"

	"watchtower/internal/asks"
)

// wmDoneItem inserts a finished item straight into the table: the settle
// reads only its kind, ref, outcome, round and delivery.
func wmDoneItem(t *testing.T, d *DB, kind, refKind string, refID int64, outcome, delivery string, round int64) int64 {
	t.Helper()
	var roundID any
	if round != 0 {
		roundID = round
	}
	res, err := d.Exec(`INSERT INTO watchman_items (workbench_id, kind, ref_kind, ref_id, state, outcome, delivery, round_id, created_at)
		VALUES (1, ?, ?, ?, 'done', ?, ?, ?, '2026-11-01T10:00:00.000Z')`, kind, refKind, refID, outcome, delivery, roundID)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func wmRound(t *testing.T, d *DB, status string) int64 {
	t.Helper()
	res, err := d.Exec(`INSERT INTO review_rounds (project_id, folder_root, base_sha, tree_sha, status)
		VALUES (1, '/tmp/acme', 'b', 't', ?)`, status)
	require.NoError(t, err)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return id
}

func wmDelivery(t *testing.T, d *DB, id int64) string {
	t.Helper()
	var v string
	require.NoError(t, d.QueryRow(`SELECT delivery FROM watchman_items WHERE id = ?`, id).Scan(&v))
	return v
}

// TestSettleWatchmanDeliveries (P29): at the daemon's start a held or never
// noted answer or round line gets its outcome, read by the agent →
// submitted, not read → unknown; an ask whose line still waits in this
// process keeps 'held'; items whose line the answerer never sent keep their
// value; a second run changes nothing.
func TestSettleWatchmanDeliveries(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	ask := func(status string) int64 {
		id := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: 1, Kind: asks.KindQuestion, Title: "q"})
		markAskAnswered(t, d, id)
		if status == "delivered" {
			ok, err := d.MarkOwnerAskDelivered(1, id)
			require.NoError(t, err)
			require.True(t, ok)
		}
		return id
	}
	type row struct {
		name string
		id   int64
		want string
	}
	var rows []row
	sess := int64(100)
	next := func() int64 { sess++; return sess }
	for _, delivery := range []string{"held", ""} {
		rows = append(rows,
			row{"ask read, " + delivery, wmDoneItem(t, d, "ask", "ask", ask("delivered"), "answered", delivery, 0), "submitted"},
			row{"ask not read, " + delivery, wmDoneItem(t, d, "ask", "ask", ask("answered"), "answered", delivery, 0), "unknown"},
			row{"review doc read, " + delivery, wmDoneItem(t, d, "review_doc", "ask", ask("delivered"), "approved", delivery, 0), "submitted"},
			row{"round read, " + delivery, wmDoneItem(t, d, "review_code", "session", next(), "changes", delivery, wmRound(t, d, "delivered")), "submitted"},
			row{"round not read, " + delivery, wmDoneItem(t, d, "review_code", "session", next(), "approved", delivery, wmRound(t, d, "sent")), "unknown"},
		)
	}
	pending := ask("answered")
	rows = append(rows,
		row{"pending ask", wmDoneItem(t, d, "ask", "ask", pending, "answered", "held", 0), "held"},
		row{"parked", wmDoneItem(t, d, "ask", "ask", ask("answered"), "parked", "", 0), ""},
		row{"handed", wmDoneItem(t, d, "ask", "ask", ask("answered"), "handed", "held", 0), "held"},
		row{"owner_first", wmDoneItem(t, d, "review_code", "session", 9, "owner_first", "", wmRound(t, d, "sent")), ""},
		row{"merge", wmDoneItem(t, d, "merge", "round", wmRound(t, d, "sent"), "merged", "held", 0), "held"},
		row{"relevance", wmDoneItem(t, d, "relevance", "target", 3, "answered", "held", 0), "held"},
		row{"already noted", wmDoneItem(t, d, "ask", "ask", ask("answered"), "answered", "no_session", 0), "no_session"},
	)
	require.NoError(t, d.SettleWatchmanDeliveries([]int64{pending}))
	for _, r := range rows {
		require.Equal(t, r.want, wmDelivery(t, d, r.id), r.name)
	}
	// The agent reads an unknown ask now: a second run changes nothing.
	_, err := d.Exec(`UPDATE owner_asks SET status = 'delivered' WHERE status = 'answered'`)
	require.NoError(t, err)
	require.NoError(t, d.SettleWatchmanDeliveries(nil))
	for _, r := range rows {
		if r.name == "pending ask" {
			require.Equal(t, "submitted", wmDelivery(t, d, r.id), "no longer pending: settled")
			continue
		}
		require.Equal(t, r.want, wmDelivery(t, d, r.id), r.name+" (second run)")
	}
}

func TestNoteWatchmanHeldDelivery(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	round := wmRound(t, d, "sent")
	askItem := wmDoneItem(t, d, "ask", "ask", 41, "answered", "held", 0)
	other := wmDoneItem(t, d, "ask", "ask", 42, "answered", "held", 0)
	roundItem := wmDoneItem(t, d, "review_code", "session", 7, "changes", "", round)
	noted := wmDoneItem(t, d, "ask", "ask", 43, "answered", "typed", 0)
	require.NoError(t, d.NoteWatchmanHeldDelivery(41, 0, "unknown"))
	require.NoError(t, d.NoteWatchmanHeldDelivery(0, round, "submitted"))
	require.NoError(t, d.NoteWatchmanHeldDelivery(43, 0, "unknown"))
	require.Equal(t, "unknown", wmDelivery(t, d, askItem))
	require.Equal(t, "held", wmDelivery(t, d, other), "another ask's item")
	require.Equal(t, "submitted", wmDelivery(t, d, roundItem), "a retry that ends before the first note")
	require.Equal(t, "typed", wmDelivery(t, d, noted), "an outcome already noted stays")
	// The first note comes late: held never replaces the outcome.
	require.NoError(t, d.NoteWatchmanItemDelivery(roundItem, "held"))
	require.Equal(t, "submitted", wmDelivery(t, d, roundItem))
	require.NoError(t, d.NoteWatchmanItemDelivery(other, "held"))
	require.Equal(t, "held", wmDelivery(t, d, other))
}

func TestMarkAskLineUnknown(t *testing.T) {
	d := openTestDB(t)
	wmTestWorkbench(t, d, 1)
	answered := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: 1, Kind: asks.KindQuestion, Title: "a"})
	markAskAnswered(t, d, answered)
	delivered := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: 1, Kind: asks.KindQuestion, Title: "b"})
	markAskAnswered(t, d, delivered)
	_, err := d.MarkOwnerAskDelivered(1, delivered)
	require.NoError(t, err)
	open := mustInsertAsk(t, d, OwnerAsk{WorkbenchID: 1, Kind: asks.KindQuestion, Title: "c"})
	for _, id := range []int64{answered, delivered, open} {
		require.NoError(t, d.MarkAskLineUnknown(id))
	}
	mark := func(id int64) int {
		var v int
		require.NoError(t, d.QueryRow(`SELECT line_unknown FROM owner_asks WHERE id = ?`, id).Scan(&v))
		return v
	}
	require.Equal(t, 1, mark(answered))
	require.Equal(t, 0, mark(delivered))
	require.Equal(t, 0, mark(open))
}
