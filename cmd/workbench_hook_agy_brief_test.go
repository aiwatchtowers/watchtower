package cmd

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/sessionagent"
	"watchtower/internal/sessionfeed"
	"watchtower/internal/sessionhost"
)

// agyRun is a run of the row's agent: the session host gives each its own token.
func agyRun(t *testing.T, token string) { t.Setenv(sessionhost.RunTokenEnv, token) }

// agyBriefOf runs the hook of payload and gives the brief it hands over.
func agyBriefOf(t *testing.T, payload string) string {
	t.Helper()
	out, errOut := agyHook(t, payload)
	require.Empty(t, errOut, payload)
	tick()
	return agyBrief(t, payload, out)
}

func isWorkbenchBrief(t *testing.T, text string) {
	t.Helper()
	assert.True(t, strings.HasPrefix(text, sessionfeed.BriefPrefix), text)
	assert.Contains(t, text, `"acme"`)
	assert.Contains(t, text, "Board rules:")
}

func agyNext(t *testing.T, conversation string, n int) string {
	return agyPayload(t, "PreInvocation", conversation, map[string]any{"invocationNum": n})
}

func TestAgyBriefAtSessionStart(t *testing.T) {
	agyClock(t)
	database, _, row := agyRowFixture(t)
	agyRun(t, "run-1")
	isWorkbenchBrief(t, agyBriefOf(t, agyPayload(t, "SessionStart", agyRoot, nil)))
	for _, p := range []string{
		agyNext(t, agyRoot, 0), agyNext(t, agyRoot, 1), agyPayload(t, "Stop", agyRoot, nil), agyNext(t, agyRoot, 0),
		agyPayload(t, "SessionStart", agyRoot, nil),
	} {
		assert.Empty(t, agyBriefOf(t, p), p)
	}

	// A conversation begun inside the run knows nothing of it.
	isWorkbenchBrief(t, agyBriefOf(t, agyPayload(t, "SessionStart", agyOther, nil)))
	assert.Empty(t, agyBriefOf(t, agyNext(t, agyOther, 0)))
	assert.Equal(t, agyOther, codexRow(t, database, row).AgentSessionID.String)

	// Back to the first one in the same run: it has the brief.
	assert.Empty(t, agyBriefOf(t, agyNext(t, agyRoot, 0)))
	assert.Empty(t, agyBriefOf(t, agyNext(t, agyRoot, 1)))
}

// A resumed run has no SessionStart: its first model call gets the brief.
func TestAgyBriefOnResumeOnce(t *testing.T) {
	agyClock(t)
	database, _, row := agyRowFixture(t)
	agyRun(t, "run-1")
	isWorkbenchBrief(t, agyBriefOf(t, agyPayload(t, "SessionStart", agyRoot, nil)))
	assert.Empty(t, agyBriefOf(t, agyNext(t, agyRoot, 0)))

	agyRun(t, "run-2")
	isWorkbenchBrief(t, agyBriefOf(t, agyNext(t, agyRoot, 0)))
	assert.Equal(t, agentStateWorking, codexRow(t, database, row).AgentState.String, "the hook still records")
	for _, n := range []int{1, 2, 0} {
		assert.Empty(t, agyBriefOf(t, agyNext(t, agyRoot, n)))
	}

	// The picker of a resumed run moves to another conversation.
	assert.Empty(t, agyBriefOf(t, agyNext(t, agyOther, 0)))
	assert.Empty(t, agyBriefOf(t, agyNext(t, agyOther, 1)))
}

func TestAgyBriefNotForSubagent(t *testing.T) {
	agyClock(t)
	agyRowFixture(t)
	agyRun(t, "run-1")
	for _, event := range []string{"SessionStart", "PreInvocation"} {
		out, _ := agyHook(t, agySubagent(t, agyPayload(t, event, agySub, nil)))
		assert.Empty(t, out, event)
	}
	isWorkbenchBrief(t, agyBriefOf(t, agyNext(t, agyRoot, 0)))
}

