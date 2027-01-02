package ownerlines

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/sessionfeed"
)

const note = sessionfeed.DoubtMark + "[a message here could not be read whole]"

// A message with a few screenshots, or a very long one, is longer than a
// record that is read.
func TestSession_RecordTooLong(t *testing.T) {
	both(t, func(t *testing.T, f *fixture) {
		f.open(convA)
		f.turn(convA, "one")
		f.append(convA, f.record("u9", "do not merge yet "+strings.Repeat("x", sessionfeed.MaxLineBytes), f.tick()))
		f.append(convA, "{broken\n")
		assert.Equal(t, []string{"one", note, note}, f.lines())
		assert.Equal(t, []string{"one", note, note}, f.lines(), "saved once")
	})
}

// Lost, settled in another conversation, and the agent went back to it: its
// file is not there, so the turn there is a new loss.
func TestSession_LostAgain(t *testing.T) {
	both(t, func(t *testing.T, f *fixture) {
		f.open(convA)
		f.turn(convA, "one")
		f.remove(convA)
		first := f.gone()
		f.open(convB)
		f.turn(convB, "go on")
		assert.Equal(t, []string{"go on"}, f.lines(), "settled")

		f.open(convA)
		f.state("working")
		_, err := f.read()
		require.ErrorIs(t, err, ErrUnread)
		f.state("waiting")
		second := f.gone()
		assert.True(t, second.After(first))
		assert.Equal(t, second, f.gone(), "told of once")
	})
}

// A turn in the lost conversation that no read saw, before a /clear: what the
// owner writes after the /clear settles both.
func TestSession_LostAgainBeforeAClear(t *testing.T) {
	both(t, func(t *testing.T, f *fixture) {
		f.open(convA)
		f.turn(convA, "one")
		f.remove(convA)
		first := f.gone()
		f.state("working")
		f.state("waiting")
		f.open(convB)
		assert.True(t, f.gone().After(first))
		f.turn(convB, "go on")
		assert.Equal(t, []string{"go on"}, f.lines())
	})
}

func TestSession_AnotherFileAtTheLostPath(t *testing.T) {
	t.Run("nothing was saved of it", func(t *testing.T) {
		both(t, func(t *testing.T, f *fixture) {
			f.open(convA)
			f.turn(convA, wait)
			f.remove(convA)
			first := f.gone()
			f.turn(convA, "go on")
			read, err := f.read()
			require.NoError(t, err, "settled by the new line")
			assert.Equal(t, []string{"go on"}, texts(read.Lines))
			assert.Equal(t, first, read.GoneAt, "but not taken back")
			read, err = f.read()
			require.NoError(t, err)
			assert.Equal(t, first, read.GoneAt, "nor by the next read, whose cursor fits the new file")
		})
	})
	t.Run("a line of it was saved", func(t *testing.T) {
		both(t, func(t *testing.T, f *fixture) {
			f.open(convA)
			f.turn(convA, strings.Repeat("a long first line ", 50))
			f.lines()
			f.turn(convA, wait)
			f.remove(convA)
			first := f.gone()
			f.turn(convA, "go on")
			read, err := f.read()
			require.NoError(t, err)
			assert.Equal(t, first, read.GoneAt)

			f.state("working")
			f.state("waiting")
			f.remove(convA)
			assert.True(t, f.gone().After(first), "the new file is lost too")
		})
	})
	t.Run("the same one", func(t *testing.T) {
		both(t, func(t *testing.T, f *fixture) {
			f.open(convA)
			f.turn(convA, "one")
			f.lines()
			f.turn(convA, wait)
			aside := filepath.Join(t.TempDir(), "aside")
			require.NoError(t, os.Rename(f.path(convA), aside))
			f.gone()
			require.NoError(t, os.Rename(aside, f.path(convA)))
			read, err := f.read()
			require.NoError(t, err)
			assert.Zero(t, read.GoneAt)
			assert.Equal(t, []string{"one", wait}, texts(read.Lines))
		})
	})
}

func TestSession_StampReset(t *testing.T) {
	both(t, func(t *testing.T, f *fixture) {
		f.open(convA)
		f.turn(convA, "one")
		f.lines()
		f.turn(convA, wait)
		f.resetStamp()
		f.remove(convA)
		first := f.gone()
		assert.Equal(t, first, f.gone(), "once")
	})
}

