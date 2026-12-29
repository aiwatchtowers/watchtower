package macload

import (
	"context"
	"errors"
	"sync"
	"time"
)

const (
	// liveFresh is how long everyone who asks gets the same live sample.
	liveFresh = time.Second
	// A live sample needs two readings at least liveGap apart. An earlier
	// one, up to liveReach old, serves as the first.
	liveGap   = 500 * time.Millisecond
	liveReach = 10 * time.Second
	// sampleAt is where in its minute the minute sample is taken. In the
	// middle, a timer that is a little off still hits the right minute.
	sampleAt = 30 * time.Second
	// minBaseline is the shortest time that says something about a minute.
	// A daemon started just before sampleAt has less.
	minBaseline = 10 * time.Second
	// readTimeout ends the wait for a reader that hangs.
	readTimeout = 10 * time.Second
)

// Options are what a Service works with. All of them are required.
type Options struct {
	Reader  Reader
	History *History
	Enabled func() bool // the owner's switch, asked each time; safe for concurrent use
	Now     func() time.Time
	Logf    func(string, ...any)
}

// Service samples the load once a minute for the history, and on request for
// whoever is looking. It is safe for concurrent use.
type Service struct {
	o Options
	// reading is held for the length of one reading, also one that hangs and
	// that nobody waits for any more, so there is never a second beside it.
	reading chan struct{}

	mu sync.Mutex
	// minute and live are the previous readings of the two kinds of sample,
	// kept apart so that viewers never change a minute's average.
	minute, live Counters
	liveSample   Sample    // the one taken at live
	sampling     *sampling // the live sampling that runs now
	answered     bool      // the reader has answered at least once
	unsupported  bool      // ... that this machine cannot be read
}

// sampling is one live sampling and, once done is closed, its result.
type sampling struct {
	done   chan struct{}
	sample Sample
	on     bool
	err    error
}

var errReaderHangs = errors.New("mac load: the counters did not answer")

func NewService(o Options) *Service {
	return &Service{o: o, reading: make(chan struct{}, 1)}
}

// Enabled says whether the switch is on. While it is off the previous
// readings are dropped: no number may span the time off.
func (s *Service) Enabled() bool {
	on := s.o.Enabled()
	if !on {
		s.mu.Lock()
		s.minute, s.live, s.liveSample = Counters{}, Counters{}, Sample{}
		s.mu.Unlock()
	}
	return on
}

// Load returns the collected history, whether or not the switch is on.
func (s *Service) Load(p Period, maxPoints int) (Series, error) {
	return s.o.History.Load(p, s.o.Now(), maxPoints)
}

// Newest returns the last minute collected, whether or not the switch is on.
func (s *Service) Newest() (Sample, bool, error) {
	return s.o.History.Newest(s.o.Now())
}

