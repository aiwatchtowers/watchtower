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
	"strings"
	"sync"

	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/transport"
	mem "watchtower/internal/memory"
)

// ShipStateFile is the Shipper's state under the hub dir.
const ShipStateFile = "memship.json"

// Shipper is the primary's side: a host runner Ticker (any role holds it
// on the primary; it needs no lease). Each tick it reads the always-on
// host's ack (applied/<aoh>, Mem) and re-ask (reseed/<aoh>, mem), deletes
// the mem/ records no version in flight needs, and writes the version in
// flight, or plans the next one from the vault's changed files.
//
// Failure: the state file (ShipStateFile) says which version is in flight
// and how far it got. A tick cut short by its budget resumes from the last
// part written. A process that died mid-version leaves a version this
// process did not plan: it is dropped (its records deleted by the sweep)
// and the copy is planned again under a new version (a full one if it was
// full), so the always-on host never mixes two attempts' parts; an ack for
// it (the manifest was saved before the crash) makes it the baseline
// instead. A crash after the ack but before the delete: the sweep deletes
// them on the next tick. The vault is read under its lock
// (internal/memory.Vault.Lock), held for the plan's walk and for one
// file's read at a time, never across a relay call; a memory run holding
// it delays the copy to a later tick.
type Shipper struct {
	Zone string // transport.PeerZone(<workspace link>)
	// Peer is the always-on host's id (its applied/ and reseed/ records).
	Peer   string
	Keys   Keys
	HubDir string
	Vault  string // the workspace's memory vault (<workspace>/memory)
	Logf   func(format string, args ...any)

	mu  sync.Mutex
	z   *zoneReader
	own uint64 // the version in flight this process planned
}

// shipState is ShipStateFile.
type shipState struct {
	// Files is what the always-on host holds as of Acked: path → its
	// shipped hash, with the size and modification time it was read at.
	Files map[string]fileStat `json:"files"`
	Acked uint64              `json:"acked"`
	Next  uint64              `json:"next"` // the last version number used
	// WantFull: the next version is a full copy (ShipAll, a re-ask).
	WantFull bool `json:"want_full,omitempty"`
	// Reasked is the last re-asked version acted on.
	Reasked  uint64    `json:"reasked,omitempty"`
	Inflight *inflight `json:"inflight,omitempty"`
}

type fileStat struct {
	SHA   string `json:"sha256"`
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"` // unix ns
}

type inflight struct {
	Manifest Manifest `json:"manifest"`
	// Written counts the manifest's files whose parts are all saved;
	// Part the parts saved of the next one, read with hash PartSHA (a
	// file changed since starts again from part 0).
	Written int    `json:"written"`
	Part    int    `json:"part,omitempty"`
	PartSHA string `json:"part_sha,omitempty"`
	Done    bool   `json:"done"` // the manifest is saved
	// Files is shipState.Files once this version is acknowledged.
	Files map[string]fileStat `json:"files"`
}

func (s *Shipper) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

func (s *Shipper) statePath() string { return filepath.Join(s.HubDir, ShipStateFile) }

func (s *Shipper) load() (shipState, error) {
	var st shipState
	if err := loadJSON(s.statePath(), &st); err != nil {
		return shipState{}, fmt.Errorf("aoh memory: reading %s: %w", ShipStateFile, err)
	}
	if st.Files == nil {
		st.Files = map[string]fileStat{}
	}
	return st, nil
}

func (s *Shipper) save(st shipState) error {
	if err := saveJSON(s.statePath(), st); err != nil {
		return fmt.Errorf("aoh memory: writing %s: %w", ShipStateFile, err)
	}
	return nil
}

// ErrVaultBusy is ShipAll's answer while a memory run locks the vault; the full
// copy is recorded and planned by a later tick or ShipAll call.
var ErrVaultBusy = errors.New("aoh memory: the vault is locked by a memory run")

// errNoRelay: ShipAll was called without a transport.
var errNoRelay = errors.New("aoh memory: no relay to copy the vault over")

// Tick implements host.Ticker.
func (s *Shipper) Tick(ctx context.Context, t transport.Transport) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.step(ctx, t, false)
	if errors.Is(err, ErrVaultBusy) {
		return nil // a memory run writes the vault; a later tick
	}
	return err
}

