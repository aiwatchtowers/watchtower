package agy

import (
	"bufio"
	"context"
	"errors"
	"hash/fnv"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"watchtower/internal/agentfiles"
	"watchtower/internal/sessionfeed"
)

// The feed reads agy's transcript_full.jsonl, a line for each step that
// ended. It only ever opens it for reading (FEED-01). What it knows between
// two reads is in the cursor, which the feed's caller keeps.

const (
	problemSuffix = ":feed-error"
	problemTitle  = "Couldn't read Antigravity's transcript"
	// agentSuffix is the same notice about a subagent's transcript.
	agentSuffix = ":feed-agent-error"
	problemText = "Part of this chat may be missing here; the terminal has all of it. Watchtower tries again by itself."
	// lostAgentText makes no promise: no later read takes that notice back.
	lostAgentText = "Part of this chat may be missing here; the terminal has all of it."
	formatSuffix  = ":feed-format"
	formatTitle   = "This Antigravity writes a chat format Watchtower does not know"
	tooLongTitle  = "A part of this chat is too long to show here"
	formatText    = "Part of this chat is not shown here; the terminal has all of it. A newer Watchtower may read it."
	// tailBytes before the cursor tell whether the file is still the one that was read.
	tailBytes = 4 << 10
	// lookback is how far before a cursor a call or a subagent is searched.
	lookback = 4 << 20
)

// errSubagent is a subagent's chat that could not be read.
var errSubagent = errors.New("couldn't read Antigravity's transcript of this agent")

// position is a cursor's content. failed, format and lost say which notices
// the caller has already.
type position struct {
	off            int64
	tail           uint64 // hash of the bytes before off
	failed, format bool
	lost           bool // see mapper.lostAgent
	broken         bool // not a mark of ours
}

func positionOf(c *sessionfeed.Cursor) position {
	if c == nil {
		return position{}
	}
	p := position{off: c.Offset}
	tail, flags, _ := strings.Cut(c.Mark, ".")
	var err, err2 error
	p.tail, err = strconv.ParseUint(tail, 10, 64)
	n, err2 := strconv.ParseUint(flags, 10, 3)
	p.failed, p.format, p.lost = n&1 != 0, n&2 != 0, n&4 != 0
	p.broken = err != nil || err2 != nil
	return p
}

func (p position) mark() string {
	flags := 0
	if p.failed {
		flags |= 1
	}
	if p.format {
		flags |= 2
	}
	if p.lost {
		flags |= 4
	}
	return strconv.FormatUint(p.tail, 10) + "." + strconv.Itoa(flags)
}

func tailHash(tail []byte) uint64 {
	h := fnv.New64a()
	_, _ = h.Write(tail)
	return h.Sum64()
}

// fits reports that f, of the given size, still has what p was read from, and
// gives the bytes before p.
func (p position) fits(f io.ReaderAt, size int64) (tail []byte, ok bool, err error) {
	switch {
	case p.off == 0:
		return nil, true, nil
	case p.broken || size < p.off:
		return nil, false, nil
	}
	tail = make([]byte, min(p.off, tailBytes))
	if n, err := f.ReadAt(tail, p.off-int64(len(tail))); n < len(tail) {
		return nil, false, err //nolint:wrapcheck // never shown
	}
	return tail, tailHash(tail) == p.tail, nil
}

// errRefused is a path that is no transcript of agy's: a link, or no file.
var errRefused = errors.New("not a plain file in the agent's folder")

// openTranscript opens a transcript for reading; a link or anything but a
// file is refused.
func openTranscript(path string) (*os.File, int64, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, 0, err //nolint:wrapcheck // never shown
	}
	st, err := f.Stat()
	if err == nil && !st.Mode().IsRegular() {
		err = errRefused
	}
	if err != nil {
		_ = f.Close()
		return nil, 0, err
	}
	return f, st.Size(), nil
}

// ReadConversation implements sessionfeed.PulledFeed. A transcript that is
// not there yet is an empty chat. One that was read before and is gone, cannot
// be read or has no step left leaves the caller what it has: the cursor stays,
// and one entry says so.
func (module) ReadConversation(ctx context.Context, c sessionfeed.Conversation, after *sessionfeed.Cursor) (*sessionfeed.Result, error) {
	p := positionOf(after)
	f, size, err := openTranscript(c.Path)
	if errors.Is(err, fs.ErrNotExist) && p.off == 0 {
		return &sessionfeed.Result{Mark: p.mark(), Unknown: map[string]int{}}, nil
	}
	if err != nil {
		return problem(c, p), nil
	}
	defer func() { _ = f.Close() }()
	return readChat(ctx, c, f, size, p)
}

