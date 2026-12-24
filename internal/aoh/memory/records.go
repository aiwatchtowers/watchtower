// Package memory copies the memory vault from the primary to the always-on
// host over the peer zone (Task 23, spec §6.5, P6 (b)): the vault's files
// only, never its git history. The primary's Shipper writes a version's
// files as mem/<version>/<file>/<part> records and ends it with
// mem/manifest/<version> (file list, SHA-256 per file, removed paths),
// written last. The always-on host's Applier stages the parts under
// <hub dir>/memstage/<version>/, moves a version into its vault only once
// the manifest is there and every hash matches, commits it, and reindexes
// (internal/memory.Reconcile). It acknowledges the version in its
// applied/<aoh> record (journal.AppliedRecord.Mem); the primary then
// deletes the version's records. One version is in flight at a time.
//
// Writers: mem/ records have one writer, the primary's Shipper (the
// zone's other host never writes them). reseed/<aoh> is the always-on
// host's (the Applier's mem field; Task 17 shares the record and keeps the
// other fields). The vault on the always-on host has one writer, the
// Applier (the daemon's memory phase does not run there). The state files
// are each one process's (the runner holds the hub dir's flock).
package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/aoh/peer"
	"watchtower/internal/fsutil"
	"watchtower/internal/hub/secure"
	"watchtower/internal/hub/transport"
)

// Format is the mem/ records' format.
const Format = 1

const (
	// partSize is the most file bytes one part record carries (a sealed
	// record stays under secure.MaxEnvelopeBytes).
	partSize = 512 << 10
	// maxManifest is the most bytes a manifest's JSON takes.
	maxManifest = secure.MaxEnvelopeBytes - secure.PeerOverhead - 4096
	// MissingAfter is how long (relay time since the manifest was saved) a
	// version may miss a part before the always-on host asks for it again.
	MissingAfter = 10 * time.Minute
)

// Keys is the workspace key ring the records are sealed under.
type Keys interface {
	peer.KeyRing
	Current() (peer.WorkspaceKey, bool)
}

// Manifest is mem/manifest/<version>: the copy's file list, written last.
// Base is the version the copy applies on (the one acknowledged when it
// was planned); a Full copy applies on any vault and leaves only Files
// (plus what the vault itself keeps: .git). Removed lists the paths a
// delta copy drops (spec: "a delete record"; here the manifest carries
// them, so a version moves in one step).
type Manifest struct {
	Format  int      `json:"format"`
	Version uint64   `json:"version"`
	Base    uint64   `json:"base"`
	Full    bool     `json:"full,omitempty"`
	Files   []File   `json:"files"`
	Removed []string `json:"removed,omitempty"`
}

// File is one file of a copy: its slot I (the part names' <file>), its
// vault-relative slash path, its SHA-256 and size, and its part count.
type File struct {
	I     int    `json:"i"`
	Path  string `json:"path"`
	SHA   string `json:"sha256"`
	Size  int64  `json:"size"`
	Parts int    `json:"parts"`
}

func partName(v uint64, file, part int) string {
	return fmt.Sprintf("%s%d/%d/%d", peer.MemPrefix, v, file, part)
}

func manifestName(v uint64) string {
	return peer.MemManifestPrefix + strconv.FormatUint(v, 10)
}

// memName is a parsed mem/ record name.
type memName struct {
	v          uint64
	manifest   bool
	file, part int
}

func parseMemName(name string) (memName, bool) {
	if rest, ok := strings.CutPrefix(name, peer.MemManifestPrefix); ok {
		v, err := strconv.ParseUint(rest, 10, 64)
		return memName{v: v, manifest: true}, err == nil && v > 0
	}
	rest, ok := strings.CutPrefix(name, peer.MemPrefix)
	if !ok {
		return memName{}, false
	}
	seg := strings.Split(rest, "/")
	if len(seg) != 3 {
		return memName{}, false
	}
	v, err1 := strconv.ParseUint(seg[0], 10, 64)
	f, err2 := strconv.Atoi(seg[1])
	p, err3 := strconv.Atoi(seg[2])
	if err1 != nil || err2 != nil || err3 != nil || v == 0 || f < 0 || p < 0 {
		return memName{}, false
	}
	return memName{v: v, file: f, part: p}, true
}

