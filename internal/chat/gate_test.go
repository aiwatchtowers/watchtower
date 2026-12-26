package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/chat/connectorpolicy"
	"watchtower/internal/tools"
)

// fakeSink is an ActionSink with the registry's transitions: a row moves by
// conditional steps only, so a test sees exactly what a session could do.
type fakeSink struct {
	mu         sync.Mutex
	rows       map[int64]*fakeRow
	next       int64
	proposeErr error
	statusErr  error // ActionStatus fails with it for every row
	// beforeCancel runs (under no lock) when CancelCall is entered: a test
	// lands the owner's Approve between the timeout and the cancel.
	beforeCancel func(id int64)
	// onExpireOrphans runs when ExpireOrphans is called.
	onExpireOrphans func()
	// beforePropose and beforeStatus run (under no lock) when the call is
	// entered: a test holds the gate there.
	beforePropose func()
	beforeStatus  func(id int64)
	afterClaim    func(id int64)
	statusReads   int // ActionStatus reads that found a row, counted under mu
}

type fakeRow struct {
	call     ConnectorCall
	builtin  *BuiltinCall // a builtin_tool_call row; nil for a connector call
	status   string
	input    json.RawMessage
	result   string
	callErr  string
	reason   string
	finishes int
}

func newFakeSink() *fakeSink { return &fakeSink{rows: map[int64]*fakeRow{}} }

