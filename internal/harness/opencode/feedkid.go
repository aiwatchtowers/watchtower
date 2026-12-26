package opencode

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"watchtower/internal/fsutil"
	"watchtower/internal/sessionfeed"
)

const (
	// kidEvery is the least time between two exports of a session's
	// subagents' chats, which only the export has, from the end of the last
	// one; after a failed one it is rereadEvery. The session's readers share
	// it through the stamp file.
	kidEvery = 10 * time.Second
	// stampName is beside the session's config folder. Its time is when the
	// last export ended, or for one that runs when it is over at the latest;
	// it is empty but for stampFailed after one that failed.
	stampName   = "feed-export.stamp"
	stampFailed = "failed\n"
	// stampLock guards the look at the stamp and its change, never an export.
	stampLock = "feed-export.lock"
	stampWait = 2 * time.Second
	// stampPoll is how often a stamp of a running export is looked at.
	stampPoll = time.Second
)

// errSubagent is a subagent's chat that could not be read.
var errSubagent = errors.New("couldn't read OpenCode's transcript of this agent")

// kid is a subagent's chat: being exported until done is closed, then good
// for kidEvery, or rereadEvery when the export failed.
type kid struct {
	held
	cancel  context.CancelFunc
	waiters int
	done    chan struct{}
	running bool

	at     time.Time // when it ended
	parent string
	res    *sessionfeed.Result
	err    error
}

func childOf(id string) (string, bool) {
	child, ok := strings.CutPrefix(id, markerPrefix)
	return child, ok && feedID.MatchString(child)
}

// subagent is the chat of the child session whose marker in c is id. Callers
// that come while it is read share that read.
func (r *reader) subagent(ctx context.Context, c sessionfeed.Conversation, id string) (*sessionfeed.Result, error) {
	child, ok := childOf(id)
	if !ok || !feedID.MatchString(c.AgentSessionID) {
		return nil, nil
	}
	key := chatKey(c, child)
	r.mu.Lock()
	k := r.kids[key]
	if k == nil || !k.running && !r.fresh(k) {
		if c.Env == nil {
			r.mu.Unlock()
			return nil, errSubagent
		}
		if k != nil {
			r.take(&k.held)
		}
		kctx, cancel := context.WithCancel(context.WithoutCancel(ctx)) //nolint:gosec // exportKid calls it when the export ends
		k = &kid{cancel: cancel, done: make(chan struct{}), running: true}
		r.kids[key] = k
		go r.exportKid(kctx, k, key, c, child)
	}
	k.waiters++
	r.mu.Unlock()
	r.onJoin()
	select {
	case <-k.done:
	case <-ctx.Done():
		r.mu.Lock()
		defer r.mu.Unlock()
		if k.waiters--; k.waiters == 0 && k.running {
			k.cancel()
			if r.kids[key] == k {
				delete(r.kids, key) // the next caller starts its own
			}
		}
		return nil, ctx.Err()
	}
	switch {
	case k.err != nil:
		return nil, k.err
	case k.parent != c.AgentSessionID:
		return nil, nil // another conversation's
	}
	return copyOf(k.res), nil
}

func (r *reader) exportKid(ctx context.Context, k *kid, key string, c sessionfeed.Conversation, child string) {
	defer k.cancel()
	m := newMapper(child)
	m.child = true
	dir := filepath.Dir(filepath.Dir(c.Path))
	parent, err := "", r.reserve(ctx, dir)
	ran := err == nil
	if ran {
		var info exportInfo
		info, err = r.export(ctx, *c.Env, filepath.Dir(c.Path), child, m)
		parent = info.ParentID
		if errors.Is(err, errNoSession) {
			err = nil
		}
		r.settle(ctx, dir, err != nil && ctx.Err() == nil)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	defer close(k.done)
	k.running, k.at = false, r.now()
	if err != nil {
		k.err = errSubagent
	} else {
		k.parent, k.res = parent, copyOf(&sessionfeed.Result{Entries: m.entries, Skipped: m.skipped, Unknown: m.unknown})
	}
	switch {
	case r.kids[key] != k:
	case !ran:
		delete(r.kids, key) // it had no turn: that says nothing of this one
	default:
		r.hold(&k.held, sizeOf(m.entries), func() { delete(r.kids, key) })
	}
}

func (r *reader) fresh(k *kid) bool {
	age, limit := r.now().Sub(k.at), kidEvery
	if k.err != nil {
		limit = rereadEvery
	}
	return age >= 0 && age < limit
}

// reserve waits for the session's turn to export a subagent and takes it:
// the stamp then says until when at the latest. After a failure there is no
// turn for rereadEvery.
func (r *reader) reserve(ctx context.Context, dir string) error {
	for {
		unlock := r.lockStamp(ctx, dir)
		if ctx.Err() != nil {
			unlock()
			return ctx.Err()
		}
		wait, failed := r.turn(filepath.Join(dir, stampName))
		if wait <= 0 {
			r.stamp(dir, r.now().Add(r.timeout), false)
		}
		unlock()
		switch {
		case wait <= 0:
			return nil
		case failed:
			return errSubagent
		}
		if err := r.pause(ctx, wait); err != nil {
			return err
		}
	}
}

// settle notes the end of the export reserve let run.
func (r *reader) settle(ctx context.Context, dir string, failed bool) {
	defer r.lockStamp(context.WithoutCancel(ctx), dir)()
	r.stamp(dir, r.now(), failed)
}

// lockStamp takes the session's stamp lock. Without it, two exports can only
// run side by side: it is not waited for long, nor an error.
func (r *reader) lockStamp(ctx context.Context, dir string) (unlock func()) {
	ctx, cancel := context.WithTimeout(ctx, stampWait)
	defer cancel()
	unlock, err := fsutil.LockFileNoFollow(ctx, filepath.Join(dir, stampLock))
	if err != nil {
		return func() {}
	}
	return unlock
}

// turn is how long the stamp asks to wait, and whether it is of a failure.
// A time later than any export that runs now can end is nobody's.
func (r *reader) turn(stamp string) (wait time.Duration, failed bool) {
	st, err := os.Lstat(stamp)
	if err != nil || !st.Mode().IsRegular() {
		return 0, false // no stamp: nothing to wait for
	}
	age := r.now().Sub(st.ModTime())
	switch {
	case age < -r.timeout:
		return 0, false
	case age < 0:
		return stampPoll, false
	case st.Size() > 0:
		return rereadEvery - age, true
	}
	return kidEvery - age, false
}

// stamp writes the session's stamp. A new file each time: what the agent put
// in its place is never followed. One that cannot be written throttles
// nothing.
func (r *reader) stamp(dir string, when time.Time, failed bool) {
	path := filepath.Join(dir, stampName)
	_ = os.Remove(path)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return
	}
	if failed {
		_, _ = f.WriteString(stampFailed)
	}
	at := syscall.NsecToTimeval(when.UnixNano())
	_ = syscall.Futimes(int(f.Fd()), []syscall.Timeval{at, at})
	_ = f.Close()
}
