package sources

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"watchtower/internal/chatengine"
	"watchtower/internal/db"
	"watchtower/internal/hub/secure"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/wire"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmangoal"
)

// Caps of what the judge writes about a criterion; the goal and the
// criteria have their own limits where they are stored.
const (
	watchmanWhyLimit      = 600
	watchmanEvidenceMax   = 12
	watchmanEvidenceLimit = 300
	// watchmanDecisionsMax is how many of the goal's newest decision lines
	// carry their item's state (the chat shows the lines from tune_feed).
	watchmanDecisionsMax = 40
	// watchmanBytesPerGrapheme bounds a clipped text in bytes too: one
	// grapheme can be many code points (a family emoji is 25 bytes).
	watchmanBytesPerGrapheme = 4
)

// watchmanRecordBudget is the most a record may be: the envelope cap less
// room for the envelope's own fields, as inboxRecordBudget.
const watchmanRecordBudget = secure.MaxEnvelopeBytes - 4096

// clipWatchman clips a text to limit graphemes and limit*4 bytes.
func clipWatchman(s string, limit int) string {
	s, _ = clipText(s, limit)
	return chatengine.ClipBytes(s, limit*watchmanBytesPerGrapheme)
}

type watchmanSessionSource struct {
	d        *db.DB
	sessions *TerminalSessionSource
	o        WatchmanSessionOptions
	now      nowCache
	// progress is what the last build gave; like now, it has no lock.
	progress map[watchmangoal.ProgressKey]loadedProgress
	// journalFailing is whether the last journals read failed, so a failure
	// is logged once.
	journalFailing bool
	settings       func(db.Querier, int64) (db.WatchmanSettings, error)
	load           func(context.Context, *db.DB, watchmangoal.ProgressKey, time.Time, watchmangoal.ActivityFunc) (watchmangoal.Progress, error)
	journals       func(context.Context, *db.DB, []int64, time.Time) (map[int64][]watchmangoal.TimelineEvent, error)
}

// WatchmanSessionOptions is what the progress reads beside the database.
type WatchmanSessionOptions struct {
	// Activity (nil = every Now is empty) is read only while Active (nil =
	// always) holds, within nowCache's bounds. The slice redacts it.
	Activity watchmangoal.ActivityFunc
	Active   func() bool
	Now      func() time.Time // nil = time.Now
	// Location is the owner's day; nil = Now's.
	Location *time.Location
}

// WatchmanSession is the watchman_session slice: one record per unfinished
// session of the terminal_session window, handed to Watchman or not — the
// hand-over sheet needs the target and the goal's revision of a session
// that is not.
func WatchmanSession(d *db.DB, sessions *TerminalSessionSource, o WatchmanSessionOptions) hubslices.Source {
	if o.Now == nil {
		o.Now = time.Now
	}
	return &watchmanSessionSource{d: d, sessions: sessions, o: o, settings: db.WatchmanEffectiveSettings, load: watchmangoal.LoadProgressOf, journals: watchmangoal.LoadJournals}
}

func (s *watchmanSessionSource) Kind() hubslices.Kind { return hubslices.KindWatchmanSession }

