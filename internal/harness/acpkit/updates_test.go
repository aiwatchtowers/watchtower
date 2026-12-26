package acpkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"watchtower/internal/ai"
	"watchtower/internal/providers"
)

const endTurn = `answer {"stopReason":"end_turn"}`

func say(text string) string {
	return fmt.Sprintf(`{"sessionUpdate":"agent_message_chunk","messageId":"m1","content":{"type":"text","text":%q}}`, text)
}

func script(steps ...string) []ContentBlock {
	return []ContentBlock{{Text: strings.Join(steps, "\n")}}
}

func session(t *testing.T, c *Conn) *Session {
	t.Helper()
	s, err := c.NewSession(t.Context(), "/", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// turnEnd is how a Prompt ended. A send after that would panic: out is closed.
type turnEnd struct {
	res Result
	err error
}

func begin(ctx context.Context, s *Session, blocks []ContentBlock) (<-chan ai.StreamChunk, <-chan turnEnd) {
	out, end := make(chan ai.StreamChunk), make(chan turnEnd, 1)
	go func() {
		res, err := s.Prompt(ctx, blocks, out)
		close(out)
		end <- turnEnd{res, err}
	}()
	return out, end
}

func prompt(ctx context.Context, s *Session, steps ...string) ([]ai.StreamChunk, Result, error) {
	out, end := begin(ctx, s, script(steps...))
	var got []ai.StreamChunk
	for chunk := range out {
		got = append(got, chunk)
	}
	e := <-end
	return got, e.res, e.err
}

// show writes chunks down one word each: text, "|" for a boundary, a tool as
// +id:name:args or -id:ok:result.
func show(chunks []ai.StreamChunk) []string {
	var s []string
	for _, c := range chunks {
		switch {
		case c.ToolBoundary:
			s = append(s, "|")
		case c.Tool != nil && c.Tool.Done:
			s = append(s, fmt.Sprintf("-%s:%s:%t:%s", c.Tool.ID, c.Tool.Name, c.Tool.OK, c.Tool.Result))
		case c.Tool != nil:
			s = append(s, fmt.Sprintf("+%s:%s:%s", c.Tool.ID, c.Tool.Name, c.Tool.Args))
		default:
			s = append(s, c.Text)
		}
	}
	return s
}

func wantChunks(t *testing.T, got []ai.StreamChunk, want ...string) {
	t.Helper()
	if s := show(got); !reflect.DeepEqual(s, want) {
		t.Errorf("chunks:\n%q\nwant:\n%q", s, want)
	}
}

func spinUntil(what func() bool) {
	for !what() { // a miss runs into -timeout
		runtime.Gosched()
	}
}

// captured is the script of prompt number n of an L0 capture.
func captured(t *testing.T, file string, n int) []string {
	t.Helper()
	raw, err := os.ReadFile("../opencode/testdata/l0/" + file)
	if err != nil {
		t.Fatal(err)
	}
	var steps []string
	id := ""
	for line := range strings.Lines(string(raw)) {
		dir, body := line[:2], strings.TrimSpace(line[2:])
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Update json.RawMessage `json:"update"`
			} `json:"params"`
			Result json.RawMessage `json:"result"`
		}
		if err := json.Unmarshal([]byte(body), &m); err != nil {
			t.Fatal(err)
		}
		switch {
		case id == "":
			if m.Method == "session/prompt" {
				if n--; n == 0 {
					id = string(m.ID)
				}
			}
		case dir == ">>":
			steps = append(steps, `await "id":`+string(m.ID))
		case m.Params.Update != nil:
			steps = append(steps, string(m.Params.Update))
		case string(m.ID) == id && m.Method == "":
			return append(steps, "answer "+string(m.Result))
		default:
			steps = append(steps, "raw "+body)
		}
	}
	t.Fatal("no such prompt in the capture")
	return nil
}

func TestACPKitPromptOnCaptures(t *testing.T) {
	for _, tc := range []struct {
		file   string
		n      int
		stop   string
		usage  string
		update string
		chunks []string
	}{
		{"L0-1-acp-initialize-new-prompt-signed-out.jsonl", 1, "end_turn",
			`{"inputTokens":355,"outputTokens":10,"totalTokens":5883,"thoughtTokens":26,"cachedReadTokens":5492}`,
			`{"sessionUpdate":"usage_update","used":5883,"size":1048576,"cost":{"amount":0,"currency":"USD"}}`, []string{"ok"}},
		{"L0-1-acp-unknown-model-errors.jsonl", 2, "end_turn",
			`{"inputTokens":129,"outputTokens":10,"totalTokens":5899,"thoughtTokens":12,"cachedReadTokens":5748}`,
			`{"sessionUpdate":"usage_update","used":5899,"size":1048576,"cost":{"amount":0,"currency":"USD"}}`, []string{"ok"}},
		// Its thoughts are nowhere.
		{"L0-8-acp-with-config-dir.jsonl", 1, "end_turn",
			`{"inputTokens":304,"outputTokens":12,"totalTokens":3920,"thoughtTokens":20,"cachedReadTokens":3584}`,
			`{"sessionUpdate":"usage_update","used":3920,"size":200000,"cost":{"amount":0,"currency":"USD"}}`, []string{"ok"}},
		// The args are those of the update: the first tool_call has no command.
		{"L0-9-acp-request-permission.jsonl", 1, "cancelled",
			`{"inputTokens":3771,"outputTokens":46,"totalTokens":4858,"thoughtTokens":17,"cachedReadTokens":1024}`,
			`{"sessionUpdate":"usage_update","used":4858,"size":200000,"cost":{"amount":0,"currency":"USD"}}`, []string{
				"|", `+chatcmpl-tool-b36584107883ce19:shell:{"command":"touch l0-permission-probe.txt","workdir":"$SCRATCH/work"}`,
				"-chatcmpl-tool-b36584107883ce19:shell:false:The user declined this tool call",
			}},
	} {
		t.Run(tc.file, func(t *testing.T) {
			c := start(t, newWatch(t), "ok")
			got, res, err := prompt(t.Context(), session(t, c), captured(t, tc.file, tc.n)...)
			if err != nil {
				t.Fatal(err)
			}
			wantChunks(t, got, tc.chunks...)
			if res.StopReason != tc.stop || string(res.Meta) != "{}" || string(res.Usage) != tc.usage || string(res.UsageUpdate) != tc.update {
				t.Errorf("result = %q, meta %s, usage %s, update %s", res.StopReason, res.Meta, res.Usage, res.UsageUpdate)
			}
			if n := c.Ignored(); n != 0 {
				t.Errorf("%d updates ignored", n)
			}
		})
	}
}

