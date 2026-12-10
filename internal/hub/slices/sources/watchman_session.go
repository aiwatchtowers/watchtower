package sources

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"

	"watchtower/internal/db"
	hubslices "watchtower/internal/hub/slices"
	"watchtower/internal/hub/wire"
	"watchtower/internal/watchmangoal"
)

// Caps of what the judge writes about a criterion; the goal and the
// criteria have their own limits where they are stored.
const (
	watchmanWhyLimit      = 600
	watchmanEvidenceMax   = 12
	watchmanEvidenceLimit = 300
)

type watchmanSessionSource struct {
	d        *db.DB
	sessions *TerminalSessionSource
	o        WatchmanSessionOptions
	now      nowCache
	// progress is what the last build gave; like now, it has no lock.
	progress map[watchmangoal.ProgressKey]loadedProgress
	load     func(context.Context, *db.DB, watchmangoal.ProgressKey, time.Time, watchmangoal.ActivityFunc) (watchmangoal.Progress, error)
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
	return &watchmanSessionSource{d: d, sessions: sessions, o: o, load: watchmangoal.LoadProgressOf}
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
	// Progress is absent for a session that has no target and is not armed,
	// and when it cannot be read.
	Progress *watchmanProgress `json:"progress,omitempty"`

	workbenchID int64
}

type watchmanGoal struct {
	TargetID int64  `json:"target_id"`
	Text     string `json:"text"`
	Revision int    `json:"revision"`
	// ReachedAt is set from the goal's end until the next edit of the goal.
	ReachedAt *wire.Time          `json:"reached_at,omitempty"`
	Criteria  []watchmanCriterion `json:"criteria"`
}

type watchmanCriterion struct {
	ID       int64                   `json:"id"`
	Text     string                  `json:"text"`
	Verdict  string                  `json:"verdict"`
	Why      string                  `json:"why"`
	Evidence []watchmangoal.Evidence `json:"evidence"`
}

// watchmanMerging is the project's auto_merge: Source is "project" for its
// own setting, "default" otherwise.
type watchmanMerging struct {
	Value  string `json:"value"`
	Source string `json:"source"`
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
		merging := map[int64]watchmanMerging{}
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
				shown, err := shownGoalTarget(tx, out.TargetID)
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
			if _, ok := merging[p.workbenchID]; !ok {
				settings, err := db.WatchmanEffectiveSettings(tx, p.workbenchID)
				if err != nil {
					return err
				}
				v := settings.Values["auto_merge"]
				merging[p.workbenchID] = watchmanMerging{Value: v.Value, Source: v.Source}
			}
			out.Merging = merging[p.workbenchID]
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
		b, err := wire.Marshal(r)
		if err != nil {
			return nil, fmt.Errorf("hub slices: watchman_session: %w", err)
		}
		items = append(items, hubslices.Item{ID: strconv.FormatInt(r.SessionID, 10), Payload: b})
	}
	return items, nil
}

// shownGoalTarget is the target whose goal the session's Watchman screen
// shows, the Mac's rule (WatchmanGoalQueries.shownGoalTarget): when an armed
// target on the way up from target covers it, the nearest target from target
// up that has a goal; otherwise target itself, where a hand-over writes. The
// walk stops at a target seen before, so a parent cycle ends it.
func shownGoalTarget(tx *sql.Tx, target int64) (int64, error) {
	var nearest int64
	covered := false
	seen := map[int64]bool{}
	for id := target; id != 0 && !seen[id]; {
		seen[id] = true
		var hasGoal, armed bool
		var parent sql.NullInt64
		err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM watchman_goals WHERE target_id = t.id),
				EXISTS (SELECT 1 FROM watchman_arming WHERE scope = 'target' AND ref_id = t.id), t.parent_id
			FROM targets t WHERE t.id = ?`, id).Scan(&hasGoal, &armed, &parent)
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return 0, fmt.Errorf("reading the goal above target %d: %w", target, err)
		}
		if nearest == 0 && hasGoal {
			nearest = id
		}
		covered = covered || armed
		id = parent.Int64
	}
	if covered && nearest != 0 {
		return nearest, nil
	}
	return target, nil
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
	out := &watchmanGoal{TargetID: target, Text: g.Goal, Revision: g.Revision, Criteria: make([]watchmanCriterion, 0, len(g.Criteria))}
	if g.ReachedAt != nil {
		out.ReachedAt = &wire.Time{Time: *g.ReachedAt}
	}
	for _, c := range g.Criteria {
		why, _ := clipText(c.Why, watchmanWhyLimit)
		kept, _ := clipList(c.Evidence, watchmanEvidenceMax)
		evidence := make([]watchmangoal.Evidence, 0, len(kept))
		for _, e := range kept {
			e.Ref, _ = clipText(e.Ref, watchmanEvidenceLimit)
			e.Label, _ = clipText(e.Label, watchmanEvidenceLimit)
			evidence = append(evidence, e)
		}
		out.Criteria = append(out.Criteria, watchmanCriterion{ID: c.ID, Text: c.Text, Verdict: c.Verdict, Why: why, Evidence: evidence})
	}
	return out, nil
}