// watchmanSessionPayload is the record. TargetID (0 = none) and the goal's
// revision (0 without a goal) go back in watchman_hand_over.
type watchmanSessionPayload struct {
	SessionID int64      `json:"session_id"`
	TargetID  int64      `json:"target_id"`
	Armed     bool       `json:"armed"`
	Since     *wire.Time `json:"since,omitempty"`
	ArmedBy   string     `json:"armed_by,omitempty"`
	// ArmedTargetID is the armed target a session with no arming row of its
	// own is armed through: Take back does not apply to it.
	ArmedTargetID int64 `json:"armed_target_id,omitempty"`
	// Instruction is the session's own, which the phone edits whole.
	Instruction string          `json:"instruction,omitempty"`
	Goal        *watchmanGoal   `json:"goal,omitempty"`
	Merging     watchmanMerging `json:"merging"`
	// Reviews is who approves by document type (design, spec, plan), and
	// ReviewsHint where the pre-fill of the unset ones comes from ("" = none
	// is unset).
	Reviews     map[string]watchmanReview `json:"reviews"`
	ReviewsHint string                    `json:"reviews_hint"`
	// Progress is absent for a session that has no target and is not armed,
	// and when it cannot be read.
	Progress *watchmanProgress `json:"progress,omitempty"`
	// Journal is "Journal for this session": today's Watchman decisions on
	// this session's own items, newest first. Progress's timeline is the
	// goal's, shared with the other sessions under it. A read journal is a
	// list, [] when there is nothing today; the field is absent when it was
	// not read (no progress, or the read failed), so the phone can tell
	// "unavailable" from "nothing yet" (omitzero keeps an empty non-nil list).
	Journal []watchmanEvent `json:"journal,omitzero"`

	workbenchID int64
}

type watchmanGoal struct {
	TargetID int64  `json:"target_id"`
	Text     string `json:"text"`
	Revision int    `json:"revision"`
	// ReachedAt is set from the goal's end until the next edit of the goal.
	ReachedAt *wire.Time          `json:"reached_at,omitempty"`
	Criteria  []watchmanCriterion `json:"criteria"`
	// DraftedFrom is the target the goal was drafted from, absent when typed.
	DraftedFrom int64 `json:"drafted_from,omitempty"`
	// Decisions are the goal's newest decision lines, newest first.
	Decisions []watchmanDecision `json:"decisions"`
}

type watchmanCriterion struct {
	ID       int64                   `json:"id"`
	Text     string                  `json:"text"`
	Verdict  string                  `json:"verdict"`
	Why      string                  `json:"why"`
	Evidence []watchmangoal.Evidence `json:"evidence"`
	// History is the criterion's rows, oldest first (watchmangoal.HistoryTx).
	History []watchmanCriterionEvent `json:"history"`
}

type watchmanCriterionEvent struct {
	At          wire.Time `json:"at"`
	Verdict     string    `json:"verdict"`
	Why         string    `json:"why"`
	By          string    `json:"by"` // judge | owner_edit
	DraftedFrom int64     `json:"drafted_from,omitempty"`
}

// watchmanDecision is a decision line of the goal's chat and its item's
// state: Feedback "" (new), "ok" or "corrected"; Judgeable says OK and
// Correct… apply (watchman_feedback).
type watchmanDecision struct {
	ItemID       int64     `json:"item_id"`
	MessageID    int64     `json:"message_id"`
	SessionID    int64     `json:"session_id"`
	Kind         string    `json:"kind"`
	Outcome      string    `json:"outcome"`
	Question     string    `json:"question"`
	Choice       string    `json:"choice"`
	DecidedAt    wire.Time `json:"decided_at"`
	Feedback     string    `json:"feedback"`
	FeedbackText string    `json:"feedback_text"`
	Judgeable    bool      `json:"judgeable"`
	// CorrectionSentAt is when the Mac sent the correction to a session
	// (typed into it, or a new one started with it); absent until then.
	CorrectionSentAt *wire.Time `json:"correction_sent_at,omitempty"`
}

// watchmanMerging is the project's auto_merge: Source is "project" for its
// own setting, "default" otherwise.
type watchmanMerging struct {
	Value  string `json:"value"`
	Source string `json:"source"`
}

// watchmanReview is one document type's choice, Source as for merging;
// PreFill is what the hand-over sheet shows.
type watchmanReview struct {
	Value   string `json:"value"`
	Source  string `json:"source"`
	PreFill string `json:"pre_fill"`
}

func watchmanReviews(s db.WatchmanSettings) map[string]watchmanReview {
	out := make(map[string]watchmanReview, len(db.WatchmanReviewKeys))
	for doc, key := range db.WatchmanReviewKeys {
		v := s.Values[key]
		out[doc] = watchmanReview{Value: v.Value, Source: v.Source, PreFill: s.ReviewPreFill[key]}
	}
	return out
}

