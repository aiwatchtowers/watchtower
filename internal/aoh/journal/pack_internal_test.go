package journal

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A group holdOrphans takes out of a seq takes its accounts out of the
// seq's directory too, so the room fits() measures is the directory of the
// groups left.
func TestAOHHoldOrphansResetsDirectory(t *testing.T) {
	p := &packer{}
	b := &newBatch{seq: 1}
	held := &group{table: "digest_topics", nkey: `[11]`, tag: "t", row: &Row{Table: "digest_topics"}, parents: []string{"digests\x00[7]"}, dir: []BatchAccount{{Source: "slack", ID: 5, Key: "slack:5"}}}
	kept := &group{table: "custom_emojis", nkey: `["acme"]`, tag: "t", row: &Row{Table: "custom_emojis"}, dir: []BatchAccount{{Source: "slack", ID: 6, Key: "slack:6"}}}
	p.add(b, held)
	p.add(b, kept)
	p.out = []*newBatch{b}
	p.holdOrphans()
	require.Len(t, b.groups, 1)
	assert.Equal(t, []BatchAccount{{Source: "slack", ID: 6, Key: "slack:6"}}, b.dir)
}

// A deferred calendar event read again keeps the Owner tagGroup gave it
// (its calendar's account), so the receiver still maps and drops it by
// that account.
func TestAOHReloadKeepsCalendarOwner(t *testing.T) {
	d := journalDB(t)
	mustExec(t, d, `INSERT INTO calendar_calendars (id, name, account_id) VALUES ('cal-1', 'c', 3)`)
	mustExec(t, d, `INSERT INTO calendar_events (id, calendar_id, title, start_time, end_time) VALUES ('ev-1', 'cal-1', 'x', '2026-12-01T10:00:00Z', '2026-12-01T11:00:00Z')`)
	tx, err := d.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	p := &packer{w: testWriter(d), rtx: tx}
	g := &group{table: "calendar_events", nkey: `["ev-1"]`, tag: "acct-tag"}
	require.NoError(t, p.reload(context.Background(), g))
	require.NotNil(t, g.row.Owner)
	assert.Equal(t, BatchAccount{Source: "google", ID: 3}, *g.row.Owner)
	assert.Contains(t, string(g.raw), `"owner"`)
}

// goneKeys answers ErrAccountKeyGone for the accounts in gone.
type goneKeys struct {
	fakeKeys
	gone map[int64]bool
}

func (k goneKeys) Tag(ctx context.Context, q RowQuerier, source string, id int64) (string, bool, error) {
	if k.gone[id] {
		return "", false, ErrAccountKeyGone
	}
	return k.fakeKeys.Tag(ctx, q, source, id)
}

// A row of an account gone here whose log rows span two pages: Pack drops
// all of them, the ones read after tagGroup ran included.
func TestAOHGoneDropCoversGroupAcrossPages(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	w.Keys = goneKeys{gone: map[int64]bool{5: true}}
	mustExec(t, d, `INSERT INTO gmail_messages (account_id, id, thread_id) VALUES (5, 'm1', '')`)
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('e1', 'https://example.com/1')`)
	mustExec(t, d, `UPDATE gmail_messages SET subject = 's' WHERE id = 'm1'`)
	old := logPage
	logPage = 2
	t.Cleanup(func() { logPage = old })
	pack(t, w, 1)
	assert.Equal(t, 0, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'gmail_messages'`))
}

// switchKeys is fakeKeys with accounts a test can change mid-Pack: gone
// (Tag and Key answer ErrAccountKeyGone), rekeyed (Key answers another
// key) or backed by another row (Key answers the same key via that id).
type switchKeys struct {
	fakeKeys
	gone  map[int64]bool
	rekey map[int64]string
	via   map[int64]int64
}

func (k switchKeys) Tag(ctx context.Context, q RowQuerier, source string, id int64) (string, bool, error) {
	if k.gone[id] {
		return "", false, ErrAccountKeyGone
	}
	return k.fakeKeys.Tag(ctx, q, source, id)
}

func (k switchKeys) Key(ctx context.Context, q RowQuerier, source string, id int64) (string, int64, bool, error) {
	if k.gone[id] {
		return "", 0, false, ErrAccountKeyGone
	}
	if key, ok := k.rekey[id]; ok {
		return key, id, true, nil
	}
	key, via, ok, err := k.fakeKeys.Key(ctx, q, source, id)
	if v, moved := k.via[id]; moved && ok {
		via = v
	}
	return key, via, ok, err
}

