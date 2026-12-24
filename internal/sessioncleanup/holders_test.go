package sessioncleanup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"watchtower/internal/sessionhost"
)

const (
	holderStart = "Tue Dec 22 10:00:00 2026"
	finishedAt  = "2026-12-20T10:00:00Z"
	otherWT     = "wt2"
)

// holderFixture is a fixture with one clean, pushed worktree of the test
// session, which is finished and titled T.
func holderFixture(t *testing.T) (*fixture, string) {
	t.Helper()
	f := newFixture(t)
	f.env = map[int]envAnswer{}
	f.store.activity = []SessionActivity{
		{ID: testSession, WorkbenchID: testWorkbench, Title: "T", Finished: true, FinishedAt: finishedAt},
	}
	return f, f.ownWorktree("wt")
}

// ownWorktree adds another clean, pushed worktree the session recorded.
func (f *fixture) ownWorktree(name string) string {
	f.t.Helper()
	root := f.pushedWork(name, "feature/"+name)
	f.record(root, "feature/"+name)
	return root
}

func (f *fixture) addSession(a SessionActivity) { f.store.activity = append(f.store.activity, a) }

func hproc(pid, ppid int, exe, cwd string) Proc {
	return Proc{PID: pid, PPID: ppid, UID: os.Getuid(), Start: holderStart, Exe: exe, Cwd: cwd}
}

// holders lists the session's holders and checks that nothing was signalled.
func (f *fixture) holders() []Holder {
	f.t.Helper()
	list, err := Holders(context.Background(), f.deps(), Request{SessionID: testSession})
	if err != nil {
		f.t.Fatalf("Holders: %v", err)
	}
	if list.Processes == nil {
		f.t.Fatal("processes is null")
	}
	for _, h := range list.Processes {
		if h.Programs == nil {
			f.t.Errorf("pid %d: programs is null", h.PID)
		}
		if h.Stoppable != (h.Refusal == "") || (h.KeptBy != "") != (h.Refusal == RefusalWorktreeKept) {
			f.t.Errorf("pid %d: stoppable %v, refusal %q, kept_by %q disagree", h.PID, h.Stoppable, h.Refusal, h.KeptBy)
		}
	}
	if len(f.procs.terminated) != 0 {
		f.t.Fatalf("the listing signalled %+v", f.procs.terminated)
	}
	return list.Processes
}

// holder is the row of pid.
func (f *fixture) holder(pid int) Holder {
	f.t.Helper()
	rows := f.holders()
	i := slices.IndexFunc(rows, func(h Holder) bool { return h.PID == pid })
	if i < 0 {
		f.t.Fatalf("no row for pid %d in %+v", pid, rows)
	}
	return rows[i]
}

func wantRefused(t *testing.T, h Holder, refusal, keptBy string) {
	t.Helper()
	if h.Stoppable || h.Refusal != refusal || h.KeptBy != keptBy {
		t.Errorf("pid %d = stoppable %v, %q, kept by %q; want %q, kept by %q",
			h.PID, h.Stoppable, h.Refusal, h.KeptBy, refusal, keptBy)
	}
}

func wantStoppable(t *testing.T, h Holder, session int64, title, finished string) {
	t.Helper()
	if !h.Stoppable || h.SessionID != session || h.SessionTitle != title || h.FinishedAt != finished {
		t.Errorf("pid %d = %+v; want stoppable, session %d %q finished %q", h.PID, h, session, title, finished)
	}
}

func env(id string) envAnswer { return envAnswer{EnvSession: EnvSession{Value: id}} }

var hidden = envAnswer{EnvSession: EnvSession{Hidden: true}}

func TestProj18_HolderSessionFromHostRun(t *testing.T) {
	f, root := holderFixture(t)
	// The host's word wins over the environment, here one of another session.
	f.addSession(SessionActivity{ID: 8, WorkbenchID: testWorkbench, Title: "U"})
	f.runs = []sessionhost.HostRun{{Pid: 100, Row: testSession, Scope: testScope}}
	f.procs.list = []Proc{hproc(100, 1, "/opt/bin/claude", "/"), hproc(101, 100, "/opt/bin/node", root)}
	f.env[101] = env("8")
	h := f.holder(101)
	wantStoppable(t, h, testSession, "T", finishedAt)
	if h.Key != procKey(f.procs.list[1]) || h.Name != "node" || h.Worktree != root || h.Folder != root || h.Leftover {
		t.Errorf("row = %+v", h)
	}

	// The run itself, its row gone: a deleted session keeps its number.
	f.runs = []sessionhost.HostRun{{Pid: 101, Row: 99, Scope: testScope}}
	wantStoppable(t, f.holder(101), 99, "", "")

	// A session of another workbench of this workspace is a session here.
	f.addSession(SessionActivity{ID: 9, WorkbenchID: testWorkbench + 1, Title: "V", DeleteRequested: true})
	f.runs = []sessionhost.HostRun{{Pid: 101, Row: 9, Scope: testScope}}
	wantStoppable(t, f.holder(101), 9, "V", "")

	// The nearest run decides.
	f.runs = []sessionhost.HostRun{{Pid: 100, Row: 9, Scope: "other"}, {Pid: 101, Row: testSession, Scope: testScope}}
	wantStoppable(t, f.holder(101), testSession, "T", finishedAt)
}

