package link

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"

	"watchtower/internal/fsutil"
)

// ReadersFileName is the hub dir's record of the reader grants this host
// asked for on the link's zone (Task 34, §6.5): device id → relay device id
// → added. A grant is written (added false) before the relay call and set
// added after it, so a reply lost to a crash or an outage still leaves the
// id here for revocation. It is the host's to-do list for revocation too: a
// relay id a linked phone no longer uses is removed as a reader and leaves
// the file; a phone no longer linked loses every listed relay id, then a
// rotation is requested and its keyboxes deleted, and only then it leaves
// the file, so a crash or a relay outage in between retries on the next
// tick.
//
// It is a file of its own, not aoh.json: aoh.json is written only by Link
// and Accept under the link lock, while this list changes on every pairing
// and unlink, from the runner. Writers: Accept (the phones it adds at the
// link) and the key keeper (Keeper, on the runner goroutine); every change
// is a read-modify-write under readersLockName, so neither loses the
// other's entry.
const ReadersFileName = "aoh-readers.json"

const (
	readersLockName = "aoh-readers.lock"
	readersFormat   = 1
	// maxReaders bounds the file: a hub links a handful of phones.
	maxReaders = 256
)

type readersFile struct {
	Format  int          `json:"format"`
	Readers readerGrants `json:"readers,omitempty"`
}

// readerGrants is device id → relay device id → the relay confirmed the
// grant.
type readerGrants map[string]map[string]bool

func (g readerGrants) clone() readerGrants {
	out := make(readerGrants, len(g))
	for dev, ids := range g {
		out[dev] = maps.Clone(ids)
	}
	return out
}

func (g readerGrants) equal(o readerGrants) bool {
	return maps.EqualFunc(g, o, func(a, b map[string]bool) bool { return maps.Equal(a, b) })
}

// pending records a grant about to be asked for; one already confirmed
// stays so.
func (g readerGrants) pending(dev, relayID string) {
	if g[dev] == nil {
		g[dev] = map[string]bool{}
	}
	if _, ok := g[dev][relayID]; !ok {
		g[dev][relayID] = false
	}
}

func (g readerGrants) added(dev, relayID string) {
	if g[dev] == nil {
		g[dev] = map[string]bool{}
	}
	g[dev][relayID] = true
}

// revoked forgets one relay id of dev; the device stays listed (with no
// id) until dropDevice, so an unlinked phone's rotation and keybox
// deletion are still owed.
func (g readerGrants) revoked(dev, relayID string) {
	if ids, ok := g[dev]; ok {
		delete(ids, relayID)
	}
}

// refused forgets a pending grant the relay answered no to (no such
// device, or no phone): there is nothing to take back under that id. The
// device stays listed even with no id left: it may still owe the rotation
// of an earlier unlink (revoked), and telling the two apart is not worth a
// missed rotation. A confirmed grant stays.
func (g readerGrants) refused(dev, relayID string) {
	if ids, ok := g[dev]; ok && !ids[relayID] {
		delete(ids, relayID)
	}
}

// dropDevice forgets dev once no relay id of it is left: an id written by
// Accept after the keeper read the file (a re-link mid-tick) keeps it.
func (g readerGrants) dropDevice(dev string) {
	if len(g[dev]) == 0 {
		delete(g, dev)
	}
}

// loadReaders reads the readers file; a missing file is an empty list.
func loadReaders(hubDir string) (readerGrants, error) {
	buf, err := os.ReadFile(filepath.Join(hubDir, ReadersFileName))
	if errors.Is(err, fs.ErrNotExist) {
		return readerGrants{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("aoh/link: reading %s: %w", ReadersFileName, err)
	}
	var f readersFile
	if err := json.Unmarshal(buf, &f); err != nil {
		return nil, fmt.Errorf("aoh/link: decoding %s: %w", ReadersFileName, err)
	}
	if f.Format != readersFormat {
		return nil, fmt.Errorf("aoh/link: %s has format %d, this build reads %d", ReadersFileName, f.Format, readersFormat)
	}
	if f.Readers == nil {
		f.Readers = readerGrants{}
	}
	for dev, ids := range f.Readers {
		if ids == nil {
			f.Readers[dev] = map[string]bool{}
		}
	}
	return f.Readers, nil
}

// changeReaders applies change to the readers file under its lock and
// writes it when change altered the list.
func changeReaders(ctx context.Context, hubDir string, change func(readerGrants)) error {
	if err := fsutil.MakePrivateDir(hubDir); err != nil {
		return fmt.Errorf("aoh/link: the hub dir: %w", err)
	}
	unlock, err := fsutil.LockFile(ctx, filepath.Join(hubDir, readersLockName))
	if err != nil {
		return fmt.Errorf("aoh/link: locking %s: %w", ReadersFileName, err)
	}
	defer unlock()
	cur, err := loadReaders(hubDir)
	if err != nil {
		return err
	}
	next := cur.clone()
	change(next)
	if cur.equal(next) {
		// Synced still: an earlier write whose dir sync failed may have
		// placed this very entry, and the caller is about to rely on it.
		if err := syncDir(hubDir); err != nil {
			return fmt.Errorf("aoh/link: syncing %s: %w", ReadersFileName, err)
		}
		return nil
	}
	if len(next) > maxReaders {
		return fmt.Errorf("aoh/link: %s would list %d phones, the most it keeps", ReadersFileName, len(next))
	}
	buf, err := json.MarshalIndent(readersFile{Format: readersFormat, Readers: next}, "", "  ")
	if err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(filepath.Join(hubDir, ReadersFileName), buf, 0o600); err != nil {
		return fmt.Errorf("aoh/link: writing %s: %w", ReadersFileName, err)
	}
	// The rename durable too: a pending grant lost to a power cut after
	// the relay took it would leave an unlinked phone a reader for good.
	if err := syncDir(hubDir); err != nil {
		return fmt.Errorf("aoh/link: syncing %s: %w", ReadersFileName, err)
	}
	return nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
