package sources

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"watchtower/internal/chatengine"
	"watchtower/internal/db"
	"watchtower/internal/hub/logreason"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/wire"
	"watchtower/internal/orchestrator"
)

// The orchestrator slices (Watchman orchestrator spec §6.6): the phone's
// read model of each published workbench's Watchman. orchestrator_feed (the
// Watchman's log and the merge cards) and orchestrator_setup go out under
// workbench_only too. The console's orchestrator_chat is gone (#3058).

// MaxOrchestratorBytes caps one orchestrator_feed record, as a chat_feed
// record is capped.
const MaxOrchestratorBytes = MaxChatFeedBytes

// orchestratorWindow is how far back the feed record reaches; a merge
// waiting for the owner shows whatever its age.
const orchestratorWindow = 14 * 24 * time.Hour

// OrchestratorOptions feeds the two orchestrator sources.
type OrchestratorOptions struct {
	Now  func() time.Time
	Logf func(string, ...any)
}

type orchestratorRecord int

const (
	orchestratorFeedRecord orchestratorRecord = iota
	orchestratorSetupRecord
)

// orchestratorSource is one of the two orchestrator kinds.
type orchestratorSource struct {
	d    *db.DB
	o    OrchestratorOptions
	what orchestratorRecord
	// feed is orchestrator.Feed; a test swaps it.
	feed func(ctx context.Context, d *db.DB, wb int64, since time.Time) ([]orchestrator.Entry, error)

	mu sync.Mutex
	// failed is each failing workbench's last logged reason.
	failed map[int64]string
}

// OrchestratorFeed is the orchestrator_feed source: per workbench, the
// Watchman's log and the merge cards.
func OrchestratorFeed(d *db.DB, o OrchestratorOptions) hubslices.Source {
	return newOrchestratorSource(d, o, orchestratorFeedRecord)
}

// OrchestratorSetup is the orchestrator_setup source: per workbench, the
// setup orchestrator.Setup reads.
func OrchestratorSetup(d *db.DB, o OrchestratorOptions) hubslices.Source {
	return newOrchestratorSource(d, o, orchestratorSetupRecord)
}

func newOrchestratorSource(d *db.DB, o OrchestratorOptions, what orchestratorRecord) *orchestratorSource {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	return &orchestratorSource{d: d, o: o, what: what, feed: orchestrator.Feed, failed: map[int64]string{}}
}

func (s *orchestratorSource) Kind() hubslices.Kind {
	if s.what == orchestratorSetupRecord {
		return hubslices.KindOrchestratorSetup
	}
	return hubslices.KindOrchestratorFeed
}

func (s *orchestratorSource) Items(ctx context.Context) ([]hubslices.Item, error) {
	var refs []ref
	if err := readTx(ctx, s.d, func(tx *sql.Tx) error {
		var err error
		refs, err = publishedRefs(ctx, tx)
		return err
	}); err != nil {
		return nil, err
	}
	items := make([]hubslices.Item, 0, len(refs))
	for _, r := range refs {
		b, err := s.record(ctx, r.id)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err() //nolint:wrapcheck // the stop itself
			}
			// One workbench's failure keeps its last record as published
			// (Keep: neither saved nor deleted, the kind retried); the
			// others still publish.
			s.noteFailure(r.id, err)
			items = append(items, hubslices.Item{ID: fmt.Sprint(r.id), Keep: true})
			continue
		}
		s.noteFailure(r.id, nil)
		items = append(items, hubslices.Item{ID: fmt.Sprint(r.id), Payload: b})
	}
	return items, nil
}

// errNothingToCut: a record over the cap with nothing left to drop or cut.
var errNothingToCut = errors.New("nothing left to cut")

// noteFailure logs workbench wb's failure, without the error's text (it
// may carry a path), only when its reason changed since the last one; a
// success (err nil) clears it.
func (s *orchestratorSource) noteFailure(wb int64, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		delete(s.failed, wb)
		return
	}
	class := "read"
	if errors.Is(err, errNothingToCut) {
		class = "oversize"
	}
	why := logreason.With(class, err)
	if s.failed[wb] == why {
		return
	}
	s.failed[wb] = why
	s.o.Logf("hub slices: %s of workbench %d not rebuilt (%s); the last record stays", s.Kind(), wb, why)
}

func (s *orchestratorSource) record(ctx context.Context, wb int64) ([]byte, error) {
	if s.what == orchestratorSetupRecord {
		rec, err := orchestrator.Setup(ctx, s.d, wb, s.o.Logf)
		if err != nil {
			return nil, err //nolint:wrapcheck // names the workbench
		}
		return wire.Marshal(boundSetup(rec)) //nolint:wrapcheck // a plain encode
	}
	all, err := s.feed(ctx, s.d, wb, s.o.Now().Add(-orchestratorWindow))
	if err != nil {
		return nil, err
	}
	// An allowlist: an entry kind the record does not name (a future one)
	// never reaches it.
	entries := []orchestrator.Entry{}
	for _, e := range all {
		if e.Kind == orchestrator.EntryWatchman || e.Kind == orchestrator.EntryMerge {
			entries = append(entries, e)
		}
	}
	return encodeOrchestrator(orchestratorPayload{WorkbenchID: wb, Entries: entries}, s.Kind())
}