// No report says that a turn was in it: the transcript does.
func TestSaveDue_GrowthWithNoReport(t *testing.T) {
	both(t, func(t *testing.T, f *fixture) {
		f.exec(`UPDATE terminal_sessions SET agent_session_id = ? WHERE id = ?`, convA, sessionID)
		f.saveDue()
		assert.Zero(t, f.saveDue(), "no transcript yet")
		f.append(convA, f.record("u1", "one", f.tick()))
		assert.Equal(t, 1, f.saveDue())
		assert.Zero(t, f.saveDue())
		f.append(convA, f.record("u2", wait, f.tick()))
		assert.Equal(t, 1, f.saveDue())
		_, saved := f.saved()
		assert.Equal(t, []string{"one", wait}, saved)
		f.resetStamp()
		assert.Zero(t, f.saveDue())
	})
}

func TestSession_HandedOverEarlier(t *testing.T) {
	both(t, func(t *testing.T, f *fixture) {
		f.open(convA)
		f.turn(convA, wait)
		later := f.tick()
		f.handOver(later)
		f.turn(convA, "go on")
		require.Equal(t, []string{"go on"}, f.lines())
		f.handOver(handedOver)
		assert.Equal(t, []string{wait, "go on"}, f.lines())
		f.lines()
		assert.Len(t, f.src.reads[convA], 3)
		assert.NotEmpty(t, f.src.reads[convA][2], "from the start once")
	})
}

// A conversation read to its end, under the later hand-over, has lines that
// were passed over.
func TestSession_HandedOverEarlierAndGone(t *testing.T) {
	both(t, func(t *testing.T, f *fixture) {
		f.open(convA)
		f.turn(convA, wait)
		f.handOver(f.tick())
		f.turn(convA, "go on")
		f.open(convB)
		f.turn(convB, "two")
		f.lines()
		f.remove(convA)
		require.Equal(t, []string{"go on", "two"}, f.lines())
		f.handOver(handedOver)
		first := f.gone()
		assert.Equal(t, first, f.gone(), "once")
	})
}

// Taken back, its lines still kept: what was saved is all there is, also what was
// written between the hand-over and the first save. Nothing is opened or
// written until it is handed over again, and the read then goes on.
func TestSession_TakenBackKeepsItsHandOver(t *testing.T) {
	both(t, func(t *testing.T, f *fixture) {
		f.open(convA)
		f.turn(convA, wait)
		f.turn(convA, "one")
		assert.Equal(t, []string{wait, "one"}, f.lines())
		before, _ := f.saved()
		reads := f.readCount()

		f.exec(`DELETE FROM watchman_arming`)
		f.turn(convA, "two")
		read, err := f.read()
		require.NoError(t, err)
		assert.True(t, read.NotCovered)
		assert.Equal(t, []string{wait, "one"}, texts(read.Lines))
		require.NoError(t, f.r.Save(context.Background(), sessionID))
		require.NoError(t, f.r.SaveForClose(context.Background(), sessionID, true))
		f.saveDue()
		assert.Equal(t, reads, f.readCount(), "the transcript is not opened")
		after, _ := f.saved()
		assert.Equal(t, before, after, "nothing is written")

		f.handOver(f.clock)
		read, err = f.read()
		require.NoError(t, err)
		assert.False(t, read.NotCovered)
		assert.Equal(t, []string{wait, "one", "two"}, texts(read.Lines))
		assert.NotEmpty(t, f.src.reads[convA][reads], "on from the saved place")
	})
}

// An inner goal is taken back while the outer one still covers the session.
func TestSession_OuterGoalStillCovers(t *testing.T) {
	f := newFixture(t, "claude")
	f.target(1, 0, true)
	f.target(2, 1, true)
	f.place(sessionID, 2, 0)
	f.exec(`DELETE FROM watchman_arming`)
	for _, target := range []int64{1, 2} {
		require.NoError(t, f.d.UpsertWatchmanArming(db.WatchmanArming{Scope: "target", RefID: target, ArmedAt: handedOver, ArmedBy: "desktop"}))
	}
	f.open(convA)
	f.turn(convA, "one")
	assert.Equal(t, []string{"one"}, f.lines())
	f.exec(`DELETE FROM watchman_arming WHERE ref_id = 2`)
	f.turn(convA, "two")
	read, err := f.read()
	require.NoError(t, err)
	assert.False(t, read.NotCovered)
	assert.Equal(t, []string{"one", "two"}, texts(read.Lines))
}

// liveIs makes the reader know which sessions have a process.
func (f *fixture) liveIs(ids ...int64) {
	f.r.live = func(context.Context) (map[int64]bool, error) {
		live := map[int64]bool{}
		for _, id := range ids {
			live[id] = true
		}
		return live, nil
	}
}