func TestACPKitPromptAgentError(t *testing.T) {
	s := session(t, start(t, newWatch(t), "ok"))
	raw, err := json.Marshal("Authentication required: " + secret)
	if err != nil {
		t.Fatal(err)
	}
	usage := `{"sessionUpdate":"usage_update","used":1,"size":2}`
	got, res, err := prompt(t.Context(), s, say("a"), usage, `error {"code":-32000,"message":`+string(raw)+`,"data":{"providerId":"x"}}`)
	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != -32000 || string(rpcErr.Data) != `{"providerId":"x"}` {
		t.Fatalf("error = %v, want the agent's own", err)
	}
	if want := "acp error -32000: Authentication required: [redacted]"; err.Error() != want {
		t.Errorf("text = %q, want %q", err, want)
	}
	if errors.Is(err, ErrCrashed) || string(res.UsageUpdate) != usage {
		t.Errorf("error = %v, usage update %s", err, res.UsageUpdate)
	}
	wantChunks(t, got, "a")
	if _, _, err := prompt(t.Context(), s, endTurn); err != nil {
		t.Errorf("the prompt after it: %v", err)
	}
	_, _, err = prompt(t.Context(), s, `answer {"usage":{}}`)
	wantCategory(t, err, providers.Transport)
	wantText(t, err, "session/prompt")
}

func TestACPKitToolCalls(t *testing.T) {
	const (
		run   = `{"sessionUpdate":"tool_call","toolCallId":"1","name":"shell","title":"ls","status":"in_progress","rawInput":{"c":"ls"}}`
		done  = `{"sessionUpdate":"tool_call_update","toolCallId":"1","status":"completed","content":[{"type":"content","content":{"type":"text","text":"a"}},{"type":"diff","path":"/x","newText":"n"},{"type":"content","content":{"type":"text","text":"b"}}]}`
		start = `+1:shell:{"c":"ls"}`
	)
	for name, tc := range map[string]struct {
		steps   []string
		want    []string
		ignored int64
	}{
		"start and end":           {[]string{run, done}, []string{"|", start, "-1:shell:true:ab"}, 0},
		"a repeated end":          {[]string{run, done, done, run}, []string{"|", start, "-1:shell:true:ab"}, 2},
		"done at once, no status": {[]string{`{"sessionUpdate":"tool_call","toolCallId":"1","title":"Read x","rawInput":null}`, done}, []string{"|", "+1:Read x:{}", "-1:Read x:true:ab"}, 0},
		"an unknown id":           {[]string{done}, nil, 1},
		"no id":                   {[]string{`{"sessionUpdate":"tool_call","title":"x"}`}, nil, 1},
		"input while it runs": {[]string{run, `{"sessionUpdate":"tool_call_update","toolCallId":"1","rawInput":{"c":"rm"}}`, done},
			[]string{"|", start, "-1:shell:true:ab"}, 0},
		"the raw output when there is no text": {[]string{run, `{"sessionUpdate":"tool_call_update","toolCallId":"1","status":"completed","rawOutput":{"n":1}}`},
			[]string{"|", start, `-1:shell:true:{"n":1}`}, 0},
		"a raw output that is a string": {[]string{run, `{"sessionUpdate":"tool_call_update","toolCallId":"1","status":"failed","content":null,"rawOutput":"no such file"}`},
			[]string{"|", start, "-1:shell:false:no such file"}, 0},
		"text sent before the end": {[]string{run, `{"sessionUpdate":"tool_call_update","toolCallId":"1","content":[{"type":"content","content":{"type":"text","text":"so far"}}]}`,
			`{"sessionUpdate":"tool_call_update","toolCallId":"1","status":"completed"}`}, []string{"|", start, "-1:shell:true:so far"}, 0},
		"open at the end of the turn": {[]string{run, `{"sessionUpdate":"tool_call","toolCallId":"2","name":"read","status":"pending","rawInput":{"p":1}}`, say("the answer")},
			[]string{"|", start, "the answer", "-1:shell:false:" + noResult, `+2:read:{"p":1}`, "-2:read:false:" + noResult}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			c := startIn(t, "ok")
			got, _, err := prompt(t.Context(), session(t, c), append(tc.steps, endTurn)...)
			if err != nil {
				t.Fatal(err)
			}
			wantChunks(t, got, tc.want...)
			if n := c.Ignored(); n != tc.ignored {
				t.Errorf("%d updates ignored, want %d", n, tc.ignored)
			}
		})
	}
}

// A long turn does not keep what its finished calls read and wrote.
func TestACPKitFinishedCallIsForgotten(t *testing.T) {
	ignored := 0
	st := translator{ignore: func() { ignored++ }}
	call := json.RawMessage(`{"sessionUpdate":"tool_call","toolCallId":"1","name":"t","title":"T","status":"completed","rawInput":{"p":1},` +
		`"rawOutput":"o","content":[{"content":{"type":"text","text":"x"}}]}`)
	st.update(call)
	wantChunks(t, st.chunks, "|", `+1:t:{"p":1}`, "-1:t:true:x")
	if want := (toolCall{id: "1", ended: true}); len(st.calls) != 1 || !reflect.DeepEqual(*st.calls[0], want) {
		t.Errorf("kept %+v", *st.calls[0])
	}
	st.update(call)
	if ignored != 1 || len(st.chunks) != 3 {
		t.Errorf("a repeat: %d ignored, chunks %q", ignored, show(st.chunks))
	}
}