func (s *fakeSink) ProposeConnectorCall(_ context.Context, c ConnectorCall) (int64, error) {
	if s.beforePropose != nil {
		s.beforePropose()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.proposeErr != nil {
		return 0, s.proposeErr
	}
	s.next++
	s.rows[s.next] = &fakeRow{call: c, status: "pending", input: append(json.RawMessage(nil), c.Input...)}
	return s.next, nil
}

func (s *fakeSink) ProposeBuiltinCall(_ context.Context, c BuiltinCall) (int64, error) {
	if s.beforePropose != nil {
		s.beforePropose()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.proposeErr != nil {
		return 0, s.proposeErr
	}
	s.next++
	s.rows[s.next] = &fakeRow{builtin: &c, status: "pending", input: append(json.RawMessage(nil), c.Input...)}
	return s.next, nil
}

func (s *fakeSink) ActionStatus(_ context.Context, id int64) (string, error) {
	s.mu.Lock()
	hook := s.beforeStatus // set while the gate runs: read under the lock
	s.mu.Unlock()
	if hook != nil {
		hook(id)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.statusErr != nil {
		return "", s.statusErr
	}
	r, ok := s.rows[id]
	if !ok {
		return "", errors.New("no such row")
	}
	s.statusReads++
	return r.status, nil
}

func (s *fakeSink) ClaimApproved(_ context.Context, id int64) (json.RawMessage, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.rows[id]
	if r == nil || r.status != "approved" {
		return nil, false, nil
	}
	r.status = "executing"
	if s.afterClaim != nil {
		s.mu.Unlock()
		s.afterClaim(id)
		s.mu.Lock()
	}
	return r.input, true, nil
}

func (s *fakeSink) FinishCall(_ context.Context, id int64, result, callErr string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.rows[id]
	if r == nil || r.status != "executing" {
		return errors.New("not executing")
	}
	r.finishes++
	r.result, r.callErr, r.status = result, callErr, "applied"
	if callErr != "" {
		r.status = "failed"
	}
	return nil
}

func (s *fakeSink) CancelCall(_ context.Context, id int64, reason string) (bool, error) {
	if s.beforeCancel != nil {
		s.beforeCancel(id)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.rows[id]
	if r == nil || r.status != "pending" {
		return false, nil
	}
	r.status, r.reason = "rejected", reason
	return true, nil
}

func (s *fakeSink) ExpireCall(_ context.Context, id int64, reason string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.rows[id]
	if r == nil || (r.status != "pending" && r.status != "approved") {
		return false, nil
	}
	r.status, r.reason = "failed", reason
	return true, nil
}

func (s *fakeSink) ExpireOrphans(context.Context) error {
	if s.onExpireOrphans != nil {
		s.onExpireOrphans()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.rows {
		if r.status == "pending" || r.status == "approved" || r.status == "executing" {
			r.status, r.reason = "failed", "session ended before approval"
		}
	}
	return nil
}

// approve is the owner's Approve: pending → approved, with an edited input
// when one is given.
func (s *fakeSink) approve(id int64, input string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.rows[id]
	if r == nil || r.status != "pending" {
		return false
	}
	r.status = "approved"
	if input != "" {
		r.input = json.RawMessage(input)
	}
	return true
}

func (s *fakeSink) reject(id int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.rows[id]
	if r == nil || r.status != "pending" {
		return false
	}
	r.status = "rejected"
	return true
}

// row returns a copy of row id.
func (s *fakeSink) row(id int64) fakeRow {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.rows[id]; r != nil {
		return *r
	}
	return fakeRow{}
}

func (s *fakeSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.rows)
}

// waitRows waits until n rows were proposed.
func (s *fakeSink) waitRows(t *testing.T, n int) {
	t.Helper()
	waitUntil(t, fmt.Sprintf("%d proposed rows", n), func() bool { return s.count() >= n })
}

// waitUntil runs inside a testing/synctest bubble: it lets every goroutine
// settle, then advances virtual time a poll at a time until cond holds.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for {
		synctest.Wait()
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

const gmailSendInput = `{"to":"someone@example.com","body":"hello"}`

// canUseTool builds a can_use_tool request line; server "" is a built-in.
func canUseTool(requestID, toolUseID, tool, server, input string) string {
	srv := ""
	if server != "" {
		srv = `,"mcp_server":{"name":"` + server + `","source":"claudeai"}`
	}
	return `{"type":"control_request","request_id":"` + requestID + `","request":{"subtype":"can_use_tool","tool_name":"` +
		tool + `","display_name":"Send"` + srv + `,"input":` + input + `,"tool_use_id":"` + toolUseID + `"}}`
}

func gmailSend(requestID, toolUseID string) string {
	return canUseTool(requestID, toolUseID, "mcp__claude_ai_Gmail__send", "claude.ai Gmail", gmailSendInput)
}

// testConnectors is the mcp_status list the gate tests' fake CLI answers:
// Gmail (send unannotated) and Claude Docs, as the probe recorded them.
const testConnectors = `[` +
	`{"name":"claude.ai Gmail","status":"connected","source":"claudeai","config":{"type":"claudeai-proxy"},` +
	`"tools":[{"name":"send","annotations":{}},{"name":"search","annotations":{"readOnly":true}}]},` +
	`{"name":"claude.ai Claude Docs","status":"connected","source":"claudeai","config":{"type":"claudeai-proxy"},` +
	`"tools":[{"name":"read","annotations":{"readOnly":true}},{"name":"create","annotations":{}},` +
	`{"name":"update","annotations":{}},{"name":"batch","annotations":{}},{"name":"delete","annotations":{"destructive":true}}]}]`

// testCatalog is testConnectors as a snapshot.
func testCatalog(t *testing.T) ConnectorSnapshot {
	t.Helper()
	line := `{"type":"control_response","response":{"subtype":"success","request_id":"s","response":{"mcpServers":` + testConnectors + `}}}`
	servers, ok, err := parseMCPStatusResponse([]byte(line), "s")
	require.True(t, ok)
	require.NoError(t, err)
	return newConnectorSnapshot(time.Now(), servers, nil)
}

type gateFixture struct {
	opts     ClaudeOptions
	files    fakeFiles
	sink     *fakeSink
	pub      *PublishDir
	requests string
	status   string // the fake's mcp_status answers, one list per line
}

// setStatus makes the fake answer its k-th mcp_status with lists[k-1] (the
// last one repeating).
func (fx *gateFixture) setStatus(t *testing.T, lists ...string) {
	t.Helper()
	require.NoError(t, os.WriteFile(fx.status, []byte(strings.Join(lists, "\n")+"\n"), 0o600))
}

// gateFake runs the fake CLI in gate mode with requests as each turn's
// permission requests, behind a gate over a fake sink.
func gateFake(t *testing.T, requests ...string) *gateFixture {
	t.Helper()
	opts, f := fakeClaude(t, "gate")
	fx := &gateFixture{files: f, sink: newFakeSink(), requests: filepath.Join(filepath.Dir(f.argv), "requests")}
	fx.setRequests(t, requests...)
	pub, err := NewPublishDir(f.workDir, 7)
	require.NoError(t, err)
	fx.pub = pub
	fx.status = filepath.Join(filepath.Dir(f.argv), "mcp_status")
	fx.setStatus(t, testConnectors)
	opts.Env = append(opts.Env, "FAKE_CLAUDE_GATE_REQUESTS="+fx.requests, "FAKE_MCP_STATUS="+fx.status)
	opts.ClaudeAI = ClaudeAIMode{On: true, Connectors: true, Sandbox: testSandbox(t)}
	opts.Gate = &GateOptions{Sink: fx.sink, Publish: pub,
		Policy: connectorpolicy.Policy{Disabled: map[string]bool{}}, PollInterval: 10 * time.Millisecond}
	fx.opts = opts
	return fx
}

func (fx *gateFixture) setRequests(t *testing.T, requests ...string) {
	t.Helper()
	body := strings.Join(requests, "\n")
	if body != "" {
		body += "\n"
	}
	require.NoError(t, os.WriteFile(fx.requests, []byte(body), 0o600))
}

// controlAnswers returns the control_response lines the gate wrote to the
// CLI, by request id, in order.
func (fx *gateFixture) controlAnswers(t *testing.T) map[string][]map[string]json.RawMessage {
	t.Helper()
	data, err := os.ReadFile(fx.files.stdin)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	require.NoError(t, err)
	out := map[string][]map[string]json.RawMessage{}
	for _, line := range strings.Split(string(data), "\n") {
		var l struct {
			Type     string `json:"type"`
			Response struct {
				Subtype   string                     `json:"subtype"`
				RequestID string                     `json:"request_id"`
				Response  map[string]json.RawMessage `json:"response"`
			} `json:"response"`
		}
		if json.Unmarshal([]byte(line), &l) != nil || l.Type != "control_response" {
			continue
		}
		out[l.Response.RequestID] = append(out[l.Response.RequestID], l.Response.Response)
	}
	return out
}

func behavior(t *testing.T, answer map[string]json.RawMessage) string {
	t.Helper()
	var b string
	require.NoError(t, json.Unmarshal(answer["behavior"], &b))
	return b
}

func denyMessage(t *testing.T, answer map[string]json.RawMessage) string {
	t.Helper()
	var m string
	require.NoError(t, json.Unmarshal(answer["message"], &m))
	return m
}

// until reads h's events up to and including the first one of type want.
func (h *harness) until(want string) []Event {
	h.t.Helper()
	var out []Event
	for {
		e, ok := <-h.events
		require.True(h.t, ok, "session ended before a %s event", want)
		out = append(out, e)
		if e.Type == want {
			return out
		}
	}
}

func findEvent(evs []Event, typ, id string) (Event, int) {
	for i, e := range evs {
		if e.Type == typ && e.ID == id {
			return e, i
		}
	}
	return Event{}, -1
}

func TestChat05_ConnectorWriteWaitsForApproval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fx := gateFake(t, gmailSend("r1", "tu1"))
		h := startSession(t, NewClaudeBackend(fx.opts), nil)
		h.next(EventSessionReady)
		h.send(Command{Type: CommandTurn, TurnID: "t1", Text: "send it"})

		evs := h.until(EventToolWait)
		wait := evs[len(evs)-1]
		assert.Equal(t, "t1", wait.TurnID)
		assert.Equal(t, "tu1", wait.ID)
		assert.Equal(t, ToolWaitMessage, wait.Message)
		assert.EqualValues(t, 1, wait.ActionID)
		row := fx.sink.row(1)
		assert.Equal(t, "pending", row.status)
		assert.Equal(t, ConnectorCall{TurnID: "t1", Server: "claude.ai Gmail", Tool: "mcp__claude_ai_Gmail__send",
			Reason: "Send", Input: json.RawMessage(gmailSendInput)}, row.call)

		time.Sleep(100 * time.Millisecond) // ten polls
		assert.Empty(t, fx.controlAnswers(t)["r1"], "nothing reaches the CLI while the row is pending")

		edited := `{"to":"someone@example.com","body":"edited by the owner"}`
		require.True(t, fx.sink.approve(1, edited))
		end := h.next(EventToolEnd)
		require.NotNil(t, end.OK)
		assert.True(t, *end.OK)
		h.next(EventTurnDone)

		answers := fx.controlAnswers(t)["r1"]
		require.Len(t, answers, 1, "exactly one answer")
		assert.Equal(t, "allow", behavior(t, answers[0]))
		assert.JSONEq(t, edited, string(answers[0]["updatedInput"]), "the approved input runs, the owner's edit included")
		row = fx.sink.row(1)
		assert.Equal(t, "applied", row.status)
		assert.Equal(t, 1, row.finishes)
		assert.Equal(t, "ran", row.result)
		require.NoError(t, h.finish())
	})
}

func TestChat05_PublishOnlyFromThePublishDir(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		outside := filepath.Join(t.TempDir(), "page.html")
		fx := gateFake(t)
		inside := filepath.Join(fx.pub.Path(), "page.html")
		// The CLI's own __artifact* keys ride the request input: the allow must
		// carry them back byte for byte.
		insideInput := `{"action":"publish","file_path":"` + inside + `","icon":"code","__artifactPublishSourcePin":{"path":"` +
			inside + `","sha256":"0f0f"}}`
		fx.setRequests(t,
			canUseTool("r1", "tu1", "Artifact", "", `{"action":"publish","file_path":"`+outside+`"}`),
			canUseTool("r2", "tu2", "Artifact", "", insideInput),
			canUseTool("r3", "tu3", "Write", "", `{"file_path":"`+outside+`","content":"x"}`),
		)
		h := startSession(t, NewClaudeBackend(fx.opts), nil)
		h.next(EventSessionReady)
		h.send(Command{Type: CommandTurn, TurnID: "t1", Text: "publish"})
		h.next(EventTurnDone)
		require.NoError(t, h.finish())

		answers := fx.controlAnswers(t)
		require.Len(t, answers["r1"], 1)
		assert.Equal(t, "deny", behavior(t, answers["r1"][0]))
		assert.Contains(t, denyMessage(t, answers["r1"][0]), "may only publish files inside "+fx.pub.Path())
		require.Len(t, answers["r2"], 1)
		assert.Equal(t, "allow", behavior(t, answers["r2"][0]))
		assert.Equal(t, insideInput, string(answers["r2"][0]["updatedInput"]), "the request's input echoed")
		require.Len(t, answers["r3"], 1)
		assert.Equal(t, "deny", behavior(t, answers["r3"][0]))
		assert.Contains(t, denyMessage(t, answers["r3"][0]), "Write may only use files inside")
		assert.Zero(t, fx.sink.count(), "no approval row for a publish or a Write")
		_, err := os.Lstat(outside)
		assert.ErrorIs(t, err, os.ErrNotExist)
	})
}

