package journal

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/transport"
)

// pagesT answers Changes with scripted pages, one per call, whatever the
// cursor.
type pagesT struct {
	transport.Transport
	pages []transport.Batch
	calls int
}

func (p *pagesT) Changes(context.Context, string, uint64) (transport.Batch, error) {
	b := p.pages[p.calls]
	p.calls++
	return b, nil
}

// shippedRecords packs and ships the journal's pending rows as seq and
// returns its records as the zone stores them, by name.
func shippedRecords(t *testing.T, w *Writer, seq uint64) map[string]transport.Stored {
	t.Helper()
	f, saver := memZone(t, time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	shipAll(t, w, saver, pack(t, w, seq))
	page, err := f.Changes(t.Context(), saver.Zone, 0)
	require.NoError(t, err)
	out := map[string]transport.Stored{}
	for _, s := range page.Changed {
		out[s.Name] = s
	}
	return out
}

// recopy is s at relay order recSeq, its batch changed by edit and sealed
// under key.
func recopy(t *testing.T, s transport.Stored, recSeq uint64, key peer.WorkspaceKey, edit func(*Batch)) transport.Stored {
	t.Helper()
	plain, err := peer.Open(singleKey{testKey}, s.Name, s.Envelope)
	require.NoError(t, err)
	b, err := decodeRecord(plain)
	require.NoError(t, err)
	if edit != nil {
		edit(&b)
	}
	plain, err = json.Marshal(b)
	require.NoError(t, err)
	rec, err := peer.SealRecord(key, s.Zone, s.Name, plain)
	require.NoError(t, err)
	s.Envelope, s.RecordSeq = rec.Envelope(), recSeq
	return s
}

func setEmojiURL(url string) func(*Batch) {
	return func(b *Batch) {
		for i := range b.Rows {
			if b.Rows[i].Table == "custom_emojis" {
				b.Rows[i].Cols["url"] = url
			}
		}
	}
}

func twoTagSeq(t *testing.T, seq uint64) (noAcct, slack transport.Stored) {
	t.Helper()
	p := journalDB(t)
	mustExec(t, p, `INSERT INTO custom_emojis (name, url) VALUES ('acme', 'https://example.com/new.png')`)
	mustExec(t, p, `INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('3:C1', '1700000000.000100', '3:U1', 'hi')`)
	recs := shippedRecords(t, testWriter(p), seq)
	noAcct = recs[peer.JournalName(testBaseline, testHost, seq, peer.NoAccountTag)]
	slack = recs[peer.JournalName(testBaseline, testHost, seq, tagOf("slack", 3))]
	require.NotEmpty(t, noAcct.Name)
	require.NotEmpty(t, slack.Name)
	return noAcct, slack
}

func emojiURL(t *testing.T, b Batch) any {
	t.Helper()
	for _, r := range b.Rows {
		if r.Table == "custom_emojis" {
			return r.Cols["url"]
		}
	}
	t.Fatal("no emoji row")
	return nil
}

// Two copies of one record (a re-save between pages) give the batch the
// newest copy's rows and relay order only, never both copies' rows; a Reset
// page drops what the pages before it gave.
func TestAOHPullTakesNewestCopyOfARecord(t *testing.T) {
	na, sl := twoTagSeq(t, 1)
	old := recopy(t, na, 5, testKey, setEmojiURL("https://example.com/old.png"))
	cur := recopy(t, na, 9, testKey, nil)
	sl = recopy(t, sl, 6, testKey, nil)

	for name, pages := range map[string][]transport.Batch{
		"old first": {
			{Changed: []transport.Stored{old, sl}, NewSeq: 6, More: true},
			{Changed: []transport.Stored{cur}, NewSeq: 9},
		},
		"new first": {
			{Changed: []transport.Stored{cur, sl}, NewSeq: 9, More: true},
			{Changed: []transport.Stored{old}, NewSeq: 9},
		},
		"reset drops the stale copy": {
			{Changed: []transport.Stored{old}, NewSeq: 5, More: true},
			{Changed: []transport.Stored{sl, cur}, NewSeq: 9, Reset: true},
		},
	} {
		got, err := Pull(t.Context(), &pagesT{pages: pages}, "z", singleKey{testKey}, aohHost, 0, nil)
		require.NoError(t, err, name)
		require.Len(t, got.Batches, 1, name)
		b := got.Batches[0]
		assert.Len(t, b.Rows, 2, "%s: one copy's rows", name)
		assert.Equal(t, "https://example.com/new.png", emojiURL(t, b), name)
		assert.Equal(t, uint64(9), b.RecordSeq[peer.NoAccountTag], name)
		assert.Equal(t, uint64(9), got.Cursor, name)
	}
}

// A record under a key epoch this host lacks holds the cursor (the key may
// arrive); a malformed one (does not open, or names another seq) is
// skipped and counted, and its seq waits without pinning the cursor.
func TestAOHPullHoldsCursorOnlyForMissingKeys(t *testing.T) {
	na1, sl1 := twoTagSeq(t, 1)
	na2, sl2 := twoTagSeq(t, 2)
	na3, sl3 := twoTagSeq(t, 3)
	na4, sl4 := twoTagSeq(t, 4)
	later := testKey
	later.Epoch++
	corrupt := recopy(t, na2, 3, testKey, nil)
	corrupt.Envelope[len(corrupt.Envelope)-1] ^= 0xff
	pages := []transport.Batch{{Changed: []transport.Stored{
		recopy(t, na1, 1, testKey, nil), recopy(t, sl1, 2, testKey, nil),
		corrupt, recopy(t, sl2, 4, testKey, nil),
		recopy(t, na3, 5, later, nil), recopy(t, sl3, 6, testKey, nil),
		recopy(t, na4, 7, testKey, func(b *Batch) { b.SeqFrom = 9 }), recopy(t, sl4, 8, testKey, nil),
	}, NewSeq: 8}}

	got, err := Pull(t.Context(), &pagesT{pages: pages}, "z", singleKey{testKey}, aohHost, 0, nil)
	require.NoError(t, err)
	require.Len(t, got.Batches, 1)
	assert.Equal(t, uint64(1), got.Batches[0].SeqFrom)
	assert.Equal(t, 2, got.Malformed, "the corrupt record and the one naming another seq")
	require.Len(t, got.Incomplete, 3)
	assert.Equal(t, uint64(4), got.Cursor, "held just below the record that waits for its key, not below the malformed one")
}

// countKeys counts the key lookups, i.e. the records Pull tried to open.
type countKeys struct {
	singleKey
	n *int
}

func (c countKeys) Key(epoch uint32) (peer.WorkspaceKey, bool) {
	*c.n++
	return c.singleKey.Key(epoch)
}

// A seq at or below the applied watermark is dropped on its name, before
// any decrypt: after a cursor reset (a pull from 0) the applied history is
// not opened again, and a copy of it under a key epoch this host lacks, or
// a corrupt one, neither holds the cursor nor counts as malformed.
func TestAOHPullSkipsAppliedSeqBeforeOpening(t *testing.T) {
	na1, sl1 := twoTagSeq(t, 1)
	na2, sl2 := twoTagSeq(t, 2)
	na3, sl3 := twoTagSeq(t, 3)
	later := testKey
	later.Epoch++
	corrupt := recopy(t, sl2, 4, testKey, nil)
	corrupt.Envelope[len(corrupt.Envelope)-1] ^= 0xff
	pages := []transport.Batch{{Changed: []transport.Stored{
		recopy(t, na1, 1, later, nil), recopy(t, sl1, 2, testKey, nil),
		recopy(t, na2, 3, testKey, nil), corrupt,
		recopy(t, na3, 5, testKey, nil), recopy(t, sl3, 6, testKey, nil),
	}, NewSeq: 6, Reset: true}}
	applied := []AppliedSeq{{Writer: testHost, BaselineID: testBaseline, Seq: 2}}

	opened := 0
	got, err := Pull(t.Context(), &pagesT{pages: pages}, "z", countKeys{singleKey{testKey}, &opened}, aohHost, 0, applied)
	require.NoError(t, err)
	require.Len(t, got.Batches, 1)
	assert.Equal(t, uint64(3), got.Batches[0].SeqFrom)
	assert.Empty(t, got.Incomplete)
	assert.Zero(t, got.Malformed)
	assert.Equal(t, uint64(6), got.Cursor, "the applied seq under an unknown epoch does not hold the cursor")
	assert.Equal(t, 2, opened, "only seq 3's two records are opened")
}

// A Reset page (the relay reads from 0: the pages after list its whole
// live set) drops every seq the pages before it gave, not only stale
// copies: a seq the relay no longer holds is not pulled.
func TestAOHPullResetDropsSeqsGoneFromTheRelay(t *testing.T) {
	na1, sl1 := twoTagSeq(t, 1)
	na2, sl2 := twoTagSeq(t, 2)
	pages := []transport.Batch{
		{Changed: []transport.Stored{recopy(t, na1, 1, testKey, nil), recopy(t, sl1, 2, testKey, nil)}, NewSeq: 2, More: true},
		{Changed: []transport.Stored{recopy(t, na2, 3, testKey, nil)}, NewSeq: 3, Reset: true, More: true},
		{Changed: []transport.Stored{recopy(t, sl2, 4, testKey, nil)}, NewSeq: 4},
	}
	got, err := Pull(t.Context(), &pagesT{pages: pages}, "z", singleKey{testKey}, aohHost, 0, nil)
	require.NoError(t, err)
	require.Len(t, got.Batches, 1)
	assert.Equal(t, uint64(2), got.Batches[0].SeqFrom)
	assert.Equal(t, uint64(4), got.Cursor)
}
