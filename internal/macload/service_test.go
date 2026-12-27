package macload

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// serviceRig is a Service over a fake reader. Its tests run in a synctest
// bubble: time.Now and every timer are the bubble's, which starts at midnight
// UTC and takes no real time.
type serviceRig struct {
	*Service
	on      atomic.Bool
	reads   atomic.Int32
	offset  atomic.Int64 // added to the clock: the Mac slept, or it was set back
	history *History

	mu   sync.Mutex
	logs []string
	// read replaces the default reading, of a CPU that is always 25% busy.
	read func(at time.Time) (Counters, error)
}

func (r *serviceRig) now() time.Time { return time.Now().Add(time.Duration(r.offset.Load())) }

// Read implements Reader.
func (r *serviceRig) Read() (Counters, error) {
	r.reads.Add(1)
	at := r.now()
	if r.read != nil {
		return r.read(at)
	}
	return busyFor(at, 25*uint64(at.UnixMilli())), nil
}

// busyFor is a full reading taken at the given time, with busy hundredths of a
// millisecond of CPU used so far.
func busyFor(at time.Time, busy uint64) Counters {
	return reading(at, busy, 100*uint64(at.UnixMilli()), 0, 0)
}

func newRig(t *testing.T, dir string) *serviceRig {
	t.Helper()
	r := &serviceRig{history: OpenHistory(dir)}
	r.on.Store(true)
	r.Service = NewService(Options{
		Reader: r, History: r.history, Enabled: r.on.Load, Now: r.now,
		Logf: func(format string, args ...any) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.logs = append(r.logs, fmt.Sprintf(format, args...))
		},
	})
	return r
}

func (r *serviceRig) logged() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.logs...)
}

// start runs the minute loop; the returned stop ends it and waits for it.
func (r *serviceRig) start(t *testing.T) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Run(ctx)
	}()
	synctest.Wait()
	return func() {
		cancel()
		<-done
	}
}

// minutes are the minute samples written so far, oldest first.
func (r *serviceRig) minutes(t *testing.T) []Sample {
	t.Helper()
	samples, err := r.history.read(minuteFiles, time.Time{}, r.now())
	require.NoError(t, err)
	sortByTime(samples)
	return samples
}

func (r *serviceRig) live(t *testing.T) Sample {
	t.Helper()
	s, on, err := r.Live(context.Background())
	require.NoError(t, err)
	require.True(t, on)
	return s
}

func TestService_IdleTakesOneSampleAMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, t.TempDir())
		stop := r.start(t)
		time.Sleep(10 * time.Minute)
		stop()

		got := r.minutes(t)
		require.Len(t, got, 10)
		for _, s := range got {
			assert.Equal(t, new(25.0), s.CPU, "at %s", s.At)
		}
		assert.EqualValues(t, 11, r.reads.Load(), "ten samples and the first baseline")
		assert.Empty(t, r.logged())
	})
}

func TestService_OffNeverReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, t.TempDir())
		r.on.Store(false)
		stop := r.start(t)
		time.Sleep(10 * time.Minute)
		_, on, err := r.Live(context.Background())
		stop()

		require.NoError(t, err)
		assert.False(t, on)
		assert.False(t, r.Enabled())
		assert.Zero(t, r.reads.Load())
		assert.Empty(t, r.minutes(t))
	})
}

func TestService_SwitchedOnWhileRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, t.TempDir())
		r.on.Store(false)
		stop := r.start(t)
		defer stop()
		time.Sleep(5*time.Minute + 40*time.Second)
		r.on.Store(true)
		time.Sleep(time.Minute)
		require.Len(t, r.minutes(t), 1)
	})
}

// The time off is in no number, also when it was too short for the loop to
// see it: whoever asked in between did.
func TestService_FirstSampleAfterTheSwitchDoesNotSpanTheTimeOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, t.TempDir())
		stop := r.start(t)
		defer stop()
		time.Sleep(2*time.Minute + 40*time.Second)
		r.on.Store(false)
		require.False(t, r.Enabled())
		r.on.Store(true)
		time.Sleep(2 * time.Minute)

		got := r.minutes(t)
		require.Len(t, got, 5)
		assert.NotNil(t, got[2].CPU)
		assert.Nil(t, got[3].CPU, "this one would span the time off")
		assert.NotNil(t, got[3].MemUsed)
		assert.NotNil(t, got[4].CPU)
	})
}

