package ownerlines

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/logredact"
	"watchtower/internal/sessionfeed"
)

const (
	// growth is how much a running turn writes before its lines are saved
	// without waiting for its end.
	growth = 1 << 20
	// retryAfter is how long a session whose save failed waits for the next
	// try, unless its agent reports before.
	retryAfter = 5 * time.Minute
)

// transcript is one conversation's transcript and its size at a moment.
type transcript struct {
	conv, path string
	size       int64
}

// sizeOf is the size of the file at path; 0 when it cannot be read.
func sizeOf(path string) int64 {
	st, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return st.Size()
}

// saveNote is what SaveDue did with one session in this process.
type saveNote struct {
	saved  bool
	failed time.Time // the last try, when that failed
}

// Save reads and saves the owner's lines of session id, within 60 s. A lost
// conversation is recorded as such and is no error; neither is a session there
// is nothing to save of.
func (r *Reader) Save(ctx context.Context, id int64) error { return r.SaveForClose(ctx, id, false) }

// SaveForClose is Save before a close of session id. stopped: the close knows
// that its agent is not running, so no turn is, whatever the row says.
func (r *Reader) SaveForClose(ctx context.Context, id int64, stopped bool) error {
	_, err := r.within(ctx, saveLimit, id, stopped)
	if errors.Is(err, ErrGone) || errors.Is(err, errNoSession) {
		return nil
	}
	return err
}

// SaveDue saves every session Watchman covers whose turn ended, that finished,
// that is handed over from an earlier time by now, or whose transcript changed
// since its last save; with a running turn only
// when the transcript grew by growth; the first time in this process all of
// them. One that fails does not stop the others; the error names the sessions
// and the kinds of the failures only (FILES-01).
func (r *Reader) SaveDue(ctx context.Context) error {
	r.due.Lock()
	defer r.due.Unlock()
	states, err := r.db.OwnerSaveStates(ctx)
	if err != nil {
		return err //nolint:wrapcheck // names the read
	}
	live := r.liveFor(ctx, states)
	var failed []error
	for _, s := range states {
		s.Working = s.Working && (live == nil || live[s.SessionID])
		if !r.isDue(ctx, s) {
			continue
		}
		start := r.now()
		err := r.Save(ctx, s.SessionID)
		if ctx.Err() != nil {
			return ctx.Err() //nolint:wrapcheck // stopped
		}
		note := r.saves[s.SessionID]
		if err == nil {
			note = saveNote{saved: true}
		} else {
			note.failed = start
			failed = append(failed, fmt.Errorf("saving the owner's lines of session %d: %s", s.SessionID, logredact.Class(err)))
		}
		r.saves[s.SessionID] = note
	}
	return errors.Join(failed...)
}

// isDue reports whether s is to be saved on this pass.
func (r *Reader) isDue(ctx context.Context, s db.OwnerSaveState) bool {
	note := r.saves[s.SessionID]
	switch {
	case !note.failed.IsZero():
		return !r.now().Before(note.failed.Add(retryAfter)) || reportedAfter(s.StateAt, note.failed)
	case !note.saved, s.SavedAt.IsZero(), reportedAfter(s.FinishedAt, s.SavedAt):
		return true
	case !s.HandedOver.IsZero() && s.HandedOver.Before(s.Since):
		return true // handed over from an earlier time: every conversation is read again
	case s.Working:
		return r.grew(ctx, s, growth)
	}
	// Unfinished: that save read the turn while it ran, though it may have been
	// reported as ended at an earlier time. And a turn may come with no report,
	// or have its time reset: what the transcript has more is saved anyway.
	return s.Unfinished || reportedAfter(s.StateAt, s.SavedAt) || r.grew(ctx, s, 1)
}

// liveFor is the sessions whose agent is up, asked only when one of states
// may have a turn running; nil = not known.
func (r *Reader) liveFor(ctx context.Context, states []db.OwnerSaveState) map[int64]bool {
	if r.live == nil || !slices.ContainsFunc(states, func(s db.OwnerSaveState) bool { return s.Working }) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, sessionLimit)
	defer cancel()
	live, err := r.live(ctx)
	if err != nil {
		return nil
	}
	return live
}

// grew reports whether the current conversation of s is not the one of its
// last save, or its transcript is larger by at least by, or smaller. One that
// cannot be looked at counts as grown: its save then says so.
func (r *Reader) grew(ctx context.Context, s db.OwnerSaveState, by int64) bool {
	r.mu.Lock()
	last := r.sizes[s.SessionID]
	r.mu.Unlock()
	if last.conv != s.Current {
		return true
	}
	if s.Current == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, sessionLimit)
	defer cancel()
	grew, err := inTime(ctx, r, s.SessionID, func() bool {
		if last.path != "" {
			size := sizeOf(last.path)
			return size-last.size >= by || size < last.size && !s.Working
		}
		// It had no transcript: has it one by now?
		list, err := r.source.Conversations(ctx, s.SessionID)
		return err != nil || slices.ContainsFunc(list, func(c sessionfeed.Conversation) bool {
			return c.AgentSessionID == s.Current && sizeOf(c.Path) >= by
		})
	})
	return grew || err != nil
}

// reportedAfter reports whether a report stamped at may be later than t. Its
// time is that of its hook's start, in whole milliseconds.
func reportedAfter(at, t time.Time) bool {
	return !at.IsZero() && at.Add(time.Millisecond).After(t)
}
