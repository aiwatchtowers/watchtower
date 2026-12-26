package acpkit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"watchtower/internal/ai"
)

type gateFunc func(ctx context.Context, req PermissionRequest) (bool, error)

func (f gateFunc) Decide(ctx context.Context, req PermissionRequest) (bool, error) {
	return f(ctx, req)
}

func allowAll(context.Context, PermissionRequest) (bool, error) { return true, nil }

// notAsked is a gate that would allow what it must not hear of.
func notAsked(t *testing.T) gateFunc {
	return func(_ context.Context, req PermissionRequest) (bool, error) {
		t.Errorf("the gate was asked about %+v", req)
		return true, nil
	}
}

func startGated(t *testing.T, w *watch, gate PermissionGate) *Conn {
	t.Helper()
	s := w.spec("ok")
	s.Gate = gate
	c, err := Start(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

const (
	usual    = `[{"optionId":"always","kind":"allow_always","name":"a"},{"optionId":"never","kind":"reject_always","name":"n"},{"optionId":"no","kind":"reject_once","name":"r"},{"optionId":"yes","kind":"allow_once","name":"o"}]`
	allowed  = `"result":{"outcome":{"optionId":"yes","outcome":"selected"}}`
	rejected = `"result":{"outcome":{"optionId":"no","outcome":"selected"}}`
	canceled = `"result":{"outcome":{"outcome":"cancelled"}}`
)

// ask is the agent's permission request id with these params.
func ask(id int, params string) string {
	return fmt.Sprintf(`raw {"jsonrpc":"2.0","id":%d,"method":"session/request_permission","params":%s}`, id, params)
}

func askAbout(id int, session, call string) string {
	return ask(id, fmt.Sprintf(`{"sessionId":%q,"toolCall":{"toolCallId":%q,"name":"t"},"options":%s}`, session, call, usual))
}

func answered(id int) string { return fmt.Sprintf(`await "id":%d`, id) }

// wantAnswer reads on to the host's answer to request id.
func wantAnswer(t *testing.T, w *watch, id int, want string) {
	t.Helper()
	if line := w.until(fmt.Sprintf(`"id":%d`, id)); !strings.Contains(line, want) {
		t.Errorf("answer %s, want %s", line, want)
	}
}

func TestACPKitPermissionNoGateRejects(t *testing.T) {
	w := newWatch(t)
	c := startGated(t, w, nil)
	got, _, err := prompt(t.Context(), session(t, c), askAbout(903, "s", "1"), answered(903), endTurn)
	if err != nil {
		t.Fatal(err)
	}
	wantAnswer(t, w, 903, rejected)
	wantChunks(t, got, "|", "+1:t:{}", "-1:t:false:"+noResult)
}

// The whole of the captured exchange: the gate sees the request as it was
// sent, the turn is over with the rejection, and that is no error.
func TestACPKitPermissionOnCapture(t *testing.T) {
	const (
		file = "L0-9-acp-request-permission.jsonl"
		call = "chatcmpl-tool-b36584107883ce19"
		args = `{"command":"touch l0-permission-probe.txt","workdir":"$SCRATCH/work"}`
	)
	for option, allow := range map[string]bool{"once": true, "reject": false} {
		t.Run(option, func(t *testing.T) {
			w := newWatch(t)
			var asked []PermissionRequest
			c := startGated(t, w, gateFunc(func(_ context.Context, req PermissionRequest) (bool, error) {
				asked = append(asked, req)
				return allow, nil
			}))
			steps := captured(t, file, 1)
			for i := range steps {
				steps[i] = strings.ReplaceAll(steps[i], "ses_0000000000000000000000000", "s")
			}
			got, res, err := prompt(t.Context(), session(t, c), steps...)
			if err != nil || res.StopReason != "cancelled" {
				t.Errorf("Prompt = %+v, %v", res, err)
			}
			wantAnswer(t, w, 0, `"result":{"outcome":{"optionId":"`+option+`","outcome":"selected"}}`)
			want := []PermissionRequest{{SessionID: "s", ToolCallID: call, Name: "shell", Title: "touch l0-permission-probe.txt",
				Kind: "execute", RawInput: json.RawMessage(args), Locations: []Location{{Path: "$SCRATCH/work"}}}}
			if len(asked) != 1 || !strings.Contains(strings.Join(steps, ""), `"toolCall":`+string(asked[0].ToolCall)) {
				t.Fatalf("asked about %+v", asked)
			}
			want[0].ToolCall = asked[0].ToolCall
			if !reflect.DeepEqual(asked, want) {
				t.Errorf("asked about %+v, want %+v", asked, want)
			}
			wantChunks(t, got, "|", "+"+call+":shell:"+args, "-"+call+":shell:false:The user declined this tool call")
		})
	}
}

// Whatever the agent offers, nothing but allow_once allows, and nothing that
// stays behind rejects.
func TestACPKitPermissionOptions(t *testing.T) {
	yes := gateFunc(allowAll)
	no := gateFunc(func(context.Context, PermissionRequest) (bool, error) { return false, nil })
	const (
		once   = `{"optionId":"yes","kind":"allow_once","name":"o"}`
		always = `{"optionId":"always","kind":"allow_always","name":"a"}`
		reject = `{"optionId":"no","kind":"reject_once","name":"r"}`
		never  = `{"optionId":"never","kind":"reject_always","name":"n"}`
	)
	for name, tc := range map[string]struct {
		gate    PermissionGate
		options string
		want    string
	}{
		"allow":                             {yes, usual, allowed},
		"reject":                            {no, usual, rejected},
		"allow without allow_once":          {notAsked(t), "[" + always + "," + reject + "]", rejected},
		"allow with allow_always alone":     {notAsked(t), "[" + always + "," + never + "]", canceled},
		"reject without reject_once":        {no, "[" + always + "," + never + "," + once + "]", canceled},
		"no options":                        {notAsked(t), "[]", canceled},
		"options of another type":           {notAsked(t), `"yes"`, canceled},
		"an allow_once without an id":       {notAsked(t), `[{"kind":"allow_once","name":"o"},` + reject + "]", rejected},
		"an allow_once with an odd id":      {notAsked(t), `[{"optionId":7,"kind":"allow_once"},` + reject + "]", rejected},
		"an id of allow_once and of always": {notAsked(t), `[` + once + `,{"optionId":"yes","kind":"allow_always","name":"a"},` + reject + "]", rejected},
		"an id of reject_once and of allow": {no, `[` + once + `,{"optionId":"yes","kind":"reject_once","name":"r"}]`, canceled},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWatch(t)
			c := startGated(t, w, tc.gate)
			_, _, err := prompt(t.Context(), session(t, c),
				ask(903, `{"sessionId":"s","toolCall":{"toolCallId":"1"},"options":`+tc.options+`}`), answered(903), endTurn)
			if err != nil {
				t.Fatal(err)
			}
			wantAnswer(t, w, 903, tc.want)
		})
	}
}

