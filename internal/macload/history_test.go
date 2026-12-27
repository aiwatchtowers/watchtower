package macload

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// historyNow is the clock the tests inject; nothing compares it with the real one.
var historyNow = time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)

func newHistory(t *testing.T) (h *History, dir string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "macload")
	return OpenHistory(dir), dir
}

func cpuAt(at time.Time, cpu float64) Sample { return Sample{At: at, CPU: new(cpu)} }

func appendAll(t *testing.T, h *History, samples ...Sample) {
	t.Helper()
	for _, s := range samples {
		require.NoError(t, h.Append(s))
	}
}

// appendMinutes adds n samples a minute apart from start, the i-th with CPU cpu(i).
func appendMinutes(t *testing.T, h *History, start time.Time, n int, cpu func(i int) float64) {
	t.Helper()
	for i := range n {
		appendAll(t, h, cpuAt(start.Add(time.Duration(i)*time.Minute), cpu(i)))
	}
}

func load(t *testing.T, h *History, p Period, now time.Time, maxPoints int) Series {
	t.Helper()
	s, err := h.Load(p, now, maxPoints)
	require.NoError(t, err)
	return s
}

func cpus(points []Sample) []float64 {
	var out []float64
	for _, p := range points {
		out = append(out, *p.CPU)
	}
	return out
}

func lines(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return bytes.Count(data, []byte("\n"))
}

func constant(v float64) func(int) float64 { return func(int) float64 { return v } }

func TestHistory_DayIsAveraged(t *testing.T) {
	h, _ := newHistory(t)
	start := historyNow.Add(-24 * time.Hour)
	appendMinutes(t, h, start.Add(time.Minute), 1440, func(i int) float64 { return float64(i % 8) })

	s := load(t, h, "day", historyNow, 180)
	assert.True(t, s.Start.Equal(start))
	assert.True(t, s.End.Equal(historyNow))
	assert.Equal(t, 8*time.Minute, s.Step)
	require.Len(t, s.Points, 180)
	for i, p := range s.Points {
		require.True(t, p.At.Equal(start.Add(time.Duration(i)*s.Step)), "point %d", i)
		require.InDelta(t, 3.5, *p.CPU, 1e-9)
		require.Nil(t, p.CPUPeak)
	}

	assert.Len(t, load(t, h, "day", historyNow, 120).Points, 120)
}

// Whatever the second and the limit, there are never more points than asked for.
func TestHistory_NeverMoreThanMaxPoints(t *testing.T) {
	h, _ := newHistory(t)
	appendMinutes(t, h, historyNow.Add(-25*time.Hour), 25*60+1, constant(5))
	for _, now := range []time.Time{historyNow, historyNow.Add(17*time.Second + 300*time.Millisecond)} {
		for _, limit := range []int{1, 7, 59, 60, 61, 120, 180, 5000} {
			for _, p := range []Period{"hour", "day", "week", "year"} {
				s := load(t, h, p, now, limit)
				assert.LessOrEqual(t, len(s.Points), limit, "%s %d", p, limit)
				assert.NotEmpty(t, s.Points, "%s %d", p, limit)
			}
		}
	}
}

func TestHistory_HourKeepsEveryMinute(t *testing.T) {
	h, _ := newHistory(t)
	// Samples right on the edges of the steps, a little late each time.
	for i := range 60 {
		appendAll(t, h, cpuAt(historyNow.Add(time.Duration(i-59)*time.Minute+time.Duration(i)*20*time.Millisecond), float64(i)))
	}
	s := load(t, h, "hour", historyNow, 180)
	assert.Equal(t, time.Minute, s.Step)
	require.Len(t, s.Points, 60)
	assert.InDelta(t, 59, *s.Points[59].CPU, 0)
}

func TestHistory_MissingHoursAreAGap(t *testing.T) {
	h, _ := newHistory(t)
	gapStart, gapEnd := historyNow.Add(-10*time.Hour), historyNow.Add(-7*time.Hour)
	for at := historyNow.Add(-24 * time.Hour); !at.After(historyNow); at = at.Add(time.Minute) {
		if at.Before(gapStart) || !at.Before(gapEnd) {
			appendAll(t, h, cpuAt(at, 10))
		}
	}
	s := load(t, h, "day", historyNow, 180)
	assert.Greater(t, len(s.Points), 150)
	for _, p := range s.Points {
		assert.InDelta(t, 10, *p.CPU, 1e-9)
		assert.False(t, p.At.After(gapStart) && p.At.Add(s.Step).Before(gapEnd), "point inside the gap: %s", p.At)
	}
}