// MaxSetupLimits and MaxSetupLimitPattern bound the owner's own limits a
// setup record carries: the list is workspace-wide and grows without end.
const (
	MaxSetupLimits       = 200
	MaxSetupLimitPattern = 512
)

// orchestratorSetup is the setup record: orchestrator.Setup's record, with
// limits_truncated set when the limits list was bounded.
type orchestratorSetup struct {
	orchestrator.SetupRecord
	LimitsTruncated bool `json:"limits_truncated,omitempty"`
}

// boundSetup keeps the first MaxSetupLimits limits (by id) and cuts each
// pattern to MaxSetupLimitPattern bytes.
func boundSetup(rec orchestrator.SetupRecord) orchestratorSetup {
	out := orchestratorSetup{SetupRecord: rec}
	limits := rec.Watchman.Limits
	if len(limits) > MaxSetupLimits {
		limits, out.LimitsTruncated = limits[:MaxSetupLimits], true
	}
	bounded := make([]orchestrator.SetupLimit, len(limits))
	for i, l := range limits {
		if len(l.Pattern) > MaxSetupLimitPattern {
			l.Pattern, out.LimitsTruncated = chatengine.ClipBytes(l.Pattern, MaxSetupLimitPattern), true
		}
		bounded[i] = l
	}
	out.Watchman.Limits = bounded
	return out
}

// orchestratorPayload is an orchestrator_feed record.
type orchestratorPayload struct {
	WorkbenchID int64                `json:"workbench_id"`
	Entries     []orchestrator.Entry `json:"entries"`
	// More: older entries were left out to fit the cap.
	More bool `json:"more,omitempty"`
}

// encodeOrchestrator fits p under MaxOrchestratorBytes: the oldest entries
// go first (a merge waiting for the owner and the newest entry stay; the
// "more" marker counted), then the oldest items of the largest Watchman day
// group are left out.
func encodeOrchestrator(p orchestratorPayload, kind hubslices.Kind) ([]byte, error) {
	b, err := wire.Marshal(p)
	if err != nil || len(b) <= MaxOrchestratorBytes {
		return b, err //nolint:wrapcheck // a plain encode
	}
	sz, err := sizes(p.Entries)
	if err != nil {
		return nil, err
	}
	marked := p
	marked.More = true
	mb, err := wire.Marshal(marked)
	if err != nil {
		return nil, err //nolint:wrapcheck // a plain encode
	}
	over := len(mb) - MaxOrchestratorBytes
	keep := make([]orchestrator.Entry, 0, len(p.Entries))
	last := len(p.Entries) - 1
	for i, e := range p.Entries {
		if over > 0 && i < last && e.Kind != orchestrator.EntryMerge {
			over -= sz[i] + 1
			p.More = true
			continue
		}
		keep = append(keep, e)
	}
	p.Entries = keep
	for {
		b, err := wire.Marshal(p)
		if err != nil || len(b) <= MaxOrchestratorBytes {
			return b, err //nolint:wrapcheck // a plain encode
		}
		over := len(b) - MaxOrchestratorBytes
		if !p.More {
			p.More = true // the marker before the cut it announces
			continue
		}
		cut, err := trimLargestGroup(p.Entries, over)
		if err != nil {
			return nil, err
		}
		if !cut {
			return nil, fmt.Errorf("the %s record of workbench %d is %d bytes: %w", kind, p.WorkbenchID, len(b), errNothingToCut)
		}
	}
}

// trimLargestGroup leaves out the oldest items of the Watchman day group
// with the most items, enough of them to free over bytes; the newest item
// stays. False when no group has two items.
func trimLargestGroup(entries []orchestrator.Entry, over int) (bool, error) {
	best := -1
	for i, e := range entries {
		if e.Watchman != nil && len(e.Watchman.Items) > 1 && (best < 0 || len(e.Watchman.Items) > len(entries[best].Watchman.Items)) {
			best = i
		}
	}
	if best < 0 {
		return false, nil
	}
	items := entries[best].Watchman.Items
	n, freed := 0, 0
	for n < len(items)-1 && freed < over {
		b, err := wire.Marshal(items[n])
		if err != nil {
			return false, err //nolint:wrapcheck // a plain encode
		}
		freed += len(b) + 1
		n++
	}
	w := *entries[best].Watchman
	w.Items = items[n:]
	entries[best].Watchman = &w
	return true, nil
}
