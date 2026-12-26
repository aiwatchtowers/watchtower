package sessioncleanup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"watchtower/internal/sessionhost"
)

var termAndHangup = []syscall.Signal{syscall.SIGTERM, syscall.SIGHUP}

// sentSignals is one Terminate the scripted scanner answered.
type sentSignals struct {
	pid  int
	sigs []syscall.Signal
}

// stopProcs is a scripted scanner: a signalled process leaves the list
// unless it is in ignores; errs is what Terminate answers per pid (nothing
// is sent then), and goneOnErr lets such a process leave all the same.
type stopProcs struct {
	mu        sync.Mutex
	list      []Proc
	ignores   map[int]bool
	errs      map[int]error
	goneOnErr bool
	sent      []sentSignals
	scans     int
	// onScan runs before the n-th scan (1-based) answers, onSignal after a
	// signal; an error of onScan fails that scan.
	onScan   func(n int, p *stopProcs) error
	onSignal func(pid int, p *stopProcs)
}

func (p *stopProcs) Scan(context.Context) ([]Proc, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.scans++
	if p.onScan != nil {
		if err := p.onScan(p.scans, p); err != nil {
			return nil, err
		}
	}
	return slices.Clone(p.list), nil
}

func (p *stopProcs) Terminate(pr Proc, sigs ...syscall.Signal) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	err := p.errs[pr.PID]
	if err == nil {
		p.sent = append(p.sent, sentSignals{pr.PID, sigs})
	}
	if err == nil && !p.ignores[pr.PID] || err != nil && p.goneOnErr {
		p.drop(pr.PID)
	}
	if err == nil && p.onSignal != nil {
		p.onSignal(pr.PID, p)
	}
	return err
}

func (p *stopProcs) drop(pid int) {
	p.list = slices.DeleteFunc(p.list, func(x Proc) bool { return x.PID == pid })
}

func (p *stopProcs) signalled() []int {
	out := []int{}
	for _, s := range p.sent {
		out = append(out, s.pid)
	}
	return out
}

// stopClock is a clock only its sleep moves.
type stopClock struct {
	now     time.Time
	slept   time.Duration
	onSleep func()
}

func (c *stopClock) sleep(ctx context.Context, d time.Duration) error {
	c.now, c.slept = c.now.Add(d), c.slept+d
	if c.onSleep != nil {
		c.onSleep()
	}
	return ctx.Err()
}

type stopRun struct {
	*fixture
	procs *stopProcs
	clock *stopClock
}

func newStopRun(f *fixture, procs ...Proc) *stopRun {
	return &stopRun{fixture: f, procs: &stopProcs{list: procs}, clock: &stopClock{now: time.Now()}}
}

func (s *stopRun) deps() Deps {
	d := s.fixture.deps()
	d.Procs, d.sleep = s.procs, s.clock.sleep
	d.Clock = func() time.Time { return s.clock.now }
	return d
}

func (s *stopRun) tryStop(ctx context.Context, r Request, confirmed ...Proc) (Result, error) {
	r.SessionID = testSession
	for _, p := range confirmed {
		r.StopProcesses = append(r.StopProcesses, procKey(p))
	}
	return Apply(ctx, s.deps(), r, nil)
}

func (s *stopRun) stop(r Request, confirmed ...Proc) Result {
	s.t.Helper()
	res, err := s.tryStop(context.Background(), r, confirmed...)
	if err != nil {
		s.t.Fatalf("Apply: %v", err)
	}
	return res
}

func (s *stopRun) wantSignalled(want ...int) {
	s.t.Helper()
	if got := s.procs.signalled(); !slices.Equal(got, want) {
		s.t.Errorf("signalled %v, want %v", got, want)
	}
}

func (s *stopRun) wantStays(res Result, root, reason string) {
	s.t.Helper()
	wantResultItem(s.t, res, "worktree:"+root, ActionKeep, reason, false)
	if !exists(root) {
		s.t.Errorf("%s was removed", root)
	}
}

func (s *stopRun) wantGone(res Result, root string) {
	s.t.Helper()
	wantResultItem(s.t, res, "worktree:"+root, ActionRemove, "", true)
	if exists(root) {
		s.t.Errorf("%s is still there", root)
	}
}

func wantStopped(t *testing.T, res Result, want ...StoppedProcess) {
	t.Helper()
	if !slices.Equal(res.Stopped, want) {
		t.Errorf("stopped = %+v\nwant      %+v", res.Stopped, want)
	}
}

func outcome(p Proc, outcome, errText string) StoppedProcess {
	return StoppedProcess{Key: procKey(p), PID: p.PID, Name: holderName(p), Outcome: outcome, Error: errText}
}

// goneKey is the answer for a key whose process is not in the scan.
func goneKey(p Proc) StoppedProcess {
	return StoppedProcess{Key: procKey(p), PID: p.PID, Outcome: StopExited}
}

// claude is an agent of session 7 with no parent but pid 1.
func (f *fixture) claude(pid int, cwd string) Proc {
	f.env[pid] = env("7")
	return hproc(pid, 1, "/opt/bin/claude", cwd)
}

