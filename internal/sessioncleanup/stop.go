package sessioncleanup

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// What became of a confirmed process (StoppedProcess.Outcome).
const (
	StopExited   = "exited"   // it is gone, by the stop or on its own
	StopSurvived = "survived" // signalled and still there after the grace
	StopRefused  = "refused"  // no longer one the listing would offer
	StopFailed   = "failed"   // its signal failed and it is still there, or it is not known (Error)
)

// StoppedProcess is what became of one process the owner confirmed.
type StoppedProcess struct {
	Key     string `json:"key"`
	PID     int    `json:"pid"`
	Name    string `json:"name"` // "" when it was gone before the stop
	Outcome string `json:"outcome"`
	Error   string `json:"error"`
}

// hangupShells end on SIGHUP: an interactive one ignores SIGTERM, while a
// script under nohup ignores SIGHUP, so a shell gets both.
var hangupShells = []string{"sh", "bash", "zsh", "fish", "dash", "ksh", "tcsh"}

// stopSignals are the signals that stop p, by its executable alone: a
// process may give itself any name. Nothing stronger is ever sent.
func stopSignals(p Proc) []syscall.Signal {
	if slices.Contains(hangupShells, filepath.Base(p.Exe)) {
		return []syscall.Signal{syscall.SIGTERM, syscall.SIGHUP}
	}
	return []syscall.Signal{syscall.SIGTERM}
}

// stopConfirmed stops the processes the owner confirmed (r.StopProcesses)
// and returns what became of each, with the request the cleanup goes on
// with: a session whose processes are all gone is live no more. The caller
// holds the repository locks.
//
// A key is signalled only when holdersOf, on facts read now, calls it
// stoppable and its session, read once more right before the signal, is
// still over. A failed evaluation signals nothing at all; a failed re-read
// of a session fails only that key. The scan decides an outcome, never the
// answer to a signal. The request that comes back knows the orphans of
// before the stop: the cleanup may end those, but no holder and none the
// stop made (Request.orphansIn). After an error (a cancelled run, a failed
// scan in the wait) the list still says what is known, and the caller
// removes nothing.
func stopConfirmed(ctx context.Context, d Deps, r Request) ([]StoppedProcess, Request, error) {
	if r.Sweep || r.automatic() || r.CallerSessionID != 0 {
		return nil, r, errors.New("session cleanup: only the owner's cleanup of one session stops processes")
	}
	for _, key := range r.StopProcesses {
		if _, _, err := ParseProcessKey(key); err != nil {
			return nil, r, err
		}
	}
	own := r
	own.Observer, own.NoSize = nil, true
	parts, err := evaluationBuilders(ctx, d, own)
	if err != nil {
		return nil, r, err
	}
	b := parts[0]
	if !b.endStands() {
		return nil, r, fmt.Errorf("session %d: %w", r.SessionID, ErrSessionNotEnded)
	}
	for _, b := range parts {
		b.evaluate(ctx)
	}
	set, err := holdersOf(ctx, d, parts)
	if err != nil {
		return nil, r, err
	}

	list, confirmed := set.confirmed(r.StopProcesses, b.procs)
	var signalled []Proc
	refused, failed := map[string]bool{}, map[string]error{}
	for _, p := range confirmed {
		key := procKey(p)
		over, err := ownerOver(ctx, d, set.owner[key])
		if err == nil {
			err = ctx.Err()
		}
		switch {
		case err != nil:
			failed[key] = err
		case !over:
			refused[key] = true
		default:
			signalled = append(signalled, p)
			if err := d.Procs.Terminate(p, stopSignals(p)...); err != nil {
				failed[key] = err
			}
		}
	}
	procs, waitErr := awaitStopped(ctx, d, signalled)
	alive := procKeys(procs)
	for i := range list {
		s := &list[i]
		if s.Outcome != "" {
			continue
		}
		switch err := failed[s.Key]; {
		case refused[s.Key] && (waitErr != nil || alive[s.Key]):
			s.Outcome = StopRefused
		case waitErr != nil:
			s.Outcome, s.Error = StopFailed, "not known whether it exited: "+waitErr.Error()
		case !alive[s.Key]:
			s.Outcome = StopExited
		case err != nil:
			s.Outcome, s.Error = StopFailed, err.Error()
		default:
			s.Outcome = StopSurvived
		}
	}
	if waitErr != nil {
		return list, r, fmt.Errorf("session cleanup: waiting for the stopped processes: %w", waitErr)
	}
	r = r.withoutLive(d, endedSessions(ctx, d, b, set, signalled, procs))
	r.orphansBefore = orphansBefore(parts, set)
	return list, r, nil
}

