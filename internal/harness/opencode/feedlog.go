package opencode

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"hash/fnv"
	"io"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"watchtower/internal/agentfiles"
	"watchtower/internal/sessionfeed"
)

const (
	// logName is the plugin's log of the session's durable events.
	logName = "events.jsonl"
	// maxLog bounds what is read of the log: the plugin stops at 64 MiB, so
	// a longer file is not its work alone.
	maxLog = 80 << 20
	// lookback is how far before a cursor a call or a marker is searched.
	lookback = 4 << 20
	// headSeq is the last seq a new conversation's first prompt was seen
	// at: a log that starts later, or with another event, has lost its head.
	headSeq = 16
	// reopened is how long nobody has read a chat when the next read counts
	// as an open: a pane on screen asks every few seconds.
	reopened = time.Minute
	// midwayEvery is the wait for a log that stands still in the middle of
	// an answer: most often only the model is slow.
	midwayEvery = 5 * time.Minute
)

// logPos is how far the log is read. Its mark travels in the feed's
// cursor, so another process reads on from it.
type logPos struct {
	off int64 // the end of the last complete line read
	// seq is the highest seq read, -1 for none; back is how far before off
	// its line starts: that line is what a cursor is checked against.
	seq, back int64
	exported  int64 // when an export last ended (Unix seconds), 0 never
	owed      bool  // the entries miss something only an export has
	failed    bool  // and the cursor's caller was told so
	truncated bool  // the plugin stopped writing the log
	// unchecked: no export has said yet whether the log has everything. A
	// plugin that died leaves a log that only looks whole.
	unchecked bool
	// behind: an export had more after the last entry of the log, which is
	// followed through the export until it has caught up.
	behind bool
	// midway names the answer an export had more of than the log while it was
	// being written (answerKey), until the log has its end; 0 none. stirred
	// is when the log last went on since.
	midway, stirred int64
	digest          int64 // what the last export had over the log (view.digest)
	seen            int64 // when the cursor was given out (Unix seconds)
}

func start() logPos { return logPos{seq: -1, unchecked: true} }

func (p logPos) mark() string {
	flags := 0
	for i, f := range []bool{p.owed, p.failed, p.truncated, p.unchecked, p.behind} {
		if f {
			flags |= 1 << i
		}
	}
	var b strings.Builder
	for i, n := range []int64{p.seq + 1, p.back, p.exported, int64(flags), p.digest, p.seen, p.midway, p.stirred} {
		if i > 0 {
			b.WriteByte('.')
		}
		b.WriteString(strconv.FormatInt(n, 10))
	}
	return b.String()
}

// scanAt is scan at now: a log that went on in the middle of an answer
// starts the wait for its end again.
func (p *logPos) scanAt(ctx context.Context, now time.Time, f *os.File, m *mapper, lines *atomic.Int64) error {
	seq := p.seq
	err := p.scan(ctx, f, m, lines)
	if p.midway != 0 && p.seq != seq {
		p.stirred = now.Unix()
	}
	return err
}

// answerKey is an answer's id in a cursor, never 0.
func answerKey(id string) int64 {
	h := fnv.New32a()
	_, _ = io.WriteString(h, id) // a hash takes every write
	return max(1, int64(h.Sum32()))
}

// ends reports that nothing more comes of the answer: its own end, or the
// turn's.
func (l logLine) ends(answer int64) bool {
	switch l.Type {
	case "session.execution.succeeded", "session.execution.failed", "session.execution.interrupted":
		return true
	case "session.step.ended", "session.step.failed":
		var d struct {
			Message string `json:"assistantMessageID"`
		}
		return json.Unmarshal(l.Data, &d) == nil && answerKey(d.Message) == answer
	}
	return false
}

// again asks for a check where one export was not the last word: nobody read
// the chat for a while, so it is opened again, or the log stands still in the
// middle of an answer.
func (p *logPos) again(now time.Time) {
	p.unchecked = p.unchecked || p.seen > 0 && now.Sub(time.Unix(p.seen, 0)) >= reopened ||
		p.midway != 0 && now.Sub(time.Unix(max(p.exported, p.stirred), 0)) >= midwayEvery
}