// ShipAll plans a full copy of the vault now (Task 17's seed and reseed):
// a version in flight is dropped, and the returned version carries every
// file. The copy's records are written by this call and the ticks after it
// (a budget may cut it short); the always-on host holds the whole vault
// once its applied/<aoh> record acknowledges a Mem at or past the version.
// (0, nil): there is no vault to copy yet. ErrVaultBusy: a memory run
// holds the vault; the full copy stays wanted and the caller asks again.
// A nil transport is an error.
func (s *Shipper) ShipAll(ctx context.Context, t transport.Transport) (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t == nil {
		return 0, errNoRelay
	}
	return s.step(ctx, t, true)
}

func (s *Shipper) step(ctx context.Context, t transport.Transport, full bool) (uint64, error) {
	if t == nil {
		return 0, nil
	}
	st, err := s.load()
	if err != nil {
		return 0, err
	}
	if s.z == nil {
		applied, reseed := peer.AppliedPrefix+s.Peer, peer.ReseedPrefix+s.Peer
		s.z = &zoneReader{zone: s.Zone, keep: func(n string) bool {
			return n == applied || n == reseed || strings.HasPrefix(n, peer.MemPrefix)
		}, light: func(n string) bool {
			return strings.HasPrefix(n, peer.MemPrefix)
		}}
	}
	if err := s.z.read(ctx, t); err != nil {
		return 0, fmt.Errorf("aoh memory: %w", err)
	}
	ack, reask := s.peerRecords()
	changed := false
	// Version numbers stay past what the always-on host applied or asked
	// for, also when this state is new (a hub dir set up again). A new
	// state that read no ack yet may reuse a number the always-on host
	// applied; it then asks past it (Applier.Tick) and a full copy follows.
	if m := max(ack, reask); m > st.Next {
		st.Next, changed = m, true
	}
	// The manifest is saved last and acknowledged only once applied, so
	// an ack for the version in flight means all of it arrived, also when
	// a crash came before Done was saved.
	if in := st.Inflight; in != nil && ack >= in.Manifest.Version {
		st.Files, st.Acked, st.Inflight, changed = in.Files, in.Manifest.Version, nil, true
	}
	if in := st.Inflight; reask != 0 && reask > st.Reasked && in != nil && !in.Done && in.Manifest.Version == reask && in.Manifest.Version == s.own {
		// Asked for the version this process is still writing (its parts
		// came, its manifest not yet: the primary paused past the AOH's
		// MissingAfter): it carries on, the manifest answers the ask.
		st.Reasked, changed = reask, true
	}
	if reask != 0 && reask > st.Reasked {
		s.logf("aoh memory: the always-on host asks for vault copy %d again; a full copy follows", reask)
		st.Reasked, st.WantFull, st.Inflight, changed = reask, true, nil, true
	}
	if full {
		st.WantFull, st.Inflight, changed = true, nil, true
	}
	if in := st.Inflight; in != nil && !in.Done && in.Manifest.Version != s.own {
		s.logf("aoh memory: vault copy %d was cut short by a restart; it is planned again", in.Manifest.Version)
		st.WantFull = st.WantFull || in.Manifest.Full
		st.Inflight, changed = nil, true
	}
	if changed {
		if err := s.save(st); err != nil {
			return 0, err
		}
	}
	if err := s.sweep(ctx, t, st); err != nil {
		return 0, err
	}
	if st.Inflight == nil {
		planned, err := s.plan(&st)
		if err != nil || !planned {
			return 0, err
		}
	}
	if st.Inflight.Done {
		return st.Inflight.Manifest.Version, nil
	}
	return st.Inflight.Manifest.Version, s.write(ctx, t, &st)
}

// peerRecords reads the always-on host's ack and re-ask.
func (s *Shipper) peerRecords() (ack, reask uint64) {
	if r, ok := s.z.seen[peer.AppliedPrefix+s.Peer]; ok {
		plain, err := peer.Open(s.Keys, r.Name, r.Envelope)
		var rec journal.AppliedRecord
		if err == nil {
			err = json.Unmarshal(plain, &rec)
		}
		if err != nil {
			s.logf("aoh memory: the always-on host's applied record does not read (%v); no ack this tick", err)
		}
		ack = rec.Mem
	}
	if r, ok := s.z.seen[peer.ReseedPrefix+s.Peer]; ok {
		plain, err := peer.Open(s.Keys, r.Name, r.Envelope)
		if err != nil {
			s.logf("aoh memory: the always-on host's reseed record does not open (%v)", err)
		} else {
			reask = reseedMem(plain)
		}
	}
	return ack, reask
}