// readChat reads c's transcript f, of the given size, on from p.
func readChat(ctx context.Context, c sessionfeed.Conversation, f io.ReaderAt, size int64, p position) (*sessionfeed.Result, error) {
	tail, fits, err := p.fits(f, size)
	if err != nil {
		return problem(c, p), nil //nolint:nilerr // the feed says it, the cursor stays
	}
	from := p
	if !fits {
		from, tail = position{}, nil
	}
	m := newMapper(c.AgentSessionID)
	m.told, m.lost, m.tail = from.format, from.lost, tail
	if !c.MainOnly { // it opens the child's transcript
		m.started = func(child string) (time.Time, bool, error) { return startedBy(c, child) }
	}
	if from.off > 0 {
		m.earlier = func() (*mapper, error) {
			e := newMapper(c.AgentSessionID)
			e.refsOnly, e.started = true, m.started
			// The first line is most likely cut: it does not decode.
			_, err := e.read(ctx, f, max(0, from.off-lookback), from.off)
			return e, err
		}
	}
	end, err := m.read(ctx, f, from.off, size)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err == nil {
		err = m.failed
	}
	if err != nil || !fits && !m.known {
		return problem(c, p), nil //nolint:nilerr // the feed says it, the cursor stays
	}
	if from.off == 0 && end > 0 && !m.known {
		m.partial = true
		m.otherFormat(m.at) // no step in the whole file
	}
	m.end()
	// The hash is of what was read, not of the file as it is by now: a change
	// in between shows at the next read.
	next := position{off: end, format: m.told, lost: m.lost, tail: tailHash(m.tail)}
	if fits && p.failed {
		m.put(notice(problemSuffix, "Antigravity's transcript is readable again", ""))
	}
	res := m.result()
	res.Offset, res.Mark, res.Replaced = end, next.mark(), !fits
	return res, nil
}

// problem is a read that gave nothing: the caller stays at p.
func problem(c sessionfeed.Conversation, p position) *sessionfeed.Result {
	m := newMapper(c.AgentSessionID)
	m.partial = true
	if !p.failed {
		m.put(notice(problemSuffix, problemTitle, problemText))
	}
	res := m.result()
	p.failed = true
	res.Offset, res.Mark = p.off, p.mark()
	if p.broken {
		res.Mark = "" // still no mark of ours: the next good read starts over
	}
	return res
}

func notice(suffix, title, text string) sessionfeed.Entry {
	return sessionfeed.Entry{ID: suffix, Kind: sessionfeed.KindEvent, At: time.Now().UTC(), Title: title, Text: text}
}

const readBuffer = 64 << 10

// tailReader keeps the last bytes read through it: enough for the tailBytes
// before any place in a readBuffer behind it.
type tailReader struct {
	r    io.Reader
	last []byte
}

func (t *tailReader) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	t.last = append(t.last, p[:n]...)
	const keep = readBuffer + tailBytes
	if len(t.last) > 2*keep {
		t.last = append(t.last[:0], t.last[len(t.last)-keep:]...)
	}
	return n, err //nolint:wrapcheck // the reader's own
}

// read maps the whole lines of f in [from, to) and returns the end of the
// last one: a line agy is still writing waits for the next read. m.tail goes
// with it: the bytes before from, then the bytes before the end.
func (m *mapper) read(ctx context.Context, f io.ReaderAt, from, to int64) (int64, error) {
	seen := &tailReader{r: io.NewSectionReader(f, from, to-from), last: slices.Clone(m.tail)}
	br := bufio.NewReaderSize(seen, readBuffer)
	for {
		if err := ctx.Err(); err != nil {
			return from, err //nolint:wrapcheck // the caller's own
		}
		line, n, complete, err := agentfiles.NextLine(br, sessionfeed.MaxLineBytes)
		if !complete {
			if errors.Is(err, io.EOF) {
				err = nil
			}
			return from, err //nolint:wrapcheck // never shown
		}
		m.line(from, line)
		from += n
		before := seen.last[:len(seen.last)-br.Buffered()]
		m.tail = append(m.tail[:0], before[max(0, len(before)-tailBytes):]...)
	}
}

// childID is the subagent a marker id names.
func childID(id string) (string, bool) {
	child, ok := strings.CutPrefix(id, markerPrefix)
	return child, ok && conversationRe.MatchString(child)
}