// An agent killed in a turn leaves "working" for ever.
func TestSession_KilledInATurn(t *testing.T) {
	both(t, func(t *testing.T, f *fixture) {
		f.open(convA)
		f.turn(convA, "one")
		f.lines()
		f.state("working")
		f.liveIs(sessionID)
		f.remove(convA)
		_, err := f.read()
		require.ErrorIs(t, err, ErrUnread, "its process is up")
		f.r.live = func(context.Context) (map[int64]bool, error) { return nil, errors.New("no answer") }
		_, err = f.read()
		require.ErrorIs(t, err, ErrUnread, "not known")
		f.liveIs()
		f.gone()
	})
}

func TestSave_AfterTheStop(t *testing.T) {
	both(t, func(t *testing.T, f *fixture) {
		f.open(convA)
		f.state("working")
		f.tick()
		f.liveIs(sessionID)
		require.ErrorIs(t, f.r.SaveForClose(context.Background(), sessionID, false), ErrUnread)
		require.NoError(t, f.r.SaveForClose(context.Background(), sessionID, true))
		saved, _ := f.saved()
		require.NotNil(t, saved)
		assert.Equal(t, f.clock, saved.Conversations[convA].GoneAt)
	})
}

// The rest of a killed turn is saved without waiting for a report.
func TestSaveDue_KilledInATurn(t *testing.T) {
	f := newFixture(t, "claude")
	f.liveIs(sessionID)
	f.open(convA)
	f.state("working")
	f.append(convA, f.record("u1", "one", f.clock))
	require.Equal(t, 1, f.saveDue())
	f.append(convA, f.record("u2", wait, f.tick()))
	require.Zero(t, f.saveDue())
	f.liveIs()
	assert.Equal(t, 1, f.saveDue())
	_, saved := f.saved()
	assert.Equal(t, []string{"one", wait}, saved)
	assert.Zero(t, f.saveDue())
}

// A disk that hangs holds one read of a session, not one for each try: another
// one waits for it within its own limit.
func TestSession_OneReadAtATime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, "claude")
		f.open(convA)
		f.turn(convA, wait)
		release := make(chan struct{})
		f.src.fail = func(context.Context, string) error { <-release; return nil }
		_, err := f.r.Session(context.Background(), sessionID)
		require.ErrorIs(t, err, ErrUnread)
		start := time.Now()
		_, err = f.r.Session(context.Background(), sessionID)
		require.ErrorIs(t, err, ErrUnread)
		assert.Equal(t, sessionLimit, time.Since(start))
		start = time.Now()
		require.ErrorIs(t, f.r.Save(context.Background(), sessionID), ErrUnread)
		assert.Equal(t, saveLimit, time.Since(start))
		assert.Equal(t, 1, f.readCount(), "none started beside it")
		close(release)
		synctest.Wait()
		assert.Equal(t, []string{wait}, f.lines())
	})
}

// Two reads of one session at the same time, the disk being well: both give
// its lines.
func TestSession_SecondReadWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, "claude")
		f.open(convA)
		f.turn(convA, wait)
		f.src.fail = func(context.Context, string) error { time.Sleep(2 * time.Second); return nil }
		saved := make(chan error, 1)
		go func() { saved <- f.r.Save(context.Background(), sessionID) }()
		synctest.Wait()
		read, err := f.r.Session(context.Background(), sessionID)
		require.NoError(t, err)
		assert.Equal(t, []string{wait}, texts(read.Lines))
		require.NoError(t, <-saved)
		assert.Equal(t, 2, f.readCount())
	})
}

// A close of the caller's own ends the wait.
func TestSession_WaitEndsWithItsContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, "claude")
		f.open(convA)
		f.turn(convA, wait)
		release := make(chan struct{})
		f.src.fail = func(context.Context, string) error { <-release; return nil }
		_, err := f.r.Session(context.Background(), sessionID)
		require.ErrorIs(t, err, ErrUnread)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err = f.r.Session(ctx, sessionID)
		require.ErrorIs(t, err, context.Canceled)
		close(release)
		synctest.Wait()
	})
}

// A session host that takes the question and does not answer: a turn may run,
// and the read has time left.
func TestSession_LiveDoesNotAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, "claude")
		f.r = New(f.d, f.src, func(ctx context.Context) (map[int64]bool, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}, func() time.Time { return f.clock })
		f.open(convA)
		f.state("working")
		f.append(convA, f.record("u1", wait, f.clock))
		start := time.Now()
		assert.Equal(t, []string{wait}, f.lines())
		assert.Equal(t, time.Second, time.Since(start))
		saved, _ := f.saved()
		assert.False(t, saved.Conversations[convA].Complete, "a turn may run")
	})
}
