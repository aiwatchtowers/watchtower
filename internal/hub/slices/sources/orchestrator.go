package sources

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"watchtower/internal/chatengine"
	"watchtower/internal/db"
	"watchtower/internal/fsutil"
	"watchtower/internal/hub/logreason"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/wire"
	"watchtower/internal/orchestrator"
	"watchtower/internal/tools"
)

// The orchestrator slices (Watchman orchestrator spec §6.6): the phone's
// read model of each published workbench's orchestrator. orchestrator_feed
// (the Watchman's log and the merge cards) and orchestrator_setup go out
// under workbench_only too; orchestrator_chat (the owner's chat, the
// actions, the coach, the Now card) only under allowed, and only while a
// linked phone holds the chat grant.

// MaxOrchestratorBytes caps one orchestrator_feed or orchestrator_chat
// record, as a chat_feed record is capped.
const MaxOrchestratorBytes = MaxChatFeedBytes

// orchestratorWindow is how far back the feed and the chat records reach;
// open state (merges waiting, open coach proposals) shows whatever its age.
const orchestratorWindow = 14 * 24 * time.Hour

// OrchestratorOptions feeds the three orchestrator sources.
type OrchestratorOptions struct {
	// Grant says whether a linked phone holds the chat grant; the chat
	// record exists only while it does. Unused by the feed and the setup.
	Grant ChatGrant
	// Paused says the background AI is off (the Now card is not rebuilt).
	Paused func() bool
	// LockPath is conversation conv's turn lock (chatstore.TurnLockPathFor);
	// a held one is a running turn.
	LockPath func(conv int64) (string, error)
	Now      func() time.Time
	Logf     func(string, ...any)
}

type orchestratorRecord int

const (
	orchestratorFeedRecord orchestratorRecord = iota
	orchestratorChatRecord
	orchestratorSetupRecord
)

// orchestratorSource is one of the three orchestrator kinds.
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

// OrchestratorChat is the orchestrator_chat source: per workbench, the
// owner's chat with the orchestrator, its actions, the coach and the Now
// card — while a phone holds the chat grant.
func OrchestratorChat(d *db.DB, o OrchestratorOptions) hubslices.Source {
	return newOrchestratorSource(d, o, orchestratorChatRecord)
}

// OrchestratorSetup is the orchestrator_setup source: per workbench, the
// JSON the tower command orchestrator.setup answers.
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
	switch s.what {
	case orchestratorChatRecord:
		return hubslices.KindOrchestratorChat
	case orchestratorSetupRecord:
		return hubslices.KindOrchestratorSetup
	default:
		return hubslices.KindOrchestratorFeed
	}
}

func (s *orchestratorSource) Items(ctx context.Context) ([]hubslices.Item, error) {
	if s.what == orchestratorChatRecord {
		if s.o.Grant == nil {
			return nil, nil
		}
		ok, err := s.o.Grant()
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, nil
		}
	}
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
	allow := map[orchestrator.EntryKind]bool{orchestrator.EntryWatchman: true, orchestrator.EntryMerge: true}
	if s.what == orchestratorChatRecord {
		allow = map[orchestrator.EntryKind]bool{orchestrator.EntryMessage: true, orchestrator.EntryAction: true, orchestrator.EntryCoach: true}
	}
	entries := []orchestratorEntry{}
	for _, e := range all {
		if !allow[e.Kind] {
			continue
		}
		out := orchestratorEntry{Entry: e}
		if e.Action != nil {
			out.Action = &orchestratorActionEntry{ActionEntry: e.Action}
			if e.Action.Status == "pending" {
				out.Action.ArgsSHA256 = tools.ArgsSHA256(e.Action.ArgsJSON)
			}
		}
		entries = append(entries, out)
	}
	p := orchestratorPayload{WorkbenchID: wb, Entries: entries}
	if s.what == orchestratorChatRecord {
		if err := s.chatFields(ctx, wb, &p); err != nil {
			return nil, err
		}
	}
	return encodeOrchestrator(p, s.Kind())
}

// MaxSetupLimits and MaxSetupLimitPattern bound the owner's own limits a
// setup record carries: the list is workspace-wide and grows without end.
const (
	MaxSetupLimits       = 200
	MaxSetupLimitPattern = 512
)

// orchestratorSetup is the setup record: the command's JSON, with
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

// OrchestratorTurnWatch is what moves an orchestrator_chat record with no
// commit, for the chat timer: each orchestrator conversation with its turn
// lock's state (a turn killed with kill -9 frees its lock and writes
// nothing) and the Paused value. A lock that cannot be probed keeps the
// state last seen for its conversation ("unknown" for one never seen, so a
// later free probe still moves the signature and clears a stale running
// turn); the other conversations still move. The chat timer alone reads it.
type OrchestratorTurnWatch struct {
	d    *db.DB
	o    OrchestratorOptions
	held map[int64]string // each conversation's last state: "true", "false" or "unknown"
}

// NewOrchestratorTurnWatch watches the orchestrator conversations of d.
func NewOrchestratorTurnWatch(d *db.DB, o OrchestratorOptions) *OrchestratorTurnWatch {
	return &OrchestratorTurnWatch{d: d, o: o}
}