func partsOf(size int64) int {
	if size <= 0 {
		return 1
	}
	return int((size + partSize - 1) / partSize)
}

// validPath: a manifest path is vault-relative, clean, slash-separated and
// stays out of .git; anything else is never written (it came sealed under
// the workspace key, but a vault path is not trusted further than that).
func validPath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, `\`) || path.Clean(p) != p || p == "." || strings.HasPrefix(p, "../") || p == ".." {
		return false
	}
	first, _, _ := strings.Cut(p, "/")
	return first != ".git" && !skipped(p)
}

// skipped: vault files never copied: the vault's own git directory and
// what its .gitignore leaves out (internal/memory's vaultGitignore).
func skipped(rel string) bool {
	first, _, _ := strings.Cut(rel, "/")
	base := path.Base(rel)
	return first == ".git" || first == ".obsidian" || base == ".DS_Store" || strings.HasSuffix(base, ".tmp")
}

// walkVault calls fn for every regular file of the vault to copy, with its
// slash path relative to root. A name the always-on host would refuse
// (validPath: a backslash, say, legal on macOS) is not copied, so one such
// file never blocks every copy after it; a symlink is not followed.
func walkVault(root string, fn func(rel string, info fs.FileInfo) error) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			if !validPath(rel) {
				return filepath.SkipDir
			}
			return nil
		}
		if !validPath(rel) || !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return fn(rel, info)
	})
}

// zoneReader keeps a cursor into the peer zone and the records it holds
// whose names keep accepts (oauth.TransportZone's pattern). A new transport
// (the runner reconnected) or an expired cursor reads the zone again from
// the start. One goroutine.
type zoneReader struct {
	zone  string
	keep  func(name string) bool
	t     transport.Transport
	since uint64
	seen  map[string]transport.Stored
	now   time.Time // the relay's clock at the last read; zero: unknown
	// light: names whose envelope is not kept (the Shipper needs only
	// the names of the parts it wrote), so a side never holds a sealed
	// copy of the whole vault in memory.
	light func(name string) bool
	// page, when set, runs after each page is taken in (the Applier
	// stages that page's parts and drops their envelopes).
	page func() error
}

func (z *zoneReader) read(ctx context.Context, t transport.Transport) error {
	if t != z.t || z.seen == nil {
		z.t, z.since, z.seen = t, 0, map[string]transport.Stored{}
	}
	for {
		b, err := t.Changes(ctx, z.zone, z.since)
		if errors.Is(err, transport.ErrTokenExpired) && z.since != 0 {
			z.since, z.seen = 0, map[string]transport.Stored{}
			continue
		}
		if err != nil {
			return fmt.Errorf("reading the peer zone: %w", err)
		}
		if b.Reset {
			z.seen = map[string]transport.Stored{}
		}
		for _, c := range b.Changed {
			if z.keep(c.Name) {
				if z.light != nil && z.light(c.Name) {
					c.Envelope = nil
				}
				z.seen[c.Name] = c
			}
		}
		for _, n := range b.Deleted {
			delete(z.seen, n)
		}
		z.since, z.now = b.NewSeq, b.RelayNow
		if z.page != nil {
			if err := z.page(); err != nil {
				return err
			}
		}
		if !b.More {
			return nil
		}
	}
}

// errNotSaved: the relay refused a conditional save (another writer got
// there first); the caller reads the zone again.
var errNotSaved = errors.New("not saved")

func put(ctx context.Context, t transport.Transport, zone string, keys Keys, name string, plain []byte) error {
	return putIf(ctx, t, zone, keys, name, plain, transport.Expect{Mode: transport.ExpectNone})
}

func putIf(ctx context.Context, t transport.Transport, zone string, keys Keys, name string, plain []byte, expect transport.Expect) error {
	k, ok := keys.Current()
	if !ok {
		return errors.New("no workspace key")
	}
	rec, err := peer.SealRecord(k, zone, name, plain)
	if err != nil {
		return fmt.Errorf("sealing %s: %w", name, err)
	}
	outs, err := t.Save(ctx, []transport.SaveItem{{Record: rec, Expect: expect}})
	if err != nil {
		return fmt.Errorf("saving %s: %w", name, err)
	}
	if len(outs) != 1 || !outs[0].Saved {
		var why error
		if len(outs) == 1 {
			why = outs[0].Refused
		}
		return fmt.Errorf("saving %s: %w: %v", name, errNotSaved, why)
	}
	return nil
}

func del(ctx context.Context, t transport.Transport, zone string, names []string) error {
	if len(names) == 0 {
		return nil
	}
	items := make([]transport.DeleteItem, len(names))
	for i, n := range names {
		items[i] = transport.DeleteItem{Name: n}
	}
	outs, err := t.Delete(ctx, zone, items)
	if err != nil {
		return fmt.Errorf("deleting %d mem records: %w", len(names), err)
	}
	for _, o := range outs {
		if o.Refused != nil {
			return fmt.Errorf("deleting a mem record: refused: %w", o.Refused)
		}
	}
	return nil
}

// ReseedMem is the mem field of reseed/<aoh>: the vault copy version the
// always-on host asks for again (0: none). The record's other fields are
// Task 17's and are kept as read.
func reseedMem(plain []byte) uint64 {
	var r struct {
		Mem uint64 `json:"mem"`
	}
	if json.Unmarshal(plain, &r) != nil {
		return 0
	}
	return r.Mem
}

func loadJSON(p string, into any) error {
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(b, into)
}

func saveJSON(p string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(p, b, 0o600)
}

// noLinkBelow: every directory between root and rel's file is a real
// directory (no symlink, no file), so rel names a file below root. A
// missing or replaced directory reads as fs.ErrNotExist.
func noLinkBelow(root, rel string) error {
	dir := root
	segs := strings.Split(rel, "/")
	for _, seg := range segs[:len(segs)-1] {
		dir = filepath.Join(dir, seg)
		info, err := os.Lstat(dir)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("%s: %w (not a directory)", rel, fs.ErrNotExist)
		}
	}
	return nil
}

// clearWay makes room for rel's file below root on the always-on host,
// whose vault only the Applier writes: a file or symlink where a directory
// of rel goes is removed (a file the primary turned into a directory), and
// a directory or symlink where rel's file goes is removed with what it
// holds (a directory the primary turned into a file).
func clearWay(root, rel string) error {
	dir := root
	segs := strings.Split(rel, "/")
	for _, seg := range segs[:len(segs)-1] {
		dir = filepath.Join(dir, seg)
		info, err := os.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			return nil // MkdirAll makes the rest
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return os.Remove(dir)
		}
	}
	leaf := filepath.Join(root, filepath.FromSlash(rel))
	info, err := os.Lstat(leaf)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case info.IsDir():
		return os.RemoveAll(leaf)
	case !info.Mode().IsRegular():
		return os.Remove(leaf)
	}
	return nil
}

// pruneDirs removes rel's emptied parent directories below the vault's
// top level. Every top-level directory stays, an emptied one included
// (the reindex reads each of entities, episodes, rollups and beliefs and
// fails on a missing one; an emptied extra one stays on the AOH too).
func pruneDirs(root, rel string) {
	for d := path.Dir(rel); d != "." && d != "/" && path.Dir(d) != "."; d = path.Dir(d) {
		if os.Remove(filepath.Join(root, filepath.FromSlash(d))) != nil {
			return // not empty (or gone): the parents are not empty either
		}
	}
}
