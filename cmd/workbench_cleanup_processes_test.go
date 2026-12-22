package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
	"watchtower/internal/sessioncleanup"
	"watchtower/internal/sessionhost"
)

// The pids of the fake scans lie past macOS's highest, so none is this test
// process or one of its ancestors.
const (
	holderPID = 900001
	otherPID  = 900002
	procStart = "Tue Dec 22 10:00:00 2026"
)

// holdingProcs is a process table of fakes: a signalled one leaves it unless
// it is named in survive. No real process is read or signalled.
type holdingProcs struct {
	list      []sessioncleanup.Proc
	survive   map[int]bool
	signalled []int
	scanErr   error
	onScan    func()
	onSignal  func()
}

func (p *holdingProcs) Scan(context.Context) ([]sessioncleanup.Proc, error) {
	if p.onScan != nil {
		p.onScan()
	}
	return slices.Clone(p.list), p.scanErr
}

func (p *holdingProcs) Terminate(proc sessioncleanup.Proc, _ ...syscall.Signal) error {
	p.signalled = append(p.signalled, proc.PID)
	if p.onSignal != nil {
		p.onSignal()
	}
	if !p.survive[proc.PID] {
		p.list = slices.DeleteFunc(p.list, func(q sessioncleanup.Proc) bool { return q.PID == proc.PID })
	}
	return nil
}

// fakeProc is a process working in cwd whose executable lies outside every
// worktree: a holder, never an orphan.
func fakeProc(pid int, cwd string) sessioncleanup.Proc {
	return sessioncleanup.Proc{PID: pid, PPID: 1, UID: os.Getuid(), Start: procStart,
		Exe: "/opt/acme/bin/node", Cwd: cwd}
}

func keyOf(p sessioncleanup.Proc) string {
	return "process:" + strconv.Itoa(p.PID) + ":" + p.Start
}

// useProcs puts procs behind the fixture's cleanups, with a grace that is
// over at the first scan: no test waits for a survivor.
func useProcs(t *testing.T, procs *holdingProcs) {
	t.Helper()
	prev := cleanupDeps
	cleanupDeps = func(d *db.DB) sessioncleanup.Deps {
		deps := prev(d)
		deps.Procs, deps.OrphanGrace = procs, time.Nanosecond
		return deps
	}
	t.Cleanup(func() { cleanupDeps = prev })
}

func useSessionReads(t *testing.T, change func(*sessioncleanup.SessionReads)) {
	t.Helper()
	prev := cleanupSessionReads
	cleanupSessionReads = func(dbPath string) *sessioncleanup.SessionReads {
		reads := prev(dbPath)
		change(reads)
		return reads
	}
	t.Cleanup(func() { cleanupSessionReads = prev })
}

// endSession marks the fixture's session deleted by the owner: only an ended
// session's processes are stopped.
func (f *cleanupFixture) endSession() {
	f.t.Helper()
	_, err := f.database.Exec(`UPDATE terminal_sessions SET delete_requested_at = ? WHERE id = ?`,
		time.Now().UTC().Format(time.RFC3339), f.session)
	require.NoError(f.t, err)
}

// heldWorktree is a pushed worktree of the ended session with one process
// working in it.
func (f *cleanupFixture) heldWorktree(t *testing.T) (string, *holdingProcs) {
	t.Helper()
	root := f.pushedWorktree("wt", "feat/x")
	f.endSession()
	procs := &holdingProcs{list: []sessioncleanup.Proc{fakeProc(holderPID, root)}}
	useProcs(t, procs)
	return root, procs
}

func (f *cleanupFixture) appArgs(extra ...string) []string {
	return append([]string{"--session=" + f.sessionArg(), "--workbench=" + strconv.FormatInt(f.wb, 10),
		"--live-session=4242"}, extra...)
}

