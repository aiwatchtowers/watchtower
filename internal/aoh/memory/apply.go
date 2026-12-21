package memory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/db"
	"watchtower/internal/fsutil"
	"watchtower/internal/hub/transport"
	mem "watchtower/internal/memory"
)

const (
	// ApplyStateFile is the Applier's state under the hub dir.
	ApplyStateFile = "memapply.json"
	// StageDir holds the versions being staged, one directory each.
	StageDir = "memstage"
	// movingMarker in a version's stage directory says its move into the
	// vault started: a restart finishes it (it carries the manifest).
	movingMarker = "moving"
)

// Applier is the always-on host's side: a host runner Ticker. Each tick it
// finishes a move a restart cut short, stages the mem/ parts it has not
// staged yet, and moves the oldest complete version that applies (Full, or
// based on the version applied here) into the vault: assembled and hashed
// in the stage first, then renamed in, committed (op aoh-copy) and
// reindexed. A version whose base does not match, whose hash does not
// match, that misses a part past MissingAfter of relay time, or whose
// parts wait that long without a manifest is asked for again in
// reseed/<self> (mem); the primary answers with a full copy. A manifest
// numbered at or below the copy applied here that is not that copy (a
// primary whose state was set up again) asks past it. A manifest of
// another format waits (the always-on host needs the primary's version).
//
// Failure: parts are staged as files, so a restart reads the zone again
// and stages what is missing. The move writes the marker first; a restart
// finds it and moves the rest (files already moved are gone from the
// stage), so a version moves once; a marker that does not read (a power
// loss) drops that stage and the version is asked for again. Applied is
// saved after the reindex and only then acknowledged (MemApplied); a crash
// or a cancelled reindex before it repeats the commit (nothing left to
// commit) and the reindex. The vault lock taken by someone else (a memory
// CLI command) leaves the move to a later tick.
type Applier struct {
	Zone   string
	Self   string // this host's id (reseed/<self>)
	Keys   Keys
	HubDir string
	Vault  string // the workspace's memory vault (<workspace>/memory)
	DB     *db.DB // the index Reconcile writes
	Logf   func(format string, args ...any)

	mu      sync.Mutex
	z       *zoneReader
	st      *applyState
	staged  map[string]uint64 // part name → the record seq staged by this process
	acked   atomic.Uint64     // Applied as saved (MemApplied)
	loaded  atomic.Bool
	formatW uint64 // the last version logged as another format
}

// afterMove is a test seam: called after each file moved into the vault;
// an error stops the move there (a crash mid-move).
var afterMove func(path string) error

type applyState struct {
	Applied uint64 `json:"applied"`
	// AppliedSHA is the SHA-256 of the applied version's manifest: a
	// manifest of that number with other content is a primary's reuse.
	AppliedSHA string `json:"applied_sha,omitempty"`
	Asked      uint64 `json:"asked,omitempty"` // the last version asked for again
	// AskedParts: Asked was asked for its missing manifest, which the
	// primary still writing it answers by finishing that version.
	AskedParts bool `json:"asked_parts,omitempty"`
}

func (a *Applier) logf(format string, args ...any) {
	if a.Logf != nil {
		a.Logf(format, args...)
	}
}

func (a *Applier) stage(v uint64) string {
	return filepath.Join(a.HubDir, StageDir, strconv.FormatUint(v, 10))
}

func (a *Applier) state() (*applyState, error) {
	if a.st != nil {
		return a.st, nil
	}
	var st applyState
	if err := loadJSON(filepath.Join(a.HubDir, ApplyStateFile), &st); err != nil {
		return nil, fmt.Errorf("aoh memory: reading %s: %w", ApplyStateFile, err)
	}
	a.st = &st
	a.acked.Store(st.Applied)
	a.loaded.Store(true)
	return a.st, nil
}

