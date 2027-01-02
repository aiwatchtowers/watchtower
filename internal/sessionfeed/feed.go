package sessionfeed

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/agentfiles"
	"watchtower/internal/harness"
	"watchtower/internal/rollout"
)

// Conversation is one agent conversation of a tab, in ledger order.
type Conversation struct {
	AgentSessionID, Path string
	// Harness is the agent that wrote Path; "" reads as Claude Code. Any
	// other harness's transcript is read by that module itself (PulledFeed)
	// or is a rollout, read with the module's dialect (rolloutsOf): one with
	// neither fails the read.
	Harness harness.ID
	// Env is where a PulledFeed finds its CLI, set by the module's adapter;
	// nil when no program may be started for this conversation.
	Env *harness.Env
	// FollowUp tells a PulledFeed that the caller has shown entries of this
	// chat that the last answer lacked (BuildTailContext).
	FollowUp bool
	// MainOnly tells a PulledFeed that no sub-agent's transcript may be
	// opened, also not to learn whose it is (ReadMain).
	MainOnly bool
	// LogEnough tells a PulledFeed that a log that looks whole is enough: no
	// program is asked whether it is. One with a hole is asked for at each read,
	// and what no export of that read filled is Partial.
	LogEnough bool
}

// Rollout reports that c is read with a harness module's rollout dialect
// rather than as a Claude Code transcript.
func (c Conversation) Rollout() bool { return c.harnessID() != claudeID }

// harnessID is c's harness; a conversation that names none is Claude Code's.
func (c Conversation) harnessID() harness.ID {
	if c.Harness == "" {
		return claudeID
	}
	return c.Harness
}

// known reports ErrNoDialect for a harness whose records this package
// cannot read: the line readers (LiveOf, TestOutput, FindSubagent) know the
// Claude transcript and the Codex rollout only (LiveOf also a dialect with
// LiveRollouts), so any other harness fails
// instead of being parsed as a rollout.
func (c Conversation) known() error {
	if !c.Rollout() || c.Harness == codexID {
		return nil
	}
	return fmt.Errorf("%w: %s", ErrNoDialect, c.Harness)
}

// Cursor marks how far a caller has read: a conversation and a byte offset
// into its transcript. Encoded "conv:offset", or "conv:offset@mark" for a
// PulledFeed, whose mark only its module reads.
type Cursor struct {
	Conv   string
	Offset int64
	Mark   string
}

var cursorMarkRe = regexp.MustCompile(`^[0-9.]{1,100}$`)

// ParseCursor decodes a Cursor's String.
func ParseCursor(s string) (Cursor, error) {
	i := strings.LastIndex(s, ":")
	if i <= 0 {
		return Cursor{}, fmt.Errorf("bad cursor %q: want conv:offset", s)
	}
	offset, mark, marked := strings.Cut(s[i+1:], "@")
	if marked && !cursorMarkRe.MatchString(mark) {
		return Cursor{}, fmt.Errorf("bad cursor %q: malformed mark", s)
	}
	off, err := strconv.ParseInt(offset, 10, 64)
	if err != nil || off < 0 {
		return Cursor{}, fmt.Errorf("bad cursor %q: offset must be a non-negative integer", s)
	}
	return Cursor{Conv: s[:i], Offset: off, Mark: mark}, nil
}

func (c Cursor) String() string {
	s := c.Conv + ":" + strconv.FormatInt(c.Offset, 10)
	if c.Mark != "" {
		s += "@" + c.Mark
	}
	return s
}

// AskLookup resolves an owner ask of the session's own workbench to its title
// and rendered answer; ok is false when the ask is unknown.
type AskLookup func(id int64) (title, answerText string, ok bool)

// Feed is the result of Build. Subagents lists every subagent marker of all
// conversations given, with fresh status from the sidecar meta files, even
// those before the cursor. Skipped and Unknown count only what this call read.
type Feed struct {
	Entries   []Entry
	Subagents []Entry
	Cursor    Cursor
	Skipped   int
	Unknown   map[string]int
	// Replaced lists the conversations of which Entries holds everything
	// though after pointed into them: the caller drops what it has of them.
	Replaced []string
	// Partial: a PulledFeed could not read all of a conversation.
	Partial bool
}

// ErrPartialPage is an earlier page whose end is not in what could be read of
// the chat just now. Asking again can answer.
var ErrPartialPage = errors.New("the chat could not be read in full, so its earlier page is not known now")