func TestProj18_ShellGetsHangupOthersTerm(t *testing.T) {
	for _, exe := range []string{"/bin/sh", "/bin/bash", "/bin/zsh", "/opt/homebrew/bin/fish", "/bin/dash", "/bin/ksh", "/bin/tcsh"} {
		for _, name := range []string{"", "-zsh", "node"} {
			if got := stopSignals(Proc{Exe: exe, Name: name}); !slices.Equal(got, termAndHangup) {
				t.Errorf("%s named %q gets %v, want SIGTERM, SIGHUP", exe, name, got)
			}
		}
	}
	for _, exe := range []string{"/usr/local/bin/node", "/opt/bin/zsh-helper", "/bin/zsh/node", ""} {
		for _, name := range []string{"", "-zsh", "zsh"} {
			if got := stopSignals(Proc{Exe: exe, Name: name}); !slices.Equal(got, []syscall.Signal{syscall.SIGTERM}) {
				t.Errorf("%q named %q gets %v, want SIGTERM only", exe, name, got)
			}
		}
	}

	f, root := holderFixture(t)
	f.env[701] = env("7")
	shell, agent := hproc(701, 1, "/bin/zsh", root), f.claude(700, root)
	s := newStopRun(f, agent, shell)
	res := s.stop(Request{}, agent, shell)
	s.wantSignalled(700, 701)
	if len(s.procs.sent) == 2 && (!slices.Equal(s.procs.sent[0].sigs, []syscall.Signal{syscall.SIGTERM}) ||
		!slices.Equal(s.procs.sent[1].sigs, termAndHangup)) {
		t.Errorf("sent %v", s.procs.sent)
	}
	s.wantGone(res, root)
}

// An orphan of the plan gets one SIGTERM, whatever a confirmed shell gets.
func TestProj18_OrphanGetsOneTerm(t *testing.T) {
	orphan := hproc(501, 1, "/bin/zsh", "/private/tmp/acme/wt")
	procs := &stopProcs{list: []Proc{orphan}}
	a := &applier{deps: Deps{Procs: procs}, items: []Item{{Key: procKey(orphan), Kind: KindProcess, Action: ActionRemove}}}
	if !a.terminate(&Item{}, []Proc{orphan}) {
		t.Fatal("the orphan was not signalled")
	}
	if len(procs.sent) != 1 || !slices.Equal(procs.sent[0].sigs, []syscall.Signal{syscall.SIGTERM}) {
		t.Errorf("sent %v, want one SIGTERM", procs.sent)
	}
}

func TestProj18_OnlyConfirmedHoldersAreSignalled(t *testing.T) {
	setup := func(t *testing.T) (s *stopRun, root, root2 string, a, b Proc) {
		f, root := holderFixture(t)
		root2 = f.ownWorktree(otherWT)
		a, b = f.claude(700, root), f.claude(800, root2)
		return newStopRun(f, a, b), root, root2, a, b
	}
	t.Run("one key", func(t *testing.T) {
		s, root, root2, a, _ := setup(t)
		res := s.stop(Request{}, a, a) // a key twice is one signal and one line
		s.wantSignalled(700)
		wantStopped(t, res, outcome(a, StopExited, ""))
		s.wantGone(res, root)
		s.wantStays(res, root2, ReasonProcessRunning)
	})
	t.Run("no key", func(t *testing.T) {
		s, root, root2, _, _ := setup(t)
		res := s.stop(Request{})
		s.wantSignalled()
		wantStopped(t, res)
		s.wantStays(res, root, ReasonProcessRunning)
		s.wantStays(res, root2, ReasonProcessRunning)
	})
	t.Run("NoTerminate wins", func(t *testing.T) {
		s, root, _, a, b := setup(t)
		res := s.stop(Request{NoTerminate: true}, a, b)
		s.wantSignalled()
		wantStopped(t, res)
		s.wantStays(res, root, ReasonProcessRunning)
	})
	for name, r := range map[string]Request{
		"automatic": {Automatic: true}, "a daemon's apply": {keepWorktrees: true},
		"an agent's apply": {CallerSessionID: 9}, "an end that is gone": {RequireEnded: true},
	} {
		t.Run(name, func(t *testing.T) {
			s, root, _, a, _ := setup(t)
			if r.RequireEnded {
				s.store.activity[0].Finished = false
			}
			if _, err := s.tryStop(context.Background(), r, a); err == nil {
				t.Error("Apply = nil, want an error")
			}
			s.wantSignalled()
			if !exists(root) {
				t.Error("the worktree was removed")
			}
		})
	}
	t.Run("sweep", func(t *testing.T) {
		s, _, _, a, _ := setup(t)
		r := Request{Sweep: true, WorkbenchID: testWorkbench, StopProcesses: []string{procKey(a)}}
		if _, err := Apply(context.Background(), s.deps(), r, []string{"worktree:x"}); err == nil {
			t.Error("Apply = nil, want an error")
		}
		s.wantSignalled()
	})
}

