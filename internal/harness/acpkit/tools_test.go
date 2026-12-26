package acpkit

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// startWithOurs is start for an agent that may use only the tools that begin with
// "ours_".
func startWithOurs(t *testing.T, w *watch, scenario string) *Conn {
	t.Helper()
	spec := w.spec(scenario)
	spec.Tools = func(name string) bool { return strings.HasPrefix(name, "ours_") }
	c, err := Start(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// wantOneLine is the log of one killed agent, with nothing of the call but
// the tool's name.
func wantOneLine(t *testing.T, got, tool string) {
	t.Helper()
	if strings.Count(got, "\n") != 1 || !strings.Contains(got, tool) || strings.Contains(got, "private") {
		t.Errorf("logged %q, want one line about %s", got, tool)
	}
}

const oursStarts = `{"sessionUpdate":"tool_call","toolCallId":"1","name":"ours_today","status":"pending"}`

// Every sign of a tool that is not allowed kills the agent, here one that is
// deaf to anything softer. An agent that is not killed ends its turn, so that
// the test fails and does not hang.
func TestACPKitToolRefused(t *testing.T) {
	for name, steps := range map[string][]string{
		"a call":                        {`{"sessionUpdate":"tool_call","toolCallId":"1","name":"read","status":"pending"}`},
		"an update alone":               {`{"sessionUpdate":"tool_call_update","toolCallId":"1","name":"read","status":"in_progress"}`},
		"a call without a name":         {`{"sessionUpdate":"tool_call","toolCallId":"1","title":"ours_today"}`},
		"a name that is no text":        {`{"sessionUpdate":"tool_call","toolCallId":"1","name":["ours_today"]}`},
		"an update of an unknown call":  {`{"sessionUpdate":"tool_call_update","toolCallId":"1","status":"completed"}`},
		"another after one of ours":     {oursStarts, `{"sessionUpdate":"tool_call","toolCallId":"2","name":"read"}`},
		"the id of an allowed call":     {oursStarts, `{"sessionUpdate":"tool_call","toolCallId":"1"}`},
		"an allowed call turns to read": {oursStarts, `{"sessionUpdate":"tool_call_update","toolCallId":"1","name":"read"}`},
		"an allowed call, odd name":     {oursStarts, `{"sessionUpdate":"tool_call_update","toolCallId":"1","name":["read"]}`},
		"an allowed id elsewhere":       {oursStarts, `raw {"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"x","update":{"sessionUpdate":"tool_call_update","toolCallId":"1","status":"completed"}}}`},
		"an update without an id":       {`{"sessionUpdate":"tool_call","name":"ours_today"}`, `{"sessionUpdate":"tool_call_update","status":"completed"}`},
		"a kind that is no text":        {`{"sessionUpdate":["tool_call"],"toolCallId":"1","name":"read"}`},
		"no kind":                       {`{"toolCallId":"1","name":"read"}`},
		"an update that is no object":   {`raw {"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":[{"sessionUpdate":"tool_call"}]}}`},
		"a kind nobody knows yet":       {`{"sessionUpdate":"tool_call_chunk","toolCallId":"1"}`},
		"a request for permission":      {`ask {"toolCallId":"1","name":"read"}`},
		"a request without a name":      {`ask {"toolCallId":"1"}`},
		"a request with no id":          {`raw {"jsonrpc":"2.0","id":null,"method":"session/request_permission","params":{"sessionId":"s","toolCall":{"toolCallId":"1","name":"read"}}}`},
		"a session nobody prompts":      {`raw {"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"x","update":{"sessionUpdate":"tool_call","toolCallId":"1","name":"read"}}}`},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWatch(t)
			c := startWithOurs(t, w, "ok")
			_, _, err := prompt(t.Context(), session(t, c), append(steps, endTurn, "outlive")...)
			if !errors.Is(err, ErrToolRefused) || errors.Is(err, ErrCrashed) {
				t.Fatalf("Prompt = %v", err)
			}
			w.gone()
			if c.Alive() {
				t.Error("the Conn goes on")
			}
		})
	}
	t.Run("behind the answer", func(t *testing.T) { // which stands
		w := newWatch(t)
		c := startWithOurs(t, w, "ok")
		s := session(t, c)
		text := logged(t, func() {
			_, res, err := prompt(t.Context(), s, endTurn,
				`{"sessionUpdate":"tool_call","toolCallId":"1","name":"read","title":"private","rawInput":{"path":"private"}}`, "exit 0")
			if err != nil || res.StopReason != "end_turn" {
				t.Errorf("Prompt = %+v, %v", res, err)
			}
			<-c.done // the agent leaves on its own when it is not killed
		})
		if err := c.failure(); !errors.Is(err, ErrToolRefused) {
			t.Errorf("the Conn ended with %v", err)
		}
		w.gone()
		wantOneLine(t, text, `"read"`)
	})
}