func (a *Applier) save() error {
	if err := saveJSON(filepath.Join(a.HubDir, ApplyStateFile), a.st); err != nil {
		return fmt.Errorf("aoh memory: writing %s: %w", ApplyStateFile, err)
	}
	return nil
}

// MemApplied implements host.MemAck: the last vault copy version moved
// into the vault here (0: none, or the state is unreadable). Task 17's
// seed gate waits for it to reach the version ShipAll returned.
// It does not wait for a tick in progress (a reindex may take long).
func (a *Applier) MemApplied() uint64 {
	if a.loaded.Load() {
		return a.acked.Load()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	st, err := a.state()
	if err != nil {
		return 0
	}
	return st.Applied
}

// Tick implements host.Ticker.
func (a *Applier) Tick(ctx context.Context, t transport.Transport) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	st, err := a.state()
	if err != nil {
		return err
	}
	if err := a.resume(ctx); err != nil {
		return err
	}
	if t == nil {
		return nil
	}
	if a.z == nil {
		reseed := peer.ReseedPrefix + a.Self
		a.z = &zoneReader{zone: a.Zone, keep: func(n string) bool {
			return n == reseed || strings.HasPrefix(n, peer.MemPrefix)
		}, page: func() error {
			// Each page's parts go to disk before the next page is read,
			// so a big copy is never held in memory whole.
			_, _, err := a.stageParts()
			return err
		}}
	}
	if a.staged == nil {
		a.staged = map[string]uint64{}
	}
	if err := a.z.read(ctx, t); err != nil {
		return fmt.Errorf("aoh memory: %w", err)
	}
	manifests, partsAt, err := a.stageParts()
	if err != nil {
		return err
	}
	if err := a.checkStale(ctx, t, manifests); err != nil {
		return err
	}
	vs := make([]uint64, 0, len(manifests))
	for v := range manifests {
		if v > st.Applied {
			vs = append(vs, v)
		}
	}
	sort.Slice(vs, func(i, j int) bool { return vs[i] < vs[j] })
	for _, v := range vs {
		m := manifests[v]
		ok, why, err := a.ready(m.Manifest, m.savedAt)
		if err != nil {
			return err
		}
		if why != "" {
			if err := a.reask(ctx, t, v, why, false); err != nil {
				return err
			}
			continue
		}
		if !ok {
			continue // parts on the way
		}
		if err := os.MkdirAll(a.stage(v), 0o700); err != nil {
			return fmt.Errorf("aoh memory: marking copy %d: %w", v, err)
		}
		if err := fsutil.WriteFileAtomic(filepath.Join(a.stage(v), movingMarker), m.raw, 0o600); err != nil {
			return fmt.Errorf("aoh memory: marking copy %d: %w", v, err)
		}
		if err := a.move(ctx, v, m.Manifest, m.raw); err != nil {
			return err
		}
		break
	}
	// Parts with no manifest for MissingAfter: the primary's manifest
	// never came (or the relay dropped it); ask for the copy again.
	for v, at := range partsAt {
		if _, ok := manifests[v]; ok || v <= st.Applied {
			continue
		}
		if !at.IsZero() && !a.z.now.IsZero() && a.z.now.Sub(at) >= MissingAfter {
			if err := a.reask(ctx, t, v, "parts with no manifest", true); err != nil {
				return err
			}
		}
	}
	if err := a.gc(); err != nil {
		return err
	}
	return a.clearAsk(ctx, t)
}

// checkStale asks past the copy applied here when the zone holds a
// manifest numbered at or below it that is not that copy: the primary's
// state was set up again and reused a number (it then plans a full copy
// numbered past the ask).
func (a *Applier) checkStale(ctx context.Context, t transport.Transport, manifests map[uint64]seenManifest) error {
	for v, m := range manifests {
		if v > a.st.Applied {
			continue
		}
		if v == a.st.Applied && (a.st.AppliedSHA == "" || m.sha == a.st.AppliedSHA) {
			continue // the copy applied here, not swept yet
		}
		return a.reask(ctx, t, a.st.Applied+1, fmt.Sprintf("copy %d is numbered at or below the copy %d applied here", v, a.st.Applied), false)
	}
	return nil
}