func decodeHolders(t *testing.T, out string) sessioncleanup.HolderList {
	t.Helper()
	var list sessioncleanup.HolderList
	require.NoError(t, json.Unmarshal([]byte(out), &list), out)
	return list
}

// doneLine is the plan of a stream's last line.
func doneLine(t *testing.T, out string) sessioncleanup.Result {
	t.Helper()
	lines := streamLines(t, out)
	require.NotEmpty(t, lines)
	last := lines[len(lines)-1]
	require.Equal(t, "done", lineEvent(t, last), out)
	var res sessioncleanup.Result
	require.NoError(t, json.Unmarshal(last["plan"], &res), out)
	return res
}

// Listing and stopping processes is the owner's, from the app: never an
// agent's, a sweep's or an automatic cleanup's, and only in the two shapes.
func TestProj18_StopFlagsAreTheOwnersOnly(t *testing.T) {
	f := newCleanupFixture(t)
	_, procs := f.heldWorktree(t)
	s, wb := f.sessionArg(), strconv.FormatInt(f.wb, 10)
	key := keyOf(procs.list[0])
	list := []string{"--session", s, "--processes", "--json"}
	stop := []string{"--session", s, "--apply", "--stop-process", key}
	with := func(base []string, extra ...string) []string { return append(slices.Clone(base), extra...) }

	for _, tc := range []struct {
		name, caller, want string
		args               []string
	}{
		{name: "listing inside the session itself", caller: s, args: list, want: "inside terminal session"},
		{name: "listing inside a session, none named", caller: s, args: []string{"--processes", "--json"}, want: "--session"},
		{name: "stop inside the session itself", caller: s, args: stop, want: "inside terminal session"},
		{name: "stop inside a session, none named", caller: s, args: stop[2:], want: "inside terminal session"},
		{name: "listing of a sweep", args: []string{"--workbench", wb, "--sweep", "--processes", "--json"}, want: "--sweep"},
		{name: "stop with a sweep", args: []string{"--workbench", wb, "--sweep", "--apply", "--item", "branch:feat/x",
			"--stop-process", key}, want: "--sweep"},
		{name: "listing automatic", args: with(list, "--automatic"), want: "--automatic"},
		{name: "stop automatic", args: with(stop, "--automatic"), want: "--automatic"},
		{name: "stop without apply", args: []string{"--session", s, "--stop-process", key}, want: "needs --apply"},
		{name: "stop with item", args: with(stop, "--item", "branch:feat/x"), want: "--item"},
		{name: "listing with apply", args: with(list, "--apply"), want: "--apply"},
		{name: "listing with stream", args: with(list, "--stream"), want: "--stream"},
		{name: "listing with stop", args: with(list, "--stop-process", key), want: "do not go together"},
		{name: "listing with stop and apply", args: with(list, "--stop-process", key, "--apply"), want: "do not go together"},
		{name: "listing without json", args: []string{"--session", s, "--processes"}, want: "needs --json"},
		{name: "listing without session", args: []string{"--processes", "--json"}, want: "needs --session"},
		{name: "key without a start", args: with(stop, "--stop-process", "process:12"), want: `--stop-process: "process:12" is not a process key`},
		{name: "key of another kind", args: with(stop, "--stop-process", "branch:feat/x"), want: "not a process key"},
		{name: "key with a padded pid", args: with(stop, "--stop-process", "process:012:"+procStart), want: "not a process key"},
		{name: "empty key", args: with(stop, "--stop-process="), want: "not a process key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.caller != "" {
				t.Setenv(terminalSessionEnv, tc.caller)
			}
			out, err := runCleanupCmd(t, tc.args...)
			requireExitCode(t, err, 2)
			assert.Contains(t, err.Error(), tc.want)
			assert.NotContains(t, out, `"processes"`)
		})
	}
	assert.Empty(t, procs.signalled)
	assert.False(t, f.storedResult().Valid)
}

