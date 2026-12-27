package macload

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// Period is how far back a Series goes.
type Period string

const (
	PeriodHour Period = "hour"
	PeriodDay  Period = "day"
	PeriodWeek Period = "week"
	PeriodYear Period = "year"
)

// Periods are all there are, shortest first.
var Periods = []Period{PeriodHour, PeriodDay, PeriodWeek, PeriodYear}

// DirName is the history's folder in the workspace folder.
const DirName = "macload"

const (
	week = 7 * 24 * time.Hour
	year = 365 * 24 * time.Hour
)

// Series is the load over one period, in steps of equal length.
type Series struct {
	Start, End time.Time
	Step       time.Duration
	// Points are oldest first, each at the beginning of its step: At is Start
	// plus a whole number of Steps. A step without samples has no point.
	Points []Sample
}

// fileKind is one of the two kinds of history file. A file covers one UTC day
// or one UTC year, and its name is the layout applied to that.
type fileKind struct {
	layout      string
	years, days int           // what one file covers
	slot        time.Duration // one line stands for this long
	keep        time.Duration
}

var (
	minuteFiles = fileKind{layout: "minute-20060102.jsonl", days: 1, slot: time.Minute, keep: week}
	hourFiles   = fileKind{layout: "hour-2006.jsonl", years: 1, slot: time.Hour, keep: year}
)

// slotOf is the beginning of the slot at falls into, by wall time.
func (k fileKind) slotOf(at time.Time) time.Time {
	unix := at.Unix()
	return time.Unix(unix-unix%int64(k.slot/time.Second), 0).UTC()
}

// expired says whether everything the file starting at start can hold is
// older than its kind is kept.
func (k fileKind) expired(start, now time.Time) bool {
	return !start.AddDate(k.years, 0, k.days).After(now.Add(-k.keep))
}

// History keeps samples in files: by minute for a week, by hour for a year.
// Files are only appended to and deleted whole. It is safe for concurrent
// use; a second process may append at the same time.
type History struct {
	dir string
	mu  sync.Mutex
}

// OpenHistory returns the history kept in dir. The folder is created on the
// first write.
func OpenHistory(dir string) *History { return &History{dir: dir} }

// Append adds one sample to its day's minutes.
func (h *History) Append(s Sample) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.write(minuteFiles, []Sample{s})
}

// Tidy writes the line of every hour that is over and has none, then deletes
// the files that are too old. If the hours cannot be written, nothing is
// deleted.
func (h *History) Tidy(now time.Time) error {
	h.mu.Lock()
	defer h.mu.Unlock()

	// Every minute there is, not only the last week's: after a long time off,
	// the oldest ones are deleted below.
	var from time.Time
	written, err := h.read(hourFiles, from, now)
	if err != nil {
		return err
	}
	missing, err := h.hoursNotIn(written, from, now)
	if err != nil {
		return err
	}
	missing = slices.DeleteFunc(missing, func(s Sample) bool {
		over := !s.At.Add(time.Hour).After(now)
		return !over || s.At.Before(now.Add(-year))
	})
	if err := h.write(hourFiles, missing); err != nil {
		return err
	}
	return errors.Join(h.deleteExpired(minuteFiles, now), h.deleteExpired(hourFiles, now))
}

// Load returns the period that ends now, averaged into at most maxPoints steps.
func (h *History) Load(p Period, now time.Time, maxPoints int) (Series, error) {
	if maxPoints < 1 {
		return Series{}, fmt.Errorf("mac load history: %d points asked for", maxPoints)
	}
	var length time.Duration
	kind := minuteFiles
	switch p {
	case PeriodHour:
		length = time.Hour
	case PeriodDay:
		length = 24 * time.Hour
	case PeriodWeek:
		length = week
	case PeriodYear:
		length, kind = year, hourFiles
	default:
		return Series{}, errors.New("mac load history: unknown period")
	}
	now = now.Round(0) // wall time only
	start := now.Add(-length)

	h.mu.Lock()
	defer h.mu.Unlock()
	samples, err := h.read(kind, start, now)
	if err != nil {
		return Series{}, err
	}
	if p == PeriodYear {
		missing, err := h.hoursNotIn(samples, start, now)
		if err != nil {
			return Series{}, err
		}
		samples = append(samples, missing...)
	}

	slots := int(length / kind.slot)
	step := kind.slot * time.Duration((slots+maxPoints-1)/maxPoints)
	return Series{Start: start, End: now, Step: step, Points: inSteps(samples, start, now, step)}, nil
}

