package journal

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/peer"
)

// #3121: a shipped watermark never reaches the receiver ahead of a row
// logged before it. The failure it guards: the sender stops for good
// between two seqs, and the receiver holds a watermark past rows it never
// gets.

// workspaceSeq is the seq holding the workspace projection; 0 if none.
func workspaceSeq(t *testing.T, w *Writer) int {
	t.Helper()
	return count(t, w.DB, `SELECT COALESCE(MAX(seq), 0) FROM handback_batch_rows WHERE tbl = 'workspace'`)
}

// emojiSeq is the seq holding the custom emoji's row; 0 if none.
func emojiSeq(t *testing.T, w *Writer, name string) int {
	t.Helper()
	return count(t, w.DB, `SELECT COALESCE(MAX(seq), 0) FROM handback_batch_rows WHERE tbl = 'custom_emojis' AND nkey = json_array(?)`, name)
}

// The log is read in pages of two and the room runs out mid-log: the
// watermark, first logged before the rows and moved again after them,
// waits with the rows that did not fit, then ships in their seq or after.
func TestAOHProjectionWaitsForRowsCutByRoom(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	mustExec(t, d, `INSERT INTO workspace (id, name) VALUES ('', '')`)
	fillPending(t, d, w, MaxPackBatches-1) // room for one new seq
	mustExec(t, d, `UPDATE workspace SET inbox_last_processed_ts = 100`)
	half := strings.Repeat("x", maxRecordBytes/2+1)
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('big1', ?)`, half)
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('big2', ?)`, half)
	mustExec(t, d, `UPDATE workspace SET inbox_last_processed_ts = 200`) // covers big1 and big2
	old := logPage
	logPage = 2
	t.Cleanup(func() { logPage = old })

	pack(t, w, 2)
	require.NotZero(t, emojiSeq(t, w, "big1"))
	assert.Zero(t, emojiSeq(t, w, "big2"), "no room left for big2")
	assert.Zero(t, workspaceSeq(t, w), "the watermark waits for big2: a sender lost now leaves the receiver without big2 and without the watermark")

	shipAll(t, w, &fakeSaver{}, pack(t, w, 2))
	bs := pack(t, w, MaxPackBatches+1)
	require.NotEmpty(t, bs)
	require.NotZero(t, emojiSeq(t, w, "big2"))
	require.NotZero(t, workspaceSeq(t, w), "the watermark ships once the rows it covers are packed")
	assert.GreaterOrEqual(t, workspaceSeq(t, w), emojiSeq(t, w, "big2"))
	s := &fakeSaver{}
	shipAll(t, w, s, bs)
	assert.Contains(t, savedText(s), "200")
}

