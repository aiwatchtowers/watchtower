package agentloop

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/ai"
	"watchtower/internal/providers"
	"watchtower/internal/tools"
)

// scriptedServer replies with responses[i] for the i-th request (clamping to
// the last), and counts how many requests it saw.
func scriptedServer(t *testing.T, responses ...oaResponse) (*httptest.Server, *int) {
	t.Helper()
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		i := calls
		calls++
		if i >= len(responses) {
			i = len(responses) - 1
		}
		_ = json.NewEncoder(w).Encode(responses[i])
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func toolCallResp(name, args string) oaResponse {
	return oaResponse{Choices: []oaChoice{{Message: oaMessage{
		Role:      "assistant",
		ToolCalls: []oaToolCall{{ID: "c1", Type: "function", Function: oaFunction{Name: name, Arguments: args}}},
	}}}}
}

func finalResp(text string) oaResponse {
	return oaResponse{Choices: []oaChoice{{Message: oaMessage{Role: "assistant", Content: text}}}}
}

// fakeReg is an in-memory registry for loop-logic tests (no DB).
type fakeReg struct {
	tools    map[string]*tools.Tool
	proposed []string
	reads    []string
	readData any

	readBindings []tools.Binding
}

func (f *fakeReg) ListFor(tools.Binding) ([]*tools.Tool, error) {
	out := make([]*tools.Tool, 0, len(f.tools))
	for _, t := range f.tools {
		out = append(out, t)
	}
	return out, nil
}
func (f *fakeReg) Get(name string) (*tools.Tool, bool) { t, ok := f.tools[name]; return t, ok }
func (f *fakeReg) Propose(_ context.Context, name string, _ json.RawMessage, _ tools.Binding) (tools.Receipt, error) {
	f.proposed = append(f.proposed, name)
	return tools.Receipt{ActionID: 7, Status: "pending", Tool: name, Message: "awaits approval"}, nil
}
func (f *fakeReg) CallRead(_ context.Context, name string, _ json.RawMessage, b tools.Binding) (any, error) {
	f.reads = append(f.reads, name)
	f.readBindings = append(f.readBindings, b)
	return f.readData, nil
}

func clientWith(reg registry, url string) *Client {
	return &Client{model: "m", baseURL: url, httpc: http.DefaultClient, reg: reg, binding: tools.Binding{Surface: "main"}, maxIter: 6}
}

// A read tool call is dispatched, its result fed back, and the next (no-tool)
// turn's content is the answer.
func TestLoop_ToolCallThenFinalAnswer(t *testing.T) {
	reg := &fakeReg{tools: map[string]*tools.Tool{"list_targets": tools.NewListTargets()}, readData: []any{}}
	srv, calls := scriptedServer(t, toolCallResp("list_targets", `{}`), finalResp("here is what is going on"))

	text, _, err := clientWith(reg, srv.URL).run(context.Background(), "sys", "what is going on", nil)
	require.NoError(t, err)
	assert.Equal(t, "here is what is going on", text)
	assert.Equal(t, []string{"list_targets"}, reg.reads)
	assert.Equal(t, 2, *calls, "one tool round then the answer")
}

// A tool round emits an ai.StreamChunk{ToolBoundary: true} before the tools run,
// then the final answer as a Text chunk — matching claude/codex, so a consumer
// discards any pre-tool text and starts the visible answer fresh after the last
// boundary.
func TestLoop_EmitsToolBoundaryBeforeFinalAnswer(t *testing.T) {
	reg := &fakeReg{tools: map[string]*tools.Tool{"list_targets": tools.NewListTargets()}, readData: []any{}}
	srv, _ := scriptedServer(t, toolCallResp("list_targets", `{}`), finalResp("here it is"))

	var chunks []ai.StreamChunk
	_, _, err := clientWith(reg, srv.URL).run(context.Background(), "", "go", func(ch ai.StreamChunk) { chunks = append(chunks, ch) })
	require.NoError(t, err)
	require.Len(t, chunks, 2, "one boundary for the tool round, then the answer")
	assert.True(t, chunks[0].ToolBoundary, "the tool round emits a boundary first")
	assert.Empty(t, chunks[0].Text, "a boundary chunk carries no text")
	assert.Equal(t, "here it is", chunks[1].Text, "the final answer follows as a text chunk")
	assert.False(t, chunks[1].ToolBoundary)
}

// A write tool call goes through Propose, never Execute; the loop then finishes.
func TestLoop_WriteToolGoesThroughPropose(t *testing.T) {
	reg := &fakeReg{tools: map[string]*tools.Tool{"create_target": tools.NewCreateTarget()}}
	srv, _ := scriptedServer(t, toolCallResp("create_target", `{"text":"do it","reason":"because"}`), finalResp("proposed"))

	text, _, err := clientWith(reg, srv.URL).run(context.Background(), "", "remember to do it", nil)
	require.NoError(t, err)
	assert.Equal(t, "proposed", text)
	assert.Equal(t, []string{"create_target"}, reg.proposed)
}

// An unknown-tool call comes back as an error tool-result and the turn still
// completes — one bad call must not kill the loop.
func TestLoop_ToolErrorFedBackNotFatal(t *testing.T) {
	reg := &fakeReg{tools: map[string]*tools.Tool{}}
	srv, calls := scriptedServer(t, toolCallResp("nope", `{}`), finalResp("recovered"))

	text, _, err := clientWith(reg, srv.URL).run(context.Background(), "", "go", nil)
	require.NoError(t, err)
	assert.Equal(t, "recovered", text)
	assert.Equal(t, 2, *calls)
}

// A model that always calls a tool terminates at the iteration cap instead of
// looping forever; the loop never hangs.
func TestLoop_MaxIterationsCap(t *testing.T) {
	reg := &fakeReg{tools: map[string]*tools.Tool{"list_targets": tools.NewListTargets()}, readData: []any{}}
	srv, calls := scriptedServer(t, toolCallResp("list_targets", `{}`)) // always a tool call
	c := clientWith(reg, srv.URL)
	c.maxIter = 3

	_, _, err := c.run(context.Background(), "", "loop", nil)
	require.Error(t, err, "past the cap the run fails, never hangs")
	assert.Equal(t, 3, *calls, "the loop stops exactly at the cap")
}

// A tool named but not visible on the binding's surface is refused at dispatch
// (never proposed), matching the MCP adapter's mount boundary — brief_context is
// reaction-only, so a target-surface call must not reach Propose. (create_target
// served here until owner ask #2094 put main's set on the target surface.)
func TestLoop_OutOfSurfaceToolRejected(t *testing.T) {
	reg := &fakeReg{tools: map[string]*tools.Tool{"brief_context": tools.NewBriefContext()}}
	srv, _ := scriptedServer(t, toolCallResp("brief_context", `{"summary":"x","reason":"y"}`), finalResp("done"))
	c := clientWith(reg, srv.URL)
	c.binding = tools.Binding{Surface: "target"} // brief_context is {reaction}

	text, _, err := c.run(context.Background(), "", "summarise this", nil)
	require.NoError(t, err)
	assert.Equal(t, "done", text)
	assert.Empty(t, reg.proposed, "a tool off the surface must not be proposed from the target surface")
}

// At the iteration cap the run fails with a budget failure, the category of
// claude's error_max_turns (L13), never a success text: a cap of N lets N
// model calls run and makes no N+1th.
func TestAgentloop_CapIsBudgetFailure(t *testing.T) {
	reg := &fakeReg{tools: map[string]*tools.Tool{"list_targets": tools.NewListTargets()}, readData: []any{}}
	// Every turn emits content AND a tool call, so it loops to the cap.
	withContent := oaResponse{Choices: []oaChoice{{Message: oaMessage{
		Role: "assistant", Content: "partial progress",
		ToolCalls: []oaToolCall{{ID: "c1", Type: "function", Function: oaFunction{Name: "list_targets", Arguments: `{}`}}},
	}}}}
	srv, calls := scriptedServer(t, usageResp(withContent, 100, 10))
	c := clientWith(reg, srv.URL)
	c.maxIter = 2

	text, usage, err := c.run(context.Background(), "", "loop", nil)
	require.Error(t, err)
	var f *providers.Failure
	require.True(t, errors.As(err, &f), "a typed failure: %v", err)
	assert.Equal(t, providers.Budget, f.Category)
	assert.Contains(t, err.Error(), "stopped after 2 model turns")
	assert.Empty(t, text, "no success text at the cap")
	require.NotNil(t, usage, "the usage of the calls made is kept")
	assert.Equal(t, 200, usage.InputTokens())
	assert.Equal(t, 2, *calls, "the cap's model calls ran, no more")
}

// A non-200 from the model endpoint fails the run (a transport error, unlike a
// tool error which is fed back).
func TestLoop_ModelEndpointErrorFailsRun(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)

	_, _, err := clientWith(&fakeReg{tools: map[string]*tools.Tool{}}, srv.URL).run(context.Background(), "", "hi", nil)
	require.Error(t, err)
	assert.True(t, strings.Contains(err.Error(), "500") || strings.Contains(err.Error(), "boom"))
}