// inSteps averages the samples after start and up to end into steps counted
// from start.
func inSteps(samples []Sample, start, end time.Time, step time.Duration) []Sample {
	groups := map[int64][]Sample{}
	for _, s := range samples {
		if s.At.After(start) && !s.At.After(end) {
			i := int64((s.At.Sub(start) - 1) / step)
			groups[i] = append(groups[i], s)
		}
	}
	points := make([]Sample, 0, len(groups))
	for i, group := range groups {
		points = append(points, average(start.Add(time.Duration(i)*step), group))
	}
	sortByTime(points)
	return points
}

// Newest returns the last minute collected in the week before now, with that
// minute's time; false when there is none.
func (h *History) Newest(now time.Time) (Sample, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	from := now.Add(-week)
	samples, err := h.read(minuteFiles, from, now)
	if err != nil {
		return Sample{}, false, err
	}
	samples = slices.DeleteFunc(samples, func(s Sample) bool { return s.At.Before(from) || s.At.After(now) })
	if len(samples) == 0 {
		return Sample{}, false, nil
	}
	return slices.MaxFunc(samples, func(a, b Sample) int { return a.At.Compare(b.At) }), true, nil
}

// hoursNotIn averages the minutes between from and to into hours, and returns
// those that written does not have, oldest first. The last one may still be
// running.
func (h *History) hoursNotIn(written []Sample, from, to time.Time) ([]Sample, error) {
	minutes, err := h.read(minuteFiles, from, to)
	if err != nil {
		return nil, err
	}
	has := make(map[time.Time]bool, len(written))
	for _, s := range written {
		has[s.At] = true
	}
	groups := map[time.Time][]Sample{}
	for _, s := range minutes {
		if hour := hourFiles.slotOf(s.At); !has[hour] {
			groups[hour] = append(groups[hour], s)
		}
	}
	hours := make([]Sample, 0, len(groups))
	for hour, group := range groups {
		s := average(hour, group)
		s.CPUPeak = highest(group, func(s Sample) *float64 { return s.CPU })
		hours = append(hours, s)
	}
	sortByTime(hours)
	return hours, nil
}

func sortByTime(samples []Sample) {
	slices.SortFunc(samples, func(a, b Sample) int { return a.At.Compare(b.At) })
}

// average makes one point of several. An absent number is left out, and the
// pressure is the worst one.
func average(at time.Time, samples []Sample) Sample {
	out := Sample{
		At:               at,
		CPU:              mean(samples, func(s Sample) *float64 { return s.CPU }),
		CPUPeak:          highest(samples, func(s Sample) *float64 { return s.CPUPeak }),
		MemUsed:          mean(samples, func(s Sample) *uint64 { return s.MemUsed }),
		MemTotal:         mean(samples, func(s Sample) *uint64 { return s.MemTotal }),
		SwapUsed:         mean(samples, func(s Sample) *uint64 { return s.SwapUsed }),
		DiskFree:         mean(samples, func(s Sample) *uint64 { return s.DiskFree }),
		DiskTotal:        mean(samples, func(s Sample) *uint64 { return s.DiskTotal }),
		ReadPerSecond:    mean(samples, func(s Sample) *float64 { return s.ReadPerSecond }),
		WrittenPerSecond: mean(samples, func(s Sample) *float64 { return s.WrittenPerSecond }),
	}
	for _, s := range samples {
		if severity(s.Pressure) > severity(out.Pressure) {
			out.Pressure = s.Pressure
		}
	}
	return out
}

func mean[N uint64 | float64](samples []Sample, field func(Sample) *N) *N {
	var sum, count N
	for _, s := range samples {
		if v := field(s); v != nil {
			sum += *v
			count++
		}
	}
	if count == 0 {
		return nil
	}
	return new(sum / count)
}

func highest(samples []Sample, field func(Sample) *float64) *float64 {
	var top *float64
	for _, s := range samples {
		if v := field(s); v != nil && (top == nil || *v > *top) {
			top = v
		}
	}
	return top
}

func severity(p Pressure) int {
	return slices.Index([]Pressure{PressureNormal, PressureWarning, PressureCritical}, p)
}

// line is a sample as the files hold it.
type line struct {
	At               int64    `json:"t"` // Unix seconds
	CPU              *float64 `json:"c,omitempty"`
	CPUPeak          *float64 `json:"cp,omitempty"`
	MemUsed          *uint64  `json:"m,omitempty"`
	MemTotal         *uint64  `json:"mt,omitempty"`
	SwapUsed         *uint64  `json:"s,omitempty"`
	Pressure         Pressure `json:"p,omitempty"`
	DiskFree         *uint64  `json:"df,omitempty"`
	DiskTotal        *uint64  `json:"dt,omitempty"`
	ReadPerSecond    *float64 `json:"r,omitempty"`
	WrittenPerSecond *float64 `json:"w,omitempty"`
}