// ownerOver re-reads whether session id is over; no session (0) and one
// without a row, deleted, are.
func ownerOver(ctx context.Context, d Deps, id int64) (bool, error) {
	if id == 0 {
		return true, nil
	}
	a, ok, err := d.DB.SessionActivityOf(ctx, id)
	if err != nil {
		return false, fmt.Errorf("reading session %d before the signal: %w", id, err)
	}
	return !ok || sessionOver(a), nil
}

// orphansBefore are the keys of the orphans the parts found in their
// worktrees, without the holders of another one: a confirmed holder got the
// stop's own signal, and a refused or unconfirmed one gets none. A program
// a holder started is never among them, for it has a parent. Never nil.
func orphansBefore(parts []*builder, set *holderSet) map[string]bool {
	keys := map[string]bool{}
	for _, b := range parts {
		var roots []string
		for _, w := range b.repo.worktrees {
			roots = append(roots, w.Root)
		}
		orphans, _ := OrphansIn(b.procs, roots, b.self)
		maps.Copy(keys, procKeys(orphans))
	}
	maps.DeleteFunc(keys, func(key string, _ bool) bool { return set.holders[key] })
	return keys
}

// orphansIn is OrphansIn of one worktree for this request: after a stop,
// an orphan that was none before it, or that holds another worktree, is a
// blocker. It was not confirmed, or it was signalled already; either way it
// gets no signal and keeps root.
func (r Request) orphansIn(procs []Proc, root string, self int) (orphans, blockers []Proc) {
	orphans, blockers = OrphansIn(procs, []string{root}, self)
	if r.orphansBefore == nil {
		return orphans, blockers
	}
	var known []Proc
	for _, p := range orphans {
		if r.orphansBefore[procKey(p)] {
			known = append(known, p)
		} else {
			blockers = append(blockers, p)
		}
	}
	return known, blockers
}

// settleRefused corrects a refused process the cleanup itself then ended as
// an orphan of a removed worktree: the owner is told what became of it.
func settleRefused(stopped []StoppedProcess, items []Item) {
	for i := range stopped {
		s := &stopped[i]
		if s.Outcome == StopRefused && slices.ContainsFunc(items, func(it Item) bool {
			return it.Kind == KindProcess && it.Key == s.Key && it.Done
		}) {
			s.Outcome = StopExited
		}
	}
}

// confirmed splits the owner's keys: the processes to signal, and one line
// per key, whose outcome is still open ("") for exactly those.
func (set *holderSet) confirmed(keys []string, scan []Proc) (list []StoppedProcess, stop []Proc) {
	byKey := map[string]Proc{}
	for _, p := range scan {
		byKey[procKey(p)] = p
	}
	seen := map[string]bool{}
	for _, key := range keys {
		if seen[key] {
			continue
		}
		seen[key] = true
		if p, ok := set.stoppable[key]; ok {
			stop = append(stop, p)
			list = append(list, StoppedProcess{Key: key, PID: p.PID, Name: holderName(p)})
		} else if p, ok := byKey[key]; ok {
			list = append(list, StoppedProcess{Key: key, PID: p.PID, Name: holderName(p), Outcome: StopRefused})
		} else {
			pid, _, _ := ParseProcessKey(key) // checked before the evaluation
			list = append(list, StoppedProcess{Key: key, PID: pid, Outcome: StopExited})
		}
	}
	return list, stop
}

// ParseProcessKey reads the pid and the start time out of a process key
// (Holder.Key), "process:<pid>:<start>". Anything else is an error, also a
// pid written another way: no process has that key, so it would pass for one
// that is gone.
func ParseProcessKey(key string) (pid int, start string, err error) {
	rest, ok := strings.CutPrefix(key, "process:")
	digits, start, cut := strings.Cut(rest, ":")
	pid, err = strconv.Atoi(digits)
	if !ok || !cut || err != nil || pid <= 0 || strconv.Itoa(pid) != digits || strings.TrimSpace(start) == "" {
		return 0, "", fmt.Errorf("session cleanup: %q is not a process key (process:<pid>:<start>)", key)
	}
	return pid, start, nil
}

func procKeys(procs []Proc) map[string]bool {
	keys := map[string]bool{}
	for _, p := range procs {
		keys[procKey(p)] = true
	}
	return keys
}

