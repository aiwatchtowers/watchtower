package claude

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"watchtower/internal/harness"
)

// claudeFixtureLine is the line the recorded records of testdata/claude_native
// carry.
const claudeFixtureLine = "[Message from #7 “Helper” · docs — another agent of this workbench, not the owner]\n" +
	"please look at the build\n(Reply with send_to_session(7, …))"

var claudeForms = []string{"enqueue", "idle_user", "queued_command"}

func claudeFixture(t *testing.T, form string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "claude_native", form+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var rec map[string]any
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

func claudeSub(rec map[string]any, key string) map[string]any { return rec[key].(map[string]any) }

func claudeRecordJSON(t *testing.T, rec map[string]any) string {
	t.Helper()
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

// claudeRecordOf is the recorded record of a form with its line replaced by
// text and written now.
func claudeRecordOf(t *testing.T, form, text string) string {
	t.Helper()
	rec := claudeFixture(t, form)
	rec["timestamp"] = time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	switch form {
	case "enqueue":
		rec["content"] = text
	case "idle_user":
		m := claudeSub(rec, "message")
		m["content"] = strings.Replace(m["content"].(string), claudeFixtureLine, text, 1)
	case "queued_command":
		claudeSub(rec, "attachment")["prompt"] = text
	}
	return claudeRecordJSON(t, rec)
}

// P4: each of the three forms Claude writes confirms its own line, and
// nothing else does.
func TestClaudeConfirms(t *testing.T) {
	for _, form := range claudeForms {
		rec := []byte(claudeRecordJSON(t, claudeFixture(t, form)))
		if !claudeConfirms(rec, claudeFixtureLine) {
			t.Errorf("%s does not confirm its own line", form)
		}
		if claudeConfirms(rec, "please look at the build") {
			t.Errorf("%s confirms a line it only contains", form)
		}
		if claudeConfirms(rec, claudeFixtureLine+" now") {
			t.Errorf("%s confirms a longer line", form)
		}
	}

	origin := func(o map[string]any) func(map[string]any) {
		return func(rec map[string]any) {
			if a, ok := rec["attachment"].(map[string]any); ok {
				rec = a
			}
			rec["origin"] = o
			if o == nil {
				delete(rec, "origin")
			}
		}
	}
	subagent := origin(map[string]any{"kind": "peer", "from": "helper", "senderTaskId": "task-1", "handback": true})
	sendMessage := origin(map[string]any{"kind": "peer", "from": "helper", "msg_id": "m-1", "verifiedPeerPid": 4242})
	for _, tc := range []struct {
		name, form string
		change     func(rec map[string]any)
	}{
		{"record without an origin", "idle_user", origin(nil)},
		{"record of the owner", "idle_user", origin(map[string]any{"kind": "human"})},
		{"record that is not meta", "idle_user", func(rec map[string]any) { delete(rec, "isMeta") }},
		{"owner's prompt with the same text", "idle_user", func(rec map[string]any) {
			delete(rec, "isMeta")
			delete(rec, "origin")
			claudeSub(rec, "message")["content"] = claudeFixtureLine
		}},
		{"record of the session's own subagent", "idle_user", subagent},
		{"record of Claude's own SendMessage", "idle_user", sendMessage},
		{"queued prompt of the owner", "queued_command", origin(nil)},
		{"queued line of the session's own subagent", "queued_command", subagent},
		{"queued line of Claude's own SendMessage", "queued_command", sendMessage},
		{"another attachment", "queued_command", func(rec map[string]any) { claudeSub(rec, "attachment")["type"] = "file" }},
		{"dequeue", "enqueue", func(rec map[string]any) { rec["operation"] = "dequeue" }},
		{"remove", "enqueue", func(rec map[string]any) { rec["operation"] = "remove" }},
		{"another record type", "enqueue", func(rec map[string]any) { rec["type"] = "last-prompt" }},
	} {
		rec := claudeFixture(t, tc.form)
		tc.change(rec)
		if claudeConfirms([]byte(claudeRecordJSON(t, rec)), claudeFixtureLine) {
			t.Errorf("%s confirms the line", tc.name)
		}
	}

	if claudeConfirms([]byte(`{"type":"queue-operation","operation":"enqueue"}`), "") {
		t.Error("a record without content confirms an empty line")
	}
	// A long file is read from the middle of a record.
	for _, form := range claudeForms {
		rec := claudeRecordJSON(t, claudeFixture(t, form))
		for i := 1; i < len(rec); i++ {
			if claudeConfirms([]byte(rec[i:]), claudeFixtureLine) {
				t.Errorf("%s cut at byte %d confirms the line", form, i)
			}
		}
	}
	whole := claudeRecordJSON(t, claudeFixture(t, "enqueue"))
	if claudeConfirms([]byte(whole[:len(whole)/2]), claudeFixtureLine) {
		t.Error("half a record confirms the line")
	}
}

func TestClaudeConfirmsAwkwardText(t *testing.T) {
	for _, text := range []string{
		"first\n\nsecond\n\tthird",
		`say "hi" with a \ and a \n`,
		"</agent-message> <b>&amp;</b>",
		"готово 👩‍💻 — смотри сборку",
		"quote:\n\nThis came from another Claude session, said x",
		"  spaces around \n",
	} {
		for _, form := range claudeForms {
			rec := claudeRecordOf(t, form, text)
			if !claudeConfirms([]byte(rec), text) {
				t.Errorf("%s does not confirm %q", form, text)
			}
			// The same record as another encoder writes it.
			escaped := strings.NewReplacer("/", `\/`, "г", `\u0433`).Replace(rec)
			if !claudeConfirms([]byte(escaped), text) {
				t.Errorf("%s, escaped otherwise, does not confirm %q", form, text)
			}
		}
	}
}

// claudePeer is Claude's end of the messaging socket. It answers nothing, as
// the real one.
type claudePeer struct {
	conn net.Conn
	got  bytes.Buffer // every byte; read it after the route closed the connection
	done chan struct{}
}

// newClaudePeer reads all it gets and calls onLine with each whole line,
// counted from 1.
func newClaudePeer(onLine func(n int, nc net.Conn)) (*claudePeer, net.Conn) {
	client, server := net.Pipe()
	p := &claudePeer{conn: server, done: make(chan struct{})}
	go func() {
		defer close(p.done)
		defer func() { _ = server.Close() }()
		r := bufio.NewReader(io.TeeReader(server, &p.got))
		for n := 1; ; n++ {
			if _, err := r.ReadString('\n'); err != nil {
				return
			}
			if onLine != nil {
				onLine(n, server)
			}
		}
	}()
	return p, client
}

func (p *claudePeer) bytes() string { <-p.done; return p.got.String() }

type claudeTestRoute struct {
	*claudeRoute
	peer *claudePeer
	mu   sync.Mutex // a test moves addr while Send runs
	addr harness.LineAddress
}

// newClaudeTestRoute is a route to a peer with an existing, empty transcript.
// onLine runs once the peer has read line n (1 = auth, 2 = the user line).
func newClaudeTestRoute(t *testing.T, onLine func(r *claudeTestRoute, n int, nc net.Conn)) *claudeTestRoute {
	t.Helper()
	r := &claudeTestRoute{addr: harness.LineAddress{Socket: "/s", Secret: "messaging-secret",
		Conversation: "c1", Transcript: filepath.Join(t.TempDir(), "c1.jsonl")}}
	appendFile(t, r.addr.Transcript, "")
	peer, nc := newClaudePeer(func(n int, nc net.Conn) {
		if onLine != nil {
			onLine(r, n, nc)
		}
	})
	r.peer = peer
	r.claudeRoute = &claudeRoute{
		address: func() (harness.LineAddress, bool) {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.addr, true
		},
		dial: func(_ context.Context, path string) (net.Conn, error) {
			if path != "/s" {
				t.Errorf("dialled %q", path)
			}
			return nc, nil
		},
	}
	return r
}

func appendFile(t *testing.T, path, s string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Error(err)
		return
	}
	_, err = f.WriteString(s)
	if err := errors.Join(err, f.Close()); err != nil {
		t.Error(err)
	}
}

const (
	claudeTestLine = "Ask #9 answered"
	claudeAuthJSON = `{"type":"auth","token":"messaging-secret"}` + "\n"
	claudeLineJSON = `{"type":"user","message":{"role":"user","content":"Ask #9 answered"}}` + "\n"
)

// current is the address the caller checked: the one registered now.
func (r *claudeTestRoute) current() harness.LineAddress {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.addr
}

// wantSend sends claudeTestLine and checks the result and the time it took.
func (r *claudeTestRoute) wantSend(t *testing.T, want harness.LineResult, took time.Duration) {
	t.Helper()
	start := time.Now()
	got, why := r.Send(t.Context(), r.current(), claudeTestLine)
	if d := time.Since(start); got != want || d != took {
		t.Errorf("Send = %v after %v, want %v after %v", got, d, want, took)
	}
	if (why != "") != (got == harness.LineNotSent) {
		t.Errorf("Send = %v with reason %q: a reason goes with harness.LineNotSent only", got, why)
	}
	if (r.pending != nil) != (want == harness.LineUnknown) {
		t.Errorf("pending = %v after %v", r.pending, want)
	}
}

// The peer's bytes are the two JSON lines of the spec, the second only after
// the peer had 200 ms to refuse the first.
func TestClaudeSendWritesAuthThenUser(t *testing.T) {
	for _, form := range claudeForms {
		t.Run(form, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				var at []time.Duration
				r := newClaudeTestRoute(t, func(r *claudeTestRoute, n int, _ net.Conn) {
					at = append(at, time.Since(start))
					if n == 2 {
						time.Sleep(time.Second + time.Millisecond)
						appendFile(t, r.addr.Transcript, claudeRecordOf(t, form, claudeTestLine))
					}
				})
				r.wantSend(t, harness.LineSent, 1400*time.Millisecond) // 1.201 s, next look
				if got := r.peer.bytes(); got != claudeAuthJSON+claudeLineJSON {
					t.Errorf("wrote %s", got)
				}
				if want := []time.Duration{0, 200 * time.Millisecond}; !slices.Equal(at, want) {
					t.Errorf("lines came at %v, want %v", at, want)
				}
			})
		})
	}
}