// A purge of a referenced account committed between Pack's read and its
// write: storeBatch reads the keys again in its write transaction and
// stores that account's entry gone, with no key, so the seq never keeps
// the purged account's identity; Ship sends it gone.
func TestAOHPackRechecksDirectoryAtWrite(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	keys := switchKeys{gone: map[int64]bool{}}
	w.Keys = keys
	mustExec(t, d, `INSERT INTO briefings (user_id, date, team_pulse) VALUES ('5:UA', '2026-12-01', '[{"user_id":"7:UC","note":"x"},{"user_id":"5:UB","note":"y"}]')`)
	setStageHook(t, func(stage string) {
		if stage == stagePackWrite {
			keys.gone[7] = true // the purge of slack 7 commits here
		}
	})
	bs := pack(t, w, 1)
	require.Len(t, bs, 1)
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_batch_directory WHERE accounts LIKE '%slack:7%'`), "no key of the purged account stored")
	s := &fakeSaver{}
	shipAll(t, w, s, bs)
	b := received(t, s, w.Host, bs[0].SeqFrom)
	assert.Contains(t, b.Accounts, BatchAccount{Source: "slack", ID: 7, Gone: true})
	assert.Contains(t, b.Accounts, BatchAccount{Source: "slack", ID: 5, Key: "slack:5"})
}

// A referenced account that answers no key, or another key, at Pack's
// write (a Verify moved its key, or it was re-signed in as another
// identity, between the read and the write) is not stored gone: the rows
// referencing it are left out of the seq and wait, and the next Pack, which
// reads the new answer, packs them keyed.
func TestAOHPackRecheckLeavesRekeyedOut(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(k switchKeys)
		undo   func(k switchKeys)
		key    string
	}{
		{"no key", func(k switchKeys) { k.missing[7] = true }, func(k switchKeys) { delete(k.missing, 7) }, "slack:7"},
		{"another key", func(k switchKeys) { k.rekey[7] = "slack:7b" }, func(switchKeys) {}, "slack:7b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := journalDB(t)
			w := testWriter(d)
			keys := switchKeys{fakeKeys: fakeKeys{missing: map[int64]bool{}}, gone: map[int64]bool{}, rekey: map[int64]string{}, via: map[int64]int64{}}
			w.Keys = keys
			mustExec(t, d, `INSERT INTO briefings (user_id, date, team_pulse) VALUES ('5:UA', '2026-12-01', '[{"user_id":"7:UC","note":"x"}]')`)
			mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('e1', 'https://example.com/1')`)
			armed := true
			setStageHook(t, func(stage string) {
				if stage == stagePackWrite && armed {
					armed = false
					tc.change(keys)
				}
			})
			pack(t, w, 1)
			assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'briefings' AND shipped_seq IS NULL`), "the briefing waits")
			assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'custom_emojis' AND shipped_seq IS NULL`), "the rest is packed")
			assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_batch_directory WHERE accounts LIKE '%"id":7%'`), "no entry for the account left out")

			tc.undo(keys)
			bs := pack(t, w, 2)
			require.Len(t, bs, 1)
			s := &fakeSaver{}
			shipAll(t, w, s, bs)
			b := received(t, s, w.Host, bs[0].SeqFrom)
			assert.Contains(t, b.Accounts, BatchAccount{Source: "slack", ID: 7, Key: tc.key})
			assert.Equal(t, 0, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE shipped_seq IS NULL`))
		})
	}
}