// A row logged with no readable account ('?') whose account Pack reads
// after all holds the watermarks like any other when room cuts it: the
// exemption is by key, not by log row.
func TestAOHProjectionWaitsForRowLoggedUnresolved(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	mustExec(t, d, `INSERT INTO workspace (id, name) VALUES ('', '')`)
	fillPending(t, d, w, MaxPackBatches-1) // room for one new seq
	mustExec(t, d, `UPDATE workspace SET inbox_last_processed_ts = 100`)
	half := strings.Repeat("x", maxRecordBytes/2+1)
	mustExec(t, d, `INSERT INTO briefings (user_id, date, role) VALUES ('3:UA', '2026-11-30', ?)`, half)
	mustExec(t, d, `INSERT INTO briefings (user_id, date, role) VALUES ('3:UA', '2026-12-01', ?)`, half)
	mustExec(t, d, `UPDATE handback_log SET account_source = '?', account_id = NULL WHERE tbl = 'briefings' AND id = (SELECT MAX(id) FROM handback_log WHERE tbl = 'briefings')`) // as if logged before its account was known
	mustExec(t, d, `UPDATE workspace SET inbox_last_processed_ts = 200`)
	old := logPage
	logPage = 2
	t.Cleanup(func() { logPage = old })

	pack(t, w, 2)
	require.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_batch_rows WHERE tbl = 'briefings'`), "no room left for the second briefing")
	assert.Zero(t, workspaceSeq(t, w), "the watermark waits for the second briefing")
}

// A row whose account has no key yet holds every watermark logged after
// it; once the key is verified both ship, the row first.
func TestAOHProjectionWaitsForKeylessRow(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	keys := fakeKeys{missing: map[int64]bool{3: true}}
	w.Keys = keys
	mustExec(t, d, `INSERT INTO workspace (id, name) VALUES ('', '')`)
	mustExec(t, d, `INSERT INTO briefings (user_id, date) VALUES ('3:UA', '2026-12-01')`)
	mustExec(t, d, `UPDATE workspace SET inbox_last_processed_ts = 100`)

	pack(t, w, 1)
	assert.Zero(t, workspaceSeq(t, w), "the briefing waits for its key, so does the watermark")

	delete(keys.missing, 3)
	pack(t, w, 1)
	b := count(t, d, `SELECT COALESCE(MAX(seq), 0) FROM handback_batch_rows WHERE tbl = 'briefings'`)
	require.NotZero(t, b)
	require.NotZero(t, workspaceSeq(t, w))
	assert.GreaterOrEqual(t, workspaceSeq(t, w), b)
	assert.Greater(t, count(t, d, `SELECT ord FROM handback_batch_rows WHERE tbl = 'workspace'`),
		count(t, d, `SELECT ord FROM handback_batch_rows WHERE tbl = 'briefings'`), "placed after the row in its seq")
}

// A key set aside for a snapshot (SetAside) is not packed until Replay;
// a watermark logged after it waits too.
func TestAOHProjectionWaitsForSetAsideRow(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	mustExec(t, d, `INSERT INTO workspace (id, name) VALUES ('', '')`)
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('e1', 'x')`)
	mustExec(t, d, `UPDATE workspace SET inbox_last_processed_ts = 100`)
	mustExec(t, d, `UPDATE handback_log SET payload = '{}' WHERE tbl = 'custom_emojis'`)

	pack(t, w, 1)
	assert.Zero(t, workspaceSeq(t, w))

	mustExec(t, d, `UPDATE handback_log SET payload = NULL WHERE tbl = 'custom_emojis'`) // Replay done
	pack(t, w, 1)
	require.NotZero(t, workspaceSeq(t, w))
	assert.GreaterOrEqual(t, workspaceSeq(t, w), emojiSeq(t, w, "e1"))
}

// A row of an account that cannot be read (counted, it may never ship)
// does not hold the watermarks, nor does a row deferred behind it, nor
// another projection.
func TestAOHProjectionNotHeldByUnresolvedOrProjection(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	w.Keys = fakeKeys{missing: map[int64]bool{7: true}}
	mustExec(t, d, `INSERT INTO workspace (id, name) VALUES ('', '')`)
	mustExec(t, d, `INSERT INTO slack_accounts (id, team_id) VALUES (7, 'T1')`)
	mustExec(t, d, `UPDATE slack_accounts SET search_last_date = '2026-12-01' WHERE id = 7`) // a projection waiting for its key
	// An unnamespaced channel: no account can be read for the digest, and
	// its topic waits behind it.
	mustExec(t, d, `INSERT INTO digests (id, channel_id, period_from, period_to, type, summary) VALUES (7, 'C1', 1, 2, 'channel', 's')`)
	mustExec(t, d, `INSERT INTO digest_topics (id, digest_id, title) VALUES (11, 7, 't')`)
	mustExec(t, d, `UPDATE workspace SET inbox_last_processed_ts = 100`)

	pack(t, w, 1)
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_batch_rows WHERE tbl IN ('digests', 'digest_topics')`), "the digest and its topic wait")
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_batch_rows WHERE tbl = 'slack_accounts'`))
	assert.NotZero(t, workspaceSeq(t, w), "neither holds the watermark")
}

