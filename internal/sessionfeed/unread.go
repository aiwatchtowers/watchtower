package sessionfeed

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"watchtower/internal/harness"
	"watchtower/internal/peerorigin"
	"watchtower/internal/rollout"
)

// unreadNote stands for the words of a record that could not be read whole.
const unreadNote = "[a message here could not be read whole]"

// maxPartDepth is how deep a record is read: no record nests so deep before
// the owner's words.
const maxPartDepth = 32

// OwnerRecords is optional beside Rollouts and PulledFeed: it tells whether a
// record its reader passed over (Result.Passed) may be the owner's. Without
// it, every such record may be.
type OwnerRecords interface {
	// OwnerPart is the place of the owner's words in rec, a record of c: a text
	// or a list of content blocks. mayBe is false only for a record that is
	// surely not the owner's in c: rec may lack any field, as it may be cut.
	OwnerPart(c Conversation, rec Part) (content Part, mayBe bool)
}

// Part is a value of a record that may be cut. What is missing or cut is the
// zero Part.
type Part struct{ v any }

// TextPart is text as a Part.
func TextPart(text string) Part { return Part{text} }

// Get is the value under keys.
func (p Part) Get(keys ...string) Part {
	for _, k := range keys {
		m, _ := p.v.(map[string]any)
		p = Part{m[k]}
	}
	return p
}

// Text is a whole text; ok is false for anything else.
func (p Part) Text() (text string, ok bool) {
	text, ok = p.v.(string)
	return text, ok
}

// Is reports a whole text that is s.
func (p Part) Is(s string) bool { return p.v == s }

// Not reports a whole text that is not s.
func (p Part) Not(s string) bool {
	text, ok := p.Text()
	return ok && text != s
}

// PassOver notes the record at offset, whose line is raw (nil: over the limit),
// as one the reader could not read though it may be the owner's. A short blank
// line is none (passedEntry drops a long one): a file may hold millions.
func (r *Result) PassOver(offset int64, raw []byte) {
	if raw == nil || len(raw) > 64 || len(bytes.TrimSpace(raw)) > 0 {
		r.Passed = append(r.Passed, offset)
	}
}

// passedEntries is an owner entry for each record at offsets that is the
// owner's or may be: with his words when the record's first MaxLineBytes hold
// them whole, else with unreadNote. Its id is made of the offset, and its time
// is zero when the record does not say it before the cut.
func passedEntries(ctx context.Context, c Conversation, offsets []int64) ([]Entry, error) {
	if len(offsets) == 0 {
		return nil, nil
	}
	f, err := openRecords(c)
	if err != nil {
		return nil, fmt.Errorf("transcript %s: %w", filepath.Base(c.Path), err)
	}
	defer func() { _ = f.Close() }()
	part := ownerPartOf(c)
	br := bufio.NewReaderSize(ctxReader{ctx, f}, 64<<10)
	var out []Entry
	var pos int64
	offsets = slices.Clone(offsets)
	slices.Sort(offsets)
	for _, off := range slices.Compact(offsets) {
		n, err := io.CopyN(io.Discard, br, off-pos)
		pos += n
		if err != nil {
			return nil, fmt.Errorf("transcript %s: %w", filepath.Base(c.Path), err)
		}
		head, n, err := lineHead(br)
		pos += n
		if err != nil {
			return nil, fmt.Errorf("transcript %s: %w", filepath.Base(c.Path), err)
		}
		if e, ok := passedEntry(head, part); ok {
			e.ID, e.Conversation = "L"+strconv.FormatInt(off, 10), c.AgentSessionID
			out = append(out, e)
		}
	}
	return out, nil
}

func openRecords(c Conversation) (io.ReadCloser, error) {
	if c.Rollout() {
		rc, _, err := rollout.Open(c.Path)
		return rc, err //nolint:wrapcheck // the caller names the file
	}
	return os.OpenFile(c.Path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) //nolint:wrapcheck // the caller names the file
}

// lineHead is the next line's first MaxLineBytes, and the length of all of it.
func lineHead(br *bufio.Reader) (head []byte, n int64, err error) {
	for {
		chunk, err := br.ReadSlice('\n')
		n += int64(len(chunk))
		head = append(head, chunk[:min(len(chunk), MaxLineBytes-len(head))]...)
		if err == nil {
			return bytes.TrimSuffix(head, []byte("\n")), n, nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return nil, n, err //nolint:wrapcheck // the caller names the file
		}
	}
}

