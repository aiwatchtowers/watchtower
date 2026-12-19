// Package simtest runs host runners against one in-memory relay for tests:
// each host has its own journal database and hub dir, all share the
// relay's clock, and a host's view of the relay can be taken down, turned
// off, or lag behind on chosen records (a record the relay has not shown
// yet). Nothing here touches the network or the wall clock's passing.
package simtest

import (
	"context"
	"database/sql"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/accounts"
	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/lease"
	"watchtower/internal/aoh/peer"
	"watchtower/internal/db"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
)

// Link is the workspace link id of the simulated pair; Zone its peer zone.
const Link = "link-1"

// Zone is the peer zone.
var Zone = transport.PeerZone(Link)

// T0 is the relay's time at the start.
var T0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// Ring is a lease.Keys holding one workspace key.
type Ring struct{ K peer.WorkspaceKey }

// Key is the key of epoch, when it is K's.
func (r Ring) Key(epoch uint32) (peer.WorkspaceKey, bool) { return r.K, epoch == r.K.Epoch }

// Current is K.
func (r Ring) Current() (peer.WorkspaceKey, bool) { return r.K, true }

// World is one relay, its clock and the workspace key.
type World struct {
	t   *testing.T
	F   *memfake.Fake
	Key peer.WorkspaceKey

	mu sync.Mutex
	at time.Time
}

// New is a world whose peer zone host ids join (the first creates it).
func New(t *testing.T, ids ...string) *World {
	t.Helper()
	w := &World{t: t, F: memfake.New(transport.KindRelay, nil), Key: peer.NewWorkspaceKey(), at: T0}
	w.F.SetRelayNow(T0)
	ctx := t.Context()
	first := w.F.As(ids[0])
	require.NoError(t, first.CreatePeerZone(ctx, Zone))
	for _, id := range ids[1:] {
		tok, _, err := first.InvitePeerHost(ctx, Zone)
		require.NoError(t, err)
		require.NoError(t, w.F.As(id).JoinPeerZone(ctx, Zone, tok))
	}
	return w
}

// Now is the relay's time.
func (w *World) Now() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.at
}

// Advance moves the relay's clock (and every host's) by d.
func (w *World) Advance(d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.at = w.at.Add(d)
	w.F.SetRelayNow(w.at)
}

// NodeConfig is one host of the world.
type NodeConfig struct {
	ID, Peer, Primary string
	Role              journal.Role
	// Edit changes the host config before New (Grants, Cleaners, Format).
	Edit func(*host.Config)
}

// Node is one host: its database, hub dir, runner and relay view.
type Node struct {
	w   *World
	cfg NodeConfig
	DB  *sql.DB
	// Store is DB as the product's *db.DB, for pipelines run in a phase.
	Store *db.DB
	Dir   string
	Host  *host.Host
	View  *View
	// HubOff makes the hub report no transport.
	HubOff bool
}

// View is one host's relay view: Down fails every call, SetFail with an
// error of choice; Hide keeps the
// records it names out of Changes (and the cursor below them), as a relay
// that has not shown them yet; AfterChanges runs after each Changes call;
// BeforeSave runs before each Save.
type View struct {
	transport.Transport

	mu           sync.Mutex
	down         bool
	fail         error
	hide         func(name string) bool
	afterChanges func(n int)
	beforeSave   func()
	saveFail     error
	calls        int
}

// SetDown takes the view down or up.
func (v *View) SetDown(down bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.down = down
}

// SetFail makes every Save, Delete and Changes fail with err (nil: none),
// as a relay refusing this host's calls.
func (v *View) SetFail(err error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.fail = err
}

// SetHide sets the hidden records (nil: none).
func (v *View) SetHide(f func(name string) bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.hide = f
}

// SetAfterChanges sets the hook run after each Changes call with its count.
func (v *View) SetAfterChanges(f func(n int)) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.afterChanges, v.calls = f, 0
}

// SetBeforeSave sets the hook run before each Save (nil: none).
func (v *View) SetBeforeSave(f func()) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.beforeSave = f
}

func (v *View) failure() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.down {
		return transport.ErrUnavailable
	}
	return v.fail
}

// SetSaveFail makes every Save fail with err while reads go on (nil:
// none): a host demoted to a reader of the zone.
func (v *View) SetSaveFail(err error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.saveFail = err
}

// Save fails while down.
func (v *View) Save(ctx context.Context, items []transport.SaveItem) ([]transport.Outcome, error) {
	if err := v.failure(); err != nil {
		return nil, err
	}
	v.mu.Lock()
	f, sf := v.beforeSave, v.saveFail
	v.mu.Unlock()
	if sf != nil {
		return nil, sf
	}
	if f != nil {
		f()
	}
	return v.Transport.Save(ctx, items)
}

// Delete fails while down.
func (v *View) Delete(ctx context.Context, zone string, items []transport.DeleteItem) ([]transport.Outcome, error) {
	if err := v.failure(); err != nil {
		return nil, err
	}
	return v.Transport.Delete(ctx, zone, items)
}