// An account removed and signed in again as the same identity between
// Pack's read and its write answers the same key through another row: the
// entry keeps its key and records the new backing row (Via).
func TestAOHPackRecheckRefreshesVia(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	keys := switchKeys{gone: map[int64]bool{}, rekey: map[int64]string{}, via: map[int64]int64{}}
	w.Keys = keys
	mustExec(t, d, `INSERT INTO briefings (user_id, date, team_pulse) VALUES ('5:UA', '2026-12-01', '[{"user_id":"7:UC","note":"x"}]')`)
	setStageHook(t, func(stage string) {
		if stage == stagePackWrite {
			keys.via[7] = 9
		}
	})
	bs := pack(t, w, 1)
	require.Len(t, bs, 1)
	s := &fakeSaver{}
	shipAll(t, w, s, bs)
	b := received(t, s, w.Host, bs[0].SeqFrom)
	assert.Contains(t, b.Accounts, BatchAccount{Source: "slack", ID: 7, Key: "slack:7", Via: 9})
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE shipped_seq IS NULL`))
}

// A seq of two records (two own accounts) whose save landed before the
// host closed, then a purge of an account both rows reference: the retry
// saves the records with the account gone, but the relay keeps whichever
// record it had already (keep-first: the key). The merged directory says
// gone in either order of the records, and the receiver removes both
// references. The purge is played as the rewrite its PURGE-02 directory
// step makes (internal/db's goneInDirectories, tested in accounts'
// TestAOHPurgeStripsAliasEntry); this package does not run the purge.
func TestAOHMergedDirectoryGoneWins(t *testing.T) {
	for keep := range 2 {
		t.Run(fmt.Sprintf("record %d keeps the key", keep), func(t *testing.T) {
			d := journalDB(t)
			w := testWriter(d)
			mustExec(t, d, `INSERT INTO briefings (user_id, date, team_pulse) VALUES
				('5:UA', '2026-12-01', '[{"user_id":"7:UC","note":"x"},{"user_id":"5:UB","note":"y"}]'),
				('6:UA', '2026-12-01', '[{"user_id":"7:UC","note":"z"}]')`)
			bs := pack(t, w, 1)
			require.Len(t, bs, 1)
			before := &fakeSaver{}
			require.NoError(t, w.Ship(context.Background(), before, bs[0].SeqFrom))
			names := slices.Sorted(maps.Keys(before.saved))
			require.Len(t, names, 2)

			// The purge of slack 7 (its PURGE-02 directory step).
			mustExec(t, d, `UPDATE handback_batch_directory SET accounts = replace(accounts, '"id":7,"key":"slack:7"', '"id":7,"key":"","gone":true')`)
			require.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_batch_directory WHERE accounts LIKE '%"gone":true%'`))
			s := &fakeSaver{}
			require.NoError(t, w.Ship(context.Background(), s, bs[0].SeqFrom))
			require.Len(t, s.saved, 2)
			s.saved[names[keep]] = before.saved[names[keep]] // keep-first
			require.Contains(t, string(s.saved[names[keep]]), `"key":"slack:7"`)
			require.NotContains(t, string(s.saved[names[1-keep]]), `"key":"slack:7"`)

			b := received(t, s, w.Host, bs[0].SeqFrom)
			var sevens []BatchAccount
			for _, a := range b.Accounts {
				if a.ID == 7 {
					sevens = append(sevens, a)
				}
			}
			assert.Equal(t, []BatchAccount{{Source: "slack", ID: 7, Gone: true}}, sevens)

			a := aohDB(t)
			res := apply(t, a, atAOH, b)
			require.True(t, res.Applied, "%+v", res)
			assert.JSONEq(t, `[{"user_id":"5:UB","note":"y"}]`, str(t, a, `SELECT team_pulse FROM briefings WHERE user_id = '5:UA'`))
			assert.JSONEq(t, `[]`, str(t, a, `SELECT team_pulse FROM briefings WHERE user_id = '6:UA'`))
		})
	}
}

// packNoteAt packs and ships one briefing of account 5 referencing slack
// 7 whose note is n bytes, calling change at Pack's write: "oversize"
// (dropped as too large), "waits" (left unpacked) or "shipped", with the
// saver that checked each record seals.
func packNoteAt(t *testing.T, n int, change func(switchKeys)) (string, *sizeSaver) {
	t.Helper()
	d := journalDB(t)
	w := testWriter(d)
	keys := switchKeys{gone: map[int64]bool{}, rekey: map[int64]string{}, via: map[int64]int64{}}
	w.Keys = keys
	mustExec(t, d, `INSERT INTO briefings (user_id, date, team_pulse) VALUES ('5:UA', '2026-12-01', json_array(json_object('user_id', '7:UC', 'note', ?)))`, strings.Repeat("x", n))
	setStageHook(t, func(stage string) {
		if stage == stagePackWrite {
			change(keys)
		}
	})
	bs := pack(t, w, 1)
	s := &sizeSaver{t: t}
	if count(t, d, `SELECT COUNT(*) FROM handback_skipped WHERE reason = 'oversize'`) > 0 {
		return "oversize", s
	}
	shipAll(t, w, s, bs)
	if count(t, d, `SELECT COUNT(*) FROM handback_log WHERE shipped_seq IS NULL`) > 0 {
		return "waits", s
	}
	return "shipped", s
}

