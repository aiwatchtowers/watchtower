package journal

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/peer"
)

// crashAfterSave saves through S, then fails: the host closed after the
// record landed and before Ship marked the seq.
type crashAfterSave struct{ S RecordSaver }

func (c crashAfterSave) SaveRecord(ctx context.Context, name string, plain []byte) (uint64, error) {
	if _, err := c.S.SaveRecord(ctx, name, plain); err != nil {
		return 0, err
	}
	return 0, errors.New("host closed")
}

func (c crashAfterSave) ReplaceRecord(ctx context.Context, name string, plain []byte) (uint64, error) {
	if _, err := c.S.ReplaceRecord(ctx, name, plain); err != nil {
		return 0, err
	}
	return 0, errors.New("host closed")
}

// pullApply pulls every peer batch for self from the zone and applies it.
func pullApply(t *testing.T, d *sql.DB, h ApplyHost, saver TransportSaver) {
	t.Helper()
	got, err := Pull(t.Context(), saver.T, saver.Zone, singleKey{testKey}, h.Self, 0, nil)
	require.NoError(t, err)
	for _, b := range got.Batches {
		_, err := Apply(t.Context(), d, h, b, sameAccounts{})
		require.NoError(t, err)
	}
}

// A re-save of a seq after a crash before its mark keeps the first save's
// relay order (the relay holds the record already: Expect absent, the
// conflict's RecordSeq), so both hosts order the row alike and a peer edit
// saved in between converges.
func TestAOHResaveKeepsFirstRelayOrder(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	_, saver := memZone(t, now)
	p, a := journalDB(t), aohDB(t)
	inboxRow(t, p, a)
	ctx := context.Background()

	mustExec(t, p, `UPDATE inbox_items SET status = 'dismissed' WHERE id = 1`)
	bs := pack(t, testWriter(p), 1)
	require.Len(t, bs, 1)
	require.Error(t, testWriter(p).Ship(ctx, crashAfterSave{saver}, 1), "saved, then the host closed")

	// The AOH applies the landed seq 1 and edits the row after it.
	pullApply(t, a, atAOH, saver)
	require.Equal(t, "dismissed", inboxStatus(t, a))
	mustExec(t, a, `UPDATE inbox_items SET status = 'resolved' WHERE id = 1`)
	shipAll(t, aohWriter(a), saver, pack(t, aohWriter(a), 1))

	// The primary restarts and ships seq 1 again: same relay order.
	require.NoError(t, testWriter(p).Ship(ctx, saver, 1))
	var pOrder, aOrder int64
	require.NoError(t, p.QueryRow(`SELECT zone_seq FROM handback_row_order WHERE tbl = 'inbox_items'`).Scan(&pOrder))
	require.NoError(t, a.QueryRow(`SELECT zone_seq FROM handback_row_order WHERE tbl = 'inbox_items'`).Scan(&aOrder))
	assert.Less(t, pOrder, aOrder, "the primary's seq 1 keeps its first save's order, below the AOH's later edit")

	pullApply(t, p, atPrimary, saver)
	assert.Equal(t, "resolved", inboxStatus(t, p), "the later edit wins on the primary")
	assert.Equal(t, "resolved", inboxStatus(t, a), "and stays on the AOH")
}