// A row deferred behind an unreadable one but left unpacked past the
// deferral cap does not hold the watermarks either.
func TestAOHProjectionNotHeldBySpilledChild(t *testing.T) {
	old := maxDeferred
	maxDeferred = 0
	t.Cleanup(func() { maxDeferred = old })
	d := journalDB(t)
	w := testWriter(d)
	mustExec(t, d, `INSERT INTO workspace (id, name) VALUES ('', '')`)
	mustExec(t, d, `INSERT INTO digests (id, channel_id, period_from, period_to, type, summary) VALUES (7, 'C1', 1, 2, 'channel', 's')`)
	mustExec(t, d, `INSERT INTO digest_topics (id, digest_id, title) VALUES (11, 7, 't')`)
	mustExec(t, d, `UPDATE workspace SET inbox_last_processed_ts = 100`)

	pack(t, w, 1)
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_batch_rows WHERE tbl IN ('digests', 'digest_topics')`))
	assert.NotZero(t, workspaceSeq(t, w), "the spilled topic does not hold the watermark")
}

// A key logged first under a readable account and then unreadable is
// unresolved as a whole: its earlier log row does not hold the watermarks.
func TestAOHProjectionNotHeldByKeyTurnedUnresolved(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	mustExec(t, d, `INSERT INTO workspace (id, name) VALUES ('', '')`)
	mustExec(t, d, `INSERT INTO digests (id, channel_id, period_from, period_to, type, summary) VALUES (7, 'C1', 1, 2, 'channel', 's')`)
	mustExec(t, d, `UPDATE handback_log SET account_source = 'slack', account_id = 5 WHERE tbl = 'digests'`) // as if logged under account 5
	mustExec(t, d, `UPDATE digests SET summary = 's2' WHERE id = 7`)
	mustExec(t, d, `UPDATE workspace SET inbox_last_processed_ts = 100`)

	pack(t, w, 1)
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_batch_rows WHERE tbl = 'digests'`))
	assert.NotZero(t, workspaceSeq(t, w))
}

