package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/transport"
	mem "watchtower/internal/memory"
)

// counting records the names of the mem/ parts saved through it.
type counting struct {
	transport.Transport
	saved []string
}

func (c *counting) Save(ctx context.Context, items []transport.SaveItem) ([]transport.Outcome, error) {
	for _, it := range items {
		c.saved = append(c.saved, it.Record.WireName())
	}
	return c.Transport.Save(ctx, items)
}

func writeVaultFile(t *testing.T, root, rel string, b []byte) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o700))
	require.NoError(t, os.WriteFile(p, b, 0o600))
}

func (r *rig) shipState(t *testing.T) shipState {
	t.Helper()
	var st shipState
	require.NoError(t, loadJSON(filepath.Join(r.pHub, ShipStateFile), &st))
	return st
}

// TestAOHVaultDeletionOnlyCopyApplies: a vault change that only removes a
// file is a copy of its own; the AOH drops the file.
func TestAOHVaultDeletionOnlyCopyApplies(t *testing.T) {
	r := newRig(t)
	r.writeNodes(t, node("ent_a", "Alpha"), node("ent_b", "Beta"))
	r.round(t)
	require.Contains(t, files(t, r.aVault), "entities/ent_b.md")

	require.NoError(t, os.Remove(filepath.Join(r.pVault, "entities", "ent_b.md")))
	r.round(t)
	assert.Equal(t, uint64(2), r.app.MemApplied())
	assert.NotContains(t, files(t, r.aVault), "entities/ent_b.md")
	assert.Equal(t, files(t, r.pVault), files(t, r.aVault))
}

// TestAOHVaultFileTurnsIntoDirAndBack: a path the primary turns from a
// file into a directory (and back) moves on the AOH: removals go first and
// the file's way is cleared.
func TestAOHVaultFileTurnsIntoDirAndBack(t *testing.T) {
	r := newRig(t)
	r.writeNodes(t, node("ent_a", "Alpha"))
	writeVaultFile(t, r.pVault, "extra/x", []byte("a file"))
	r.round(t)
	require.Equal(t, "a file", files(t, r.aVault)["extra/x"])

	require.NoError(t, os.Remove(filepath.Join(r.pVault, "extra", "x")))
	writeVaultFile(t, r.pVault, "extra/x/y", []byte("below"))
	r.round(t)
	assert.Equal(t, uint64(2), r.app.MemApplied())
	assert.Equal(t, files(t, r.pVault), files(t, r.aVault))

	require.NoError(t, os.RemoveAll(filepath.Join(r.pVault, "extra", "x")))
	writeVaultFile(t, r.pVault, "extra/x", []byte("a file again"))
	r.round(t)
	assert.Equal(t, uint64(3), r.app.MemApplied())
	assert.Equal(t, files(t, r.pVault), files(t, r.aVault))
}

// TestAOHVaultCorruptMarkerDropsStage: a move marker that does not read (a
// power loss mid-write) drops that stage instead of failing every tick;
// the version is staged again from the zone and applies.
func TestAOHVaultCorruptMarkerDropsStage(t *testing.T) {
	r := newRig(t)
	r.writeNodes(t, node("ent_a", "Alpha"))
	r.shipTick(t, r.f)
	require.NoError(t, os.MkdirAll(r.app.stage(1), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(r.app.stage(1), movingMarker), []byte(`{"vers`), 0o600))

	r.app = r.newApplier() // the restart
	require.NoError(t, r.app.Tick(t.Context(), nil))
	_, err := os.Stat(r.app.stage(1))
	assert.True(t, os.IsNotExist(err), "the stage is dropped")
	r.applyTick(t)
	assert.Equal(t, uint64(1), r.app.MemApplied())
	assert.Equal(t, files(t, r.pVault), files(t, r.aVault))
}