func TestProj18_ReusedPidIsNotSignalled(t *testing.T) {
	f, root := holderFixture(t)
	now := f.claude(700, root)
	listed := now
	listed.Start = "Tue Dec 22 09:00:00 2026"
	s := newStopRun(f, now)
	res := s.stop(Request{}, listed)
	s.wantSignalled()
	wantStopped(t, res, goneKey(listed))
	s.wantStays(res, root, ReasonProcessRunning)
}

func TestProj18_GoneBeforeItsSignalIsExited(t *testing.T) {
	f, root := holderFixture(t)
	p := f.claude(700, root)
	s := newStopRun(f, p)
	s.procs.errs, s.procs.goneOnErr = map[int]error{700: fmt.Errorf("pid 700: %w", errPidReused)}, true
	res := s.stop(Request{}, p)
	wantStopped(t, res, outcome(p, StopExited, ""))
	s.wantGone(res, root)

	// A second run with the same confirmation finds nothing to signal.
	res = s.stop(Request{}, p)
	s.wantSignalled()
	wantStopped(t, res, goneKey(p))
}

func TestProj18_FailedSignalDoesNotStopTheRest(t *testing.T) {
	f, root := holderFixture(t)
	root2 := f.ownWorktree(otherWT)
	a, b := f.claude(700, root), f.claude(800, root2)
	s := newStopRun(f, a, b)
	s.procs.errs = map[int]error{700: syscall.EPERM}
	res := s.stop(Request{}, a, b)
	s.wantSignalled(800)
	wantStopped(t, res, outcome(a, StopFailed, syscall.EPERM.Error()), outcome(b, StopExited, ""))
	s.wantStays(res, root, ReasonProcessRunning)
	s.wantGone(res, root2)
}

func TestProj18_ReopenedSessionsProcessIsRefused(t *testing.T) {
	f, root := holderFixture(t)
	p := f.claude(700, root)
	s := newStopRun(f, p)
	f.store.activity[0].Finished = false
	res := s.stop(Request{}, p)
	s.wantSignalled()
	wantStopped(t, res, outcome(p, StopRefused, ""))
	s.wantStays(res, root, ReasonProcessRunning)
}

func TestProj18_HostGoneAfterListingRechecksOwner(t *testing.T) {
	setup := func(t *testing.T) (*stopRun, string, Proc) {
		f, root := holderFixture(t)
		p := hproc(700, 1, "/opt/bin/claude", root)
		f.runs = []sessionhost.HostRun{{Pid: 700, Row: testSession, Scope: testScope}}
		f.procs.list = []Proc{p}
		wantStoppable(t, f.holder(700), testSession, "T", finishedAt)
		f.runs = nil // the host is gone
		return newStopRun(f, p), root, p
	}
	t.Run("the environment names the session", func(t *testing.T) {
		s, root, p := setup(t)
		s.env[700] = env("7")
		res := s.stop(Request{}, p)
		s.wantSignalled(700)
		wantStopped(t, res, outcome(p, StopExited, ""))
		s.wantGone(res, root)
	})
	t.Run("hidden beside an unfinished session", func(t *testing.T) {
		s, root, p := setup(t)
		s.env[700] = envAnswer{EnvSession: EnvSession{Hidden: true}}
		s.addSession(SessionActivity{ID: 9, WorkbenchID: testWorkbench, Title: "Other", AgentCwd: root})
		res := s.stop(Request{}, p)
		s.wantSignalled()
		wantStopped(t, res, outcome(p, StopRefused, ""))
		s.wantStays(res, root, ReasonProcessRunning)
	})
}

func TestProj18_SurvivorKeepsOnlyItsWorktree(t *testing.T) {
	f, root := holderFixture(t)
	root2, root3 := f.ownWorktree(otherWT), f.ownWorktree("wt3")
	a, b, c := f.claude(700, root), f.claude(800, root2), f.claude(900, root3)
	s := newStopRun(f, a, b, c)
	s.procs.ignores = map[int]bool{800: true}
	res := s.stop(Request{}, a, b, c)
	s.wantSignalled(700, 800, 900) // one signal each, and nothing stronger after it
	wantStopped(t, res, outcome(a, StopExited, ""), outcome(b, StopSurvived, ""), outcome(c, StopExited, ""))
	if s.clock.slept != 5*time.Second {
		t.Errorf("waited %v, want 5s in total", s.clock.slept)
	}
	s.wantGone(res, root)
	s.wantStays(res, root2, ReasonProcessRunning)
	s.wantGone(res, root3)
}

// A clock that stands still does not make the wait endless.
func TestStopWaitIsBoundedWithoutAClock(t *testing.T) {
	f, root := holderFixture(t)
	p := f.claude(700, root)
	s := newStopRun(f, p)
	s.procs.ignores = map[int]bool{700: true}
	d, slept, start := s.deps(), time.Duration(0), s.clock.now
	d.Clock = func() time.Time { return start }
	d.sleep = func(_ context.Context, step time.Duration) error { slept += step; return nil }
	stopped, _, err := stopConfirmed(context.Background(), d, Request{SessionID: testSession, StopProcesses: []string{procKey(p)}})
	if err != nil || len(stopped) != 1 || stopped[0].Outcome != StopSurvived || slept != 5*time.Second {
		t.Errorf("stopped %+v after %v, %v; want survived after 5s", stopped, slept, err)
	}
}