// Build assembles the chat of the conversations in ledger order. With after,
// conversations before after.Conv are not read, that one is read from
// after.Offset and later ones from 0. An entry whose record lies after the
// cursor is emitted with its original ID (a streamed message that grew);
// callers upsert by ID. Task notifications get their result from the
// agents' sidecar transcripts (fillTaskResults).
func Build(convs []Conversation, after *Cursor, asks AskLookup) (*Feed, error) {
	return BuildContext(context.Background(), convs, after, asks)
}

// BuildContext is Build that ends with ctx: where a PulledFeed waits on its CLI,
// and between two reads of a transcript.
func BuildContext(ctx context.Context, convs []Conversation, after *Cursor, asks AskLookup) (*Feed, error) {
	feed, dirs, err := build(ctx, convs, after, asks)
	if err != nil {
		return nil, err
	}
	fillTaskResultsOf(feed.Entries, dirs)
	return feed, nil
}

// BuildTail is Build keeping only TailPage(before, n) of the entries; the
// sidecar transcripts are read only for task notifications on that page. It
// also returns the id to pass as before for the next older page.
func BuildTail(convs []Conversation, after *Cursor, asks AskLookup, before string, n int) (*Feed, string, error) {
	return BuildTailContext(context.Background(), convs, after, asks, before, n)
}

// BuildTailContext is BuildTail under ctx, as BuildContext.
func BuildTailContext(ctx context.Context, convs []Conversation, after *Cursor, asks AskLookup, before string, n int) (*Feed, string, error) {
	feed, dirs, err := build(ctx, convs, after, asks)
	if err != nil {
		return nil, "", err
	}
	start, end, err := tailBounds(feed.Entries, before, n)
	if errors.Is(err, errNoEntry) && slices.ContainsFunc(convs, Conversation.Pulled) {
		convs = slices.Clone(convs)
		for i := range convs {
			convs[i].FollowUp = true
		}
		if feed, dirs, err = build(ctx, convs, after, asks); err != nil {
			return nil, "", err
		}
		start, end, err = tailBounds(feed.Entries, before, n)
	}
	if err != nil {
		if feed.Partial && errors.Is(err, errNoEntry) {
			err = ErrPartialPage
		}
		return nil, "", err
	}
	nextBefore := ""
	if start > 0 {
		nextBefore = feed.Entries[start].ID
	}
	feed.Entries = feed.Entries[start:end]
	fillTaskResultsOf(feed.Entries, dirs[start:end])
	return feed, nextBefore, nil
}

// build is Build without the task results; dirs holds the session directory
// of each entry's conversation (the sidecar root fillTaskResults reads; ""
// for a PulledFeed, which has none).
func build(ctx context.Context, convs []Conversation, after *Cursor, asks AskLookup) (*Feed, []string, error) {
	feed := &Feed{Unknown: map[string]int{}}
	var dirs []string
	if after != nil {
		feed.Cursor = *after
	}
	afterIdx := cursorIndex(convs, after)
	subIdx := map[string]int{} // marker id -> index in feed.Subagents
	addSubagents := func(es []Entry, parsed bool) {
		for _, e := range es {
			if e.Kind != KindSubagent {
				continue
			}
			if i, ok := subIdx[e.ID]; ok {
				if parsed {
					feed.Subagents[i] = e
				}
				continue
			}
			subIdx[e.ID] = len(feed.Subagents)
			feed.Subagents = append(feed.Subagents, e)
		}
	}
	read := false // an earlier conversation counts as read
	for i, c := range convs {
		if afterIdx >= 0 && i < afterIdx {
			addSubagents(subagentMarkers(c), false)
			read = true
			continue
		}
		var from *Cursor
		start := int64(0)
		if i == afterIdx {
			from, start = after, after.Offset
		}
		res, err := readConversation(ctx, c, from)
		if err != nil {
			return nil, nil, err
		}
		if res == nil {
			addSubagents(subagentMarkers(c), false)
			continue
		}
		dir := ""
		if c.Pulled() {
			if from != nil {
				read = false // its offset can be 0 on a read on: no new conversation
			}
		} else {
			dir = strings.TrimSuffix(c.Path, ".jsonl")
			ResolveSubagents(dir, res.Entries)
		}
		addSubagents(res.Entries, true)
		addSubagents(subagentMarkers(c), false)
		if read && start == 0 {
			feed.Entries = append(feed.Entries, separatorEntry(c.AgentSessionID, res.Entries))
			dirs = append(dirs, dir)
		}
		read = true
		feed.Entries = append(feed.Entries, res.Entries...)
		for range res.Entries {
			dirs = append(dirs, dir)
		}
		feed.Cursor = Cursor{Conv: c.AgentSessionID, Offset: res.Offset, Mark: res.Mark}
		if from != nil && res.Replaced {
			feed.Replaced = append(feed.Replaced, c.AgentSessionID)
		}
		feed.Partial = feed.Partial || res.Partial
		feed.Skipped += res.Skipped
		addCounts(feed.Unknown, res.Unknown)
	}
	fillAskAnswers(feed.Entries, asks)
	return feed, dirs, nil
}

