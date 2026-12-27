package sessionstart

import (
	"context"
	"log"
	"strings"

	"watchtower/internal/db"
	"watchtower/internal/sessionhost"
)

// takeOwnerLines takes what the owner's buttons left for the agent of the
// start's target while no session could read it
// (spec 2026-12-25-watchman-fewer-handoffs, "When a button fails"). list is
// the host's: a session that runs reads its own lines. giveBack puts them back
// for the next start when this one did not run. A failed read is logged and
// the start goes on; the lines wait.
func (s *newStart) takeOwnerLines(ctx context.Context, list []sessionhost.SessionInfo) (lines []db.WatchmanLine, giveBack func()) {
	if s.target == nil {
		return nil, func() {}
	}
	lines, err := s.d.DB.TakeTargetLines(ctx, s.target.id, func(session int64) bool {
		info, ok := findRun(list, s.d.scope(), session)
		return ok && !info.Exited
	}, s.d.now())
	if err != nil {
		log.Printf("sessionstart: session %d: %v", s.id, err)
	}
	return lines, func() {
		if err := s.d.DB.GiveBackWatchmanLines(lines...); err != nil {
			log.Printf("sessionstart: session %d: %v", s.id, err)
		}
	}
}

// endOwnerLines notes that this session's first message holds lines. A failed
// write is logged: the lines are said once more then.
func (s *newStart) endOwnerLines(lines []db.WatchmanLine) {
	for _, l := range lines {
		if err := s.d.DB.EndWatchmanLine(l.ID, s.id, db.WatchmanLineOpened, s.d.now()); err != nil {
			log.Printf("sessionstart: session %d: %v", s.id, err)
		}
	}
}

// endHeldLines is endOwnerLines for a first message stored on the row: ran, a
// run may have sent it by now.
func (s *newStart) endHeldLines(prompt string, ran bool, lines []db.WatchmanLine) {
	if err := s.d.DB.EndHeldWatchmanLines(s.id, prompt, ran, s.d.now(), lines...); err != nil {
		log.Printf("sessionstart: session %d: %v", s.id, err)
	}
}

// openingText is the first message: the prompt, the owner's lines and, last,
// the paths of the phone's images.
func (s *newStart) openingText(lines []db.WatchmanLine) string {
	parts := []string{s.prompt}
	if len(lines) > 0 {
		said := make([]string, 0, len(lines))
		for _, l := range lines {
			said = append(said, l.Text())
		}
		parts = append(parts, strings.Join(said, "\n"))
	}
	if len(s.images) > 0 {
		parts = append(parts, "Images: "+strings.Join(s.images, " "))
	}
	return strings.TrimSpace(strings.Join(parts, "\n\n"))
}
