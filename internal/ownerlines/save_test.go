package ownerlines

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// saveDue is a SaveDue that must succeed; it returns how many reads it made.
func (f *fixture) saveDue() int {
	f.t.Helper()
	f.tick()
	before := f.readCount()
	require.NoError(f.t, f.r.SaveDue(context.Background()))
	return f.readCount() - before
}

func (f *fixture) readCount() (n int) {
	f.src.mu.Lock()
	defer f.src.mu.Unlock()
	for _, reads := range f.src.reads {
		n += len(reads)
	}
	return n
}

func TestSaveDue_TurnEndAndFinish(t *testing.T) {
	both(t, func(t *testing.T, f *fixture) {
		f.open(convA)
		f.turn(convA, "one")
		require.Equal(t, 1, f.saveDue(), "the first pass")
		assert.Zero(t, f.saveDue(), "nothing new")

		f.state("working")
		f.append(convA, f.record("u9", wait, f.clock))
		assert.Zero(t, f.saveDue(), "a turn that runs and wrote little")
		f.state("waiting")
		assert.Equal(t, 1, f.saveDue(), "its end")
		_, saved := f.saved()
		assert.Equal(t, []string{"one", wait}, saved)

		f.append(convA, f.record("u10", "thanks", f.tick()))
		f.exec(`UPDATE terminal_sessions SET finished_at = ? WHERE id = ?`, f.clock.Format("2006-01-02T15:04:05.000Z"), sessionID)
		assert.Equal(t, 1, f.saveDue(), "the finish")
		_, saved = f.saved()
		assert.Equal(t, []string{"one", wait, "thanks"}, saved)
		assert.Zero(t, f.saveDue())
	})
}

// A save that read the session right before its turn was reported as ended.
func TestSaveDue_TurnEndedDuringTheSave(t *testing.T) {
	f := newFixture(t, "claude")
	f.open(convA)
	f.state("working")
	f.append(convA, f.record("u1", "one", f.clock))
	ended := f.tick()
	require.Equal(t, 1, f.saveDue())
	f.append(convA, f.record("u2", wait, ended))
	f.exec(`UPDATE terminal_sessions SET agent_state = 'waiting', agent_state_at = ?`, ended.Format("2006-01-02T15:04:05.000Z"))
	assert.Equal(t, 1, f.saveDue())
	_, saved := f.saved()
	assert.Equal(t, []string{"one", wait}, saved)
	assert.Zero(t, f.saveDue())
}

func TestSaveDue_GrowthInARunningTurn(t *testing.T) {
	both(t, func(t *testing.T, f *fixture) {
		f.open(convA)
		f.turn(convA, "one")
		f.saveDue()
		f.state("working")
		f.append(convA, f.record("u9", wait, f.clock))
		half := strings.Repeat(" ", growth/2-1) + "\n"
		f.append(convA, half)
		assert.Zero(t, f.saveDue())
		f.append(convA, half)
		assert.Equal(t, 1, f.saveDue())
		_, saved := f.saved()
		assert.Equal(t, []string{"one", wait}, saved)
		assert.Zero(t, f.saveDue(), "counted from the last save")
	})
}

func TestSaveDue_NewConversationInARunningTurn(t *testing.T) {
	f := newFixture(t, "claude")
	f.open(convA)
	f.turn(convA, "one")
	f.saveDue()
	f.open(convB)
	f.state("working")
	f.append(convB, f.record("u9", wait, f.clock))
	assert.Equal(t, 2, f.saveDue())
}

// The first pass of a process saves all, also what an earlier one saved.
func TestSaveDue_FirstPassSavesAll(t *testing.T) {
	f := newFixture(t, "claude")
	f.open(convA)
	f.turn(convA, wait)
	f.saveDue()
	f.session(8)
	f.exec(`UPDATE terminal_sessions SET finished_at = '2026-12-31T09:00:30.000Z' WHERE id = 8`)
	f.session(9)
	f.exec(`DELETE FROM watchman_arming WHERE ref_id = 9`)
	f.r = New(f.d, f.src, nil, func() time.Time { return f.clock })
	assert.Equal(t, 1, f.saveDue())
	for id, want := range map[int64]bool{sessionID: true, 8: true, 9: false} {
		s, _, err := f.d.OwnerSessionSaved(id)
		require.NoError(t, err)
		assert.Equal(t, want, s != nil, "session %d", id)
	}
}

func TestSaveDue_OneFailureDoesNotStopTheOthers(t *testing.T) {
	f := newFixture(t, "claude")
	f.open(convA)
	f.turn(convA, "secret words")
	f.session(8)
	f.openIn(8, convB)
	f.stateOf(8, "waiting")
	f.append(convB, f.record("u1", wait, f.clock))
	f.src.fail = func(_ context.Context, conv string) error {
		if conv == convA {
			return errors.New("bad record: secret words")
		}
		return nil
	}
	f.tick()
	err := f.r.SaveDue(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "session 7")
	assert.NotContains(t, err.Error(), "secret words")
	s, lines, err := f.d.OwnerSessionSaved(8)
	require.NoError(t, err)
	require.NotNil(t, s)
	assert.Equal(t, []string{wait}, texts(lines))

	// Tried again after a pause, or as soon as the agent reports anew.
	require.NoError(t, f.r.SaveDue(context.Background()))
	f.src.fail = nil
	assert.Zero(t, f.saveDue())
	f.clock = f.clock.Add(retryAfter)
	assert.Equal(t, 1, f.saveDue())
}

func TestSaveDue_FailedIsDueAtTheNextReport(t *testing.T) {
	f := newFixture(t, "claude")
	f.open(convA)
	f.turn(convA, "one")
	f.src.fail = func(context.Context, string) error { return errors.New("disk") }
	f.tick()
	require.Error(t, f.r.SaveDue(context.Background()))
	f.src.fail = nil
	f.turn(convA, wait)
	assert.Equal(t, 1, f.saveDue())
}

func TestSaveDue_LostConversationIsSavedOnce(t *testing.T) {
	f := newFixture(t, "claude")
	f.open(convA)
	f.turn(convA, wait)
	f.remove(convA)
	f.saveDue()
	s, _ := f.saved()
	require.NotNil(t, s)
	assert.False(t, s.Conversations[convA].GoneAt.IsZero())
	savedAt := s.SavedAt
	f.saveDue()
	s, _ = f.saved()
	assert.Equal(t, savedAt, s.SavedAt)
}

func TestSaveDue_StopsWithItsContext(t *testing.T) {
	f := newFixture(t, "claude")
	f.open(convA)
	f.turn(convA, wait)
	ctx, cancel := context.WithCancel(context.Background())
	f.src.fail = func(ctx context.Context, _ string) error { cancel(); <-ctx.Done(); return ctx.Err() }
	require.ErrorIs(t, f.r.SaveDue(ctx), context.Canceled)
	f.src.fail = nil
	assert.Equal(t, 1, f.saveDue(), "a stop is no failure to wait after")
}

// Handed over from an earlier time than its lines were read with, by a target
// above it: the whole re-read is a save's, not the next Session's.
func TestSaveDue_HandedOverEarlier(t *testing.T) {
	both(t, func(t *testing.T, f *fixture) {
		f.open(convA)
		f.turn(convA, wait)
		f.handOver(f.tick())
		f.turn(convA, "go on")
		require.Equal(t, 1, f.saveDue())
		require.Zero(t, f.saveDue())
		f.handOver(handedOver)
		assert.NotZero(t, f.saveDue())
		_, saved := f.saved()
		assert.Equal(t, []string{wait, "go on"}, saved)
		assert.Zero(t, f.saveDue(), "once")
	})
}
