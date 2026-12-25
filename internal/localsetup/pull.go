package localsetup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"watchtower/internal/fsutil"
	"watchtower/internal/localonly"
	"watchtower/internal/ollama"
)

const (
	pullTick = time.Second
	// pullPolicyEvery is how often a running download reads the policy again.
	pullPolicyEvery = 30 * time.Second
	// pullRetryAfter and pullSilence hold only in the window after a sleep.
	pullRetryAfter = 10 * time.Second // from a break to the next request
	pullSilence    = 30 * time.Second // a stream without a line for so long is dead
	// pullPatience is how long a new download waits for the lock, which a
	// look at the state holds for a moment.
	pullPatience = 250 * time.Millisecond
	cancelPoll   = 20 * time.Millisecond
)

// refusal is an answer whose text the owner reads as it is.
type refusal string

func (r refusal) Error() string { return string(r) }

var errStalled = refusal("The download isn't moving")

// Puller downloads a model with Ollama, once at a time on this computer: a
// second one for the same model follows the first and takes over when its
// process ends.
type Puller struct {
	Dir     string // holds the lock, the state and the requests to cancel
	Pull    func(ctx context.Context, model string, progress func(ollama.PullProgress)) error
	Allowed func() error // the organization's policy, as it is now
	Machine func() (Machine, error)
	// Installed lists the models Ollama has. It is asked only when the disk
	// is too small for a download.
	Installed func(ctx context.Context) []string

	// The rest is for tests; the zero values are the real ones.
	Now        func() time.Time
	Stall      time.Duration    // no progress for so long is a failure
	SleepGap   time.Duration    // a longer gap between two ticks was a sleep
	WakeWindow time.Duration    // after a sleep a broken stream is asked for again for so long
	Ticks      <-chan time.Time // once a second
}

// Run downloads m, or follows its download that already runs, and calls out
// with the state at least once a second and at the end. An error with a zero
// state is a refusal: nothing was asked for. When ctx ends, the state stays
// PullRunning, and the next Run goes on.
func (p Puller) Run(ctx context.Context, m Model, out func(PullState)) (PullState, error) {
	if err := p.refuse(ctx, m); err != nil {
		return PullState{}, err
	}
	if p.Now == nil {
		p.Now = time.Now
	}
	if p.Stall == 0 {
		p.Stall = 5 * time.Minute
	}
	if p.SleepGap == 0 {
		p.SleepGap = 2 * time.Minute
	}
	if p.WakeWindow == 0 {
		p.WakeWindow = 5 * time.Minute
	}
	if p.Ticks == nil {
		ticker := time.NewTicker(pullTick)
		defer ticker.Stop()
		p.Ticks = ticker.C
	}
	if err := os.MkdirAll(p.Dir, 0o700); err != nil {
		return PullState{}, fmt.Errorf("creating the settings folder: %w", err)
	}

	// before is the download that was over when this one came: its result is
	// not the one to wait for.
	before, waited := "", false
	for {
		unlock, free, err := p.lock(ctx, waited)
		if err != nil {
			return PullState{}, err
		}
		cur, ok := readPullFile(p.Dir)
		if free {
			defer unlock()
			if ok && waited && cur.ID != before {
				return p.takeOver(ctx, m, cur, out)
			}
			return p.begin(ctx, m, cur, ok, out)
		}
		if ok && !cur.final() && cur.Model != m.Tag {
			return PullState{}, alreadyDownloading(cur.Model)
		}
		if ok && !waited && cur.final() {
			before = cur.ID
		}
		waited = true
		switch {
		case !ok || cur.ID == before: // the other one has not written its state yet
			out(PullState{Model: m.Tag, State: PullRunning})
		case cur.final():
			out(cur)
			return cur, nil
		default:
			out(cur)
		}
		select {
		case <-ctx.Done():
			return cur, ctx.Err()
		case <-p.Ticks:
		}
	}
}