func startMustAsk(t *testing.T, w *watch, gate PermissionGate) *Conn {
	t.Helper()
	s := w.spec("ok")
	s.Gate, s.MustAsk = gate, true
	c, err := Start(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func update(status string) string {
	return fmt.Sprintf(`{"sessionUpdate":"tool_call_update","toolCallId":"1","status":%q}`, status)
}

const (
	starts  = `{"sessionUpdate":"tool_call","toolCallId":"1","name":"t","title":"private","status":"pending"}`
	output  = `{"sessionUpdate":"tool_call_update","toolCallId":"1","status":"in_progress","rawOutput":{"a":"private"}}`
	result  = `{"sessionUpdate":"tool_call_update","toolCallId":"1","status":"in_progress","content":[{"type":"content","content":{"type":"text","text":"private"}}]}`
	preview = `{"sessionUpdate":"tool_call_update","toolCallId":"1","status":"in_progress","content":[{"type":"diff","path":"/a","oldText":"b","newText":"c"}]}`
)

// With Spec.MustAsk a call that ran, and was not allowed, kills the agent.
func TestACPKitMustAsk(t *testing.T) {
	yes := gateFunc(allowAll)
	no := gateFunc(func(context.Context, PermissionRequest) (bool, error) { return false, nil })
	asks := func(id int, session string) []string { return []string{askAbout(id, session, "1"), answered(id)} }
	turn := func(parts ...any) (steps []string) {
		for _, p := range parts {
			switch p := p.(type) {
			case string:
				steps = append(steps, p)
			case []string:
				steps = append(steps, p...)
			}
		}
		return append(steps, endTurn)
	}
	for name, tc := range map[string]struct {
		gate  PermissionGate
		steps []string
	}{
		"asked, then run":            {yes, turn(starts, asks(901, "s"), update("in_progress"), output, update("completed"))},
		"in progress while it asks":  {yes, turn(starts, update("in_progress"), asks(901, "s"), update("completed"))}, // capture L0-9
		"nothing but the request":    {yes, turn(asks(901, "s"), update("completed"))},
		"completed is said twice":    {yes, turn(starts, asks(901, "s"), update("completed"), update("completed"))},
		"rejected":                   {no, turn(starts, update("in_progress"), asks(901, "s"), update("failed"))},
		"failed before it could ask": {yes, turn(starts, update("failed"))},
		"the id again, asked again":  {yes, turn(starts, asks(901, "s"), update("completed"), starts, asks(902, "s"), update("completed"))},
		"a preview of what it asks":  {yes, turn(starts, preview, asks(901, "s"), result, update("completed"))},
		"no result yet":              {yes, turn(starts, `{"sessionUpdate":"tool_call_update","toolCallId":"1","status":"in_progress","content":[]}`, asks(901, "s"), update("completed"))},
		"failed, then asked again":   {yes, turn(starts, asks(901, "s"), update("failed"), update("failed"), starts, asks(902, "s"), update("completed"))},
		"rejected, then asked again": {secondTime(), turn(starts, asks(901, "s"), asks(902, "s"), update("completed"))},
	} {
		t.Run(name, func(t *testing.T) {
			c := startMustAsk(t, newWatch(t), tc.gate)
			_, res, err := prompt(t.Context(), session(t, c), tc.steps...)
			if err != nil || res.StopReason != "end_turn" || !c.Alive() {
				t.Errorf("Prompt = %+v, %v", res, err)
			}
		})
	}
	for name, tc := range map[string]struct {
		gate  PermissionGate
		steps []string
	}{
		"completed":                {yes, turn(starts, update("in_progress"), update("completed"))},
		"output":                   {yes, turn(starts, output)},
		"output as content":        {yes, turn(starts, result)},
		"allowed, then rejected":   {firstTime(), turn(starts, asks(901, "s"), asks(902, "s"), update("completed"))},
		"failed, and run":          {yes, turn(starts, asks(901, "s"), update("failed"), update("completed"))},
		"failed, the id not asked": {yes, turn(starts, asks(901, "s"), update("failed"), update("in_progress"), result)},
		"born completed":           {yes, turn(`{"sessionUpdate":"tool_call","toolCallId":"1","name":"t","status":"completed"}`)},
		"no id":                    {yes, turn(`{"sessionUpdate":"tool_call","name":"t","status":"completed"}`)},
		"a status that is no text": {yes, turn(`{"sessionUpdate":"tool_call_update","toolCallId":"1","status":["completed"]}`)},
		"a kind that is no text":   {yes, turn(`{"sessionUpdate":7,"toolCallId":"1","status":"completed"}`)},
		"rejected, and run":        {no, turn(starts, asks(901, "s"), update("completed"))},
		"no gate, and run":         {nil, turn(starts, asks(901, "s"), update("completed"))},
		"allowed in no session":    {yes, turn(asks(901, "x"), update("completed"))},
		"another call was allowed": {yes, turn(starts, asks(901, "s"), `{"sessionUpdate":"tool_call_update","toolCallId":"2","name":"t","status":"completed"}`)},
		"the id again, not asked":  {yes, turn(starts, asks(901, "s"), update("completed"), starts, update("completed"))},
		"another session":          {yes, turn(starts, asks(901, "s"), `raw {"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"x","update":{"sessionUpdate":"tool_call_update","toolCallId":"1","status":"completed"}}}`)},
	} {
		t.Run("killed: "+name, func(t *testing.T) {
			w := newWatch(t)
			c := startMustAsk(t, w, tc.gate)
			s := session(t, c)
			text := logged(t, func() {
				_, _, err := prompt(t.Context(), s, append(tc.steps, "outlive")...)
				if !errors.Is(err, ErrToolRefused) {
					t.Fatalf("Prompt = %v", err)
				}
			})
			w.gone()
			wantOneLine(t, text, "tool")
		})
	}
}

// firstTime is a gate that allows once and then rejects.
func firstTime() gateFunc {
	n := 0
	return func(context.Context, PermissionRequest) (bool, error) { n++; return n == 1, nil }
}

// secondTime is a gate that rejects once and then allows.
func secondTime() gateFunc {
	n := 0
	return func(context.Context, PermissionRequest) (bool, error) { n++; return n > 1, nil }
}

// What the agent is allowed to use goes through as without Spec.Tools, and a
// request about it is still the gate's.
func TestACPKitToolAllowed(t *testing.T) {
	c := startWithOurs(t, newWatch(t), "ok")
	chunks, res, err := prompt(t.Context(), session(t, c), oursStarts,
		`{"sessionUpdate":"tool_call_update","toolCallId":"1","name":null,"status":"in_progress"}`, // null is no name
		`{"sessionUpdate":"tool_call_update","toolCallId":"1","status":"completed"}`,
		say("a"), endTurn)
	if err != nil || res.StopReason != "end_turn" || !c.Alive() {
		t.Fatalf("Prompt = %+v, %v", res, err)
	}
	if len(chunks) != 4 { // the boundary, the start, the end, the text
		t.Errorf("chunks = %q", show(chunks))
	}

	_, res, err = prompt(t.Context(), session(t, c), `ask {"toolCallId":"call-1","name":"ours_today"}`)
	if err != nil || res.StopReason != "cancelled" || !c.Alive() { // refused, not killed
		t.Errorf("Prompt = %+v, %v", res, err)
	}
}

// Sent tells a prompt that never left from one that the agent may have read.
func TestACPKitPromptSent(t *testing.T) {
	want := func(t *testing.T, res Result, err error, sent, failed bool) {
		t.Helper()
		if res.Sent != sent || (err != nil) != failed {
			t.Errorf("Sent = %v, %v, want %v", res.Sent, err, sent)
		}
	}
	t.Run("answered", func(t *testing.T) {
		_, res, err := prompt(t.Context(), session(t, startIn(t, "ok")), endTurn)
		want(t, res, err, true, false)
	})
	t.Run("the agent dies of it", func(t *testing.T) {
		_, res, err := prompt(t.Context(), session(t, startIn(t, "ok")), "exit 3")
		want(t, res, err, true, true)
	})
	t.Run("ctx is over", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, res, err := prompt(ctx, session(t, startIn(t, "ok")), endTurn)
		want(t, res, err, false, true)
	})
	t.Run("refused by the kit", func(t *testing.T) {
		s := session(t, startIn(t, "noimage"))
		res, err := s.Prompt(t.Context(), []ContentBlock{{Data: []byte("x"), MIMEType: "image/png"}}, nil)
		want(t, res, err, false, true)
	})
	t.Run("busy", func(t *testing.T) {
		s := session(t, startIn(t, "ok"))
		ctx, cancel := context.WithCancel(t.Context())
		out, end := begin(ctx, s, script(say("a"), "await cancel", endTurn))
		<-out
		_, res, err := prompt(t.Context(), s, endTurn)
		want(t, res, err, false, true)
		cancel()
		want(t, (<-end).res, nil, true, false)
	})
	t.Run("the connection is gone", func(t *testing.T) {
		c := startIn(t, "ok")
		s := session(t, c)
		_ = c.Close()
		_, res, err := prompt(t.Context(), s, endTurn)
		want(t, res, err, false, true)
	})
	t.Run("the write fails before the first byte", func(t *testing.T) {
		c := startIn(t, "ok")
		s := session(t, c)
		c.stdin.Close()
		_, res, err := prompt(t.Context(), s, endTurn)
		want(t, res, err, false, true)
	})
	t.Run("the write fails half-way", func(t *testing.T) {
		w := newWatch(t)
		c := start(t, w, "hasty") // reads the first bytes, no more
		waits := expire(c)
		s := session(t, c)
		ctx, cancel := context.WithCancel(t.Context())
		_, end := begin(ctx, s, script(strings.Repeat("x", 1<<20)))
		spinUntil(func() bool { return answerIn(c) })
		cancel()
		close(<-waits)
		want(t, (<-end).res, nil, true, false)
		<-c.done
		w.gone()
	})
}

// A session whose options failed comes back, so that it can be deleted.
func TestACPKitFailedOptionsReturnTheSession(t *testing.T) {
	for name, opts := range map[string]map[string]string{
		"deletes":              {"model": "huge"},
		"deletes+noanswer":     {"mode": "plan"},
		"deletes+stuckoptions": {"model": "big"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWatch(t)
			c := start(t, w, name)
			s, err := c.NewSession(t.Context(), "/", nil, opts)
			if err == nil || s == nil || s.ID != "s" || s.Model != "" {
				t.Fatalf("NewSession = %+v, %v", s, err)
			}
			if err := s.Delete(t.Context()); err != nil {
				t.Fatal(err)
			}
			_ = c.Close()
			if got := strings.Join(w.gone(), "\n"); !strings.Contains(got, "session/delete") {
				t.Errorf("no delete in %s", got)
			}
		})
	}
	s, err := startIn(t, "rpcerror").NewSession(t.Context(), "/", nil, nil)
	if err == nil || s != nil {
		t.Errorf("without a session: %+v, %v", s, err)
	}
}

func TestACPKitRPCErrorRedact(t *testing.T) {
	_, err := startIn(t, "rpcerror").NewSession(t.Context(), "/", nil, nil)
	var rpc *RPCError
	if !errors.As(err, &rpc) {
		t.Fatal(err)
	}
	if got := rpc.Redact("with " + secret); got != "with [redacted]" {
		t.Errorf("Redact = %q", got)
	}
	if got := (&RPCError{}).Redact("as it is"); got != "as it is" {
		t.Errorf("Redact = %q", got)
	}
}