// A request the kit cannot place or read is rejected and the gate, which
// would allow it, does not hear of it.
func TestACPKitPermissionDoubtRejects(t *testing.T) {
	for name, tc := range map[string]struct{ params, want string }{
		"no params":          {`null`, canceled},
		"other params":       {`["s"]`, canceled},
		"no tool call":       {`{"sessionId":"s","options":` + usual + `}`, rejected},
		"no tool call id":    {`{"sessionId":"s","toolCall":{"name":"t"},"options":` + usual + `}`, rejected},
		"an odd tool call":   {`{"sessionId":"s","toolCall":"1","options":` + usual + `}`, rejected},
		"an odd name":        {`{"sessionId":"s","toolCall":{"toolCallId":"1","name":7},"options":` + usual + `}`, rejected},
		"an odd location":    {`{"sessionId":"s","toolCall":{"toolCallId":"1","locations":["/x"]},"options":` + usual + `}`, rejected},
		"no session":         {`{"toolCall":{"toolCallId":"1"},"options":` + usual + `}`, rejected},
		"an unknown session": {`{"sessionId":"x","toolCall":{"toolCallId":"1"},"options":` + usual + `}`, rejected},
		"an idle session":    {`{"sessionId":"s2","toolCall":{"toolCallId":"1"},"options":` + usual + `}`, rejected},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWatch(t)
			c := startGated(t, w, notAsked(t))
			s := session(t, c)
			session(t, c) // s2
			got, _, err := prompt(t.Context(), s, ask(903, tc.params), answered(903), endTurn)
			if err != nil {
				t.Fatal(err)
			}
			wantAnswer(t, w, 903, tc.want)
			wantChunks(t, got)
		})
	}
	t.Run("behind the turn's answer", func(t *testing.T) {
		w := newWatch(t)
		c := startGated(t, w, notAsked(t))
		out, end := begin(t.Context(), session(t, c), script(say("a"), endTurn, askAbout(903, "s", "1"), answered(903)))
		wantAnswer(t, w, 903, rejected) // Prompt still runs: nobody has read "a"
		<-out
		if e := <-end; e.err != nil {
			t.Error(e.err)
		}
	})
	// An answer to it could be taken for the answer to another request.
	for name, step := range map[string]string{
		"the id of an open request": `raw {"jsonrpc":"2.0","id":903.0,"method":"fs/read_text_file","params":{}}`,
		"an id that is none":        `raw {"jsonrpc":"2.0","id":{"n":1},"method":"session/request_permission","params":{}}`,
	} {
		t.Run(name, func(t *testing.T) {
			w := newWatch(t)
			c := startGated(t, w, gateFunc(func(ctx context.Context, _ PermissionRequest) (bool, error) {
				<-ctx.Done()
				return true, nil
			}))
			_, _, err := prompt(t.Context(), session(t, c), askAbout(903, "s", "1"), step, "outlive")
			if !errors.Is(err, ErrCrashed) {
				t.Errorf("Prompt = %v", err)
			}
			w.gone()
		})
	}
}

// logged is what the test logs while f runs.
func logged(t *testing.T, f func()) string {
	t.Helper()
	var b bytes.Buffer
	log.SetOutput(&b)
	defer log.SetOutput(os.Stderr)
	f()
	return b.String()
}

func TestACPKitPermissionGateFails(t *testing.T) {
	for name, gate := range map[string]gateFunc{
		// Its own window, not that of the turn.
		"timeout": func(context.Context, PermissionRequest) (bool, error) { return true, context.DeadlineExceeded },
		"error": func(_ context.Context, req PermissionRequest) (bool, error) {
			return true, fmt.Errorf("cannot judge %s with %s", req.RawInput, secret)
		},
		"panic": func(_ context.Context, req PermissionRequest) (bool, error) { panic(string(req.RawInput) + secret) },
		"exit": func(context.Context, PermissionRequest) (bool, error) {
			runtime.Goexit()
			return true, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWatch(t)
			c := startGated(t, w, gate)
			s := session(t, c)
			text := logged(t, func() {
				_, res, err := prompt(t.Context(), s, ask(903, `{"sessionId":"s","toolCall":{"toolCallId":"1","rawInput":{"c":"private"}},"options":`+usual+`}`), answered(903), endTurn)
				if err != nil || res.StopReason != "end_turn" {
					t.Errorf("Prompt = %+v, %v", res, err)
				}
			})
			wantAnswer(t, w, 903, rejected)
			if !strings.Contains(text, "permission gate") || strings.Contains(text, "private") || strings.Contains(text, "s3cret") {
				t.Errorf("logged %q", text)
			}
		})
	}
}

