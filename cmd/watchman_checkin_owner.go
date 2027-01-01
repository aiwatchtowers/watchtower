package cmd

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/diagnostics"
	"watchtower/internal/orchestrator"
	"watchtower/internal/ownerlines"
)

// checkinGateRuns is the session host's runs for the owner's lines a check-in's
// gate reads; mcpChatOptions sets it. nil: which sessions run is not known.
var checkinGateRuns func(context.Context) (map[int64]time.Time, error)

// checkinOwner is what the gate of check-in turn knows of the owner's own
// lines: the time its prompt began to read them and how many it read in each
// session it shows (grants), both stored with the turn by the process that
// composed it, and a reader for what came since. A stored value that does not read leaves the
// zero CheckinOwner, which refuses every act on a session.
func checkinOwner(database *db.DB, conversation int64, turn, grants string) orchestrator.CheckinOwner {
	shown, err := orchestrator.CheckinShown(grants)
	var since time.Time
	found := true
	if err == nil {
		since, found, err = db.OrchestratorTurnRecordedAt(database, conversation, turn)
	}
	if err != nil || !found {
		class := "no row"
		if err != nil {
			class = diagnostics.ErrorClass(err.Error())
		}
		fmt.Fprintf(mcpStderr, "watchtower: turn %s: when it read what the owner wrote is not known (%s); it acts on no session\n", turn, class)
		return orchestrator.CheckinOwner{}
	}
	read := ownerLinesReader(database, checkinGateRuns).Session
	return orchestrator.CheckinOwner{Since: since, Wrote: func(ctx context.Context, sessionID int64, since time.Time) (bool, error) {
		r, err := read(ctx, sessionID)
		if err != nil && !errors.Is(err, ownerlines.ErrGone) {
			return false, err
		}
		// More lines than the prompt's read had: one that reached the transcript
		// late may have an earlier time. A session the prompt did not show had
		// none, so any line counts.
		if len(r.Lines) > shown[sessionID] {
			return true, err
		}
		// A transcript may hold whole seconds, so the second the turn began in
		// counts as after it.
		since = since.Truncate(time.Second)
		return slices.ContainsFunc(r.Lines, func(l db.OwnerLine) bool { return !l.At.Before(since) }), err
	}}
}