func (p Puller) lock(ctx context.Context, waited bool) (unlock func(), free bool, err error) {
	if waited {
		return fsutil.TryLockFile(pullLock(p.Dir))
	}
	limited, cancel := context.WithTimeout(ctx, pullPatience)
	defer cancel()
	unlock, err = fsutil.LockFile(limited, pullLock(p.Dir))
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return nil, false, nil
	}
	return unlock, err == nil, err
}

func alreadyDownloading(tag string) error {
	name := tag
	if m, ok := Find(tag); ok {
		name = m.Name
	}
	return refusal(name + " is already downloading")
}

// refuse says why m cannot be downloaded to this computer.
func (p Puller) refuse(ctx context.Context, m Model) error {
	if err := p.Allowed(); err != nil {
		return err
	}
	machine, err := p.Machine()
	if err != nil {
		return err
	}
	list := Models()
	i := slices.Index(list, m)
	if i < 0 {
		return fmt.Errorf("%q is not a tested model", m.Tag)
	}
	judged := Judge(list, machine, nil, "")
	if !slices.ContainsFunc(judged, func(j Judged) bool { return j.FitsMemory }) {
		return refusal("No tested model fits this Mac")
	}
	if !judged[i].FitsMemory {
		return refusal("Needs more memory than this Mac has.")
	}
	// What an earlier try left in Ollama takes its place on the disk already.
	room := machine
	if cur, ok := readPullFile(p.Dir); ok && cur.Model == m.Tag && cur.State != PullDone {
		room.FreeBytes += cur.Done
	}
	if Judge(list, room, nil, "")[i].FitsDisk || Judge(list, room, p.Installed(ctx), "")[i].FitsDisk {
		return nil
	}
	return refusal(m.DiskText(machine.FreeGB()))
}

// begin starts a download with the lock held, or goes on with a stopped one.
func (p Puller) begin(ctx context.Context, m Model, cur PullState, ok bool, out func(PullState)) (PullState, error) {
	st := PullState{ID: newPullID(), Model: m.Tag, State: PullRunning}
	if ok && cur.Model == m.Tag && cur.State != PullDone {
		st.Done, st.Total = cur.Done, cur.Total // Ollama goes on from there
		if !cur.final() && !cancelAsked(p.Dir, cur.ID) {
			return p.download(ctx, cur, out)
		}
	}
	if err := removeCancels(p.Dir); err != nil {
		return PullState{}, err
	}
	return p.download(ctx, st, out)
}

// takeOver ends the following of cur, whose process let go of the lock: with
// its result, or by going on in its place. A cancel comes first.
func (p Puller) takeOver(ctx context.Context, m Model, cur PullState, out func(PullState)) (PullState, error) {
	switch {
	case cur.final():
		out(cur)
		return cur, nil
	case cur.Model != m.Tag:
		return PullState{}, alreadyDownloading(cur.Model)
	case cancelAsked(p.Dir, cur.ID):
		cur.State = PullCancelled
		out(cur)
		return cur, writePullFile(p.Dir, cur)
	}
	return p.download(ctx, cur, out)
}

// Cancel stops the download, whoever runs it, and returns its final state. A
// failed or stopped one is put away as cancelled; one that was done first
// stays done.
func (p Puller) Cancel(ctx context.Context) (PullState, error) {
	var asked PullState
	for {
		cur, live, ok := ReadPull(p.Dir)
		over := cur.State == PullDone || cur.State == PullCancelled
		switch {
		case ok && asked.ID != "" && cur.ID != asked.ID:
			// A new download took its place, so nobody goes on with it.
			asked.State = PullCancelled
			return asked, nil
		case !ok && !live:
			return PullState{}, refusal("There is no download to cancel")
		case ok && over && (!live || cur.ID == asked.ID):
			return cur, nil
		case ok && !over && (!live || !cur.final()):
			if asked.ID == "" {
				if err := askCancel(p.Dir, cur.ID); err != nil {
					return PullState{}, err
				}
				asked = cur
			}
			if err := p.putAway(cur.ID); err != nil {
				return PullState{}, err
			}
			if st, ok := readPullFile(p.Dir); ok && st.ID == cur.ID && st.State == PullCancelled {
				return st, nil
			}
		}
		// Else a process just begins or just ends: its state comes next.
		select {
		case <-ctx.Done():
			return PullState{}, ctx.Err()
		case <-time.After(cancelPoll):
		}
	}
}