func TestProj18_ProcessListingSignalsNothing(t *testing.T) {
	f := newCleanupFixture(t)
	root, procs := f.heldWorktree(t)
	orphan := sessioncleanup.Proc{PID: otherPID, PPID: 1, UID: os.Getuid(), Start: procStart,
		Exe: filepath.Join(root, ".build", "stub"), Cwd: root}
	procs.list = append(procs.list, orphan)
	var writeErr error
	var scanned bool
	prev := cleanupDeps
	cleanupDeps = func(d *db.DB) sessioncleanup.Deps {
		procs.onScan = func() {
			scanned = true
			_, writeErr = d.Exec(`UPDATE terminal_sessions SET title = title`)
		}
		return prev(d)
	}
	t.Cleanup(func() { cleanupDeps = prev })
	cfg, err := loadWorkbenchCLIConfig()
	require.NoError(t, err)
	scratch := filepath.Join(cfg.WorkspaceDir(), coachScratchDir, "old")
	require.NoError(t, os.MkdirAll(scratch, 0o700))
	long := time.Now().Add(-72 * time.Hour)
	require.NoError(t, os.Chtimes(scratch, long, long))

	out, err := runCleanupCmd(t, f.appArgs("--processes", "--json")...)
	require.NoError(t, err, out)

	list := decodeHolders(t, out)
	require.Len(t, list.Processes, 1, out)
	assert.Equal(t, keyOf(procs.list[0]), list.Processes[0].Key)
	assert.Equal(t, root, list.Processes[0].Worktree)
	assert.True(t, list.Processes[0].Stoppable, out)
	assert.Empty(t, procs.signalled)
	assert.True(t, scanned)
	assert.Error(t, writeErr, "the listing's handle is read-only")
	assert.False(t, f.storedResult().Valid)
	assert.DirExists(t, scratch)
	assert.DirExists(t, root)
}

// A row refused for what an unfinished session's process below it says names
// that session.
func TestCleanupProcesses_RefusedRowNamesTheUnfinishedDescendant(t *testing.T) {
	f := newCleanupFixture(t)
	root, procs := f.heldWorktree(t)
	res, err := f.database.Exec(`INSERT INTO terminal_sessions (project_id, kind, title, folder_path, claude_session_id, created_at)
		VALUES (?, 'claude', 'T2', ?, 'c-descendant', ?)`, f.wb, f.repo, time.Now().UTC().Format(time.RFC3339))
	require.NoError(t, err)
	child, err := res.LastInsertId()
	require.NoError(t, err)
	below := fakeProc(otherPID, "/")
	below.PPID = holderPID
	procs.list = append(procs.list, below)
	useSessionReads(t, func(r *sessioncleanup.SessionReads) {
		r.Runs = func(context.Context) ([]sessionhost.HostRun, error) {
			return []sessionhost.HostRun{{Pid: otherPID, Row: child, Scope: r.Scope}}, nil
		}
	})

	out, err := runCleanupCmd(t, f.appArgs("--processes", "--json")...)
	require.NoError(t, err, out)

	list := decodeHolders(t, out)
	require.Len(t, list.Processes, 1, out)
	h := list.Processes[0]
	assert.Equal(t, root, h.Worktree)
	assert.Equal(t, sessioncleanup.RefusalSessionUnfinished, h.Refusal)
	assert.Equal(t, child, h.SessionID)
	assert.Equal(t, "T2", h.SessionTitle)
}

// The two argument lists the app builds (SessionCleanupCenter.holdersArguments
// and cleanupArguments with stopping keys).
func TestCleanupProcesses_TheAppsArgumentsListAndStop(t *testing.T) {
	f := newCleanupFixture(t)
	root, procs := f.heldWorktree(t)

	out, err := runCleanupCmd(t, f.appArgs("--processes", "--json")...)
	require.NoError(t, err, out)
	list := decodeHolders(t, out)
	require.Len(t, list.Processes, 1, out)

	out, err = runCleanupCmd(t, f.appArgs("--apply", "--stop-process="+list.Processes[0].Key, "--json", "--stream")...)
	require.NoError(t, err, out)

	res := doneLine(t, out)
	require.Len(t, res.Stopped, 1, out)
	assert.Equal(t, sessioncleanup.StopExited, res.Stopped[0].Outcome)
	assert.Equal(t, []int{holderPID}, procs.signalled)
	assert.NoDirExists(t, root)
}