func TestHistory_YearWithThreeDaysOfData(t *testing.T) {
	h, _ := newHistory(t)
	appendMinutes(t, h, historyNow.Add(-72*time.Hour), 72*60, func(i int) float64 {
		if i == 30 {
			return 99
		}
		return 10
	})
	require.NoError(t, h.Tidy(historyNow))

	s := load(t, h, "year", historyNow, 180)
	assert.True(t, s.Start.Equal(historyNow.Add(-365*24*time.Hour)))
	require.NotEmpty(t, s.Points)
	assert.LessOrEqual(t, len(s.Points), 3)
	assert.False(t, s.Points[0].At.Before(historyNow.Add(-72*time.Hour-s.Step)))
	assert.InDelta(t, 99, *s.Points[0].CPUPeak, 0, "the hour's peak survives averaging")
	assert.Less(t, *s.Points[0].CPU, 12.0)
	assert.InDelta(t, 10, *s.Points[len(s.Points)-1].CPUPeak, 0)
}

func TestHistory_YearIncludesHoursWithoutALine(t *testing.T) {
	h, _ := newHistory(t)
	now := historyNow.Add(20 * time.Minute)
	appendMinutes(t, h, historyNow.Add(-2*time.Hour), 120, constant(10)) // two hours that are over
	require.NoError(t, h.Tidy(historyNow))
	appendAll(t, h, cpuAt(historyNow.Add(time.Minute), 30), cpuAt(historyNow.Add(2*time.Minute), 50))

	s := load(t, h, "year", now, 365*24)
	require.Equal(t, []float64{10, 10, 40}, cpus(s.Points))
	assert.InDelta(t, 50, *s.Points[2].CPUPeak, 0)
}

func TestHistory_AbsentStaysAbsent(t *testing.T) {
	h, _ := newHistory(t)
	at := historyNow.Add(-7 * time.Minute)
	appendAll(t, h,
		Sample{At: at, Pressure: PressureWarning, MemUsed: new(uint64(100)), SwapUsed: new(uint64(0))},
		Sample{At: at.Add(time.Minute), CPU: new(40.0), Pressure: PressureCritical, MemUsed: new(uint64(300)), WrittenPerSecond: new(5.0)},
		Sample{At: at.Add(2 * time.Minute), CPU: new(20.0), Pressure: PressureNormal},
	)
	s := load(t, h, "day", historyNow, 180)
	require.Len(t, s.Points, 1)
	assert.Equal(t, Sample{
		At:               s.Points[0].At,
		CPU:              new(30.0),
		MemUsed:          new(uint64(200)),
		SwapUsed:         new(uint64(0)),
		Pressure:         PressureCritical,
		WrittenPerSecond: new(5.0),
	}, s.Points[0])
}

func TestHistory_EveryNumberComesBack(t *testing.T) {
	h, _ := newHistory(t)
	want := Sample{
		At: historyNow, CPU: new(12.5),
		MemUsed: new(uint64(1)), MemTotal: new(uint64(2)), SwapUsed: new(uint64(3)),
		Pressure: PressureNormal,
		DiskFree: new(uint64(4)), DiskTotal: new(uint64(5)),
		ReadPerSecond: new(6.5), WrittenPerSecond: new(7.5),
	}
	appendAll(t, h, want)
	s := load(t, h, "hour", historyNow, 180)
	require.Len(t, s.Points, 1)
	want.At = s.Points[0].At
	assert.Equal(t, want, s.Points[0])
}

func TestHistory_BrokenLines(t *testing.T) {
	h, dir := newHistory(t)
	path := filepath.Join(dir, "minute-20260310.jsonl")
	at := historyNow.Add(-30 * time.Minute)
	appendAll(t, h, cpuAt(at, 1))

	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = f.WriteString("garbage\n{}\n\n{\"t\":17731")
	require.NoError(t, err)
	require.NoError(t, f.Close())

	assert.Equal(t, []float64{1}, cpus(load(t, h, "hour", historyNow, 180).Points))
	appendAll(t, h, cpuAt(at.Add(time.Minute), 2), cpuAt(at.Add(2*time.Minute), 3))
	assert.Equal(t, []float64{1, 2, 3}, cpus(load(t, h, "hour", historyNow, 180).Points))
}