// pendingGate waits for the end of its ctx, and allows then.
func pendingGate() (gate gateFunc, asked, ended chan string) {
	asked, ended = make(chan string, 8), make(chan string, 8)
	return func(ctx context.Context, req PermissionRequest) (bool, error) {
		asked <- req.ToolCallID
		<-ctx.Done()
		ended <- req.ToolCallID
		return true, nil
	}, asked, ended
}

// signalled is prompt with a request in the first step and "signal" in the
// second: the agent goes on once the gate was asked.
func signalled(t *testing.T, w *watch, s *Session, asked <-chan string, steps ...string) (Result, error) {
	t.Helper()
	out, end := begin(t.Context(), s, script(steps...))
	<-asked
	w.until("session/prompt")
	if err := syscall.Kill(w.agent, syscall.SIGUSR1); err != nil {
		t.Fatal(err)
	}
	for range out {
	}
	e := <-end
	return e.res, e.err
}

// Every end of the turn ends the gate's ctx, and what the gate says then is
// no allow.
func TestACPKitPermissionEndsWithTheTurn(t *testing.T) {
	t.Run("the end of ctx", func(t *testing.T) {
		w := newWatch(t)
		gate, asked, ended := pendingGate()
		c := startGated(t, w, gate)
		s := session(t, c)
		// The agent knows that the turn is over before it reads the outcome:
		// the other way round it would go on with the next tool.
		for i := range 50 {
			ctx, cancel := context.WithCancel(t.Context())
			out, end := begin(ctx, s, script(askAbout(903+i, "s", "1"), "await session/cancel", answered(903+i), `answer {"stopReason":"cancelled"}`))
			<-asked
			cancel()
			for range out {
			}
			if e := <-end; !errors.Is(e.err, context.Canceled) || e.res.StopReason != "cancelled" {
				t.Fatalf("Prompt = %+v, %v", e.res, e.err)
			}
			<-ended
			wantCanceled(t, w, 903+i)
		}
	})
	t.Run("ctx is over when the request comes", func(t *testing.T) {
		w := newWatch(t)
		c := startGated(t, w, notAsked(t))
		ctx, cancel := context.WithCancel(t.Context())
		out, end := begin(ctx, session(t, c), script(say("a"), "await session/cancel", askAbout(903, "s", "1"), answered(903), `answer {"stopReason":"cancelled"}`))
		<-out
		cancel()
		for range out {
		}
		if e := <-end; !errors.Is(e.err, context.Canceled) {
			t.Errorf("Prompt = %v", e.err)
		}
		wantAnswer(t, w, 903, canceled)
	})
	t.Run("the agent's answer", func(t *testing.T) {
		w := newWatch(t)
		gate, asked, ended := pendingGate()
		c := startGated(t, w, gate)
		s := session(t, c)
		out, end := begin(t.Context(), s, script(askAbout(903, "s", "1"), "signal", endTurn, answered(903)))
		<-asked
		w.until("session/prompt")
		if err := syscall.Kill(w.agent, syscall.SIGUSR1); err != nil {
			t.Fatal(err)
		}
		<-ended // Prompt still runs: nobody has read the call's start
		for range out {
		}
		if e := <-end; e.err != nil || e.res.StopReason != "end_turn" {
			t.Errorf("Prompt = %+v, %v", e.res, e.err)
		}
		wantAnswer(t, w, 903, canceled)
		if _, _, err := prompt(t.Context(), s, endTurn); err != nil {
			t.Errorf("the next Prompt = %v", err)
		}
	})
	t.Run("the agent takes it back", func(t *testing.T) {
		w := newWatch(t)
		gate, asked, ended := pendingGate()
		c := startGated(t, w, gate)
		_, err := signalled(t, w, session(t, c), asked, askAbout(903, "s", "1"), "signal",
			`raw {"jsonrpc":"2.0","method":"$/cancel_request","params":{"requestId":903}}`, answered(903), endTurn)
		if err != nil {
			t.Error(err)
		}
		<-ended
		wantAnswer(t, w, 903, canceled)
	})
	t.Run("the agent's exit", func(t *testing.T) {
		w := newWatch(t)
		gate, asked, ended := pendingGate()
		c := startGated(t, w, gate)
		if _, err := signalled(t, w, session(t, c), asked, askAbout(903, "s", "1"), "signal", "exit 3"); !errors.Is(err, ErrCrashed) {
			t.Errorf("Prompt = %v", err)
		}
		<-ended
		w.gone()
	})
}

// An answer can wait long for its place in the agent's stdin. When ctx ends
// meanwhile it is a cancelled one, and the agent hears of the end first.
func TestACPKitPermissionAnswerComesTooLate(t *testing.T) {
	for name, allow := range map[string]bool{"allow": true, "reject": false} {
		t.Run(name, func(t *testing.T) {
			w := newWatch(t)
			asked, decide := make(chan struct{}), make(chan struct{})
			c := startGated(t, w, gateFunc(func(context.Context, PermissionRequest) (bool, error) {
				close(asked)
				<-decide
				return allow, nil
			}))
			expire(c)
			s, s2 := session(t, c), session(t, c)
			ctx, cancel := context.WithCancel(t.Context())
			out, end := begin(ctx, s, script(askAbout(903, "s", "1"), "signal", answered(903), "outlive"))
			<-asked
			_, end2 := begin(t.Context(), s2, script(strings.Repeat("x", 1<<20))) // fills the pipe
			spinUntil(func() bool { return inFlight(c) == 2 })
			close(decide)
			buf := make([]byte, 1<<20)
			spinUntil(func() bool { // the answer is behind that prompt
				for stack := range strings.SplitSeq(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
					if strings.Contains(stack, "sync.(*Mutex)") && strings.Contains(stack, "(*Conn).reply") {
						return true
					}
				}
				return false
			})
			cancel()
			if w.until("session/prompt"); syscall.Kill(w.agent, syscall.SIGUSR1) != nil {
				t.Fatal("no agent")
			}
			wantCanceled(t, w, 903)
			_ = c.Close()
			for range out {
			}
			<-end
			<-end2
		})
	}
}