func startIn(t *testing.T, scenario string) *Conn { return start(t, newWatch(t), scenario) }

func TestACPKitTextIsSeparated(t *testing.T) {
	other := strings.Replace(say("d"), "m1", "m2", 1)
	tool := `{"sessionUpdate":"tool_call","toolCallId":"1","name":"t","status":"completed"}`
	got, _, err := prompt(t.Context(), session(t, startIn(t, "ok")), say("a"), say(""), say("b"), tool, say("c"), other, endTurn)
	if err != nil {
		t.Fatal(err)
	}
	wantChunks(t, got, "a", "b", "|", "+1:t:{}", "-1:t:true:", "\n\nc", "\n\nd")
}

func TestACPKitIgnoredUpdates(t *testing.T) {
	c := startIn(t, "ok")
	got, _, err := prompt(t.Context(), session(t, c),
		`{"sessionUpdate":"available_commands_update","availableCommands":[]}`,
		`{"sessionUpdate":"config_option_update","configOptions":[]}`,
		`{"sessionUpdate":"session_info_update","title":"x"}`,
		`{"sessionUpdate":"plan","entries":[]}`,
		`{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"hm"}}`,
		say("a"),
		// The kit does not know, or cannot read, any of these.
		`{"sessionUpdate":"brand_new_update"}`,
		`{"sessionUpdate":"agent_message_chunk"}`,
		`{"sessionUpdate":"agent_message_chunk","content":"text"}`,
		`{"sessionUpdate":"agent_message_chunk","content":{"type":"image","data":"","mimeType":"image/png"}}`,
		`{"sessionUpdate":7}`,
		`[]`,
		`raw {"jsonrpc":"2.0","method":"session/update"}`,
		`raw {"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"child","_meta":{},"update":`+say("child")+`}}`,
		say("b"), endTurn)
	if err != nil {
		t.Fatal(err)
	}
	wantChunks(t, got, "a", "b")
	if n := c.Ignored(); n != 8 {
		t.Errorf("%d updates ignored, want 8", n)
	}
}

// Everything the agent sent reaches the consumer, in order, although the
// agent is long gone when it starts to read: no clock runs against it.
func TestACPKitPromptThenExit(t *testing.T) {
	for name, tail := range map[string][]string{"with an answer": {endTurn, "exit 0"}, "without": {"exit 3"}} {
		t.Run(name, func(t *testing.T) {
			c := startIn(t, "ok")
			c.after = func(time.Duration) <-chan time.Time {
				t.Error("a wait began")
				return nil
			}
			var steps, want []string
			for i := range burst {
				steps, want = append(steps, say(fmt.Sprint(i))), append(want, fmt.Sprint(i))
			}
			out, end := begin(t.Context(), session(t, c), script(append(steps, tail...)...))
			<-c.done
			var got []ai.StreamChunk
			for chunk := range out {
				got = append(got, chunk)
			}
			e := <-end
			if answered := len(tail) == 2; answered && (e.err != nil || e.res.StopReason != "end_turn") || !answered && !errors.Is(e.err, ErrCrashed) {
				t.Errorf("Prompt = %+v, %v", e.res, e.err)
			}
			wantChunks(t, got, want...)
		})
	}
}

// The same with garbage behind the answer, which kills the agent at once.
func TestACPKitPromptAnswerThenGarbage(t *testing.T) {
	c := startIn(t, "ok")
	out, end := begin(t.Context(), session(t, c), script(say("a"), say("b"), say("c"), endTurn, "raw oops"))
	<-c.done
	var got []ai.StreamChunk
	for chunk := range out {
		got = append(got, chunk)
	}
	if e := <-end; e.err != nil {
		t.Error(e.err)
	}
	wantChunks(t, got, "a", "b", "c")
}

func TestACPKitPromptBurst(t *testing.T) {
	c := startIn(t, "ok")
	var steps, want []string
	for i := range burst {
		steps, want = append(steps, say(fmt.Sprint(i))), append(want, fmt.Sprint(i))
	}
	got, _, err := prompt(t.Context(), session(t, c), append(steps, endTurn)...)
	if err != nil {
		t.Fatal(err)
	}
	wantChunks(t, got, want...)
}

// expire replaces the waits of Prompt: the test ends the one it receives.
func expire(c *Conn) <-chan chan time.Time {
	waits := make(chan chan time.Time, 4) // a wait the test does not take must not hold Prompt up
	c.after = func(time.Duration) <-chan time.Time {
		over := make(chan time.Time)
		waits <- over
		return over
	}
	return waits
}

// drain takes the waits nobody ends.
func drain(t *testing.T, waits <-chan chan time.Time) {
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		for {
			select {
			case <-waits:
			case <-done:
				return
			}
		}
	}()
}

// queued is how many updates wait for the consumer of session id.
func queued(c *Conn, id string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if t := c.turns[id]; t != nil {
		return len(t.queue)
	}
	return 0
}

// inFlight counts the requests without an answer or an end.
func inFlight(c *Conn) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.asked)
}