// awaitStopped re-scans until every process of want is gone or the grace,
// one for all of them, runs out, and returns the last scan. The pauses are
// counted too, so a clock that is set back cannot prolong the wait.
func awaitStopped(ctx context.Context, d Deps, want []Proc) ([]Proc, error) {
	grace, pause := d.grace(), d.sleep
	if pause == nil {
		pause = sleepFor
	}
	deadline, slept := clockNow(d).Add(grace), time.Duration(0)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		procs, err := d.Procs.Scan(ctx)
		if err != nil {
			return nil, fmt.Errorf("re-scanning processes: %w", err)
		}
		alive := procKeys(procs)
		left := slices.ContainsFunc(want, func(p Proc) bool { return alive[procKey(p)] })
		if !left || slept >= grace || !clockNow(d).Before(deadline) {
			return procs, nil
		}
		if err := pause(ctx, orphanPollStep); err != nil {
			return nil, err
		}
		slept += orphanPollStep
	}
}

func sleepFor(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// endedSessions are the sessions that lost a process to the stop, are over
// in a fresh read and have no process of their own in the last scan. A
// process is a session's own by the word of now or by the evaluation's: a
// program whose parent the stop ended can no longer be traced to it. One
// that nobody can attribute is a session's own only when it descends from a
// process of that session, by the evaluation's process table or by the last
// scan's. A program of the session that is already reparented to pid 1 and
// unreadable does not hold it; one in the worktree still blocks that. A
// failed read of the hosts or the sessions ends none.
func endedSessions(ctx context.Context, d Deps, b *builder, set *holderSet, signalled, procs []Proc) []int64 {
	alive := procKeys(procs)
	ended := map[int64]bool{}
	for _, p := range signalled {
		if id := set.owner[procKey(p)]; id != 0 && !alive[procKey(p)] {
			ended[id] = true
		}
	}
	if len(ended) == 0 {
		return nil
	}
	runs, err := d.SessionOf.Runs(ctx)
	if err != nil {
		return nil
	}
	rows, err := d.DB.AllSessionActivity(ctx)
	if err != nil {
		return nil
	}
	now := map[int64]SessionActivity{}
	for _, a := range rows {
		now[a.ID] = a
	}
	last := newHolderScan(d.SessionOf, &builder{session: b.session, activity: now, procs: procs}, runs)
	before := &holderScan{byPID: map[int]Proc{}}
	for _, p := range b.procs {
		before.byPID[p.PID] = p
	}
	for _, p := range procs {
		o := last.owners[p.PID]
		delete(ended, o.id)
		delete(ended, set.owner[procKey(p)])
		if !o.unread && !o.leftover {
			continue
		}
		// Up the last scan's line; where the evaluation knew a process of it,
		// or the parent it ends at is gone by now, up the evaluation's too.
		line, whole := last.line(p)
		var origins []Proc
		for _, a := range line {
			if was, ok := before.byPID[a.PID]; ok && procKey(was) == procKey(a) {
				origins = append(origins, was)
			}
		}
		if !whole {
			if parent, ok := before.byPID[line[len(line)-1].PPID]; ok {
				origins = append(origins, parent)
			}
		}
		for _, was := range origins {
			line, _ := before.line(was)
			for _, a := range line {
				delete(ended, set.owner[procKey(a)])
			}
		}
	}
	var ids []int64
	for id := range ended {
		if sessionOver(now[id]) {
			ids = append(ids, id)
		}
	}
	return ids
}

// withoutLive is r with ended counted as live no more, neither in
// LiveSessions nor by liveNow, for as long as each is still over: one
// reopened meanwhile is live again (newBuilder, for every re-check).
func (r Request) withoutLive(d Deps, ended []int64) Request {
	if len(ended) == 0 {
		return r
	}
	r.stoppedLive = nil
	for _, id := range r.LiveSessions {
		if slices.Contains(ended, id) {
			r.stoppedLive = append(r.stoppedLive, id)
		}
	}
	r.LiveSessions = slices.DeleteFunc(slices.Clone(r.LiveSessions), func(id int64) bool { return slices.Contains(ended, id) })
	if liveNow := r.liveNow; liveNow != nil {
		r.liveNow = func(ctx context.Context) ([]int64, error) {
			ids, err := liveNow(ctx)
			if err != nil {
				return nil, err
			}
			var live []int64
			for _, id := range ids {
				if slices.Contains(ended, id) {
					a, ok, err := d.DB.SessionActivityOf(ctx, id)
					if err != nil {
						return nil, fmt.Errorf("live session %d: %w", id, err)
					}
					if ok && sessionOver(a) {
						continue
					}
				}
				live = append(live, id)
			}
			return live, nil
		}
	}
	return r
}