// The same crash, but the primary pulls the AOH's later edit before it
// ships seq 1 again: Apply waits (WaitShipPending) while a seq it tried to
// save is not marked, as that seq's changes may already have a relay order
// the AOH compared against; once Ship marks it, the later edit applies and
// both hosts converge.
func TestAOHApplyAfterCrashedSaveWaitsForTheMark(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	_, saver := memZone(t, now)
	p, a := journalDB(t), aohDB(t)
	inboxRow(t, p, a)
	ctx := context.Background()

	mustExec(t, p, `UPDATE inbox_items SET status = 'dismissed' WHERE id = 1`)
	require.Len(t, pack(t, testWriter(p), 1), 1)
	require.Error(t, testWriter(p).Ship(ctx, crashAfterSave{saver}, 1), "saved, then the host closed")

	pullApply(t, a, atAOH, saver)
	require.Equal(t, "dismissed", inboxStatus(t, a))
	mustExec(t, a, `UPDATE inbox_items SET status = 'resolved' WHERE id = 1`)
	shipAll(t, aohWriter(a), saver, pack(t, aohWriter(a), 1))

	// The primary restarts and pulls before it ships again.
	got, err := Pull(ctx, saver.T, saver.Zone, singleKey{testKey}, testHost, 0, nil)
	require.NoError(t, err)
	require.Len(t, got.Batches, 1)
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	res, err := Apply(ctx, p, atPrimary, got.Batches[0], sameAccounts{})
	require.NoError(t, err)
	assert.Equal(t, ApplyResult{Waiting: WaitShipPending}, res)
	assert.Equal(t, "dismissed", inboxStatus(t, p), "nothing applied while the seq is unmarked")
	assert.Equal(t, 1, strings.Count(logged.String(), "waits for this host's seq 1 to be marked shipped"), "logged once, naming the seq: %s", logged.String())

	require.NoError(t, testWriter(p).Ship(ctx, saver, 1))
	pullApply(t, p, atPrimary, saver)
	assert.Equal(t, "resolved", inboxStatus(t, p), "the later edit wins on the primary")
	assert.Equal(t, "resolved", inboxStatus(t, a), "and stays on the AOH")
}