func TestProj18_StoppedLegacyHostSessionIsNotLive(t *testing.T) {
	f := newCleanupFixture(t)
	root, procs := f.heldWorktree(t)
	// W6 keeps a worktree a live session's agent works in.
	_, err := f.database.Exec(`UPDATE terminal_sessions SET agent_cwd = ? WHERE id = ?`, root, f.session)
	require.NoError(t, err)
	prev := cleanupLegacyLive
	cleanupLegacyLive = func(context.Context) ([]int64, error) { return []int64{f.session}, nil }
	t.Cleanup(func() { cleanupLegacyLive = prev })
	useSessionReads(t, func(r *sessioncleanup.SessionReads) {
		r.Env = func(int) (sessioncleanup.EnvSession, error) {
			return sessioncleanup.EnvSession{Value: f.sessionArg()}, nil
		}
	})

	// The control: the legacy row is live and nothing is stopped. Without the
	// process, so that W5 does not answer before W6.
	holders := procs.list
	procs.list = nil
	out, err := runCleanupCmd(t, "--session", f.sessionArg(), "--apply", "--json")
	require.NoError(t, err, out)
	kept := cleanupItem(t, decodeCleanup(t, out), "worktree:"+root)
	assert.False(t, kept.Done, out)
	assert.Equal(t, sessioncleanup.ReasonSessionInIt, kept.Reason, out)
	require.DirExists(t, root)
	procs.list = holders

	out, err = runCleanupCmd(t, "--session", f.sessionArg(), "--processes", "--json")
	require.NoError(t, err, out)
	list := decodeHolders(t, out)
	require.Len(t, list.Processes, 1, out)
	assert.Equal(t, root, list.Processes[0].Worktree, out)
	// The stop retires the legacy row, so nothing else will keep the worktree.
	assert.Empty(t, list.Processes[0].WorktreeStays, out)
	assert.True(t, list.Processes[0].Stoppable, out)

	out, err = runCleanupCmd(t, "--session", f.sessionArg(), "--apply", "--stop-process", keyOf(procs.list[0]), "--json")
	require.NoError(t, err, out)

	res := decodeCleanup(t, out)
	require.Len(t, res.Stopped, 1, out)
	assert.Equal(t, sessioncleanup.StopExited, res.Stopped[0].Outcome)
	assert.True(t, cleanupItem(t, res, "worktree:"+root).Done, out)
	assert.NoDirExists(t, root)
}

// An apply that fails after the signals says what became of them in text
// mode; the JSON and stream outputs the app reads carry only the failure.
func TestCleanupProcesses_AFailureAfterTheSignalsKeepsTheOutcomes(t *testing.T) {
	for name, output := range map[string][]string{"text": nil, "json": {"--json"}, "stream": {"--json", "--stream"}} {
		t.Run(name, func(t *testing.T) {
			f := newCleanupFixture(t)
			_, procs := f.heldWorktree(t)
			procs.onSignal = func() {
				_, err := f.database.Exec(`ALTER TABLE terminal_session_worktrees RENAME TO gone`)
				require.NoError(t, err)
			}

			args := append([]string{"cleanup", "--session", f.sessionArg(), "--apply",
				"--stop-process", keyOf(procs.list[0])}, output...)
			out, errOut, err := runWorkbench(t, args...)

			require.ErrorContains(t, err, "terminal_session_worktrees")
			requireNotUsage(t, err)
			require.Equal(t, []int{holderPID}, procs.signalled)
			assert.NotContains(t, out, `"done"`)
			switch name {
			case "text":
				assert.Empty(t, out)
				assert.Contains(t, errOut, "exited   process node (pid 900001)")
			case "json":
				assert.Empty(t, out)
				assert.NotContains(t, errOut, "pid 900001")
			case "stream":
				for line := range strings.Lines(out) {
					var event map[string]json.RawMessage
					require.NoError(t, json.Unmarshal([]byte(line), &event), out)
					assert.NotEqual(t, "done", lineEvent(t, event), out)
				}
				assert.NotContains(t, out+errOut, "pid 900001")
			}
		})
	}
}