type seenManifest struct {
	Manifest
	raw     []byte
	sha     string
	savedAt time.Time
}

// stageParts writes every part not staged yet to its version's stage
// directory and returns the manifests held, by version, and each version's
// newest part save (relay time). A record that does not open (another
// link's key) is never used. A staged part's envelope is not kept in
// memory; a part saved again (a new record seq) is staged again.
func (a *Applier) stageParts() (map[uint64]seenManifest, map[uint64]time.Time, error) {
	out := map[uint64]seenManifest{}
	partsAt := map[uint64]time.Time{}
	for n, r := range a.z.seen {
		mn, ok := parseMemName(n)
		if !ok {
			continue
		}
		if mn.manifest {
			plain, err := peer.Open(a.Keys, n, r.Envelope)
			if err != nil {
				continue
			}
			var m Manifest
			if json.Unmarshal(plain, &m) != nil || m.Version != mn.v {
				continue
			}
			sum := sha256.Sum256(plain)
			out[mn.v] = seenManifest{Manifest: m, raw: plain, sha: hex.EncodeToString(sum[:]), savedAt: r.SavedAt}
			continue
		}
		if mn.v <= a.st.Applied {
			continue
		}
		if r.SavedAt.After(partsAt[mn.v]) {
			partsAt[mn.v] = r.SavedAt
		}
		if seq, ok := a.staged[n]; ok && seq == r.RecordSeq {
			continue
		}
		plain, err := peer.Open(a.Keys, n, r.Envelope)
		if err != nil {
			continue
		}
		dir := filepath.Join(a.stage(mn.v), "parts")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, nil, fmt.Errorf("aoh memory: staging copy %d: %w", mn.v, err)
		}
		p := filepath.Join(dir, fmt.Sprintf("%d.%d", mn.file, mn.part))
		if err := writeFileSync(p, plain); err != nil {
			return nil, nil, fmt.Errorf("aoh memory: staging copy %d: %w", mn.v, err)
		}
		a.staged[n] = r.RecordSeq
		r.Envelope = nil
		a.z.seen[n] = r
	}
	return out, partsAt, nil
}

// ready: whether version m can move now (every file assembled into the
// stage and hashed), or why it is asked for again ("" while it waits).
func (a *Applier) ready(m Manifest, savedAt time.Time) (bool, string, error) {
	if m.Format != Format {
		if a.formatW != m.Version {
			a.formatW = m.Version
			a.logf("aoh memory: vault copy %d has format %d, this host reads %d; it waits for this host's update", m.Version, m.Format, Format)
		}
		return false, "", nil // asking again brings the same format
	}
	if !m.Full && m.Base != a.st.Applied {
		return false, fmt.Sprintf("based on copy %d, %d applied here", m.Base, a.st.Applied), nil
	}
	for _, f := range m.Files {
		if !validPath(f.Path) || f.Parts != partsOf(f.Size) {
			return false, fmt.Sprintf("bad entry %q", f.Path), nil
		}
	}
	for _, p := range m.Removed {
		if !validPath(p) {
			return false, fmt.Sprintf("bad removed path %q", p), nil
		}
	}
	dir := a.stage(m.Version)
	for _, f := range m.Files {
		for p := 0; p < f.Parts; p++ {
			if _, err := os.Stat(filepath.Join(dir, "parts", fmt.Sprintf("%d.%d", f.I, p))); err != nil {
				if !errors.Is(err, fs.ErrNotExist) {
					return false, "", fmt.Errorf("aoh memory: reading the stage of copy %d: %w", m.Version, err)
				}
				// The age is the relay's: unknown counts as past.
				if savedAt.IsZero() || a.z.now.IsZero() || a.z.now.Sub(savedAt) >= MissingAfter {
					return false, fmt.Sprintf("%s still misses part %d", f.Path, p), nil
				}
				return false, "", nil
			}
		}
	}
	for _, f := range m.Files {
		sum, err := a.assemble(dir, f)
		if err != nil {
			return false, "", err
		}
		if sum != f.SHA {
			if err := os.RemoveAll(dir); err != nil {
				return false, "", fmt.Errorf("aoh memory: dropping the stage of copy %d: %w", m.Version, err)
			}
			a.unstage(m.Version)
			return false, fmt.Sprintf("%s does not match its hash", f.Path), nil
		}
	}
	return true, "", nil
}