func TestProj18_HolderSessionFromAncestors(t *testing.T) {
	f, root := holderFixture(t)
	f.env[200] = hidden
	f.env[199] = env("7")
	f.procs.list = []Proc{hproc(199, 1, "/opt/bin/claude", "/"), hproc(200, 199, "/bin/zsh", root)}
	wantStoppable(t, f.holder(200), testSession, "T", finishedAt)

	// The first process that is not hidden decides, not one above it.
	f.procs.list = []Proc{hproc(198, 1, "/opt/bin/claude", "/"), hproc(199, 198, "/opt/bin/tmux", "/"), hproc(200, 199, "/bin/zsh", root)}
	f.env[198], f.env[199] = env("7"), envAnswer{}
	if h := f.holder(200); h.Leftover {
		t.Errorf("a shell under a readable parent is a leftover: %+v", h)
	} else {
		wantStoppable(t, h, 0, "", "")
	}

	// Under another user's login: a plain terminal. Its environment is
	// never asked for.
	login := hproc(199, 198, "/usr/bin/login", "/")
	login.UID = os.Getuid() + 1
	f.procs.list = []Proc{hproc(198, 1, "/opt/bin/term", "/"), login, hproc(200, 199, "/bin/zsh", root)}
	f.env[199] = envAnswer{err: errors.New("operation not permitted")}
	if h := f.holder(200); h.Leftover {
		t.Errorf("a shell under login is a leftover: %+v", h)
	} else {
		wantStoppable(t, h, 0, "", "")
	}
}

func TestProj18_OtherWorkspacesSessionIsNotStoppable(t *testing.T) {
	f, root := holderFixture(t)
	f.procs.list = []Proc{hproc(300, 1, "/opt/bin/claude", root)}
	// Another workspace's session with this session's number.
	f.runs = []sessionhost.HostRun{{Pid: 300, Row: testSession, Scope: "other"}}
	h := f.holder(300)
	wantRefused(t, h, RefusalOtherWorkspace, "")
	if h.SessionID != 0 || h.SessionTitle != "" {
		t.Errorf("another workspace's session is shown as one of this: %+v", h)
	}

	f.runs = nil
	f.env[300] = env("99") // no such row here
	wantRefused(t, f.holder(300), RefusalUnknownOwner, "")

	f.addSession(SessionActivity{ID: 9, WorkbenchID: testWorkbench + 1, Title: "V", Finished: true})
	f.env[300] = env("9") // a row of another workbench
	h = f.holder(300)
	wantRefused(t, h, RefusalUnknownOwner, "")
	if h.SessionID != 0 {
		t.Errorf("an unproven session is shown: %+v", h)
	}
}

func TestProj18_UnreadableHolderIsNotStoppable(t *testing.T) {
	f, root := holderFixture(t)
	f.procs.list = []Proc{hproc(400, 1, "/opt/bin/claude", root)}
	for name, a := range map[string]envAnswer{
		"read failed":  {err: errors.New("invalid argument")},
		"not a number": env("seven"),
		"zero":         env("0"),
		"negative":     env("-7"),
	} {
		f.env[400] = a
		if h := f.holder(400); h.Refusal != RefusalUnknownOwner || h.Leftover {
			t.Errorf("%s = %+v, want unknown_owner", name, h)
		}
	}
	// The read of an ancestor fails.
	f.procs.list = []Proc{hproc(399, 1, "/opt/bin/claude", "/"), hproc(400, 399, "/bin/zsh", root)}
	f.env[400], f.env[399] = hidden, envAnswer{err: errors.New("invalid argument")}
	wantRefused(t, f.holder(400), RefusalUnknownOwner, "")
}

func TestProj18_LeftoverIsOfferedAsUnknown(t *testing.T) {
	f, root := holderFixture(t)
	f.env[500], f.env[501] = hidden, hidden
	launchd := Proc{PID: 1, PPID: 0, UID: 0, Start: holderStart, Exe: "/sbin/launchd", Cwd: "/"}
	f.procs.list = []Proc{launchd, hproc(500, 1, "/bin/zsh", "/"), hproc(501, 500, "/bin/sleep", root)}
	h := f.holder(501)
	wantStoppable(t, h, 0, "", "")
	if !h.Leftover {
		t.Errorf("row = %+v, want leftover", h)
	}
}