// sweep deletes every mem/ record but the version in flight's: acked
// versions, versions dropped by a restart or a re-ask.
func (s *Shipper) sweep(ctx context.Context, t transport.Transport, st shipState) error {
	var keep uint64
	if st.Inflight != nil {
		keep = st.Inflight.Manifest.Version
	}
	var names []string
	for n := range s.z.seen {
		m, ok := parseMemName(n)
		if !ok && !strings.HasPrefix(n, peer.MemPrefix) {
			continue
		}
		if !ok || m.v != keep {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	if err := del(ctx, t, s.Zone, names); err != nil {
		return fmt.Errorf("aoh memory: %w", err)
	}
	for _, n := range names {
		delete(s.z.seen, n)
	}
	return nil
}

// plan diffs the vault against what the always-on host holds and makes
// the next version the one in flight; false: nothing to copy.
func (s *Shipper) plan(st *shipState) (bool, error) {
	v, err := mem.OpenExistingVault(s.Vault)
	if errors.Is(err, mem.ErrVaultNotInitialized) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("aoh memory: opening the vault: %w", err)
	}
	unlock, err := v.Lock()
	if errors.Is(err, mem.ErrLocked) {
		if st.WantFull {
			return false, ErrVaultBusy // recorded; ShipAll's caller asks again
		}
		return false, nil // a memory run writes the vault; a later tick
	}
	if err != nil {
		return false, fmt.Errorf("aoh memory: locking the vault: %w", err)
	}
	defer unlock()

	cur := map[string]fileStat{}
	err = walkVault(s.Vault, func(rel string, info fs.FileInfo) error {
		fst := fileStat{Size: info.Size(), MTime: info.ModTime().UnixNano()}
		if old, ok := st.Files[rel]; ok && old.Size == fst.Size && old.MTime == fst.MTime {
			fst.SHA = old.SHA
		} else {
			sum, err := hashFile(filepath.Join(s.Vault, filepath.FromSlash(rel)))
			if err != nil {
				return err
			}
			fst.SHA = sum
		}
		cur[rel] = fst
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("aoh memory: reading the vault: %w", err)
	}
	full := st.WantFull || (st.Acked == 0 && len(st.Files) == 0)
	var paths, removed []string
	touched := false
	for p, f := range cur {
		if old, ok := st.Files[p]; full || !ok || old.SHA != f.SHA {
			paths = append(paths, p)
		} else if old != f {
			st.Files[p], touched = f, true // touched, not changed: no rehash next time
		}
	}
	if !full {
		for p := range st.Files {
			if _, ok := cur[p]; !ok {
				removed = append(removed, p)
			}
		}
	}
	sort.Strings(paths)
	sort.Strings(removed)
	if !full && len(paths) == 0 && len(removed) == 0 {
		if touched {
			return false, s.save(*st)
		}
		return false, nil
	}
	st.Next++
	m := Manifest{Format: Format, Version: st.Next, Base: st.Acked, Full: full}
	paths, removed, err = fit(m, paths, removed, cur)
	if err != nil {
		return false, err
	}
	next := map[string]fileStat{}
	if !full {
		for p, f := range st.Files {
			next[p] = f
		}
	}
	for i, p := range paths {
		f := cur[p]
		m.Files = append(m.Files, File{I: i, Path: p, SHA: f.SHA, Size: f.Size, Parts: partsOf(f.Size)})
		next[p] = f
	}
	for _, p := range removed {
		delete(next, p)
	}
	m.Removed = removed
	st.Inflight, st.WantFull = &inflight{Manifest: m, Files: next}, false
	s.own = m.Version
	if err := s.save(*st); err != nil {
		return false, err
	}
	return true, nil
}

// fit trims a delta copy's lists until its manifest's JSON fits one
// record (the rest goes in the next version); a full copy that does not
// fit is an error (a vault of many thousand files: a v1 limit).
func fit(m Manifest, paths, removed []string, cur map[string]fileStat) ([]string, []string, error) {
	for {
		m.Files, m.Removed = m.Files[:0], removed
		for i, p := range paths {
			f := cur[p]
			// The hash is the longest it gets: a re-read only changes it.
			m.Files = append(m.Files, File{I: i, Path: p, SHA: strings.Repeat("0", 64), Size: f.Size, Parts: partsOf(f.Size)})
		}
		raw, err := json.Marshal(m)
		if err != nil {
			return nil, nil, fmt.Errorf("aoh memory: encoding a manifest: %w", err)
		}
		// A file grown since the plan may take a longer size and parts.
		if len(raw)+40*len(paths) <= maxManifest {
			return paths, removed, nil
		}
		if m.Full {
			return nil, nil, fmt.Errorf("aoh memory: a full vault copy of %d files does not fit one manifest", len(paths))
		}
		switch {
		case len(paths) > 1:
			paths = paths[:len(paths)/2]
		case len(removed) > 1:
			removed = removed[:len(removed)/2]
		default:
			return nil, nil, fmt.Errorf("aoh memory: a vault path too long for a manifest")
		}
	}
}

// write saves the version in flight's parts from the first part not
// written yet, then its manifest. Each file is read under the vault's
// lock, released before its parts are saved; a file changed since the
// plan ships as it reads now (its manifest entry follows), one changed
// since its first parts were saved starts again from part 0; a file gone
// since, or no longer a regular file, keeps the always-on host's copy
// (the next version removes it).
func (s *Shipper) write(ctx context.Context, t transport.Transport, st *shipState) error {
	in := st.Inflight
	v, err := mem.OpenExistingVault(s.Vault)
	if err != nil {
		return fmt.Errorf("aoh memory: opening the vault: %w", err)
	}
	ver := in.Manifest.Version
	for in.Written < len(in.Manifest.Files) {
		if err := ctx.Err(); err != nil {
			return err
		}
		f := &in.Manifest.Files[in.Written]
		data, info, err := s.readLocked(v, f.Path)
		switch {
		case errors.Is(err, mem.ErrLocked):
			return nil // a memory run writes the vault; a later tick
		case errors.Is(err, fs.ErrNotExist):
			gone := f.Path
			in.Manifest.Files = append(in.Manifest.Files[:in.Written], in.Manifest.Files[in.Written+1:]...)
			if old, ok := st.Files[gone]; ok && !in.Manifest.Full {
				in.Files[gone] = old
			} else {
				delete(in.Files, gone)
			}
			in.Part, in.PartSHA = 0, ""
			if err := s.save(*st); err != nil {
				return err
			}
			continue
		case err != nil:
			return fmt.Errorf("aoh memory: reading %s: %w", f.Path, err)
		}
		sum := sha256.Sum256(data)
		f.SHA, f.Size, f.Parts = hex.EncodeToString(sum[:]), int64(len(data)), partsOf(int64(len(data)))
		// The stat came before the read: an edit after it moves the
		// modification time, so the next plan hashes the file again.
		in.Files[f.Path] = fileStat{SHA: f.SHA, Size: f.Size, MTime: info.ModTime().UnixNano()}
		if in.PartSHA != f.SHA {
			in.Part, in.PartSHA = 0, f.SHA
		}
		for in.Part < f.Parts {
			p := in.Part
			end := min((p+1)*partSize, len(data))
			if err := put(ctx, t, s.Zone, s.Keys, partName(ver, f.I, p), data[p*partSize:end]); err != nil {
				return fmt.Errorf("aoh memory: %w", err)
			}
			in.Part++
			if in.Part < f.Parts {
				if err := s.save(*st); err != nil {
					return err
				}
			}
		}
		in.Written, in.Part, in.PartSHA = in.Written+1, 0, ""
		if err := s.save(*st); err != nil {
			return err
		}
	}
	plain, err := json.Marshal(in.Manifest)
	if err != nil {
		return fmt.Errorf("aoh memory: encoding manifest %d: %w", ver, err)
	}
	if err := put(ctx, t, s.Zone, s.Keys, manifestName(ver), plain); err != nil {
		return fmt.Errorf("aoh memory: %w", err)
	}
	in.Done = true
	return s.save(*st)
}

// readLocked reads one vault file under the vault's lock, its stat taken
// first. A path that is not a regular file below the vault (a symlink
// swapped in since the plan, or under a symlinked directory) reads as
// gone.
func (s *Shipper) readLocked(v *mem.Vault, rel string) ([]byte, fs.FileInfo, error) {
	unlock, err := v.Lock()
	if err != nil {
		return nil, nil, err
	}
	defer unlock()
	if err := noLinkBelow(s.Vault, rel); err != nil {
		return nil, nil, err
	}
	full := filepath.Join(s.Vault, filepath.FromSlash(rel))
	info, err := os.Lstat(full)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fs.ErrNotExist
	}
	data, err := os.ReadFile(full)
	return data, info, err
}

func hashFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