func TestHistory_TwoSamplesInOneMinuteCountOnce(t *testing.T) {
	h, _ := newHistory(t)
	at := historyNow.Add(-30 * time.Minute)
	appendAll(t, h,
		cpuAt(at, 10), cpuAt(at.Add(40*time.Second), 90),
		// A daemon that has just started has no CPU number yet.
		Sample{At: at.Add(time.Minute)}, cpuAt(at.Add(61*time.Second), 20),
	)
	assert.Equal(t, []float64{10, 20}, cpus(load(t, h, "hour", historyNow, 180).Points))
}

func TestHistory_TidyWritesAMissingHourOnce(t *testing.T) {
	h, dir := newHistory(t)
	appendMinutes(t, h, historyNow.Add(-time.Hour), 65, func(i int) float64 { return float64(i % 2 * 50) })
	path := filepath.Join(dir, "hour-2026.jsonl")

	require.NoError(t, h.Tidy(historyNow.Add(-time.Second)))
	assert.NoFileExists(t, path, "the hour is not over yet")

	for range 2 {
		// A new History: the daemon was restarted.
		require.NoError(t, OpenHistory(dir).Tidy(historyNow.Add(5*time.Minute)))
		require.Equal(t, 1, lines(t, path))
	}
	s := load(t, h, "year", historyNow.Add(-time.Minute), 365*24)
	require.Len(t, s.Points, 1)
	assert.InDelta(t, 25, *s.Points[0].CPU, 1e-9)
	assert.InDelta(t, 50, *s.Points[0].CPUPeak, 0)
}

func TestHistory_TidyAcrossNewYear(t *testing.T) {
	h, dir := newHistory(t)
	newYear := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	appendMinutes(t, h, newYear.Add(-time.Hour), 120, constant(10))
	require.NoError(t, h.Tidy(newYear.Add(time.Hour)))
	assert.Equal(t, 1, lines(t, filepath.Join(dir, "hour-2026.jsonl")))
	assert.Equal(t, 1, lines(t, filepath.Join(dir, "hour-2027.jsonl")))
	assert.Len(t, load(t, h, "year", newYear.Add(time.Hour), 365*24).Points, 2)
}

func TestHistory_ClockWentBack(t *testing.T) {
	h, _ := newHistory(t)
	start := historyNow.Add(-30 * time.Minute)
	appendMinutes(t, h, start, 10, func(i int) float64 { return float64(i) })
	appendMinutes(t, h, start.Add(-5*time.Minute), 8, func(i int) float64 { return float64(i + 50) })

	s := load(t, h, "hour", historyNow, 180)
	assert.Equal(t, []float64{50, 51, 52, 53, 54, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9}, cpus(s.Points))
	for i := 1; i < len(s.Points); i++ {
		assert.True(t, s.Points[i].At.After(s.Points[i-1].At))
	}
}

func TestHistory_TidyDeletesOldFiles(t *testing.T) {
	h, dir := newHistory(t)
	require.NoError(t, os.Mkdir(dir, 0o700))
	touch := func(name string) {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0o600))
	}
	old := []string{"minute-20260302.jsonl", "minute-20251231.jsonl", "hour-2024.jsonl"}
	kept := []string{
		"minute-20260303.jsonl", // its second half is within 7 days
		"minute-20260310.jsonl", "hour-2025.jsonl", "hour-2026.jsonl",
		"notes.txt", "minute-20200101.jsonl.bak", "minute-old.jsonl", "hour-20.jsonl",
	}
	for _, name := range append(old, kept...) {
		touch(name)
	}
	require.NoError(t, h.Tidy(historyNow))
	for _, name := range old {
		assert.NoFileExists(t, filepath.Join(dir, name))
	}
	for _, name := range kept {
		assert.FileExists(t, filepath.Join(dir, name))
	}
}