// P5: a line nobody confirms is unknown, and it was written once.
func TestClaudeSendIsUnknownAfter15s(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newClaudeTestRoute(t, nil)
		r.wantSend(t, harness.LineUnknown, 15*time.Second)
		if got := r.peer.bytes(); got != claudeAuthJSON+claudeLineJSON {
			t.Errorf("wrote %s", got)
		}
	})
}

// A record that comes with the last look still counts.
func TestClaudeSendConfirmedAtTheLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newClaudeTestRoute(t, func(r *claudeTestRoute, n int, _ net.Conn) {
			if n == 2 {
				time.Sleep(14*time.Second + 750*time.Millisecond) // 14.95 s in all
				appendFile(t, r.addr.Transcript, claudeRecordOf(t, "enqueue", claudeTestLine))
			}
		})
		r.wantSend(t, harness.LineSent, 15*time.Second)
	})
}

// The caller's end is no end of the look: a record that came since the last
// one still counts.
func TestClaudeSendEndsWithTheCaller(t *testing.T) {
	for _, tc := range []struct {
		name     string
		recordAt time.Duration // after the user line, which goes out at 200 ms; 0 = never
		want     harness.LineResult
	}{
		{"no record", 0, harness.LineUnknown},
		{"a record just before", 2850 * time.Millisecond, harness.LineSent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newClaudeTestRoute(t, func(r *claudeTestRoute, n int, _ net.Conn) {
					if n == 2 && tc.recordAt > 0 {
						time.Sleep(tc.recordAt)
						appendFile(t, r.addr.Transcript, claudeRecordOf(t, "enqueue", claudeTestLine))
					}
				})
				ctx, cancel := context.WithTimeout(t.Context(), 3100*time.Millisecond)
				defer cancel()
				start := time.Now()
				got, _ := r.Send(ctx, r.current(), claudeTestLine)
				if d := time.Since(start); got != tc.want || d != 3100*time.Millisecond {
					t.Errorf("Send = %v after %v, want %v after 3.1s", got, d, tc.want)
				}
			})
		})
	}
}