func TestProj18_BrokenAncestryIsUnknown(t *testing.T) {
	f, root := holderFixture(t)
	f.env[600], f.env[601] = hidden, hidden
	for name, list := range map[string][]Proc{
		"parent missing": {hproc(600, 599, "/bin/zsh", root)},
		"cycle":          {hproc(600, 601, "/bin/zsh", root), hproc(601, 600, "/bin/zsh", "/")},
		"own parent":     {hproc(600, 600, "/bin/zsh", root)},
	} {
		f.procs.list = list
		if h := f.holder(600); h.Refusal != RefusalUnknownOwner {
			t.Errorf("%s = %+v, want unknown_owner", name, h)
		}
	}
	// Even with a session in its environment: the missing ancestor may be a
	// run of another workspace.
	f.env[600] = env("7")
	f.procs.list = []Proc{hproc(600, 599, "/opt/bin/claude", root)}
	wantRefused(t, f.holder(600), RefusalUnknownOwner, "")
}

func TestProj18_SilentSessionHostSignalsNothing(t *testing.T) {
	f, root := holderFixture(t)
	f.procs.list = []Proc{hproc(700, 1, "/opt/bin/claude", root)}
	r := Request{SessionID: testSession}
	silent := errors.New("the session host does not answer")
	f.runsErr = silent
	if list, err := Holders(context.Background(), f.deps(), r); !errors.Is(err, silent) || len(list.Processes) != 0 {
		t.Errorf("a silent host: %+v, %v; want its error and no row", list, err)
	}
	f.runsErr = nil
	d := f.deps()
	d.SessionOf = nil
	if list, err := Holders(context.Background(), d, r); err == nil || len(list.Processes) != 0 {
		t.Errorf("no session reads: %+v, %v; want an error", list, err)
	}
	if len(f.procs.terminated) != 0 {
		t.Fatalf("signalled %+v", f.procs.terminated)
	}
}

func TestHoldersWithoutASessionHost(t *testing.T) {
	f, root := holderFixture(t)
	f.procs.list = []Proc{hproc(700, 1, "/opt/bin/claude", root)}
	f.env[700] = env("7")
	wantStoppable(t, f.holder(700), testSession, "T", finishedAt)
}

// A read that failed is an error, never "nothing holds it".
func TestHoldersFailClosed(t *testing.T) {
	setup := func(t *testing.T) (*fixture, Request) {
		f, root := holderFixture(t)
		f.procs.list = []Proc{hproc(700, 1, "/opt/bin/claude", root)}
		return f, Request{SessionID: testSession}
	}
	t.Run("git status", func(t *testing.T) {
		f, r := setup(t)
		f.git = failGitOn("status", "--porcelain", "--untracked-files=normal")
		if list, err := Holders(context.Background(), f.deps(), r); err == nil {
			t.Errorf("Holders = %+v, want an error", list)
		}
	})
	t.Run("git status of a later catch", func(t *testing.T) {
		f, r := setup(t)
		f.git = failGitOn("status", "--porcelain", "-z")
		if list, err := Holders(context.Background(), f.deps(), r); err == nil {
			t.Errorf("Holders = %+v, want an error", list)
		}
	})
	t.Run("sessions", func(t *testing.T) {
		f, r := setup(t)
		f.store.activityFailAt = 1
		if list, err := Holders(context.Background(), f.deps(), r); err == nil {
			t.Errorf("Holders = %+v, want an error", list)
		}
	})
	t.Run("sweep", func(t *testing.T) {
		f, _ := setup(t)
		if list, err := Holders(context.Background(), f.deps(), Request{Sweep: true, WorkbenchID: testWorkbench}); err == nil {
			t.Errorf("Holders = %+v, want an error", list)
		}
	})
	t.Run("not a failed read", func(t *testing.T) {
		// The home directory is unknown: every worktree is kept unread, as in
		// a plan, and there is nothing to list.
		f, r := setup(t)
		f.home = func() (string, error) { return "", errors.New("$HOME is not defined") }
		if list, err := Holders(context.Background(), f.deps(), r); err != nil || len(list.Processes) != 0 {
			t.Errorf("Holders = %+v, %v; want an empty list", list, err)
		}
	})
}