func TestProj18_StopNeverRemovesUnsavedWork(t *testing.T) {
	f, root := holderFixture(t)
	root2 := f.ownWorktree(otherWT)
	a, b := f.claude(700, root), f.claude(800, root2)
	s := newStopRun(f, a, b)
	s.procs.onSignal = func(pid int, _ *stopProcs) { // what the process wrote as it ended
		if pid == 700 {
			writeFile(t, filepath.Join(root, "wt.txt"), "unsaved\n")
		} else {
			f.commit(root2, "late.txt", "late\n")
		}
	}
	res := s.stop(Request{}, a, b)
	s.wantSignalled(700, 800)
	s.wantStays(res, root, ReasonUncommittedChanges)
	s.wantStays(res, root2, ReasonUnpushedCommits)
	if !f.branchExists("feature/wt") || !f.branchExists("feature/"+otherWT) {
		t.Error("a branch was deleted")
	}
}

func TestProj18_StoppedFinishedSessionIsNotLive(t *testing.T) {
	setup := func(t *testing.T, more ...Proc) (*stopRun, string, Proc) {
		f, root := holderFixture(t)
		f.store.activity[0].AgentCwd = root
		p := f.claude(700, root)
		return newStopRun(f, append([]Proc{p}, more...)...), root, p
	}
	live := func(ids ...int64) Request {
		return Request{LiveSessions: ids, liveNow: func(context.Context) ([]int64, error) { return slices.Clone(ids), nil }}
	}
	t.Run("stopped", func(t *testing.T) {
		s, root, p := setup(t)
		s.addSession(SessionActivity{ID: 9, WorkbenchID: testWorkbench, AgentCwd: s.base})
		r := live(9, testSession)
		res := s.stop(r, p)
		s.wantGone(res, root)
		if !slices.Equal(r.LiveSessions, []int64{9, testSession}) {
			t.Errorf("the caller's list became %v", r.LiveSessions)
		}
	})
	t.Run("the list alone", func(t *testing.T) {
		s, root, p := setup(t)
		s.wantGone(s.stop(Request{LiveSessions: []int64{testSession}}, p), root)
	})
	t.Run("not stopped", func(t *testing.T) {
		s, root, p := setup(t)
		s.procs.list = nil // it left before the evaluation: nothing was stopped
		s.wantStays(s.stop(live(testSession), p), root, ReasonSessionInIt)
	})
	t.Run("another process of it lives", func(t *testing.T) {
		s, root, p := setup(t)
		s.procs.list = append(s.procs.list, s.claude(701, s.base))
		res := s.stop(live(testSession), p)
		s.wantSignalled(700)
		s.wantStays(res, root, ReasonSessionInIt)
	})
	t.Run("it started another during the stop", func(t *testing.T) {
		s, root, p := setup(t)
		s.procs.onSignal = func(_ int, procs *stopProcs) { procs.list = append(procs.list, s.claude(702, s.base)) }
		s.wantStays(s.stop(live(testSession), p), root, ReasonSessionInIt)
	})
	t.Run("its child lost its parent and hides its environment", func(t *testing.T) {
		s, root, p := setup(t)
		s.env[701] = envAnswer{EnvSession: EnvSession{Hidden: true}}
		child := hproc(701, 700, "/bin/sleep", s.base)
		s.procs.list = append(s.procs.list, child)
		s.procs.onSignal = func(_ int, procs *stopProcs) { procs.list[0].PPID = 1 }
		s.wantStays(s.stop(live(testSession), p), root, ReasonSessionInIt)
	})
	unread := envAnswer{err: errors.New("sysctl: input/output error")}
	hidden := envAnswer{EnvSession: EnvSession{Hidden: true}}
	for name, env := range map[string]envAnswer{"cannot be read": unread, "hides its environment": hidden} {
		t.Run("an unrelated program that "+name+" appears during the stop", func(t *testing.T) {
			s, root, p := setup(t)
			s.env[702] = env
			s.procs.onSignal = func(_ int, procs *stopProcs) {
				procs.list = append(procs.list, hproc(702, 1, "/opt/bin/node", s.base))
			}
			s.wantGone(s.stop(live(testSession), p), root)
		})
		t.Run("a new program under the stopped one "+name, func(t *testing.T) {
			s, root, p := setup(t)
			s.env[702] = env
			s.procs.onSignal = func(_ int, procs *stopProcs) {
				procs.list = append(procs.list, hproc(702, 700, "/opt/bin/node", s.base))
			}
			s.wantStays(s.stop(live(testSession), p), root, ReasonSessionInIt)
		})
	}
	t.Run("a new program under its ended child", func(t *testing.T) {
		s, root, p := setup(t)
		s.env[701], s.env[702], s.env[703] = unread, unread, unread
		s.procs.list = append(s.procs.list, hproc(701, 700, "/opt/bin/node", s.base))
		s.procs.onSignal = func(_ int, procs *stopProcs) {
			procs.list = []Proc{hproc(702, 701, "/opt/bin/node", s.base), hproc(703, 702, "/opt/bin/node", s.base)}
		}
		s.wantStays(s.stop(live(testSession), p), root, ReasonSessionInIt)
	})
	t.Run("a new program under its child of no session", func(t *testing.T) {
		s, root, p := setup(t)
		s.env[701], s.env[702] = env(""), unread
		s.procs.list = append(s.procs.list, hproc(701, 700, "/opt/bin/node", s.base))
		s.procs.onSignal = func(_ int, procs *stopProcs) {
			procs.list = []Proc{hproc(701, 1, "/opt/bin/node", s.base), hproc(702, 701, "/opt/bin/node", s.base)}
		}
		s.wantStays(s.stop(live(testSession), p), root, ReasonSessionInIt)
	})
	t.Run("its child cannot be read", func(t *testing.T) {
		s, root, p := setup(t)
		s.env[701], s.env[702] = unread, unread
		s.procs.list = append(s.procs.list, hproc(701, 700, "/opt/bin/node", s.base), hproc(702, 701, "/opt/bin/node", s.base))
		s.procs.onSignal = func(_ int, procs *stopProcs) { // the child ends too, its own child stays
			procs.drop(701)
			procs.list[0].PPID = 1
		}
		s.wantStays(s.stop(live(testSession), p), root, ReasonSessionInIt)
	})
	t.Run("an unrelated program cannot be read", func(t *testing.T) {
		s, root, p := setup(t)
		s.env[801], s.env[802] = unread, hidden
		s.procs.list = append(s.procs.list, hproc(801, 1, "/opt/bin/node", s.base), hproc(802, 1, "/bin/sleep", s.base))
		s.wantGone(s.stop(live(testSession), p), root)
	})
	t.Run("a new program is of no session of the workbench", func(t *testing.T) {
		s, root, p := setup(t)
		s.env[801], s.env[802] = env(""), env("4242")
		s.procs.onSignal = func(_ int, procs *stopProcs) {
			procs.list = append(procs.list, hproc(801, 1, "/opt/bin/node", s.base), hproc(802, 1, "/opt/bin/node", s.base))
		}
		s.wantGone(s.stop(live(testSession), p), root)
	})
	t.Run("the hosts cannot be read again", func(t *testing.T) {
		s, root, p := setup(t)
		s.procs.onSignal = func(int, *stopProcs) { s.runsErr = errors.New("the session host does not answer") }
		s.wantStays(s.stop(live(testSession), p), root, ReasonSessionInIt)
	})
	t.Run("reopened during the stop", func(t *testing.T) {
		s, root, p := setup(t)
		s.procs.onSignal = func(int, *stopProcs) { s.store.activity[0].Finished = false }
		s.wantStays(s.stop(live(testSession), p), root, ReasonSessionInIt)
	})
	for name, r := range map[string]Request{"liveNow alone": {liveNow: live(testSession).liveNow}, "the list alone": {LiveSessions: []int64{testSession}}} {
		t.Run("reopened during the cleanup, "+name, func(t *testing.T) {
			s, root, p := setup(t)
			d := s.deps()
			d.rechecking = func() { s.store.activity[0].Finished = false }
			r.SessionID, r.StopProcesses = testSession, []string{procKey(p)}
			res, err := Apply(context.Background(), d, r, nil)
			if err != nil {
				t.Fatal(err)
			}
			s.wantStays(res, root, ReasonSessionInIt)
		})
	}
	t.Run("liveNow fails", func(t *testing.T) {
		s, root, p := setup(t)
		r := Request{liveNow: func(context.Context) ([]int64, error) { return nil, errors.New("no host") }}
		s.wantStays(s.stop(r, p), root, ReasonCheckFailed)
	})
}