// halfClosedConn still takes bytes from a peer that has ended its own side, as
// a unix socket does.
type halfClosedConn struct{ net.Conn }

func (halfClosedConn) Read([]byte) (int, error) { return 0, io.EOF }

// userLineRefused takes the auth line and refuses the next write whole.
type userLineRefused struct {
	net.Conn
	writes int
}

func (c *userLineRefused) Write(b []byte) (int, error) {
	if c.writes++; c.writes > 1 {
		return 0, errors.New("broken pipe")
	}
	return c.Conn.Write(b)
}

// Without a byte of the line written the caller may paste it.
func TestClaudeSendNotSent(t *testing.T) {
	run := func(name string, took time.Duration, wrote string, onLine func(*claudeTestRoute, int, net.Conn), change func(*testing.T, *claudeTestRoute)) {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newClaudeTestRoute(t, onLine)
				if change != nil {
					change(t, r)
				}
				r.wantSend(t, harness.LineNotSent, took)
				_ = r.peer.conn.Close() // for the cases that never dialled
				if got := r.peer.bytes(); got != wrote {
					t.Errorf("wrote %q, want %q", got, wrote)
				}
			})
		})
	}
	closeAfter := func(d time.Duration) func(*claudeTestRoute, int, net.Conn) {
		return func(_ *claudeTestRoute, _ int, nc net.Conn) { time.Sleep(d); _ = nc.Close() }
	}
	run("dial refused", 0, "", nil, func(_ *testing.T, r *claudeTestRoute) {
		r.dial = func(context.Context, string) (net.Conn, error) {
			return nil, errors.New("route socket: not this user's own socket")
		}
	})
	run("closed after auth", 0, claudeAuthJSON, closeAfter(0), nil)
	run("closed 199 ms after auth", 199*time.Millisecond, claudeAuthJSON, closeAfter(199*time.Millisecond), nil)
	run("only its writing side closed after auth", 0, claudeAuthJSON, nil, func(_ *testing.T, r *claudeTestRoute) {
		dial := r.dial
		r.dial = func(ctx context.Context, path string) (net.Conn, error) {
			nc, err := dial(ctx, path)
			return halfClosedConn{nc}, err
		}
	})
	run("user line refused at its first byte", 200*time.Millisecond, claudeAuthJSON, nil, func(_ *testing.T, r *claudeTestRoute) {
		dial := r.dial
		r.dial = func(ctx context.Context, path string) (net.Conn, error) {
			nc, err := dial(ctx, path)
			return &userLineRefused{Conn: nc}, err
		}
	})
	run("closed before auth", 0, "", nil, func(_ *testing.T, r *claudeTestRoute) { _ = r.peer.conn.Close() })
	run("stops reading after auth", 15*time.Second, claudeAuthJSON, closeAfter(16*time.Second), nil)
	run("empty address", 0, "", nil, func(_ *testing.T, r *claudeTestRoute) { r.addr = harness.LineAddress{} })
	run("relative transcript", 0, "", nil, func(_ *testing.T, r *claudeTestRoute) { r.addr.Transcript = "c1.jsonl" })
	run("transcript cannot be opened", 200*time.Millisecond, claudeAuthJSON, nil, func(t *testing.T, r *claudeTestRoute) {
		if os.Getuid() == 0 {
			t.Skip("root opens every file")
		}
		if err := os.Chmod(r.addr.Transcript, 0); err != nil {
			t.Fatal(err)
		}
	})
	run("transcript is no file", 200*time.Millisecond, claudeAuthJSON, nil, func(_ *testing.T, r *claudeTestRoute) {
		r.addr.Transcript = filepath.Dir(r.addr.Transcript)
	})
}