// fullNote is the note length whose briefing (packNoteAt) fills a record
// exactly as packed unchanged.
func fullNote(t *testing.T) int {
	const probe = 1000
	st, s := packNoteAt(t, probe, func(switchKeys) {})
	require.Equal(t, "shipped", st)
	return probe + maxRecordBytes - s.max
}

// largestAdmitted is the largest note packNoteAt packs (not oversize).
func largestAdmitted(t *testing.T) int {
	top := fullNote(t)
	for n := top; n > top-100; n-- {
		if st, _ := packNoteAt(t, n, func(switchKeys) {}); st != "oversize" {
			return n
		}
	}
	t.Fatal("no note near the limit is admitted")
	return 0
}

// A record packed as large as fits() allows still seals when Pack's write
// recheck rewrites one of its directory entries larger: gone (a short key
// replaced by `"key":"","gone":true`) or keyed via a new backing row. A
// group sharing its seq is budgeted (dirBudget) so the rewrite fits; a
// lone group packed within the budget's padding (exact fit) that the
// rewrite pushes past the limit waits instead of pinning an unsealable
// seq.
func TestAOHPackedAtLimitSealsAfterRecheck(t *testing.T) {
	top := largestAdmitted(t)
	for _, tc := range []struct {
		name   string
		change func(k switchKeys)
		atTop  string
	}{
		{"gone", func(k switchKeys) { k.gone[7] = true }, "shipped"}, // the lone admission already costs gone
		{"via", func(k switchKeys) { k.via[7] = 1 << 62 }, "waits"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, s := packNoteAt(t, top, tc.change)
			assert.Equal(t, tc.atTop, st, "the largest lone row admitted")
			if st == "shipped" {
				assert.LessOrEqual(t, s.max, maxRecordBytes)
			}
			st, s = packNoteAt(t, top-100, tc.change)
			assert.Equal(t, "shipped", st, "within the budget the rewrite ships")
			assert.LessOrEqual(t, s.max, maxRecordBytes, "the rewritten record still seals")
		})
	}
}

// fits() pads every keyed entry (dirBudget), but a lone row whose exact
// encoding seals is never dropped as oversize for the padding: it is
// packed alone, and ships.
func TestAOHLoneRowInPaddingWindowShips(t *testing.T) {
	top := largestAdmitted(t)
	require.Greater(t, top, fullNote(t)-27, "admitted inside the padding window (dirBudget pads 27 bytes an entry)")
	st, s := packNoteAt(t, top, func(switchKeys) {})
	require.Equal(t, "shipped", st)
	assert.LessOrEqual(t, s.max, maxRecordBytes)
	st, _ = packNoteAt(t, top+1, func(switchKeys) {})
	assert.Equal(t, "oversize", st, "a byte past the admitted size is oversize")
}