func lineOf(s Sample) line {
	return line{
		At: s.At.Unix(), CPU: s.CPU, CPUPeak: s.CPUPeak,
		MemUsed: s.MemUsed, MemTotal: s.MemTotal, SwapUsed: s.SwapUsed, Pressure: s.Pressure,
		DiskFree: s.DiskFree, DiskTotal: s.DiskTotal,
		ReadPerSecond: s.ReadPerSecond, WrittenPerSecond: s.WrittenPerSecond,
	}
}

func (l line) sample() Sample {
	return Sample{
		At: time.Unix(l.At, 0).UTC(), CPU: l.CPU, CPUPeak: l.CPUPeak,
		MemUsed: l.MemUsed, MemTotal: l.MemTotal, SwapUsed: l.SwapUsed, Pressure: l.Pressure,
		DiskFree: l.DiskFree, DiskTotal: l.DiskTotal,
		ReadPerSecond: l.ReadPerSecond, WrittenPerSecond: l.WrittenPerSecond,
	}
}

// write appends the samples to the files they belong to, one write a file.
func (h *History) write(k fileKind, samples []Sample) error {
	var names []string
	chunks := map[string][]byte{}
	for _, s := range samples {
		data, err := json.Marshal(lineOf(s))
		if err != nil {
			return fmt.Errorf("mac load history: %w", err)
		}
		name := s.At.UTC().Format(k.layout)
		if _, ok := chunks[name]; !ok {
			names = append(names, name)
		}
		chunks[name] = append(append(chunks[name], data...), '\n')
	}
	for _, name := range names {
		if err := h.appendTo(name, chunks[name]); err != nil {
			return withoutPath(name, err)
		}
	}
	return nil
}

func (h *History) appendTo(name string, data []byte) (err error) {
	if err := os.MkdirAll(h.dir, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(h.dir, name), os.O_APPEND|os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()

	info, err := f.Stat()
	if err != nil {
		return err
	}
	// A write cut short left half a line: start on a new one.
	if size := info.Size(); size > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, size-1); err != nil {
			return err
		}
		if last[0] != '\n' {
			data = append([]byte{'\n'}, data...)
		}
	}
	_, err = f.Write(data)
	return err
}

// read returns what the files that overlap from..to hold, one sample a slot,
// each at the beginning of its slot, in no order. Lines that are not samples
// are skipped.
func (h *History) read(k fileKind, from, to time.Time) ([]Sample, error) {
	files, err := h.files(k)
	if err != nil {
		return nil, err
	}
	slots := map[time.Time]Sample{}
	for name, start := range files {
		if start.After(to) || !start.AddDate(k.years, 0, k.days).After(from) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(h.dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue // another process deleted it
		}
		if err != nil {
			return nil, withoutPath(name, err)
		}
		for raw := range bytes.Lines(data) {
			var l line
			if json.Unmarshal(raw, &l) != nil || l.At <= 0 {
				continue
			}
			s := l.sample()
			s.At = k.slotOf(s.At)
			// The first one counts, unless it came from a daemon that had
			// just started and had no CPU number yet.
			if had, ok := slots[s.At]; !ok || had.CPU == nil {
				slots[s.At] = s
			}
		}
	}
	samples := make([]Sample, 0, len(slots))
	for _, s := range slots {
		samples = append(samples, s)
	}
	return samples, nil
}

// files are the history files of one kind, by name, with the time each starts.
func (h *History) files(k fileKind) (map[string]time.Time, error) {
	entries, err := os.ReadDir(h.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, withoutPath("folder", err)
	}
	files := map[string]time.Time{}
	for _, e := range entries {
		if start, err := time.Parse(k.layout, e.Name()); err == nil && e.Type().IsRegular() {
			files[e.Name()] = start
		}
	}
	return files, nil
}

func (h *History) deleteExpired(k fileKind, now time.Time) error {
	files, err := h.files(k)
	if err != nil {
		return err
	}
	var errs []error
	for name, start := range files {
		if !k.expired(start, now) {
			continue
		}
		if err := os.Remove(filepath.Join(h.dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, withoutPath(name, err))
		}
	}
	return errors.Join(errs...)
}

// withoutPath names the file but not where it is: the path holds the user's
// and the workspace's names.
func withoutPath(name string, err error) error {
	if pathErr, ok := errors.AsType[*fs.PathError](err); ok {
		err = fmt.Errorf("%s: %w", pathErr.Op, pathErr.Err)
	}
	return fmt.Errorf("mac load history: %s: %w", name, err)
}