func ownerPartOf(c Conversation) func(Part) (Part, bool) {
	if !c.Rollout() && !c.Pulled() {
		return claudeOwnerPart
	}
	if h, err := harness.Lookup(c.Harness); err == nil {
		if o, ok := harness.As[OwnerRecords](h); ok {
			return func(rec Part) (Part, bool) { return o.OwnerPart(c, rec) }
		}
	}
	return func(Part) (Part, bool) { return Part{}, true }
}

func passedEntry(head []byte, ownerPart func(Part) (Part, bool)) (Entry, bool) {
	if len(bytes.TrimSpace(head)) == 0 {
		return Entry{}, false
	}
	rec, sound := readPart(head)
	e := Entry{Kind: KindOwner, At: timeOf(rec), Text: unreadNote, harnessContent: true} // OwnerWords puts DoubtMark before it
	if !sound {
		return e, true // broken inside: another record may begin in it
	}
	content, mayBe := ownerPart(rec)
	if !mayBe {
		return Entry{}, false
	}
	words, whole, mayBe := ownerTexts(content)
	if !mayBe {
		return Entry{}, false
	}
	if len(words.texts) == 0 {
		return e, true
	}
	var texts []string
	for _, said := range contentEntries("", words) {
		if said.Kind == KindOwner && !strings.HasPrefix(said.Text, BriefPrefix) {
			texts = append(texts, said.Text)
		}
	}
	if !whole {
		texts = append(texts, unreadNote)
	}
	e.Text = strings.Join(texts, " ")
	return e, len(texts) > 0
}

// Claude Code's own words in the result of a tool call the owner refused
// (is_error), up to the ones he typed there; the second form is a sub-agent's.
// Read in the program's own texts (2.1.356 to 2.1.358). A refusal with no words
// has another end.
const (
	refusedCall      = "The tool use was rejected (eg. if it was a file edit, the new_string was NOT written to the file). "
	refusedWithWords = "The user doesn't want to proceed with this tool use. " + refusedCall + "To tell you how to proceed, the user said:"
	deniedWithWords  = "Permission for this tool use was denied. " + refusedCall + "The user said:"
)

// refusalWords is what the owner typed when he refused the tool call whose
// failed result is text; "" = nothing, the words are Watchtower's own, or it is
// no refusal.
func refusalWords(text string) string {
	for _, form := range []string{refusedWithWords, deniedWithWords} {
		words, ok := strings.CutPrefix(strings.TrimSpace(text), form)
		if !ok {
			continue
		}
		// Whether a hook's message is recorded in this form is not known.
		if words = strings.TrimSpace(words); IsOwnRefusal(words) || TypedByOthers(words) {
			return ""
		}
		return words
	}
	return ""
}

// hasRefusalWords reports a tool's result among blocks that holds words of the
// owner. The feed shows none of them.
func hasRefusalWords(blocks []block) bool {
	return slices.ContainsFunc(blocks, func(b block) bool {
		// The bytes first: a result is not decoded once more for nothing.
		return b.Type == "tool_result" && b.IsError && bytes.Contains(b.Content, []byte("user said:")) && refusalWords(resultText(b.Content)) != ""
	})
}

// refusalPart is refusalWords of a tool's result that may be cut.
func refusalPart(b Part) string {
	failed := b.Get("is_error").v
	if failed != true && (failed != nil || b.Get(cutKey).v != true) {
		return ""
	}
	content := b.Get("content")
	if text, ok := content.Text(); ok {
		return refusalWords(text)
	}
	list, _ := content.v.([]any)
	var texts []string
	for _, v := range list {
		if text, ok := (Part{v}).Get("text").Text(); ok {
			texts = append(texts, text)
		}
	}
	return refusalWords(strings.Join(texts, "\n\n"))
}