// A child packed in the same seq as its NOT NULL parent waits with it when
// the parent is left out at Pack's write (here: its account answers
// another key by then), so it never ships without its parent; the next
// Pack ships both, the parent no later than the child.
func TestAOHPackWriteLeavesChildWithParent(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	keys := switchKeys{gone: map[int64]bool{}, rekey: map[int64]string{}, via: map[int64]int64{}}
	w.Keys = keys
	mustExec(t, d, `INSERT INTO digests (id, channel_id, period_from, period_to, type, summary) VALUES (7, '5:C1', 1, 2, 'channel', 's')`)
	mustExec(t, d, `INSERT INTO digest_topics (id, digest_id, title) VALUES (11, 7, 't')`)
	mustExec(t, d, `INSERT INTO digest_topics (id, digest_id, idx, title) VALUES (12, 7, 1, 'u')`)
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('acme', 'u')`)
	armed := true
	setStageHook(t, func(stage string) {
		if stage == stagePackWrite && armed {
			armed = false
			keys.rekey[5] = "slack:5b"
		}
	})
	bs := pack(t, w, 1)
	require.NotEmpty(t, bs)
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'digests' AND shipped_seq IS NULL`), "the digest waits")
	assert.Equal(t, 2, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'digest_topics' AND shipped_seq IS NULL`), "its topics wait with it")
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'custom_emojis' AND shipped_seq IS NULL`))

	more := pack(t, w, bs[len(bs)-1].SeqFrom+1)
	got := tablesIn(more)
	require.Contains(t, got, "digests")
	require.Contains(t, got, "digest_topics")
	assert.LessOrEqual(t, got["digests"], got["digest_topics"], "the parent ships no later than its child")
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE shipped_seq IS NULL`))
}

// A lone row admitted on its exact size still seals after the PURGE-02
// directory step rewrites its keyed entries gone after Pack committed
// (`"key":"","gone":true` is longer than a short key): the lone-row
// admission costs each keyed entry at the longer of the two forms.
func TestAOHLoneRowSealsAfterPurgeRewrite(t *testing.T) {
	// packed packs one briefing with an n-byte note; nil when oversize.
	packed := func(n int) (*Writer, *sql.DB, []Batch) {
		d := journalDB(t)
		w := testWriter(d)
		mustExec(t, d, `INSERT INTO briefings (user_id, date, team_pulse) VALUES ('5:UA', '2026-12-01', json_array(json_object('user_id', '7:UC', 'note', ?)))`, strings.Repeat("x", n))
		bs := pack(t, w, 1)
		if count(t, d, `SELECT COUNT(*) FROM handback_skipped WHERE reason = 'oversize'`) > 0 {
			return nil, nil, nil
		}
		return w, d, bs
	}
	w, d, bs := packed(largestAdmitted(t))
	require.NotNil(t, w)
	// The purge of slack 7 and slack 5 (their PURGE-02 directory step).
	mustExec(t, d, `UPDATE handback_batch_directory SET accounts = replace(replace(accounts, '"id":7,"key":"slack:7"', '"id":7,"key":"","gone":true'), '"id":5,"key":"slack:5"', '"id":5,"key":"","gone":true')`)
	require.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_batch_directory WHERE accounts LIKE '%"id":7,"key":"","gone":true%'`))
	s := &sizeSaver{t: t}
	shipAll(t, w, s, bs)
	assert.LessOrEqual(t, s.max, maxRecordBytes)
}

// Ship's own size check at the save: a stored record that no longer
// seals (here its stored row grown past the limit after Pack) is refused
// with an error before any save, the seq stays unshipped and nothing is
// sent, so no oversize record reaches the relay.
func TestAOHShipRefusesRecordThatDoesNotSeal(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('acme', 'u')`)
	bs := pack(t, w, 1)
	require.Len(t, bs, 1)
	mustExec(t, d, `UPDATE handback_batch_rows SET row = json_set(row, '$.pad', ?)`, strings.Repeat("x", maxRecordBytes))
	s := &sizeSaver{t: t}
	err := w.Ship(context.Background(), s, bs[0].SeqFrom)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not seal")
	assert.Zero(t, s.max, "nothing saved")
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_batches WHERE shipped = 0`), "the seq stays unshipped")
}

// A conditional reference (RemapIf) is a parent of the rows its condition
// holds on only: a task day-plan item names its unshipped target as a soft
// (nullable) parent, a manual item with the same source_id names none, so
// collect defers the task item with a target deferred in the same Pack.
func TestAOHParentsUnpackedReadsConditionalRefs(t *testing.T) {
	d := journalDB(t)
	mustExec(t, d, `INSERT INTO targets (id, text, period_start, period_end) VALUES (8, 'task', '2026-12-01', '2026-12-31')`)
	mustExec(t, d, `INSERT INTO day_plans (id, user_id, plan_date, generated_at) VALUES (2, 'U1', '2026-12-17', '2026-12-17T08:00:00Z')`)
	mustExec(t, d, `INSERT INTO day_plan_items (id, day_plan_id, kind, source_type, source_id, title) VALUES (20, 2, 'backlog', 'task', '8', 'do it')`)
	mustExec(t, d, `INSERT INTO day_plan_items (id, day_plan_id, kind, source_type, source_id, title) VALUES (21, 2, 'backlog', 'manual', '8', 'note')`)
	tx, err := d.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	p := &packer{w: testWriter(d), rtx: tx}
	for _, tc := range []struct {
		nkey string
		soft []string
	}{
		{`[20]`, []string{"targets\x00[8]"}},
		{`[21]`, nil},
	} {
		g := &group{table: "day_plan_items", nkey: tc.nkey, tag: "t"}
		require.NoError(t, p.reload(context.Background(), g))
		require.NoError(t, p.parentsUnpacked(context.Background(), g))
		assert.Equal(t, tc.soft, g.soft, tc.nkey)
		assert.Contains(t, g.parents, "day_plans\x00[2]", tc.nkey)
	}
}