// With EmitToolEvents on (the chat session turns it on), each tool call is
// reported as a start and an end chunk around its dispatch; the boundary and
// the text stay exactly as before.
func TestLoop_EmitsToolEventsWhenEnabled(t *testing.T) {
	reg := &fakeReg{tools: map[string]*tools.Tool{"list_targets": tools.NewListTargets()}, readData: []any{}}
	srv, _ := scriptedServer(t, toolCallResp("list_targets", `{}`), finalResp("here it is"))
	c := clientWith(reg, srv.URL)
	c.EmitToolEvents()

	var chunks []ai.StreamChunk
	_, _, err := c.run(context.Background(), "", "go", func(ch ai.StreamChunk) { chunks = append(chunks, ch) })
	require.NoError(t, err)
	require.Len(t, chunks, 4)
	assert.True(t, chunks[0].ToolBoundary)
	require.NotNil(t, chunks[1].Tool)
	assert.Equal(t, "c1", chunks[1].Tool.ID)
	assert.Equal(t, "list_targets", chunks[1].Tool.Name)
	assert.False(t, chunks[1].Tool.Done)
	require.NotNil(t, chunks[2].Tool)
	assert.True(t, chunks[2].Tool.Done)
	assert.True(t, chunks[2].Tool.OK)
	assert.Equal(t, "[]", chunks[2].Tool.Result)
	assert.Equal(t, "here it is", chunks[3].Text)
}