// wantCanceled reads on to the host's answer to request id, and wants
// session/cancel once before it.
func wantCanceled(t *testing.T, w *watch, id int) {
	t.Helper()
	told := 0
	for line := range w.lines {
		w.note(line)
		if strings.Contains(line, `"method":"session/cancel"`) {
			told++
		}
		if strings.Contains(line, fmt.Sprintf(`"id":%d`, id)) {
			if told != 1 || !strings.Contains(line, canceled) {
				t.Errorf("answer %s, %d times session/cancel before it", line, told)
			}
			return
		}
	}
	t.Fatalf("no answer to %d", id)
}

// The host closes the chat while the gate waits, and the gate does not mind
// its ctx: nobody waits for it, and nothing but its own goroutine stays.
func TestACPKitPermissionHostCloses(t *testing.T) {
	for name, stubborn := range map[string]bool{"the gate leaves": false, "the gate stays": true} {
		t.Run(name, func(t *testing.T) {
			w := newWatch(t)
			asked, release, left := make(chan struct{}), make(chan struct{}), make(chan struct{})
			c := startGated(t, w, gateFunc(func(ctx context.Context, _ PermissionRequest) (bool, error) {
				defer close(left)
				close(asked)
				<-ctx.Done()
				if stubborn {
					<-release
				}
				return true, nil
			}))
			out, end := begin(t.Context(), session(t, c), script(askAbout(903, "s", "1"), "await never"))
			<-asked
			kill := c.signalGroup
			c.signalGroup = func(pid int) {
				if !stubborn {
					<-left // Close itself ends the gate's ctx, not the agent's exit
				}
				kill(pid)
			}
			_ = c.Close()
			var got []ai.StreamChunk
			for chunk := range out {
				got = append(got, chunk)
			}
			if e := <-end; !errors.Is(e.err, ErrClosed) {
				t.Errorf("Prompt = %v", e.err)
			}
			wantChunks(t, got, "|", "+1:t:{}", "-1:t:false:"+noResult)
			for _, line := range w.gone() {
				if strings.Contains(line, `"optionId":"yes"`) {
					t.Errorf("sent %s", line)
				}
			}
			noGoroutine(t, "acp-go-sdk")
			close(release)
			<-left
			noGoroutine(t, "acpkit.(*")
		})
	}
}

// noGoroutine waits until none has what in its stack; a leak runs into
// -timeout.
func noGoroutine(t *testing.T, what string) {
	t.Helper()
	buf := make([]byte, 1<<20)
	spinUntil(func() bool { return !strings.Contains(string(buf[:runtime.Stack(buf, true)]), what) })
}

// The gate is asked once about a call; a second request for it while the
// first is open is rejected, because it may say something else. Once the
// first is answered the next one is a new question.
func TestACPKitPermissionDuplicate(t *testing.T) {
	w := newWatch(t)
	var asked atomic.Int32
	decide := make(chan bool)
	c := startGated(t, w, gateFunc(func(context.Context, PermissionRequest) (bool, error) {
		asked.Add(1)
		return <-decide, nil
	}))
	out, end := begin(t.Context(), session(t, c), script(askAbout(903, "s", "1"), askAbout(904, "s", "1"), answered(904), answered(903),
		askAbout(905, "s", "1"), answered(905), endTurn))
	var got []ai.StreamChunk
	read := make(chan struct{})
	go func() {
		defer close(read)
		for chunk := range out {
			got = append(got, chunk)
		}
	}()
	wantAnswer(t, w, 904, rejected)
	decide <- true
	wantAnswer(t, w, 903, allowed)
	decide <- false
	wantAnswer(t, w, 905, rejected)
	if e := <-end; e.err != nil {
		t.Error(e.err)
	}
	<-read
	if n := asked.Load(); n != 2 {
		t.Errorf("the gate was asked %d times, want 2", n)
	}
	wantChunks(t, got, "|", "+1:t:{}", "-1:t:false:"+noResult)
}

// Two calls of one session and one of another, with the same id, wait at
// once: each gets its own answer, and nothing else waits with them.
func TestACPKitPermissionsApart(t *testing.T) {
	w := newWatch(t)
	asked := make(chan string, 3)
	decide := map[string]chan bool{"s/1": make(chan bool), "s/2": make(chan bool), "s2/1": make(chan bool)}
	c := startGated(t, w, gateFunc(func(_ context.Context, req PermissionRequest) (bool, error) {
		key := req.SessionID + "/" + req.ToolCallID
		asked <- key
		return <-decide[key], nil
	}))
	one, two := session(t, c), session(t, c)
	out, end := begin(t.Context(), one, script(askAbout(903, "s", "1"), askAbout(904, "s", "2"), say("on"),
		"await session/prompt", askAbout(905, "s2", "1"), answered(905), `raw {"jsonrpc":"2.0","id":5,"result":{"stopReason":"refusal"}}`,
		answered(904), answered(903), endTurn))
	got := []ai.StreamChunk{<-out, <-out, <-out, <-out, <-out}
	wantChunks(t, got, "|", "+1:t:{}", "|", "+2:t:{}", "on")
	out2, end2 := begin(t.Context(), two, script("the script of the first says it all"))
	for range decide {
		<-asked
	}
	go func() {
		for range out2 {
		}
	}()
	decide["s2/1"] <- true
	wantAnswer(t, w, 905, allowed)
	if e := <-end2; e.err != nil || e.res.StopReason != "refusal" {
		t.Errorf("two = %+v, %v", e.res, e.err)
	}
	decide["s/2"] <- false
	wantAnswer(t, w, 904, rejected)
	decide["s/1"] <- true
	wantAnswer(t, w, 903, allowed)
	for range out {
	}
	if e := <-end; e.err != nil {
		t.Error(e.err)
	}
}