// TestAOHVaultReusedNumberAsksPast: a primary whose state was set up again
// before it read the ack reuses the number the AOH applied; the AOH sees a
// manifest of that number with other content, asks past it, and the full
// copy that follows applies.
func TestAOHVaultReusedNumberAsksPast(t *testing.T) {
	r := newRig(t)
	r.writeNodes(t, node("ent_a", "Alpha"))
	r.shipTick(t, r.f)
	r.applyTick(t) // applied, not acknowledged
	require.Equal(t, uint64(1), r.app.MemApplied())

	require.NoError(t, os.Remove(filepath.Join(r.pHub, ShipStateFile)))
	r.ship = r.newShipper()
	r.writeNodes(t, node("ent_b", "Beta"))
	r.shipTick(t, r.f) // copy 1 again, other content
	r.applyTick(t)
	assert.Equal(t, uint64(1), r.app.MemApplied())
	assert.Equal(t, uint64(2), r.reseedMem(t))

	r.round(t)
	r.round(t)
	assert.Equal(t, uint64(3), r.app.MemApplied())
	assert.Equal(t, files(t, r.pVault), files(t, r.aVault))
}

// TestAOHVaultPartProgressResumes: a big file's parts saved before a cut
// are not saved again; a file changed since starts again from part 0.
func TestAOHVaultPartProgressResumes(t *testing.T) {
	r := newRig(t)
	r.writeNodes(t, node("ent_a", "Alpha"))
	n := len(files(t, r.pVault))                                   // the big file sorts last: its index is n
	big := bytes.Repeat([]byte("0123456789abcdef"), 3*partSize/16) // 3 parts
	writeVaultFile(t, r.pVault, "zz/big.bin", big)
	require.Error(t, r.ship.Tick(t.Context(), &failing{Transport: r.f, parts: n + 1}))
	st := r.shipState(t)
	require.NotNil(t, st.Inflight)
	require.Equal(t, 1, st.Inflight.Part)

	c := &counting{Transport: r.f}
	r.shipTick(t, c)
	assert.NotContains(t, c.saved, partName(1, n, 0), "part 0 is not saved again")
	assert.Contains(t, c.saved, partName(1, n, 1))
	r.applyTick(t)
	assert.Equal(t, uint64(1), r.app.MemApplied())
	assert.Equal(t, files(t, r.pVault), files(t, r.aVault))
}

func TestAOHVaultPartProgressRestartsOnChange(t *testing.T) {
	r := newRig(t)
	r.writeNodes(t, node("ent_a", "Alpha"))
	n := len(files(t, r.pVault))
	big := bytes.Repeat([]byte("0123456789abcdef"), 3*partSize/16)
	writeVaultFile(t, r.pVault, "zz/big.bin", big)
	require.Error(t, r.ship.Tick(t.Context(), &failing{Transport: r.f, parts: n + 1}))

	big[0] = 'X'
	writeVaultFile(t, r.pVault, "zz/big.bin", big)
	c := &counting{Transport: r.f}
	r.shipTick(t, c)
	assert.Contains(t, c.saved, partName(1, n, 0), "the changed file starts again")
	r.applyTick(t)
	assert.Equal(t, uint64(1), r.app.MemApplied())
	assert.Equal(t, files(t, r.pVault), files(t, r.aVault))
}

// TestAOHVaultPartsWithoutManifestAsk: parts whose manifest never comes
// (the primary died for good, the relay lost it) are asked for again once
// they waited MissingAfter of relay time.
func TestAOHVaultPartsWithoutManifestAsk(t *testing.T) {
	r := newRig(t)
	r.writeNodes(t, node("ent_a", "Alpha"), node("ent_b", "Beta"))
	require.Error(t, r.ship.Tick(t.Context(), &failing{Transport: r.f, parts: 1}))
	r.applyTick(t)
	assert.Zero(t, r.reseedMem(t), "not yet")
	r.now = r.now.Add(MissingAfter)
	r.applyTick(t)
	assert.Equal(t, uint64(1), r.reseedMem(t))
}

// TestAOHVaultOtherFormatWaits: a manifest of another format is not asked
// for again (a full copy would come in the same format); it waits for the
// AOH's update.
func TestAOHVaultOtherFormatWaits(t *testing.T) {
	r := newRig(t)
	plain, err := json.Marshal(Manifest{Format: Format + 1, Version: 1, Full: true})
	require.NoError(t, err)
	require.NoError(t, put(t.Context(), r.f, r.zone, r.keys, manifestName(1), plain))
	r.applyTick(t)
	r.now = r.now.Add(2 * MissingAfter)
	r.applyTick(t)
	assert.Zero(t, r.app.MemApplied())
	assert.Zero(t, r.reseedMem(t))
}