// A read tool call reaches the registry with the loop's binding, so a
// binding-scoped read (list_targets in a project session) sees its scope.
func TestLoop_ReadCallCarriesTheBinding(t *testing.T) {
	reg := &fakeReg{tools: map[string]*tools.Tool{"list_targets": tools.NewListTargets()}, readData: []any{}}
	srv, _ := scriptedServer(t, toolCallResp("list_targets", `{}`), finalResp("done"))
	c := clientWith(reg, srv.URL)
	c.binding = tools.Binding{Surface: "main", ConversationID: 12}

	_, _, err := c.run(context.Background(), "sys", "list", nil)
	require.NoError(t, err)
	require.Len(t, reg.readBindings, 1)
	assert.Equal(t, int64(12), reg.readBindings[0].ConversationID)
}

// usageResp attaches token usage to a scripted response.
func usageResp(r oaResponse, in, out int) oaResponse {
	r.Usage = &oaUsage{PromptTokens: in, CompletionTokens: out, TotalTokens: in + out}
	return r
}

// requestRecorder replies like scriptedServer and keeps every decoded request.
func requestRecorder(t *testing.T, responses ...oaResponse) (*httptest.Server, *[]oaRequest) {
	t.Helper()
	var reqs []oaRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req oaRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		i := min(len(reqs), len(responses)-1)
		reqs = append(reqs, req)
		_ = json.NewEncoder(w).Encode(responses[i])
	}))
	t.Cleanup(srv.Close)
	return srv, &reqs
}

// Options.Tools narrows what the model is offered to the allowlist ∩ the
// surface's tools; nil keeps every surface tool.
func TestAgentLoop_AdvertisesOnlyAllowedTools(t *testing.T) {
	reg := &fakeReg{tools: map[string]*tools.Tool{
		"list_targets":  tools.NewListTargets(),
		"get_target":    {Name: "get_target", Access: tools.AccessRead},
		"create_target": tools.NewCreateTarget(),
	}}
	srv, reqs := requestRecorder(t, finalResp("done"))
	c := NewClientWithOptions("m", srv.URL, nil, tools.Binding{Surface: "main"},
		Options{Tools: []string{"list_targets", "create_target", "not_registered"}})
	c.reg = reg

	_, _, err := c.run(context.Background(), "", "go", nil)
	require.NoError(t, err)
	require.Len(t, *reqs, 1)
	var names []string
	for _, tl := range (*reqs)[0].Tools {
		names = append(names, tl.Function.Name)
	}
	assert.ElementsMatch(t, []string{"list_targets", "create_target"}, names)

	all := clientWith(reg, srv.URL).buildTools()
	assert.Len(t, all, 3, "nil Options.Tools offers every surface tool")
}