// Prune leaves a seq that crashed between its save and its mark, even once
// the peer applied it: only Ship's mark records the seq's relay order, and
// a pruned seq would never be marked. The next Ship marks it, records the
// order, and the next Prune takes it. A handback_ship_saving row left with
// no unshipped seq behind it is pruned too.
func TestAOHPruneKeepsSavedUnmarkedSeq(t *testing.T) {
	_, saver := memZone(t, time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	p, a := journalDB(t), aohDB(t)
	inboxRow(t, p, a)
	ctx := context.Background()

	mustExec(t, p, `UPDATE inbox_items SET status = 'dismissed' WHERE id = 1`)
	require.Len(t, pack(t, testWriter(p), 1), 1)
	require.Error(t, testWriter(p).Ship(ctx, crashAfterSave{saver}, 1), "saved, then the host closed")
	pullApply(t, a, atAOH, saver)
	require.Equal(t, "dismissed", inboxStatus(t, a), "the peer applied seq 1")

	require.NoError(t, Prune(ctx, p, testBaseline, 1))
	assert.Equal(t, 1, count(t, p, `SELECT COUNT(*) FROM handback_batches WHERE seq = 1`), "unmarked: kept")
	assert.Equal(t, 1, count(t, p, `SELECT COUNT(*) FROM handback_ship_saving WHERE seq = 1`))
	assert.Zero(t, count(t, p, `SELECT COUNT(*) FROM handback_row_order`))

	require.NoError(t, testWriter(p).Ship(ctx, saver, 1))
	assert.Equal(t, 1, count(t, p, `SELECT COUNT(*) FROM handback_row_order WHERE tbl = 'inbox_items'`), "the mark records the order")
	require.NoError(t, Prune(ctx, p, testBaseline, 1))
	assert.Zero(t, count(t, p, `SELECT COUNT(*) FROM handback_batches`))
	assert.Zero(t, count(t, p, `SELECT COUNT(*) FROM handback_log WHERE shipped_seq = 1`))

	mustExec(t, p, `INSERT INTO handback_ship_saving (baseline_id, seq) VALUES (?, 1)`, testBaseline)
	require.NoError(t, Prune(ctx, p, testBaseline, 1))
	assert.Zero(t, count(t, p, `SELECT COUNT(*) FROM handback_ship_saving`), "no seq behind it: pruned")
}

// failSaver fails every save before it reaches the relay: the host closed
// right after Ship's recheck committed.
type failSaver struct{}

func (failSaver) SaveRecord(context.Context, string, []byte) (uint64, error) {
	return 0, errors.New("host closed")
}

func (failSaver) ReplaceRecord(context.Context, string, []byte) (uint64, error) {
	return 0, errors.New("host closed")
}

// A retry whose recheck voids a fenced row of a record already saved on
// the relay (the first Ship saved it and crashed before the mark, then the
// lease was lost and the key changed after the cut-off) replaces that
// record with the filtered rows, at a new relay order, and records that
// order for the rows left; keep-first would leave the voided row there.
// The need to replace survives a crash between the recheck (which deleted
// the voided row) and the save.
func TestAOHShipVoidReplacesSavedRecord(t *testing.T) {
	f, saver := memZone(t, time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	d := journalDB(t)
	w := testWriter(d)
	w.Role = RoleAOH
	ctx := context.Background()
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('p', 'https://example.com/p-old.png')`)
	mustExec(t, d, `INSERT INTO ideas (id, kind, title) VALUES (7, 'idea', 'acme idea')`)
	mustExec(t, d, `UPDATE handback_log SET created_at = ?`, beforeCut)
	bs := pack(t, w, 1)
	require.Len(t, bs, 1)
	require.Equal(t, []string{peer.NoAccountTag}, bs[0].Tags)
	name := peer.JournalName(testBaseline, testHost, 1, peer.NoAccountTag)
	require.Error(t, w.Ship(ctx, crashAfterSave{saver}, 1), "saved, then the host closed")
	page, err := f.Changes(ctx, saver.Zone, 0)
	require.NoError(t, err)
	require.Len(t, page.Changed, 1)
	first := page.Changed[0].RecordSeq

	w.Fence = &fakeFence{held: false, cut: cut}
	mustExec(t, d, `UPDATE custom_emojis SET url = 'https://example.com/p-new.png' WHERE name = 'p'`)
	mustExec(t, d, `UPDATE handback_log SET created_at = ? WHERE shipped_seq IS NULL`, afterCut)
	require.Error(t, w.Ship(ctx, failSaver{}, 1))
	require.NoError(t, w.Ship(ctx, saver, 1))

	page, err = f.Changes(ctx, saver.Zone, 0)
	require.NoError(t, err)
	require.Len(t, page.Changed, 1)
	assert.Greater(t, page.Changed[0].RecordSeq, first, "replaced at a new relay order")
	plain, err := peer.Open(singleKey{testKey}, name, page.Changed[0].Envelope)
	require.NoError(t, err)
	assert.NotContains(t, string(plain), "p-old.png", "the voided row is gone from the relay")
	assert.Contains(t, string(plain), "acme idea")
	b, err := decodeRecord(plain)
	require.NoError(t, err)
	assert.Equal(t, first, b.OrigSeq, "the replacement carries the first save's relay order")
	assert.Equal(t, int64(first), int64(count(t, d, `SELECT zone_seq FROM handback_row_order WHERE tbl = 'ideas'`)), "the first save's order recorded, as peers read it")
	got, err := Pull(ctx, saver.T, saver.Zone, singleKey{testKey}, aohHost, 0, nil)
	require.NoError(t, err)
	require.Len(t, got.Batches, 1)
	assert.Equal(t, first, got.Batches[0].RecordSeq[peer.NoAccountTag], "Pull ranks the replacement at its orig_seq")

	// A resend of the shipped seq keeps the replacement (keep-first) and
	// still ranks it at its orig_seq, so the recorded order does not rise.
	require.NoError(t, w.Ship(ctx, saver, 1))
	assert.Equal(t, int64(first), int64(count(t, d, `SELECT zone_seq FROM handback_row_order WHERE tbl = 'ideas'`)), "a resend keeps the first order")
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_batches WHERE seq = 1 AND shipped = 1`))
}

