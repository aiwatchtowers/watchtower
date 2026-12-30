package db

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The owner's Take back of the coverage a close stands on, with the twin's
// process dead after its mark: the mark goes in the same transaction, so the
// app's launch requeue, which may hold the old stamp by then, deletes nothing.
func TestTakeBack_LiftsTheMarkOfAnUnsettledClose(t *testing.T) {
	ctx := context.Background()
	disarm := func(a *armedTree) error {
		ok, _, err := a.d.DisarmWatchmanTarget(a.r)
		if err == nil && !ok {
			err = errors.New("the target was not handed over")
		}
		return err
	}
	for _, tc := range []struct {
		name     string
		setup    func(a *armedTree, s int64) error
		takeBack func(a *armedTree) error
		mark     string // left on the row
		intents  int
	}{
		{name: "the target", takeBack: disarm},
		{name: "everything", takeBack: func(a *armedTree) error { _, err := a.d.ClearWatchmanArming(); return err }},
		{name: "still handed over by its own row", takeBack: disarm, mark: closeStampA, intents: 1,
			setup: func(a *armedTree, s int64) error {
				return a.d.UpsertWatchmanArming(WatchmanArming{Scope: "session", RefID: s, ArmedAt: a.now, ArmedBy: "cli"})
			}},
		{name: "another delete holds the row", takeBack: disarm, mark: "another stamp",
			setup: func(a *armedTree, s int64) error {
				_, err := a.d.Exec(`UPDATE terminal_sessions SET delete_requested_at = 'another stamp' WHERE id = ?`, s)
				return err
			}},
		{name: "the owner's own delete", takeBack: disarm, mark: closeStampA,
			setup: func(a *armedTree, _ int64) error { _, err := a.d.Exec(`DELETE FROM watchman_cursors`); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newArmedTree(t)
			s := driveSession(t, a.d, a.wb, a.l1)
			i := WatchmanCloseIntent{WorkbenchID: a.wb, SessionID: s, TargetID: a.l1, Stamp: closeStampA}
			marked, err := a.d.MarkTerminalClosing(ctx, s, closeStampA, func(tx *sql.Tx) error { return a.d.SetWatchmanCloseIntent(tx, i) })
			require.NoError(t, err)
			require.True(t, marked)
			if tc.setup != nil {
				require.NoError(t, tc.setup(a, s))
			}
			require.NoError(t, tc.takeBack(a))
			at, err := a.d.TerminalDeleteRequestedAt(ctx, s)
			require.NoError(t, err)
			assert.Equal(t, tc.mark, at)
			list, err := a.d.WatchmanCloseIntents(ctx)
			require.NoError(t, err)
			assert.Len(t, list, tc.intents)
			if tc.mark == "" {
				gone, err := a.d.DeleteMarkedTerminalSession(ctx, s, closeStampA)
				require.NoError(t, err)
				assert.False(t, gone, "a delete with the old stamp")
			}
		})
	}
}

// The app deleted the row before the Take back: the close did happen, and its
// intent stays for the "Closed" line.
func TestTakeBack_KeepsTheIntentOfADeletedSession(t *testing.T) {
	a := newArmedTree(t)
	s := driveSession(t, a.d, a.wb, a.l1)
	i := WatchmanCloseIntent{WorkbenchID: a.wb, SessionID: s, TargetID: a.l1, Stamp: closeStampA}
	require.NoError(t, a.d.WithTx(func(tx *sql.Tx) error { return a.d.SetWatchmanCloseIntent(tx, i) }))
	_, err := a.d.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, s)
	require.NoError(t, err)
	_, err = a.d.ClearWatchmanArming()
	require.NoError(t, err)
	list, err := a.d.WatchmanCloseIntents(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []WatchmanCloseIntent{i}, list)
}

// One unreadable intent does not hide the others.
func TestWatchmanCloseIntents_SkipsAMalformedOne(t *testing.T) {
	a := newArmedTree(t)
	i := WatchmanCloseIntent{WorkbenchID: a.wb, SessionID: 7, TargetID: a.l1, Stamp: closeStampA}
	require.NoError(t, a.d.WithTx(func(tx *sql.Tx) error {
		if err := a.d.SetWatchmanCursor(tx, a.wb, watchmanCloseSource+"3", "{half"); err != nil {
			return err
		}
		return a.d.SetWatchmanCloseIntent(tx, i)
	}))
	list, err := a.d.WatchmanCloseIntents(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []WatchmanCloseIntent{i}, list)
}