func TestProj18_HoldersThatAreNeverStopped(t *testing.T) {
	const pid = 800
	for _, c := range []struct {
		name, want string
		set        func(f *fixture, p *Proc)
	}{
		{"an unfinished session", RefusalSessionUnfinished, func(f *fixture, _ *Proc) {
			f.addSession(SessionActivity{ID: 8, WorkbenchID: testWorkbench, Title: "U"})
			f.env[pid] = env("8")
		}},
		{"another user", RefusalOtherUser, func(_ *fixture, p *Proc) { p.UID++ }},
		{"an unknown folder", RefusalUnknownFolder, func(_ *fixture, p *Proc) { p.Cwd = "" }},
		{"the app", RefusalWatchtower, func(_ *fixture, p *Proc) {
			p.Exe = "/Applications/Watchtower.app/Contents/MacOS/Watchtower"
		}},
		{"the beta app", RefusalWatchtower, func(_ *fixture, p *Proc) {
			p.Exe = "/Applications/Watchtower Beta.app/Contents/MacOS/WatchtowerDesktop"
		}},
		{"the app, its executable unseen", RefusalWatchtower, func(_ *fixture, p *Proc) {
			p.Exe, p.Name = "", "/Applications/Watchtower Beta.app/Contents/MacOS/WatchtowerDesktop"
		}},
		{"the app, only its bare name seen", RefusalWatchtower, func(_ *fixture, p *Proc) { p.Exe, p.Name = "", "WatchtowerDesktop" }},
		{"the CLI on its own", RefusalWatchtower, func(_ *fixture, p *Proc) { p.Exe = "/usr/local/bin/watchtower" }},
		{"the CLI, its executable unseen", RefusalWatchtower, func(_ *fixture, p *Proc) { p.Exe, p.Name = "", "watchtower" }},
		{"the CLI under a program that is no holder", RefusalWatchtower, func(f *fixture, p *Proc) {
			p.Exe, p.PPID = "/usr/local/bin/watchtower", 799
			f.procs.list = append(f.procs.list, hproc(799, 1, "/opt/bin/claude", "/"))
		}},
		{"an ancestor of the cleanup command", RefusalWatchtower, func(f *fixture, _ *Proc) {
			f.procs.list = append(f.procs.list, hproc(801, pid, "/bin/sh", "/"), hproc(os.Getpid(), 801, "/opt/x", "/"))
		}},
		{"the cleanup command", RefusalWatchtower, func(_ *fixture, p *Proc) { p.PID = os.Getpid() }},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, root := holderFixture(t)
			p := hproc(pid, 1, "/opt/bin/claude", root)
			f.env[pid] = env("7")
			if c.want == RefusalOtherUser {
				p.Exe = root + "/bin/claude"
			}
			c.set(f, &p)
			f.procs.list = append(f.procs.list, p)
			h := f.holder(p.PID)
			wantRefused(t, h, c.want, "")
			if c.want == RefusalSessionUnfinished && (h.SessionID != 8 || h.SessionTitle != "U" || h.FinishedAt != "") {
				t.Errorf("the unfinished session is not named: %+v", h)
			}
		})
	}

	// Started by a stoppable claude it is that row's program instead.
	f, root := holderFixture(t)
	f.env[pid], f.env[801] = env("7"), env("7")
	cli := hproc(801, pid, "/usr/local/bin/watchtower", root)
	f.procs.list = []Proc{hproc(pid, 1, "/opt/bin/claude", root), cli}
	rows := f.holders()
	if len(rows) != 1 || !slices.Equal(rows[0].Programs, []HolderProgram{{Key: procKey(cli), PID: 801, Name: "watchtower"}}) {
		t.Errorf("rows = %+v, want one with watchtower as its program", rows)
	}
}

// Only a file named by a version takes its program's folder name.
func TestHolderNameOfAVersionedInstall(t *testing.T) {
	for exe, want := range map[string]string{
		"/home/x/.local/share/claude/versions/2.1.296":     "claude",
		"/home/x/.local/share/claude/versions/v2.1.0-rc.1": "claude",
		"/worktree/build/versions/worker":                  "worker",
		"/worktree/build/versions/7zip":                    "7zip",
		"/worktree/build/versions/2.1.296/worker":          "worker",
	} {
		if got := holderName(Proc{Exe: exe}); got != want {
			t.Errorf("holderName(%s) = %q, want %q", exe, got, want)
		}
	}
}

