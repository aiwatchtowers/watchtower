package sessionhost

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

	"watchtower/internal/peerorigin"
)

const (
	// claudeSendLimit bounds a whole Send: the last look at the transcript
	// falls on it.
	claudeSendLimit = 15 * time.Second
	// claudeAuthWait is how long Claude gets to refuse the token, which it
	// does by closing the connection. After it the line is written.
	claudeAuthWait = 200 * time.Millisecond
	// claudePollStep is the pause between two looks at the transcript.
	claudePollStep = 200 * time.Millisecond
	// claudeReadLimit bounds what is read of one transcript for one line.
	claudeReadLimit = 8 << 20
)

// claudeRoute gives a line to Claude Code through its messaging socket. The
// socket answers nothing, so the transcript has to show the line. The caller
// makes one call at a time, and no Send while a line is unconfirmed.
type claudeRoute struct {
	address func() (RegisterRouteMsg, bool) // read again during the wait: /clear moves the transcript
	dial    func(ctx context.Context, path string) (net.Conn, error)
	pending *claudePending // the one unconfirmed line
}

var _ lineRoute = (*claudeRoute)(nil)

// claudePending is a written line and the place its record comes after.
type claudePending struct {
	text, transcript string
	offset           int64
	sent             time.Time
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
func (r *claudeRoute) Send(ctx context.Context, text string) nativeResult {
	ctx, cancel := context.WithTimeout(ctx, claudeSendLimit)
	defer cancel()
	addr, ok := r.address()
	if !ok || !filepath.IsAbs(addr.Transcript) {
		return nativeNotSent
	}
	nc, err := r.dial(ctx, addr.Socket)
	if err != nil {
		return nativeNotSent
	}
	defer func() { _ = nc.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = nc.SetDeadline(time.Unix(1, 0)) })
	defer stop()

	if !claudeAccepts(nc, addr.Secret) || ctx.Err() != nil {
		return nativeNotSent
	}
	offset, err := transcriptSize(addr.Transcript)
	if err != nil {
		return nativeNotSent // the line could never be confirmed
	}
	p := &claudePending{text: text, transcript: addr.Transcript, offset: offset, sent: time.Now()}
	n, err := nc.Write(append(encode(claudeUserMsg{Type: "user",
		Message: claudeUserContent{Role: "user", Content: text}}), '\n'))
	if n == 0 {
		return nativeNotSent
	}
	r.pending = p
	if err != nil || !r.watch(p).wait(ctx) {
		return nativeUnknown
	}
	r.pending = nil
	return nativeSent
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
	if _, err := nc.Write(append(encode(claudeAuthMsg{Type: "auth", Token: secret}), '\n')); err != nil {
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
	address func() (RegisterRouteMsg, bool)
	line    *claudePending
	tails   []*claudeTail
}

func (r *claudeRoute) watch(p *claudePending) *claudeWatch {
	return &claudeWatch{address: r.address, line: p,
		tails: []*claudeTail{{path: p.transcript, start: p.offset, next: p.offset}}}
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
	if a, ok := w.address(); ok && filepath.IsAbs(a.Transcript) &&
		!slices.ContainsFunc(w.tails, func(t *claudeTail) bool { return t.path == a.Transcript }) {
		// Its size at the send is unknown, and a /resume leads to a file with
		// a past, so the time tells an older equal line apart.
		w.tails = append(w.tails, &claudeTail{path: a.Transcript, since: w.line.sent.Truncate(time.Millisecond)})
	}
	return slices.ContainsFunc(w.tails, func(t *claudeTail) bool { return t.confirms(w.line.text) })
}

// claudeTail reads the records appended to a transcript.
type claudeTail struct {
	path        string
	start, next int64     // next: the end of the last complete record read
	since       time.Time // older records do not count; zero = all do
}

func (t *claudeTail) confirms(text string) bool {
	size, err := transcriptSize(t.path)
	n := min(size, t.start+claudeReadLimit) - t.next
	if err != nil || n <= 0 {
		return false
	}
	buf, err := readAt(t.path, t.next, n)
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

func (t *claudeTail) recent(record []byte) bool {
	if t.since.IsZero() {
		return true
	}
	var rec struct {
		Timestamp time.Time `json:"timestamp"`
	}
	return json.Unmarshal(record, &rec) == nil && !rec.Timestamp.Before(t.since)
}

// transcriptSize is 0 for a file that is not there: Claude makes it with the
// session's first message.
func transcriptSize(path string) (int64, error) {
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("transcript: %w", err)
	case !info.Mode().IsRegular():
		return 0, errors.New("transcript: not a regular file")
	}
	return info.Size(), nil
}

func readAt(path string, offset, n int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("transcript: %w", err)
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, n)
	if _, err := f.ReadAt(buf, offset); err != nil {
		return nil, fmt.Errorf("transcript: %w", err)
	}
	return buf, nil
}

// claudeConfirms reports whether a transcript record shows that Claude has
// the line text. An enqueue names no sender; the lines of a subagent and of
// Claude's own SendMessage stand there inside a tag, so they never equal one
// of Watchtower's.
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