// A call naming a tool outside Options.Tools is refused before the registry
// is consulted, and the Gate's error refuses an offered call; neither reaches
// the registry, and both come back to the model as error results.
func TestAgentLoop_GateRefusesUnofferedAndOutOfScope(t *testing.T) {
	reg := &fakeReg{tools: map[string]*tools.Tool{
		"list_jira_issues": {Name: "list_jira_issues", Access: tools.AccessRead},
		"create_target":    tools.NewCreateTarget(),
	}}
	srv, reqs := requestRecorder(t,
		toolCallResp("create_target", `{"text":"x","reason":"y"}`),
		toolCallResp("list_jira_issues", `{"project":"OPS"}`),
		finalResp("done"))
	var gated []string
	c := NewClientWithOptions("m", srv.URL, nil, tools.Binding{Surface: "main"}, Options{
		Tools: []string{"list_jira_issues"},
		Gate: func(_ context.Context, tl *tools.Tool, args json.RawMessage) (json.RawMessage, error) {
			gated = append(gated, tl.Name)
			if strings.Contains(string(args), "OPS") {
				return nil, errors.New("permission denied: needs jira:read@OPS")
			}
			return args, nil
		},
	})
	c.reg = reg

	text, _, err := c.run(context.Background(), "", "go", nil)
	require.NoError(t, err)
	assert.Equal(t, "done", text)
	assert.Empty(t, reg.proposed, "an unoffered write never reaches Propose")
	assert.Empty(t, reg.reads, "an out-of-scope read never reaches CallRead")
	assert.Equal(t, []string{"list_jira_issues"}, gated, "the gate runs only for offered tools")

	require.Len(t, *reqs, 3)
	toolResult := func(req oaRequest) string {
		last := req.Messages[len(req.Messages)-1]
		require.Equal(t, "tool", last.Role)
		return last.Content
	}
	assert.Contains(t, toolResult((*reqs)[1]), `"error":"tool create_target is not offered`)
	assert.Contains(t, toolResult((*reqs)[2]), `"error":"permission denied: needs jira:read@OPS"`)
}

// A Gate may rewrite the arguments it admits (a clamped limit): the registry
// receives the gate's args.
func TestAgentLoop_GateArgsAreDispatched(t *testing.T) {
	reg := &argReg{fakeReg: fakeReg{tools: map[string]*tools.Tool{"list_targets": tools.NewListTargets()}, readData: []any{}}}
	srv, _ := scriptedServer(t, toolCallResp("list_targets", `{"limit":500}`), finalResp("done"))
	c := NewClientWithOptions("m", srv.URL, nil, tools.Binding{Surface: "main"}, Options{
		Gate: func(context.Context, *tools.Tool, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(`{"limit":50}`), nil
		},
	})
	c.reg = reg

	_, _, err := c.run(context.Background(), "", "go", nil)
	require.NoError(t, err)
	assert.Equal(t, []string{`{"limit":50}`}, reg.args)
}

type argReg struct {
	fakeReg
	args []string
}

func (a *argReg) CallRead(ctx context.Context, name string, args json.RawMessage, b tools.Binding) (any, error) {
	a.args = append(a.args, string(args))
	return a.fakeReg.CallRead(ctx, name, args, b)
}

// Options.MaxIterations replaces the default cap: 12 → the 13th model call
// never happens.
func TestAgentLoop_MaxIterationsOption(t *testing.T) {
	reg := &fakeReg{tools: map[string]*tools.Tool{"list_targets": tools.NewListTargets()}, readData: []any{}}
	srv, calls := scriptedServer(t, toolCallResp("list_targets", `{}`)) // always a tool call
	c := NewClientWithOptions("m", srv.URL, nil, tools.Binding{Surface: "main"}, Options{MaxIterations: 12})
	c.reg = reg

	_, _, err := c.run(context.Background(), "", "loop", nil)
	require.ErrorContains(t, err, "stopped after 12 model turns")
	assert.Equal(t, 12, *calls)

	assert.Equal(t, defaultMaxIterations, NewClientWithOptions("m", "", nil, tools.Binding{}, Options{}).maxIter,
		"0 keeps the default cap")
}