func TestProj18_FailedReadSignalsNothing(t *testing.T) {
	for name, fail := range map[string]func(s *stopRun){
		"scan": func(s *stopRun) {
			s.procs.onScan = func(int, *stopProcs) error { return errors.New("lsof: cut short") }
		},
		"activity":     func(s *stopRun) { s.store.activityFailAt = 1 },
		"git":          func(s *stopRun) { s.git = failGitOn("status", "--porcelain", "--untracked-files=normal") },
		"session host": func(s *stopRun) { s.runsErr = errors.New("the session host does not answer") },
	} {
		t.Run(name, func(t *testing.T) {
			f, root := holderFixture(t)
			free := f.ownWorktree(otherWT) // nothing holds it: a cleanup would remove it
			p := f.claude(700, root)
			s := newStopRun(f, p)
			fail(s)
			res, err := s.tryStop(context.Background(), Request{}, p)
			if err == nil {
				t.Error("Apply = nil, want an error")
			}
			s.wantSignalled()
			wantStopped(t, res)
			if !exists(root) || !exists(free) || !f.branchExists("feature/wt") || !f.branchExists("feature/"+otherWT) {
				t.Error("something was removed")
			}
		})
	}
}

// A run that breaks off after the signals removes nothing and still says
// what it did.
func TestProj18_CancelledStopRemovesNothing(t *testing.T) {
	broken := errors.New("lsof: cut short")
	for name, tc := range map[string]struct {
		arm  func(s *stopRun, cancel context.CancelFunc)
		want error
	}{
		"cancelled in the wait": {func(s *stopRun, cancel context.CancelFunc) { s.clock.onSleep = cancel }, context.Canceled},
		"failed scan in the wait": {func(s *stopRun, _ context.CancelFunc) {
			s.procs.onScan = func(int, *stopProcs) error {
				if len(s.procs.sent) > 0 {
					return broken
				}
				return nil
			}
		}, broken},
	} {
		t.Run(name, func(t *testing.T) {
			f, root := holderFixture(t)
			free := f.ownWorktree(otherWT)
			p := f.claude(700, root)
			s := newStopRun(f, p)
			s.procs.ignores = map[int]bool{700: true}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			tc.arm(s, cancel)
			res, err := s.tryStop(ctx, Request{}, p)
			if !errors.Is(err, tc.want) {
				t.Errorf("Apply = %v, want %v", err, tc.want)
			}
			if len(res.Stopped) != 1 || res.Stopped[0].Outcome != StopFailed || !strings.Contains(res.Stopped[0].Error, tc.want.Error()) {
				t.Errorf("stopped = %+v, want failed with the error", res.Stopped)
			}
			if !exists(root) || !exists(free) || !f.branchExists("feature/wt") || !f.branchExists("feature/"+otherWT) {
				t.Error("something was removed")
			}
		})
	}
	t.Run("cancelled between two signals", func(t *testing.T) {
		f, root := holderFixture(t)
		root2 := f.ownWorktree(otherWT)
		a, b := f.claude(700, root), f.claude(800, root2)
		s := newStopRun(f, a, b)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		s.procs.onSignal = func(int, *stopProcs) { cancel() }
		if _, err := s.tryStop(ctx, Request{}, a, b); !errors.Is(err, context.Canceled) {
			t.Errorf("Apply = %v, want cancelled", err)
		}
		s.wantSignalled(700)
		if !exists(root) || !exists(root2) {
			t.Error("a worktree was removed")
		}
	})
}