// A process that stays and one that may not be stopped are outcomes, not a
// failure: they are printed with the cleanup's result.
func TestCleanupProcesses_SurvivorsAndRefusalsArePrinted(t *testing.T) {
	for _, asJSON := range []bool{true, false} {
		t.Run(strconv.FormatBool(asJSON), func(t *testing.T) {
			f := newCleanupFixture(t)
			root, procs := f.heldWorktree(t)
			outside := fakeProc(otherPID, "/")
			procs.list = append(procs.list, outside)
			procs.survive = map[int]bool{holderPID: true}
			gone := "process:900003:" + procStart

			args := []string{"--session", f.sessionArg(), "--apply", "--stop-process", keyOf(procs.list[0]),
				"--stop-process", keyOf(outside), "--stop-process", gone}
			if asJSON {
				args = append(args, "--json")
			}
			out, err := runCleanupCmd(t, args...)
			require.NoError(t, err, out)

			assert.DirExists(t, root)
			assert.Equal(t, []int{holderPID}, procs.signalled)
			if !asJSON {
				assert.Contains(t, out, "survived process node (pid 900001)")
				assert.Contains(t, out, "refused  process node (pid 900002)")
				assert.Contains(t, out, "exited   process (pid 900003)")
				assert.Contains(t, out, "a process is running")
				return
			}
			res := decodeCleanup(t, out)
			var got []string
			for _, s := range res.Stopped {
				got = append(got, s.Outcome)
			}
			assert.Equal(t, []string{sessioncleanup.StopSurvived, sessioncleanup.StopRefused, sessioncleanup.StopExited}, got)
			assert.Equal(t, sessioncleanup.ReasonProcessRunning, cleanupItem(t, res, "worktree:"+root).Reason)
		})
	}
}

// A read that failed ends the listing or the stop before any signal, with
// nothing on stdout.
func TestCleanupProcesses_AFailedReadIsAnErrorAndNoJSON(t *testing.T) {
	failed := errors.New("read failed")
	for _, tc := range []struct {
		name string
		fail func(*testing.T, *cleanupFixture, *holdingProcs)
	}{
		{"scan", func(_ *testing.T, _ *cleanupFixture, p *holdingProcs) { p.scanErr = failed }},
		{"session hosts", func(t *testing.T, _ *cleanupFixture, _ *holdingProcs) {
			useSessionReads(t, func(r *sessioncleanup.SessionReads) {
				r.Runs = func(context.Context) ([]sessionhost.HostRun, error) { return nil, failed }
			})
		}},
		{"earlier session host", func(t *testing.T, _ *cleanupFixture, _ *holdingProcs) {
			prev := cleanupLegacyLive
			cleanupLegacyLive = func(context.Context) ([]int64, error) { return nil, failed }
			t.Cleanup(func() { cleanupLegacyLive = prev })
		}},
		{"old database", func(t *testing.T, f *cleanupFixture, _ *holdingProcs) {
			_, err := f.database.Exec(`DROP TABLE workbench_cache_folders`)
			require.NoError(t, err)
			failed = errors.New("migration 00235")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failed = errors.New("read failed")
			f := newCleanupFixture(t)
			root, procs := f.heldWorktree(t)
			key := keyOf(procs.list[0])
			tc.fail(t, f, procs)

			for _, args := range [][]string{
				{"--processes", "--json"},
				{"--apply", "--stop-process", key, "--json"},
			} {
				stdout, _, err := runWorkbench(t, append([]string{"cleanup", "--session", f.sessionArg()}, args...)...)
				requireNotUsage(t, err)
				assert.Contains(t, err.Error(), failed.Error())
				assert.Empty(t, stdout)
			}
			assert.Empty(t, procs.signalled)
			assert.DirExists(t, root)
		})
	}
}