// ReadSubagent implements sessionfeed.PulledFeed. Only the marker's id is
// used, never a path a transcript names, and only a chat that c's agent opened
// itself is shown: its first step is a message from c.
func (module) ReadSubagent(ctx context.Context, c sessionfeed.Conversation, id string) (*sessionfeed.Result, error) {
	child, ok := childID(id)
	if !ok {
		return nil, nil
	}
	path, err := childTranscript(c, child)
	if err != nil {
		return nil, errSubagent
	}
	f, size, err := openTranscript(path)
	if err != nil {
		return nil, errSubagent
	}
	defer func() { _ = f.Close() }()
	m := newMapper(child)
	m.parent = c.AgentSessionID
	end, err := m.read(ctx, f, 0, size)
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case err != nil:
		return nil, errSubagent
	case end > 0 && !m.ofParent:
		return nil, nil
	}
	m.end()
	res := m.result()
	res.Offset = end
	return res, nil
}

// logsIn is where agy keeps the transcripts of conversation id.
func logsIn(brain, id string) string { return filepath.Join(brain, id, ".system_generated", "logs") }

// childTranscript is the transcript of c's subagent, in the folder of
// conversations c's own is in. No link may lead out of it: errRefused.
func childTranscript(c sessionfeed.Conversation, child string) (string, error) {
	brain, ok := strings.CutSuffix(filepath.Dir(c.Path), logsIn(string(filepath.Separator), c.AgentSessionID))
	if !ok || c.AgentSessionID == "" {
		return "", errRefused
	}
	brain, err := filepath.EvalSymlinks(brain)
	if err != nil {
		return "", err //nolint:wrapcheck // never shown
	}
	return plainTranscript(brain, child)
}

// plainTranscript is conversation id's transcript in the resolved folder
// brain, with no link on the way: errRefused.
func plainTranscript(brain, id string) (string, error) {
	path := filepath.Join(logsIn(brain, id), fullTranscript)
	resolved, err := filepath.EvalSymlinks(path)
	var onDisk *fs.PathError
	switch {
	case errors.As(err, &onDisk):
		return "", err //nolint:wrapcheck // as above
	case err != nil || resolved != path: // any other error is a loop of links
		return "", errRefused
	}
	return path, nil
}

// startedBy reports that c's agent started child, and when: the first step of
// child's transcript is a message from c. A transcript that is not there or is
// refused proves nothing; one that cannot be read is an error.
func startedBy(c sessionfeed.Conversation, child string) (at time.Time, ok bool, err error) {
	if !conversationRe.MatchString(child) {
		return time.Time{}, false, nil
	}
	path, err := childTranscript(c, child)
	var f *os.File
	var size int64
	if err == nil {
		f, size, err = openTranscript(path)
	}
	switch {
	case errors.Is(err, errRefused), errors.Is(err, fs.ErrNotExist),
		errors.Is(err, syscall.ENOTDIR), errors.Is(err, syscall.ELOOP):
		return time.Time{}, false, nil
	case err != nil:
		return time.Time{}, false, err
	}
	defer func() { _ = f.Close() }()
	return firstFrom(f, size, c.AgentSessionID)
}

// firstFrom reports that transcript f begins with a message from sender, and when.
func firstFrom(f io.ReaderAt, size int64, sender string) (at time.Time, ok bool, err error) {
	br := bufio.NewReader(io.NewSectionReader(f, 0, min(size, sessionfeed.MaxLineBytes)))
	line, _, complete, err := agentfiles.NextLine(br, sessionfeed.MaxLineBytes)
	if !complete {
		if errors.Is(err, io.EOF) {
			err = nil
		}
		return time.Time{}, false, err //nolint:wrapcheck // never shown
	}
	s, kind := decodeStep(line)
	from, _, ok := s.message()
	return s.at(), ok && kind == lineStep && s.Type == stepSystem && from == sender, nil
}

// lastModel is the model of the transcript's last answer, "" when its last
// sessionfeed.MaxLineBytes hold none.
func lastModel(path string) (string, error) {
	f, size, err := openTranscript(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	from := max(0, size-sessionfeed.MaxLineBytes)
	br := bufio.NewReaderSize(io.NewSectionReader(f, from, size-from), 64<<10)
	model := ""
	for {
		// The first line may be cut: it does not decode.
		line, _, complete, err := agentfiles.NextLine(br, sessionfeed.MaxLineBytes)
		if !complete {
			if errors.Is(err, io.EOF) {
				err = nil
			}
			return model, err //nolint:wrapcheck // names the read
		}
		if s, kind := decodeStep(line); kind == lineStep && s.Type == stepModel && s.Model != "" {
			model = s.Model
		}
	}
}
