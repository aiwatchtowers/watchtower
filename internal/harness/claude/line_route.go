package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"watchtower/internal/harness"
	"watchtower/internal/peerorigin"
)

const (
	// claudeSendLimit bounds a whole Send: the last look at the transcript
	// falls on it.
	claudeSendLimit = harness.LineSendLimit
	// claudeAuthWait is how long Claude gets to refuse the token, which it
	// does by closing the connection. After it the line is written.
	claudeAuthWait = 200 * time.Millisecond
	// claudePollStep is the pause between two looks at the transcript.
	claudePollStep = 200 * time.Millisecond
	// claudeReadLimit bounds what is read of one transcript for one line.
	claudeReadLimit = 8 << 20
	// claudeMovedTail is how much of a transcript the session moved to is
	// read back from its size when first seen. Below claudeReadLimit, so that
	// what is appended later is read too.
	claudeMovedTail = 4 << 20
)

// claudeRoute gives a line to Claude Code through its messaging socket. The
// socket answers nothing, so the transcript has to show the line. The caller
// makes one call at a time, and no Send while a line is unconfirmed.
type claudeRoute struct {
	// address is read during the wait: /clear moves the transcript. The
	// write itself goes to Send's address.
	address func() (harness.LineAddress, bool)
	dial    func(ctx context.Context, path string) (net.Conn, error)
	pending *claudePending // the one unconfirmed line
}

var (
	_ harness.LineRoute   = (*claudeRoute)(nil)
	_ harness.NativeLines = module{}
)

// LineAddressComplete: the messaging socket takes a line only after the
// token, and only the transcript confirms one.
func (module) LineAddressComplete(a harness.LineAddress) bool {
	return a.Conversation != "" && a.Secret != "" && filepath.IsAbs(a.Transcript)
}

func (module) NewLineRoute(env harness.LineRouteEnv) harness.LineRoute {
	return &claudeRoute{address: env.Address, dial: func(ctx context.Context, path string) (net.Conn, error) {
		return env.Dial(ctx, path, false)
	}}
}

// claudePending is a written line and the place its record comes after.
type claudePending struct {
	text, transcript string
	offset           int64
	sent             time.Time
	moved            []*claudeTail // the transcripts the session moved to since
}

type claudeAuthMsg struct {
	Type  string `json:"type"`
	Token string `json:"token"`
}

type claudeUserMsg struct {
	Type    string            `json:"type"`
	Message claudeUserContent `json:"message"`
}

type claudeUserContent struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Send writes text to the socket and waits for its record. ctx may end it
// earlier than claudeSendLimit.
func (r *claudeRoute) Send(ctx context.Context, addr harness.LineAddress, text string) (harness.LineResult, string) {
	ctx, cancel := context.WithTimeout(ctx, claudeSendLimit)
	defer cancel()
	if addr.Socket == "" || !filepath.IsAbs(addr.Transcript) {
		return harness.LineNotSent, harness.WhyNoAddress
	}
	nc, err := r.dial(ctx, addr.Socket)
	if err != nil {
		return harness.LineNotSent, harness.WhyDialRefused
	}
	defer func() { _ = nc.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = nc.SetDeadline(time.Unix(1, 0)) })
	defer stop()

	if !claudeAccepts(nc, addr.Secret) || ctx.Err() != nil {
		return harness.LineNotSent, harness.WhyAuthRefused
	}
	offset, err := transcriptSize(addr.Transcript)
	if err != nil {
		return harness.LineNotSent, harness.WhyNoTranscript // the line could never be confirmed
	}
	p := &claudePending{text: text, transcript: addr.Transcript, offset: offset, sent: time.Now()}
	n, err := nc.Write(jsonLine(claudeUserMsg{Type: "user",
		Message: claudeUserContent{Role: "user", Content: text}}))
	if n == 0 {
		return harness.LineNotSent, harness.WhyNotWritten
	}
	r.pending = p
	if err != nil || !r.watch(p).wait(ctx) {
		return harness.LineUnknown, ""
	}
	r.pending = nil
	return harness.LineSent, ""
}

// LateConfirmed looks once more for the line of a Send that ended unknown.
// Once it is found, no line is pending.
func (r *claudeRoute) LateConfirmed() bool {
	if r.pending == nil || !r.watch(r.pending).look() {
		return false
	}
	r.pending = nil
	return true
}

// claudeAccepts writes the auth line and reports whether Claude kept the
// connection open after it.
func claudeAccepts(nc net.Conn, secret string) bool {
	if _, err := nc.Write(jsonLine(claudeAuthMsg{Type: "auth", Token: secret})); err != nil {
		return false
	}
	if err := nc.SetReadDeadline(time.Now().Add(claudeAuthWait)); err != nil {
		return false
	}
	_, err := io.Copy(io.Discard, nc) // nil at the peer's close
	return errors.Is(err, os.ErrDeadlineExceeded)
}

// claudeWatch looks for one line in the transcripts its run had since.
type claudeWatch struct {
	address func() (harness.LineAddress, bool)
	line    *claudePending
	first   *claudeTail // the transcript of the send
}

func (r *claudeRoute) watch(p *claudePending) *claudeWatch {
	return &claudeWatch{address: r.address, line: p,
		first: &claudeTail{path: p.transcript, start: p.offset, next: p.offset}}
}