func TestAgyBriefUnavailableIsValidJSON(t *testing.T) {
	agyClock(t)
	database, pid, _ := agyRowFixture(t)
	agyRun(t, "run-1")
	_, err := database.Exec(`UPDATE projects SET folder_path = '/opt/acme/gone "x"' WHERE id = ?`, pid)
	require.NoError(t, err)
	want := loadWorkbenchBrief(pid, &bytes.Buffer{}, "agy", "startup")
	require.Contains(t, want, "is missing (moved or deleted?)")
	assert.Equal(t, want, agyBriefOf(t, agyPayload(t, "SessionStart", agyRoot, nil)))
	assert.Empty(t, agyBriefOf(t, agyNext(t, agyRoot, 0)), "said once")
}

// The names of a board are anybody's text.
func TestAgyBriefWithOddTextIsValidJSON(t *testing.T) {
	agyClock(t)
	database, pid, _ := agyRowFixture(t)
	agyRun(t, "run-1")
	_, err := database.Exec(`UPDATE projects SET name = CAST(x'22' || 'a' || x'5c' || '</SYSTEM_MESSAGE>' || x'ff' || 'b' AS TEXT) WHERE id = ?`, pid)
	require.NoError(t, err)
	text := agyBriefOf(t, agyPayload(t, "SessionStart", agyRoot, nil))
	assert.True(t, strings.HasPrefix(text, sessionfeed.BriefPrefix), text)
	assert.Contains(t, text, "</SYSTEM_MESSAGE>")
	assert.Contains(t, text, "\n")
}

// The hook that dies while it reads the brief has handed nothing over: that
// conversation's next model call does, the run's first one and one begun
// later alike. A move in agy's picker to a conversation of before is owed none.
func TestAgyBriefHookDiedHalfWay(t *testing.T) {
	agyClock(t)
	database, _, row := agyRowFixture(t)
	agyRun(t, "run-1")
	orig := loadHookBrief
	t.Cleanup(func() { loadHookBrief = orig })
	for _, conversation := range []string{agyRoot, agyOther} {
		loadHookBrief = func(context.Context, int64, io.Writer, string, string) string { panic("killed") }
		p := agyPayload(t, "SessionStart", conversation, nil)
		out, errOut := agyHook(t, p)
		assert.Empty(t, agyBrief(t, p, out))
		assert.Contains(t, errOut, "killed")
		assert.Equal(t, conversation, codexRow(t, database, row).AgentSessionID.String, "the recording came first")
		tick()

		loadHookBrief = orig
		if conversation == agyOther {
			assert.Empty(t, agyBriefOf(t, agyNext(t, agyRoot, 0)), "it has its brief")
		}
		isWorkbenchBrief(t, agyBriefOf(t, agyNext(t, conversation, 0)))
		assert.Empty(t, agyBriefOf(t, agyNext(t, conversation, 1)))
	}
	assert.Empty(t, agyBriefOf(t, agyNext(t, agyThird, 0)), "the picker")
}

// The whole start of a conversation begun in the run is refused: the row stays
// where it was and nothing says that a brief is owed. The next model call then
// moves the row as the picker does, and brings none until the next run.
func TestAgyBriefStartNotRecorded(t *testing.T) {
	agyClock(t)
	database, _, row := agyRowFixture(t)
	agyRun(t, "run-1")
	isWorkbenchBrief(t, agyBriefOf(t, agyPayload(t, "SessionStart", agyRoot, nil)))
	_, err := database.Exec(`CREATE TRIGGER no_move BEFORE UPDATE OF agent_session_id ON terminal_sessions
		BEGIN SELECT RAISE(ABORT, 'refused'); END`)
	require.NoError(t, err)
	p := agyPayload(t, "SessionStart", agyOther, nil)
	out, errOut := agyHook(t, p)
	assert.Empty(t, agyBrief(t, p, out))
	assert.Contains(t, errOut, "refused")
	assert.Equal(t, agyRoot, codexRow(t, database, row).AgentSessionID.String)
	_, err = database.Exec(`DROP TRIGGER no_move`)
	require.NoError(t, err)
	tick()
	assert.Empty(t, agyBriefOf(t, agyNext(t, agyOther, 0)))
	assert.Equal(t, agyOther, codexRow(t, database, row).AgentSessionID.String)
	agyRun(t, "run-2")
	isWorkbenchBrief(t, agyBriefOf(t, agyNext(t, agyOther, 0)))
}