func TestChat05_DeadSessionNeverRunsAnApprovedCall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fx := gateFake(t, gmailSend("r1", "tu1"))
		fx.opts.Gate.PollInterval = time.Hour // the approval is read only when the child's exit wakes the wait
		b := NewClaudeBackend(fx.opts)
		t.Cleanup(func() { _ = b.Close() })
		_, err := b.Start(context.Background())
		require.NoError(t, err)
		turnDone := make(chan error, 1)
		go func() { turnDone <- b.Turn(context.Background(), Command{TurnID: "t1", Text: "send"}, func(Event) {}) }()
		fx.sink.waitRows(t, 1)
		// The gate read the row as pending and sleeps on its hour-long poll: an
		// Approve before that read would be claimed by a live child.
		waitUntil(t, "the gate's first status read", func() bool {
			fx.sink.mu.Lock()
			defer fx.sink.mu.Unlock()
			return fx.sink.statusReads >= 1
		})

		// The owner approves; the child dies before the session claims it.
		require.True(t, fx.sink.approve(1, ""))
		fx.files.cli.last().kill()
		<-turnDone
		require.NoError(t, b.Close())
		row := fx.sink.row(1)
		assert.Equal(t, "failed", row.status, "an approved call of a dead child never runs")
		assert.Equal(t, "session ended before approval", row.reason)

		// A row a whole dead process left behind (no gate alive to expire it),
		// approved later: the next session start fails it before it spawns.
		orphan, err := fx.sink.ProposeConnectorCall(context.Background(), ConnectorCall{Server: "claude.ai Gmail", Tool: "send"})
		require.NoError(t, err)
		require.True(t, fx.sink.approve(orphan, ""))
		spawnedAtExpire := -1
		fx.sink.onExpireOrphans = func() { spawnedAtExpire = len(argvRuns(t, fx.files.argv)) }
		fx.setRequests(t)
		b2 := NewClaudeBackend(fx.opts)
		t.Cleanup(func() { _ = b2.Close() })
		_, err = b2.Start(context.Background())
		require.NoError(t, err)
		require.NoError(t, b2.Close())
		assert.Equal(t, 1, spawnedAtExpire, "ExpireOrphans runs before the new child spawns")
		_, claimed, err := fx.sink.ClaimApproved(context.Background(), orphan)
		require.NoError(t, err)
		assert.False(t, claimed)
		assert.Equal(t, "failed", fx.sink.row(orphan).status)
		assert.Empty(t, fx.controlAnswers(t)["r1"], "no answer at all reached either child")
	})
}

func TestChat02_GateDecisionsAreSteps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fx := gateFake(t)
		fx.setRequests(t,
			canUseTool("r1", "tu1", "Write", "", `{"file_path":"/etc/passwd","content":"x"}`),
			gmailSend("r2", "tu2"),
		)
		h := startSession(t, NewClaudeBackend(fx.opts), nil)
		h.next(EventSessionReady)
		h.send(Command{Type: CommandTurn, TurnID: "t1", Text: "go"})
		evs := h.until(EventToolWait)
		fx.sink.waitRows(t, 1)
		require.True(t, fx.sink.reject(1))
		evs = append(evs, h.until(EventTurnDone)...)
		require.NoError(t, h.finish())

		for _, e := range evs {
			assert.NotEqual(t, "reset", e.Type)
		}
		denied, _ := findEvent(evs, EventToolEnd, "tu1")
		require.NotNil(t, denied.OK)
		assert.False(t, *denied.OK, "a denied call is a red step")
		assert.Contains(t, denied.Summary, "Write may only use files inside")

		_, start := findEvent(evs, EventToolStart, "tu2")
		_, wait := findEvent(evs, EventToolWait, "tu2")
		asked, end := findEvent(evs, EventToolEnd, "tu2")
		require.True(t, start >= 0 && wait > start && end > wait, "tool_start → tool_wait → tool_end (%d, %d, %d)", start, wait, end)
		require.NotNil(t, asked.OK)
		assert.False(t, *asked.OK)
		assert.Contains(t, asked.Summary, "The owner rejected this call")
	})
}

func TestChat03_CloseWhileWaitingForApprovalRejectsAndReaps(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fx := gateFake(t, gmailSend("r1", "tu1"))
		b := NewClaudeBackend(fx.opts)
		t.Cleanup(func() { _ = b.Close() })
		_, err := b.Start(context.Background())
		require.NoError(t, err)
		child := fx.files.cli.last()
		turnDone := make(chan error, 1)
		go func() { turnDone <- b.Turn(context.Background(), Command{TurnID: "t1", Text: "send"}, func(Event) {}) }()
		fx.sink.waitRows(t, 1)

		require.NoError(t, b.Close())
		<-turnDone
		row := fx.sink.row(1)
		assert.Equal(t, "rejected", row.status)
		assert.Equal(t, "stopped", row.reason)
		answers := fx.controlAnswers(t)["r1"]
		require.Len(t, answers, 1)
		assert.Equal(t, denyStopped, denyMessage(t, answers[0]))
		assert.False(t, child.alive(), "Close reaped the child")
		_, err = os.Stat(fx.pub.Path())
		assert.ErrorIs(t, err, os.ErrNotExist, "Close removes the publish dir")
	})
}

func TestGate_TimeoutCancelsAndTellsTheModel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fx := gateFake(t, gmailSend("r1", "tu1"))
		fx.opts.Gate.ApprovalTimeout = 50 * time.Millisecond
		h := startSession(t, NewClaudeBackend(fx.opts), nil)
		h.next(EventSessionReady)
		h.send(Command{Type: CommandTurn, TurnID: "t1", Text: "send"})
		end := h.next(EventToolEnd)
		h.next(EventTurnDone)
		require.NoError(t, h.finish())

		require.NotNil(t, end.OK)
		assert.False(t, *end.OK)
		assert.Contains(t, end.Summary, "did not approve within 50ms")
		row := fx.sink.row(1)
		assert.Equal(t, "rejected", row.status)
		assert.Equal(t, "not approved within 50ms", row.reason)
	})
}

func TestGate_ApprovalWindowIsFifteenMinutes(t *testing.T) {
	assert.Equal(t, "15 minutes", approvalWindow(GateApprovalTimeout))
	assert.Contains(t, claudeAIConnectorsOn, "up to "+approvalWindow(GateApprovalTimeout)+", then it is cancelled",
		"the prompt names the gate's own timeout")
	assert.Equal(t, "1 minute", approvalWindow(time.Minute))
	assert.Equal(t, "1m30s", approvalWindow(90*time.Second))
}

func TestGate_ApproveRacingTimeoutHasOneOutcome(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fx := gateFake(t, gmailSend("r1", "tu1"))
		fx.opts.Gate.ApprovalTimeout = 50 * time.Millisecond
		// The owner's Approve lands after the timeout fired, before the cancel.
		fx.sink.beforeCancel = func(id int64) { fx.sink.approve(id, "") }
		h := startSession(t, NewClaudeBackend(fx.opts), nil)
		h.next(EventSessionReady)
		h.send(Command{Type: CommandTurn, TurnID: "t1", Text: "send"})
		end := h.next(EventToolEnd)
		h.next(EventTurnDone)
		require.NoError(t, h.finish())

		require.NotNil(t, end.OK)
		assert.True(t, *end.OK, "the approved call ran")
		answers := fx.controlAnswers(t)["r1"]
		require.Len(t, answers, 1, "one outcome: never both an allow and a deny")
		assert.Equal(t, "allow", behavior(t, answers[0]))
		row := fx.sink.row(1)
		assert.Equal(t, "applied", row.status)
		assert.Equal(t, 1, row.finishes)
	})
}

func TestGate_TwoParallelAsksAreIndependent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fx := gateFake(t, gmailSend("r1", "tu1"), gmailSend("r2", "tu2"))
		h := startSession(t, NewClaudeBackend(fx.opts), nil)
		h.next(EventSessionReady)
		h.send(Command{Type: CommandTurn, TurnID: "t1", Text: "send both"})
		// The rows are proposed concurrently: find which is which by the
		// tool_wait events.
		waits := map[string]int64{}
		for len(waits) < 2 {
			e := h.next(EventToolWait)
			waits[e.ID] = e.ActionID
		}
		require.True(t, fx.sink.reject(waits["tu1"]))
		end := h.next(EventToolEnd)
		assert.Equal(t, "tu1", end.ID)
		synctest.Wait()
		assert.Equal(t, "pending", fx.sink.row(waits["tu2"]).status, "rejecting one leaves the other waiting")
		assert.Empty(t, fx.controlAnswers(t)["r2"])

		require.True(t, fx.sink.approve(waits["tu2"], ""))
		end = h.next(EventToolEnd)
		assert.Equal(t, "tu2", end.ID)
		require.NotNil(t, end.OK)
		assert.True(t, *end.OK)
		h.next(EventTurnDone)
		require.NoError(t, h.finish())
		assert.Equal(t, "rejected", fx.sink.row(waits["tu1"]).status)
		assert.Equal(t, "applied", fx.sink.row(waits["tu2"]).status)
	})
}