// Ship withholds a row Pack placed before the watermark (its account
// answers no key now): the watermark is withheld with it, in its own seq
// and in a later one, and ships after it once the key is back.
func TestAOHShipWithholdsWatermarkWithItsRow(t *testing.T) {
	for _, sameSeq := range []bool{true, false} {
		t.Run(map[bool]string{true: "same seq", false: "later seq"}[sameSeq], func(t *testing.T) {
			d := journalDB(t)
			w := testWriter(d)
			keys := fakeKeys{missing: map[int64]bool{}}
			w.Keys = keys
			mustExec(t, d, `INSERT INTO workspace (id, name) VALUES ('', '')`)
			mustExec(t, d, `INSERT INTO briefings (user_id, date) VALUES ('3:UA', '2026-12-01')`)
			var bs []Batch
			if !sameSeq {
				bs = pack(t, w, 1)
			}
			mustExec(t, d, `UPDATE workspace SET inbox_last_processed_ts = 100`)
			bs = append(bs, pack(t, w, uint64(len(bs)+1))...)
			require.NotZero(t, workspaceSeq(t, w))

			keys.missing[3] = true // the key moved after Pack
			s := &fakeSaver{}
			shipAll(t, w, s, bs)
			assert.NotContains(t, savedText(s), "inbox_last_processed_ts", "a sender lost now leaves the receiver without the briefing and without the watermark")
			assert.Zero(t, workspaceSeq(t, w))
			assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'workspace' AND shipped_seq IS NULL`))

			delete(keys.missing, 3)
			bs = pack(t, w, bs[len(bs)-1].SeqFrom+1)
			b := count(t, d, `SELECT COALESCE(MAX(seq), 0) FROM handback_batch_rows WHERE tbl = 'briefings'`)
			require.NotZero(t, b)
			assert.GreaterOrEqual(t, workspaceSeq(t, w), b)
			s = &fakeSaver{}
			shipAll(t, w, s, bs)
			assert.Contains(t, savedText(s), "inbox_last_processed_ts")
		})
	}
}

// A row Pack placed but its write left out (an account it references
// answered another key at the write) holds the watermark placed after it
// in the same write.
func TestAOHProjectionLeftOutWithRowAtWrite(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	keys := switchKeys{gone: map[int64]bool{}, rekey: map[int64]string{}}
	w.Keys = keys
	mustExec(t, d, `INSERT INTO workspace (id, name) VALUES ('', '')`)
	mustExec(t, d, `INSERT INTO briefings (user_id, date, team_pulse) VALUES ('5:UA', '2026-12-01', '[{"user_id":"7:UC","note":"x"}]')`)
	mustExec(t, d, `UPDATE workspace SET inbox_last_processed_ts = 100`)
	setStageHook(t, func(stage string) {
		if stage == stagePackWrite {
			keys.rekey[7] = "slack:other"
		}
	})
	pack(t, w, 1)
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_batch_rows WHERE tbl = 'briefings'`), "left out at the write")
	assert.Zero(t, workspaceSeq(t, w), "the watermark is left out with it")
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'workspace' AND shipped_seq IS NULL`))
}

// lateSaver runs after once its first save is made.
type lateSaver struct {
	*fakeSaver
	after func()
}

func (s *lateSaver) SaveRecord(ctx context.Context, name string, plain []byte) (uint64, error) {
	n, err := s.fakeSaver.SaveRecord(ctx, name, plain)
	if s.after != nil {
		s.after()
		s.after = nil
	}
	return n, err
}

// Each record is rechecked just before its own save: a row withheld after
// the watermark's record was saved takes the watermark back (the record is
// replaced by the next Ship), so the watermark is never final ahead of it.
func TestAOHShipLateRecheckTakesTheWatermarkBack(t *testing.T) {
	// a's record (its watermark) is saved before b's (its briefing).
	a, b := int64(1), int64(2)
	if tagOf("slack", a) > tagOf("slack", b) {
		a, b = b, a
	}
	d := journalDB(t)
	w := testWriter(d)
	keys := fakeKeys{missing: map[int64]bool{}}
	w.Keys = keys
	mustExec(t, d, `INSERT INTO slack_accounts (id, team_id) VALUES (?, 'T1'), (?, 'T2')`, a, b)
	mustExec(t, d, `INSERT INTO briefings (user_id, date) VALUES (?, '2026-12-01')`, fmt.Sprintf("%d:UA", b))
	mustExec(t, d, `UPDATE slack_accounts SET search_last_date = '2026-12-09' WHERE id = ?`, a)
	bs := pack(t, w, 1)
	require.Len(t, bs, 1)
	require.Equal(t, sortedTags(tagOf("slack", a), tagOf("slack", b)), bs[0].Tags)
	require.Contains(t, string(storedText(t, w, bs[0].SeqFrom)), "2026-12-09")

	s := &lateSaver{fakeSaver: &fakeSaver{}, after: func() { keys.missing[b] = true }} // b's key moves while a's record uploads
	require.Error(t, w.Ship(context.Background(), s, bs[0].SeqFrom), "the saved watermark is taken back: no mark")
	_, bSaved := s.saved[peer.JournalName(w.BaselineID, bs[0].Host, bs[0].SeqFrom, tagOf("slack", b))]
	assert.False(t, bSaved, "the seq stays incomplete on the relay: no peer applies the stale record")
	require.NoError(t, w.Ship(context.Background(), s, bs[0].SeqFrom))
	assert.NotContains(t, savedText(s.fakeSaver), "2026-12-09", "the record holding the watermark is replaced")
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'briefings' AND shipped_seq IS NULL`))
	assert.NotZero(t, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'slack_accounts' AND shipped_seq IS NULL`))
}

// storedText is the stored rows of seq as text.
func storedText(t *testing.T, w *Writer, seq uint64) []byte {
	t.Helper()
	var all []byte
	rows, err := w.DB.Query(`SELECT row FROM handback_batch_rows WHERE seq = ?`, int64(seq))
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var r []byte
		require.NoError(t, rows.Scan(&r))
		all = append(all, r...)
	}
	require.NoError(t, rows.Err())
	return all
}

// flipKeys answers no key for its account on one call only (the n-th Tag).
type flipKeys struct {
	fakeKeys
	id    int64
	n     int
	calls *int
}

func (k flipKeys) Tag(ctx context.Context, q RowQuerier, source string, id int64) (string, bool, error) {
	*k.calls++
	if id == k.id && *k.calls == k.n {
		return "", false, nil
	}
	return k.fakeKeys.Tag(ctx, q, source, id)
}

// A watermark held while its own record is rechecked leaves that record,
// not only the stored seq: the record is the seq's last, so the watermark
// going out with it would complete the seq ahead of the withheld row.
func TestAOHShipHeldWatermarkLeavesItsOwnRecord(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	mustExec(t, d, `INSERT INTO slack_accounts (id, team_id) VALUES (1, 'T1')`)
	mustExec(t, d, `INSERT INTO briefings (user_id, date) VALUES ('1:UA', '2026-12-01')`)
	mustExec(t, d, `UPDATE slack_accounts SET search_last_date = '2026-12-09' WHERE id = 1`)
	bs := pack(t, w, 1)
	require.Len(t, bs, 1)
	require.Equal(t, []string{tagOf("slack", 1)}, bs[0].Tags)

	// Pass 1 reads both rows with their key; pass 2 finds the briefing's
	// key gone (third Tag call) and the watermark's still there.
	calls := 0
	w.Keys = flipKeys{fakeKeys: fakeKeys{missing: map[int64]bool{}}, id: 1, n: 3, calls: &calls}
	s := &fakeSaver{}
	require.NoError(t, w.Ship(context.Background(), s, bs[0].SeqFrom))
	require.Equal(t, 4, calls, "two rows, two passes")
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'briefings' AND shipped_seq IS NULL`), "the briefing waits")
	assert.NotContains(t, savedText(s), "2026-12-09", "the watermark does not go out without it")
}