// A claim the database refuses hands nothing over; the conversation's next
// model call tries again.
func TestAgyBriefClaimRefused(t *testing.T) {
	agyClock(t)
	database, _, _ := agyRowFixture(t)
	agyRun(t, "run-1")
	require.Empty(t, agyBrief(t, agyTool(t, "PreToolUse", agyRoot, 1), ""))
	for _, conversation := range []string{agyRoot, agyOther} {
		_, err := database.Exec(`CREATE TRIGGER no_claim BEFORE UPDATE ON terminal_sessions
			WHEN json_extract(NEW.agent_turns, '$.brief') IS NOT json_extract(OLD.agent_turns, '$.brief')
			BEGIN SELECT RAISE(ABORT, 'refused'); END`)
		require.NoError(t, err)
		p := agyPayload(t, "SessionStart", conversation, nil)
		out, errOut := agyHook(t, p)
		assert.Empty(t, agyBrief(t, p, out))
		assert.Contains(t, errOut, "refused")
		_, err = database.Exec(`DROP TRIGGER no_claim`)
		require.NoError(t, err)
		tick()
		isWorkbenchBrief(t, agyBriefOf(t, agyNext(t, conversation, 0)))
		assert.Empty(t, agyBriefOf(t, agyNext(t, conversation, 1)))
	}
}

// The claim neither migrates nor waits beyond its own second: the hook's time
// has no room for either. A newer binary's database stays as it was, and a
// writer that holds the lock leaves the brief to the next model call.
func TestAgyBriefClaimNeverMigratesOrWaitsLong(t *testing.T) {
	agyClock(t)
	database, _, _ := agyRowFixture(t)
	agyRun(t, "run-1")
	orig := loadHookBrief
	t.Cleanup(func() { loadHookBrief = orig })
	meanwhile := func(do func()) {
		loadHookBrief = func(ctx context.Context, id int64, stderr io.Writer, agent, source string) string {
			text := orig(ctx, id, stderr, agent, source)
			do()
			return text
		}
	}
	var newest int64
	require.NoError(t, database.QueryRow(`SELECT max(version_id) FROM goose_db_version`).Scan(&newest))
	meanwhile(func() {
		_, err := database.Exec(`DELETE FROM goose_db_version WHERE version_id = ?`, newest)
		require.NoError(t, err)
	})
	p := agyPayload(t, "SessionStart", agyRoot, nil)
	out, errOut := agyHook(t, p)
	assert.Empty(t, errOut)
	isWorkbenchBrief(t, agyBrief(t, p, out))
	var left int64
	require.NoError(t, database.QueryRow(`SELECT max(version_id) FROM goose_db_version`).Scan(&left))
	assert.Less(t, left, newest, "the claim ran no migration")
	_, err := database.Exec(`INSERT INTO goose_db_version (version_id, is_applied) VALUES (?, 1)`, newest)
	require.NoError(t, err)
	tick()

	var lock *sql.Tx
	meanwhile(func() {
		var err error
		lock, err = database.Begin()
		require.NoError(t, err)
	})
	p = agyPayload(t, "SessionStart", agyOther, nil)
	start := time.Now()
	out, errOut = agyHook(t, p)
	assert.Less(t, time.Since(start), 5*sessionRecordBusyTimeout)
	require.NoError(t, lock.Rollback())
	assert.Empty(t, agyBrief(t, p, out))
	assert.Contains(t, errOut, "brief not handed over")
	loadHookBrief = orig
	tick()
	isWorkbenchBrief(t, agyBriefOf(t, agyNext(t, agyOther, 0)))
}

const agyKilledHookEnv = "WT_AGY_KILLED_HOOK" // where the child hook stops: load, print

// stopHere says on the real stdout that the child got here, and waits for its kill.
func stopHere() {
	fmt.Println("here")
	_, _ = io.Copy(io.Discard, os.Stdin)
	os.Exit(3)
}

type stopOnWrite struct{}

func (stopOnWrite) Write([]byte) (int, error) { stopHere(); return 0, nil }