func TestACPKitConsumerStopsReading(t *testing.T) {
	t.Run("the rest of the Conn goes on", func(t *testing.T) {
		w := newWatch(t)
		c := start(t, w, "ok")
		s, s2 := session(t, c), session(t, c)
		var steps []string
		for range burst {
			steps = append(steps, say("x"))
		}
		ask := `raw {"jsonrpc":"2.0","id":903,"method":"session/request_permission","params":{"sessionId":"s","toolCall":{"toolCallId":"t"},"options":[]}}`
		out, end := begin(t.Context(), s, script(append(steps, ask, `await "id":903`, endTurn)...))
		w.until(`"id":903`)
		session(t, c)
		got, _, err := prompt(t.Context(), s2, say("other"), endTurn)
		if err != nil {
			t.Fatal(err)
		}
		wantChunks(t, got, "other")
		for range burst + 3 { // the call: its boundary, start and end
			<-out
		}
		if e := <-end; e.err != nil {
			t.Error(e.err)
		}
	})
	t.Run("ctx ends and the agent does not answer", func(t *testing.T) {
		w := newWatch(t)
		c := start(t, w, "child")
		waits := expire(c)
		s := session(t, c)
		ctx, cancel := context.WithCancel(t.Context())
		_, end := begin(ctx, s, script(say("x"), say("x"), say("x"), "await never"))
		spinUntil(func() bool { return queued(c, "s") == 2 })
		cancel()
		close(<-waits) // the agent is killed
		close(<-waits) // the consumer still does not read
		if e := <-end; !errors.Is(e.err, context.Canceled) {
			t.Errorf("Prompt = %v", e.err)
		}
		w.gone()
	})
	// The agent has answered before ctx ends.
	for name, all := range map[string]bool{"ctx ends": false, "ctx ends and it reads on": true} {
		t.Run(name, func(t *testing.T) {
			c := startIn(t, "ok")
			waits := expire(c)
			s := session(t, c)
			ctx, cancel := context.WithCancel(t.Context())
			out, end := begin(ctx, s, script(say("a"), say("b"), say("c"), `answer {"stopReason":"end_turn","usage":{"n":1}}`))
			spinUntil(func() bool { return queued(c, "s") == 2 && inFlight(c) == 0 })
			cancel()
			over := <-waits // one for all of them: a second would block here
			<-out
			if all {
				<-out
				<-out
			} else {
				close(over)
			}
			e := <-end
			if errors.Is(e.err, context.Canceled) == all || e.res.StopReason != "end_turn" || string(e.res.Usage) != `{"n":1}` {
				t.Errorf("Prompt = %+v, %v", e.res, e.err)
			}
			got, _, err := prompt(t.Context(), s, say("next"), endTurn)
			if err != nil {
				t.Fatalf("the Conn is not usable: %v", err)
			}
			wantChunks(t, got, "next")
		})
	}
	t.Run("the host closes", func(t *testing.T) {
		w := newWatch(t)
		c := start(t, w, "child")
		waits := expire(c)
		_, end := begin(t.Context(), session(t, c), script(say("a"), say("b"), endTurn))
		spinUntil(func() bool { return queued(c, "s") > 0 })
		_ = c.Close()
		w.gone()
		close(<-waits)
		if e := <-end; !errors.Is(e.err, ErrClosed) {
			t.Errorf("Prompt = %v", e.err)
		}
	})
	// The end of the agent alone ends nothing.
	custom := errors.New("the host went away")
	for name, want := range map[string][]error{"the host closes after the agent's exit": {ErrClosed}, "the ctx of Start ends after it": {context.Canceled, custom}} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			c, err := Start(ctx, newWatch(t).spec("ok"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = c.Close() })
			waits := expire(c)
			_, end := begin(t.Context(), session(t, c), script(say("a"), say("b"), endTurn, "exit 0"))
			<-c.done
			spinUntil(func() bool { return inFlight(c) == 0 })
			if errors.Is(want[0], ErrClosed) {
				_ = c.Close()
			} else {
				cancel(custom)
			}
			close(<-waits)
			e := <-end
			for _, w := range want {
				if !errors.Is(e.err, w) {
					t.Errorf("Prompt = %v, want %v", e.err, w)
				}
			}
			if errors.Is(e.err, ErrCrashed) {
				t.Errorf("Prompt = %v, the agent's end is not the reason", e.err)
			}
		})
	}
}

// The consumer's Grace begins when the turn is over and ctx has ended, also
// when what is left makes no chunk to wait on.
func TestACPKitGraceForABacklogWithoutChunks(t *testing.T) {
	w := newWatch(t)
	c := start(t, w, "ok")
	var waits atomic.Int32
	c.after = func(time.Duration) <-chan time.Time {
		waits.Add(1)
		return make(chan time.Time) // never ends
	}
	thought := `{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"hm"}}`
	ctx, cancel := context.WithCancel(t.Context())
	_, end := begin(ctx, session(t, c), script("await session/cancel", thought, thought, `answer {"stopReason":"cancelled"}`))
	w.until("session/prompt")
	cancel()
	<-end
	// One wait for the agent's answer to the cancel, one for the consumer.
	if n := waits.Load(); n != 2 {
		t.Errorf("%d waits began, want 2", n)
	}
}

// Over the limit the agent is killed; what is queued is still delivered.
func TestACPKitTooMuchUnread(t *testing.T) {
	limit := func(c *Conn, n int) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.maxUnread = n
	}
	t.Run("over", func(t *testing.T) {
		w := newWatch(t)
		c := start(t, w, "child")
		limit(c, 1000)
		s, s2 := session(t, c), session(t, c)
		out, end := begin(t.Context(), s, script("forever "+say("x")))
		spinUntil(func() bool { return inFlight(c) == 1 || isClosed(c.done) })
		_, other := begin(t.Context(), s2, script(endTurn)) // never read
		<-c.done
		w.gone()
		n := 0
		for chunk := range out {
			if n++; chunk.Text != "x" {
				t.Errorf("chunk %+v", chunk)
			}
		}
		if n < 3 || n > 10 {
			t.Errorf("%d updates delivered", n)
		}
		e := <-end
		wantCategory(t, e.err, providers.Transport)
		wantText(t, e.err, "1000 bytes")
		if !errors.Is(e.err, ErrCrashed) {
			t.Errorf("%v does not say that the Conn is over", e.err)
		}
		if e := <-other; !errors.Is(e.err, ErrCrashed) {
			t.Errorf("the other Prompt = %v", e.err)
		}
	})
	t.Run("what is read does not count", func(t *testing.T) {
		c := newConn(Spec{})
		limit(c, 100)
		x := &turn{more: make(chan struct{}, 1), open: true}
		if !c.beginTurn("s", x) {
			t.Fatal("busy")
		}
		for range 10 {
			if err := c.claim(json.RawMessage(`{"sessionId":"s","update":{}}`), 60); err != nil {
				t.Fatal(err)
			}
			c.nextUpdate(x)
		}
	})
}

