package ownerlines

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"watchtower/internal/db"
	"watchtower/internal/logredact"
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
func (r *Reader) Save(ctx context.Context, id int64) error {
	_, err := r.within(ctx, saveLimit, id)
	if errors.Is(err, ErrGone) || errors.Is(err, errNoSession) {
		return nil
	}
	return err
}

// SaveDue saves every session Watchman covers whose turn ended or that finished
// since its last save, and one with a running turn whose transcript grew by
// growth; the first time in this process all of them. One that fails does not
// stop the others; the error names the sessions and the kinds of the failures
// only (FILES-01).
func (r *Reader) SaveDue(ctx context.Context) error {
	r.due.Lock()
	defer r.due.Unlock()
	states, err := r.db.OwnerSaveStates(ctx)
	if err != nil {
		return err //nolint:wrapcheck // names the read
	}
	var failed []error
	for _, s := range states {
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
	case s.Working:
		return r.grew(ctx, s)
	}
	// Unfinished: that save read the turn while it ran, though it may have been
	// reported as ended at an earlier time.
	return s.Unfinished || reportedAfter(s.StateAt, s.SavedAt)
}

// grew reports whether the current conversation of s is not the one of its
// last save, or its transcript is larger by growth.
func (r *Reader) grew(ctx context.Context, s db.OwnerSaveState) bool {
	r.mu.Lock()
	last := r.sizes[s.SessionID]
	r.mu.Unlock()
	if last.conv != s.Current {
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, sessionLimit)
	defer cancel()
	size, err := inTime(ctx, func() int64 { return sizeOf(last.path) })
	return err == nil && size-last.size >= growth
}

// reportedAfter reports whether a report stamped at may be later than t. Its
// time is that of its hook's start, in whole milliseconds.
func reportedAfter(at, t time.Time) bool {
	return !at.IsZero() && at.Add(time.Millisecond).After(t)
}
