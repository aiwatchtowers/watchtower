package memory

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/peer"
	"watchtower/internal/db"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
	mem "watchtower/internal/memory"
)

const (
	primaryID = "hub-primary"
	aohID     = "hub-aoh"
)

type ring struct{ k peer.WorkspaceKey }

func (r ring) Key(e uint32) (peer.WorkspaceKey, bool) { return r.k, e == r.k.Epoch }
func (r ring) Current() (peer.WorkspaceKey, bool)     { return r.k, true }

// rig is a primary and an always-on host over one memfake peer zone; ack
// publishes the AOH's applied/<aoh> the way its host runner does.
type rig struct {
	f      *memfake.Fake
	zone   string
	keys   ring
	now    time.Time
	pVault string
	pHub   string
	aVault string
	aHub   string
	aDB    *db.DB
	ship   *Shipper
	app    *Applier
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{now: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), keys: ring{peer.NewWorkspaceKey()}}
	r.f = memfake.New(transport.KindRelay, func() time.Time { return r.now })
	r.zone = transport.PeerZone("link-1")
	require.NoError(t, r.f.CreatePeerZone(t.Context(), r.zone))
	pRoot, aRoot := t.TempDir(), t.TempDir()
	r.pVault, r.pHub = filepath.Join(pRoot, "memory"), filepath.Join(pRoot, "hub")
	r.aVault, r.aHub = filepath.Join(aRoot, "memory"), filepath.Join(aRoot, "hub")
	require.NoError(t, os.MkdirAll(r.pHub, 0o700))
	require.NoError(t, os.MkdirAll(r.aHub, 0o700))
	d, err := db.Open(":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { _ = d.Close() })
	r.aDB = d
	r.ship = r.newShipper()
	r.app = r.newApplier()
	return r
}

func (r *rig) newShipper() *Shipper {
	return &Shipper{Zone: r.zone, Peer: aohID, Keys: r.keys, HubDir: r.pHub, Vault: r.pVault}
}

func (r *rig) newApplier() *Applier {
	return &Applier{Zone: r.zone, Self: aohID, Keys: r.keys, HubDir: r.aHub, Vault: r.aVault, DB: r.aDB}
}

func (r *rig) shipTick(t *testing.T, tr transport.Transport) {
	t.Helper()
	require.NoError(t, r.ship.Tick(t.Context(), tr))
}

func (r *rig) applyTick(t *testing.T) {
	t.Helper()
	require.NoError(t, r.app.Tick(t.Context(), r.f))
}

// ack publishes the AOH's applied record carrying its Mem ack.
func (r *rig) ack(t *testing.T) {
	t.Helper()
	saver := journal.TransportSaver{T: r.f, Zone: r.zone, Key: r.keys.k}
	require.NoError(t, journal.PublishApplied(t.Context(), saver, journal.AppliedRecord{Host: aohID, Mem: r.app.MemApplied()}))
}

// round is one tick of each side and the ack.
func (r *rig) round(t *testing.T) {
	t.Helper()
	r.shipTick(t, r.f)
	r.applyTick(t)
	r.ack(t)
}

func node(id, title string) mem.Node {
	return mem.Node{ID: id, Type: "entity", Tier: "long", Status: "active", Title: title, Body: "# " + title + "\n\nAbout " + title + ".\n"}
}

func (r *rig) writeNodes(t *testing.T, nodes ...mem.Node) {
	t.Helper()
	v, err := mem.OpenVault(r.pVault)
	require.NoError(t, err)
	ids := make([]string, len(nodes))
	for i, n := range nodes {
		ids[i] = n.ID
	}
	_, err = v.WriteNodes(nodes, mem.CommitMsg{Op: "seed", Summary: "test", Cause: "run:5", NodeIDs: ids})
	require.NoError(t, err)
}

// files is the vault's copied files, path → content.
func files(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	if _, err := os.Stat(root); errors.Is(err, fs.ErrNotExist) {
		return out
	}
	require.NoError(t, walkVault(root, func(rel string, _ fs.FileInfo) error {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		out[rel] = string(b)
		return err
	}))
	return out
}

// memRecords is the mem/ records left in the zone.
func (r *rig) memRecords(t *testing.T) []string {
	t.Helper()
	b, err := r.f.Changes(t.Context(), r.zone, 0)
	require.NoError(t, err)
	var out []string
	for _, c := range b.Changed {
		if strings.HasPrefix(c.Name, peer.MemPrefix) {
			out = append(out, c.Name)
		}
	}
	sort.Strings(out)
	return out
}