// An update of the turn before does not land in a turn whose prompt still
// waits to be written.
func TestACPKitUpdateBeforeThePrompt(t *testing.T) {
	w := newWatch(t)
	c := start(t, w, "ok")
	s, s2, s3 := session(t, c), session(t, c), session(t, c)
	late := `raw {"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":` + say("late") + `}}`
	begin(t.Context(), s3, script("signal", late, "signal", "exit 0"))
	w.until("session/prompt")
	begin(t.Context(), s2, script(strings.Repeat("x", 1<<20)))
	spinUntil(func() bool { return inFlight(c) == 2 }) // its write holds up the next one
	out, end := begin(t.Context(), s, script(endTurn))
	spinUntil(func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.turns["s"] != nil
	})
	if err := syscall.Kill(w.agent, syscall.SIGUSR1); err != nil {
		t.Fatal(err)
	}
	// The agent stays up until the update is handled: its exit would free
	// the blocked write, and s's request with it.
	spinUntil(func() bool { return c.Ignored() > 0 })
	if err := syscall.Kill(w.agent, syscall.SIGUSR1); err != nil {
		t.Fatal(err)
	}
	for chunk := range out {
		t.Errorf("chunk %+v", chunk)
	}
	if e := <-end; !errors.Is(e.err, ErrCrashed) || c.Ignored() != 1 {
		t.Errorf("Prompt = %v, %d updates ignored", e.err, c.Ignored())
	}
}

func TestACPKitCrashMidTurn(t *testing.T) {
	const tool = `{"sessionUpdate":"tool_call","toolCallId":"1","name":"t","status":"in_progress"}`
	for step, text := range map[string]string{"exit 3": "exit status 3", "raw oops": "bad JSON-RPC"} {
		t.Run(step, func(t *testing.T) {
			w := newWatch(t)
			c := start(t, w, "child")
			s := session(t, c)
			got, _, err := prompt(t.Context(), s, say("a"), say("b"), tool, step)
			wantCategory(t, err, providers.Transport)
			wantText(t, err, text)
			if !errors.Is(err, ErrCrashed) {
				t.Errorf("%v is no ErrCrashed", err)
			}
			wantChunks(t, got, "a", "b", "|", "+1:t:{}", "-1:t:false:"+noResult)
			w.gone()
			if _, _, err := prompt(t.Context(), s, endTurn); !errors.Is(err, ErrCrashed) {
				t.Errorf("a Prompt after the crash = %v", err)
			}
			pending := strings.Replace(tool, "in_progress", "pending", 1)
			got, _, _ = prompt(t.Context(), session(t, startIn(t, "ok")), pending, say("a"), step)
			wantChunks(t, got, "a", "+1:t:{}", "-1:t:false:"+noResult) // no "|" behind the text

			got, _, err = prompt(t.Context(), session(t, startIn(t, "ok")), say("back"), endTurn)
			if err != nil {
				t.Fatal(err)
			}
			wantChunks(t, got, "back")
		})
	}
	t.Run("a close is no crash", func(t *testing.T) {
		w := newWatch(t)
		c := start(t, w, "child")
		out, end := begin(t.Context(), session(t, c), script(say("a"), tool, "await never"))
		got := []ai.StreamChunk{<-out, <-out, <-out}
		_ = c.Close()
		for chunk := range out {
			got = append(got, chunk)
		}
		if e := <-end; !errors.Is(e.err, ErrClosed) || errors.Is(e.err, ErrCrashed) {
			t.Errorf("Prompt = %v, want ErrClosed", e.err)
		}
		wantChunks(t, got, "a", "|", "+1:t:{}", "-1:t:false:"+noResult)
		w.gone()
	})
}