// The apply that follows the stop can fail too: the list is in the result.
func TestStoppedIsReportedWhenTheCleanupFails(t *testing.T) {
	f, root := holderFixture(t)
	p := f.claude(700, root)
	s := newStopRun(f, p)
	s.procs.onSignal = func(int, *stopProcs) { s.git = nil; f.store.cleanupErr = errors.New("database is locked") }
	res, err := s.tryStop(context.Background(), Request{}, p)
	if err == nil {
		t.Error("Apply = nil, want an error")
	}
	wantStopped(t, res, outcome(p, StopExited, ""))
	if !exists(root) {
		t.Error("the worktree was removed")
	}
}

// What the stop leaves behind without a parent looks like an orphan of the
// worktree. Nobody confirmed it: it gets no signal and keeps its worktree.
func TestProj18_StopMakesNoOrphanToSignal(t *testing.T) {
	orphaned := func(procs *stopProcs, pid int) {
		for i := range procs.list {
			if procs.list[i].PID == pid {
				procs.list[i].PPID = 1
			}
		}
	}
	t.Run("started after the listing", func(t *testing.T) {
		f, root := holderFixture(t)
		p := f.claude(700, root)
		server := hproc(701, 700, filepath.Join(root, ".build", "server"), root)
		f.env[701] = env("7")
		s := newStopRun(f, p, server)
		s.procs.onSignal = func(_ int, procs *stopProcs) { orphaned(procs, 701) }
		res := s.stop(Request{}, p)
		s.wantSignalled(700)
		wantStopped(t, res, outcome(p, StopExited, ""))
		s.wantStays(res, root, ReasonProcessRunning)
		if slices.ContainsFunc(res.Items, func(it Item) bool { return it.Kind == KindProcess }) {
			t.Errorf("the plan promises to end a process: %+v", res.Items)
		}
	})
	t.Run("started during the stop", func(t *testing.T) {
		f, root := holderFixture(t)
		p := f.claude(700, root)
		f.env[701] = env("7")
		s := newStopRun(f, p)
		s.procs.onSignal = func(_ int, procs *stopProcs) {
			procs.list = append(procs.list, hproc(701, 1, filepath.Join(root, ".build", "server"), root))
		}
		res := s.stop(Request{}, p)
		s.wantSignalled(700)
		s.wantStays(res, root, ReasonProcessRunning)
	})
	t.Run("refused beside an unfinished session", func(t *testing.T) {
		f, root := holderFixture(t)
		root2 := f.ownWorktree(otherWT)
		f.addSession(SessionActivity{ID: 9, WorkbenchID: testWorkbench, Title: "Other", AgentCwd: root2,
			ReportedAt: time.Now().Add(-72 * time.Hour)})
		p := f.claude(700, root)
		child := hproc(701, 700, filepath.Join(root2, ".build", "server"), root2)
		f.env[701] = env("7")
		s := newStopRun(f, p, child)
		s.procs.onSignal = func(_ int, procs *stopProcs) { orphaned(procs, 701) }
		res := s.stop(Request{}, p, child)
		s.wantSignalled(700)
		wantStopped(t, res, outcome(p, StopExited, ""), outcome(child, StopRefused, ""))
		s.wantGone(res, root)
		s.wantStays(res, root2, ReasonProcessRunning)
	})
	t.Run("survived its signal", func(t *testing.T) {
		f, root := holderFixture(t)
		p := f.claude(700, root)
		child := hproc(701, 700, filepath.Join(root, ".build", "server"), root)
		f.env[701] = env("7")
		s := newStopRun(f, p, child)
		s.procs.ignores = map[int]bool{701: true}
		s.procs.onSignal = func(pid int, procs *stopProcs) {
			if pid == 700 {
				orphaned(procs, 701)
			}
		}
		res := s.stop(Request{}, p, child)
		s.wantSignalled(700, 701)
		wantStopped(t, res, outcome(p, StopExited, ""), outcome(child, StopSurvived, ""))
		s.wantStays(res, root, ReasonProcessRunning)
	})
	// An orphan of one worktree that works in another is a holder there: the
	// stop signals it, and the cleanup of the first does not signal it again.
	t.Run("survived as an orphan of another worktree", func(t *testing.T) {
		f, root := holderFixture(t)
		root2 := f.ownWorktree(otherWT)
		p := hproc(700, 1, filepath.Join(root2, ".build", "server"), root)
		f.env[700] = env("7")
		s := newStopRun(f, p)
		s.procs.ignores = map[int]bool{700: true}
		res := s.stop(Request{}, p)
		s.wantSignalled(700)
		wantStopped(t, res, outcome(p, StopSurvived, ""))
		s.wantStays(res, root, ReasonProcessRunning)
		s.wantStays(res, root2, ReasonProcessRunning)
	})
	// The same process, but the stop does not signal it: it is refused there,
	// or the owner confirmed only another worktree's. Its row shows it as not
	// stopped, so the cleanup of the first worktree does not end it either.
	for name, session := range map[string]string{"a refused holder": "8", "a holder not confirmed": "7"} {
		t.Run(name+" that is an orphan of another worktree", func(t *testing.T) {
			f, root := holderFixture(t)
			root2, root3 := f.ownWorktree(otherWT), f.ownWorktree("wt3")
			f.addSession(SessionActivity{ID: 8, WorkbenchID: testWorkbench, Title: "U"})
			h := hproc(900, 1, filepath.Join(root2, ".build", "server"), root)
			f.env[900] = env(session)
			p := f.claude(700, root3)
			s := newStopRun(f, p, h)
			res := s.stop(Request{}, p)
			s.wantSignalled(700)
			wantStopped(t, res, outcome(p, StopExited, ""))
			s.wantStays(res, root, ReasonProcessRunning)
			s.wantStays(res, root2, ReasonProcessRunning)
			s.wantGone(res, root3)
		})
	}
	// A program a row names without a key, for its worktree is kept by its
	// uncommitted files. It has a parent, so it is no orphan before the stop,
	// and it gets no signal when it is one after it.
	t.Run("a program without a key that loses its parent", func(t *testing.T) {
		f, root := holderFixture(t)
		root2, root3 := f.ownWorktree(otherWT), f.ownWorktree("wt3")
		f.addSession(SessionActivity{ID: 8, WorkbenchID: testWorkbench, Title: "U"})
		draft := filepath.Join(root2, "draft.txt")
		writeFile(t, draft, "draft")
		h := hproc(900, 1, "/opt/bin/claude", root)
		program := hproc(901, 900, filepath.Join(root2, ".build", "server"), root2)
		f.env[900], f.env[901] = env("8"), env("8")
		p := f.claude(700, root3)
		s := newStopRun(f, p, h, program)
		f.procs.list = s.procs.list
		row := f.holder(900)
		wantRefused(t, row, RefusalSessionUnfinished, "")
		if want := []HolderProgram{{PID: 901, Name: "server"}}; !slices.Equal(row.Programs, want) {
			t.Fatalf("programs = %+v, want %+v", row.Programs, want)
		}
		s.procs.onSignal = func(_ int, procs *stopProcs) {
			procs.drop(900)
			orphaned(procs, 901)
			if err := os.Remove(draft); err != nil {
				t.Error(err)
			}
		}
		res := s.stop(Request{}, p)
		s.wantSignalled(700)
		s.wantStays(res, root2, ReasonProcessRunning)
		s.wantGone(res, root3)
	})
	// One that appears only once the cleanup ends its own orphans.
	t.Run("started by an orphan as it ends", func(t *testing.T) {
		f, root := holderFixture(t)
		root2 := f.ownWorktree(otherWT)
		p := f.claude(700, root)
		orphan := hproc(501, 1, filepath.Join(root2, ".build", "server"), root2)
		s := newStopRun(f, p, orphan)
		s.procs.onSignal = func(pid int, procs *stopProcs) {
			if pid == 501 {
				procs.list = append(procs.list, hproc(502, 1, orphan.Exe, root2))
			}
		}
		res := s.stop(Request{}, p)
		s.wantSignalled(700, 501)
		s.wantGone(res, root)
		s.wantStays(res, root2, ReasonProcessRunning)
	})
}