// A hook killed for real: while it reads the brief the run's next model call
// brings it; between the claim and the print this run has none, the next has.
func TestAgyBriefHookKilled(t *testing.T) {
	if at := os.Getenv(agyKilledHookEnv); at != "" {
		if at == "load" {
			loadHookBrief = func(context.Context, int64, io.Writer, string, string) string { stopHere(); return "" }
		}
		flagConfig = os.Getenv("WATCHTOWER_CONFIG_PATH")
		h, err := hookAgentModule("agy")
		require.NoError(t, err)
		runCodexSessionStateHook(h, strings.NewReader(agyPayload(t, "SessionStart", agyRoot, nil)), stopOnWrite{}, os.Stderr)
		return
	}
	for at, again := range map[string]bool{"load": true, "print": false} {
		t.Run(at, func(t *testing.T) {
			database, _, row := agyRowFixture(t)
			agyRun(t, "run-1")
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAgyBriefHookKilled$")
			child.Env = append(os.Environ(), "GO_WANT_HELPER_PROCESS=1", agyKilledHookEnv+"="+at, "WATCHTOWER_CONFIG_PATH="+flagConfig)
			child.Stderr = os.Stderr
			child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			kill := func() error { return syscall.Kill(-child.Process.Pid, syscall.SIGKILL) }
			child.Cancel = kill
			_, err := child.StdinPipe() // open until the kill
			require.NoError(t, err)
			stdout, err := child.StdoutPipe()
			require.NoError(t, err)
			require.NoError(t, child.Start())
			reaped := false
			reap := func() {
				if !reaped {
					reaped = true
					_ = kill()
					_ = child.Wait()
				}
			}
			t.Cleanup(reap)
			line, err := bufio.NewReader(stdout).ReadString('\n')
			require.NoError(t, err)
			require.Equal(t, "here\n", line)
			reap()
			assert.Equal(t, agyRoot, codexRow(t, database, row).AgentSessionID.String)

			next := func() string {
				p := agyNext(t, agyRoot, 0)
				out, errOut := agyHook(t, p)
				require.Empty(t, errOut)
				return agyBrief(t, p, out)
			}
			if again {
				isWorkbenchBrief(t, next())
			}
			assert.Empty(t, next())
			agyRun(t, "run-2")
			isWorkbenchBrief(t, next())
		})
	}
}

// The hook's time for the brief ends: what can be read without more waiting
// is handed over, and a brief that does not come at all is the unavailable
// line, claimed as any other.
func TestAgyBriefOutOfTime(t *testing.T) {
	agyClock(t)
	_, pid, _ := agyRowFixture(t)
	agyRun(t, "run-1")
	over, end := context.WithCancel(context.Background())
	end()
	origDeadlines, origLoad := hookBriefDeadlines, loadHookBrief
	t.Cleanup(func() { hookBriefDeadlines, loadHookBrief = origDeadlines, origLoad })
	hookBriefDeadlines = func() (soft, hard context.Context, stop func()) { return over, context.Background(), func() {} }
	loads := 0
	loadHookBrief = func(ctx context.Context, id int64, stderr io.Writer, agent, source string) string {
		loads++
		assert.Error(t, ctx.Err(), "the brief is read under the hook's deadline")
		return origLoad(ctx, id, stderr, agent, source)
	}
	p := agyPayload(t, "SessionStart", agyRoot, nil)
	out, _ := agyHook(t, p)
	isWorkbenchBrief(t, agyBrief(t, p, out))
	assert.Equal(t, 1, loads)
	tick()

	hookBriefDeadlines = func() (soft, hard context.Context, stop func()) { return over, over, func() {} }
	stuck, left := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(stuck); <-left })
	loadHookBrief = func(_ context.Context, _ int64, stderr io.Writer, _, _ string) string {
		defer close(left)
		<-stuck
		fmt.Fprintln(stderr, "too late")
		return "too late"
	}
	assert.Equal(t, briefUnavailable(pid, "is unavailable: it took too long to read"),
		agyBriefOf(t, agyPayload(t, "SessionStart", agyOther, nil)))
	assert.Empty(t, agyBriefOf(t, agyNext(t, agyOther, 0)), "said once")
}

