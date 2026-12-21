package journal

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/secure"
)

const (
	testHost     = "host-a"
	testBaseline = "b1"
)

// testKey is the workspace key the tests tag accounts and seal records with.
var testKey = peer.NewWorkspaceKey()

// tagOf is account id of source's tag: the real peer.AcctTag (32 hex), so
// record names parse with peer.ParseJournalName.
func tagOf(source string, id int64) string {
	return peer.AcctTag(testKey, fmt.Sprintf("%s:%d", source, id), 1)
}

// sortedTags is tags in the order a record's Tags carries them.
func sortedTags(tags ...string) []string {
	sort.Strings(tags)
	return tags
}

// fakeKeys tags accounts with tagOf; accounts in missing have no key.
type fakeKeys struct{ missing map[int64]bool }

func (k fakeKeys) Tag(_ context.Context, _ RowQuerier, source string, id int64) (string, bool, error) {
	if k.missing[id] {
		return "", false, nil
	}
	return tagOf(source, id), true, nil
}

// Key is the account's key in the test form "<source>:<id>": both test
// hosts number accounts alike, so sameAccounts maps every key to its id.
func (k fakeKeys) Key(_ context.Context, _ RowQuerier, source string, id int64) (string, int64, bool, error) {
	if k.missing[id] {
		return "", 0, false, nil
	}
	return fmt.Sprintf("%s:%d", source, id), id, true, nil
}

// sameAccounts maps a test account key "<source>:<id>" to id: every
// account mapped, alike on both hosts.
type sameAccounts struct{}

func (sameAccounts) Resolve(_ context.Context, _ RowQuerier, source, key string) (int64, AccountState, error) {
	var id int64
	if _, err := fmt.Sscanf(strings.TrimPrefix(key, source+":"), "%d", &id); err == nil {
		return id, AccountMapped, nil
	}
	return 0, AccountUnmapped, nil // not a test key: never mapped
}

type fakeFence struct {
	held bool
	cut  time.Time
}

func (f *fakeFence) HeldNow() bool        { return f.held }
func (f *fakeFence) VoidAfter() time.Time { return f.cut }

// fakeSaver is a peer zone: it keeps saved records by name with the zone's
// change counter at each save (one counter for every writer saving into
// it); failAt > 0 fails that save (1-based) after storing it, as a relay
// that saved and dropped the answer would.
type fakeSaver struct {
	saved  map[string][]byte
	seqs   map[string]uint64
	orig   map[string]uint64 // first save's counter of a replaced record
	zone   uint64
	calls  int
	failAt int
}

func (s *fakeSaver) SaveRecord(_ context.Context, name string, plain []byte) (uint64, error) {
	s.calls++
	if s.saved == nil {
		s.saved, s.seqs = map[string][]byte{}, map[string]uint64{}
	}
	// As TransportSaver: a record already there with the same text keeps
	// its first relay order; a changed one is overwritten at a new one.
	if had, ok := s.saved[name]; !ok || !bytes.Equal(had, plain) {
		s.zone++
		s.saved[name], s.seqs[name] = plain, s.zone
	}
	if s.calls == s.failAt {
		return 0, errors.New("connection dropped")
	}
	return s.order(name), nil
}

// order is the merge order of a stored record: a replaced one keeps its
// first save's counter (TransportSaver's orig_seq), as Pull reads it.
func (s *fakeSaver) order(name string) uint64 {
	if o := s.orig[name]; o > 0 {
		return o
	}
	return s.seqs[name]
}

// ReplaceRecord overwrites the record at a new change counter and, as
// TransportSaver.ReplaceRecord does, returns the first save's counter
// for a record that was there (the merge order every host reads).
func (s *fakeSaver) ReplaceRecord(_ context.Context, name string, plain []byte) (uint64, error) {
	s.calls++
	if s.saved == nil {
		s.saved, s.seqs = map[string][]byte{}, map[string]uint64{}
	}
	if s.orig == nil {
		s.orig = map[string]uint64{}
	}
	if had, ok := s.seqs[name]; ok && s.orig[name] == 0 {
		s.orig[name] = had
	}
	s.zone++
	s.saved[name], s.seqs[name] = plain, s.zone
	if s.calls == s.failAt {
		return 0, errors.New("connection dropped")
	}
	return s.order(name), nil
}