// reseedFields reads reseed/<aoh>'s JSON fields.
func (r *rig) reseedFields(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	b, err := r.f.Changes(t.Context(), r.zone, 0)
	require.NoError(t, err)
	for _, c := range b.Changed {
		if c.Name == peer.ReseedPrefix+aohID {
			plain, err := peer.Open(r.keys, c.Name, c.Envelope)
			require.NoError(t, err)
			out := map[string]json.RawMessage{}
			require.NoError(t, json.Unmarshal(plain, &out))
			return out
		}
	}
	return nil
}

// TestAOHVaultReaskKeepsReseedFields: the re-ask writes only "mem" in
// reseed/<aoh>; the fields Task 17 writes there stay; clearing it keeps
// them too.
func TestAOHVaultReaskKeepsReseedFields(t *testing.T) {
	r := newRig(t)
	require.NoError(t, put(t.Context(), r.f, r.zone, r.keys, peer.ReseedPrefix+aohID, []byte(`{"seed":"s1"}`)))
	r.writeNodes(t, node("ent_a", "Alpha"))
	r.shipTick(t, r.f)
	require.NoError(t, put(t.Context(), r.f, r.zone, r.keys, partName(1, 0, 0), []byte("tampered")))
	r.applyTick(t)
	f := r.reseedFields(t)
	assert.JSONEq(t, `"s1"`, string(f["seed"]))
	assert.JSONEq(t, `1`, string(f["mem"]))

	r.round(t)
	r.applyTick(t)
	f = r.reseedFields(t)
	assert.JSONEq(t, `"s1"`, string(f["seed"]))
	assert.NotContains(t, f, "mem", "cleared once a copy applied")
}

// TestAOHVaultReaskLeavesUnreadableReseed: a reseed/<aoh> that does not
// open is never overwritten (it may be a newer writer's).
func TestAOHVaultReaskLeavesUnreadableReseed(t *testing.T) {
	r := newRig(t)
	other := ring{peer.NewWorkspaceKey()}
	require.NoError(t, put(t.Context(), r.f, r.zone, other, peer.ReseedPrefix+aohID, []byte(`{"seed":"s1"}`)))
	before, err := r.f.Changes(t.Context(), r.zone, 0)
	require.NoError(t, err)
	r.writeNodes(t, node("ent_a", "Alpha"))
	r.shipTick(t, r.f)
	require.NoError(t, put(t.Context(), r.f, r.zone, r.keys, partName(1, 0, 0), []byte("tampered")))
	r.applyTick(t)
	after, err := r.f.Changes(t.Context(), r.zone, 0)
	require.NoError(t, err)
	seq := func(b transport.Batch) uint64 {
		for _, c := range b.Changed {
			if c.Name == peer.ReseedPrefix+aohID {
				return c.RecordSeq
			}
		}
		return 0
	}
	assert.Equal(t, seq(before), seq(after))
	assert.Zero(t, r.app.st.Asked, "not asked: a later tick tries again")
}

// TestAOHVaultShipAllBusyAndNoRelay: ShipAll under a memory run's lock
// says so (the full copy stays wanted, the tick that follows plans it);
// with no relay it is an error, not a version 0.
func TestAOHVaultShipAllBusyAndNoRelay(t *testing.T) {
	r := newRig(t)
	r.writeNodes(t, node("ent_a", "Alpha"))
	_, err := r.ship.ShipAll(t.Context(), nil)
	require.Error(t, err)

	v, err := mem.OpenVault(r.pVault)
	require.NoError(t, err)
	unlock, err := v.Lock()
	require.NoError(t, err)
	_, err = r.ship.ShipAll(t.Context(), r.f)
	require.ErrorIs(t, err, ErrVaultBusy)
	require.NoError(t, r.ship.Tick(t.Context(), r.f), "a tick does not fail on a memory run")
	unlock()

	r.shipTick(t, r.f)
	st := r.shipState(t)
	require.NotNil(t, st.Inflight)
	assert.True(t, st.Inflight.Manifest.Full)
}