func TestProj18_NothingStoppableInAKeptWorktree(t *testing.T) {
	f, root := holderFixture(t)
	other := f.ownWorktree(otherWT)
	f.addSession(SessionActivity{ID: 8, WorkbenchID: testWorkbench, Title: "U"})
	f.env[5377], f.env[5400], f.env[5401] = env("8"), env("7"), env("7")
	f.procs.list = []Proc{
		hproc(5377, 1, "/home/x/.local/share/claude/versions/2.1.296", root),
		hproc(5400, 1, "/opt/bin/node", root), hproc(5401, 1, "/opt/bin/node", other),
	}
	wantRefused(t, f.holder(5377), RefusalSessionUnfinished, "")
	wantRefused(t, f.holder(5400), RefusalWorktreeKept, "claude (pid 5377)")
	wantStoppable(t, f.holder(5401), testSession, "T", finishedAt)

	// A process whose folder nobody sees may be in any of them.
	f.procs.list = append(f.procs.list, hproc(5500, 1, "/opt/bin/python3", ""))
	rows := f.holders()
	if len(rows) != 4 {
		t.Fatalf("rows = %+v, want one per process", rows)
	}
	for _, h := range rows {
		if h.Stoppable {
			t.Errorf("pid %d is stoppable beside a process with an unknown folder", h.PID)
		}
	}
	wantRefused(t, f.holder(5401), RefusalWorktreeKept, "python3 (pid 5500)")
	if h := f.holder(5500); h.Folder != "" {
		t.Errorf("folder = %q, want none", h.Folder)
	}
}

func TestProj18_SilentUnfinishedSessionStillGuardsItsWorktree(t *testing.T) {
	f, root := holderFixture(t)
	f.env[900] = env("7")
	f.procs.list = []Proc{hproc(900, 1, "/opt/bin/node", root)}
	silent := SessionActivity{ID: 8, WorkbenchID: testWorkbench + 1, Title: "U",
		AgentCwd: filepath.Join(root, "sub"), ReportedAt: time.Now().Add(-72 * time.Hour)}
	own := f.store.activity
	for _, c := range []struct {
		name      string
		change    func(a *SessionActivity)
		stoppable bool
	}{
		{"silent for 72 h", func(*SessionActivity) {}, false},
		{"never reported", func(a *SessionActivity) { a.ReportedAt = time.Time{} }, false},
		{"finished", func(a *SessionActivity) { a.Finished = true }, true},
		{"being deleted", func(a *SessionActivity) { a.DeleteRequested = true }, true},
		{"works elsewhere", func(a *SessionActivity) { a.AgentCwd = f.repo }, true},
	} {
		a := silent
		c.change(&a)
		f.store.activity = append(slices.Clone(own), a)
		h := f.holder(900)
		if c.stoppable {
			wantStoppable(t, h, testSession, "T", finishedAt)
		} else {
			wantRefused(t, h, RefusalWorktreeKept, "session “U”")
		}
		if t.Failed() {
			t.Fatalf("in case %q", c.name)
		}
	}
}

func TestProj18_LeftoverBesideUnfinishedSessionIsNotStoppable(t *testing.T) {
	f, root := holderFixture(t)
	f.env[901] = hidden
	f.procs.list = []Proc{hproc(901, 1, "/bin/zsh", root)}
	f.addSession(SessionActivity{ID: 8, WorkbenchID: testWorkbench, Title: "U", AgentCwd: root,
		ReportedAt: time.Now().Add(-72 * time.Hour)})
	h := f.holder(901)
	wantRefused(t, h, RefusalWorktreeKept, "session “U”")
	if !h.Leftover {
		t.Errorf("row = %+v, want it still marked a leftover", h)
	}
	f.store.activity[1].DeleteRequested = true
	wantStoppable(t, f.holder(901), 0, "", "")
}

func TestProj18_HolderOfTwoWorktrees(t *testing.T) {
	f, root := holderFixture(t)
	other := f.ownWorktree(otherWT)
	// It was built in one worktree, of which it is an orphan, and works in
	// the other.
	both := hproc(1000, 1, root+"/bin/server", other)
	f.procs.list = []Proc{both}
	rows := f.holders()
	if len(rows) != 1 || rows[0].Worktree != other {
		t.Fatalf("rows = %+v, want one, in the worktree it works in", rows)
	}
	wantStoppable(t, rows[0], 0, "", "")

	f.addSession(SessionActivity{ID: 8, WorkbenchID: testWorkbench, Title: "U"})
	f.env[999] = env("8")
	for _, kept := range []string{root, other} {
		third := map[string]string{root: other, other: root}[kept]
		f.procs.list = []Proc{hproc(999, 1, "/opt/bin/claude", kept), both, hproc(1001, 1, "/opt/bin/node", third)}
		wantRefused(t, f.holder(1000), RefusalWorktreeKept, "claude (pid 999)")
		// The worktree it holds now stays as well, so its other holder does.
		wantRefused(t, f.holder(1001), RefusalWorktreeKept, "server (pid 1000)")
	}
}