// putAway writes PullCancelled when no process holds the lock.
func (p Puller) putAway(id string) error {
	unlock, free, err := fsutil.TryLockFile(pullLock(p.Dir))
	if err != nil || !free {
		return err
	}
	defer unlock()
	cur, ok := readPullFile(p.Dir)
	if !ok || cur.ID != id || cur.State == PullDone || cur.State == PullCancelled {
		return nil
	}
	cur.State, cur.Error, cur.ErrorKind = PullCancelled, "", ""
	return writePullFile(p.Dir, cur)
}

// download runs st's download with the lock held.
func (p Puller) download(ctx context.Context, st PullState, out func(PullState)) (PullState, error) {
	w := &pullWorker{Puller: p, out: out, st: st, saved: st, best: st.Done, last: p.Now().Round(0)}
	if err := writePullFile(p.Dir, st); err != nil {
		return PullState{}, err
	}
	if err := p.Allowed(); err != nil {
		return w.finish(PullFailed, PullPolicy, err.Error())
	}
	out(st)
	w.start(ctx)
	defer w.stop()
	for !w.over {
		var lines chan ollama.PullProgress
		var ended chan error
		if w.stream != nil {
			lines, ended = w.stream.lines, w.stream.ended
		}
		select {
		case <-ctx.Done():
			return w.st, ctx.Err()
		case line := <-lines:
			w.line(line)
		case err := <-ended:
			w.stream.cancel()
			w.stream = nil
			if err != nil && ctx.Err() != nil {
				return w.st, ctx.Err()
			}
			w.look()
			w.ended(err)
		case <-p.Ticks:
			w.tick(ctx)
		}
	}
	return w.st, w.err
}

// pullWorker is one download in one process. Its times are on a clock of its
// own: wall time since the start, sleep included, that never goes back.
type pullWorker struct {
	Puller
	out  func(PullState)
	over bool  // st is final
	err  error // the final state could not be written

	st, saved PullState
	stream    *pullStream // nil between two tries

	last    time.Time     // the wall clock at the last look
	clock   time.Duration // the own clock at the last look
	policy  time.Duration // the last look at the policy
	heard   time.Duration // the stream's last line or start, or the last waking
	moved   time.Duration // the last progress, or the last waking
	awake   time.Duration // the end of the window after a sleep
	retryAt time.Duration

	prev    ollama.PullProgress // this stream's last line
	best    int64               // the most bytes seen done
	lastErr error               // the last break since the last progress
}

type pullStream struct {
	cancel context.CancelFunc
	lines  chan ollama.PullProgress
	ended  chan error
}

func (w *pullWorker) start(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	s := &pullStream{cancel: cancel, lines: make(chan ollama.PullProgress), ended: make(chan error, 1)}
	pull, tag := w.Pull, w.st.Model
	go func() {
		s.ended <- pull(ctx, tag, func(line ollama.PullProgress) {
			select {
			case s.lines <- line:
			case <-ctx.Done():
			}
		})
	}()
	w.stream, w.prev, w.heard = s, ollama.PullProgress{}, w.clock
}

// stop ends the stream and waits for it, so that two never run at once.
func (w *pullWorker) stop() {
	if w.stream == nil {
		return
	}
	w.stream.cancel()
	<-w.stream.ended
	w.stream = nil
}

// now is the own clock's time.
func (w *pullWorker) now() time.Duration {
	// Round(0): the monotonic clock stands still while the Mac sleeps.
	return w.clock + max(0, w.Now().Round(0).Sub(w.last))
}

// look moves the clock on and notices a sleep. A stream may break before the
// first tick after the waking, so a break looks too.
func (w *pullWorker) look() {
	now := w.now()
	slept := now-w.clock > w.SleepGap
	w.last, w.clock = w.Now().Round(0), now
	if slept {
		w.awake = now + w.WakeWindow
		w.heard, w.moved = now, now
	}
}