// failSecond saves through S but drops the second save (the host closed
// before it reached the relay).
type failSecond struct {
	S     RecordSaver
	calls *int
}

func (f failSecond) SaveRecord(ctx context.Context, name string, plain []byte) (uint64, error) {
	if *f.calls++; *f.calls == 2 {
		return 0, errors.New("host closed")
	}
	return f.S.SaveRecord(ctx, name, plain)
}

func (f failSecond) ReplaceRecord(ctx context.Context, name string, plain []byte) (uint64, error) {
	return f.S.ReplaceRecord(ctx, name, plain)
}

// A watermark whose record reached the relay before a crash, withheld on
// the retry because the lease is gone, is overwritten there: the copy kept
// (keep-first) would complete the seq once the withheld calendar's record
// lands, and move the cursor on a host that never got what it covers.
func TestAOHShipWatermarkWaitingForLeaseIsReplaced(t *testing.T) {
	// The slack watermark's record must be saved before the calendar's.
	a, b := int64(1), int64(1)
	for tagOf("slack", a) > tagOf("google", b) {
		b++
	}
	f, saver := memZone(t, cut)
	d := journalDB(t)
	w := testWriter(d)
	fence := &fakeFence{held: true, cut: cut}
	w.Fence = fence
	ctx := context.Background()
	mustExec(t, d, `INSERT INTO slack_accounts (id, team_id) VALUES (?, 'T1')`, a)
	insertWith(t, d, "calendar_calendars", map[string]any{"id": "cal-b", "account_id": b})
	mustExec(t, d, `UPDATE slack_accounts SET search_last_date = '2026-12-09' WHERE id = ?`, a)
	mustExec(t, d, `UPDATE handback_log SET created_at = ?`, beforeCut)
	bs := pack(t, w, 1)
	require.Len(t, bs, 1)
	require.Equal(t, sortedTags(tagOf("slack", a), tagOf("google", b)), bs[0].Tags)

	calls := 0
	require.Error(t, w.Ship(ctx, failSecond{saver, &calls}, bs[0].SeqFrom), "the watermark lands, the calendar does not")
	aName := peer.JournalName(w.BaselineID, bs[0].Host, bs[0].SeqFrom, tagOf("slack", a))
	relayText := func() string {
		page, err := f.Changes(ctx, saver.Zone, 0)
		require.NoError(t, err)
		for _, c := range page.Changed {
			if c.Name == aName {
				plain, err := peer.Open(singleKey{testKey}, aName, c.Envelope)
				require.NoError(t, err)
				return string(plain)
			}
		}
		return ""
	}
	require.Contains(t, relayText(), "2026-12-09")

	fence.held = false
	require.NoError(t, w.Ship(ctx, saver, bs[0].SeqFrom))
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'calendar_calendars' AND shipped_seq IS NULL`), "the calendar waits for the lease")
	assert.NotContains(t, relayText(), "2026-12-09", "the relay copy of the watermark is overwritten")
}