// assemble joins f's parts into the stage's files tree and returns the
// result's SHA-256.
func (a *Applier) assemble(dir string, f File) (string, error) {
	dst := filepath.Join(dir, "files", filepath.FromSlash(f.Path))
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return "", fmt.Errorf("aoh memory: assembling %s: %w", f.Path, err)
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return "", fmt.Errorf("aoh memory: assembling %s: %w", f.Path, err)
	}
	h := sha256.New()
	w := io.MultiWriter(out, h)
	for p := 0; p < f.Parts; p++ {
		b, err := os.ReadFile(filepath.Join(dir, "parts", fmt.Sprintf("%d.%d", f.I, p)))
		if err == nil {
			_, err = w.Write(b)
		}
		if err != nil {
			_ = out.Close()
			return "", fmt.Errorf("aoh memory: assembling %s: %w", f.Path, err)
		}
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return "", fmt.Errorf("aoh memory: assembling %s: %w", f.Path, err)
	}
	if err := out.Close(); err != nil {
		return "", fmt.Errorf("aoh memory: assembling %s: %w", f.Path, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// resume finishes a move a restart cut short.
func (a *Applier) resume(ctx context.Context) error {
	ents, err := os.ReadDir(filepath.Join(a.HubDir, StageDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("aoh memory: reading the stage: %w", err)
	}
	for _, e := range ents {
		v, err := strconv.ParseUint(e.Name(), 10, 64)
		if err != nil || v <= a.st.Applied {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(a.stage(v), movingMarker))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("aoh memory: reading the marker of copy %d: %w", v, err)
		}
		var m Manifest
		if err := json.Unmarshal(raw, &m); err != nil || m.Version != v {
			// Not the marker WriteFileAtomic leaves: drop the stage; the
			// copy is staged or asked for again.
			a.logf("aoh memory: the move marker of copy %d does not read; its stage is dropped", v)
			if err := os.RemoveAll(a.stage(v)); err != nil {
				return fmt.Errorf("aoh memory: dropping the stage of copy %d: %w", v, err)
			}
			a.unstage(v)
			continue
		}
		return a.move(ctx, v, m, raw)
	}
	return nil
}

// move drops version v's removed paths (a full copy: every file it does
// not carry), renames its staged files into the vault, commits, reindexes
// and records v as applied. Idempotent from the marker on. Removals come
// first, and a file's way is cleared, so a path the primary turned from a
// file into a directory (or back) moves. A path below a symlink in the
// vault is never written or removed through it.
func (a *Applier) move(ctx context.Context, v uint64, m Manifest, raw []byte) error {
	vault, err := mem.OpenVault(a.Vault)
	if err != nil {
		return fmt.Errorf("aoh memory: opening the vault: %w", err)
	}
	unlock, err := vault.Lock()
	if errors.Is(err, mem.ErrLocked) {
		return nil // a later tick finishes it from the marker
	}
	if err != nil {
		return fmt.Errorf("aoh memory: locking the vault: %w", err)
	}
	defer unlock()
	dir := a.stage(v)
	keep := map[string]bool{}
	for _, f := range m.Files {
		keep[f.Path] = true
	}
	drop := append([]string(nil), m.Removed...)
	if m.Full {
		err := walkVault(a.Vault, func(rel string, _ fs.FileInfo) error {
			if !keep[rel] {
				drop = append(drop, rel)
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("aoh memory: reading the vault: %w", err)
		}
	}
	for _, p := range drop {
		if keep[p] {
			continue
		}
		if err := noLinkBelow(a.Vault, p); err != nil {
			continue // not below the vault (or already gone)
		}
		at := filepath.Join(a.Vault, filepath.FromSlash(p))
		if info, err := os.Lstat(at); err == nil && info.IsDir() {
			// A dropped path names a file: a directory there is this copy's
			// own, moved in before a restart (a file turned directory).
			continue
		}
		if err := os.Remove(at); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("aoh memory: removing %s: %w", p, err)
		}
		pruneDirs(a.Vault, p)
	}
	for _, f := range m.Files {
		src := filepath.Join(dir, "files", filepath.FromSlash(f.Path))
		dst := filepath.Join(a.Vault, filepath.FromSlash(f.Path))
		if _, err := os.Stat(src); errors.Is(err, fs.ErrNotExist) {
			continue // moved before a restart
		}
		if err := clearWay(a.Vault, f.Path); err != nil {
			return fmt.Errorf("aoh memory: moving %s: %w", f.Path, err)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return fmt.Errorf("aoh memory: moving %s: %w", f.Path, err)
		}
		if err := os.Rename(src, dst); err != nil {
			return fmt.Errorf("aoh memory: moving %s: %w", f.Path, err)
		}
		if afterMove != nil {
			if err := afterMove(f.Path); err != nil {
				return err
			}
		}
	}
	// The commit is the always-on host's history of the copies, nothing
	// reads it back: a commit that fails (go-git cannot stage a path the
	// primary turned from a file into a directory) is logged, and the
	// copy still applies; the next copy's commit takes the changes.
	if _, err := vault.CommitAll(mem.CommitMsg{Op: "aoh-copy", Summary: fmt.Sprintf("vault copy %d from the primary", v), Cause: "aoh-copy"}); err != nil {
		a.logf("aoh memory: committing vault copy %d: %v", v, err)
	}
	if a.DB != nil {
		// Under the tick's budget: a cancelled pass deletes no row, and
		// the next tick runs it again from the marker.
		stats, err := mem.ReconcileContext(ctx, vault, a.DB, a.Logf)
		if err == nil && stats.Quarantined > 0 {
			// A pass refuses a node whose alias another row still holds:
			// the row of a file gone (deleted after the files are read)
			// or of a node read later that gives the alias up. The second
			// pass indexes it; a file still refused stays quarantined, as
			// on the primary.
			_, err = mem.ReconcileContext(ctx, vault, a.DB, a.Logf)
		}
		if err != nil {
			return fmt.Errorf("aoh memory: reindexing copy %d: %w", v, err)
		}
	}
	sum := sha256.Sum256(raw)
	prev, prevSHA := a.st.Applied, a.st.AppliedSHA
	a.st.Applied, a.st.AppliedSHA = v, hex.EncodeToString(sum[:])
	if err := a.save(); err != nil {
		a.st.Applied, a.st.AppliedSHA = prev, prevSHA
		return err
	}
	a.acked.Store(v)
	a.logf("aoh memory: vault copy %d applied (%d files, %d removed)", v, len(m.Files), len(drop))
	return a.gc()
}

// gc removes the stage of every version applied, and of every version
// whose records are gone from the zone (dropped by the primary) and whose
// move has not started.
func (a *Applier) gc() error {
	root := filepath.Join(a.HubDir, StageDir)
	ents, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("aoh memory: reading the stage: %w", err)
	}
	live := map[uint64]bool{}
	if a.z != nil {
		for n := range a.z.seen {
			if mn, ok := parseMemName(n); ok {
				live[mn.v] = true
			}
		}
	}
	for _, e := range ents {
		v, err := strconv.ParseUint(e.Name(), 10, 64)
		if err != nil {
			continue
		}
		if v > a.st.Applied {
			if a.z == nil || live[v] {
				continue
			}
			if _, err := os.Stat(filepath.Join(a.stage(v), movingMarker)); err == nil {
				continue
			}
		}
		if err := os.RemoveAll(filepath.Join(root, e.Name())); err != nil {
			return fmt.Errorf("aoh memory: dropping the stage of copy %d: %w", v, err)
		}
		a.unstage(v)
	}
	return nil
}

// unstage forgets version v's staged parts (its stage was dropped).
func (a *Applier) unstage(v uint64) {
	for n := range a.staged {
		if mn, ok := parseMemName(n); ok && mn.v == v {
			delete(a.staged, n)
		}
	}
}

// reask writes reseed/<self> with mem = v, the record's other fields kept.
func (a *Applier) reask(ctx context.Context, t transport.Transport, v uint64, why string, parts bool) error {
	if a.st.Asked == v && a.st.AskedParts && !parts {
		// v was asked for its missing manifest and the primary finished
		// it (Shipper: carry on), yet it fails: the same ask would be
		// taken as answered, so this one asks past v, which the primary
		// answers with a full copy numbered past it.
		v++
		why += "; asking past the copy finished on the last ask"
	}
	if a.st.Asked >= v {
		return nil // asked already; versions only grow
	}
	a.logf("aoh memory: asking for vault copy %d again: %s", v, why)
	saved, err := a.putReseed(ctx, t, v)
	if err != nil || !saved {
		return err
	}
	a.st.Asked, a.st.AskedParts = v, parts
	return a.save()
}

// clearAsk drops the mem field from reseed/<self> once a copy at or past
// it applied.
func (a *Applier) clearAsk(ctx context.Context, t transport.Transport) error {
	name := peer.ReseedPrefix + a.Self
	r, ok := a.z.seen[name]
	if !ok {
		return nil
	}
	plain, err := peer.Open(a.Keys, name, r.Envelope)
	if err != nil {
		a.logf("aoh memory: %s does not open (%v); left as is", name, err)
		return nil
	}
	if m := reseedMem(plain); m == 0 || m > a.st.Applied {
		return nil
	}
	_, err = a.putReseed(ctx, t, 0)
	return err
}

// putReseed sets (v = 0: drops) the mem field of reseed/<self>, keeping
// the record's other fields (Task 17's) as read. The save is conditional
// on the record read, so a write by Task 17 in between is never lost: the
// save is refused (false) and the next tick reads the zone again. A
// record that does not open or parse is not overwritten.
func (a *Applier) putReseed(ctx context.Context, t transport.Transport, v uint64) (bool, error) {
	name := peer.ReseedPrefix + a.Self
	fields := map[string]json.RawMessage{}
	expect := transport.Expect{Mode: transport.ExpectAbsent}
	if r, ok := a.z.seen[name]; ok {
		plain, err := peer.Open(a.Keys, name, r.Envelope)
		if err == nil {
			err = json.Unmarshal(plain, &fields)
		}
		if err != nil {
			a.logf("aoh memory: %s does not read (%v); not rewritten", name, err)
			return false, nil
		}
		expect = transport.Expect{Mode: transport.ExpectSeq, Seq: r.RecordSeq}
	}
	if fields == nil {
		fields = map[string]json.RawMessage{}
	}
	if v == 0 {
		delete(fields, "mem")
	} else {
		fields["mem"] = json.RawMessage(strconv.FormatUint(v, 10))
	}
	plain, err := json.Marshal(fields)
	if err != nil {
		return false, err
	}
	err = putIf(ctx, t, a.Zone, a.Keys, name, plain, expect)
	if errors.Is(err, errNotSaved) {
		a.logf("aoh memory: %s changed meanwhile; asked again next tick", name)
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("aoh memory: %w", err)
	}
	return true, nil
}

func writeFileSync(p string, b []byte) error {
	f, err := os.OpenFile(p, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