func TestACPKitHangCancels(t *testing.T) {
	const tool = `{"sessionUpdate":"tool_call","toolCallId":"1","name":"t","status":"in_progress"}`
	t.Run("the agent does not answer", func(t *testing.T) {
		w := newWatch(t)
		c := start(t, w, "child")
		waits := expire(c)
		s := session(t, c)
		ctx, cancel := context.WithCancel(t.Context())
		out, end := begin(ctx, s, script(say("a"), tool, "await never"))
		got := []ai.StreamChunk{<-out, <-out, <-out}
		cancel()
		over := <-waits
		if line := w.until("session/cancel"); !strings.Contains(line, `"sessionId":"s"`) {
			t.Errorf("cancel = %s", line)
		}
		close(over)
		drain(t, waits) // the wait for the consumer, which reads
		for chunk := range out {
			got = append(got, chunk)
		}
		if e := <-end; !errors.Is(e.err, context.Canceled) || errors.Is(e.err, ErrCrashed) {
			t.Errorf("Prompt = %v, want the end of ctx", e.err)
		}
		wantChunks(t, got, "a", "|", "+1:t:{}", "-1:t:false:"+stopped)
		w.gone() // nobody called Close
		if _, _, err := prompt(t.Context(), s, endTurn); !errors.Is(err, ErrCrashed) ||
			strings.Contains(err.Error(), "crash") || !strings.Contains(err.Error(), "cancelled turn") {
			t.Errorf("a Prompt after it = %v", err)
		}
	})
	t.Run("the agent only thinks", func(t *testing.T) {
		w := newWatch(t)
		c := start(t, w, "child")
		waits := expire(c)
		ctx, cancel := context.WithCancel(t.Context())
		out, end := begin(ctx, session(t, c), script(say("a"), `forever {"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"hm"}}`))
		<-out
		cancel()
		close(<-waits)
		if e := <-end; !errors.Is(e.err, context.Canceled) {
			t.Errorf("Prompt = %v", e.err)
		}
		w.gone()
	})
	t.Run("the agent answers and does not read", func(t *testing.T) {
		w := newWatch(t)
		c := start(t, w, "hasty")
		waits := expire(c)
		s := session(t, c)
		ctx, cancel := context.WithCancel(t.Context())
		_, end := begin(ctx, s, script(strings.Repeat("x", 1<<20)))
		spinUntil(func() bool { return answerIn(c) })
		cancel()
		close(<-waits)
		if e := <-end; e.err != nil || e.res.StopReason != "end_turn" { // before ctx ended
			t.Errorf("Prompt = %+v, %v", e.res, e.err)
		}
		<-c.done
		w.gone()
	})
	t.Run("the agent does not read", func(t *testing.T) {
		w := newWatch(t)
		c := start(t, w, "ok")
		waits := expire(c)
		s := session(t, c)
		s2 := session(t, c)
		_, first := begin(t.Context(), s, script("outlive"))
		ctx, cancel := context.WithCancel(t.Context())
		_, end := begin(ctx, s2, script(strings.Repeat("x", 1<<20)))
		cancel()
		select {
		case over := <-waits:
			close(over)
			if e := <-end; !errors.Is(e.err, context.Canceled) {
				t.Errorf("Prompt = %v", e.err)
			}
		case e := <-end: // cancelled before it began
			if !errors.Is(e.err, context.Canceled) {
				t.Errorf("Prompt = %v", e.err)
			}
			_ = c.Close()
		}
		<-first
		w.gone()
	})
	t.Run("the agent answers", func(t *testing.T) {
		w := newWatch(t)
		c := start(t, w, "ok")
		s := session(t, c)
		ctx, cancel := context.WithCancel(t.Context())
		out, end := begin(ctx, s, script(say("a"), tool, "await session/cancel", say("b"),
			`answer {"stopReason":"cancelled","usage":{"n":1}}`, say("late"),
			`{"sessionUpdate":"tool_call_update","toolCallId":"1","status":"completed"}`))
		got := []ai.StreamChunk{<-out}
		cancel()
		for chunk := range out {
			got = append(got, chunk)
		}
		e := <-end
		if !errors.Is(e.err, context.Canceled) || errors.Is(e.err, ErrCrashed) || e.res.StopReason != "cancelled" || string(e.res.Usage) != `{"n":1}` {
			t.Errorf("Prompt = %+v, %v", e.res, e.err)
		}
		wantChunks(t, got, "a", "|", "+1:t:{}", "\n\nb", "-1:t:false:"+stopped)
		spinUntil(func() bool { return c.Ignored() == 2 })
		got, _, err := prompt(t.Context(), s,
			`{"sessionUpdate":"tool_call_update","toolCallId":"1","status":"completed"}`, say("next"), endTurn)
		if err != nil {
			t.Fatalf("the Conn is not usable: %v", err)
		}
		wantChunks(t, got, "next")
	})
	t.Run("the agent answers with an error", func(t *testing.T) {
		s := session(t, startIn(t, "ok"))
		ctx, cancel := context.WithCancel(t.Context())
		out, end := begin(ctx, s, script(say("a"), "await session/cancel", `error {"code":-32603,"message":"aborted"}`))
		<-out
		cancel()
		for range out {
		}
		e := <-end
		var rpcErr *RPCError
		if !errors.Is(e.err, context.Canceled) || !errors.As(e.err, &rpcErr) || rpcErr.Message != "aborted" {
			t.Errorf("Prompt = %v", e.err)
		}
		if _, _, err := prompt(t.Context(), s, endTurn); err != nil {
			t.Errorf("the Conn is not usable: %v", err)
		}
	})
	t.Run("ctx is over before", func(t *testing.T) {
		w := newWatch(t)
		c := start(t, w, "ok")
		s := session(t, c)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, _, err := prompt(ctx, s, endTurn); !errors.Is(err, context.Canceled) {
			t.Errorf("Prompt = %v", err)
		}
		_ = c.Close()
		for _, line := range w.gone() {
			if strings.Contains(line, "session/prompt") {
				t.Errorf("sent %s", line)
			}
		}
	})
}

// answerIn reports whether the answer to a request in flight has come.
func answerIn(c *Conn) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range c.asked {
		if p.answer != nil {
			return true
		}
	}
	return false
}

// The wait for the agent ends together with the answer: it complied, and
// lives on whichever of the two Prompt sees first.
func TestACPKitAnswerAtTheLastMoment(t *testing.T) {
	c := startIn(t, "ok")
	s := session(t, c)
	c.after = func(time.Duration) <-chan time.Time {
		buf := make([]byte, 1<<20)
		spinUntil(func() bool {
			stacks := string(buf[:runtime.Stack(buf, true)])
			return !strings.Contains(stacks, "(*Conn).cancelTurn") && !strings.Contains(stacks, "Prompt.func")
		})
		over := make(chan time.Time)
		close(over)
		return over
	}
	over, cancel := context.WithCancel(t.Context())
	cancel()
	for range 50 {
		_, res, err := prompt(&lateContext{Context: over}, s, "await session/cancel", `answer {"stopReason":"cancelled"}`)
		if !errors.Is(err, context.Canceled) || res.StopReason != "cancelled" {
			t.Fatalf("Prompt = %+v, %v", res, err)
		}
	}
	if _, _, err := prompt(t.Context(), s, endTurn); err != nil {
		t.Errorf("the agent was killed: %v", err)
	}
}