// A peer that stops reading must not hold the caller past the limit.
func TestClaudeSendToADeafPeer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, server := net.Pipe()
		defer func() { _ = server.Close() }()
		r := newClaudeTestRoute(t, nil)
		_ = r.peer.conn.Close()
		r.dial = func(context.Context, string) (net.Conn, error) { return client, nil }
		r.wantSend(t, harness.LineNotSent, 15*time.Second)
	})
}

func TestClaudeSendPartialWriteIsUnknown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client, server := net.Pipe()
		read := make(chan string, 1)
		go func() {
			b := make([]byte, len(claudeAuthJSON)+10)
			n, _ := io.ReadFull(server, b)
			_ = server.Close()
			read <- string(b[:n])
		}()
		r := newClaudeTestRoute(t, nil)
		_ = r.peer.conn.Close()
		r.dial = func(context.Context, string) (net.Conn, error) { return client, nil }
		r.wantSend(t, harness.LineUnknown, 200*time.Millisecond)
		if got := <-read; got != claudeAuthJSON+claudeLineJSON[:10] {
			t.Errorf("the peer read %q", got)
		}
	})
}

func TestClaudeSendIgnoresOlderRecords(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newClaudeTestRoute(t, nil)
		for _, form := range claudeForms {
			appendFile(t, r.addr.Transcript, claudeRecordOf(t, form, claudeTestLine))
		}
		r.wantSend(t, harness.LineUnknown, 15*time.Second)
	})
}