func TestGate_StopDeniesWaitingCall(t *testing.T) {
	t.Run("pending row is rejected", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fx := gateFake(t, gmailSend("r1", "tu1"))
			h := startSession(t, NewClaudeBackend(fx.opts), nil)
			h.next(EventSessionReady)
			h.send(Command{Type: CommandTurn, TurnID: "t1", Text: "send"})
			h.next(EventToolWait)
			h.send(Command{Type: CommandCancel})
			h.next(EventTurnDone)
			// The deny alone can end the fake's turn (its last pending call is
			// answered), so TurnDone may come before the interrupt, written
			// asynchronously after the deny, reached the child: let the child
			// read it before Close stops it, or the stdin log below lacks it.
			synctest.Wait()
			require.NoError(t, h.finish())

			row := fx.sink.row(1)
			assert.Equal(t, "rejected", row.status)
			assert.Equal(t, "stopped", row.reason)
			answers := fx.controlAnswers(t)["r1"]
			require.Len(t, answers, 1)
			assert.Equal(t, denyStopped, denyMessage(t, answers[0]))
			stdin, err := os.ReadFile(fx.files.stdin)
			require.NoError(t, err)
			deny, interrupt := strings.Index(string(stdin), denyStopped), strings.Index(string(stdin), `"subtype":"interrupt"`)
			assert.True(t, deny >= 0 && interrupt > deny, "the deny precedes the interrupt")
		})
	})
	t.Run("the next turn asks again", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fx := gateFake(t, gmailSend("r1", "tu1"))
			h := startSession(t, NewClaudeBackend(fx.opts), nil)
			h.next(EventSessionReady)
			h.send(Command{Type: CommandTurn, TurnID: "t1", Text: "send"})
			h.next(EventToolWait)
			h.send(Command{Type: CommandCancel})
			h.next(EventTurnDone)

			fx.setRequests(t, gmailSend("r2", "tu2"))
			h.send(Command{Type: CommandTurn, TurnID: "t2", Text: "send again"})
			wait := h.next(EventToolWait)
			assert.Equal(t, "tu2", wait.ID, "a Stop holds for its own turn only")
			assert.Equal(t, "pending", fx.sink.row(wait.ActionID).status)
			require.True(t, fx.sink.reject(wait.ActionID))
			h.next(EventTurnDone)
			require.NoError(t, h.finish())
		})
	})
	t.Run("approved but unclaimed row is expired", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fx := gateFake(t, gmailSend("r1", "tu1"))
			fx.opts.Gate.PollInterval = time.Hour // the approval is never read before Stop
			h := startSession(t, NewClaudeBackend(fx.opts), nil)
			h.next(EventSessionReady)
			h.send(Command{Type: CommandTurn, TurnID: "t1", Text: "send"})
			h.next(EventToolWait)
			// tool_wait goes out before the gate's first status read: wait for
			// that read (pending) so the gate sleeps on its hour-long poll — an
			// Approve before it would be claimed and run before Stop.
			waitUntil(t, "the gate's first status read", func() bool {
				fx.sink.mu.Lock()
				defer fx.sink.mu.Unlock()
				return fx.sink.statusReads >= 1
			})
			require.True(t, fx.sink.approve(1, ""))
			h.send(Command{Type: CommandCancel})
			h.next(EventTurnDone)
			require.NoError(t, h.finish())

			row := fx.sink.row(1)
			assert.Equal(t, "failed", row.status)
			assert.Equal(t, reasonStopped, row.reason, "the card reads it as Chat stopped — not sent")
			answers := fx.controlAnswers(t)["r1"]
			require.Len(t, answers, 1)
			assert.Equal(t, "deny", behavior(t, answers[0]))
		})
	})
}

// The deny of a waiting call ends the turn by itself, so TurnDone can come
// before Cancel's asynchronously written interrupt. A next turn sent at once
// must not overtake it: the late interrupt would interrupt the new turn.
func TestGate_LateInterruptPrecedesNextTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fx := gateFake(t, gmailSend("r1", "tu1"))
		b := NewClaudeBackend(fx.opts)
		release := make(chan struct{})
		b.(*claudeBackend).writeInterrupt = func(p *claudeProc, line []byte) error {
			<-release // the interrupt lands only when the test says so
			return p.write(line)
		}
		h := startSession(t, b, nil)
		h.next(EventSessionReady)
		h.send(Command{Type: CommandTurn, TurnID: "t1", Text: "send"})
		h.next(EventToolWait)
		h.send(Command{Type: CommandCancel})
		h.next(EventTurnDone) // ended by the deny; the interrupt is held

		fx.setRequests(t, gmailSend("r2", "tu2"))
		h.send(Command{Type: CommandTurn, TurnID: "t2", Text: "send again"})
		synctest.Wait()
		assert.NotContains(t, readStdin(t, fx), "send again", "the next message waits for the pending interrupt")

		close(release)
		wait := h.next(EventToolWait)
		assert.Equal(t, "tu2", wait.ID)
		require.True(t, fx.sink.reject(wait.ActionID))
		done := h.next(EventTurnDone)
		assert.Equal(t, "t2", done.TurnID)
		assert.NotEqual(t, StatusInterrupted, done.Status, "the late interrupt did not interrupt t2")
		require.NoError(t, h.finish())

		stdin := readStdin(t, fx)
		interrupt, next := strings.Index(stdin, `"subtype":"interrupt"`), strings.Index(stdin, "send again")
		assert.True(t, interrupt >= 0 && next > interrupt, "the interrupt reaches the child before t2's message")
		assert.Len(t, fx.controlAnswers(t)["r2"], 1, "t2's call is answered once (rejected), not cut by an interrupt")
	})
}

// t1 ends through the deny while its interrupt is stuck on a child that
// stopped reading. The next turn waits for it at most the grace: the child is
// killed and the turn runs on a new one, with the history.
func TestGate_StuckInterruptDoesNotHangNextTurn(t *testing.T) {
	for name, replay := range map[string]bool{"plain": false, "replay": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fx := gateFake(t, gmailSend("r1", "tu1"))
				fx.opts.Replay = func(string, []Attachment) (string, error) { return "HISTORY ", nil }
				b := NewClaudeBackend(fx.opts)
				b.(*claudeBackend).writeInterrupt = func(p *claudeProc, line []byte) error {
					<-p.exited // stuck until the child is gone
					return p.write(line)
				}
				h := startSession(t, b, nil)
				h.next(EventSessionReady)
				h.send(Command{Type: CommandTurn, TurnID: "t1", Text: "send"})
				h.next(EventToolWait)
				h.send(Command{Type: CommandCancel})
				h.next(EventTurnDone)

				fx.setRequests(t)
				start := time.Now()
				h.send(Command{Type: CommandTurn, TurnID: "t2", Text: "send again", Replay: replay})
				done := h.next(EventTurnDone)
				assert.Equal(t, "t2", done.TurnID)
				assert.Equal(t, StatusComplete, done.Status)
				assert.LessOrEqual(t, time.Since(start), fx.opts.InterruptGrace)
				require.NoError(t, h.finish())

				stdin := readStdin(t, fx)
				assert.Equal(t, 1, strings.Count(stdin, "send again"), "only the new child gets the message")
				assert.Equal(t, 2, strings.Count(stdin, "HISTORY"), "each child got the history with its first message")
				assert.NotContains(t, stdin, `"subtype":"interrupt"`)
			})
		})
	}
}

// Once the interrupt is written, its grace timer leaves a later turn's child
// alone.
func TestGate_WrittenInterruptSparesNextTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fx := gateFake(t, gmailSend("r1", "tu1"))
		fx.opts.Replay = func(string, []Attachment) (string, error) { return "HISTORY ", nil }
		b := NewClaudeBackend(fx.opts).(*claudeBackend)
		h := startSession(t, b, nil)
		h.next(EventSessionReady)
		h.send(Command{Type: CommandTurn, TurnID: "t1", Text: "send"})
		h.next(EventToolWait)
		h.send(Command{Type: CommandCancel})
		h.next(EventTurnDone)

		fx.setRequests(t, gmailSend("r2", "tu2"))
		h.send(Command{Type: CommandTurn, TurnID: "t2", Text: "again"})
		wait := h.next(EventToolWait)
		time.Sleep(2 * fx.opts.InterruptGrace) // t1's timer fires while t2 runs
		require.True(t, fx.sink.reject(wait.ActionID))
		assert.Equal(t, StatusComplete, h.next(EventTurnDone).Status)
		require.NoError(t, h.finish())
		assert.Equal(t, 1, strings.Count(readStdin(t, fx), "HISTORY"), "one child served both turns")
	})
}