// lateContext ends right behind the first look at it.
type lateContext struct {
	context.Context
	looked atomic.Bool
}

func (c *lateContext) Err() error {
	if !c.looked.Swap(true) {
		return nil
	}
	return c.Context.Err()
}

// A cancel before its prompt would be lost, and one after the turn would end
// the next.
func TestACPKitCancelComesBehindItsPrompt(t *testing.T) {
	w := newWatch(t)
	c := start(t, w, "ok")
	s := session(t, c)
	over, cancel := context.WithCancel(t.Context())
	cancel()
	const turns = 50
	for range turns {
		if _, res, err := prompt(&lateContext{Context: over}, s, "await session/cancel", `answer {"stopReason":"cancelled"}`); !errors.Is(err, context.Canceled) || res.StopReason != "cancelled" {
			t.Fatalf("Prompt = %+v, %v", res, err)
		}
	}
	_ = c.Close()
	var order []string
	for _, line := range w.gone() {
		for _, method := range []string{"session/prompt", "session/cancel"} {
			if strings.Contains(line, `"method":"`+method+`"`) {
				order = append(order, method)
			}
		}
	}
	if len(order) != 2*turns {
		t.Fatalf("%d messages, want %d", len(order), 2*turns)
	}
	for i, method := range order {
		if want := []string{"session/prompt", "session/cancel"}[i%2]; method != want {
			t.Fatalf("message %d is %s, want %s", i, method, want)
		}
	}
}

// The consumer has not read a thing when the late update comes: the turn is
// still there, and does not take it.
func TestACPKitUpdateBehindTheAnswer(t *testing.T) {
	c := startIn(t, "ok")
	out, end := begin(t.Context(), session(t, c), script(say("a"), endTurn, say("late"), "exit 0"))
	<-c.done
	if n := c.Ignored(); n != 1 {
		t.Errorf("%d updates ignored, want the late one", n)
	}
	var got []ai.StreamChunk
	for chunk := range out {
		got = append(got, chunk)
	}
	if e := <-end; e.err != nil {
		t.Error(e.err)
	}
	wantChunks(t, got, "a")
}

// The agent answers while the cancel is stuck behind another session's prompt,
// which it does not read. Prompt does not return before the cancel is out or
// can never be: it would hit the session's next turn.
func TestACPKitPromptWaitsForItsCancel(t *testing.T) {
	w := newWatch(t)
	c := start(t, w, "ok")
	waits := expire(c)
	s, s2 := session(t, c), session(t, c)
	ctx, cancel := context.WithCancel(t.Context())
	out, end := begin(ctx, s, script(say("x"), "signal", endTurn, "outlive"))
	<-out
	_, end2 := begin(t.Context(), s2, script(strings.Repeat("x", 1<<20)))
	spinUntil(func() bool { return inFlight(c) == 2 }) // s2's prompt is being written, and stays so
	cancel()
	over := <-waits
	w.until("session/prompt")
	spinUntil(cancelWaitsToWrite) // or the answer comes first, and there is nothing to cancel
	if err := syscall.Kill(w.agent, syscall.SIGUSR1); err != nil {
		t.Fatal(err)
	}
	spinUntil(func() bool { return inFlight(c) == 1 }) // the answer is with s
	close(over)
	if e := <-end; !errors.Is(e.err, context.Canceled) || e.res.StopReason != "end_turn" {
		t.Errorf("Prompt = %+v, %v", e.res, e.err)
	}
	c.mu.Lock()
	reason := c.reason
	c.mu.Unlock()
	if reason == nil {
		t.Fatal("Prompt returned with its cancel under way")
	}
	if e := <-end2; !errors.Is(e.err, ErrCrashed) {
		t.Errorf("the other Prompt = %v", e.err)
	}
	w.gone()
}

// cancelWaitsToWrite reports a cancel that waits for the pipe to the agent. No
// test of this package runs beside another.
func cancelWaitsToWrite() bool {
	stacks := make([]byte, 1<<20)
	for g := range strings.SplitSeq(string(stacks[:runtime.Stack(stacks, true)]), "\n\n") {
		if strings.Contains(g, "(*Conn).cancelTurn(") && strings.Contains(g, "(*Mutex).Lock(") {
			return true
		}
	}
	return false
}

func TestACPKitBusy(t *testing.T) {
	c := startIn(t, "ok")
	s := session(t, c)
	out, end := begin(t.Context(), s, script(say("a"), say("b"), endTurn))
	first := <-out // the answer may be in, the consumer is not done
	if got, _, err := prompt(t.Context(), s, say("x"), endTurn); !errors.Is(err, ErrBusy) || got != nil {
		t.Errorf("a second Prompt = %q, %v", show(got), err)
	}
	wantChunks(t, []ai.StreamChunk{first, <-out}, "a", "b")
	if e := <-end; e.err != nil {
		t.Error(e.err)
	}
	if _, _, err := prompt(t.Context(), s, endTurn); err != nil {
		t.Errorf("the next Prompt = %v", err)
	}
}