// fillTaskResultsOf runs fillTaskResults over each run of entries of one
// session directory, reading each sidecar transcript once.
func fillTaskResultsOf(entries []Entry, dirs []string) {
	cache := map[string][]handback{} // sidecar path -> handbacks
	for i := 0; i < len(entries); {
		j := i + 1
		for j < len(entries) && dirs[j] == dirs[i] {
			j++
		}
		fillTaskResults(dirs[i], entries[i:j], cache)
		i = j
	}
}

// maxTaskResultRunes caps a task result taken from a subagent report.
const maxTaskResultRunes = 600

// fillTaskResults gives a task notification whose result is only the delivery
// boilerplate the first paragraph of the agent's own SubagentHandback message,
// read from its sidecar transcript (the meta file names the agent by
// tool_use_id). Without a handback the result stays "": the parent's tool
// result is a launch notice, never a report. Enrichment is best-effort: a
// sidecar that cannot be read is logged and leaves the notice's own text.
func fillTaskResults(sessionDir string, entries []Entry, cache map[string][]handback) {
	if sessionDir == "" {
		return
	}
	var metas map[string]subagentMeta
	for i := range entries {
		t := entries[i].Task
		if t == nil || t.Result != "" || t.ToolUseID == "" {
			continue
		}
		if metas == nil {
			metas, _ = readMetas(sessionDir)
		}
		m, ok := metas[t.ToolUseID]
		if !ok {
			continue
		}
		path := filepath.Join(sessionDir, "subagents", "agent-"+m.agentID+".jsonl")
		hbs, seen := cache[path]
		if !seen {
			var err error
			if hbs, err = scanHandbacks(path); err != nil {
				log.Printf("sessionfeed: task result of %s: %v", filepath.Base(path), err)
				hbs = nil
			}
			cache[path] = hbs
		}
		// A resumed agent hands back more than once: the notification takes
		// the latest handback made at or before it.
		for j := len(hbs) - 1; j >= 0; j-- {
			if hbs[j].at.IsZero() || entries[i].At.IsZero() || !hbs[j].at.After(entries[i].At) {
				t.Result = taskResultOf(hbs[j].text)
				break
			}
		}
	}
}

// handback is one SubagentHandback message of a sidecar transcript.
type handback struct {
	at   time.Time
	text string
}

// openSidecar opens a subagent transcript; a seam for tests that count opens.
var openSidecar = os.Open

// lstatSidecar stats a subagent transcript; a seam for tests that inject an error.
var lstatSidecar = os.Lstat