// Two Stops behind a stuck write end too, and the wait is over only when the
// killed child is gone, even when the write got through at the last moment:
// the next message must not go to a dying child.
func TestClaudeBackend_StuckInterruptsEndWithTheChild(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		opts, _ := fakeClaude(t, "normal")
		b := NewClaudeBackend(opts).(*claudeBackend)
		killed, exited := make(chan struct{}), make(chan struct{})
		var once sync.Once
		b.proc = &claudeProc{exited: exited, child: &claudeChild{signal: func(syscall.Signal) {
			once.Do(func() {
				close(killed)
				time.AfterFunc(time.Second, func() { close(exited) })
			})
		}}}
		b.writeInterrupt = func(*claudeProc, []byte) error { <-killed; return nil }
		b.inFlight = true
		b.curTurn.Store("t1")
		require.NoError(t, b.Cancel())
		require.NoError(t, b.Cancel())
		b.curTurn.Store("t2")

		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		require.NoError(t, b.awaitInterrupt(ctx))
		select {
		case <-exited:
		default:
			t.Error("the next message would go to a dying child")
		}
	})
}

func readStdin(t *testing.T, fx *gateFixture) string {
	t.Helper()
	data, err := os.ReadFile(fx.files.stdin)
	require.NoError(t, err)
	return string(data)
}

func TestGate_ReadOnlyConnectorCallWritesNoRow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		docsRead := `{"ref":{"object":"project","id":"some-doc"}}`
		fx := gateFake(t, canUseTool("r1", "tu1", "mcp__claude_ai_Claude_Docs__read", "claude.ai Claude Docs", docsRead))
		h := startSession(t, NewClaudeBackend(fx.opts), nil)
		h.next(EventSessionReady)
		h.send(Command{Type: CommandTurn, TurnID: "t1", Text: "read"})
		h.next(EventTurnDone)
		require.NoError(t, h.finish())

		answers := fx.controlAnswers(t)["r1"]
		require.Len(t, answers, 1)
		assert.Equal(t, "allow", behavior(t, answers[0]))
		assert.Equal(t, docsRead, string(answers[0]["updatedInput"]))
		assert.Zero(t, fx.sink.count())
	})
}

func TestGate_OffDeniesEveryRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fx := gateFake(t, canUseTool("r1", "tu1", "Write", "", `{"file_path":"/tmp/x","content":"x"}`))
		fx.opts.Gate = nil
		h := startSession(t, NewClaudeBackend(fx.opts), nil)
		h.next(EventSessionReady)
		h.send(Command{Type: CommandTurn, TurnID: "t1", Text: "write"})
		end := h.next(EventToolEnd)
		h.next(EventTurnDone)
		require.NoError(t, h.finish())

		require.NotNil(t, end.OK)
		assert.False(t, *end.OK)
		answers := fx.controlAnswers(t)["r1"]
		require.Len(t, answers, 1, "answered, never left waiting")
		assert.Equal(t, "Write is not available in this chat", denyMessage(t, answers[0]))
	})
}

func TestGate_ProposeErrorDenies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fx := gateFake(t, gmailSend("r1", "tu1"))
		fx.sink.proposeErr = errors.New("database is locked")
		h := startSession(t, NewClaudeBackend(fx.opts), nil)
		h.next(EventSessionReady)
		h.send(Command{Type: CommandTurn, TurnID: "t1", Text: "send"})
		h.next(EventTurnDone)
		require.NoError(t, h.finish())

		answers := fx.controlAnswers(t)["r1"]
		require.Len(t, answers, 1)
		assert.Equal(t, "deny", behavior(t, answers[0]))
		assert.Contains(t, denyMessage(t, answers[0]), "database is locked")
	})
}

// A row that vanished or belongs to another session process can never be
// approved for this one: the call is denied at once, not after the window.
func TestGate_PermanentStatusErrorDeniesAtOnce(t *testing.T) {
	for name, statusErr := range map[string]error{
		"not found":        fmt.Errorf("#1: %w", tools.ErrNotFound),
		"not this session": fmt.Errorf("#1: %w", tools.ErrNotThisSession),
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fx := gateFake(t, gmailSend("r1", "tu1"))
				fx.sink.statusErr = statusErr
				// The window is already over at the first poll: a gate that
				// polled on would time the call out — a different deny text and
				// a rejected row — so "at once" needs no wall-clock bound.
				fx.opts.Gate.ApprovalTimeout = time.Nanosecond
				h := startSession(t, NewClaudeBackend(fx.opts), nil)
				h.next(EventSessionReady)
				h.send(Command{Type: CommandTurn, TurnID: "t1", Text: "send"})
				h.next(EventTurnDone)
				require.NoError(t, h.finish())

				answers := fx.controlAnswers(t)["r1"]
				require.Len(t, answers, 1)
				assert.Equal(t, "deny", behavior(t, answers[0]))
				assert.Equal(t, denyRowGone, denyMessage(t, answers[0]))
				assert.Equal(t, "pending", fx.sink.row(1).status, "nothing claimed")
			})
		})
	}
}

func TestGate_InvalidOptionsRefuseToStart(t *testing.T) {
	for name, mutate := range map[string]func(*GateOptions){
		"nil Disabled": func(o *GateOptions) { o.Policy.Disabled = nil },
		"nil sink":     func(o *GateOptions) { o.Sink = nil },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fx := gateFake(t)
				mutate(fx.opts.Gate)
				b := NewClaudeBackend(fx.opts)
				t.Cleanup(func() { _ = b.Close() })
				_, err := b.Start(context.Background())
				require.Error(t, err)
				require.NoError(t, b.Close())
				_, statErr := os.Stat(fx.files.argv)
				assert.ErrorIs(t, statErr, os.ErrNotExist, "no child was spawned")
			})
		})
	}
}

func TestGate_DocsWritesAreFreeOnlyOnTheDocTheSessionCreated(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const newDoc = "3f2a9c1e-5b7d-4e8a-9c21-7d4e5f6a8b90"
		birth := `{"container":{"kind":"project","create":{"name":"Plan","doc":{"markdown":"# Plan"}}},"batch":[]}`
		fx := gateFake(t, canUseTool("r1", "tu1", "mcp__claude_ai_Claude_Docs__batch", "claude.ai Claude Docs", birth))
		fx.opts.Env = append(fx.opts.Env, "FAKE_GATE_RESULT=created https://claude.ai/artifact/Plan-"+newDoc)
		h := startSession(t, NewClaudeBackend(fx.opts), nil)
		h.next(EventSessionReady)
		h.send(Command{Type: CommandTurn, TurnID: "t1", Text: "make a doc"})
		end := h.next(EventToolEnd)
		h.next(EventTurnDone)
		require.Len(t, end.Sources, 1)
		assert.Equal(t, SourceKindPublished, end.Sources[0].Kind)
		assert.Equal(t, "Plan", end.Sources[0].Title)

		own := `{"ref":{"object":"node","id":"n1"},"container":{"kind":"project","id":"` + newDoc + `"},"payload":{"ops":[]}}`
		foreign := `{"ref":{"object":"node","id":"n1"},"container":{"kind":"project","id":"another-doc"},"payload":{"ops":[]}}`
		fx.setRequests(t,
			canUseTool("r2", "tu2", "mcp__claude_ai_Claude_Docs__update", "claude.ai Claude Docs", own),
			canUseTool("r3", "tu3", "mcp__claude_ai_Claude_Docs__update", "claude.ai Claude Docs", foreign),
		)
		h.send(Command{Type: CommandTurn, TurnID: "t2", Text: "edit both"})
		wait := h.next(EventToolWait)
		assert.Equal(t, "tu3", wait.ID, "only the foreign doc's edit waits")
		require.True(t, fx.sink.reject(wait.ActionID))
		h.next(EventTurnDone)
		require.NoError(t, h.finish())

		answers := fx.controlAnswers(t)
		assert.Equal(t, "allow", behavior(t, answers["r1"][0]))
		assert.Equal(t, "allow", behavior(t, answers["r2"][0]))
		assert.Equal(t, "deny", behavior(t, answers["r3"][0]))
		assert.Equal(t, 1, fx.sink.count())
	})
}