func TestACPKitNewSessionWhileAGateWaits(t *testing.T) {
	gate, asked, _ := pendingGate()
	c := startGated(t, newWatch(t), gate)
	s := session(t, c)
	out, end := begin(t.Context(), s, script(askAbout(903, "s", "1"), "await session/new", `raw {"jsonrpc":"2.0","id":4,"result":{"sessionId":"x"}}`, "await never"))
	<-asked
	if got := session(t, c); got.ID != "x" {
		t.Errorf("session %q", got.ID)
	}
	_ = c.Close()
	for range out {
	}
	<-end
}

// A call that stays "pending" while its request is open starts with the
// input of the request, and only once.
func TestACPKitPermissionStartsTheCall(t *testing.T) {
	const pending = `{"sessionUpdate":"tool_call","toolCallId":"1","name":"shell","title":"shell","status":"pending","rawInput":{}}`
	request := ask(903, `{"sessionId":"s","toolCall":{"toolCallId":"1","title":"ls","status":"pending","rawInput":{"c":"<ls>"}},"options":`+usual+`}`)
	w := newWatch(t)
	c := startGated(t, w, gateFunc(allowAll))
	got, _, err := prompt(t.Context(), session(t, c), pending, say("a"), request, answered(903), say("b"),
		`{"sessionUpdate":"tool_call_update","toolCallId":"1","status":"in_progress","rawInput":{"c":"ls"}}`,
		`{"sessionUpdate":"tool_call_update","toolCallId":"1","status":"completed","rawOutput":"x"}`, endTurn)
	if err != nil {
		t.Fatal(err)
	}
	wantAnswer(t, w, 903, allowed)
	wantChunks(t, got, "a", "|", `+1:shell:{"c":"<ls>"}`, "\n\nb", "-1:shell:true:x")
}

// An edit comes with its diff in the content, which has no field of its own:
// the gate gets the call as it was sent.
func TestACPKitPermissionOfAnEdit(t *testing.T) {
	const call = `{"toolCallId":"1","title":"notes.txt","kind":"edit","status":"pending","locations":[{"path":"notes.txt","line":3}],` +
		`"content":[{"type":"diff","path":"notes.txt","oldText":"a < b","newText":"a > b"}]}`
	w := newWatch(t)
	var got PermissionRequest
	c := startGated(t, w, gateFunc(func(_ context.Context, req PermissionRequest) (bool, error) {
		got = req
		return true, nil
	}))
	if _, _, err := prompt(t.Context(), session(t, c), ask(903, `{"sessionId":"s","toolCall":`+call+`,"options":`+usual+`}`), answered(903), endTurn); err != nil {
		t.Fatal(err)
	}
	wantAnswer(t, w, 903, allowed)
	line := 3
	want := PermissionRequest{SessionID: "s", ToolCallID: "1", Title: "notes.txt", Kind: "edit",
		Locations: []Location{{Path: "notes.txt", Line: &line}}, ToolCall: json.RawMessage(call)}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("asked about %+v, want %+v", got, want)
	}
}