// TestAOHVaultFullCarriedAcrossRestart: a full copy cut short by a crash
// is planned again as a full one.
func TestAOHVaultFullCarriedAcrossRestart(t *testing.T) {
	r := newRig(t)
	r.writeNodes(t, node("ent_a", "Alpha"))
	r.round(t)
	_, err := r.ship.ShipAll(t.Context(), &failing{Transport: r.f})
	require.Error(t, err)

	r.ship = r.newShipper()
	r.shipTick(t, r.f)
	st := r.shipState(t)
	require.NotNil(t, st.Inflight)
	assert.True(t, st.Inflight.Manifest.Full)
	assert.Equal(t, uint64(3), st.Inflight.Manifest.Version)
}

// TestAOHVaultAckBeforeDoneAdopted: a crash after the manifest's save but
// before Done was recorded: the ack for that version makes it the
// baseline; it is not shipped again.
func TestAOHVaultAckBeforeDoneAdopted(t *testing.T) {
	r := newRig(t)
	r.writeNodes(t, node("ent_a", "Alpha"))
	r.shipTick(t, r.f)
	st := r.shipState(t)
	st.Inflight.Done = false
	require.NoError(t, saveJSON(filepath.Join(r.pHub, ShipStateFile), st))
	r.applyTick(t)
	r.ack(t)

	r.ship = r.newShipper()
	r.shipTick(t, r.f)
	st = r.shipState(t)
	assert.Nil(t, st.Inflight)
	assert.Equal(t, uint64(1), st.Acked)
	assert.Equal(t, uint64(1), st.Next)
	assert.Empty(t, r.memRecords(t))
}