func (w *pullWorker) inWindow() bool { return w.clock < w.awake }

func (w *pullWorker) line(line ollama.PullProgress) {
	w.heard = w.now()
	// A new try names again what is there already, and Ollama repeats itself
	// while nothing comes in: neither is progress.
	more := line.Done > w.best || line.Total == w.prev.Total && line.Done > w.prev.Done
	if more || checking(line) && line.Status != w.prev.Status {
		w.moved, w.lastErr = w.heard, nil
	}
	w.best, w.prev = max(w.best, line.Done), line
	if line.Total > 0 {
		w.st.Done, w.st.Total = line.Done, line.Total
	}
}

// checking: all bytes are there, and Ollama checks and stores them.
func checking(line ollama.PullProgress) bool {
	return line.Total > 0 && line.Done >= line.Total && !strings.HasPrefix(line.Status, "pulling")
}

// ended handles the end of a stream; nil: Ollama has the model.
func (w *pullWorker) ended(err error) {
	switch {
	case err == nil:
		w.st.Done = w.st.Total
		w.end(PullDone, "", "")
	case w.inWindow():
		w.lastErr, w.retryAt = err, w.clock+pullRetryAfter
	default:
		w.fail(err)
	}
}

func (w *pullWorker) tick(ctx context.Context) {
	w.look()
	if cancelAsked(w.Dir, w.st.ID) {
		w.end(PullCancelled, "", "")
		return
	}
	if w.clock-w.policy >= pullPolicyEvery {
		w.policy = w.clock
		if err := w.Allowed(); err != nil {
			w.end(PullFailed, PullPolicy, err.Error())
			return
		}
	}
	if w.stream != nil && w.inWindow() && w.clock-w.heard >= pullSilence && !checking(w.prev) {
		w.stop()
		w.ended(errStalled)
	}
	switch {
	case w.stream == nil && !w.inWindow():
		w.fail(w.lastErr)
	case w.stream == nil && w.clock >= w.retryAt:
		w.start(ctx)
	case w.stream != nil && w.clock-w.moved >= w.Stall:
		if w.lastErr != nil {
			w.fail(w.lastErr)
		} else {
			w.fail(errStalled)
		}
	}
	if w.over {
		return
	}
	if w.st != w.saved && writePullFile(w.Dir, w.st) == nil {
		w.saved = w.st // a write that failed is tried again at the next tick
	}
	w.out(w.st)
}

// fail ends the download with err, unless a cancel was asked for meanwhile.
func (w *pullWorker) fail(err error) {
	if cancelAsked(w.Dir, w.st.ID) {
		w.end(PullCancelled, "", "")
		return
	}
	kind, text := pullFailure(err)
	w.end(PullFailed, kind, text)
}

// end stops the stream before it writes the final state: after that, others
// may start.
func (w *pullWorker) end(state, kind, text string) {
	w.stop()
	w.over = true
	w.st.State, w.st.ErrorKind, w.st.Error = state, kind, text
	w.err = writePullFile(w.Dir, w.st)
	w.out(w.st)
}

func (w *pullWorker) finish(state, kind, text string) (PullState, error) {
	w.end(state, kind, text)
	return w.st, w.err
}

func pullFailure(err error) (kind, text string) {
	var said *ollama.PullError
	switch {
	case errors.Is(err, errStalled):
		return PullStalled, errStalled.Error()
	case !errors.As(err, &said):
		return PullOther, localonly.ReasonOf(ollama.AnswerOf(err)).Text()
	case offline(said.Message):
		return PullOffline, said.Message
	}
	return PullOther, said.Message
}

// offline recognises a message about this computer's connection: a name that
// cannot be looked up, or no way to the network.
func offline(message string) bool {
	message = strings.ToLower(message)
	return slices.ContainsFunc([]string{
		"no such host", "nodename nor servname", "name resolution", "server misbehaving",
		"network is unreachable", "network is down", "no route to host",
	}, func(s string) bool { return strings.Contains(message, s) }) ||
		strings.Contains(message, "dial tcp: lookup ") && strings.Contains(message, "timeout")
}