// The fake ranks a replaced record as TransportSaver does: at its first
// save's counter, in received and on a later SaveRecord of the name.
func TestAOHFakeSaverKeepsOrigOrderAfterReplace(t *testing.T) {
	ctx := t.Context()
	s := &fakeSaver{}
	tags := []string{peer.NoAccountTag}
	plain := func(v uint64) []byte {
		b, err := encodeJSON(record{Format: Format, Epoch: v, BaselineID: testBaseline, Host: testHost, SeqFrom: 1, SeqTo: 1, Tags: tags, Rows: []json.RawMessage{}})
		require.NoError(t, err)
		return b
	}
	name := peer.JournalName(testBaseline, testHost, 1, peer.NoAccountTag)
	first, err := s.SaveRecord(ctx, name, plain(1))
	require.NoError(t, err)
	s.zone += 5 // other writers' saves
	got, err := s.ReplaceRecord(ctx, name, plain(2))
	require.NoError(t, err)
	assert.Equal(t, first, got)
	assert.Equal(t, first, received(t, s, testHost, 1).RecordSeq[peer.NoAccountTag])
	again, err := s.SaveRecord(ctx, name, plain(2))
	require.NoError(t, err)
	assert.Equal(t, first, again, "a resend of the replaced record keeps the first order")
}

func (s *fakeSaver) record(t *testing.T, seq uint64, tag string) Batch {
	t.Helper()
	raw, ok := s.saved[peer.JournalName(testBaseline, testHost, seq, tag)]
	require.True(t, ok, "record %d/%s not saved", seq, tag)
	var b Batch
	require.NoError(t, json.Unmarshal(raw, &b))
	return b
}

func journalDB(t *testing.T) *sql.DB {
	t.Helper()
	d := openLooseDB(t)
	_, err := InstallTriggers(context.Background(), d, RolePrimary)
	require.NoError(t, err)
	return d
}

// testWriter is a primary holding the lease, every account keyed.
func testWriter(d *sql.DB) *Writer {
	return &Writer{DB: d, Host: testHost, BaselineID: testBaseline, Epoch: 1, Role: RolePrimary, Keys: fakeKeys{}, Fence: &fakeFence{held: true}}
}

func pack(t *testing.T, w *Writer, from uint64) []Batch {
	t.Helper()
	bs, err := w.Pack(context.Background(), from)
	require.NoError(t, err)
	return bs
}

func shipAll(t *testing.T, w *Writer, s RecordSaver, bs []Batch) {
	t.Helper()
	for _, b := range bs {
		require.NoError(t, w.Ship(context.Background(), s, b.SeqFrom))
	}
}

func mustExec(t *testing.T, d *sql.DB, q string, args ...any) {
	t.Helper()
	_, err := d.Exec(q, args...)
	require.NoError(t, err, q)
}

func count(t *testing.T, d *sql.DB, q string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, d.QueryRow(q, args...).Scan(&n), q)
	return n
}

// savedText joins the saved records as text.
func savedText(s *fakeSaver) string {
	var b strings.Builder
	for _, raw := range s.saved {
		b.Write(raw)
	}
	return b.String()
}

func encoded(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}

func tables(bs ...Batch) []string {
	var out []string
	for _, b := range bs {
		for _, r := range b.Rows {
			out = append(out, r.Table)
		}
	}
	return out
}