// The deadline leaves room for the claim and the print inside the limit agy
// gives the hook.
func TestAgyBriefDeadlineIsBelowTheHooksLimit(t *testing.T) {
	soft, hard, stop := hookBriefDeadlines()
	defer stop()
	s, ok := soft.Deadline()
	require.True(t, ok)
	h, ok := hard.Deadline()
	require.True(t, ok)
	assert.True(t, s.Before(h))
	a, ok := sessionagent.For("agy")
	require.True(t, ok)
	limits := 0
	for _, spec := range a.HookSpecs() {
		if spec.Event == "SessionStart" || spec.Event == "PreInvocation" {
			limits++
			limit := time.Duration(spec.TimeoutSec) * time.Second
			assert.LessOrEqual(t, time.Until(h)+2*sessionRecordBusyTimeout, limit, spec.Event)
		}
	}
	assert.Equal(t, 2, limits)
}

// The host died and started the same conversation again: a new run, though
// the row still has the mark of the one before.
func TestAgyBriefAfterHostRestart(t *testing.T) {
	agyClock(t)
	agyRowFixture(t)
	agyRun(t, "run-1")
	isWorkbenchBrief(t, agyBriefOf(t, agyPayload(t, "SessionStart", agyRoot, nil)))
	assert.Empty(t, agyBriefOf(t, agyNext(t, agyRoot, 0))) // no Stop: killed here
	agyRun(t, "run-2")
	isWorkbenchBrief(t, agyBriefOf(t, agyNext(t, agyRoot, 0)))
	assert.Empty(t, agyBriefOf(t, agyNext(t, agyRoot, 1)))
}

// Without the host's token no hook can tell a new run: only a new
// conversation gets the brief.
func TestAgyBriefWithoutRunToken(t *testing.T) {
	agyClock(t)
	agyRowFixture(t)
	require.Empty(t, os.Getenv(sessionhost.RunTokenEnv))
	assert.Empty(t, agyBriefOf(t, agyNext(t, agyOther, 0)))
	isWorkbenchBrief(t, agyBriefOf(t, agyPayload(t, "SessionStart", agyRoot, nil)))
	assert.Empty(t, agyBriefOf(t, agyNext(t, agyRoot, 0)))
}

// Two hooks that both saw no claim: one hands the brief over.
func TestAgyBriefRaceHasOneWinner(t *testing.T) {
	database, pid, row := agyRowFixture(t)
	ok, err := database.SetTerminalAgentSessionID(row, pid, agyRoot, "")
	require.NoError(t, err)
	require.True(t, ok)
	agyRun(t, "run-1")
	// Neither claims before both have read the brief.
	var reads atomic.Int32
	both := make(chan struct{})
	origDeadlines := hookBriefDeadlines
	hookBriefDeadlines = func() (soft, hard context.Context, stop func()) {
		return context.Background(), context.Background(), func() {}
	}
	orig := loadHookBrief
	t.Cleanup(func() { loadHookBrief, hookBriefDeadlines = orig, origDeadlines })
	loadHookBrief = func(context.Context, int64, io.Writer, string, string) string {
		if reads.Add(1) == 2 {
			close(both)
		}
		select {
		case <-both:
		case <-time.After(time.Minute): // the other hook never came: fail, do not hang
			t.Error("only one hook read the brief")
		}
		return "the brief"
	}
	h, err := hookAgentModule("agy")
	require.NoError(t, err)
	payloads := []string{agyPayload(t, "SessionStart", agyRoot, nil), agyNext(t, agyRoot, 0)}
	outs, errOuts := make([]bytes.Buffer, 2), make([]bytes.Buffer, 2)
	var done sync.WaitGroup
	for i, p := range payloads {
		done.Add(1)
		go func() {
			defer done.Done()
			runCodexSessionStateHook(h, strings.NewReader(p), &outs[i], &errOuts[i])
		}()
	}
	done.Wait()
	given := 0
	for i, p := range payloads {
		assert.Empty(t, errOuts[i].String())
		if agyBrief(t, p, outs[i].String()) != "" {
			given++
		}
	}
	assert.Equal(t, 1, given)
	var stored sql.NullString
	require.NoError(t, database.QueryRow(`SELECT agent_turns FROM terminal_sessions WHERE id = ?`, row).Scan(&stored))
	assert.NotContains(t, stored.String, "run-1", "the token stays out of the database")
}
