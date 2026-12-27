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
	"watchtower/internal/harness/localserver"
	"watchtower/internal/localonly"
)

const (
	pullTick = time.Second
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
	Pull    func(ctx context.Context, model string, progress func(localserver.PullProgress)) error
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
	// before is the download that was over when this one came, or was to be:
	// its result is not the one to wait for. Any other one that the lock
	// brings is followed, so a cancel in the meantime ends this one too.
	before := ""
	if cur, ok := readPullFile(p.Dir); ok && (cur.final() || cur.Model != m.Tag || cancelAsked(p.Dir, cur.ID)) {
		before = cur.ID
	}
	if err := p.refuse(m); err != nil {
		return PullState{}, err
	}
	// A download that runs already has its place on the disk.
	diskFits := false
	if !pullLive(p.Dir) {
		if err := p.refuseDisk(ctx, m); err != nil {
			return PullState{}, err
		}
		diskFits = true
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

	for waited := false; ; waited = true {
		unlock, free, err := p.lock(ctx, waited)
		if err != nil {
			return PullState{}, err
		}
		cur, ok := readPullFile(p.Dir)
		if free {
			defer unlock()
			followed := ok && cur.ID != before
			if followed && (cur.final() || cur.Model != m.Tag || cancelAsked(p.Dir, cur.ID)) {
				return p.endWith(m, cur, out)
			}
			if !diskFits {
				if err := p.refuseDisk(ctx, m); err != nil && followed {
					cur.State, cur.ErrorKind, cur.Error = PullFailed, PullServer, err.Error()
					out(cur)
					return cur, writePullFile(p.Dir, cur)
				} else if err != nil {
					return PullState{}, err
				}
			}
			if followed {
				return p.download(ctx, m, cur, out)
			}
			return p.begin(ctx, m, cur, ok, out)
		}
		if ok && !cur.final() && cur.Model != m.Tag {
			return PullState{}, alreadyDownloading(cur.Model)
		}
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

// refuse says why m is not for this computer, whatever the disk says.
func (p Puller) refuse(m Model) error {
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
	return nil
}

// refuseDisk says that the disk is too small for m, by what is known before
// Ollama names its own numbers (pullWorker.diskShort).
func (p Puller) refuseDisk(ctx context.Context, m Model) error {
	machine, err := p.Machine()
	if err != nil {
		return err
	}
	machine.Left, _ = readPullFile(p.Dir)
	judged := Judge([]Model{m}, machine, nil, "")[0]
	if judged.FitsDisk || Judge([]Model{m}, machine, p.Installed(ctx), "")[0].FitsDisk {
		return nil
	}
	return refusal(judged.DiskText(machine.FreeGB()))
}

// begin starts a new download with the lock held.
func (p Puller) begin(ctx context.Context, m Model, cur PullState, ok bool, out func(PullState)) (PullState, error) {
	st := PullState{ID: newPullID(), Model: m.Tag, State: PullRunning}
	if ok && cur.Model == m.Tag && cur.State != PullDone {
		st.Done, st.Total = cur.Done, cur.Total // Ollama goes on from there
	}
	if err := removeCancels(p.Dir); err != nil {
		return PullState{}, err
	}
	return p.download(ctx, m, st, out)
}

// endWith ends the following of cur, which nobody may go on with.
func (p Puller) endWith(m Model, cur PullState, out func(PullState)) (PullState, error) {
	if !cur.final() && cur.Model != m.Tag {
		return PullState{}, alreadyDownloading(cur.Model)
	}
	var err error
	if !cur.final() {
		cur.State = PullCancelled
		err = writePullFile(p.Dir, cur)
	}
	out(cur)
	return cur, err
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
func (p Puller) download(ctx context.Context, m Model, st PullState, out func(PullState)) (PullState, error) {
	w := &pullWorker{Puller: p, model: m, out: out, st: st, first: st, best: st.Done}
	w.last = w.wall()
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
		var lines chan localserver.PullProgress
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
	model Model
	out   func(PullState)
	over  bool  // st is final
	err   error // the final state could not be written

	st     PullState
	first  PullState   // st at the start
	stream *pullStream // nil between two tries

	last    time.Time     // the wall clock at the last look
	clock   time.Duration // the own clock at the last look
	heard   time.Duration // the stream's last line or start, or the last waking
	moved   time.Duration // the last progress, or the last waking
	awake   time.Duration // the end of the window after a sleep
	retryAt time.Duration

	prev    localserver.PullProgress // this stream's last line
	best    int64                    // the most bytes seen done
	lastErr error                    // the last break since the last progress
	judged  int64                    // the total the disk was last judged by
}

type pullStream struct {
	cancel context.CancelFunc
	lines  chan localserver.PullProgress
	ended  chan error
}

func (w *pullWorker) start(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	s := &pullStream{cancel: cancel, lines: make(chan localserver.PullProgress), ended: make(chan error, 1)}
	pull, tag := w.Pull, w.st.Model
	go func() {
		defer cancel()
		s.ended <- pull(ctx, tag, func(line localserver.PullProgress) {
			select {
			case s.lines <- line:
			case <-ctx.Done():
			}
		})
	}()
	w.stream, w.prev, w.heard = s, localserver.PullProgress{}, w.clock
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

// wall is the time of day alone: the monotonic clock, which Sub would use
// otherwise, stands still while the Mac sleeps.
func (w *pullWorker) wall() time.Time { return w.Now().Round(0) }

// now is the own clock's time.
func (w *pullWorker) now() time.Duration { return w.at(w.wall()) }

func (w *pullWorker) at(wall time.Time) time.Duration { return w.clock + max(0, wall.Sub(w.last)) }

// look moves the clock on and notices a sleep. A stream may break before the
// first tick after the waking, so a break looks too.
func (w *pullWorker) look() {
	wall := w.wall() // read once: time between two readings would be lost
	now := w.at(wall)
	slept := now-w.clock > w.SleepGap
	w.last, w.clock = wall, now
	if slept {
		w.awake = now + w.WakeWindow
		w.heard, w.moved = now, now
	}
}

func (w *pullWorker) inWindow() bool { return w.clock < w.awake }

func (w *pullWorker) line(line localserver.PullProgress) {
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

// diskShort judges the disk by Ollama's own numbers, once they are there: what
// an earlier try left may be gone from Ollama. A tick asks, not a line: the
// first line of a download that goes on may still say 0 bytes. Later only
// another big part counts: the total grows with each part, and the bytes that
// come in take their space themselves.
func (w *pullWorker) diskShort() error {
	const bigPart = bytesPerGB
	line := w.prev
	if line.Done >= line.Total || w.judged > 0 && line.Total-w.judged < bigPart {
		return nil
	}
	w.judged = line.Total
	return w.diskUnder(needsFree(line.Total - line.Done))
}

// stalled says why nothing comes in any more. On a full disk Ollama reports no
// error, it repeats the same bytes. The spare space does not count here: the
// download may use it.
func (w *pullWorker) stalled() error {
	if err := w.diskUnder(w.prev.Total - w.prev.Done); err != nil {
		return err
	}
	return errStalled
}

// diskUnder says that the disk is too small for the rest of the download when
// less than least is free. A disk that cannot be read says nothing.
func (w *pullWorker) diskUnder(least int64) error {
	machine, err := w.Machine()
	if err != nil || machine.FreeBytes >= least {
		return nil //nolint:nilerr // it was read when the download began
	}
	need := needsFree(w.prev.Total - w.prev.Done)
	return refusal(diskText(w.model.Name, gbUp(need), machine.FreeGB()))
}

// checking: all bytes are there, and Ollama checks and stores them.
func checking(line localserver.PullProgress) bool {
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
	if err := w.Allowed(); err != nil {
		w.end(PullFailed, PullPolicy, err.Error())
		return
	}
	if err := w.diskShort(); err != nil {
		if w.first.Done > w.st.Done {
			// Ollama may just not have counted yet. With the smaller number
			// the next try would be refused before it could ask again.
			w.st.Done, w.st.Total = w.first.Done, w.first.Total
		}
		w.fail(err)
		return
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
			w.fail(w.stalled())
		}
	}
	if w.over {
		return
	}
	// Also a file that was damaged meanwhile: a cancel needs its id. A write
	// that fails is tried again at the next tick.
	if saved, ok := readPullFile(w.Dir); !ok || saved != w.st {
		_ = writePullFile(w.Dir, w.st)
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
	var said *localserver.PullError
	var own refusal
	switch {
	case errors.Is(err, errStalled):
		return PullStalled, errStalled.Error()
	case errors.As(err, &own):
		return PullServer, own.Error()
	case !errors.As(err, &said):
		return PullServer, localonly.ReasonOf(localserver.AnswerOf(err)).Text()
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