// A claude that started a session host: the host is its child and works in
// its folder, and a signal to the host would end every session in it.
func TestProj18_HostOfAnotherWorkspaceIsNotStoppable(t *testing.T) {
	f, root := holderFixture(t)
	f.addSession(SessionActivity{ID: 8, WorkbenchID: testWorkbench, Title: "U"})
	f.env[1500], f.env[1501] = env("7"), env("7")
	f.procs.list = []Proc{hproc(1500, 1, "/opt/bin/claude", root), hproc(1501, 1500, "/usr/local/bin/watchtower", root),
		hproc(1502, 1501, "/opt/bin/claude", "/"), hproc(1503, 1501, "/opt/bin/claude", "/")}
	f.runs = []sessionhost.HostRun{{Pid: 1502, Row: testSession, Scope: "other"}}
	wantRefused(t, f.holder(1500), RefusalOtherWorkspace, "")
	wantRefused(t, f.holder(1501), RefusalOtherWorkspace, "")

	// With an unfinished session here below it too, the rows name that one.
	f.runs = append(f.runs, sessionhost.HostRun{Pid: 1503, Row: 8, Scope: testScope})
	for _, pid := range []int{1500, 1501} {
		h := f.holder(pid)
		wantRefused(t, h, RefusalSessionUnfinished, "")
		if h.SessionID != 8 || h.SessionTitle != "U" {
			t.Errorf("row = %+v, want it to name the unfinished session", h)
		}
	}
}

// The guard of an unfinished session covers every worktree a holder is in,
// whatever keeps that worktree, and only the innermost one.
func TestProj18_GuardOfEveryWorktreeAHolderIsIn(t *testing.T) {
	setup := func(t *testing.T) (f *fixture, built, works string) {
		f, built = holderFixture(t)
		works = f.ownWorktree(otherWT)
		f.addSession(SessionActivity{ID: 8, WorkbenchID: testWorkbench, Title: "U", AgentCwd: filepath.Join(built, "sub"),
			ReportedAt: time.Now().Add(-72 * time.Hour)})
		return f, built, works
	}
	t.Run("kept for uncommitted changes", func(t *testing.T) {
		f, built, works := setup(t)
		writeFile(t, filepath.Join(built, "new.txt"), "x\n")
		f.procs.list = []Proc{hproc(1599, 1, "/opt/bin/term", "/"), hproc(1600, 1599, built+"/bin/server", works)}
		wantRefused(t, f.holder(1600), RefusalWorktreeKept, "session “U”")
	})
	t.Run("an orphan of it", func(t *testing.T) {
		f, built, works := setup(t)
		f.procs.list = []Proc{hproc(1600, 1, built+"/bin/server", works)}
		wantRefused(t, f.holder(1600), RefusalWorktreeKept, "session “U”")
	})
	t.Run("the main checkout", func(t *testing.T) {
		f := newFixture(t)
		f.env = map[int]envAnswer{}
		inside := filepath.Join(".claude", "worktrees", "wt")
		gitIn(t, f.repo, "worktree", "add", "-q", "-b", "feature/in", inside)
		root := filepath.Join(f.repo, inside)
		gitIn(t, root, "push", "-q", "-u", "origin", "feature/in")
		f.record(root, "feature/in")
		f.store.activity = []SessionActivity{{ID: 8, WorkbenchID: testWorkbench, Title: "U", AgentCwd: f.repo}}
		f.procs.list = []Proc{hproc(1600, 1, "/opt/bin/node", root)}
		wantStoppable(t, f.holder(1600), 0, "", "")

		// Built in the main checkout: does not count.
		f.procs.list[0].Exe = f.repo + "/bin/server"
		wantStoppable(t, f.holder(1600), 0, "", "")

		// Built in the worktree and working in the main checkout: does.
		f.procs.list = []Proc{hproc(1599, 1, "/opt/bin/term", "/"), hproc(1600, 1599, root+"/bin/server", f.repo)}
		wantRefused(t, f.holder(1600), RefusalWorktreeKept, "session “U”")
	})
}