// pipeProc is a claudeProc whose stdin is a pipe the test reads.
func pipeProc(t *testing.T) (*claudeProc, *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Close(); _ = w.Close() })
	return &claudeProc{stdin: w, writeLock: make(chan struct{}, 1), events: make(chan Event, 16), exited: make(chan struct{}), stop: make(chan struct{})}, r
}

func readLine(t *testing.T, r *os.File) string {
	t.Helper()
	done := make(chan string, 1)
	go func() {
		buf := make([]byte, 64<<10)
		n, _ := r.Read(buf)
		done <- string(buf[:n])
	}()
	s := <-done
	return s
}

func TestGate_RouteControlAnswersEveryRequest(t *testing.T) {
	b := NewClaudeBackend(ClaudeOptions{Binary: "claude"}).(*claudeBackend)

	p, r := pipeProc(t)
	assert.True(t, b.routeControl(p, []byte(`{"type":"control_request","request_id":"h1","request":{"subtype":"hook_callback"}}`)))
	assert.JSONEq(t, `{"type":"control_response","response":{"subtype":"error","request_id":"h1","error":"unsupported control request \"hook_callback\""}}`,
		readLine(t, r), "an unknown control request is answered with an error")

	assert.True(t, b.routeControl(p, []byte(`{"type":"control_request","request_id":"m1","request":{"subtype":"can_use_tool","tool_name":"Write","input":{}}}`)))
	assert.Contains(t, readLine(t, r), `"behavior":"deny"`, "a malformed request is denied")

	assert.True(t, b.routeControl(p, []byte(`{"type":"control_cancel_request","request_id":"x"}`)))
	assert.False(t, b.routeControl(p, []byte(`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"\"control_request\""}}}`)),
		"a text line mentioning a control type goes to the translator")
}

func TestGate_StopDuringAStatusReadNeverClaims(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fx := gateFake(t, gmailSend("r1", "tu1"))
		entered, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		b := NewClaudeBackend(fx.opts)
		t.Cleanup(func() { _ = b.Close() })
		_, err := b.Start(context.Background())
		require.NoError(t, err)
		turnDone := make(chan error, 1)
		go func() { turnDone <- b.Turn(context.Background(), Command{TurnID: "t1", Text: "send"}, func(Event) {}) }()
		fx.sink.waitRows(t, 1)

		// The owner approves; the read that sees it is still in flight when the
		// owner presses Stop.
		fx.sink.mu.Lock()
		fx.sink.beforeStatus = func(int64) {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
		fx.sink.mu.Unlock()
		require.True(t, fx.sink.approve(1, ""))
		<-entered
		cancelled := make(chan struct{})
		go func() { _ = b.Cancel(); close(cancelled) }()
		waitUntil(t, "the stop to reach the gate", func() bool {
			g := b.(*claudeBackend).gate
			g.mu.Lock()
			defer g.mu.Unlock()
			return g.halted
		})
		close(release)
		<-cancelled
		<-turnDone
		require.NoError(t, b.Close())

		row := fx.sink.row(1)
		assert.Equal(t, "failed", row.status, "approved but stopped: expired, never claimed")
		assert.Equal(t, reasonStopped, row.reason, "the card reads it as Chat stopped — not sent")
		answers := fx.controlAnswers(t)["r1"]
		require.Len(t, answers, 1)
		assert.Equal(t, denyStopped, denyMessage(t, answers[0]))
	})
}

func TestGate_WithdrawnBeforeTheRowExistsNeverWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sink := newFakeSink()
		entered, release := make(chan struct{}), make(chan struct{})
		sink.beforePropose = func() { close(entered); <-release }
		g, err := newGate(GateOptions{Sink: sink, Policy: connectorpolicy.Policy{Disabled: map[string]bool{}},
			PollInterval: 10 * time.Millisecond}, func() string { return "t1" }, io.Discard)
		require.NoError(t, err)
		g.catalog.set(testCatalog(t))
		p, r := pipeProc(t)
		req, ok := parseControlRequest([]byte(gmailSend("r1", "tu1")))
		require.True(t, ok)

		g.dispatch(p, req)
		<-entered
		g.withdraw("r1") // the CLI withdrew it while the row was being written
		close(release)
		waitUntil(t, "the row to settle", func() bool { return sink.row(1).status == "rejected" })
		assert.Equal(t, "stopped", sink.row(1).reason)
		require.NoError(t, p.stdin.Close())
		rest, _ := io.ReadAll(r)
		assert.Empty(t, string(rest), "a withdrawn request gets no answer")
	})
}

func TestGate_ApprovedForeignUpdateIsNoStandingGrant(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const foreign = "https://claude.ai/artifact/ForeignQQQQQQQQQQQQQQQ"
		fx := gateFake(t)
		update := `{"action":"publish","url":"` + foreign + `","file_path":"` + filepath.Join(fx.pub.Path(), "p.html") + `"}`
		fx.setRequests(t, canUseTool("r1", "tu1", "Artifact", "", update))
		fx.opts.Env = append(fx.opts.Env, "FAKE_GATE_RESULT=Updated "+foreign)
		h := startSession(t, NewClaudeBackend(fx.opts), nil)
		h.next(EventSessionReady)
		h.send(Command{Type: CommandTurn, TurnID: "t1", Text: "update it"})
		wait := h.next(EventToolWait)
		require.True(t, fx.sink.approve(wait.ActionID, ""))
		end := h.next(EventToolEnd)
		require.NotNil(t, end.OK)
		assert.True(t, *end.OK)
		h.next(EventTurnDone)

		fx.setRequests(t, canUseTool("r2", "tu2", "Artifact", "", update))
		h.send(Command{Type: CommandTurn, TurnID: "t2", Text: "update it again"})
		again := h.next(EventToolWait)
		assert.Equal(t, "tu2", again.ID, "the second update of a page this chat did not publish asks again")
		require.True(t, fx.sink.reject(again.ActionID))
		h.next(EventTurnDone)
		require.NoError(t, h.finish())
	})
}

// claimedByGate reports whether the gate holds toolUseID as claimed: the
// sink row turns executing before the gate records the claim.
func claimedByGate(g *gate, toolUseID string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	_, ok := g.claimed[toolUseID]
	return ok
}

// unitGate is a gate over sink answering on a pipe the test reads.
func unitGate(t *testing.T, sink *fakeSink) (*gate, *claudeProc, *os.File) {
	t.Helper()
	g, err := newGate(GateOptions{Sink: sink, Policy: connectorpolicy.Policy{Disabled: map[string]bool{}},
		PollInterval: 10 * time.Millisecond}, func() string { return "t1" }, io.Discard)
	require.NoError(t, err)
	g.catalog.set(testCatalog(t))
	p, r := pipeProc(t)
	return g, p, r
}