// The flags are checked before the database is opened; a missing one is an
// error that creates nothing.
func TestCleanupProcesses_MissingDatabase(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	unsetTerminalSessionEnv(t)
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte("active_workspace: test\n"), 0o600))
	original := flagConfig
	flagConfig = configPath
	t.Cleanup(func() { flagConfig = original })
	cfg, err := loadWorkbenchCLIConfig()
	require.NoError(t, err)

	_, err = runCleanupCmd(t, "--session", "1", "--apply", "--stop-process", "process:x:y")
	requireExitCode(t, err, 2)
	for _, args := range [][]string{
		{"--session", "1", "--processes", "--json"},
		{"--session", "1", "--apply", "--stop-process", "process:1:" + procStart},
	} {
		stdout, _, err := runWorkbench(t, append([]string{"cleanup"}, args...)...)
		requireNotUsage(t, err)
		assert.Empty(t, stdout)
		assert.NoFileExists(t, cfg.DBPath())
	}
}

// The golden file the app's decoder reads is what the command writes.
func TestSessionHoldersGolden(t *testing.T) {
	const (
		tree7  = "/tmp/acme/.claude/worktrees/session-7"
		tree9  = "/tmp/acme/.claude/worktrees/session-9"
		tree12 = "/tmp/acme/.claude/worktrees/session-12"
		done   = "2026-12-22T09:30:00Z"
	)
	row := func(pid int, at, name, tree string) sessioncleanup.Holder {
		return sessioncleanup.Holder{Key: "process:" + strconv.Itoa(pid) + ":Tue Dec 22 " + at + " 2026", PID: pid,
			Name: name, Worktree: tree, Folder: tree, Programs: []sessioncleanup.HolderProgram{}}
	}
	claude := row(5321, "10:00:00", "claude", tree7)
	claude.SessionID, claude.SessionTitle, claude.FinishedAt, claude.Stoppable = 7, "T", done, true
	claude.Programs = []sessioncleanup.HolderProgram{
		{Key: "process:5322:Tue Dec 22 10:00:05 2026", PID: 5322, Name: "node"},
		{PID: 5323, Name: "make"},
	}
	zsh := row(5340, "10:01:00", "zsh", tree7)
	zsh.WorktreeStays, zsh.Stoppable, zsh.Leftover = sessioncleanup.ReasonUnpushedCommits, true, true
	unfinished := row(5377, "10:02:00", "claude", tree9)
	unfinished.SessionID, unfinished.SessionTitle, unfinished.Refusal = 9, "T2", sessioncleanup.RefusalSessionUnfinished
	kept := row(5402, "10:03:00", "node", tree9)
	kept.SessionID, kept.SessionTitle, kept.FinishedAt = 7, "T", done
	kept.Refusal, kept.KeptBy = sessioncleanup.RefusalWorktreeKept, "claude (pid 5377)"
	deleted := row(5500, "10:04:00", "python3", tree12)
	deleted.Folder, deleted.SessionID, deleted.Stoppable = tree12+"/web", 12, true

	var got bytes.Buffer
	require.NoError(t, writeJSON(&got, sessioncleanup.HolderList{
		Processes: []sessioncleanup.Holder{claude, zsh, unfinished, kept, deleted}}))
	want, err := os.ReadFile(filepath.Join("testdata", "session_holders.golden.json"))
	require.NoError(t, err)
	assert.Equal(t, string(want), got.String())
}