// Run takes one sample a minute while the switch is on, and tidies the
// history at start and each hour. It returns when ctx ends, or once the
// reader says that this machine cannot be read.
func (s *Service) Run(ctx context.Context) {
	var historyLog, readLog hourly
	// reading is one reading and the one before it.
	reading := func() (prev, cur Counters, ok bool) {
		cur, err := s.read(ctx)
		if err != nil {
			if ctx.Err() == nil && !errors.Is(err, ErrUnsupported) {
				readLog.log(s.o, err)
			}
			return Counters{}, Counters{}, false
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		prev, s.minute = s.minute, cur
		return prev, cur, true
	}

	if s.Enabled() {
		reading() // so that the first sample has a CPU number
	}
	var sampled, tidied time.Time // the last minute and hour done, by wall time
	for !s.Unsupported() {
		if hour := hourFiles.slotOf(s.o.Now()); !hour.Equal(tidied) {
			tidied = hour
			if err := s.o.History.Tidy(s.o.Now()); err != nil {
				historyLog.log(s.o, err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(untilSample(s.o.Now(), sampled)):
		}
		minute := minuteFiles.slotOf(s.o.Now())
		if minute.Equal(sampled) {
			continue // the clock was set back a little
		}
		sampled = minute
		if !s.Enabled() {
			continue
		}
		if prev, cur, ok := reading(); ok {
			if cur.At.Sub(prev.At) < minBaseline {
				prev = Counters{} // no CPU and no speeds
			}
			if err := s.o.History.Append(Between(prev, cur)); err != nil {
				historyLog.log(s.o, err)
			}
		}
	}
}

// untilSample is the wait for the next minute's sample when the last one was
// for the minute sampled.
func untilSample(now, sampled time.Time) time.Duration {
	minute := minuteFiles.slotOf(now)
	at := minute.Add(sampleAt)
	if minute.Equal(sampled) || !now.Before(at) {
		at = at.Add(time.Minute)
	}
	return at.Sub(now)
}

// hourly logs at most one error an hour.
type hourly struct{ last time.Time }

func (h *hourly) log(o Options, err error) {
	now := o.Now()
	if !h.last.IsZero() && now.Sub(h.last) < time.Hour {
		return
	}
	h.last = now
	o.Logf("%v", err)
}

// Live returns the load now; false means that the switch is off. Callers at
// the same moment share one sampling. The first one after a pause takes half
// a second.
func (s *Service) Live(ctx context.Context) (Sample, bool, error) {
	if !s.Enabled() {
		return Sample{}, false, nil
	}
	s.mu.Lock()
	if age := wallBetween(s.live.At, s.o.Now()); age >= 0 && age < liveFresh {
		defer s.mu.Unlock()
		return s.liveSample, true, nil
	}
	run := s.sampling
	if run == nil {
		run = &sampling{done: make(chan struct{})}
		s.sampling = run
		// Not on ctx: when the first caller leaves, the others still wait.
		go func() {
			run.sample, run.on, run.err = s.sampleLive()
			s.mu.Lock()
			s.sampling = nil
			s.mu.Unlock()
			close(run.done)
		}()
	}
	s.mu.Unlock()

	select {
	case <-run.done:
		return run.sample, run.on, run.err
	case <-ctx.Done():
		return Sample{}, true, ctx.Err()
	}
}

func (s *Service) sampleLive() (Sample, bool, error) {
	cur, err := s.read(context.Background())
	if err != nil {
		return Sample{}, true, err
	}
	s.mu.Lock()
	prev := s.live
	s.mu.Unlock()
	if gap := wallBetween(prev.At, cur.At); gap < liveGap || gap > liveReach {
		time.Sleep(liveGap)
		if !s.Enabled() {
			return Sample{}, false, nil
		}
		prev = cur
		if cur, err = s.read(context.Background()); err != nil {
			return Sample{}, true, err
		}
	}
	sample := Between(prev, cur)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.live, s.liveSample = cur, sample
	return sample, true, nil
}

// wallBetween is the time from a to b by wall time: the monotonic clock
// stands still while the Mac sleeps.
func wallBetween(a, b time.Time) time.Duration { return b.Round(0).Sub(a.Round(0)) }

// read takes one reading. It gives up when ctx ends or the reader hangs; a
// reading that comes after that is dropped.
func (s *Service) read(ctx context.Context) (Counters, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, readTimeout, errReaderHangs)
	defer cancel()
	select {
	case s.reading <- struct{}{}:
	case <-ctx.Done():
		return Counters{}, context.Cause(ctx)
	}
	type result struct {
		c   Counters
		err error
	}
	done := make(chan result, 1)
	go func() {
		c, err := s.o.Reader.Read()
		s.mu.Lock()
		s.answered, s.unsupported = true, errors.Is(err, ErrUnsupported)
		s.mu.Unlock()
		<-s.reading
		done <- result{c, err}
	}()
	select {
	case r := <-done:
		return r.c, r.err
	case <-ctx.Done():
		return Counters{}, context.Cause(ctx)
	}
}

// Unsupported says whether the reader answered that this machine's load cannot
// be read. It takes no sample: false until the reader was asked.
func (s *Service) Unsupported() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.unsupported
}

// canRead says whether this machine's load can be read. It takes a sample
// only when the reader has never been asked.
func (s *Service) canRead(ctx context.Context) bool {
	s.mu.Lock()
	answered, unsupported := s.answered, s.unsupported
	s.mu.Unlock()
	if !answered {
		_, _, err := s.Live(ctx)
		return !errors.Is(err, ErrUnsupported)
	}
	return !unsupported
}
