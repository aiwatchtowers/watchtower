package sources

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"watchtower/internal/chatengine"
	"watchtower/internal/db"
	"watchtower/internal/fsutil"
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
	return &orchestratorSource{d: d, o: o, what: what, feed: orchestrator.Feed}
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
			return nil, err
		}
		items = append(items, hubslices.Item{ID: fmt.Sprint(r.id), Payload: b})
	}
	return items, nil
}

func (s *orchestratorSource) record(ctx context.Context, wb int64) ([]byte, error) {
	if s.what == orchestratorSetupRecord {
		rec, err := orchestrator.Setup(ctx, s.d, wb, s.o.Logf)
		if err != nil {
			return nil, err //nolint:wrapcheck // names the workbench
		}
		return wire.Marshal(rec) //nolint:wrapcheck // a plain encode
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
	paused := s.o.Paused != nil && s.o.Paused()
	p.ConversationID, p.TurnRunning = &conv, &running
	p.Now = &orchestratorNow{Body: now.Body, BuiltAt: now.BuiltAt, Error: now.Error, Paused: paused}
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
	Body    string `json:"body"`
	BuiltAt string `json:"built_at"`
	Error   string `json:"error"`
	Paused  bool   `json:"paused"`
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
// go first (the kept ones and the newest stay), then the largest message
// text is cut.
func encodeOrchestrator(p orchestratorPayload, kind hubslices.Kind) ([]byte, error) {
	b, err := wire.Marshal(p)
	if err != nil || len(b) <= MaxOrchestratorBytes {
		return b, err //nolint:wrapcheck // a plain encode
	}
	sz, err := sizes(p.Entries)
	if err != nil {
		return nil, err
	}
	over := len(b) - MaxOrchestratorBytes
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
		if !shrinkLargestMessage(p.Entries, len(b)-MaxOrchestratorBytes) {
			return nil, fmt.Errorf("the %s record of workbench %d is %d bytes with nothing left to cut", kind, p.WorkbenchID, len(b))
		}
	}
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
