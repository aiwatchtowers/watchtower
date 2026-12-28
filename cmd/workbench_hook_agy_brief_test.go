package cmd

import (
	"bytes"
	"database/sql"
	"io"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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

// The hook that dies while it reads the brief has handed nothing over: the
// run's next model call does.
func TestAgyBriefHookDiedHalfWay(t *testing.T) {
	agyClock(t)
	database, _, row := agyRowFixture(t)
	agyRun(t, "run-1")
	orig := loadHookBrief
	t.Cleanup(func() { loadHookBrief = orig })
	loadHookBrief = func(int64, io.Writer, string, string) string { panic("killed") }
	p := agyPayload(t, "SessionStart", agyRoot, nil)
	out, errOut := agyHook(t, p)
	assert.Empty(t, agyBrief(t, p, out))
	assert.Contains(t, errOut, "killed")
	assert.Equal(t, agyRoot, codexRow(t, database, row).AgentSessionID.String, "the recording came first")

	loadHookBrief = orig
	isWorkbenchBrief(t, agyBriefOf(t, agyNext(t, agyRoot, 0)))
	assert.Empty(t, agyBriefOf(t, agyNext(t, agyRoot, 1)))
}

// A claim the database refuses hands nothing over; the next model call tries again.
func TestAgyBriefClaimRefused(t *testing.T) {
	agyClock(t)
	database, _, _ := agyRowFixture(t)
	agyRun(t, "run-1")
	require.Empty(t, agyBrief(t, agyTool(t, "PreToolUse", agyRoot, 1), ""))
	_, err := database.Exec(`CREATE TRIGGER no_claim BEFORE UPDATE ON terminal_sessions
		WHEN json_extract(NEW.agent_turns, '$.brief') IS NOT NULL BEGIN SELECT RAISE(ABORT, 'refused'); END`)
	require.NoError(t, err)
	p := agyPayload(t, "SessionStart", agyRoot, nil)
	out, errOut := agyHook(t, p)
	assert.Empty(t, agyBrief(t, p, out))
	assert.Contains(t, errOut, "refused")
	_, err = database.Exec(`DROP TRIGGER no_claim`)
	require.NoError(t, err)
	isWorkbenchBrief(t, agyBriefOf(t, agyNext(t, agyRoot, 0)))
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
	var both sync.WaitGroup
	both.Add(2)
	orig := loadHookBrief
	t.Cleanup(func() { loadHookBrief = orig })
	loadHookBrief = func(int64, io.Writer, string, string) string {
		both.Done()
		both.Wait()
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