// What the agent leaves open is bounded, by number and by size, in a turn and
// outside of one, and with it what a turn has unread.
func TestACPKitPermissionTooMuchOpen(t *testing.T) {
	// The agent is gone, or its turn got to the end.
	over := func(c *Conn) {
		spinUntil(func() bool {
			c.mu.Lock()
			defer c.mu.Unlock()
			t := c.turns["s"]
			return isClosed(c.done) || t == nil || !t.open
		})
	}
	big := strings.Repeat("x", 600)
	bigAsk := func(id int, session string) string {
		return ask(id, fmt.Sprintf(`{"sessionId":%q,"toolCall":{"toolCallId":"%d","rawInput":%q},"options":%s}`, session, id, big, usual))
	}
	for name, tc := range map[string]struct {
		open, bytes int
		steps       []string
		want        string
	}{
		"number":          {2, 1 << 20, []string{askAbout(1, "s", "1"), askAbout(2, "s", "2"), askAbout(3, "s", "3")}, "2 requests"},
		"number, no turn": {2, 1 << 20, []string{askAbout(1, "x", "1"), `raw {"jsonrpc":"2.0","id":2,"method":"fs/read_text_file"}`, askAbout(3, "x", "3")}, "2 requests"},
		// A line is some 1000 bytes, the start of its call and an update 700.
		// Prompt has taken the first update.
		"size, no turn":       {9, 1500, []string{bigAsk(1, "x"), bigAsk(2, "x")}, "1500 bytes"},
		"size with a start":   {9, 1500, []string{bigAsk(1, "s")}, "1500 bytes"},
		"size with an update": {9, 2000, []string{say(big), say(big), bigAsk(1, "s")}, "2000 bytes"},
		// Each is under the limit alone. Prompt has taken one of three updates
		// at most, so two are unread: 1400 bytes and the 1000 of the line.
		"size across sessions": {9, 2300, []string{say(big), say(big), say(big), bigAsk(1, "x")}, "2300 bytes"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWatch(t)
			gate, _, _ := pendingGate()
			c := startGated(t, w, gate)
			s := session(t, c)
			c.mu.Lock()
			c.maxOpen, c.maxUnread = tc.open, tc.bytes
			c.mu.Unlock()
			out, end := begin(t.Context(), s, script(append([]string{"signal"}, append(tc.steps, endTurn)...)...))
			w.until("session/prompt")
			c.writing.Lock() // no answer leaves
			if err := syscall.Kill(w.agent, syscall.SIGUSR1); err != nil {
				t.Fatal(err)
			}
			over(c)
			c.writing.Unlock()
			for range out {
			}
			e := <-end
			if !errors.Is(e.err, ErrCrashed) {
				t.Fatalf("Prompt = %v", e.err)
			}
			wantText(t, e.err, tc.want)
		})
	}
	// The gate has answered: only the starts nobody reads are left.
	t.Run("starts alone", func(t *testing.T) {
		w := newWatch(t)
		c := startGated(t, w, gateFunc(allowAll))
		s := session(t, c)
		c.mu.Lock()
		c.maxUnread = 3000
		c.mu.Unlock()
		var steps []string
		for id := 1; id < 9; id++ {
			steps = append(steps, bigAsk(id, "s"), answered(id))
		}
		out, end := begin(t.Context(), s, script(append(steps, endTurn)...))
		w.until("session/prompt")
		over(c)
		for range out {
		}
		e := <-end
		if !errors.Is(e.err, ErrCrashed) {
			t.Fatalf("Prompt = %v", e.err)
		}
		wantText(t, e.err, "3000 bytes")
	})
	t.Run("an answer makes room", func(t *testing.T) {
		w := newWatch(t)
		c := startGated(t, w, gateFunc(allowAll))
		s := session(t, c)
		c.mu.Lock()
		c.maxOpen, c.maxUnread = 1, 1500
		c.mu.Unlock()
		var steps []string
		for id := 1; id < 9; id++ {
			steps = append(steps, bigAsk(id, "x"), answered(id))
		}
		if _, _, err := prompt(t.Context(), s, append(steps, endTurn)...); err != nil {
			t.Error(err)
		}
	})
}

// Nobody judges a request that is rejected outright, so its input is not kept
// while its answer waits for a full pipe.
func TestACPKitPermissionRejectedKeepsNoInput(t *testing.T) {
	for name, tc := range map[string]struct {
		gate    PermissionGate
		session string
	}{"no gate": {nil, "s"}, "no turn": {notAsked(t), "x"}} {
		t.Run(name, func(t *testing.T) {
			w := newWatch(t)
			c := startGated(t, w, tc.gate)
			out, end := begin(t.Context(), session(t, c), script("signal",
				ask(903, `{"sessionId":"`+tc.session+`","toolCall":{"toolCallId":"1","title":"t","rawInput":{"c":"x"}},"options":`+usual+`}`), answered(903), endTurn))
			w.until("session/prompt")
			c.writing.Lock()
			if err := syscall.Kill(w.agent, syscall.SIGUSR1); err != nil {
				t.Fatal(err)
			}
			open := func() *permission {
				c.mu.Lock()
				defer c.mu.Unlock()
				return c.open[idKey("903")]
			}
			spinUntil(func() bool { return open() != nil })
			if want := (PermissionRequest{SessionID: tc.session, ToolCallID: "1"}); !reflect.DeepEqual(open().req, want) {
				t.Errorf("kept %+v", open().req)
			}
			c.writing.Unlock()
			for range out {
			}
			if e := <-end; e.err != nil {
				t.Error(e.err)
			}
			wantAnswer(t, w, 903, rejected)
		})
	}
}

// "903e0" and 903 are (the number has that key) two requests: each has its own answer, and the agent
// takes back the one it names.
func TestACPKitPermissionStringID(t *testing.T) {
	w := newWatch(t)
	asked, decide, ended := make(chan bool), make(chan bool), make(chan string, 1)
	c := startGated(t, w, gateFunc(func(ctx context.Context, req PermissionRequest) (bool, error) {
		asked <- true
		select {
		case allow := <-decide:
			return allow, nil
		case <-ctx.Done():
			ended <- req.ToolCallID
			return true, nil
		}
	}))
	out, end := begin(t.Context(), session(t, c), script(askAbout(903, "s", "number"),
		strings.Replace(askAbout(903, "s", "string"), `"id":903`, `"id":"903e0"`, 1), "signal",
		`raw {"jsonrpc":"2.0","method":"$/cancel_request","params":{"requestId":"903e0"}}`, `await "id":"903e0"`, answered(903), endTurn))
	go func() {
		for range out {
		}
	}()
	for range 2 {
		select {
		case <-asked:
		case <-c.done:
			t.Fatal("the agent is gone")
		}
	}
	w.until("session/prompt")
	if err := syscall.Kill(w.agent, syscall.SIGUSR1); err != nil {
		t.Fatal(err)
	}
	if line := w.until(`"id":"903e0"`); !strings.Contains(line, canceled) {
		t.Errorf("answer %s", line)
	}
	if call := <-ended; call != "string" {
		t.Errorf("the gate of the %s ended", call)
	}
	decide <- true
	wantAnswer(t, w, 903, allowed)
	if e := <-end; e.err != nil {
		t.Error(e.err)
	}
}