// Changes fails while down and leaves hidden records out.
func (v *View) Changes(ctx context.Context, zone string, since uint64) (transport.Batch, error) {
	if err := v.failure(); err != nil {
		return transport.Batch{}, err
	}
	b, err := v.Transport.Changes(ctx, zone, since)
	v.mu.Lock()
	hide, after := v.hide, v.afterChanges
	v.calls++
	n := v.calls
	v.mu.Unlock()
	if after != nil {
		defer after(n)
	}
	if err != nil || hide == nil {
		return b, err
	}
	var kept []transport.Stored
	var low uint64
	for _, s := range b.Changed {
		if hide(s.Name) {
			if low == 0 || s.RecordSeq < low {
				low = s.RecordSeq
			}
			continue
		}
		kept = append(kept, s)
	}
	b.Changed = kept
	if low != 0 {
		b.NewSeq, b.More = min(b.NewSeq, low-1), false
	}
	return b, nil
}

// Node adds a host: a journal database with the role's triggers, a hub
// dir, and a runner whose clocks are the relay's.
func (w *World) Node(c NodeConfig) *Node {
	w.t.Helper()
	store := db.OpenTestDB(w.t)
	d := store.DB
	d.SetMaxOpenConns(1)
	_, err := journal.InstallTriggers(context.Background(), d, c.Role)
	require.NoError(w.t, err)
	n := &Node{w: w, cfg: c, DB: d, Store: store, Dir: w.t.TempDir(), View: &View{Transport: w.F.As(c.ID)}}
	n.Restart()
	return n
}

// Restart builds the host's runner again over the same database and hub
// dir: a process that was killed and started again.
func (n *Node) Restart() {
	n.w.t.Helper()
	start := T0
	mono := func() time.Duration { return n.w.Now().Sub(start) }
	cfg := host.Config{
		DB: n.DB, HubDir: n.Dir, Zone: Zone,
		Self: n.cfg.ID, Peer: n.cfg.Peer, Primary: n.cfg.Primary, Role: n.cfg.Role,
		BaselineID: Link, Keys: Ring{n.w.Key},
		Relay: func() (transport.Transport, bool) {
			if n.HubOff {
				return nil, false
			}
			return n.View, true
		},
		Accounts: accounts.Mapper{}, AccountKeys: accounts.Keys{WorkspaceKey: n.w.Key},
		Clock:      synced{},
		HostClocks: lease.HostClocks{Wall: n.w.Now, Boot: func() (time.Duration, error) { return mono(), nil }, Mono: mono},
		Now:        n.w.Now,
		BootID:     func() (string, error) { return "boot-1", nil },
	}
	if n.cfg.Edit != nil {
		n.cfg.Edit(&cfg)
	}
	h, err := host.New(cfg)
	require.NoError(n.w.t, err)
	n.Host = h
}

// Tick runs one tick of the runner.
func (n *Node) Tick() { n.Host.RunOnce(n.w.t.Context()) }

// Phase runs one gated phase: when the host may write, f writes, and the
// phase ends. It says whether f ran.
func (n *Node) Phase(f func(d *sql.DB)) bool {
	if !n.Host.PhaseStart("sim") {
		return false
	}
	defer n.Host.PhaseEnd()
	f(n.DB)
	return true
}

// Emoji writes one custom emoji (a fenced Journal row).
func Emoji(t *testing.T, name string) func(d *sql.DB) {
	return func(d *sql.DB) {
		_, err := d.Exec(`INSERT INTO custom_emojis (name, url) VALUES (?, ?)
			ON CONFLICT(name) DO UPDATE SET url = excluded.url`, name, "https://example.com/"+name+".png")
		require.NoError(t, err)
	}
}

// Emojis lists a database's custom emoji names, sorted.
func Emojis(t *testing.T, d *sql.DB) []string {
	t.Helper()
	rows, err := d.Query(`SELECT name FROM custom_emojis ORDER BY name`)
	require.NoError(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		require.NoError(t, rows.Scan(&s))
		out = append(out, s)
	}
	require.NoError(t, rows.Err())
	return out
}

// Records lists the zone's live records by name with their plaintext
// (nil when it does not open), as host id sees them.
func (w *World) Records(t *testing.T, id string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	var since uint64
	for {
		b, err := w.F.As(id).Changes(t.Context(), Zone, since)
		require.NoError(t, err)
		for _, s := range b.Changed {
			plain, err := peer.Open(Ring{w.Key}, s.Name, s.Envelope)
			if err != nil {
				plain = nil
			}
			out[s.Name] = plain
		}
		for _, n := range b.Deleted {
			delete(out, n)
		}
		since = b.NewSeq
		if !b.More {
			return out
		}
	}
}

// Lease reads the lease record.
func (w *World) Lease(t *testing.T, id string) lease.Record {
	t.Helper()
	var r lease.Record
	if plain := w.Records(t, id)[peer.LeaseName]; plain != nil {
		require.NoError(t, jsonUnmarshal(plain, &r))
	}
	return r
}

// JournalOf says whether name is a journal record of writer's seq.
func JournalOf(name, writer string, seqs ...uint64) bool {
	_, h, s, _, err := peer.ParseJournalName(name)
	if err != nil || h != writer {
		return false
	}
	for _, x := range seqs {
		if s == x {
			return true
		}
	}
	return false
}

type synced struct{}

func (synced) Synced() bool { return true }

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }
