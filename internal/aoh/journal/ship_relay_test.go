package journal

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/relaytest"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/relay"
	"watchtower/internal/hub/transport/relay/relayv1"
)

// relayShipper is a hub's relay transport over relaytest, connected and
// owning a peer zone, with a TransportSaver into it.
type relayShipper struct {
	srv   *relaytest.Server
	tr    *relay.Transport
	saver TransportSaver
}

// singleKey is a KeyRing holding one key.
type singleKey struct{ k peer.WorkspaceKey }

func (r singleKey) Key(epoch uint32) (peer.WorkspaceKey, bool) { return r.k, epoch == r.k.Epoch }

func newRelayShipper(t *testing.T) *relayShipper {
	t.Helper()
	ctx := t.Context()
	srv := relaytest.Start(t)
	_, key, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	st, err := state.Open(filepath.Join(t.TempDir(), "hub"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	c := relay.NewClient(srv.URL, key)
	tr := relay.New(c, relay.Options{
		Origin: srv.URL, HubRelayID: c.DeviceID(), Store: st, AssetDir: t.TempDir(),
		Clock: func() time.Time { return time.UnixMilli(1_700_000_000_000) },
	})
	t.Cleanup(func() { _ = tr.Close() })
	srv.SetAccountState(&relayv1.AccountState{Phones: []*relayv1.SlotHolder{{PhoneDeviceId: "phone1", Paying: true}}})
	data := transport.DataZone(c.DeviceID())
	require.NoError(t, tr.Connect(ctx, []string{data}))
	for ev := range tr.Events() { // the socket is up once its zone reports
		if ev.Zone == data && ev.Err == nil {
			break
		}
	}
	zone := transport.PeerZone("link-1")
	require.NoError(t, tr.CreatePeerZone(ctx, zone))
	return &relayShipper{srv: srv, tr: tr, saver: TransportSaver{T: tr, Zone: zone, Key: testKey}}
}

// stored opens every journal record the relay holds in the peer zone.
func (r *relayShipper) stored(t *testing.T) map[string]Batch {
	t.Helper()
	out := map[string]Batch{}
	var since uint64
	for {
		b, err := r.tr.Changes(t.Context(), r.saver.Zone, since)
		require.NoError(t, err)
		for _, c := range b.Changed {
			plain, err := peer.Open(singleKey{testKey}, c.Name, c.Envelope)
			require.NoError(t, err, c.Name)
			var rec Batch
			require.NoError(t, json.Unmarshal(plain, &rec))
			out[c.Name] = rec
		}
		since = b.NewSeq
		if !b.More {
			return out
		}
	}
}

// Over the real relay transport: each record is sealed with the workspace
// key under its journal name, and peer.Open on the stored envelope gives
// back exactly the record as packed.
func TestAOHShipRelaySealsOpenableRecords(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	r := newRelayShipper(t)
	mustExec(t, d, `INSERT INTO briefings (user_id, date) VALUES ('3:U0AAA', '2026-12-01')`) // leak-check:allow
	mustExec(t, d, `INSERT INTO custom_emojis (name, url) VALUES ('acme', 'https://example.com/a.png')`)
	bs := pack(t, w, 1)
	require.Len(t, bs, 1)
	shipAll(t, w, r.saver, bs)

	got := r.stored(t)
	require.Len(t, got, len(bs[0].Tags))
	for _, tag := range bs[0].Tags {
		rec, ok := got[peer.JournalName(testBaseline, testHost, 1, tag)]
		require.True(t, ok, tag)
		assert.Equal(t, bs[0].Tags, rec.Tags)
		for _, row := range rec.Rows {
			assert.Equal(t, tag, row.AcctTag)
		}
	}
}

// A relay that saves a record and cuts the socket before answering
// (relaytest.DropAfterNext): the save expects the name absent, so the
// transport resends it; the resend meets the record already there with the
// same text (TransportSaver) and takes it as saved, at its first relay
// order. Ship finishes and marks the seq.
func TestAOHShipDropMidSaveResendsAbsentSave(t *testing.T) {
	d := journalDB(t)
	w := testWriter(d)
	r := newRelayShipper(t)
	mustExec(t, d, `INSERT INTO briefings (user_id, date) VALUES ('3:U0AAA', '2026-12-01')`) // leak-check:allow
	mustExec(t, d, `INSERT INTO briefings (user_id, date) VALUES ('5:U0BBB', '2026-12-01')`) // leak-check:allow
	first := pack(t, w, 1)
	require.Len(t, first, 1)
	require.Len(t, first[0].Tags, 2)

	r.srv.DropAfterNext("save")
	require.NoError(t, w.Ship(context.Background(), r.saver, 1))
	assert.Equal(t, 1, count(t, d, `SELECT COUNT(*) FROM handback_batches WHERE shipped = 1`))

	mustExec(t, d, `INSERT INTO briefings (user_id, date) VALUES ('3:U0CCC', '2026-12-02')`) // leak-check:allow
	again := pack(t, w, 2)
	require.Len(t, again, 1)
	assert.Equal(t, uint64(2), again[0].SeqFrom)
	shipAll(t, w, r.saver, again)

	got := r.stored(t)
	assert.Len(t, got, 3, "seq 1 whole (both tags), seq 2 once")
	for _, tag := range first[0].Tags {
		rec := got[peer.JournalName(testBaseline, testHost, 1, tag)]
		assert.Equal(t, first[0].Tags, rec.Tags, tag)
		assert.Len(t, rec.Rows, 1, tag)
	}
	assert.Empty(t, pack(t, w, 3))
}
