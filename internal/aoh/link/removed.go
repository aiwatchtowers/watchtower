package link

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"watchtower/internal/fsutil"
	"watchtower/internal/hub/transport"
)

// RemovedFileName keeps the removed links of this hub dir (Task 35): what
// `aoh status --json` reports after aoh.json is gone, and on the primary the
// zone still to delete. A separate file, not aoh.json: aoh.json present
// means "linked" to every reader of it (Open, the daemon's gate, Link and
// Accept). Writers: the Unlinker's drop (adds), SweepRemoved (erases,
// deletes zones, drops entries) and MarkGoneForGood, all under the link
// lock.
const RemovedFileName = "aoh-removed.json"

// ZoneRetention is how long the primary keeps a removed link's zone: the
// time the AOH has to read its removal record (spec §6.5 step 3).
const ZoneRetention = 30 * 24 * time.Hour

// RemovedEntry is one removed link.
type RemovedEntry struct {
	WorkspaceLinkID string `json:"workspace_link_id"`
	Role            string `json:"role"`
	// AOH is the removed always-on host's hub id (on the AOH: its own),
	// AOHRelayID its relay id; Name its display name ("": unknown).
	AOH        string    `json:"aoh"`
	AOHRelayID string    `json:"aoh_relay_id,omitempty"`
	Name       string    `json:"name,omitempty"`
	RemovedAt  time.Time `json:"removed_at"`
	// ZonePending (the primary): the zone is not deleted yet.
	ZonePending bool `json:"zone_pending,omitempty"`
	GoneForGood bool `json:"gone_for_good,omitempty"`
	// Erased: the key ring and readers file are gone too.
	Erased bool `json:"erased,omitempty"`
}

// ZoneDue says the zone may go at now.
func (e RemovedEntry) ZoneDue(now time.Time) bool {
	return e.ZonePending && (e.GoneForGood || !now.Before(e.RemovedAt.Add(ZoneRetention)))
}

type removedFile struct {
	Version int            `json:"version"`
	Removed []RemovedEntry `json:"removed"`
}

// LoadRemoved reads the removed entries (none: empty).
func LoadRemoved(hubDir string) ([]RemovedEntry, error) {
	buf, err := os.ReadFile(filepath.Join(hubDir, RemovedFileName))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("aoh/link: reading %s: %w", RemovedFileName, err)
	}
	var f removedFile
	if err := json.Unmarshal(buf, &f); err != nil {
		return nil, fmt.Errorf("aoh/link: %s does not parse", RemovedFileName)
	}
	return f.Removed, nil
}

func saveRemoved(hubDir string, es []RemovedEntry) error {
	if len(es) == 0 {
		return removeSynced(hubDir, RemovedFileName)
	}
	buf, err := json.MarshalIndent(removedFile{Version: 1, Removed: es}, "", "  ")
	if err != nil {
		return err
	}
	if err := fsutil.WriteFileAtomic(filepath.Join(hubDir, RemovedFileName), buf, 0o600); err != nil {
		return fmt.Errorf("aoh/link: writing %s: %w", RemovedFileName, err)
	}
	if err := syncDir(hubDir); err != nil {
		return fmt.Errorf("aoh/link: syncing the hub dir: %w", err)
	}
	return nil
}

func updateRemoved(hubDir string, fn func([]RemovedEntry) []RemovedEntry) error {
	es, err := LoadRemoved(hubDir)
	if err != nil {
		return err
	}
	return saveRemoved(hubDir, fn(es))
}

// addRemoved records e, replacing an entry of the same link (a drop run
// again after a crash). Call under the link lock.
func addRemoved(hubDir string, e RemovedEntry) error {
	return updateRemoved(hubDir, func(es []RemovedEntry) []RemovedEntry {
		// A rewrite (a drop retried) keeps the owner's gone-for-good mark
		// set on the row meanwhile (MarkGoneForGood --link).
		for _, o := range es {
			if o.WorkspaceLinkID == e.WorkspaceLinkID && o.GoneForGood {
				e.GoneForGood = true
			}
		}
		es = slices.DeleteFunc(es, func(o RemovedEntry) bool { return o.WorkspaceLinkID == e.WorkspaceLinkID })
		return append(es, e)
	})
}