func TestHolderRowsGroupPrograms(t *testing.T) {
	f, root := holderFixture(t)
	f.addSession(SessionActivity{ID: 9, WorkbenchID: testWorkbench, Title: "V", Finished: true})
	for _, pid := range []int{1100, 1101, 1102, 1103, 1105} {
		f.env[pid] = env("7")
	}
	f.env[1104] = env("9")
	node, cli := hproc(1102, 1100, "/opt/bin/node", root), hproc(1103, 1101, "/usr/local/bin/watchtower", root)
	foreign := hproc(1104, 1100, "/opt/bin/node", root)
	f.procs.list = []Proc{
		foreign, cli, node,
		hproc(1101, 1100, "/usr/bin/make", "/"), // outside the worktree
		hproc(1100, 1, "/opt/bin/claude", root),
		hproc(1105, 1101, "/opt/bin/node", root), // under a program outside
	}
	rows := f.holders()
	if len(rows) != 2 || rows[0].PID != 1100 || rows[1].PID != 1104 {
		t.Fatalf("rows = %+v, want 1100 and the other session's 1104", rows)
	}
	want := []HolderProgram{
		{Key: "", PID: 1101, Name: "make"},
		{Key: procKey(node), PID: 1102, Name: "node"},
		{Key: procKey(cli), PID: 1103, Name: "watchtower"},
		{Key: "process:1105:" + holderStart, PID: 1105, Name: "node"},
	}
	if !slices.Equal(rows[0].Programs, want) {
		t.Errorf("programs = %+v, want %+v", rows[0].Programs, want)
	}
	wantStoppable(t, rows[0], testSession, "T", finishedAt)
	wantStoppable(t, rows[1], 9, "V", "")

	// Anything it started that belongs to an unfinished session refuses the
	// row, one that works outside the worktree included.
	f.addSession(SessionActivity{ID: 8, WorkbenchID: testWorkbench, Title: "U"})
	f.env[1101] = env("8")
	h := f.holder(1100)
	wantRefused(t, h, RefusalSessionUnfinished, "")
	if h.SessionID != 8 || h.SessionTitle != "U" || h.FinishedAt != "" {
		t.Errorf("row = %+v, want it to name the unfinished session", h)
	}
	for _, p := range h.Programs {
		if p.Key != "" {
			t.Errorf("program %+v of a refused row has a key", p)
		}
	}
	wantRefused(t, f.holder(1102), RefusalWorktreeKept, "claude (pid 1100)")
}

// gitFailingIn is failingGit for the runs in dir only.
type gitFailingIn struct {
	failingGit
	dir string
}

func (g gitFailingIn) RunGit(ctx context.Context, dir, bin string, args ...string) ([]byte, int, error) {
	if dir == g.dir {
		return g.failingGit.RunGit(ctx, dir, bin, args...)
	}
	return g.SystemGit.RunGit(ctx, dir, bin, args...)
}

// A child in another worktree has its own row: what keeps that worktree is
// not what keeps its starter's.
func TestHolderRowsSplitByWorktree(t *testing.T) {
	f, root := holderFixture(t)
	other := f.ownWorktree(otherWT)
	f.commit(other, "more.txt", "more\n")
	f.env[1700], f.env[1701], f.env[1702] = env("7"), env("7"), env("7")
	inOther := hproc(1702, 1701, "/opt/bin/node", other)
	f.procs.list = []Proc{hproc(1700, 1, "/opt/bin/claude", root), hproc(1701, 1700, "/bin/zsh", other), inOther}
	rows := f.holders()
	if len(rows) != 2 || rows[0].PID != 1700 || rows[1].PID != 1701 {
		t.Fatalf("rows = %+v, want 1700 and 1701", rows)
	}
	if rows[0].Worktree != root || rows[0].WorktreeStays != "" || len(rows[0].Programs) != 0 {
		t.Errorf("row = %+v, want the clean worktree and no program", rows[0])
	}
	if rows[1].Worktree != other || rows[1].WorktreeStays != ReasonUnpushedCommits ||
		!slices.Equal(rows[1].Programs, []HolderProgram{{Key: procKey(inOther), PID: 1702, Name: "node"}}) {
		t.Errorf("row = %+v, want the other worktree, %s and its program", rows[1], ReasonUnpushedCommits)
	}
	wantStoppable(t, rows[1], testSession, "T", finishedAt)

	// Its worktree is read too: a failure there is an error of the listing.
	gitIn(t, other, "push", "-q", "origin", "HEAD")
	f.git = gitFailingIn{failGitOn("status", "--porcelain", "-z"), other}
	if list, err := Holders(context.Background(), f.deps(), Request{SessionID: testSession}); err == nil {
		t.Errorf("Holders = %+v, want an error", list)
	}
}