// A fence replace keeps the merge order: the replacement carries the
// first save's relay order (orig_seq) and the sender records that one, so
// a peer that applied the first copy and a host that took the replacement
// rank the surviving rows alike. Here the primary applied the first copy
// and edited the idea after it; the AOH then replaced the record (a void
// after the lease loss). The primary's later edit must win on both.
func TestAOHFenceReplaceKeepsMergeOrder(t *testing.T) {
	_, saver := memZone(t, time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	p, a := journalDB(t), aohDB(t)
	ctx := context.Background()
	wa := aohWriter(a)
	mustExec(t, a, `INSERT INTO custom_emojis (name, url) VALUES ('p', 'https://example.com/p-old.png')`)
	mustExec(t, a, `INSERT INTO ideas (id, kind, title) VALUES (7, 'idea', 'acme idea')`)
	mustExec(t, a, `UPDATE handback_log SET created_at = ?`, beforeCut)
	require.Len(t, pack(t, wa, 1), 1)
	require.Error(t, wa.Ship(ctx, crashAfterSave{saver}, 1), "saved, then the host closed")

	// The primary applies the first copy and edits the idea after it.
	pullApply(t, p, atPrimary, saver)
	require.Equal(t, 1, count(t, p, `SELECT COUNT(*) FROM ideas WHERE id = 7 AND title = 'acme idea'`))
	mustExec(t, p, `UPDATE ideas SET title = 'edited' WHERE id = 7`)
	shipAll(t, testWriter(p), saver, pack(t, testWriter(p), 1))

	// The AOH lost the lease; a change after the cut-off voids the emoji,
	// and its Ship replaces the saved record.
	wa.Fence = &fakeFence{held: false, cut: cut}
	mustExec(t, a, `UPDATE custom_emojis SET url = 'https://example.com/p-new.png' WHERE name = 'p'`)
	mustExec(t, a, `UPDATE handback_log SET created_at = ? WHERE shipped_seq IS NULL`, afterCut)
	require.NoError(t, wa.Ship(ctx, saver, 1))

	pullApply(t, a, atAOH, saver)
	pullApply(t, p, atPrimary, saver)
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM ideas WHERE id = 7 AND title = 'edited'`), "the later edit wins on the AOH")
	assert.Equal(t, 1, count(t, p, `SELECT COUNT(*) FROM ideas WHERE id = 7 AND title = 'edited'`), "and stays on the primary")
}

// hookSaver saves through S, then runs after once.
type hookSaver struct {
	S     RecordSaver
	after func()
}

func (h *hookSaver) SaveRecord(ctx context.Context, name string, plain []byte) (uint64, error) {
	seq, err := h.S.SaveRecord(ctx, name, plain)
	if f := h.after; f != nil {
		h.after = nil
		f()
	}
	return seq, err
}

func (h *hookSaver) ReplaceRecord(ctx context.Context, name string, plain []byte) (uint64, error) {
	return h.S.ReplaceRecord(ctx, name, plain)
}

// A Pack void between Ship's save and its mark (the lease lost mid-ship,
// the key changed after the cut-off) takes a row Ship already saved: the
// mark refuses, so the need to replace is not deleted with the mark, and
// the next Ship overwrites the record without the voided row.
func TestAOHShipMarkWaitsForVoidSinceSave(t *testing.T) {
	f, saver := memZone(t, time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	d := journalDB(t)
	w := testWriter(d)
	w.Role = RoleAOH
	ctx := context.Background()
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('p', 'https://example.com/p-old.png')`)
	mustExec(t, d, `INSERT INTO ideas (id, kind, title) VALUES (7, 'idea', 'acme idea')`)
	mustExec(t, d, `UPDATE handback_log SET created_at = ?`, beforeCut)
	require.Len(t, pack(t, w, 1), 1)
	name := peer.JournalName(testBaseline, testHost, 1, peer.NoAccountTag)

	h := &hookSaver{S: saver, after: func() {
		w.Fence = &fakeFence{held: false, cut: cut}
		mustExec(t, d, `UPDATE custom_emojis SET url = 'https://example.com/p-new.png' WHERE name = 'p'`)
		mustExec(t, d, `UPDATE handback_log SET created_at = ? WHERE shipped_seq IS NULL`, afterCut)
		_, err := w.Pack(ctx, 2)
		require.NoError(t, err)
	}}
	require.Error(t, w.Ship(ctx, h, 1), "a void took a saved row: no mark")
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_batches WHERE shipped = 1`))
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_ship_replace`))

	require.NoError(t, w.Ship(ctx, saver, 1))
	page, err := f.Changes(ctx, saver.Zone, 0)
	require.NoError(t, err)
	require.Len(t, page.Changed, 1)
	plain, err := peer.Open(singleKey{testKey}, name, page.Changed[0].Envelope)
	require.NoError(t, err)
	assert.NotContains(t, string(plain), "p-old.png")
	assert.Contains(t, string(plain), "acme idea")
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_ship_replace`), "the mark clears it")
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_ship_saving`))
}