// A key and a name with spaces, a comma and a non-ASCII letter go from the
// listing through the flag unchanged.
func TestStopProcessKeyRoundTrip(t *testing.T) {
	f := newCleanupFixture(t)
	_, procs := f.heldWorktree(t)
	procs.list[0].Start = "mar. 22 déc., 10:00:00 2026"
	procs.list[0].Exe = "/opt/acme/bin/acme é tool"

	out, err := runCleanupCmd(t, "--session", f.sessionArg(), "--processes", "--json")
	require.NoError(t, err, out)
	list := decodeHolders(t, out)
	require.Len(t, list.Processes, 1, out)
	listed := list.Processes[0]
	require.Equal(t, keyOf(procs.list[0]), listed.Key)
	require.Equal(t, "acme é tool", listed.Name)

	out, err = runCleanupCmd(t, "--session", f.sessionArg(), "--apply", "--stop-process", listed.Key, "--json")
	require.NoError(t, err, out)
	res := decodeCleanup(t, out)
	require.Len(t, res.Stopped, 1, out)
	assert.Equal(t, listed.Key, res.Stopped[0].Key)
	assert.Equal(t, listed.Name, res.Stopped[0].Name)
	assert.Equal(t, []int{holderPID}, procs.signalled)
}

func TestCleanupResultHasNoStoppedWithoutTheFlag(t *testing.T) {
	f := newCleanupFixture(t)
	_, procs := f.heldWorktree(t)

	out, err := runCleanupCmd(t, "--session", f.sessionArg(), "--apply", "--json")
	require.NoError(t, err, out)
	assert.NotContains(t, out, `"stopped"`)
	assert.Empty(t, procs.signalled)

	out, err = runCleanupCmd(t, "--session", f.sessionArg(), "--apply", "--stop-process", keyOf(procs.list[0]), "--json")
	require.NoError(t, err, out)
	var raw struct {
		Stopped []map[string]any `json:"stopped"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &raw), out)
	require.Len(t, raw.Stopped, 1, out)
	for _, k := range []string{"key", "pid", "name", "outcome", "error"} {
		assert.Contains(t, raw.Stopped[0], k)
	}
	assert.Len(t, raw.Stopped[0], 5)
}

// Without a holder the listing is an empty array, never null.
func TestCleanupProcesses_EmptyListing(t *testing.T) {
	f := newCleanupFixture(t)
	f.pushedWorktree("wt", "feat/x")

	out, err := runCleanupCmd(t, "--session", f.sessionArg(), "--processes", "--json")
	require.NoError(t, err, out)
	assert.Equal(t, `{"processes":[]}`, strings.Join(strings.Fields(out), ""))
}

// The real reads name a workspace as the session hosts do, so another
// workspace's session is never taken for ours. No session host is asked.
func TestSystemSessionReads(t *testing.T) {
	reads := systemSessionReads("/home/acme/watchtower.db")
	assert.Equal(t, sessionhost.Scope("/home/acme/watchtower.db"), reads.Scope)
	assert.NotNil(t, reads.Runs)
	assert.NotNil(t, reads.Env)
}

// The scope is of the database that was opened: a workspace switch after
// the open cannot pair one workspace's rows with another's scope.
func TestCleanupProcesses_TheScopeIsTheOpenedDatabases(t *testing.T) {
	f := newCleanupFixture(t)
	f.heldWorktree(t)
	cfg, err := loadWorkbenchCLIConfig()
	require.NoError(t, err)
	var paths []string
	prev := cleanupSessionReads
	cleanupSessionReads = func(dbPath string) *sessioncleanup.SessionReads {
		paths = append(paths, dbPath)
		return prev(dbPath)
	}
	t.Cleanup(func() { cleanupSessionReads = prev })

	out, err := runCleanupCmd(t, "--session", f.sessionArg(), "--processes", "--json")

	require.NoError(t, err, out)
	assert.Equal(t, []string{cfg.DBPath()}, paths)
}