func TestAOHPackShipsCurrentStateAndDeletes(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('acme', 'https://example.com/1.png')`)
	mustExec(t, d, `UPDATE custom_emojis SET url = 'https://example.com/2.png' WHERE name = 'acme'`)
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('gone', 'https://example.com/g.png')`)
	mustExec(t, d, `DELETE FROM custom_emojis WHERE name = 'gone'`)
	bs := pack(t, w, 1)
	require.Len(t, bs, 1)
	b := bs[0]
	assert.Equal(t, uint64(1), b.SeqFrom)
	assert.Equal(t, []string{peer.NoAccountTag}, b.Tags)
	require.Len(t, b.Rows, 2, "one row per key, however many log rows")
	assert.Equal(t, "upsert", b.Rows[0].Op)
	assert.JSONEq(t, `["acme"]`, string(b.Rows[0].NKey))
	assert.Equal(t, "https://example.com/2.png", b.Rows[0].Cols["url"], "the state at pack time ships")
	assert.Equal(t, "delete", b.Rows[1].Op)
	assert.Nil(t, b.Rows[1].Cols)

	s := &fakeSaver{}
	shipAll(t, w, s, bs)
	rec := s.record(t, 1, peer.NoAccountTag)
	assert.Equal(t, b, rec, "the record is the packed batch")
	assert.Empty(t, pack(t, w, 2), "shipped: nothing left to pack")
	assert.Equal(t, 4, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE shipped_seq = 1`), "shipped log rows are kept for the peer's applied_seq")
}

func TestAOHPackOneRecordPerAccountTag(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	mustExec(t, d, `INSERT INTO briefings (user_id, date) VALUES ('3:U0AAA', '2026-12-01')`)
	mustExec(t, d, `INSERT INTO briefings (user_id, date) VALUES ('5:U0BBB', '2026-12-01')`)
	mustExec(t, d, `INSERT INTO briefings (user_id, date) VALUES ('U0CCC', '2026-12-02')`) // leak-check:allow
	bs := pack(t, w, 1)
	require.Len(t, bs, 1)
	assert.Equal(t, sortedTags(peer.NoAccountTag, tagOf("slack", 3), tagOf("slack", 5)), bs[0].Tags)

	s := &fakeSaver{}
	shipAll(t, w, s, bs)
	require.Len(t, s.saved, 3)
	rec := s.record(t, 1, tagOf("slack", 3))
	assert.Equal(t, bs[0].Tags, rec.Tags, "every record carries the header")
	require.Len(t, rec.Rows, 1)
	assert.Equal(t, tagOf("slack", 3), rec.Rows[0].AcctTag)
}

func TestAOHPackUnkeyedAccountWaits(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	mustExec(t, d, `INSERT INTO briefings (user_id, date) VALUES ('3:U0AAA', '2026-12-01')`)
	w.Keys = fakeKeys{missing: map[int64]bool{3: true}}
	assert.Empty(t, pack(t, w, 1), "a row whose account has no key yet waits")
	w.Keys = fakeKeys{}
	bs := pack(t, w, 1)
	require.Len(t, bs, 1)
	assert.Len(t, bs[0].Rows, 1)
}

// A row whose declared account the trigger could not read waits; it never
// ships under the no-account tag.
func TestAOHPackUnresolvedAccountWaits(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	mustExec(t, d, `INSERT INTO channels (id, name, type) VALUES ('C8', 'general', 'public')`)
	assert.Empty(t, pack(t, w, 1))
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE account_source = ? AND shipped_seq IS NULL`, UnresolvedSource))
}

func TestAOHJournalCanaryNeverShipsTranscript(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	mustExec(t, d, `INSERT INTO meeting_transcripts (id, title, transcript_text, chapters_json) VALUES (1, 'canary-title', 'canary-transcript-text', '[{"title":"canary-chapter"}]')`)
	mustExec(t, d, `INSERT INTO meeting_recaps (transcript_id, source_text, recap_json) VALUES (1, 'canary-source-text', '{"summary":"ok"}')`)
	attention := `[{"text":"canary-project-item","source_type":"project"},{"text":"canary-automation-item","source_type":"automation"},{"text":"kept-item","source_type":"slack"}]`
	what := `[{"text":"canary-workbench-note","channel_name":"","item_type":"note","importance":"high"},{"text":"kept-digest","digest_id":7,"channel_name":"general","item_type":"x","importance":"low"}]`
	mustExec(t, d, `INSERT INTO briefings (user_id, date, attention, what_happened) VALUES ('U0AAA', '2026-12-01', ?, ?)`, attention, what) // leak-check:allow
	bs := pack(t, w, 1)
	s := &fakeSaver{}
	shipAll(t, w, s, bs)
	out := savedText(s)
	assert.NotContains(t, out, "canary")
	assert.Contains(t, out, "kept-item")
	assert.Contains(t, out, "kept-digest")
	assert.Contains(t, encoded(t, bs), `{\"summary\":\"ok\"}`, "the recap itself ships")
}

func TestAOHScrubFailsClosed(t *testing.T) {
	v, err := scrubValue("@drop_attention_sources:project,automation", "not json canary")
	require.NoError(t, err)
	assert.Equal(t, "[]", v)
	v, err = scrubValue("@drop_workbench_automation_notes", nil)
	require.NoError(t, err)
	assert.Nil(t, v)
	_, err = scrubValue("@unknown", "[]")
	require.Error(t, err)
}