// A confirmed program that lost its parent before the stop is no holder any
// more, but the cleanup itself ends it: the answer says so.
func TestProj18_RefusedThenEndedAsOrphanIsExited(t *testing.T) {
	f, root := holderFixture(t)
	p := hproc(701, 1, filepath.Join(root, ".build", "server"), root)
	s := newStopRun(f, p)
	res := s.stop(Request{}, p)
	s.wantSignalled(701)
	wantStopped(t, res, outcome(p, StopExited, ""))
	s.wantGone(res, root)

	f, root = holderFixture(t)
	p.Cwd, p.Exe = root, filepath.Join(root, ".build", "server")
	s = newStopRun(f, p)
	s.procs.errs = map[int]error{701: syscall.EPERM}
	res = s.stop(Request{}, p)
	wantStopped(t, res, outcome(p, StopRefused, ""))
	s.wantStays(res, root, ReasonProcessRunning)
}

// The session is read again right before each of its processes is signalled.
func TestProj18_ReopenedBeforeTheSignalIsRefused(t *testing.T) {
	setup := func(t *testing.T) (*stopRun, string, Proc) {
		f, root := holderFixture(t)
		p := f.claude(700, root)
		return newStopRun(f, p), root, p
	}
	t.Run("reopened", func(t *testing.T) {
		s, root, p := setup(t)
		s.store.afterActivityRead = func(st *fakeStore) { st.activity[0].Finished = false }
		res := s.stop(Request{}, p)
		s.wantSignalled()
		wantStopped(t, res, outcome(p, StopRefused, ""))
		s.wantStays(res, root, ReasonProcessRunning)
		if s.clock.slept != 0 {
			t.Errorf("waited %v for a process nobody signalled", s.clock.slept)
		}
	})
	t.Run("reopened between two signals", func(t *testing.T) {
		s, root, p := setup(t)
		root2 := s.ownWorktree(otherWT)
		q := s.claude(800, root2)
		s.procs.list = append(s.procs.list, q)
		s.procs.onSignal = func(int, *stopProcs) { s.store.activity[0].Finished = false }
		res := s.stop(Request{}, p, q)
		s.wantSignalled(700)
		wantStopped(t, res, outcome(p, StopExited, ""), outcome(q, StopRefused, ""))
		s.wantGone(res, root)
		s.wantStays(res, root2, ReasonProcessRunning)
	})
	t.Run("the read fails", func(t *testing.T) {
		s, root, p := setup(t)
		s.store.activityOfErr = errors.New("database is locked")
		res := s.stop(Request{}, p)
		s.wantSignalled()
		if len(res.Stopped) != 1 || res.Stopped[0].Outcome != StopFailed || !strings.Contains(res.Stopped[0].Error, "database is locked") {
			t.Errorf("stopped = %+v, want failed with the error", res.Stopped)
		}
		s.wantStays(res, root, ReasonProcessRunning)
	})
	t.Run("the session was deleted", func(t *testing.T) {
		s, root, p := setup(t)
		s.addSession(SessionActivity{ID: 9, WorkbenchID: testWorkbench, Title: "Other", Finished: true})
		s.env[700] = env("9")
		s.store.afterActivityRead = func(st *fakeStore) { st.activity = st.activity[:1] }
		res := s.stop(Request{}, p)
		s.wantSignalled(700)
		s.wantGone(res, root)
	})
}

func TestProj18_MalformedKeySignalsNothing(t *testing.T) {
	f, root := holderFixture(t)
	p := f.claude(700, root)
	for _, key := range []string{"", "700", "process:", "process:700", "process:700:", "process:700: ", "process:0:x", "process:-700:x",
		"process:+700:x", "process:0700:x", "process:zsh:x", "worktree:700:x", "process:99999999999999999999:x"} {
		s := newStopRun(f, p)
		res, err := s.tryStop(context.Background(), Request{StopProcesses: []string{procKey(p), key}})
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", key)) {
			t.Errorf("%q: Apply = %v, want an error that names it", key, err)
		}
		s.wantSignalled()
		wantStopped(t, res)
		if s.procs.scans != 0 || !exists(root) {
			t.Errorf("%q: %d scans, worktree there %v; want nothing read or removed", key, s.procs.scans, exists(root))
		}
	}
	if pid, start, err := ParseProcessKey(procKey(p)); pid != 700 || start != p.Start || err != nil {
		t.Errorf("ParseProcessKey = %d, %q, %v", pid, start, err)
	}
}