func indexRows(t *testing.T, d *db.DB) []string {
	t.Helper()
	rows, err := d.Query(`SELECT id || ' ' || content_hash FROM memory_nodes ORDER BY id`)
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

func copyCommits(t *testing.T, vault string) int {
	t.Helper()
	repo, err := git.PlainOpen(vault)
	require.NoError(t, err)
	it, err := repo.Log(&git.LogOptions{})
	require.NoError(t, err)
	n := 0
	require.NoError(t, it.ForEach(func(c *object.Commit) error {
		if strings.HasPrefix(c.Message, "memory(aoh-copy)") {
			n++
		}
		return nil
	}))
	return n
}

// TestAOHMemoryVaultCopyReindexes: the vault's files reach the AOH and its
// index equals a reindex of them on the primary (MEM-02); a delta carries
// only the changed files and drops a removed one; the acked version's
// records are deleted.
func TestAOHMemoryVaultCopyReindexes(t *testing.T) {
	r := newRig(t)
	r.writeNodes(t, node("ent_a", "Alpha"), node("ent_b", "Beta"), node("ent_c", "Gamma"))
	r.round(t)
	require.Equal(t, uint64(1), r.app.MemApplied())
	assert.Equal(t, files(t, r.pVault), files(t, r.aVault))

	pDB, err := db.Open(":memory:")
	require.NoError(t, err)
	defer pDB.Close()
	pv, err := mem.OpenExistingVault(r.pVault)
	require.NoError(t, err)
	_, err = mem.Reconcile(pv, pDB, nil)
	require.NoError(t, err)
	assert.Equal(t, indexRows(t, pDB), indexRows(t, r.aDB))
	assert.Len(t, indexRows(t, r.aDB), 3)

	// A delta: one node changed, one removed.
	r.writeNodes(t, node("ent_a", "Alpha two"))
	require.NoError(t, os.Remove(filepath.Join(r.pVault, "entities", "ent_c.md")))
	r.round(t) // ack of 1 → its records go; version 2 planned and applied
	require.Equal(t, uint64(2), r.app.MemApplied())
	assert.Equal(t, files(t, r.pVault), files(t, r.aVault))
	_, err = mem.Reconcile(pv, pDB, nil)
	require.NoError(t, err)
	assert.Equal(t, indexRows(t, pDB), indexRows(t, r.aDB))
	assert.Len(t, indexRows(t, r.aDB), 2)

	var st shipState
	require.NoError(t, loadJSON(filepath.Join(r.pHub, ShipStateFile), &st))
	assert.Len(t, st.Inflight.Manifest.Files, 1, "a delta ships the changed file only")
	assert.Equal(t, []string{"entities/ent_c.md"}, st.Inflight.Manifest.Removed)

	r.shipTick(t, r.f) // reads the ack of 2
	assert.Empty(t, r.memRecords(t))
	assert.Equal(t, 2, copyCommits(t, r.aVault))
	r.round(t)
	assert.Equal(t, uint64(2), r.app.MemApplied(), "nothing changed: no new version")
}

// TestAOHVaultManifestGatesSeed: parts without their manifest never move
// into the vault and never ack (Task 17's seed gate waits on the ack).
func TestAOHVaultManifestGatesSeed(t *testing.T) {
	r := newRig(t)
	r.writeNodes(t, node("ent_a", "Alpha"))
	r.shipTick(t, r.f)
	_, err := r.f.Delete(t.Context(), r.zone, []transport.DeleteItem{{Name: manifestName(1)}})
	require.NoError(t, err)
	r.now = r.now.Add(time.Hour)
	r.applyTick(t)
	r.applyTick(t)
	assert.Zero(t, r.app.MemApplied())
	assert.NotContains(t, files(t, r.aVault), "entities/ent_a.md")
	assert.Empty(t, indexRows(t, r.aDB))
	_, err = os.Stat(filepath.Join(r.aHub, StageDir, "1", movingMarker))
	assert.ErrorIs(t, err, fs.ErrNotExist)
}

// TestAOHPartialVaultCopyWaits: a version missing a part waits; past
// MissingAfter of relay time it is asked for again, and the primary's
// full copy applies.
func TestAOHPartialVaultCopyWaits(t *testing.T) {
	r := newRig(t)
	r.writeNodes(t, node("ent_a", "Alpha"), node("ent_b", "Beta"))
	r.shipTick(t, r.f)
	_, err := r.f.Delete(t.Context(), r.zone, []transport.DeleteItem{{Name: partName(1, 0, 0)}})
	require.NoError(t, err)

	r.now = r.now.Add(MissingAfter - time.Minute)
	r.applyTick(t)
	assert.Zero(t, r.app.MemApplied())
	assert.Zero(t, r.reseedMem(t), "within the window it waits")

	r.now = r.now.Add(2 * time.Minute)
	r.applyTick(t)
	assert.Equal(t, uint64(1), r.reseedMem(t))
	r.round(t)
	assert.Equal(t, uint64(2), r.app.MemApplied())
	assert.Equal(t, files(t, r.pVault), files(t, r.aVault))
	r.applyTick(t)
	assert.Zero(t, r.reseedMem(t), "the ask is cleared once a copy applied")
}

func (r *rig) reseedMem(t *testing.T) uint64 {
	t.Helper()
	b, err := r.f.Changes(t.Context(), r.zone, 0)
	require.NoError(t, err)
	for _, c := range b.Changed {
		if c.Name == peer.ReseedPrefix+aohID {
			plain, err := peer.Open(r.keys, c.Name, c.Envelope)
			require.NoError(t, err)
			return reseedMem(plain)
		}
	}
	return 0
}

// failing fails Save after n part saves and Delete while failDelete: the
// host dies or the relay drops.
type failing struct {
	transport.Transport
	parts      int
	failDelete bool
}

func (f *failing) Save(ctx context.Context, items []transport.SaveItem) ([]transport.Outcome, error) {
	for _, it := range items {
		if strings.HasPrefix(it.Record.WireName(), peer.MemPrefix) && !strings.HasPrefix(it.Record.WireName(), peer.MemManifestPrefix) {
			if f.parts == 0 {
				return nil, errors.New("host died")
			}
			f.parts--
		}
	}
	return f.Transport.Save(ctx, items)
}

func (f *failing) Delete(ctx context.Context, zone string, items []transport.DeleteItem) ([]transport.Outcome, error) {
	if f.failDelete {
		return nil, errors.New("relay dropped the answer")
	}
	return f.Transport.Delete(ctx, zone, items)
}

// TestAOHVaultCopyCrashMidShipResumes: the primary dies after half the
// files; the restart drops that version and ships the copy again under a
// new one; the AOH ends with the whole vault, moved once.
func TestAOHVaultCopyCrashMidShipResumes(t *testing.T) {
	r := newRig(t)
	r.writeNodes(t, node("ent_a", "Alpha"), node("ent_b", "Beta"), node("ent_c", "Gamma"), node("ent_d", "Delta"))
	n := len(files(t, r.pVault))
	require.Error(t, r.ship.Tick(t.Context(), &failing{Transport: r.f, parts: n / 2}))
	r.applyTick(t) // stages the half it sees; no manifest
	assert.Zero(t, r.app.MemApplied())

	r.ship = r.newShipper() // restart
	r.round(t)
	assert.Equal(t, uint64(2), r.app.MemApplied())
	assert.Equal(t, files(t, r.pVault), files(t, r.aVault))
	assert.Equal(t, 1, copyCommits(t, r.aVault))
	r.shipTick(t, r.f)
	assert.Empty(t, r.memRecords(t), "version 1's half and version 2 are gone")
	r.applyTick(t)
	_, err := os.Stat(filepath.Join(r.aHub, StageDir, "1"))
	assert.ErrorIs(t, err, fs.ErrNotExist, "the dropped version's stage is removed")
}

// TestAOHVaultCopyBudgetResumesSameVersion: a tick cut short in the same
// process (its budget) carries on with the same version.
func TestAOHVaultCopyBudgetResumesSameVersion(t *testing.T) {
	r := newRig(t)
	r.writeNodes(t, node("ent_a", "Alpha"), node("ent_b", "Beta"))
	require.Error(t, r.ship.Tick(t.Context(), &failing{Transport: r.f, parts: 1}))
	r.round(t)
	assert.Equal(t, uint64(1), r.app.MemApplied())
	assert.Equal(t, files(t, r.pVault), files(t, r.aVault))
}

// TestAOHVaultHashMismatchRefetches: a part whose bytes do not hash to the
// manifest is asked for again at once; the full copy that follows applies.
func TestAOHVaultHashMismatchRefetches(t *testing.T) {
	r := newRig(t)
	r.writeNodes(t, node("ent_a", "Alpha"))
	r.shipTick(t, r.f)
	require.NoError(t, put(t.Context(), r.f, r.zone, r.keys, partName(1, 0, 0), []byte("tampered")))
	r.applyTick(t)
	assert.Zero(t, r.app.MemApplied())
	assert.Equal(t, uint64(1), r.reseedMem(t))
	assert.NotContains(t, files(t, r.aVault), "entities/ent_a.md")

	r.round(t)
	assert.Equal(t, uint64(2), r.app.MemApplied())
	assert.Equal(t, files(t, r.pVault), files(t, r.aVault))
}

// TestAOHVaultStageCrashMovesOnce: the AOH dies mid-move; the restart
// finishes the move from the marker (without the relay), commits once.
func TestAOHVaultStageCrashMovesOnce(t *testing.T) {
	r := newRig(t)
	r.writeNodes(t, node("ent_a", "Alpha"), node("ent_b", "Beta"), node("ent_c", "Gamma"))
	r.shipTick(t, r.f)
	moved := 0
	afterMove = func(string) error {
		moved++
		if moved == 2 {
			return errors.New("host died")
		}
		return nil
	}
	t.Cleanup(func() { afterMove = nil })
	require.Error(t, r.app.Tick(t.Context(), r.f))
	assert.Zero(t, r.app.MemApplied())
	afterMove = nil

	r.app = r.newApplier() // restart
	require.NoError(t, r.app.Tick(t.Context(), nil))
	assert.Equal(t, uint64(1), r.app.MemApplied())
	assert.Equal(t, files(t, r.pVault), files(t, r.aVault))
	assert.Equal(t, 1, copyCommits(t, r.aVault))
	assert.Len(t, indexRows(t, r.aDB), 3)
	r.applyTick(t)
	assert.Equal(t, 1, copyCommits(t, r.aVault), "the version moves once")
	_, err := os.Stat(filepath.Join(r.aHub, StageDir, "1"))
	assert.ErrorIs(t, err, fs.ErrNotExist)
}

// TestAOHMemRecordDeletedAfterAck: a crash between reading the ack and
// deleting the records (the delete fails) deletes them on the next tick.
func TestAOHMemRecordDeletedAfterAck(t *testing.T) {
	r := newRig(t)
	r.writeNodes(t, node("ent_a", "Alpha"))
	r.round(t)
	require.NotEmpty(t, r.memRecords(t))
	require.Error(t, r.ship.Tick(t.Context(), &failing{Transport: r.f, parts: 1 << 20, failDelete: true}))
	var st shipState
	require.NoError(t, loadJSON(filepath.Join(r.pHub, ShipStateFile), &st))
	assert.Equal(t, uint64(1), st.Acked, "the ack is recorded before the delete")
	require.NotEmpty(t, r.memRecords(t))

	r.ship = r.newShipper() // and a restart for good measure
	r.shipTick(t, r.f)
	assert.Empty(t, r.memRecords(t))
}

// TestAOHVaultShipAllIsFull: ShipAll (Task 17) copies every file under a
// new version, whatever the AOH held; an extra file on the AOH goes.
func TestAOHVaultShipAllIsFull(t *testing.T) {
	r := newRig(t)
	r.writeNodes(t, node("ent_a", "Alpha"), node("ent_b", "Beta"))
	r.round(t)
	require.Equal(t, uint64(1), r.app.MemApplied())
	require.NoError(t, os.WriteFile(filepath.Join(r.aVault, "entities", "ent_z.md"), []byte("stray"), 0o600))

	v, err := r.ship.ShipAll(t.Context(), r.f)
	require.NoError(t, err)
	assert.Equal(t, uint64(2), v)
	r.round(t)
	assert.Equal(t, uint64(2), r.app.MemApplied())
	assert.Equal(t, files(t, r.pVault), files(t, r.aVault))
	assert.NotContains(t, files(t, r.aVault), "entities/ent_z.md")
}

// TestAOHVaultNewPrimaryStateNumbersPastAck: a primary whose ship state is
// gone (hub dir set up again) numbers its next copy past what the AOH
// applied, so the AOH does not skip it as old.
func TestAOHVaultNewPrimaryStateNumbersPastAck(t *testing.T) {
	r := newRig(t)
	r.writeNodes(t, node("ent_a", "Alpha"))
	r.round(t)
	r.shipTick(t, r.f)
	require.NoError(t, os.Remove(filepath.Join(r.pHub, ShipStateFile)))
	r.ship = r.newShipper()
	r.writeNodes(t, node("ent_b", "Beta"))
	r.round(t)
	assert.Equal(t, uint64(2), r.app.MemApplied())
	assert.Equal(t, files(t, r.pVault), files(t, r.aVault))
}

func TestAOHMemNamesRoundTrip(t *testing.T) {
	m, ok := parseMemName(partName(7, 3, 2))
	require.True(t, ok)
	assert.Equal(t, memName{v: 7, file: 3, part: 2}, m)
	m, ok = parseMemName(manifestName(7))
	require.True(t, ok)
	assert.Equal(t, memName{v: 7, manifest: true}, m)
	for _, bad := range []string{"mem/", "mem/0/1/1", "mem/x/1/1", "mem/1/1", "mem/manifest/0", "oauth/1"} {
		_, ok := parseMemName(bad)
		assert.False(t, ok, bad)
	}
	for _, p := range []string{"../x", "/etc/x", ".git/config", "a/../b", "a\\b", "", ".obsidian/x", "x.tmp"} {
		assert.False(t, validPath(p), p)
	}
	assert.True(t, validPath("entities/ent_a.md"))
}