// MEETPRIV-02: nothing of a private recording reaches the journal — not
// its recap, not the notes of its event, not its chapters (they live in
// meeting_transcripts, a Never table) — whether it was private before the
// log, before the pack or only before the ship.
func TestMeetPriv02_JournalNeverCarriesPrivate(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	// Private from the start: nothing is logged.
	mustExec(t, d, `INSERT INTO meeting_transcripts (id, event_id, title, transcript_text, chapters_json, private) VALUES (1, 'ev1', 't', 'x', '[{"title":"canary-chapters-1"}]', 1)`)
	mustExec(t, d, `INSERT INTO meeting_recaps (id, transcript_id, source_text, recap_json) VALUES (1, 1, 's', '{"private":"canary-1"}')`)
	mustExec(t, d, `INSERT INTO meeting_notes (event_id, type, text) VALUES ('ev1', 'note', 'canary-note-1')`)
	assert.Zero(t, logCount(t, d, "meeting_recaps", "upsert"))
	assert.Zero(t, logCount(t, d, "meeting_notes", "upsert"))

	// Made private after the log: Pack reads the rows again and ships none.
	mustExec(t, d, `INSERT INTO meeting_transcripts (id, event_id, title, transcript_text, chapters_json) VALUES (2, 'ev2', 't', 'x', '[{"title":"canary-chapters-2"}]')`)
	mustExec(t, d, `INSERT INTO meeting_recaps (id, transcript_id, source_text, recap_json) VALUES (2, 2, 's', '{"private":"canary-2"}')`)
	mustExec(t, d, `INSERT INTO meeting_notes (event_id, type, text) VALUES ('ev2', 'note', 'canary-note-2')`)
	assert.Equal(t, 1, logCount(t, d, "meeting_recaps", "upsert"))
	mustExec(t, d, `UPDATE meeting_transcripts SET private = 1 WHERE id = 2`)
	bs := pack(t, w, 1)
	s := &fakeSaver{}
	shipAll(t, w, s, bs)

	// Made private after the pack, before the ship: Ship withholds them.
	mustExec(t, d, `INSERT INTO meeting_transcripts (id, event_id, title, transcript_text, chapters_json) VALUES (3, 'ev3', 't', 'x', '[{"title":"canary-chapters-3"}]')`)
	mustExec(t, d, `INSERT INTO meeting_recaps (id, transcript_id, source_text, recap_json) VALUES (3, 3, 's', '{"private":"canary-3"}')`)
	mustExec(t, d, `INSERT INTO meeting_notes (event_id, type, text) VALUES ('ev3', 'note', 'canary-note-3')`)
	bs = pack(t, w, uint64(len(bs)+1))
	require.Len(t, bs, 1)
	assert.Subset(t, tables(bs...), []string{"meeting_recaps", "meeting_notes"})
	mustExec(t, d, `UPDATE meeting_transcripts SET private = 1 WHERE id = 3`)
	shipAll(t, w, s, bs)

	assert.NotContains(t, savedText(s), "canary")
	for _, raw := range s.saved {
		var b Batch
		require.NoError(t, json.Unmarshal(raw, &b))
		assert.NotContains(t, tables(b), "meeting_recaps")
		assert.NotContains(t, tables(b), "meeting_notes")
	}
}