// MarkGoneForGood records the owner's "It Is Gone for Good" on the removed
// link linkID ("": every one) whose zone is still pending; false when there
// is none. Each removed host has its own row and button (UI spec §2.7), so
// the choice for one never deletes another's zone early.
func MarkGoneForGood(ctx context.Context, hubDir, linkID string) (bool, error) {
	unlock, err := lock(ctx, hubDir)
	if err != nil {
		return false, err
	}
	defer unlock()
	marked := false
	err = updateRemoved(hubDir, func(es []RemovedEntry) []RemovedEntry {
		for i := range es {
			if es[i].ZonePending && !es[i].GoneForGood && (linkID == "" || es[i].WorkspaceLinkID == linkID) {
				es[i].GoneForGood, marked = true, true
			}
		}
		return es
	})
	return marked, err
}

// eraseLeftKeys erases what a drop that crashed after aoh.json went left
// of each entry not yet erased. Only with no link (aoh.json absent): a
// key ring then belongs to no link. Call under the link lock.
func eraseLeftKeys(hubDir string, es []RemovedEntry) error {
	var errs []error
	for _, e := range es {
		if !e.Erased {
			errs = append(errs, eraseKeys(hubDir, e.WorkspaceLinkID))
		}
	}
	return errors.Join(errs...)
}

// SweepRemoved finishes removed links with no link left in the hub dir:
// erases the key ring a crash left behind, and on the primary deletes the
// zones that are due (t nil: not this time) and drops the entry; an AOH's
// entry stays, so its status keeps saying it was removed, until a new link
// replaces it (then it is dropped). While aoh.json is there (a link, a new
// one included, owns the key ring then) it erases nothing, but still
// deletes the due zones of the other, removed links: a relink within the
// 30 days must not keep the old zone forever. Idempotent; the daemon runs it about once a minute.
func SweepRemoved(ctx context.Context, hubDir string, t transport.Transport, now time.Time) error {
	unlock, err := lock(ctx, hubDir)
	if err != nil {
		return err
	}
	defer unlock()
	es, err := LoadRemoved(hubDir)
	if err != nil || len(es) == 0 {
		return err
	}
	cur, linked, err := Load(hubDir)
	if err != nil {
		return err
	}
	var errs []error
	if !linked {
		errs = append(errs, eraseLeftKeys(hubDir, es))
	}
	pz, _ := t.(transport.PeerZones)
	var gone []string
	for _, e := range es {
		if linked && cur.Linking == "" && e.Role == RoleAOH && e.WorkspaceLinkID != cur.WorkspaceLinkID {
			// This AOH was linked again (and the link finished: one still
			// being made may yet be dropped): the old removal is history.
			gone = append(gone, e.WorkspaceLinkID)
			continue
		}
		if pz == nil || !e.ZoneDue(now) || (linked && e.WorkspaceLinkID == cur.WorkspaceLinkID) {
			continue
		}
		// ErrZoneForbidden counts as gone: to its creator the delete is
		// idempotent, so it means the zone is not this hub's to delete
		// (deleted, or never its), which no retry changes.
		err := pz.DeletePeerZone(ctx, transport.PeerZone(e.WorkspaceLinkID))
		if err != nil && !errors.Is(err, transport.ErrZoneForbidden) && !errors.Is(err, transport.ErrNotFound) {
			errs = append(errs, fmt.Errorf("aoh/link: deleting a removed link's zone: %w", err))
			continue
		}
		gone = append(gone, e.WorkspaceLinkID)
	}
	if len(gone) > 0 {
		errs = append(errs, updateRemoved(hubDir, func(es []RemovedEntry) []RemovedEntry {
			return slices.DeleteFunc(es, func(e RemovedEntry) bool { return slices.Contains(gone, e.WorkspaceLinkID) })
		}))
	}
	return errors.Join(errs...)
}