func TestGate_ApprovedFreshDocIsNotTheSessionsOwn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const newDoc = "3f2a9c1e-5b7d-4e8a-9c21-7d4e5f6a8b90"
		// A birth that mentions someone asks; the owner approves it.
		birth := `{"container":{"kind":"project","create":{"name":"Plan","doc":{"blocks":{"m":{"type":"mention","user":"someone@example.com"}},"markdown":"# Plan"}}},"batch":[]}`
		fx := gateFake(t, canUseTool("r1", "tu1", "mcp__claude_ai_Claude_Docs__batch", "claude.ai Claude Docs", birth))
		fx.opts.Env = append(fx.opts.Env, "FAKE_GATE_RESULT=created https://claude.ai/artifact/Plan-"+newDoc)
		h := startSession(t, NewClaudeBackend(fx.opts), nil)
		h.next(EventSessionReady)
		h.send(Command{Type: CommandTurn, TurnID: "t1", Text: "make a doc"})
		wait := h.next(EventToolWait)
		require.True(t, fx.sink.approve(wait.ActionID, ""))
		h.next(EventTurnDone)

		update := `{"ref":{"object":"node","id":"n1"},"container":{"kind":"project","id":"` + newDoc + `"},"payload":{"ops":[]}}`
		fx.setRequests(t, canUseTool("r2", "tu2", "mcp__claude_ai_Claude_Docs__update", "claude.ai Claude Docs", update))
		h.send(Command{Type: CommandTurn, TurnID: "t2", Text: "edit it"})
		again := h.next(EventToolWait)
		assert.Equal(t, "tu2", again.ID, "a doc an approved call made is not free to edit")
		require.True(t, fx.sink.reject(again.ActionID))
		h.next(EventTurnDone)
		require.NoError(t, h.finish())
	})
}

func TestGate_ClaimedCallOfAGoneChildIsOfUnknownOutcome(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sink := newFakeSink()
		g, p, _ := unitGate(t, sink)
		req, ok := parseControlRequest([]byte(gmailSend("r1", "tu1")))
		require.True(t, ok)
		g.dispatch(p, req)
		sink.waitRows(t, 1)
		require.True(t, sink.approve(1, ""))
		waitUntil(t, "the claim", func() bool { return claimedByGate(g, "tu1") })

		g.procGone(p) // the child died before its tool_result
		row := sink.row(1)
		assert.Equal(t, "failed", row.status)
		assert.Equal(t, "session ended while the call ran; outcome unknown", row.callErr)
		assert.Equal(t, 1, row.finishes)
		g.onResult(toolResult{toolUseID: "tu1", text: "late"})
		assert.Equal(t, 1, sink.row(1).finishes, "a late result records nothing twice")
	})
}

func TestGate_StopRightAfterTheClaimSendsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sink := newFakeSink()
		g, p, r := unitGate(t, sink)
		sink.afterClaim = func(int64) { g.withdraw("r1") }
		req, ok := parseControlRequest([]byte(gmailSend("r1", "tu1")))
		require.True(t, ok)
		g.dispatch(p, req)
		sink.waitRows(t, 1)
		require.True(t, sink.approve(1, ""))
		waitUntil(t, "the claimed call to settle", func() bool { return sink.row(1).finishes == 1 })

		row := sink.row(1)
		assert.Equal(t, "failed", row.status)
		assert.Equal(t, reasonStopped, row.callErr, "the card reads it as Chat stopped — not sent")
		require.NoError(t, p.stdin.Close())
		rest, _ := io.ReadAll(r)
		assert.NotContains(t, string(rest), `"allow"`, "no allow after the stop")
	})
}

// A child gone right after the claim is a session end, not a Stop: the card
// says the chat session ended.
func TestGate_ChildGoneRightAfterTheClaimIsASessionEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sink := newFakeSink()
		g, p, _ := unitGate(t, sink)
		sink.afterClaim = func(int64) { close(p.exited) }
		req, ok := parseControlRequest([]byte(gmailSend("r1", "tu1")))
		require.True(t, ok)
		g.dispatch(p, req)
		sink.waitRows(t, 1)
		require.True(t, sink.approve(1, ""))
		waitUntil(t, "the claimed call to settle", func() bool { return sink.row(1).finishes == 1 })

		row := sink.row(1)
		assert.Equal(t, "failed", row.status)
		assert.Equal(t, reasonSessionEnded, row.callErr)
	})
}

// stopTestCall is r1/tu1 as the gate received it, with its pending row.
func stopTestCall(t *testing.T, sink *fakeSink) (permissionRequest, int64) {
	t.Helper()
	req, ok := parseControlRequest([]byte(gmailSend("r1", "tu1")))
	require.True(t, ok)
	id, err := sink.ProposeConnectorCall(context.Background(), connectorCall("t1", req))
	require.NoError(t, err)
	return req, id
}

// cliAnswers closes p's stdin and returns everything the gate wrote to it.
func cliAnswers(t *testing.T, p *claudeProc, r *os.File) string {
	t.Helper()
	require.NoError(t, p.stdin.Close())
	rest, err := io.ReadAll(r)
	require.NoError(t, err)
	return string(rest)
}

// A stop the owner gave while the child lived stays the owner's stop when
// the wait wakes only after Close stopped the child: rejected as stopped,
// and denied.
func TestGate_OwnerStopWinsOverTheExitItCaused(t *testing.T) {
	sink := newFakeSink()
	g, p, r := unitGate(t, sink)
	req, id := stopTestCall(t, sink)
	w := &gateWait{proc: p, stop: make(chan struct{}), done: make(chan struct{})}
	w.signal(stopByOwner) // halt saw the child alive
	close(p.stop)         // then Close stopped it, before the wait woke
	close(p.exited)

	require.True(t, g.settledByStopOrExit(p, req, w, id))
	row := sink.row(id)
	assert.Equal(t, "rejected", row.status)
	assert.Equal(t, reasonStopped, row.reason)
	assert.Contains(t, cliAnswers(t, p, r), denyStopped, "the owner's stop is answered")
}

// A child that had already exited when the stop came ended the call with its
// session: expired as such, and no answer is written to the dead child.
func TestGate_StopAfterTheChildExitedIsASessionEnd(t *testing.T) {
	sink := newFakeSink()
	g, p, r := unitGate(t, sink)
	req, id := stopTestCall(t, sink)
	w := &gateWait{proc: p, stop: make(chan struct{}), done: make(chan struct{})}
	g.mu.Lock()
	g.waits["r1"] = w
	g.mu.Unlock()
	close(w.done) // nothing to wait for: the test settles the call itself
	close(p.exited)
	g.halt(true)

	require.True(t, g.settledByStopOrExit(p, req, w, id))
	row := sink.row(id)
	assert.Equal(t, "failed", row.status)
	assert.Equal(t, reasonSessionEnded, row.reason)
	assert.Empty(t, cliAnswers(t, p, r), "no answer is due to a dead child")
}

// halt snapshots each child's exit when the stop comes.
func TestGate_HaltSnapshotsTheChildsExit(t *testing.T) {
	sink := newFakeSink()
	g, alive, _ := unitGate(t, sink)
	dead, _ := pipeProc(t)
	close(dead.exited)
	waits := map[string]*gateWait{}
	for id, p := range map[string]*claudeProc{"alive": alive, "dead": dead} {
		w := &gateWait{proc: p, stop: make(chan struct{}), done: make(chan struct{})}
		close(w.done)
		waits[id] = w
		g.waits[id] = w
	}
	g.halt(false)
	assert.Equal(t, stopByOwner, waits["alive"].why)
	assert.Equal(t, stopSessionEnded, waits["dead"].why)
}

// The claim twin: a stop that lands right after the claim settles the call
// by the child's state at the stop, not at the wake.
func TestGate_StopRightAfterTheClaimKeepsTheSnapshot(t *testing.T) {
	for name, tc := range map[string]struct {
		exitedBeforeStop bool
		reason           string
		denied           bool
	}{
		"owner stop, child alive": {false, reasonStopped, true},
		"child already exited":    {true, reasonSessionEnded, false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				sink := newFakeSink()
				g, p, r := unitGate(t, sink)
				halted := make(chan struct{})
				sink.afterClaim = func(int64) {
					g.mu.Lock()
					w := g.waits["r1"]
					g.mu.Unlock()
					if tc.exitedBeforeStop {
						close(p.exited)
					}
					go func() { g.halt(false); close(halted) }()
					<-w.stop
					if !tc.exitedBeforeStop {
						close(p.stop) // Close stops the child after the stop
						close(p.exited)
					}
				}
				req, ok := parseControlRequest([]byte(gmailSend("r1", "tu1")))
				require.True(t, ok)
				g.dispatch(p, req)
				sink.waitRows(t, 1)
				require.True(t, sink.approve(1, ""))
				<-halted
				waitUntil(t, "the request to settle", func() bool {
					g.mu.Lock()
					defer g.mu.Unlock()
					return len(g.waits) == 0
				})

				row := sink.row(1)
				assert.Equal(t, "failed", row.status)
				assert.Equal(t, tc.reason, row.callErr)
				out := cliAnswers(t, p, r)
				assert.NotContains(t, out, `"allow"`)
				if tc.denied {
					assert.Contains(t, out, denyStopped)
				} else {
					assert.Empty(t, out)
				}
			})
		})
	}
}