// Pack and Ship apply db.RecapNotPrivate on their own, over and above the
// table's Where: a Where that forgot the check still ships no private recap.
func TestAOHPackRecapNotPrivateIndependentOfWhere(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	mustExec(t, d, `INSERT INTO meeting_transcripts (id, title, transcript_text) VALUES (1, 't', 'x')`)
	mustExec(t, d, `INSERT INTO meeting_recaps (id, transcript_id, source_text, recap_json) VALUES (1, 1, 's', '{"r":"canary-pack"}')`)
	mustExec(t, d, `INSERT INTO meeting_transcripts (id, title, transcript_text) VALUES (2, 't', 'x')`)
	mustExec(t, d, `INSERT INTO meeting_recaps (id, transcript_id, source_text, recap_json) VALUES (2, 2, 's', '{"r":"canary-ship"}')`)

	spec := Tables["meeting_recaps"]
	t.Cleanup(func() { Tables["meeting_recaps"] = spec })
	loose := spec
	loose.Where = ""
	Tables["meeting_recaps"] = loose

	// Recap 2 is packed while its recording is not private yet.
	mustExec(t, d, `UPDATE meeting_transcripts SET private = 1 WHERE id = 1`)
	bs := pack(t, w, 1)
	require.Len(t, bs, 1)
	require.Len(t, bs[0].Rows, 1)
	assert.NotContains(t, encoded(t, bs), "canary-pack")
	mustExec(t, d, `UPDATE meeting_transcripts SET private = 1 WHERE id = 2`)
	s := &fakeSaver{}
	shipAll(t, w, s, bs)
	assert.NotContains(t, savedText(s), "canary")
	assert.Empty(t, s.record(t, 1, peer.NoAccountTag).Rows)
}

// ~10k small rows: every record's padded frame still fits under the
// relay's envelope limit, and Pack's size count is the record's real length.
func TestAOHBatchTinyRowsUnder900KB(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	tx, err := d.Begin()
	require.NoError(t, err)
	for i := range 10_000 {
		_, err := tx.Exec(`INSERT INTO custom_emojis (name, url) VALUES (?, ?)`, fmt.Sprintf("e%05d", i), "<&>")
		require.NoError(t, err)
	}
	require.NoError(t, tx.Commit())
	bs := pack(t, w, 1)
	require.NotEmpty(t, bs)
	s := &sizeSaver{t: t}
	rows := 0
	for i, b := range bs {
		assert.Equal(t, uint64(1+i), b.SeqFrom, "seqs are contiguous")
		require.NoError(t, w.Ship(context.Background(), s, b.SeqFrom))
		rows += len(b.Rows)
		raw := make([]json.RawMessage, len(b.Rows))
		total := 0
		for j, r := range b.Rows {
			enc, err := encodeJSON(r)
			require.NoError(t, err)
			raw[j] = enc
			total += len(enc)
		}
		h := w.header(b.SeqFrom, b.Tags)
		full := h
		full.Rows = raw
		enc, err := encodeJSON(full)
		require.NoError(t, err)
		assert.Equal(t, len(enc), recordLen(h, total, len(raw)), "the size count is the encoding's")
	}
	assert.Equal(t, 10_000, rows)
	assert.Greater(t, s.max, maxRecordBytes/2, "the test fills a record")
	assert.Contains(t, string(s.last), `<&>`, "no HTML escaping")
}

// sizeSaver checks that each record seals under the relay's limit.
type sizeSaver struct {
	t    *testing.T
	max  int
	last []byte
}

func (s *sizeSaver) SaveRecord(_ context.Context, name string, plain []byte) (uint64, error) {
	_, _, _, _, err := peer.ParseJournalName(name)
	require.NoError(s.t, err, "the record name parses")
	sealed, err := peer.Seal(testKey, name, plain)
	require.NoError(s.t, err, "%s: %d plain bytes do not seal", name, len(plain))
	assert.LessOrEqual(s.t, len(sealed), secure.MaxEnvelopeBytes)
	s.max, s.last = max(s.max, len(plain)), plain
	return 1, nil
}

func (s *sizeSaver) ReplaceRecord(ctx context.Context, name string, plain []byte) (uint64, error) {
	return s.SaveRecord(ctx, name, plain)
}