// positionOf reads a cursor back; false when its mark is not mark's. A mark
// of four parts is an older Watchtower's: it goes on, with a check.
func positionOf(c sessionfeed.Cursor) (logPos, bool) {
	parts := strings.Split(c.Mark, ".")
	if len(parts) != 8 && len(parts) != 4 || c.Offset < 0 {
		return start(), false
	}
	var n [8]int64
	for i, s := range parts {
		v, err := strconv.ParseInt(s, 10, 64)
		if err != nil || v < 0 {
			return start(), false
		}
		n[i] = v
	}
	if n[0] > maxSeq+1 || n[1] > c.Offset || (n[0] == 0) != (n[1] == 0) || n[3] > 31 {
		return start(), false
	}
	return logPos{off: c.Offset, seq: n[0] - 1, back: n[1], exported: n[2],
		owed: n[3]&1 != 0, failed: n[3]&2 != 0, truncated: n[3]&4 != 0, unchecked: n[3]&8 != 0 || len(parts) == 4,
		behind: n[3]&16 != 0, digest: n[4], seen: n[5], midway: n[6], stirred: n[7]}, true
}

// openLog opens the log for reading. The agent can write beside it, so a
// link or anything but a file is no log: nil, like a missing one.
func openLog(path string) *os.File {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		_ = f.Close()
		return nil
	}
	return f
}

// fits reports that f still has what p was read from: the line p names is
// there and carries its seq.
func (p logPos) fits(f *os.File, conv string) bool {
	if p.off == 0 {
		return true
	}
	if f == nil {
		return false
	}
	if st, err := f.Stat(); err != nil || st.Size() < p.off {
		return false
	}
	if p.seq < 0 {
		return true // no line of this conversation was read: any new one shows its head
	}
	br := bufio.NewReader(io.NewSectionReader(f, p.off-p.back, p.back))
	raw, _, complete, err := agentfiles.NextLine(br, sessionfeed.MaxLineBytes)
	if err != nil || !complete {
		return false
	}
	var l logLine
	if json.Unmarshal(raw, &l) != nil {
		return false
	}
	seq, ok := l.of(conv)
	return ok && seq == p.seq
}

// scan maps the complete lines of f after p into m and moves p past them. A
// line it cannot read costs that line; a step in seq, a lost head and the
// plugin's truncated marker are left in p. lines counts what it decoded.
func (p *logPos) scan(ctx context.Context, f *os.File, m *mapper, lines *atomic.Int64) error {
	if f == nil || p.off >= maxLog {
		p.truncated = p.truncated || p.off >= maxLog
		return nil
	}
	br := bufio.NewReaderSize(io.NewSectionReader(f, p.off, maxLog-p.off), 64<<10)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		raw, n, complete, err := agentfiles.NextLine(br, sessionfeed.MaxLineBytes)
		if !complete {
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			// A cut line at the end is still being written. Past maxLog it
			// is only cut by the reader.
			if st, serr := f.Stat(); serr == nil && st.Size() > maxLog {
				p.truncated = true
			}
			return nil
		}
		lineStart := p.off
		p.off += n
		p.back += n
		if p.seq < 0 {
			p.back = 0
		}
		if raw == nil {
			m.skipped++
			continue
		}
		lines.Add(1)
		var l logLine
		if json.Unmarshal(raw, &l) != nil {
			m.skipped++
			continue
		}
		if l.Truncated {
			p.truncated = true
			continue
		}
		seq, ok := l.of(m.conv)
		switch {
		case ok:
		case l.Durable != nil && l.Durable.Seq != nil && l.Durable.AggregateID != m.conv:
			continue // another conversation of the tab
		case l.Durable == nil && l.Type != "":
			m.unknownKind(l.Type)
			continue
		default:
			m.skipped++
			continue
		}
		switch {
		case p.seq < 0:
			p.owed = p.owed || (seq != 0 && (seq > headSeq || l.Type != "session.inbox.enqueued"))
		case seq > p.seq+1:
			p.owed = true
		}
		// A relaunched plugin can log events again: they map onto the same
		// ids, and the highest seq stays the measure of a gap.
		if seq > p.seq {
			p.seq, p.back = seq, p.off-lineStart
		}
		if p.midway != 0 && l.ends(p.midway) {
			p.midway, p.stirred = 0, 0
		}
		m.event(l)
	}
}

// earlierIn maps the part of f just before off, for mapper.earlier.
func earlierIn(f *os.File, conv string, off int64) func() *mapper {
	return func() *mapper {
		m := newMapper(conv)
		if f == nil || off <= 0 {
			return m
		}
		from := max(0, off-lookback)
		br := bufio.NewReaderSize(io.NewSectionReader(f, from, off-from), 64<<10)
		if from > 0 { // most likely inside a line
			if _, _, _, err := agentfiles.NextLine(br, sessionfeed.MaxLineBytes); err != nil {
				return m
			}
		}
		for {
			raw, _, complete, _ := agentfiles.NextLine(br, sessionfeed.MaxLineBytes)
			if !complete {
				return m
			}
			var l logLine
			if json.Unmarshal(raw, &l) != nil {
				continue
			}
			if _, ok := l.of(conv); ok {
				m.event(l)
			}
		}
	}
}
