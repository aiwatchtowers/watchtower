package watchmangoal

import (
	"fmt"
	"strings"
	"time"

	"watchtower/internal/db"
)

// maxTreeLines is how many sessions of the tree the prompt lists; the rest
// collapse into one "… N more" line.
const maxTreeLines = 30

const (
	emptyTreeLine   = "no sessions under this goal"
	treeUnknownNote = "session states unknown"
	treeTitleRunes  = 80
)

// renderTree is the tree's lines for the data block, in the tree's order,
// and the note to show beside them. The state is the database's, overlaid
// with what the session host runs: a session not running there is stopped
// unless it is finished or failed. A failed host
// read keeps the database's state and returns the note. The lines go into
// the JSON data block, which escapes < and >, so a title cannot close it.
func renderTree(tree []db.GoalTreeSession, running map[int64]bool, liveErr error, now time.Time) (lines []string, note string) {
	if liveErr != nil {
		note = treeUnknownNote
	}
	lines = []string{}
	if liveErr == nil { // sessions the host runs first, so the cut never hides one
		// A finished or failed session can keep its terminal open: not live.
		isLive := func(s db.GoalTreeSession) bool { return running[s.ID] && s.State != "finished" && s.State != "failed" }
		ordered := make([]db.GoalTreeSession, 0, len(tree))
		for _, s := range tree {
			if isLive(s) {
				ordered = append(ordered, s)
			}
		}
		for _, s := range tree {
			if !isLive(s) {
				ordered = append(ordered, s)
			}
		}
		tree = ordered
	}
	for i, s := range tree {
		if i == maxTreeLines {
			lines = append(lines, fmt.Sprintf("… %d more", len(tree)-maxTreeLines))
			break
		}
		state := s.State
		if liveErr == nil {
			state = liveState(s, running)
		}
		parts := []string{fmt.Sprintf("#%d [%s]", s.ID, state)}
		if s.ParentSessionID > 0 {
			parts[0] += fmt.Sprintf(" parent #%d", s.ParentSessionID)
		}
		if s.TargetID > 0 {
			parts = append(parts, fmt.Sprintf("target #%d", s.TargetID))
		}
		parts = append(parts, fmt.Sprintf("%q", flatTitle(s.Title)))
		if s.LastTurnAt.Valid && s.State != "starting" { // a starting row's stamp is the launch, not a turn
			parts = append(parts, "last turn "+ago(now.Sub(s.LastTurnAt.Time)))
		}
		lines = append(lines, strings.Join(parts, " · "))
	}
	if len(lines) == 0 {
		lines = append(lines, emptyTreeLine)
	}
	return lines, note
}

// liveState is s's state overlaid with the sessions the host runs: one at
// work in the database that does not run there is stopped.
func liveState(s db.GoalTreeSession, running map[int64]bool) string {
	if (s.State == "running" || s.State == "starting") && !running[s.ID] {
		return "stopped"
	}
	return s.State
}

func flatTitle(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > treeTitleRunes {
		return string(r[:treeTitleRunes-1]) + "…"
	}
	return s
}

// ago is a rounded age: "just now", "12 min ago", "3 h ago", "2 d ago".
func ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d/time.Minute))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h ago", int(d/time.Hour))
	default:
		return fmt.Sprintf("%d d ago", int(d/(24*time.Hour)))
	}
}