// A single row too large for one record is counted in handback_skipped,
// never silently dropped, and never ships.
func TestAOHPackOversizeRowCounted(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('ok', 'x')`)
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('huge', ?)`, strings.Repeat("b", secure.MaxEnvelopeBytes))
	bs := pack(t, w, 1)
	require.Len(t, bs, 1)
	require.Len(t, bs[0].Rows, 1)
	assert.JSONEq(t, `["ok"]`, string(bs[0].Rows[0].NKey))
	var tbl, nkey, reason string
	var size int
	require.NoError(t, d.QueryRow(`SELECT tbl, nkey, reason, bytes FROM handback_skipped`).Scan(&tbl, &nkey, &reason, &size))
	assert.Equal(t, "custom_emojis", tbl)
	assert.JSONEq(t, `["huge"]`, nkey)
	assert.Equal(t, "oversize", reason)
	assert.Greater(t, size, secure.MaxEnvelopeBytes)
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE shipped_seq IS NULL`))
}

// One Pack packs and returns at most MaxPackBatches batches; the rest waits
// for the next.
func TestAOHPackBounded(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	half := strings.Repeat("z", maxRecordBytes/2+1)
	for i := range MaxPackBatches + 3 {
		mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES (?, ?)`, fmt.Sprintf("e%02d", i), half)
	}
	bs := pack(t, w, 1)
	require.Len(t, bs, MaxPackBatches)
	assert.Equal(t, 3, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE shipped_seq IS NULL`))
	assert.Len(t, pack(t, w, 1), MaxPackBatches, "unshipped seqs fill the room: nothing new is packed")
	shipAll(t, w, &fakeSaver{}, bs)
	rest := pack(t, w, MaxPackBatches+1)
	require.Len(t, rest, 3)
	assert.Equal(t, uint64(MaxPackBatches+1), rest[0].SeqFrom)
}

// The primary without the lease: its own Journal rows wait (held, not
// deleted); the owner's edits and the tables it writes without the lease
// (spec §6.1) ship.
func TestAOHPackPrimaryUnleasedHoldsJournalRows(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	w.Fence = &fakeFence{held: false}
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('acme', 'x')`)                   // Journal: held
	mustExec(t, d, `INSERT INTO briefings (user_id, date) VALUES ('U0AAA', '2026-12-01')`)         // JournalOwner leak-check:allow
	insertWith(t, d, "media_items", map[string]any{"parent_kind": "gmail", "gmail_account_id": 4}) // written without the lease
	bs := pack(t, w, 1)
	require.Len(t, bs, 1)
	assert.ElementsMatch(t, []string{"briefings", "media_items"}, tables(bs...))
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'custom_emojis' AND shipped_seq IS NULL`), "held, not deleted")
	shipAll(t, w, &fakeSaver{}, bs)

	w.Fence = &fakeFence{held: true}
	bs = pack(t, w, 2)
	require.Len(t, bs, 1)
	assert.Equal(t, []string{"custom_emojis"}, tables(bs...))
}

// The always-on host that lost the lease: keys changed after its last
// renewal are void (log rows deleted), the others wait for the lease.
// Shipped log rows are never deleted.
func TestAOHPackAOHLostLeaseVoidsLaterRows(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	w.Role = RoleAOH
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('shipped', 'x')`)
	shipAll(t, w, &fakeSaver{}, pack(t, w, 1))
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('before', 'x')`)
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('after', 'x')`)
	lost := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	mustExec(t, d, `UPDATE handback_log SET created_at = '2026-12-01T09:59:59.999Z' WHERE nkey = '["before"]' OR nkey = '["shipped"]'`)
	mustExec(t, d, `UPDATE handback_log SET created_at = '2026-12-01T10:00:00.001Z' WHERE nkey = '["after"]'`)
	w.Fence = &fakeFence{held: false, cut: lost}
	assert.Empty(t, pack(t, w, 2))
	assert.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE nkey = '["after"]'`), "void")
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE nkey = '["before"]' AND shipped_seq IS NULL`), "waits")
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE nkey = '["shipped"]' AND shipped_seq = 1`), "shipped rows stay")

	// No renewal known (zero cut-off): nothing is void, everything waits.
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('later', 'x')`)
	w.Fence = &fakeFence{held: false}
	assert.Empty(t, pack(t, w, 2))
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE nkey = '["later"]'`))
}

// Packed while holding, the lease lost before the ship: Ship withholds the
// fenced rows (the primary's wait and return to the pool; the always-on
// host's written after the loss are void), every tag still ships (empty if
// need be), and the seq is marked shipped.
func TestAOHShipLostLeaseWithholds(t *testing.T) {
	for _, role := range []Role{RolePrimary, RoleAOH} {
		t.Run(fmt.Sprint(role), func(t *testing.T) {
			d := journalDB(t)
			w := testWriter(d)
			w.Role = role
			mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('acme', 'canary')`)      // Journal
			mustExec(t, d, `INSERT INTO briefings (user_id, date) VALUES ('U0AAA', '2026-12-01')`) // JournalOwner leak-check:allow
			mustExec(t, d, `UPDATE handback_log SET created_at = '2026-12-01T10:00:00.001Z'`)
			bs := pack(t, w, 1)
			require.Len(t, bs, 1)
			require.Len(t, bs[0].Rows, 2)

			w.Fence = &fakeFence{held: false, cut: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
			s := &fakeSaver{}
			shipAll(t, w, s, bs)
			rec := s.record(t, 1, peer.NoAccountTag)
			assert.Equal(t, []string{"briefings"}, tables(rec))
			assert.NotContains(t, savedText(s), "canary")
			assert.Equal(t, 1, count(t, d, `SELECT shipped FROM handback_batches WHERE seq = 1`))
			left := count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'custom_emojis' AND shipped_seq IS NULL`)
			if role == RoleAOH {
				assert.Zero(t, left, "void: written after the loss")
				return
			}
			assert.Equal(t, 1, left, "back in the pool")
			w.Fence = &fakeFence{held: true}
			again := pack(t, w, 2)
			require.Len(t, again, 1)
			assert.Equal(t, uint64(2), again[0].SeqFrom)
			assert.Equal(t, []string{"custom_emojis"}, tables(again...))
		})
	}
}

// A packed seq is immutable: resent after the rows changed, it carries the
// rows as packed; the change ships in a new seq.
func TestAOHPackResendIsImmutable(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('acme', 'https://example.com/1.png')`)
	first := pack(t, w, 1)
	require.Len(t, first, 1)
	s := &fakeSaver{failAt: 1}
	require.Error(t, w.Ship(context.Background(), s, 1))

	mustExec(t, d, `UPDATE custom_emojis SET url = 'https://example.com/2.png' WHERE name = 'acme'`)
	again := pack(t, w, 1)
	require.Len(t, again, 2)
	assert.Equal(t, first[0], again[0], "the resent seq is the packed one")
	s2 := &fakeSaver{}
	shipAll(t, w, s2, again)
	name := peer.JournalName(testBaseline, testHost, 1, peer.NoAccountTag)
	assert.Equal(t, s.saved[name], s2.saved[name], "byte for byte")
	assert.Equal(t, "https://example.com/2.png", s2.record(t, 2, peer.NoAccountTag).Rows[0].Cols["url"])
}

