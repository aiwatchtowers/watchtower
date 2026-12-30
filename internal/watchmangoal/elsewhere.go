package watchmangoal

import (
	"context"

	"watchtower/internal/db"
)

// ElsewhereTarget is a group of tasks that the goal's sessions work on under
// another target (spec 2026-12-29-watchman-manager-design §5.1, D26). The
// rules, and who else writes targets.parent_id, are in
// internal/db/watchman_elsewhere.go.
type ElsewhereTarget struct {
	TargetID   int64  `json:"target_id"`
	Title      string `json:"title"`
	OpenLeaves int    `json:"open_leaves"`
	// Clean: Watchman may put the group under the goal without asking.
	Clean bool `json:"clean"`
}

// Elsewhere is the groups of tasks that the sessions of goalTargetID's tree
// are bound to outside its subtree: at most db.MaxWatchmanGroups, most open
// tasks first; empty, never nil, without one.
func Elsewhere(ctx context.Context, q db.Querier, goalTargetID int64) ([]ElsewhereTarget, error) {
	groups, err := db.WatchmanGroups(ctx, q, goalTargetID)
	if err != nil {
		return nil, err //nolint:wrapcheck // names the goal
	}
	out := make([]ElsewhereTarget, 0, db.MaxWatchmanGroups)
	for _, g := range db.NamedWatchmanGroups(groups) {
		out = append(out, ElsewhereTarget{TargetID: g.ID, Title: g.Title, OpenLeaves: g.OpenLeaves, Clean: g.Clean})
	}
	return out, nil
}

// GroupUnsettled is the first group that new tasks of the goal wait for
// outside its start turn: one Watchman can move, or whose move card waits for
// the owner. The start turn waits for every group with no card yet as well
// (db.WatchmanGroupHolds, which create_targets asks).
func GroupUnsettled(ctx context.Context, q db.Querier, goalTargetID int64) (groupID int64, unsettled bool, err error) {
	g, err := db.WatchmanGroupHolds(ctx, q, goalTargetID, false)
	if err != nil || g == nil {
		return 0, false, err //nolint:wrapcheck // names the goal
	}
	return g.ID, true, nil
}

func (s snapshot) elsewhere(ctx context.Context, p *Progress) (err error) {
	if s.root == 0 {
		return nil
	}
	p.Elsewhere, err = Elsewhere(ctx, s.tx, s.root)
	return err
}
