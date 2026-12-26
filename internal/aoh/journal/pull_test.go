package journal

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
)

// dropSaver saves through S but silently loses the records whose name
// contains drop: a record the relay never got.
type dropSaver struct {
	S    RecordSaver
	drop string
}

func (d dropSaver) SaveRecord(ctx context.Context, name string, plain []byte) (uint64, error) {
	if d.drop != "" && strings.Contains(name, d.drop) {
		return 0, nil
	}
	return d.S.SaveRecord(ctx, name, plain)
}

func (d dropSaver) ReplaceRecord(ctx context.Context, name string, plain []byte) (uint64, error) {
	if d.drop != "" && strings.Contains(name, d.drop) {
		return 0, nil
	}
	return d.S.ReplaceRecord(ctx, name, plain)
}

func memZone(t *testing.T, now time.Time) (*memfake.Fake, TransportSaver) {
	t.Helper()
	f := memfake.New(transport.KindRelay, func() time.Time { return now })
	zone := transport.PeerZone("link-1")
	require.NoError(t, f.CreatePeerZone(t.Context(), zone))
	return f, TransportSaver{T: f, Zone: zone, Key: testKey}
}

func TestAOHPullGroupsCompleteSeqsAndHoldsIncomplete(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	f, saver := memZone(t, now)
	p := journalDB(t)
	w := testWriter(p)
	ctx := context.Background()

	// Seq 1: two tags, both saved.
	mustExec(t, p, `INSERT INTO custom_emojis (name, url) VALUES ('acme', 'https://example.com/1.png')`)
	mustExec(t, p, `INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('3:C1', '1700000000.000100', '3:U1', 'hi')`)
	shipAll(t, w, saver, pack(t, w, 1))
	// Seq 2: the slack tag's record is lost on the way.
	mustExec(t, p, `INSERT INTO custom_emojis (name, url) VALUES ('later', 'https://example.com/2.png')`)
	mustExec(t, p, `INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('3:C1', '1700000001.000100', '3:U1', 'yo')`)
	shipAll(t, w, dropSaver{S: saver, drop: "/" + tagOf("slack", 3)}, pack(t, w, 2))
	// A record of another prefix in the zone is no journal.
	rec, err := peer.SealRecord(testKey, saver.Zone, peer.AppliedPrefix+testHost, []byte(`{}`))
	require.NoError(t, err)
	_, err = f.Save(ctx, []transport.SaveItem{{Record: rec}})
	require.NoError(t, err)

	got, err := Pull(ctx, f, saver.Zone, singleKey{testKey}, aohHost, 0, nil)
	require.NoError(t, err)
	require.Len(t, got.Batches, 1, "only the complete seq")
	b := got.Batches[0]
	assert.Equal(t, testHost, b.Host)
	assert.Equal(t, uint64(1), b.SeqFrom)
	assert.Len(t, b.Rows, 2)
	assert.Len(t, b.RecordSeq, 2, "a record seq per tag")
	assert.Equal(t, now, b.SavedAt.UTC())
	for i := 1; i < len(b.Rows); i++ {
		assert.Less(t, b.Rows[i-1].Order, b.Rows[i].Order, "rows in pack order")
	}

	require.Len(t, got.Incomplete, 1)
	assert.Equal(t, SeqRef{Host: testHost, BaselineID: testBaseline, Seq: 2}, got.Incomplete[0].SeqRef)
	seq1 := max(b.RecordSeq[peer.NoAccountTag], b.RecordSeq[tagOf("slack", 3)])
	assert.Equal(t, seq1, got.Cursor, "the cursor holds just below the incomplete seq's first record")
	again, err := Pull(ctx, f, saver.Zone, singleKey{testKey}, aohHost, got.Cursor, nil)
	require.NoError(t, err)
	assert.Len(t, again.Incomplete, 1, "the incomplete seq's records come again from the cursor")

	// The writer's own records are not pulled back.
	own, err := Pull(ctx, f, saver.Zone, singleKey{testKey}, testHost, 0, nil)
	require.NoError(t, err)
	assert.Empty(t, own.Batches)
	assert.Empty(t, own.Incomplete)

	// A pulled batch applies.
	a := aohDB(t)
	res, err := Apply(ctx, a, atAOH, b, sameAccounts{})
	require.NoError(t, err)
	assert.True(t, res.Applied)
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM custom_emojis WHERE name = 'acme'`))
}

// A child's reference to a host-scoped parent ships as the parent's
// natural key, [host, id], never the bare local id.
func TestAOHPackShipsRefAsHostKey(t *testing.T) {
	p := journalDB(t)
	mustExec(t, p, `INSERT INTO pipeline_runs (id, pipeline) VALUES (5, 'digests')`)
	mustExec(t, p, `INSERT INTO pipeline_steps (id, run_id, step, total) VALUES (9, 5, 1, 1)`)
	bs := pack(t, testWriter(p), 1)
	require.Len(t, bs, 1)
	var step *Row
	for i := range bs[0].Rows {
		if bs[0].Rows[i].Table == "pipeline_steps" {
			step = &bs[0].Rows[i]
		}
	}
	require.NotNil(t, step)
	assert.JSONEq(t, `["host-a",9]`, string(step.NKey))
	ref, err := json.Marshal(step.Cols["run_id"])
	require.NoError(t, err)
	assert.JSONEq(t, `["host-a",5]`, string(ref))
}

// A replacement of a seq this host applied already (a fence replace of one
// tag) is dropped by Pull, not waited on: its other records lie before the
// cursor, so as an incomplete seq it would pin the cursor and be fetched
// again on every Pull.
func TestAOHPullDropsReplacedAppliedSeq(t *testing.T) {
	_, saver := memZone(t, time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	ctx := t.Context()
	tags := []string{tagOf("google", 3), peer.NoAccountTag}
	sort.Strings(tags)
	save := func(tag string, replace bool) {
		t.Helper()
		plain, err := encodeJSON(record{Format: Format, Epoch: 1, BaselineID: testBaseline, Host: testHost, SeqFrom: 1, SeqTo: 1, Tags: tags, Rows: []json.RawMessage{}})
		require.NoError(t, err)
		name := peer.JournalName(testBaseline, testHost, 1, tag)
		if replace {
			_, err = saver.ReplaceRecord(ctx, name, plain)
		} else {
			_, err = saver.SaveRecord(ctx, name, plain)
		}
		require.NoError(t, err)
	}
	for _, tag := range tags {
		save(tag, false)
	}
	first, err := Pull(ctx, saver.T, saver.Zone, singleKey{testKey}, aohHost, 0, nil)
	require.NoError(t, err)
	require.Len(t, first.Batches, 1)
	applied := []AppliedSeq{{Writer: testHost, BaselineID: testBaseline, Seq: 1}}

	save(tags[1], true)
	next, err := Pull(ctx, saver.T, saver.Zone, singleKey{testKey}, aohHost, first.Cursor, applied)
	require.NoError(t, err)
	assert.Empty(t, next.Batches)
	assert.Empty(t, next.Incomplete, "an applied seq is not waited on")
	assert.Greater(t, next.Cursor, first.Cursor, "the cursor moves past the replacement")

	again, err := Pull(ctx, saver.T, saver.Zone, singleKey{testKey}, aohHost, next.Cursor, applied)
	require.NoError(t, err)
	assert.Empty(t, again.Incomplete)
	assert.Equal(t, next.Cursor, again.Cursor, "no re-fetch loop")
}