func TestACPKitTwoSessions(t *testing.T) {
	c := startIn(t, "ok")
	one, two := session(t, c), session(t, c)
	to := func(id, text string) string {
		return fmt.Sprintf(`raw {"jsonrpc":"2.0","method":"session/update","params":{"sessionId":%q,"update":%s}}`, id, say(text))
	}
	out1, end1 := begin(t.Context(), one, script(say("a"), "await session/prompt",
		to("s2", "1"), to("s", "b"), to("s2", "2"), to("s", "c"),
		`raw {"jsonrpc":"2.0","id":5,"result":{"stopReason":"refusal"}}`, to("s", "d"), endTurn))
	got := []ai.StreamChunk{<-out1}
	out2, end2 := begin(t.Context(), two, script("the script of the first says it all"))
	var got2 []ai.StreamChunk
	for out1 != nil || out2 != nil {
		select {
		case chunk, open := <-out1:
			if !open {
				out1 = nil
				continue
			}
			got = append(got, chunk)
		case chunk, open := <-out2:
			if !open {
				out2 = nil
				continue
			}
			got2 = append(got2, chunk)
		}
	}
	wantChunks(t, got, "a", "b", "c", "d")
	wantChunks(t, got2, "1", "2")
	if e := <-end1; e.err != nil || e.res.StopReason != "end_turn" {
		t.Errorf("one = %+v, %v", e.res, e.err)
	}
	if e := <-end2; e.err != nil || e.res.StopReason != "refusal" {
		t.Errorf("two = %+v, %v", e.res, e.err)
	}
}

func TestACPKitPromptBlocks(t *testing.T) {
	image := ContentBlock{Data: []byte("img"), MIMEType: "image/png"}
	pdf := ContentBlock{Data: []byte("pdf"), MIMEType: "application/pdf", URI: "file:///a.pdf"}
	note := ContentBlock{Text: "note", URI: "file:///a.md"}
	shot := ContentBlock{Data: []byte("img"), MIMEType: "image/png", URI: "file:///a.png"}
	t.Run("sent", func(t *testing.T) {
		w := newWatch(t)
		out, end := begin(t.Context(), session(t, start(t, w, "ok")), append(script(endTurn), image, pdf, note, shot))
		for range out {
		}
		if e := <-end; e.err != nil {
			t.Fatal(e.err)
		}
		line := w.until("session/prompt")
		for _, want := range []string{
			`{"data":"aW1n","mimeType":"image/png","type":"image"}`,
			`{"resource":{"blob":"cGRm","mimeType":"application/pdf","uri":"file:///a.pdf"},"type":"resource"}`,
			`{"resource":{"blob":"aW1n","mimeType":"image/png","uri":"file:///a.png"},"type":"resource"}`,
			`{"resource":{"text":"note","uri":"file:///a.md"},"type":"resource"}`,
		} {
			if !strings.Contains(line, want) {
				t.Errorf("prompt %s lacks %s", line, want)
			}
		}
	})
	for name, tc := range map[string]struct {
		scenario string
		block    ContentBlock
		category providers.ErrorCategory
	}{
		"image not offered":      {"noimage", image, providers.Capability},
		"file not offered":       {"nofiles", pdf, providers.Capability},
		"image file not offered": {"nofiles", shot, providers.Capability},
		"text file not offered":  {"nofiles", note, providers.Capability},
		"data that is no image":  {"ok", ContentBlock{Data: []byte("x"), MIMEType: "audio/wav"}, providers.Capability},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWatch(t)
			c := start(t, w, tc.scenario)
			s := session(t, c)
			out, end := begin(t.Context(), s, append(script(endTurn), tc.block))
			for range out {
			}
			wantCategory(t, (<-end).err, tc.category)
			if _, _, err := prompt(t.Context(), s, endTurn); err != nil { // not busy
				t.Error(err)
			}
			_ = c.Close()
			sent := 0
			for _, line := range w.gone() {
				if strings.Contains(line, "session/prompt") {
					sent++
				}
			}
			if sent != 1 {
				t.Errorf("%d prompts sent, want only the second", sent)
			}
		})
	}
}

func TestACPKitPromptLeavesNoGoroutine(t *testing.T) {
	w := newWatch(t)
	c := start(t, w, "ok")
	waits := expire(c)
	s := session(t, c)
	if _, _, err := prompt(t.Context(), s, say("a"), endTurn); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	_, end := begin(ctx, s, script(say("a"), say("b"), "await never"))
	spinUntil(func() bool { return queued(c, "s") == 1 })
	cancel()
	close(<-waits)
	close(<-waits)
	<-end
	w.gone()
	buf := make([]byte, 1<<20)
	spinUntil(func() bool {
		stacks := string(buf[:runtime.Stack(buf, true)])
		return !strings.Contains(stacks, "acp-go-sdk") && !strings.Contains(stacks, "acpkit.(*")
	})
}

// Watch hears of the steps in the order they came, each ahead of its chunks,
// and of none that the kit makes up at the end.
func TestACPKitWatch(t *testing.T) {
	s := session(t, startIn(t, "ok"))
	var got []string
	s.Watch = func(st Step) { got = append(got, fmt.Sprintf("%d %s%s", st.Kind, st.ID, st.Usage)) }
	const usage = `{"sessionUpdate":"usage_update","used":1,"size":2,"_meta":{"x":1}}`
	call := func(id, status string) string {
		return fmt.Sprintf(`{"sessionUpdate":"tool_call_update","toolCallId":%q,"status":%q}`, id, status)
	}
	announce := func(id string) string {
		return fmt.Sprintf(`{"sessionUpdate":"tool_call","toolCallId":%q,"title":"t","status":"pending"}`, id)
	}
	_, _, err := prompt(t.Context(), s, usage,
		`{"sessionUpdate":"agent_thought_chunk","messageId":"m1:reasoning:0","content":{"type":"text","text":"x"}}`,
		say("a"), usage, announce("1"), announce("2"),
		call("1", "in_progress"), call("1", "in_progress"), call("1", "completed"), call("1", "completed"),
		`{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":""}}`, endTurn)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"4 " + usage, "0 m1:reasoning:0", "0 m1", "4 " + usage, "1 1", "1 2", "2 1", "3 1", "0 "}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("steps = %q, want %q", got, want)
	}
}