// ownerTexts is the whole texts of a message's content. whole is false when
// another one may be in it that is cut or has an unknown form. Of a tool's
// results it is what the owner typed when he refused the call; mayBe is false
// when they hold none.
func ownerTexts(content Part) (c userContent, whole, mayBe bool) {
	if text, ok := content.Text(); ok {
		return userContent{texts: []string{text}, index: []int{0}}, true, true
	}
	blocks, ok := content.v.([]any)
	whole = ok
	var refusals userContent
	results := false
	for i, v := range blocks {
		b := Part{v}
		typ, typed := b.Get("type").Text()
		_, result := b.Get("tool_use_id").Text()
		switch {
		case typ == "tool_result", result:
			results = true
			if words := refusalPart(b); words != "" {
				refusals.texts, refusals.index = append(refusals.texts, words), append(refusals.index, i)
			}
		case strings.EqualFold(typ, "text"):
			text, ok := b.Get("text").Text()
			if !ok {
				whole = false
				continue
			}
			c.texts, c.index = append(c.texts, text), append(c.index, i)
		case !typed:
			whole = false
		}
	}
	if results {
		return refusals, true, len(refusals.texts) > 0
	}
	return c, whole, true
}

// claudeOwnerPart is OwnerRecords for Claude Code's transcript, by the rules of
// handleUser and queuedPromptEntry.
func claudeOwnerPart(rec Part) (Part, bool) {
	yes := func(p Part, key string) bool { return p.Get(key).v == true }
	if yes(rec, "isSidechain") || yes(rec, "isMeta") || yes(rec, "isCompactSummary") || rec.Get("message", "role").Not("user") {
		return Part{}, false
	}
	typ, typed := rec.Get("type").Text()
	att := rec.Get("attachment")
	switch {
	case typ == "attachment", !typed && att.v != nil:
		kind, known := att.Get("origin", "kind").Text()
		if att.Get("type").Not("queued_command") || att.Get("commandMode").Not("prompt") || yes(att, "isMeta") || known && kind != "human" {
			return Part{}, false
		}
		return att.Get("prompt"), true
	case typ == "queue-operation":
		return rec.Get("content"), !rec.Get("operation").Not("enqueue")
	case typed && typ != "user":
		return Part{}, false
	}
	origin, err := json.Marshal(rec.Get("origin").v)
	if err != nil || peerorigin.IsPeer(origin) {
		return Part{}, err != nil
	}
	return rec.Get("message", "content"), true
}

// timeOf is the time a record of any dialect says, else zero.
func timeOf(rec Part) time.Time {
	for _, key := range []string{"timestamp", "created_at"} {
		if text, ok := rec.Get(key).Text(); ok {
			if at, err := time.Parse(time.RFC3339Nano, text); err == nil {
				return at.UTC()
			}
		}
	}
	if ms, ok := rec.Get("created").v.(float64); ok && ms > 0 && ms < 253_402_300_799_999 {
		return time.UnixMilli(int64(ms)).UTC()
	}
	return time.Time{}
}

// errDeep is a value nested deeper than maxPartDepth.
var errDeep = errors.New("nested too deep")

// cutKey is set in an object whose end was cut off; no record has such a key.
const cutKey = "\x00cut"

// readPart is what a record that may be cut at its end says. sound is false
// when it is broken before its end, or is no object.
func readPart(line []byte) (rec Part, sound bool) {
	dec := json.NewDecoder(bytes.NewReader(line))
	v, err := readValue(dec, 0)
	_, object := v.(map[string]any)
	if err == nil {
		_, err = dec.Token() // nothing may follow it
	}
	return Part{v}, object && (errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, errDeep))
}

// readValue is the next value, with the error that cut it: an object then has
// its whole values and the part of the cut one, a list a last item that is the
// part of the cut one or nil.
func readValue(dec *json.Decoder, depth int) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err //nolint:wrapcheck // told by its kind only
	}
	delim, ok := tok.(json.Delim)
	switch {
	case !ok:
		return tok, nil
	case depth == maxPartDepth:
		return nil, errDeep
	case delim == '{':
		m := map[string]any{}
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				m[cutKey] = true
				return m, err //nolint:wrapcheck // told by its kind only
			}
			v, err := readValue(dec, depth+1)
			if name, ok := key.(string); ok && v != nil {
				m[name] = v
			}
			if err != nil {
				m[cutKey] = true
				return m, err
			}
		}
		if _, err = dec.Token(); err != nil {
			m[cutKey] = true
		}
		return m, err //nolint:wrapcheck // told by its kind only
	}
	list := []any{}
	for dec.More() {
		v, err := readValue(dec, depth+1)
		list = append(list, v)
		if err != nil {
			return list, err
		}
	}
	if _, err = dec.Token(); err != nil {
		list = append(list, nil)
	}
	return list, err //nolint:wrapcheck // told by its kind only
}