func (s *watchmanSessionSource) Items(ctx context.Context) ([]hubslices.Item, error) {
	var records []watchmanSessionPayload
	err := readTx(ctx, s.d, func(tx *sql.Tx) error {
		published, err := s.sessions.published(ctx, tx)
		if err != nil || len(published) == 0 {
			return err
		}
		armings, err := db.WatchmanSessionArmings(ctx, tx)
		if err != nil {
			return err
		}
		goals := map[int64]*watchmanGoal{}
		settings := map[int64]db.WatchmanSettings{}
		for _, p := range published {
			if p.finished {
				continue
			}
			out := watchmanSessionPayload{SessionID: p.id, workbenchID: p.workbenchID}
			if out.Instruction, err = db.WatchmanInstructionText(tx, "session", p.id); err != nil {
				return err
			}
			if a, ok := armings[p.id]; ok {
				out.Armed, out.Since, out.ArmedBy, out.ArmedTargetID = true, &wire.Time{Time: a.ArmedAt}, a.ArmedBy, a.TargetID
			}
			if p.targetID != nil {
				out.TargetID = *p.targetID
				shown, err := watchmangoal.ShownGoalTarget(tx, out.TargetID)
				if err != nil {
					return err
				}
				if _, ok := goals[shown]; !ok {
					if goals[shown], err = readWatchmanGoal(ctx, tx, shown); err != nil {
						return err
					}
				}
				out.Goal = goals[shown]
			}
			set, ok := settings[p.workbenchID]
			if !ok {
				if set, err = s.settings(tx, p.workbenchID); err != nil {
					return err
				}
				settings[p.workbenchID] = set
			}
			v := set.Values["auto_merge"]
			out.Merging = watchmanMerging{Value: v.Value, Source: v.Source}
			out.Reviews, out.ReviewsHint = watchmanReviews(set), set.ReviewPreFillHint
			records = append(records, out)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("hub slices: watchman_session: %w", err)
	}
	// After the transaction: the progress opens its own on the same
	// connection, and reads files.
	if err := s.addProgress(ctx, records); err != nil {
		return nil, fmt.Errorf("hub slices: watchman_session: %w", err)
	}
	items := make([]hubslices.Item, 0, len(records))
	for _, r := range records {
		b, err := encodeWatchmanSession(r)
		if err != nil {
			return nil, fmt.Errorf("hub slices: watchman_session: %w", err)
		}
		items = append(items, hubslices.Item{ID: strconv.FormatInt(r.SessionID, 10), Payload: b})
	}
	return items, nil
}

// readWatchmanGoal is target's goal; nil when it has none.
func readWatchmanGoal(ctx context.Context, tx *sql.Tx, target int64) (*watchmanGoal, error) {
	g, err := watchmangoal.GetTx(ctx, tx, target)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	history, drafted, err := watchmangoal.HistoryTx(ctx, tx, target)
	if err != nil {
		return nil, err
	}
	decisions, err := watchmangoal.DecisionsTx(ctx, tx, target, watchmanDecisionsMax)
	if err != nil {
		return nil, err
	}
	out := &watchmanGoal{TargetID: target, Text: g.Goal, Revision: g.Revision, Criteria: make([]watchmanCriterion, 0, len(g.Criteria)),
		DraftedFrom: drafted, Decisions: make([]watchmanDecision, 0, len(decisions))}
	if g.ReachedAt != nil {
		out.ReachedAt = &wire.Time{Time: *g.ReachedAt}
	}
	for _, d := range decisions {
		w := watchmanDecision{ItemID: d.ItemID, MessageID: d.MessageID, SessionID: d.SessionID, Kind: d.Kind, Outcome: d.Outcome,
			DecidedAt: wire.Time{Time: d.DecidedAt}, Feedback: d.Feedback, Judgeable: d.Judgeable}
		// Redacted as the chat's decision line is (watchmanact.decisionLine).
		w.Question = clipWatchman(watchman.Redact(d.Question), watchmanEvidenceLimit)
		w.Choice = clipWatchman(watchman.Redact(d.Choice), watchmanEvidenceLimit)
		w.FeedbackText = clipWatchman(d.Text, watchmanWhyLimit)
		if d.CorrectionSentAt != nil {
			w.CorrectionSentAt = &wire.Time{Time: *d.CorrectionSentAt}
		}
		out.Decisions = append(out.Decisions, w)
	}
	for _, c := range g.Criteria {
		why := clipWatchman(c.Why, watchmanWhyLimit)
		kept, _ := clipList(c.Evidence, watchmanEvidenceMax)
		evidence := make([]watchmangoal.Evidence, 0, len(kept))
		for _, e := range kept {
			e.Ref = clipWatchman(e.Ref, watchmanEvidenceLimit)
			e.Label = clipWatchman(e.Label, watchmanEvidenceLimit)
			evidence = append(evidence, e)
		}
		events := make([]watchmanCriterionEvent, 0, len(history[c.ID]))
		for _, e := range history[c.ID] {
			ev := watchmanCriterionEvent{At: wire.Time{Time: e.At}, Verdict: e.Verdict, By: e.By, DraftedFrom: e.DraftedFrom}
			ev.Why = clipWatchman(e.Why, watchmanWhyLimit)
			events = append(events, ev)
		}
		out.Criteria = append(out.Criteria, watchmanCriterion{ID: c.ID, Text: c.Text, Verdict: c.Verdict, Why: why, Evidence: evidence,
			History: events})
	}
	return out, nil
}

// encodeWatchmanSession encodes r within watchmanRecordBudget. Over it, on a
// copy of the goal (records share it): History loses its middle events one at
// a time from the longest (the first and the newest stay), then the oldest
// decisions go, then the evidence of the criterion that has the most; last,
// the progress and the journal (the phone says they are unavailable). A record
// that still does not fit is an error, never one over the budget.
func encodeWatchmanSession(r watchmanSessionPayload) ([]byte, error) {
	b, err := wire.Marshal(r)
	if err != nil || len(b) <= watchmanRecordBudget {
		return b, err
	}
	if r.Goal != nil {
		g := *r.Goal
		g.Criteria = slices.Clone(g.Criteria)
		g.Decisions = slices.Clone(g.Decisions)
		for i := range g.Criteria {
			g.Criteria[i].History = slices.Clone(g.Criteria[i].History)
		}
		r.Goal = &g
	}
	for {
		b, err := wire.Marshal(r)
		if err != nil || len(b) <= watchmanRecordBudget {
			return b, err
		}
		if !shrinkWatchman(&r) {
			return nil, fmt.Errorf("the record of session %d is %d bytes with nothing left to cut", r.SessionID, len(b))
		}
	}
}

// shrinkWatchman makes one cut of encodeWatchmanSession; false when none is
// left.
func shrinkWatchman(r *watchmanSessionPayload) bool {
	if g := r.Goal; g != nil {
		longest := -1
		for i, c := range g.Criteria {
			if len(c.History) > 2 && (longest < 0 || len(c.History) > len(g.Criteria[longest].History)) {
				longest = i
			}
		}
		if longest >= 0 {
			h := g.Criteria[longest].History
			g.Criteria[longest].History = slices.Delete(h, 1, 2)
			return true
		}
		if len(g.Decisions) > 1 {
			g.Decisions = g.Decisions[:len(g.Decisions)-1]
			return true
		}
		most := -1
		for i, c := range g.Criteria {
			if len(c.Evidence) > 0 && (most < 0 || len(c.Evidence) > len(g.Criteria[most].Evidence)) {
				most = i
			}
		}
		if most >= 0 {
			g.Criteria[most].Evidence = []watchmangoal.Evidence{}
			return true
		}
	}
	if r.Progress != nil || r.Journal != nil {
		r.Progress, r.Journal = nil, nil
		return true
	}
	return false
}