// wait looks until the line is found or ctx ends, and once more then.
func (w *claudeWatch) wait(ctx context.Context) bool {
	for {
		if w.look() {
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		select {
		case <-ctx.Done():
		case <-time.After(claudePollStep):
		}
	}
}

func (w *claudeWatch) look() bool {
	if a, ok := w.address(); ok {
		w.line.follow(a.Transcript)
	}
	found := func(t *claudeTail) bool { return t.confirms(w.line.text) }
	return found(w.first) || slices.ContainsFunc(w.line.moved, found)
}

// follow adds the transcript the session is at now, if it is a new one.
func (p *claudePending) follow(path string) {
	if !filepath.IsAbs(path) || path == p.transcript ||
		slices.ContainsFunc(p.moved, func(t *claudeTail) bool { return t.path == path }) {
		return
	}
	size, err := transcriptSize(path)
	if err != nil {
		return // the next look tries again
	}
	// Its size at the send is unknown, and a /resume leads to a file with a
	// past, so the time tells an older equal line apart.
	start := max(0, size-claudeMovedTail)
	p.moved = append(p.moved, &claudeTail{path: path, start: start, next: start, since: p.sent.Truncate(time.Millisecond)})
}

// claudeTail reads the records appended to a transcript.
type claudeTail struct {
	path        string
	start, next int64     // next: the end of the last complete record read
	since       time.Time // older records do not count; zero = all do
}

func (t *claudeTail) confirms(text string) bool {
	buf, err := t.read()
	if err != nil {
		return false
	}
	for {
		record, rest, whole := bytes.Cut(buf, []byte{'\n'})
		if !whole {
			return false
		}
		t.next += int64(len(record)) + 1
		if claudeConfirms(record, text) && t.recent(record) {
			return true
		}
		buf = rest
	}
}

// read returns what stands after next, inside the read limit.
func (t *claudeTail) read() ([]byte, error) {
	f, size, err := openTranscript(t.path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	n := min(size, t.start+claudeReadLimit) - t.next
	if n <= 0 {
		return nil, nil
	}
	buf := make([]byte, n)
	if _, err := f.ReadAt(buf, t.next); err != nil {
		return nil, fmt.Errorf("transcript: %w", err)
	}
	return buf, nil
}

func (t *claudeTail) recent(record []byte) bool {
	if t.since.IsZero() {
		return true
	}
	var rec struct {
		Timestamp time.Time `json:"timestamp"`
	}
	return json.Unmarshal(record, &rec) == nil && !rec.Timestamp.Before(t.since)
}

// transcriptSize is the size of a transcript that can be read, and 0 for one
// that is not there: Claude makes it with the session's first message.
func transcriptSize(path string) (int64, error) {
	f, size, err := openTranscript(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	_ = f.Close()
	return size, nil
}

func openTranscript(path string) (*os.File, int64, error) {
	info, err := os.Stat(path) // first: opening a pipe would block
	if err != nil {
		return nil, 0, fmt.Errorf("transcript: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, 0, errors.New("transcript: not a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, fmt.Errorf("transcript: %w", err)
	}
	return f, info.Size(), nil
}

// claudeConfirms reports whether a transcript record shows that Claude has
// the line text. An enqueue names no sender; the lines of a subagent and of
// Claude's own SendMessage stand there inside a tag, so they never equal one
// of Watchtower's. A record names no delivery either: when an equal earlier
// line is taken only after the send, its record confirms the later one.
func claudeConfirms(record []byte, text string) bool {
	var rec struct {
		Type      string          `json:"type"`
		Operation string          `json:"operation"`
		Content   json.RawMessage `json:"content"`
		IsMeta    bool            `json:"isMeta"`
		Origin    json.RawMessage `json:"origin"`
		Message   struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		Attachment struct {
			Type   string          `json:"type"`
			Origin json.RawMessage `json:"origin"`
			Prompt json.RawMessage `json:"prompt"`
		} `json:"attachment"`
	}
	if json.Unmarshal(record, &rec) != nil {
		return false
	}
	var got string
	switch {
	case rec.Type == "queue-operation" && rec.Operation == "enqueue":
		got = jsonString(rec.Content)
	case rec.Type == "user" && rec.IsMeta && fromOutside(rec.Origin):
		got, _ = peerorigin.Unwrap(rec.Origin, jsonString(rec.Message.Content))
	case rec.Type == "attachment" && rec.Attachment.Type == "queued_command" && fromOutside(rec.Attachment.Origin):
		got = jsonString(rec.Attachment.Prompt)
	}
	got = strings.TrimSpace(got) // as Unwrap does
	return got != "" && got == strings.TrimSpace(text)
}

// fromOutside is the origin of a line that came through the socket from no
// Claude session: not a subagent's hand-back, not Claude's own SendMessage.
func fromOutside(origin json.RawMessage) bool {
	return peerorigin.IsPeer(origin) && !peerorigin.IsOwnSubagent(origin) && !peerorigin.IsCrossSession(origin)
}

// jsonString is "" for anything but a string.
func jsonString(raw json.RawMessage) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

// jsonLine is v, which always marshals, and a line feed.
func jsonLine(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("claude: encode %T: %v", v, err))
	}
	return append(b, '\n')
}