// The Mac was off for longer than minutes are kept: their hours are written
// before the minutes go.
func TestHistory_TidySavesHoursBeforeDeletingMinutes(t *testing.T) {
	h, dir := newHistory(t)
	appendMinutes(t, h, historyNow.Add(-30*24*time.Hour), 60, constant(10))
	require.NoError(t, h.Tidy(historyNow))
	assert.NoFileExists(t, filepath.Join(dir, "minute-20260208.jsonl"))
	assert.Equal(t, []float64{10}, cpus(load(t, h, "year", historyNow, 180).Points))
}

func TestHistory_TidyKeepsMinutesWhenHoursCannotBeWritten(t *testing.T) {
	h, dir := newHistory(t)
	appendMinutes(t, h, historyNow.Add(-30*24*time.Hour), 60, constant(10))
	require.NoError(t, os.Mkdir(filepath.Join(dir, "hour-2026.jsonl"), 0o700))
	require.Error(t, h.Tidy(historyNow))
	assert.FileExists(t, filepath.Join(dir, "minute-20260208.jsonl"))
}

func TestHistory_NothingWrittenYet(t *testing.T) {
	h, dir := newHistory(t)
	require.NoError(t, h.Tidy(historyNow))
	assert.Empty(t, load(t, h, "week", historyNow, 180).Points)
	assert.NoDirExists(t, dir)
}

func TestHistory_FilesArePrivate(t *testing.T) {
	h, dir := newHistory(t)
	appendAll(t, h, cpuAt(historyNow, 1))
	info, err := os.Stat(dir)
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o700), info.Mode().Perm())
	info, err = os.Stat(filepath.Join(dir, "minute-20260310.jsonl"))
	require.NoError(t, err)
	assert.Equal(t, fs.FileMode(0o600), info.Mode().Perm())
}

func TestHistory_UnwritableFolder(t *testing.T) {
	// A file stands where the folder should be: it fails for root too.
	dir := filepath.Join(t.TempDir(), "private-name")
	require.NoError(t, os.WriteFile(dir, nil, 0o600))
	err := OpenHistory(dir).Append(cpuAt(historyNow, 1))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "private-name", "the path names the user and the workspace")

	readOnly := t.TempDir()
	require.NoError(t, os.Chmod(readOnly, 0o500))
	t.Cleanup(func() { _ = os.Chmod(readOnly, 0o700) })
	if os.Geteuid() != 0 {
		err = OpenHistory(readOnly).Append(cpuAt(historyNow, 1))
		assert.True(t, errors.Is(err, fs.ErrPermission), "got %v", err)
	}
}

func TestHistory_LoadRefusesBadArguments(t *testing.T) {
	h, _ := newHistory(t)
	_, err := h.Load("month", historyNow, 180)
	require.Error(t, err)
	_, err = h.Load("day", historyNow, 0)
	require.Error(t, err)
}

func TestHistory_ConcurrentUse(t *testing.T) {
	h, _ := newHistory(t)
	var wg sync.WaitGroup
	for lane := range 4 {
		wg.Go(func() {
			for i := range 15 {
				at := historyNow.Add(-time.Duration(lane*15+i) * time.Minute)
				assert.NoError(t, h.Append(cpuAt(at, 1)))
				_, err := h.Load("year", historyNow, 180)
				assert.NoError(t, err)
				assert.NoError(t, h.Tidy(historyNow.Add(-time.Hour)))
			}
		})
	}
	wg.Wait()
	assert.Len(t, load(t, h, "hour", historyNow, 180).Points, 60)
}

func TestHistory_NewestIsTheLastMinuteOfTheWeek(t *testing.T) {
	h, _ := newHistory(t)
	_, ok, err := h.Newest(historyNow)
	require.NoError(t, err)
	assert.False(t, ok, "nothing collected")

	appendAll(t, h, cpuAt(historyNow.Add(-week-time.Hour), 1))
	_, ok, err = h.Newest(historyNow)
	require.NoError(t, err)
	assert.False(t, ok, "more than a week old")

	last := historyNow.Add(-26 * time.Hour)
	appendAll(t, h, cpuAt(last, 3), cpuAt(last.Add(-time.Minute), 2),
		cpuAt(historyNow.Add(time.Hour), 9)) // the clock was set back since
	got, ok, err := h.Newest(historyNow)
	require.NoError(t, err)
	require.True(t, ok)
	assert.True(t, got.At.Equal(last))
	assert.Equal(t, new(3.0), got.CPU)
}