func TestClaudeSendWaitsForACompleteRecord(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newClaudeTestRoute(t, func(r *claudeTestRoute, n int, _ net.Conn) {
			if n != 2 {
				return
			}
			other := claudeRecordOf(t, "enqueue", "another line")
			rec := claudeRecordOf(t, "idle_user", claudeTestLine)
			appendFile(t, r.addr.Transcript, other+rec[:50])
			time.Sleep(time.Second + time.Millisecond)
			appendFile(t, r.addr.Transcript, rec[50:len(rec)-1])
			time.Sleep(time.Second + time.Millisecond)
			appendFile(t, r.addr.Transcript, "\n")
		})
		r.wantSend(t, harness.LineSent, 2400*time.Millisecond)
	})
}

// A session that has not spoken yet has no transcript file.
func TestClaudeSendBeforeTheTranscriptExists(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newClaudeTestRoute(t, func(r *claudeTestRoute, n int, _ net.Conn) {
			if n == 2 {
				time.Sleep(300 * time.Millisecond)
				appendFile(t, r.addr.Transcript, claudeRecordOf(t, "enqueue", claudeTestLine))
			}
		})
		if err := os.Remove(r.addr.Transcript); err != nil {
			t.Fatal(err)
		}
		r.wantSend(t, harness.LineSent, 600*time.Millisecond)
	})
}

// moveTo is a /clear or a /resume that ends at another transcript.
func (r *claudeTestRoute) moveTo(name string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.addr.Transcript = filepath.Join(filepath.Dir(r.addr.Transcript), name)
	return r.addr.Transcript
}

func TestClaudeSendFollowsClear(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newClaudeTestRoute(t, nil)
		old := r.addr.Transcript
		appendFile(t, old, strings.Repeat("{}\n", 1000)) // the new file is shorter than the old offset
		go func() {
			time.Sleep(time.Second + time.Millisecond)
			appendFile(t, r.moveTo("c2.jsonl"), claudeRecordOf(t, "idle_user", claudeTestLine))
		}()
		r.wantSend(t, harness.LineSent, 1200*time.Millisecond)
	})
}

// The line may also land just before the /clear, at the end of the old file.
func TestClaudeSendStillReadsTheOldTranscriptAfterClear(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newClaudeTestRoute(t, nil)
		old := r.addr.Transcript
		go func() {
			time.Sleep(time.Second + time.Millisecond)
			appendFile(t, r.moveTo("c2.jsonl"), "{}\n")
			time.Sleep(time.Second + time.Millisecond)
			appendFile(t, old, claudeRecordOf(t, "enqueue", claudeTestLine))
		}()
		r.wantSend(t, harness.LineSent, 2200*time.Millisecond)
	})
}

// A /resume moves to a file with a past: an equal line there is an older one.
func TestClaudeSendIgnoresOlderRecordsOfAResumedConversation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newClaudeTestRoute(t, nil)
		resumed := filepath.Join(filepath.Dir(r.addr.Transcript), "c0.jsonl")
		for _, form := range claudeForms {
			appendFile(t, resumed, claudeRecordOf(t, form, claudeTestLine))
		}
		go func() {
			time.Sleep(time.Second + time.Millisecond)
			r.moveTo("c0.jsonl")
		}()
		r.wantSend(t, harness.LineUnknown, 15*time.Second)
		if r.LateConfirmed() {
			t.Error("an older record confirmed the line late")
		}
	})
}

// claudeFiller is n records of 1 KiB each that confirm nothing.
func claudeFiller(n int) string {
	return strings.Repeat(`{"x":"`+strings.Repeat("a", 1024-9)+"\"}\n", n)
}

// A /resume may lead to a file longer than the read limit: a record appended
// after the move is still read, an equal one from before the send is not.
func TestClaudeSendFollowsResumeIntoALongTranscript(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newClaudeTestRoute(t, nil)
		resumed := filepath.Join(filepath.Dir(r.addr.Transcript), "c0.jsonl")
		appendFile(t, resumed, claudeFiller(9<<10)+claudeRecordOf(t, "enqueue", claudeTestLine))
		go func() {
			time.Sleep(time.Second + time.Millisecond)
			r.moveTo("c0.jsonl")
			time.Sleep(time.Second)
			appendFile(t, resumed, claudeRecordOf(t, "idle_user", claudeTestLine))
		}()
		r.wantSend(t, harness.LineSent, 2200*time.Millisecond) // not at 1.2 s, by the older one
	})
}