func TestService_SwitchedOffDuringALiveSample(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, t.TempDir())
		time.AfterFunc(200*time.Millisecond, func() { r.on.Store(false) })
		_, on, err := r.Live(context.Background())
		require.NoError(t, err)
		assert.False(t, on)
		assert.EqualValues(t, 1, r.reads.Load())
	})
}

func TestService_LiveAtOnceShareOneSampling(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, t.TempDir())
		var got [3]Sample
		var wg sync.WaitGroup
		for i := range got {
			wg.Go(func() { got[i], _, _ = r.Live(context.Background()) })
		}
		wg.Wait()
		assert.EqualValues(t, 2, r.reads.Load(), "one sampling is two readings")
		assert.Equal(t, new(25.0), got[0].CPU)
		assert.Equal(t, got[0], got[1])
		assert.Equal(t, got[0], got[2])
	})
}

func TestService_LiveReadings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, t.TempDir())
		for _, step := range []struct {
			name  string
			after time.Duration
			reads int32
			takes time.Duration
		}{
			{"the first", 0, 2, 500 * time.Millisecond},
			{"under a second later", 900 * time.Millisecond, 0, 0},
			{"two seconds later", 1100 * time.Millisecond, 1, 0},
			{"ten seconds later", 10 * time.Second, 1, 0},
			{"after a pause", 11 * time.Second, 2, 500 * time.Millisecond},
		} {
			time.Sleep(step.after)
			before, start := r.reads.Load(), time.Now()
			assert.Equal(t, new(25.0), r.live(t).CPU, step.name)
			assert.Equal(t, step.reads, r.reads.Load()-before, step.name)
			assert.Equal(t, step.takes, time.Since(start), step.name)
		}
	})
}

// A clock that jumped makes the last live sample old, not fresh.
func TestService_LiveAfterTheClockJumped(t *testing.T) {
	for name, jump := range map[string]time.Duration{"slept": time.Hour, "set back": -time.Hour} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, t.TempDir())
				r.live(t)
				r.offset.Store(int64(jump))
				s := r.live(t)
				assert.Equal(t, new(25.0), s.CPU)
				assert.WithinDuration(t, r.now(), s.At, 0)
			})
		})
	}
}

func TestService_LiveLeavesTheMinuteAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, t.TempDir())
		// Samples are taken at :30. The CPU is idle from there to :00 and
		// fully busy from :00 to :30.
		r.read = func(at time.Time) (Counters, error) {
			minutes, rest := at.UnixMilli()/60_000, at.UnixMilli()%60_000
			return busyFor(at, 100*uint64(minutes*30_000+min(rest, 30_000))), nil
		}
		stop := r.start(t)
		defer stop()
		time.Sleep(50 * time.Second)
		assert.Equal(t, new(0.0), r.live(t).CPU)
		time.Sleep(20 * time.Second)
		assert.Equal(t, new(100.0), r.live(t).CPU)
		time.Sleep(time.Minute)

		got := r.minutes(t)
		require.Len(t, got, 2)
		assert.Equal(t, new(50.0), got[1].CPU)
	})
}

func TestService_HangingReader(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, t.TempDir())
		release := make(chan struct{})
		defer close(release)
		r.read = func(time.Time) (Counters, error) {
			<-release
			return Counters{}, errors.New("released")
		}
		stop := r.start(t)
		before := r.reads.Load()
		for range 3 {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			_, on, err := r.Live(ctx)
			cancel()
			assert.True(t, on)
			require.ErrorIs(t, err, context.DeadlineExceeded)
		}
		assert.Equal(t, before, r.reads.Load(), "no second reading behind the one that hangs")
		stop() // returns although a reading never does
	})
}

func TestService_HungReadingDoesNotStopTheLoop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, t.TempDir())
		release := make(chan struct{})
		var hung atomic.Bool
		hung.Store(true)
		r.read = func(at time.Time) (Counters, error) {
			if hung.Load() {
				<-release
			}
			return busyFor(at, 25*uint64(at.UnixMilli())), nil
		}
		appendAll(t, r.history, cpuAt(r.now().Add(-2*time.Hour), 10))
		stop := r.start(t)
		defer stop()
		time.Sleep(5 * time.Minute)
		assert.EqualValues(t, 1, r.reads.Load())
		assert.Equal(t, []string{errReaderHangs.Error()}, r.logged())
		hours, err := r.history.read(hourFiles, time.Time{}, r.now())
		require.NoError(t, err)
		assert.Len(t, hours, 1, "tidied all the same")

		hung.Store(false)
		close(release)
		time.Sleep(2 * time.Minute)
		got := r.minutes(t)
		require.Len(t, got, 3, "the old one and two new ones")
		assert.Nil(t, got[1].CPU, "the late reading is no baseline")
		assert.Equal(t, new(25.0), got[2].CPU)
	})
}