// A tag whose rows are all withheld at ship time (its account lost its key)
// still ships, empty; the rows wait in the pool.
func TestAOHShipWithheldTagShipsEmpty(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	mustExec(t, d, `INSERT INTO briefings (user_id, date) VALUES ('3:U0AAA', '2026-12-01')`)
	mustExec(t, d, `INSERT INTO briefings (user_id, date) VALUES ('5:U0BBB', '2026-12-01')`)
	bs := pack(t, w, 1)
	require.Len(t, bs, 1)
	w.Keys = fakeKeys{missing: map[int64]bool{5: true}}
	s := &fakeSaver{}
	shipAll(t, w, s, bs)
	rec := s.record(t, 1, tagOf("slack", 5))
	assert.Empty(t, rec.Rows)
	assert.Equal(t, sortedTags(tagOf("slack", 3), tagOf("slack", 5)), rec.Tags, "Tags fixed at pack time")
	assert.Len(t, s.record(t, 1, tagOf("slack", 3)).Rows, 1)
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE account_id = 5 AND shipped_seq IS NULL`))
}

// A row that references an account with no key is never packed (its own
// account's or another's); a key lost between Pack and Ship does not
// matter: Ship sends the directory Pack stored, with the packed key.
func TestAOHPackHoldsUnkeyedReference(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	w.Keys = fakeKeys{missing: map[int64]bool{5: true}}
	mustExec(t, d, `INSERT INTO tracks (id, text, owner_user_id) VALUES (1, 't', '5:U0BBB')`)
	assert.Empty(t, pack(t, w, 1), "held while account 5 has no key")
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'tracks' AND shipped_seq IS NULL`))

	w.Keys = fakeKeys{}
	bs := pack(t, w, 1)
	require.Len(t, bs, 1)
	w.Keys = fakeKeys{missing: map[int64]bool{5: true}}
	s := &fakeSaver{}
	require.NoError(t, w.Ship(context.Background(), s, 1))
	rec := s.record(t, 1, peer.NoAccountTag)
	assert.Equal(t, []BatchAccount{{Source: "slack", ID: 5, Key: "slack:5"}}, rec.Accounts)
}