// An agent can use an id again as soon as it has the answer, and take that
// request back as well.
func TestACPKitPermissionReusedID(t *testing.T) {
	w := newWatch(t)
	c := startGated(t, w, gateFunc(func(ctx context.Context, req PermissionRequest) (bool, error) {
		if req.ToolCallID == "waits" {
			<-ctx.Done()
		}
		return true, nil
	}))
	var steps []string
	const times = 200
	for range times {
		steps = append(steps, askAbout(903, "s", "1"), answered(903), askAbout(903, "s", "waits"),
			`raw {"jsonrpc":"2.0","method":"$/cancel_request","params":{"requestId":903}}`, answered(903))
	}
	if _, _, err := prompt(t.Context(), session(t, c), append(steps, endTurn)...); err != nil {
		t.Fatal(err)
	}
	for range times {
		wantAnswer(t, w, 903, allowed)
		wantAnswer(t, w, 903, canceled)
	}
}

// unnoticed is a ctx that has ended while nobody was told yet.
type unnoticed struct {
	context.Context
	over atomic.Bool
}

func (u *unnoticed) Err() error {
	if u.over.Load() {
		return context.Canceled
	}
	return u.Context.Err()
}

// The gate's yes is worth nothing the moment the host is done, also before
// the end has reached the gate's ctx.
func TestACPKitPermissionYesAfterTheEnd(t *testing.T) {
	t.Run("ctx", func(t *testing.T) {
		w := newWatch(t)
		ctx := &unnoticed{Context: t.Context()}
		c := startGated(t, w, gateFunc(func(context.Context, PermissionRequest) (bool, error) {
			ctx.over.Store(true)
			return true, nil
		}))
		out, end := begin(ctx, session(t, c), script(askAbout(903, "s", "1"), answered(903), `answer {"stopReason":"cancelled"}`))
		for range out {
		}
		if e := <-end; !errors.Is(e.err, context.Canceled) {
			t.Errorf("Prompt = %v", e.err)
		}
		wantCanceled(t, w, 903)
	})
	t.Run("the ctx of Start", func(t *testing.T) {
		w := newWatch(t)
		var c *Conn
		c = startGated(t, w, gateFunc(func(context.Context, PermissionRequest) (bool, error) {
			c.release(context.Canceled)
			return true, nil
		}))
		expire(c)
		out, end := begin(t.Context(), session(t, c), script(askAbout(903, "s", "1"), answered(903), endTurn))
		for range out {
		}
		<-end
		wantAnswer(t, w, 903, canceled)
	})
	t.Run("Close", func(t *testing.T) {
		w := newWatch(t)
		asked, closing := make(chan struct{}), make(chan struct{})
		c := startGated(t, w, gateFunc(func(context.Context, PermissionRequest) (bool, error) {
			close(asked)
			<-closing
			return true, nil
		}))
		out, end := begin(t.Context(), session(t, c), script(askAbout(903, "s", "1"), answered(903), "outlive"))
		<-asked
		// The agent still reads: it is killed once the answer is there.
		kill, first := c.signalGroup, sync.Once{}
		c.signalGroup = func(pid int) {
			first.Do(func() {
				close(closing)
				wantAnswer(t, w, 903, canceled)
			})
			kill(pid)
		}
		_ = c.Close()
		for range out {
		}
		<-end
		w.gone()
	})
}

// untilAnswer reads on to the host's answer to request id (as the agent spells
// it), and wants session/cancel at no time before it.
func untilAnswer(t *testing.T, w *watch, id, want string) {
	t.Helper()
	for line := range w.lines {
		w.note(line)
		if strings.Contains(line, `"method":"session/cancel"`) {
			t.Errorf("session/cancel before the answer: %s", line)
		}
		if strings.Contains(line, `"id":`+id+`,`) || strings.HasSuffix(strings.TrimSpace(line), `"id":`+id+"}") {
			if !strings.Contains(line, want) {
				t.Errorf("answer %s, want %s", line, want)
			}
			return
		}
	}
	t.Fatalf("no answer to %s", id)
}

// noCancelLeft closes the Conn and wants no session/cancel in all that is left.
func noCancelLeft(t *testing.T, w *watch, c *Conn) {
	t.Helper()
	_ = c.Close()
	for _, line := range w.gone() {
		if strings.Contains(line, `"method":"session/cancel"`) {
			t.Errorf("session/cancel: %s", line)
		}
	}
}

// The agent takes back one request, not the turn: the turn is not cancelled and
// goes on to its end, and nothing tells the agent to stop.
func TestACPKitPermissionTakenBackKeepsTheTurn(t *testing.T) {
	w := newWatch(t)
	gate, _, _ := pendingGate()
	c := startGated(t, w, gate)
	out, end := begin(t.Context(), session(t, c), script(askAbout(903, "s", "1"),
		`raw {"jsonrpc":"2.0","method":"$/cancel_request","params":{"requestId":903}}`, answered(903), endTurn))
	go func() {
		for range out {
		}
	}()
	untilAnswer(t, w, "903", canceled)
	if e := <-end; e.err != nil || e.res.StopReason != "end_turn" {
		t.Errorf("Prompt = %+v, %v", e.res, e.err)
	}
	noCancelLeft(t, w, c)
}

// ctx ends after the agent has answered the prompt, while an answer to one of
// its requests still waits for the pipe: the turn is over, and there is
// nothing to cancel.
func TestACPKitPermissionNoCancelAfterTheAnswer(t *testing.T) {
	w := newWatch(t)
	gate, _, _ := pendingGate()
	c := startGated(t, w, gate)
	ctx, cancel := context.WithCancel(t.Context())
	out, end := begin(ctx, session(t, c), script("signal", askAbout(903, "s", "1"), endTurn))
	w.until("session/prompt")
	c.writing.Lock() // the answer waits
	if err := syscall.Kill(w.agent, syscall.SIGUSR1); err != nil {
		t.Fatal(err)
	}
	spinUntil(func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		tn := c.turns["s"]
		return tn == nil || !tn.open
	})
	cancel()
	c.writing.Unlock()
	untilAnswer(t, w, "903", canceled)
	for range out {
	}
	<-end // ctx's error or none: this test is about what the agent is told
	noCancelLeft(t, w, c)
}