func TestClaudeLateConfirmedInALongTranscript(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newClaudeTestRoute(t, nil)
		resumed := filepath.Join(filepath.Dir(r.addr.Transcript), "c0.jsonl")
		appendFile(t, resumed, claudeFiller(9<<10)+claudeRecordOf(t, "enqueue", claudeTestLine))
		r.wantSend(t, harness.LineUnknown, 15*time.Second)
		r.moveTo("c0.jsonl")
		if r.LateConfirmed() {
			t.Error("an older record confirmed the line")
		}
		appendFile(t, resumed, claudeRecordOf(t, "idle_user", claudeTestLine))
		if !r.LateConfirmed() {
			t.Error("not confirmed after the record")
		}
	})
}

// A file seen short during the wait keeps its start, however long it is at
// the late look.
func TestClaudeLateConfirmedInATranscriptThatGrew(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newClaudeTestRoute(t, nil)
		cleared := filepath.Join(filepath.Dir(r.addr.Transcript), "c2.jsonl")
		go func() {
			time.Sleep(time.Second + time.Millisecond)
			appendFile(t, r.moveTo("c2.jsonl"), "{}\n")
		}()
		r.wantSend(t, harness.LineUnknown, 15*time.Second)
		appendFile(t, cleared, claudeRecordOf(t, "idle_user", claudeTestLine)+claudeFiller(9<<10))
		if !r.LateConfirmed() {
			t.Error("not confirmed by a record at the start of the new file")
		}
	})
}

// Only the first 8 MiB after the send are read, and a file shorter than it
// was is not the one the line went to.
func TestClaudeSendReadLimits(t *testing.T) {
	filler := claudeFiller(8 << 10)
	for _, tc := range []struct {
		name  string
		want  harness.LineResult
		took  time.Duration
		write func(t *testing.T, path, rec string)
	}{
		{"inside 8 MiB", harness.LineSent, 400 * time.Millisecond, func(t *testing.T, path, rec string) {
			appendFile(t, path, filler[:len(filler)-1024]+rec)
		}},
		{"past 8 MiB", harness.LineUnknown, 15 * time.Second, func(t *testing.T, path, rec string) {
			appendFile(t, path, filler+rec)
		}},
		{"shorter file", harness.LineUnknown, 15 * time.Second, func(t *testing.T, path, rec string) {
			if err := os.WriteFile(path, []byte(rec), 0o600); err != nil {
				t.Error(err)
			}
		}},
		{"file gone", harness.LineUnknown, 15 * time.Second, func(t *testing.T, path, _ string) {
			if err := os.Remove(path); err != nil {
				t.Error(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newClaudeTestRoute(t, func(r *claudeTestRoute, n int, _ net.Conn) {
					if n == 2 {
						time.Sleep(time.Millisecond)
						tc.write(t, r.addr.Transcript, claudeRecordOf(t, "enqueue", claudeTestLine))
					}
				})
				appendFile(t, r.addr.Transcript, strings.Repeat("{}\n", 1000))
				r.wantSend(t, tc.want, tc.took)
			})
		})
	}
}

func TestClaudeLateConfirmed(t *testing.T) {
	for _, moved := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			r := newClaudeTestRoute(t, nil)
			if r.LateConfirmed() {
				t.Error("confirmed without a line")
			}
			r.wantSend(t, harness.LineUnknown, 15*time.Second)
			if r.LateConfirmed() || r.pending == nil {
				t.Error("confirmed before the record")
			}
			path := r.addr.Transcript
			if moved {
				path = r.moveTo("c2.jsonl")
			}
			appendFile(t, path, claudeRecordOf(t, "queued_command", claudeTestLine))
			if !r.LateConfirmed() {
				t.Errorf("not confirmed after the record (moved %v)", moved)
			}
			if r.pending != nil || r.LateConfirmed() {
				t.Error("the line is still pending")
			}
			if got := r.peer.bytes(); got != claudeAuthJSON+claudeLineJSON {
				t.Errorf("wrote %s", got)
			}
		})
	}
}
