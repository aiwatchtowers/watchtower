package sources

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"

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
}

// WatchmanSession is the watchman_session slice: one record per unfinished
// session of the terminal_session window, handed to Watchman or not — the
// hand-over sheet needs the target and the goal's revision of a session
// that is not.
func WatchmanSession(d *db.DB, sessions *TerminalSessionSource) hubslices.Source {
	return &watchmanSessionSource{d: d, sessions: sessions}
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
	ArmedTargetID int64           `json:"armed_target_id,omitempty"`
	Goal          *watchmanGoal   `json:"goal,omitempty"`
	Merging       watchmanMerging `json:"merging"`
}

type watchmanGoal struct {
	TargetID int64               `json:"target_id"`
	Text     string              `json:"text"`
	Revision int                 `json:"revision"`
	Criteria []watchmanCriterion `json:"criteria"`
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
	var items []hubslices.Item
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
			out := watchmanSessionPayload{SessionID: p.id}
			if a, ok := armings[p.id]; ok {
				out.Armed, out.Since, out.ArmedBy, out.ArmedTargetID = true, &wire.Time{Time: a.ArmedAt}, a.ArmedBy, a.TargetID
			}
			if p.targetID != nil {
				out.TargetID = *p.targetID
				if _, ok := goals[out.TargetID]; !ok {
					if goals[out.TargetID], err = readWatchmanGoal(ctx, tx, out.TargetID); err != nil {
						return err
					}
				}
				out.Goal = goals[out.TargetID]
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
			b, err := wire.Marshal(out)
			if err != nil {
				return err
			}
			items = append(items, hubslices.Item{ID: strconv.FormatInt(p.id, 10), Payload: b})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("hub slices: watchman_session: %w", err)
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
	out := &watchmanGoal{TargetID: target, Text: g.Goal, Revision: g.Revision, Criteria: make([]watchmanCriterion, 0, len(g.Criteria))}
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