// An agent takes back a request that has no turn (one that is refused, or of a
// session without a running prompt) and nothing happens to it.
func TestACPKitPermissionTakenBackWithoutATurn(t *testing.T) {
	w := newWatch(t)
	c := startGated(t, w, notAsked(t))
	out, end := begin(t.Context(), session(t, c), script("signal",
		`raw {"jsonrpc":"2.0","id":7,"method":"fs/read_text_file","params":{}}`,
		`raw {"jsonrpc":"2.0","method":"$/cancel_request","params":{"requestId":7}}`,
		say("on"), `await "id":7`, endTurn))
	w.until("session/prompt")
	c.writing.Lock() // the refusal waits, open and without a turn
	if err := syscall.Kill(w.agent, syscall.SIGUSR1); err != nil {
		t.Fatal(err)
	}
	if got := <-out; got.Text != "on" { // the pump has seen the cancel by now
		t.Errorf("chunk %+v", got)
	}
	c.writing.Unlock()
	untilAnswer(t, w, "7", `"error"`)
	for range out {
	}
	if e := <-end; e.err != nil {
		t.Error(e.err)
	}
}

// An agent's null requestId takes nothing back, not even the request whose id is "".
func TestACPKitPermissionNullTakesNothingBack(t *testing.T) {
	w := newWatch(t)
	decide := make(chan bool, 1)
	c := startGated(t, w, gateFunc(func(ctx context.Context, _ PermissionRequest) (bool, error) {
		select {
		case allow := <-decide:
			return allow, nil
		case <-ctx.Done():
			return false, nil
		}
	}))
	out, end := begin(t.Context(), session(t, c), script(
		strings.Replace(askAbout(903, "s", "1"), `"id":903`, `"id":""`, 1),
		`raw {"jsonrpc":"2.0","method":"$/cancel_request","params":{"requestId":null}}`,
		say("on"), `await "id":""`, endTurn))
	var got []ai.StreamChunk
	for len(got) < 3 { // the start of the call, and the text behind the cancel
		got = append(got, <-out)
	}
	wantChunks(t, got, "|", "+1:t:{}", "on")
	decide <- true
	if line := w.until(`"id":""`); !strings.Contains(line, allowed) {
		t.Errorf("answer %s", line)
	}
	for range out {
	}
	if e := <-end; e.err != nil {
		t.Error(e.err)
	}
}

// repliesWaiting is the number of answers that wait for their turn to write.
func repliesWaiting() int {
	buf := make([]byte, 1<<20)
	n := 0
	for stack := range strings.SplitSeq(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
		if strings.Contains(stack, "sync.(*Mutex)") && strings.Contains(stack, "(*Conn).reply") {
			n++
		}
	}
	return n
}

// The call stays registered until its last open request is answered: request 1
// is answered while the rejected duplicate 2 still waits, and a third request
// for the call is not a new question yet. The order is fixed by a full pipe:
// the answer to 1 holds writing, after it has been forgotten, until the end.
func TestACPKitPermissionDuplicateKeepsTheCall(t *testing.T) {
	var asked atomic.Int32
	heard := make(chan struct{}, 4)
	c := newConn(Spec{Gate: gateFunc(func(context.Context, PermissionRequest) (bool, error) {
		asked.Add(1)
		heard <- struct{}{}
		return true, nil
	})})
	c.life, c.release = context.WithCancelCause(t.Context())
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	c.stdin = pw
	var copied chan struct{}
	t.Cleanup(func() {
		_ = pw.Close()
		_ = pr.Close()
		if copied != nil {
			<-copied
		}
	})
	tn := &turn{ctx: t.Context(), more: make(chan struct{}, 1), open: true, calls: map[string]*permission{}}
	tn.asking, tn.unasking = context.WithCancel(c.ending) //nolint:gosec // G118: Cleanup calls it
	t.Cleanup(tn.unasking)
	c.turns["s"] = tn

	raw, err := pw.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	if err := raw.Control(func(fd uintptr) { // the pipe is full to the last byte
		for _, size := range []int{4096, 1} {
			for {
				if _, err := syscall.Write(int(fd), make([]byte, size)); err != nil {
					break
				}
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	request := func(id int) {
		t.Helper()
		raw := json.RawMessage(fmt.Sprint(id))
		params := fmt.Sprintf(`{"sessionId":"s","toolCall":{"toolCallId":"1","name":"t"},"options":%s}`, usual)
		m := message{ID: &raw, Method: "session/request_permission", Params: json.RawMessage(params)}
		if err := c.admit(m, len(params)); err != nil {
			t.Fatal(err)
		}
	}
	c.writing.Lock()
	request(1)
	<-heard
	spinUntil(func() bool { return repliesWaiting() == 1 }) // 1 is first in line
	request(2)
	spinUntil(func() bool { return repliesWaiting() == 2 })
	c.writing.Unlock() // 1 is forgotten, and its answer waits for the pipe
	key1, _ := requestKey(json.RawMessage("1"))
	spinUntil(func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.open[key1] == nil
	})
	request(3)
	spinUntil(func() bool { return repliesWaiting() == 2 }) // 2 and 3
	if n := asked.Load(); n != 1 {
		t.Errorf("the gate was asked %d times, want 1", n)
	}
	copied = make(chan struct{})
	go func() {
		defer close(copied)
		_, _ = io.Copy(io.Discard, pr)
	}()
	spinUntil(func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return len(c.open) == 0
	})
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(tn.calls) != 0 {
		t.Errorf("%d calls are kept", len(tn.calls))
	}
}