// scanHandbacks lists the SubagentHandback messages of a subagent transcript
// in file order, decoding only the lines that name the tool. A missing or
// non-regular file has none; a file that fails to stat, open or read is an
// error.
func scanHandbacks(path string) ([]handback, error) {
	fi, err := lstatSidecar(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, nil
	}
	f, err := openSidecar(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var out []handback
	br := bufio.NewReaderSize(f, 64<<10)
	for {
		raw, _, complete, err := agentfiles.NextLine(br, MaxLineBytes)
		if !complete {
			if err != nil && !errors.Is(err, io.EOF) {
				return nil, err
			}
			return out, nil // EOF, or a partial last line still being written
		}
		if raw == nil || !bytes.Contains(raw, []byte(handbackTool)) {
			continue
		}
		var rec record
		if json.Unmarshal(raw, &rec) != nil || rec.Type != "assistant" {
			continue
		}
		var blocks []block
		if json.Unmarshal(rec.Message.Content, &blocks) != nil {
			continue
		}
		at, _ := time.Parse(time.RFC3339Nano, rec.Timestamp)
		for _, b := range blocks {
			if b.Type != "tool_use" || b.Name != handbackTool {
				continue
			}
			var in struct {
				Message string `json:"message"`
			}
			if json.Unmarshal(b.Input, &in) == nil && strings.TrimSpace(in.Message) != "" {
				out = append(out, handback{at: at, text: in.Message})
			}
		}
	}
}

// firstParagraph is text up to its first blank (whitespace-only) line.
func firstParagraph(text string) string {
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(text), "\n") {
		if strings.TrimSpace(l) == "" {
			break
		}
		out = append(out, strings.TrimRight(l, "\r"))
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// taskResultOf is the text a task card shows for a handback: its first
// paragraph, cut to maxTaskResultRunes.
func taskResultOf(text string) string {
	return clipRunes(firstParagraph(text), maxTaskResultRunes)
}

func clipRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// cursorIndex is the index of the conversation the cursor points into, or -1.
func cursorIndex(convs []Conversation, after *Cursor) int {
	if after == nil {
		return -1
	}
	idx := -1
	for i, c := range convs {
		if c.AgentSessionID == after.Conv {
			idx = i
		}
	}
	return idx
}

// fillAskAnswers replaces the title and text of ask-answer entries with the
// looked-up values, when the lookup knows the ask.
func fillAskAnswers(entries []Entry, asks AskLookup) {
	if asks == nil {
		return
	}
	for i := range entries {
		e := &entries[i]
		if e.Kind != KindAskAnswer {
			continue
		}
		if title, text, ok := asks(e.AskID); ok {
			e.Title, e.Text = title, text
		}
	}
}

// readConversation reads c from after (nil = from its start): a PulledFeed's
// by its module, any other from its file. Answers that say nothing are left
// out (withoutSilent).
func readConversation(ctx context.Context, c Conversation, after *Cursor) (*Result, error) {
	var (
		res *Result
		err error
	)
	if p, ok := pulledOf(c); ok {
		res, err = p.ReadConversation(ctx, c, after)
	} else {
		var start int64
		if after != nil {
			start = after.Offset
		}
		res, err = parseFile(ctx, c, start)
	}
	return withoutSilent(c.harnessID(), res), err
}

// parseFile parses a conversation's transcript from byte offset start. A
// missing or non-regular file yields nil, not an error. The read ends with ctx.
func parseFile(ctx context.Context, c Conversation, start int64) (*Result, error) {
	fi, err := os.Lstat(c.Path)
	if errors.Is(err, os.ErrNotExist) || (err == nil && !fi.Mode().IsRegular()) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("transcript %s: %w", filepath.Base(c.Path), err)
	}
	if c.Rollout() {
		return parseCodexFile(ctx, c, start)
	}
	f, err := os.Open(c.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("transcript %s: %w", filepath.Base(c.Path), err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return nil, fmt.Errorf("transcript %s: %w", filepath.Base(c.Path), err)
	}
	res, err := Parse(ctxReader{ctx, f}, start, c.AgentSessionID)
	if err != nil {
		return nil, err
	}
	res.pastEnd = !lineEndsAt(f, start)
	return res, nil
}

// lineEndsAt reports whether f has a line end right before offset, as it has
// at every offset a read of it gave.
func lineEndsAt(f io.ReaderAt, offset int64) bool {
	if offset == 0 {
		return true
	}
	b := []byte{0}
	n, _ := f.ReadAt(b, offset-1)
	return n == 1 && b[0] == '\n'
}

// lastByte drops what is written to it but the last byte.
type lastByte byte

func (b *lastByte) Write(p []byte) (int, error) {
	if len(p) > 0 {
		*b = lastByte(p[len(p)-1])
	}
	return len(p), nil
}

// The Unknown keys of a compressed rollout that gave no entries.
const (
	unreadZstd   = "<zstd>"
	tooLargeZstd = "<zstd-too-large>"
)

// parseCodexFile parses a rollout, plain or zstd-compressed, from byte offset
// start. A compressed rollout's offsets count decompressed bytes; one that
// does not decode yields no entries and is counted under Unknown "<zstd>",
// like before it was read; one that expands past rollout.MaxDecompressed
// under "<zstd-too-large>". A read that ctx ended is an error for both.
func parseCodexFile(ctx context.Context, c Conversation, start int64) (*Result, error) {
	rc, compressed, err := rollout.Open(c.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("transcript %s: %w", filepath.Base(c.Path), err)
	}
	defer func() { _ = rc.Close() }()
	if !compressed {
		f := rc.(*os.File) // rollout.Open returns a plain file as itself
		if _, err := f.Seek(start, io.SeekStart); err != nil {
			return nil, fmt.Errorf("transcript %s: %w", filepath.Base(c.Path), err)
		}
		res, err := parseRollout(c.Harness, ctxReader{ctx, rc}, start, c.AgentSessionID)
		if err != nil {
			return nil, err
		}
		res.pastEnd = !lineEndsAt(f, start)
		return res, nil
	}
	plain := ctxReader{ctx, rc}
	last := lastByte('\n')
	_, err = io.CopyN(&last, plain, start)
	if errors.Is(err, io.EOF) {
		// A cursor past the end reads nothing, as on a plain file.
		return &Result{Offset: start, Unknown: map[string]int{}, pastEnd: true}, nil
	}
	if err == nil {
		var res *Result
		if res, err = parseRollout(c.Harness, plain, start, c.AgentSessionID); err == nil {
			res.pastEnd = last != '\n'
			return res, nil
		}
		if errors.Is(err, ErrNoCodexModule) || errors.Is(err, ErrNoDialect) {
			return nil, fmt.Errorf("transcript %s: %w", filepath.Base(c.Path), err)
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	key := unreadZstd
	if errors.Is(err, rollout.ErrTooLarge) {
		key = tooLargeZstd
	}
	return &Result{Offset: start, Unknown: map[string]int{key: 1}}, nil
}

// subagentMarkers lists a conversation's subagents for the feed: Claude's
// from the sidecar meta files, any other's from its file's live agents (for
// Codex the same set FindSubagent opens), bounded to the live window. A file
// with no readable activity lists none.
func subagentMarkers(c Conversation) []Entry {
	if !c.Rollout() {
		return metaMarkers(strings.TrimSuffix(c.Path, ".jsonl"), c.AgentSessionID)
	}
	live, err := LiveOf(c, false, time.Now())
	if err != nil {
		return nil
	}
	return liveMarkers(live, c.AgentSessionID)
}

// liveMarkers turns a snapshot's agents into marker entries of conv.
func liveMarkers(live *Live, conv string) []Entry {
	var out []Entry
	for _, a := range live.Agents {
		ref := a.Ref
		ref.StartedAt = a.StartedAt
		out = append(out, Entry{ID: ref.ToolUseID, Kind: KindSubagent, Subagent: &ref, At: a.StartedAt, Conversation: conv})
	}
	return out
}

// LocateAll finds the main transcripts of agentSessionIDs under the Claude
// projects directory, searching the directories of folderRoots once. Ids
// without a transcript are absent from the result. It stats <dir>/<id>.jsonl
// per id instead of listing the directories: a repository's slug prefix
// matches every worktree's directory, thousands of files the open of one
// pane must not touch. When several directories hold an id, the
// lexicographically first path wins (the order a sorted listing gives).
func LocateAll(projectsDir string, folderRoots []string, agentSessionIDs []string) map[string]string {
	found := map[string]string{}
	dirs, err := agentfiles.CandidateDirs(projectsDir, folderRoots)
	if err != nil {
		return found
	}
	for _, id := range agentSessionIDs {
		if strings.ContainsAny(id, `/\`) {
			continue // not a file name inside the directory
		}
		for _, dir := range dirs {
			f, ok := agentfiles.StatTranscript(filepath.Join(dir, id+".jsonl"))
			if prev, dup := found[id]; ok && (!dup || f.Path < prev) {
				found[id] = f.Path
			}
		}
	}
	return found
}

// separatorEntry marks the start of a later conversation, timed by its first entry.
func separatorEntry(conv string, entries []Entry) Entry {
	sep := Entry{ID: conv + ":sep", Kind: KindSeparator, Conversation: conv}
	if len(entries) > 0 {
		sep.At = entries[0].At
	}
	return sep
}

func addCounts(dst, src map[string]int) {
	for k, n := range src {
		dst[k] += n
	}
}

// TailPage returns the last n entries before the entry with id before (the end
// of the feed when before is empty) and the id to pass as before for the next
// older page, "" when the page starts at entry 0.
func TailPage(entries []Entry, before string, n int) (page []Entry, nextBefore string, err error) {
	start, end, err := tailBounds(entries, before, n)
	if err != nil {
		return nil, "", err
	}
	if start > 0 {
		nextBefore = entries[start].ID
	}
	return entries[start:end], nextBefore, nil
}

var errNoEntry = errors.New("no such entry")

// tailBounds is the [start, end) range of entries TailPage returns.
func tailBounds(entries []Entry, before string, n int) (start, end int, err error) {
	if n < 1 {
		return 0, 0, fmt.Errorf("tail page size %d: must be at least 1", n)
	}
	end = len(entries)
	if before != "" {
		end = -1
		matches := 0
		for i := range entries {
			if entries[i].ID == before {
				if matches == 0 {
					end = i
				}
				matches++
			}
		}
		if end < 0 {
			return 0, 0, fmt.Errorf("before %q: %w", before, errNoEntry)
		}
		if matches > 1 {
			// legacy Codex ids ("L<offset>") can repeat across conversations
			return 0, 0, fmt.Errorf("before id %q is ambiguous (%d entries)", before, matches)
		}
	}
	return max(end-n, 0), end, nil
}