// The highest packed seq is kept apart from the log rows: a purge that
// empties the top seq after an unconfirmed save never makes Pack reuse it.
func TestAOHPackReservedSeqNeverReused(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	mustExec(t, d, `INSERT INTO briefings (user_id, date) VALUES ('3:U0AAA', '2026-12-01')`)
	bs := pack(t, w, 1)
	require.Len(t, bs, 1)
	require.Error(t, w.Ship(context.Background(), &fakeSaver{failAt: 1}, 1))
	// The account is purged (aoh purge steps).
	mustExec(t, d, `DELETE FROM handback_log WHERE account_source = 'slack' AND account_id = 3`)
	mustExec(t, d, `DELETE FROM handback_batch_rows WHERE account_source = 'slack' AND account_id = 3`)
	mustExec(t, d, `INSERT INTO briefings (user_id, date) VALUES ('5:U0BBB', '2026-12-02')`)
	again := pack(t, w, 1)
	require.Len(t, again, 2)
	assert.Equal(t, uint64(1), again[0].SeqFrom)
	assert.Empty(t, again[0].Rows, "the emptied seq still ships")
	assert.Equal(t, uint64(2), again[1].SeqFrom, "a new seq, never the emptied one")
	s := &fakeSaver{}
	shipAll(t, w, s, again)
	assert.NotContains(t, savedText(s), "U0AAA")

	// Every stored seq pruned (the peer applied them): only reserved_seq
	// remembers them, and the next seq is still a new one, whatever `from`.
	require.NotZero(t, count(t, d, `SELECT COUNT(*) FROM handback_batch_directory`), "each seq's directory is stored with it")
	require.NoError(t, Prune(context.Background(), d, testBaseline, 2))
	require.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_batches`))
	require.Zero(t, count(t, d, `SELECT COUNT(*) FROM handback_batch_directory`), "pruned with its seq")
	mustExec(t, d, `INSERT INTO briefings (user_id, date) VALUES ('5:U0BBB', '2026-12-03')`) // leak-check:allow
	after := pack(t, w, 1)
	require.Len(t, after, 1)
	assert.Equal(t, uint64(3), after[0].SeqFrom, "a pruned seq is never reused")
}

// A crash after the saves and before the mark is the same as a dropped
// answer: the next Pack (restart) returns the same seq.
func TestAOHShipRestartAfterUnmarkedSaveResends(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('acme', 'https://example.com/1.png')`)
	bs := pack(t, w, 1)
	require.Len(t, bs, 1)
	// (process dies here: saved, not marked)
	again := pack(t, testWriter(d), 1)
	require.Len(t, again, 1)
	assert.Equal(t, bs[0], again[0])
}

// A purge deleting an account's log rows between Pack's read and its write
// leaves the rows out; the seq is stored anyway.
func TestAOHPackPurgeRaceLeavesRowsOut(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	r := &Row{Table: "custom_emojis", Op: "delete", NKey: json.RawMessage(`["a"]`), AcctTag: tagOf("slack", 3)}
	g := &group{table: "custom_emojis", nkey: `["a"]`, tag: tagOf("slack", 3), ids: []int64{99}, row: r, raw: []byte(`{}`)}
	tx, err := d.Begin()
	require.NoError(t, err)
	require.NoError(t, w.storeBatch(context.Background(), tx, &newBatch{seq: 1, groups: []*group{g}}, map[string]bool{}, "[]"))
	require.NoError(t, tx.Commit())
	b, rows, err := w.load(context.Background(), 1)
	require.NoError(t, err)
	assert.Empty(t, rows)
	assert.Equal(t, []string{peer.NoAccountTag}, b.Tags)
}

// Host-origin rows ship under [host, id]; a peer's rows (host set) are not
// this host's to ship.
func TestAOHPackHostOriginKey(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	mustExec(t, d, `INSERT INTO pipeline_runs (id, pipeline, host) VALUES (4, 'digest', '')`)
	mustExec(t, d, `INSERT INTO pipeline_runs (id, pipeline, host, origin_id) VALUES (5, 'digest', 'host-b', 9)`)
	bs := pack(t, w, 1)
	require.Len(t, bs, 1)
	require.Len(t, bs[0].Rows, 1)
	assert.JSONEq(t, `["host-a", 4]`, string(bs[0].Rows[0].NKey))
}