// A claimed call whose tool_result is an error lands failed with its text,
// never applied.
func TestGate_ErrorResultLandsFailed(t *testing.T) {
	for name, tc := range map[string]struct{ text, want string }{
		"with text":  {"quota exceeded", "quota exceeded"},
		"blank text": {"  \n", "the connector call failed"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				sink := newFakeSink()
				g, p, _ := unitGate(t, sink)
				req, ok := parseControlRequest([]byte(gmailSend("r1", "tu1")))
				require.True(t, ok)
				g.dispatch(p, req)
				sink.waitRows(t, 1)
				require.True(t, sink.approve(1, ""))
				waitUntil(t, "the claim", func() bool { return claimedByGate(g, "tu1") })

				g.onResult(toolResult{toolUseID: "tu1", text: tc.text, isError: true})
				row := sink.row(1)
				assert.Equal(t, "failed", row.status)
				assert.Equal(t, tc.want, row.callErr)
			})
		})
	}
}

// A request the policy would allow that reaches the gate after Stop, before
// the CLI's interrupt, is denied.
func TestGate_AllowAfterStopIsDenied(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sink := newFakeSink()
		g, p, r := unitGate(t, sink)
		g.halt(false)
		req, ok := parseControlRequest([]byte(canUseTool("r1", "tu1", "mcp__claude_ai_Claude_Docs__read",
			"claude.ai Claude Docs", `{"ref":{"object":"project","id":"some-doc"}}`)))
		require.True(t, ok)
		g.dispatch(p, req)
		waitUntil(t, "the answer", func() bool {
			g.mu.Lock()
			defer g.mu.Unlock()
			return len(g.waits) == 0
		})
		require.NoError(t, p.stdin.Close())
		out, _ := io.ReadAll(r)
		assert.Contains(t, string(out), denyStopped)
		assert.NotContains(t, string(out), `"allow"`)
	})
}

func TestGate_DuplicateRequestIDIsDenied(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sink := newFakeSink()
		g, p, r := unitGate(t, sink)
		req, ok := parseControlRequest([]byte(gmailSend("r1", "tu1")))
		require.True(t, ok)
		g.dispatch(p, req)
		sink.waitRows(t, 1)
		g.dispatch(p, req)
		line := readLine(t, r)
		assert.Contains(t, line, `"behavior":"deny"`)
		assert.Contains(t, line, "already being answered")
		assert.Equal(t, 1, sink.count(), "the duplicate proposes nothing")
		g.halt(true)
	})
}

func TestGate_ChildDyingAfterTheClaimLeavesNoRowExecuting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fx := gateFake(t, gmailSend("r1", "tu1"))
		fx.opts.Env = append(fx.opts.Env, "FAKE_GATE_DIE_ON_ALLOW=1")
		h := startSession(t, NewClaudeBackend(fx.opts), nil)
		h.next(EventSessionReady)
		h.send(Command{Type: CommandTurn, TurnID: "t1", Text: "send"})
		wait := h.next(EventToolWait)
		require.True(t, fx.sink.approve(wait.ActionID, ""))
		h.next(EventError) // the child died mid-turn

		// The warm session lives on; the call is settled without waiting for Close.
		row := fx.sink.row(wait.ActionID)
		assert.Equal(t, "failed", row.status)
		assert.Equal(t, "session ended while the call ran; outcome unknown", row.callErr)
		require.NoError(t, h.finish())
	})
}

// The card (WatchtowerCore ConnectorCallProposal) matches these texts
// exactly; the registry's ExpireSessionCalls writes the last two too.
func TestGate_RowReasonTextsMatchTheCard(t *testing.T) {
	assert.Equal(t, "not approved within 15 minutes", reasonNotApproved(GateApprovalTimeout))
	assert.Equal(t, "stopped", reasonStopped)
	assert.Equal(t, "session ended before approval", reasonSessionEnded)
	assert.Equal(t, "session ended while the call ran; outcome unknown", reasonOutcomeUnknown)
}

// The Desktop refreshes its action feed once, when the wait starts: the row
// must be committed before tool_wait goes out, and carry the protocol turn
// id the Desktop sent.
func TestGate_RowIsCommittedBeforeToolWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fx := gateFake(t, gmailSend("r1", "tu1"))
		fx.sink.beforePropose = func() { time.Sleep(100 * time.Millisecond) } // a slow write
		h := startSession(t, NewClaudeBackend(fx.opts), nil)
		h.next(EventSessionReady)
		h.send(Command{Type: CommandTurn, TurnID: "turn-from-desktop", Text: "send"})
		wait := h.next(EventToolWait)
		row := fx.sink.row(wait.ActionID)
		assert.Equal(t, "pending", row.status, "the row exists when tool_wait arrives")
		assert.Equal(t, "turn-from-desktop", row.call.TurnID)
		require.True(t, fx.sink.reject(wait.ActionID))
		h.next(EventTurnDone)
		require.NoError(t, h.finish())
	})
}

// A wait that looks between halt setting halted and its own stop signal gets
// the reason halt gives it, never a default: a child that had already exited
// at the stop is a session end, expired unanswered.
func TestGate_HaltReasonIsSetWithTheHaltedState(t *testing.T) {
	sink := newFakeSink()
	g, p, r := unitGate(t, sink)
	req, id := stopTestCall(t, sink)
	w := &gateWait{proc: p, stop: make(chan struct{}), done: make(chan struct{})}
	g.mu.Lock()
	g.waits["r1"] = w
	g.mu.Unlock()
	close(w.done) // nothing to wait for: the test settles the call itself
	close(p.exited)
	settled := false
	g.haltedHook = func() { settled = g.settledByStopOrExit(p, req, w, id) }
	g.halt(true)

	require.True(t, settled)
	row := sink.row(id)
	assert.Equal(t, "failed", row.status)
	assert.Equal(t, reasonSessionEnded, row.reason)
	assert.Empty(t, cliAnswers(t, p, r), "no answer is due to a dead child")
}

// An approved call whose tool_result line is over the reader's cap is
// skipped, not a failed turn: the turn's result closes its step as failed
// with a reason (CHAT-02) and records the row as of unknown outcome, the
// child staying up — never a row left executing until the session ends.
func TestGate_SkippedResultLineSettlesTheCall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		old := maxWarmLine
		maxWarmLine = 16 << 10
		t.Cleanup(func() { maxWarmLine = old })
		fx := gateFake(t, gmailSend("r1", "tu1"))
		// The result rides in one environment string, which Linux caps at
		// 128 KiB (MAX_ARG_STRLEN): a bigger one fails the child's exec, so
		// the session would end before it is ready. Twice the cap is enough.
		fx.opts.Env = append(fx.opts.Env, "FAKE_GATE_RESULT="+strings.Repeat("x", 2*maxWarmLine))
		h := startSession(t, NewClaudeBackend(fx.opts), nil)
		h.next(EventSessionReady)
		h.send(Command{Type: CommandTurn, TurnID: "t1", Text: "send it"})
		h.until(EventToolWait)
		require.True(t, fx.sink.approve(1, ""))
		end := h.next(EventToolEnd)
		assert.Equal(t, "tu1", end.ID)
		require.NotNil(t, end.OK)
		assert.False(t, *end.OK)
		assert.Equal(t, lostResultSummary, end.Summary)
		h.next(EventUsage)
		assert.Equal(t, StatusComplete, h.next(EventTurnDone).Status)
		row := fx.sink.row(1)
		assert.Equal(t, "failed", row.status)
		assert.Equal(t, reasonOutcomeUnknown, row.callErr)
		assert.Equal(t, 1, row.finishes)
		assert.True(t, fx.files.cli.last().alive(), "the child stays up")
		require.NoError(t, h.finish())
	})
}