// A few seconds say little about a minute, and a burst in them would stay as
// the hour's peak.
func TestService_YoungBaseline(t *testing.T) {
	for name, tc := range map[string]struct {
		start time.Duration // into the minute; the sample is taken at 30 s
		rates bool
	}{
		"nine seconds": {21 * time.Second, false},
		"ten seconds":  {20 * time.Second, true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, t.TempDir())
				time.Sleep(tc.start)
				stop := r.start(t)
				defer stop()
				time.Sleep(90 * time.Second)
				got := r.minutes(t)
				require.Len(t, got, 2)
				assert.Equal(t, tc.rates, got[0].CPU != nil)
				assert.Equal(t, tc.rates, got[0].ReadPerSecond != nil)
				assert.Equal(t, tc.rates, got[0].WrittenPerSecond != nil)
				assert.NotNil(t, got[0].MemUsed)
				assert.NotNil(t, got[0].DiskFree)
				assert.NotNil(t, got[1].CPU)
			})
		})
	}
}

func TestService_FailedReadingIsSkipped(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, t.TempDir())
		r.read = func(at time.Time) (Counters, error) {
			if at.Minute() < 3 {
				return Counters{At: at}, errNothingRead
			}
			return busyFor(at, 25*uint64(at.UnixMilli())), nil
		}
		stop := r.start(t)
		defer stop()
		_, on, err := r.Live(context.Background())
		assert.True(t, on)
		require.ErrorIs(t, err, errNothingRead)
		time.Sleep(5 * time.Minute)

		assert.Len(t, r.minutes(t), 2)
		assert.Len(t, r.logged(), 1)
	})
}

func TestService_UnwritableHistory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "file")
		require.NoError(t, os.WriteFile(file, nil, 0o600))
		r := newRig(t, filepath.Join(file, "macload")) // a folder inside a file
		stop := r.start(t)
		defer stop()
		time.Sleep(59 * time.Minute)
		assert.Len(t, r.logged(), 1)
		assert.NotContains(t, r.logged()[0], file)
		assert.Equal(t, new(25.0), r.live(t).CPU)
		time.Sleep(time.Hour)
		assert.Len(t, r.logged(), 2)
	})
}

func TestService_UnsupportedMachine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, t.TempDir())
		r.read = func(time.Time) (Counters, error) { return Counters{}, ErrUnsupported }
		stop := r.start(t)
		defer stop()
		time.Sleep(10 * time.Minute)
		assert.EqualValues(t, 1, r.reads.Load())
		assert.Empty(t, r.logged())
		_, _, err := r.Live(context.Background())
		require.ErrorIs(t, err, ErrUnsupported)
	})
}

// Timers stand still while the Mac sleeps, so one goes off at any second of
// the minute after it.
func TestService_SleepLeavesAGap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, t.TempDir())
		stop := r.start(t)
		defer stop()
		time.Sleep(2 * time.Minute)
		r.offset.Store(int64(3*time.Hour + 17*time.Second))
		time.Sleep(3 * time.Minute)

		var at []string
		for _, s := range r.minutes(t) {
			at = append(at, s.At.Format("15:04"))
		}
		assert.Equal(t, []string{"00:00", "00:01", "03:02", "03:03", "03:04"}, at)
	})
}

func TestService_TidiesAtStartAndEachHour(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, t.TempDir())
		r.on.Store(false) // what was collected ages out all the same
		appendAll(t, r.history, cpuAt(r.now().Add(-90*time.Minute), 10), cpuAt(r.now().Add(10*time.Minute), 20))
		hours := func() []Sample {
			samples, err := r.history.read(hourFiles, time.Time{}, r.now())
			require.NoError(t, err)
			return samples
		}
		stop := r.start(t)
		defer stop()
		assert.Len(t, hours(), 1)
		time.Sleep(59 * time.Minute)
		assert.Len(t, hours(), 1)
		time.Sleep(2 * time.Minute)
		assert.Len(t, hours(), 2)
	})
}

func TestService_Load(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, t.TempDir())
		stop := r.start(t)
		time.Sleep(10 * time.Minute)
		stop()
		s, err := r.Load(PeriodHour, 180)
		require.NoError(t, err)
		assert.Len(t, s.Points, 10)
		assert.True(t, s.End.Equal(r.now()))
	})
}