// Read is the signature now. A failed conversation list is an error: the
// timer keeps the last signature and tries again on its next tick.
func (w *OrchestratorTurnWatch) Read(ctx context.Context) (string, error) {
	paused := w.o.Paused != nil && w.o.Paused()
	var convs []int64
	if err := readTx(ctx, w.d, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id FROM chat_conversations WHERE context_type = ? ORDER BY id`, db.OrchestratorContextType)
		if err != nil {
			return fmt.Errorf("listing the orchestrator chats: %w", err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return fmt.Errorf("reading an orchestrator chat: %w", err)
			}
			convs = append(convs, id)
		}
		return rows.Err() //nolint:wrapcheck // the rows' own error
	}); err != nil {
		return "", err
	}
	held := make(map[int64]string, len(convs))
	out := make([]string, len(convs))
	for i, conv := range convs {
		var state string
		if h, err := w.probe(conv); err == nil {
			state = strconv.FormatBool(h)
		} else if last, ok := w.held[conv]; ok {
			state = last
		} else {
			state = "unknown"
		}
		held[conv] = state
		out[i] = fmt.Sprintf("%d:%s", conv, state)
	}
	w.held = held
	return fmt.Sprint(paused, out), nil
}

// probe reads conv's turn lock (free with no LockPath).
func (w *OrchestratorTurnWatch) probe(conv int64) (bool, error) {
	if w.o.LockPath == nil {
		return false, nil
	}
	path, err := w.o.LockPath(conv)
	if err != nil {
		return false, err
	}
	return fsutil.ProbeLockFile(path) //nolint:wrapcheck // names the file
}

// chatFields fills the chat record's conversation, running turn and Now card.
func (s *orchestratorSource) chatFields(ctx context.Context, wb int64, p *orchestratorPayload) error {
	conv, err := orchestrator.ChatOf(ctx, s.d, wb)
	if err != nil {
		return err //nolint:wrapcheck // names the workbench
	}
	running := false
	if conv != 0 && s.o.LockPath != nil {
		path, err := s.o.LockPath(conv)
		if err != nil {
			return err
		}
		if running, err = fsutil.ProbeLockFile(path); err != nil {
			return err //nolint:wrapcheck // names the file
		}
	}
	now, _, err := s.d.GetOrchestratorNow(ctx, wb)
	if err != nil {
		return err //nolint:wrapcheck // names the workbench
	}
	stale, err := orchestrator.NowStale(ctx, s.d, wb, now.BuiltAt)
	if err != nil {
		return err //nolint:wrapcheck // names the workbench
	}
	paused := s.o.Paused != nil && s.o.Paused()
	p.ConversationID, p.TurnRunning = &conv, &running
	p.Now = &orchestratorNow{Body: now.Body, Trigger: now.Trigger, BuiltAt: now.BuiltAt, Error: now.Error,
		Paused: paused, Stale: stale}
	return nil
}

// orchestratorPayload is an orchestrator_feed or orchestrator_chat record;
// the chat-only fields stay out of a feed record.
type orchestratorPayload struct {
	WorkbenchID    int64               `json:"workbench_id"`
	ConversationID *int64              `json:"conversation_id,omitempty"`
	TurnRunning    *bool               `json:"turn_running,omitempty"`
	Now            *orchestratorNow    `json:"now,omitempty"`
	Entries        []orchestratorEntry `json:"entries"`
	// More: older entries were left out to fit the cap.
	More bool `json:"more,omitempty"`
}

type orchestratorNow struct {
	Body string `json:"body"`
	// Trigger is the event the paragraph was built after (the card's
	// "Now · 14:02, after #5 finished").
	Trigger string `json:"trigger"`
	BuiltAt string `json:"built_at"`
	Error   string `json:"error"`
	Paused  bool   `json:"paused"`
	// Stale: an event of the feed at or after BuiltAt (the Mac's rule).
	Stale bool `json:"stale"`
}

// orchestratorEntry is a feed entry with args_sha256 inside a pending action.
type orchestratorEntry struct {
	orchestrator.Entry
	Action *orchestratorActionEntry `json:"action,omitempty"`
}

type orchestratorActionEntry struct {
	*orchestrator.ActionEntry
	// ArgsSHA256 is a pending action's, the Confirm card's answer.
	ArgsSHA256 string `json:"args_sha256,omitempty"`
}

// kept: an entry the cap never drops — a pending Confirm card or a merge
// waiting for the owner.
func (e orchestratorEntry) kept() bool {
	return e.Kind == orchestrator.EntryMerge || (e.Action != nil && e.Action.Status == "pending")
}

// encodeOrchestrator fits p under MaxOrchestratorBytes: the oldest entries
// go first (the kept ones and the newest stay; the "more" marker counted),
// then the largest message text is cut or the oldest items of the largest
// Watchman day group are left out.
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
	keep := make([]orchestratorEntry, 0, len(p.Entries))
	last := len(p.Entries) - 1
	for i, e := range p.Entries {
		if over > 0 && i < last && !e.kept() {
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
		if shrinkLargestMessage(p.Entries, over) {
			continue
		}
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
func trimLargestGroup(entries []orchestratorEntry, over int) (bool, error) {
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

// shrinkLargestMessage cuts the longest message text by over bytes; false
// when no message has text left.
func shrinkLargestMessage(entries []orchestratorEntry, over int) bool {
	best := -1
	for i, e := range entries {
		if e.Message != nil && e.Message.Text != "" && (best < 0 || len(e.Message.Text) > len(entries[best].Message.Text)) {
			best = i
		}
	}
	if best < 0 {
		return false
	}
	m := *entries[best].Message
	m.Text = chatengine.ClipBytes(m.Text, max(len(m.Text)-over, 0))
	entries[best].Message = &m
	return true
}