// BeforeModelCall runs before every model call and its error stops the loop
// (returned as is); AfterModelCall receives each response's usage.
func TestAgentLoop_ModelCallHooks(t *testing.T) {
	reg := &fakeReg{tools: map[string]*tools.Tool{"list_targets": tools.NewListTargets()}, readData: []any{}}
	srv, calls := scriptedServer(t,
		usageResp(toolCallResp("list_targets", `{}`), 100, 10),
		usageResp(toolCallResp("list_targets", `{}`), 200, 20),
		finalResp("never reached"))
	budgetErr := errors.New("budget exhausted")
	before := 0
	var after [][2]int
	c := NewClientWithOptions("m", srv.URL, nil, tools.Binding{Surface: "main"}, Options{
		BeforeModelCall: func() error {
			before++
			if before == 3 {
				return budgetErr
			}
			return nil
		},
		AfterModelCall: func(in, out int) { after = append(after, [2]int{in, out}) },
	})
	c.reg = reg

	_, _, err := c.run(context.Background(), "", "go", nil)
	require.ErrorIs(t, err, budgetErr)
	assert.Equal(t, 3, before)
	assert.Equal(t, 2, *calls, "the refused third call never reaches the model")
	assert.Equal(t, [][2]int{{100, 10}, {200, 20}}, after)
}

// Options.ResultCheck sees every tool result before the model does; its
// error replaces the result (an automation's 256 KiB ResultTooLarge).
func TestAgentLoop_ResultCheckRefusesResult(t *testing.T) {
	reg := &fakeReg{tools: map[string]*tools.Tool{"list_targets": tools.NewListTargets()},
		readData: map[string]string{"text": strings.Repeat("x", 64)}}
	srv, reqs := requestRecorder(t, toolCallResp("list_targets", `{}`), finalResp("done"))
	var checked []string
	c := NewClientWithOptions("m", srv.URL, nil, tools.Binding{Surface: "main"}, Options{
		ResultCheck: func(result []byte) error {
			checked = append(checked, string(result))
			if len(result) > 32 {
				return errors.New("ResultTooLarge: the result is too large")
			}
			return nil
		},
	})
	c.reg = reg

	text, _, err := c.run(context.Background(), "", "go", nil)
	require.NoError(t, err)
	assert.Equal(t, "done", text)
	require.Len(t, checked, 1)
	assert.Contains(t, checked[0], strings.Repeat("x", 64), "the check sees the encoded result")
	require.Len(t, *reqs, 2)
	last := (*reqs)[1].Messages[len((*reqs)[1].Messages)-1]
	assert.Equal(t, `{"error":"ResultTooLarge: the result is too large"}`, last.Content)
}

// cancelOnRead cancels the run on its first read.
type cancelOnRead struct {
	*fakeReg
	cancel context.CancelFunc
}

func (r *cancelOnRead) CallRead(ctx context.Context, name string, args json.RawMessage, b tools.Binding) (any, error) {
	r.cancel()
	return r.fakeReg.CallRead(ctx, name, args, b)
}

// A stop lands between tool calls: the loop dispatches nothing more (a
// registry tool need not honour a stopped context, and a write must never
// run after Stop) and ends with the context's error.
func TestAgentloop_StopBetweenToolCallsDispatchesNoMore(t *testing.T) {
	two := toolCallResp("list_targets", `{}`)
	two.Choices[0].Message.ToolCalls = append(two.Choices[0].Message.ToolCalls,
		oaToolCall{ID: "c2", Type: "function", Function: oaFunction{Name: "list_targets", Arguments: `{}`}})
	model, requests := recordingServer(t, two, finalResp("done"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reg := &cancelOnRead{fakeReg: listTargetsReg(), cancel: cancel}
	_, _, err := clientWith(reg, model.URL).QuerySync(ctx, "", "go", "")
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, []string{"list_targets"}, reg.reads, "the second call is never dispatched")
	assert.Len(t, requests(), 1, "no model call after the stop")
}

// A stop that releases the blocked send of a tool's start event dispatches
// nothing: the consumer stopped reading, the channel is full, and the stop
// comes while the start waits to be sent.
func TestAgentloop_StopReleasingAToolStartDispatchesNothing(t *testing.T) {
	model, _ := recordingServer(t, toolCallResp("list_targets", `{}`), finalResp("done"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reg := listTargetsReg()
	c := clientWith(reg, model.URL)
	c.EmitToolEvents()
	_, _, err := c.run(ctx, "", "go", func(ch ai.StreamChunk) {
		if ch.Tool != nil && !ch.Tool.Done {
			cancel() // the send this chunk waited on was released by the stop
		}
	})
	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, reg.reads, "nothing is dispatched after the stop")
}