// TestAOHVaultSkipsNamesTheAOHRefuses: a vault file whose name the AOH
// would refuse (a backslash) is not copied, and does not block the rest.
func TestAOHVaultSkipsNamesTheAOHRefuses(t *testing.T) {
	r := newRig(t)
	r.writeNodes(t, node("ent_a", "Alpha"))
	writeVaultFile(t, r.pVault, `extra/a\b.md`, []byte("x"))
	r.round(t)
	assert.Equal(t, uint64(1), r.app.MemApplied())
	got := files(t, r.aVault)
	assert.Contains(t, got, "entities/ent_a.md")
	for p := range got {
		assert.False(t, strings.Contains(p, `\`), p)
	}
}

// TestAOHVaultNeverWritesThroughSymlink: a directory of the AOH's vault
// swapped for a symlink is not followed: the file outside is neither
// removed nor overwritten; the copy lands in a real directory.
func TestAOHVaultNeverWritesThroughSymlink(t *testing.T) {
	r := newRig(t)
	r.writeNodes(t, node("ent_a", "Alpha"))
	writeVaultFile(t, r.pVault, "extra/x.md", []byte("one"))
	r.round(t)

	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, "x.md"), []byte("outside"), 0o600))
	require.NoError(t, os.RemoveAll(filepath.Join(r.aVault, "extra")))
	require.NoError(t, os.Symlink(outside, filepath.Join(r.aVault, "extra")))

	writeVaultFile(t, r.pVault, "extra/x.md", []byte("two"))
	r.round(t)
	assert.Equal(t, uint64(2), r.app.MemApplied())
	b, err := os.ReadFile(filepath.Join(outside, "x.md"))
	require.NoError(t, err)
	assert.Equal(t, "outside", string(b))
	info, err := os.Lstat(filepath.Join(r.aVault, "extra"))
	require.NoError(t, err)
	assert.True(t, info.IsDir())
	assert.Equal(t, "two", files(t, r.aVault)["extra/x.md"])
}

// TestAOHVaultRenamedNodeKeepsAlias: a node renamed with its alias (a new
// file, the old one removed, in one copy) is indexed on the AOH in that
// copy: the first reindex pass quarantines it while the old row holds the
// alias, a second pass indexes it.
func TestAOHVaultRenamedNodeKeepsAlias(t *testing.T) {
	r := newRig(t)
	a := node("ent_a", "Alpha")
	a.Aliases = []string{"alfa"}
	r.writeNodes(t, a)
	r.round(t)
	require.Len(t, indexRows(t, r.aDB), 1)

	b := node("ent_b", "Alpha")
	b.Aliases = []string{"alfa"}
	require.NoError(t, os.Remove(filepath.Join(r.pVault, "entities", "ent_a.md")))
	r.writeNodes(t, b)
	r.round(t)
	assert.Equal(t, uint64(2), r.app.MemApplied())
	rows := indexRows(t, r.aDB)
	require.Len(t, rows, 1)
	assert.True(t, strings.HasPrefix(rows[0], "ent_b "), rows[0])
}

// TestAOHVaultLastNodeOfSubdirRemoved: a copy that removes the last file
// of a vault subdirectory keeps the subdirectory (the reindex reads every
// one); the copy applies.
func TestAOHVaultLastNodeOfSubdirRemoved(t *testing.T) {
	r := newRig(t)
	r.writeNodes(t, node("ent_a", "Alpha"))
	r.round(t)
	require.NoError(t, os.Remove(filepath.Join(r.pVault, "entities", "ent_a.md")))
	r.round(t)
	assert.Equal(t, uint64(2), r.app.MemApplied())
	assert.Empty(t, indexRows(t, r.aDB))
	info, err := os.Stat(filepath.Join(r.aVault, "entities"))
	require.NoError(t, err)
	assert.True(t, info.IsDir())
}

// TestAOHVaultFileToDirCrashReplays: the AOH dies after a file turned
// into a directory got its first child; the restart's replay of the
// removal finds the directory and finishes the copy.
func TestAOHVaultFileToDirCrashReplays(t *testing.T) {
	r := newRig(t)
	r.writeNodes(t, node("ent_a", "Alpha"))
	writeVaultFile(t, r.pVault, "extra/x", []byte("a file"))
	r.round(t)

	require.NoError(t, os.Remove(filepath.Join(r.pVault, "extra", "x")))
	writeVaultFile(t, r.pVault, "extra/x/y", []byte("below"))
	writeVaultFile(t, r.pVault, "extra/x/z", []byte("below too"))
	r.shipTick(t, r.f)
	afterMove = func(string) error { return errors.New("host died") }
	t.Cleanup(func() { afterMove = nil })
	require.Error(t, r.app.Tick(t.Context(), r.f))
	afterMove = nil

	r.app = r.newApplier() // restart
	require.NoError(t, r.app.Tick(t.Context(), nil))
	assert.Equal(t, uint64(2), r.app.MemApplied())
	assert.Equal(t, files(t, r.pVault), files(t, r.aVault))
}

func aliasOwner(t *testing.T, r *rig, alias string) string {
	t.Helper()
	var id string
	require.NoError(t, r.aDB.QueryRow(`SELECT node_id FROM memory_aliases WHERE alias = ?`, alias).Scan(&id))
	return id
}

// TestAOHVaultAliasMovesBetweenNodes: an alias handed from one existing
// node to another, with no node deleted, is indexed under its new owner in
// the same copy, whichever of the two the reindex reads first.
func TestAOHVaultAliasMovesBetweenNodes(t *testing.T) {
	r := newRig(t)
	a, b := node("ent_a", "Alpha"), node("ent_b", "Beta")
	b.Aliases = []string{"shared"}
	r.writeNodes(t, a, b)
	r.round(t)
	require.Equal(t, "ent_b", aliasOwner(t, r, "shared"))

	a.Aliases, b.Aliases = []string{"shared"}, nil
	b.Body += "\nNo alias now.\n"
	r.writeNodes(t, a, b)
	r.round(t)
	assert.Equal(t, uint64(2), r.app.MemApplied())
	assert.Equal(t, "ent_a", aliasOwner(t, r, "shared"))
}

// pageCut answers one page of the zone, then fails: a relay that drops
// mid-read.
type pageCut struct {
	transport.Transport
	calls int
}

func (p *pageCut) Changes(ctx context.Context, zone string, since uint64) (transport.Batch, error) {
	p.calls++
	if p.calls > 1 {
		return transport.Batch{}, errors.New("relay dropped")
	}
	b, err := p.Transport.Changes(ctx, zone, since)
	b.More = true
	return b, err
}

// TestAOHVaultStagesEachPage: the parts of a page are staged on disk
// before the next page is read (a big copy is never held in memory whole),
// so a read cut short keeps them.
func TestAOHVaultStagesEachPage(t *testing.T) {
	r := newRig(t)
	r.writeNodes(t, node("ent_a", "Alpha"), node("ent_b", "Beta"))
	r.shipTick(t, r.f)
	require.Error(t, r.app.Tick(t.Context(), &pageCut{Transport: r.f}))
	parts, err := os.ReadDir(filepath.Join(r.aHub, StageDir, "1", "parts"))
	require.NoError(t, err)
	assert.NotEmpty(t, parts)
	for n, s := range r.app.z.seen {
		if m, ok := parseMemName(n); ok && !m.manifest {
			assert.Nil(t, s.Envelope, "%s is staged, not held", n)
		}
	}
}

// TestAOHVaultPausedCopyCarriesOn: a primary paused mid-copy past
// MissingAfter (the Mac slept, a memory run held the vault) is asked for
// the version it is still writing; it carries on with that version rather
// than starting a full copy over.
func TestAOHVaultPausedCopyCarriesOn(t *testing.T) {
	r := newRig(t)
	r.writeNodes(t, node("ent_a", "Alpha"))
	r.round(t)
	r.writeNodes(t, node("ent_b", "Beta"), node("ent_c", "Gamma"))
	require.Error(t, r.ship.Tick(t.Context(), &failing{Transport: r.f, parts: 1}))
	r.now = r.now.Add(MissingAfter)
	r.applyTick(t)
	require.Equal(t, uint64(2), r.reseedMem(t))

	r.shipTick(t, r.f)
	st := r.shipState(t)
	require.NotNil(t, st.Inflight)
	assert.Equal(t, uint64(2), st.Inflight.Manifest.Version, "the same version")
	assert.False(t, st.Inflight.Manifest.Full, "not a full copy")
	r.applyTick(t)
	r.ack(t)
	assert.Equal(t, uint64(2), r.app.MemApplied())
	assert.Equal(t, files(t, r.pVault), files(t, r.aVault))
	r.shipTick(t, r.f)
	assert.Zero(t, r.reseedMem(t), "the ask is cleared")
}

// TestAOHVaultCarriedOnCopyFailsAsksPast: a version asked for its missing
// manifest, which the primary then finished, that still fails its check
// (a staged part damaged) asks past it; the primary answers with a full
// copy and the AOH ends with the whole vault.
func TestAOHVaultCarriedOnCopyFailsAsksPast(t *testing.T) {
	r := newRig(t)
	r.writeNodes(t, node("ent_a", "Alpha"))
	r.round(t)
	r.writeNodes(t, node("ent_b", "Beta"), node("ent_c", "Gamma"))
	require.Error(t, r.ship.Tick(t.Context(), &failing{Transport: r.f, parts: 1}))
	r.now = r.now.Add(MissingAfter)
	r.applyTick(t)
	require.Equal(t, uint64(2), r.reseedMem(t))
	parts, err := filepath.Glob(filepath.Join(r.aHub, StageDir, "2", "parts", "*"))
	require.NoError(t, err)
	require.NotEmpty(t, parts)
	require.NoError(t, os.WriteFile(parts[0], []byte("damaged"), 0o600))

	r.shipTick(t, r.f) // carries on: the manifest of 2
	r.applyTick(t)     // 2 fails its check
	assert.Equal(t, uint64(3), r.reseedMem(t), "asks past 2")
	for range 3 {
		r.round(t)
	}
	assert.Greater(t, r.app.MemApplied(), uint64(3))
	assert.Equal(t, files(t, r.pVault), files(t, r.aVault))
}