func TestHolderRowsNameTheNextCatch(t *testing.T) {
	for _, c := range []struct {
		name, want string
		set        func(f *fixture, root string)
	}{
		{"clean", "", func(*fixture, string) {}},
		{"unpushed commits", ReasonUnpushedCommits, func(f *fixture, root string) { f.commit(root, "more.txt", "more\n") }},
		{"a git operation", ReasonOperationInProgress, func(f *fixture, root string) {
			writeFile(f.t, filepath.Join(gitIn(f.t, root, "rev-parse", "--absolute-git-dir"), "MERGE_HEAD"), "x\n")
		}},
		{"a nested repository", ReasonContainsWorktree, func(f *fixture, root string) {
			f.commit(root, ".gitignore", "inner/\n")
			gitIn(f.t, root, "push", "-q", "origin", "HEAD")
			gitIn(f.t, root, "init", "-q", "inner")
		}},
		{"ignored files", ReasonIgnoredFiles, func(f *fixture, root string) {
			f.commit(root, ".gitignore", "notes.txt\n")
			gitIn(f.t, root, "push", "-q", "origin", "HEAD")
			writeFile(f.t, filepath.Join(root, "notes.txt"), "a plan\n")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, root := holderFixture(t)
			f.procs.list = []Proc{hproc(1200, 1, "/opt/bin/node", root)}
			c.set(f, root)
			h := f.holder(1200)
			if h.WorktreeStays != c.want || !h.Stoppable {
				t.Errorf("row = %+v, want stoppable and worktree_stays %q", h, c.want)
			}
		})
	}
	t.Run("uncommitted changes", func(t *testing.T) {
		f, root := holderFixture(t)
		f.procs.list = []Proc{hproc(1200, 1, "/opt/bin/node", root)}
		writeFile(t, filepath.Join(root, "new.txt"), "x\n")
		if rows := f.holders(); len(rows) != 0 {
			t.Errorf("rows = %+v, want none: stopping it would free nothing", rows)
		}
	})
}

// Language servers and orphans keep no worktree here: neither is a holder.
func TestHolderRowsLeaveOutOrphansAndLanguageServers(t *testing.T) {
	f, root := holderFixture(t)
	f.procs.list = []Proc{
		hproc(1300, 1, root+"/.build/stub", root), hproc(1301, 1, "/opt/bin/gopls", root),
		hproc(1302, 1, "/opt/bin/node", root), hproc(1303, 1302, "/opt/bin/gopls", root),
	}
	rows := f.holders()
	if len(rows) != 1 || rows[0].PID != 1302 ||
		!slices.Equal(rows[0].Programs, []HolderProgram{{PID: 1303, Name: "gopls"}}) {
		t.Errorf("rows = %+v, want 1302 alone, with gopls named and without a key", rows)
	}
}

// The set a stop reads: what a confirmed key may signal, and
// the session of every scanned process that has one here.
func TestHoldersOfSet(t *testing.T) {
	f, root := holderFixture(t)
	f.env[1400], f.env[1401], f.env[1402], f.env[1403] = env("7"), env("7"), env("7"), env("99")
	claude, node := hproc(1400, 1, "/opt/bin/claude", root), hproc(1401, 1400, "/opt/bin/node", root)
	far, foreign := hproc(1402, 1, "/opt/bin/node", "/"), hproc(1403, 1, "/opt/bin/node", "/")
	f.procs.list = []Proc{claude, node, far, foreign}
	b, err := newBuilder(context.Background(), f.deps(), Request{SessionID: testSession, NoSize: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holdersOf(context.Background(), f.deps(), []*builder{b}); err == nil {
		t.Error("a builder that was not evaluated lists nothing without an error")
	}
	b.evaluate(context.Background())
	set, err := holdersOf(context.Background(), f.deps(), []*builder{b})
	if err != nil {
		t.Fatal(err)
	}
	if len(set.stoppable) != 2 || set.stoppable[procKey(claude)] != claude || set.stoppable[procKey(node)] != node {
		t.Errorf("stoppable = %+v, want the row and its program", set.stoppable)
	}
	var owned []string
	for k, id := range set.owner {
		owned = append(owned, strings.TrimSuffix(k, holderStart)+strconv.FormatInt(id, 10))
	}
	slices.Sort(owned)
	if !slices.Equal(owned, []string{"process:1400:7", "process:1401:7", "process:1402:7"}) {
		t.Errorf("owner = %v", owned)
	}
}

// The app reads an empty title with a session id as a deleted session, so a
// session that exists is never listed without a title.
func TestHolderOfASessionWithABlankTitle(t *testing.T) {
	for _, tc := range []struct {
		name, title string
		gone        bool
		want        string
	}{
		{name: "empty", want: "session 9"},
		{name: "spaces", title: "  ", want: "session 9"},
		{name: "titled", title: "T", want: "T"},
		{name: "deleted row", gone: true, want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, root := holderFixture(t)
			const other = 9
			f.addSession(SessionActivity{ID: other, WorkbenchID: testWorkbench, Title: tc.title, Finished: true})
			id := int64(other)
			if tc.gone {
				id = 99 // a session host's run whose row was deleted
			}
			f.runs = []sessionhost.HostRun{{Pid: 1400, Row: id, Scope: testScope}}
			f.procs.list = []Proc{hproc(1400, 1, "/opt/bin/claude", root)}

			if h := f.holder(1400); h.SessionID != id || h.SessionTitle != tc.want {
				t.Errorf("session %d titled %q, want %d titled %q", h.SessionID, h.SessionTitle, id, tc.want)
			}
		})
	}
}