// TransportSaver: a re-save keeps the record already on the relay and its
// RecordSeq, whatever it holds: the same text, a changed text (recheck
// withheld rows since) or a text sealed under an older key epoch (peers
// keep old epochs in their key ring). A row that must leave the relay is
// the account purge's job (Task 19).
func TestAOHTransportSaverKeepsFirstSave(t *testing.T) {
	f, saver := memZone(t, time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	ctx := context.Background()
	name := peer.JournalName(testBaseline, testHost, 1, peer.NoAccountTag)
	first, err := saver.SaveRecord(ctx, name, []byte(`{"a":1}`))
	require.NoError(t, err)
	again, err := saver.SaveRecord(ctx, name, []byte(`{"a":1}`))
	require.NoError(t, err)
	assert.Equal(t, first, again, "same text: the first save's order")
	changed, err := saver.SaveRecord(ctx, name, []byte(`{"a":2}`))
	require.NoError(t, err)
	assert.Equal(t, first, changed, "changed text: the first save stays")

	rotated := saver
	rotated.Key = peer.NewWorkspaceKey()
	rotated.Key.ID, rotated.Key.Epoch = testKey.ID, testKey.Epoch+1
	later, err := rotated.SaveRecord(ctx, name, []byte(`{"a":1}`))
	require.NoError(t, err)
	assert.Equal(t, first, later, "rotated key: the first save stays")

	page, err := f.Changes(ctx, saver.Zone, 0)
	require.NoError(t, err)
	require.Len(t, page.Changed, 1)
	assert.Equal(t, first, page.Changed[0].RecordSeq)
	plain, err := peer.Open(singleKey{testKey}, name, page.Changed[0].Envelope)
	require.NoError(t, err, "still sealed under the first epoch")
	assert.JSONEq(t, `{"a":1}`, string(plain))
}

// RequestResend overwrites this host's applied/<self> record each time:
// keep-first is for journal records only, so the relay holds the latest
// ask (a kept first ask would hide every later gap from the writer).
func TestAOHRequestResendOverwritesAppliedRecord(t *testing.T) {
	f, saver := memZone(t, time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	ctx := context.Background()
	a := aohDB(t)
	require.NoError(t, RequestResend(ctx, a, saver, aohHost, testHost, testBaseline, 1))
	require.NoError(t, RequestResend(ctx, a, saver, aohHost, testHost, testBaseline, 7))

	page, err := f.Changes(ctx, saver.Zone, 0)
	require.NoError(t, err)
	require.Len(t, page.Changed, 1)
	plain, err := peer.Open(singleKey{testKey}, peer.AppliedPrefix+aohHost, page.Changed[0].Envelope)
	require.NoError(t, err)
	var rec AppliedRecord
	require.NoError(t, json.Unmarshal(plain, &rec))
	require.NotNil(t, rec.Resend)
	assert.Equal(t, uint64(7), rec.Resend.From, "the second ask is on the relay")
}

// An Apply that comes between Ship's save and its mark waits for the mark:
// the local change already has a relay order, so a peer change saved later
// is compared against it, not skipped as unshipped.
func TestAOHApplyWaitsForShipMark(t *testing.T) {
	p, a := journalDB(t), aohDB(t)
	inboxRow(t, p, a)
	mustExec(t, p, `UPDATE inbox_items SET status = 'dismissed' WHERE id = 1`)
	bs := pack(t, testWriter(p), 1)
	require.Len(t, bs, 1)
	// The AOH's edit is saved after the primary's (a higher relay order).
	mustExec(t, a, `UPDATE inbox_items SET status = 'resolved' WHERE id = 1`)
	sa := &fakeSaver{zone: 100}
	fromAOH := send(t, aohWriter(a), sa)

	done := make(chan ApplyResult, 1)
	setStageHook(t, func(stage string) {
		if stage != stageShipMark {
			return
		}
		go func() {
			res, err := Apply(context.Background(), p, atPrimary, fromAOH[0], sameAccounts{})
			assert.NoError(t, err)
			done <- res
		}()
		select {
		case r := <-done:
			t.Error("Apply ran between the save and the mark")
			done <- r
		case <-time.After(300 * time.Millisecond):
		}
	})
	require.NoError(t, testWriter(p).Ship(context.Background(), &fakeSaver{}, 1))
	res := <-done
	assert.Equal(t, ApplyResult{Applied: true}, res)
	assert.Equal(t, "resolved", inboxStatus(t, p), "the later peer change wins")
}

// The same void landing between two saves of a two-record seq, the second
// record holding only owner-state rows (its recheck keeps every row): Ship
// stops before the second save (staleSaved), so the seq stays incomplete
// on the relay and no peer applies the voided row; the next Ship replaces
// the first record, then saves the second.
func TestAOHShipVoidBetweenSavesStopsTheNextSave(t *testing.T) {
	a := int64(1)
	for tagOf("slack", a) > peer.NoAccountTag {
		a++
	}
	f, saver := memZone(t, cut)
	d := journalDB(t)
	w := testWriter(d)
	w.Role = RoleAOH
	ctx := context.Background()
	mustExec(t, d, `INSERT INTO messages (channel_id, ts, user_id, text) VALUES (?, '1700000000.000100', ?, 'old text')`,
		fmt.Sprintf("%d:C1", a), fmt.Sprintf("%d:U1", a))
	mustExec(t, d, `INSERT INTO ideas (id, kind, title) VALUES (7, 'idea', 'acme idea')`)
	mustExec(t, d, `UPDATE handback_log SET created_at = ?`, beforeCut)
	bs := pack(t, w, 1)
	require.Len(t, bs, 1)
	require.Equal(t, []string{tagOf("slack", a), peer.NoAccountTag}, bs[0].Tags)

	h := &hookSaver{S: saver, after: func() {
		w.Fence = &fakeFence{held: false, cut: cut}
		mustExec(t, d, `UPDATE messages SET text = 'new text'`)
		mustExec(t, d, `UPDATE handback_log SET created_at = ? WHERE shipped_seq IS NULL`, afterCut)
		_, err := w.Pack(ctx, 2)
		require.NoError(t, err)
	}}
	require.Error(t, w.Ship(ctx, h, 1), "a void took a saved row: no further save")
	page, err := f.Changes(ctx, saver.Zone, 0)
	require.NoError(t, err)
	require.Len(t, page.Changed, 1, "the seq stays incomplete on the relay")

	require.NoError(t, w.Ship(ctx, saver, 1))
	page, err = f.Changes(ctx, saver.Zone, 0)
	require.NoError(t, err)
	require.Len(t, page.Changed, 2)
	for _, c := range page.Changed {
		plain, err := peer.Open(singleKey{testKey}, c.Name, c.Envelope)
		require.NoError(t, err)
		assert.NotContains(t, string(plain), "old text")
	}
}
