package conformance

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"watchtower/internal/harness"
	"watchtower/internal/sessionfeed"
)

// The feed cells read the module's recorded transcript, feed/transcript.jsonl,
// with the session feed (internal/sessionfeed, the reader the workbench's
// chat view and the phone use), and the variants a live transcript goes
// through: the writer caught mid-line, a record kind the reader does not
// know, a turn the agent ends with nothing to say, a format version it
// cannot read.

// unknownRecord is a record no transcript dialect knows.
const unknownRecord = `{"type":"x-conformance-unknown","payload":{"note":"a record kind no reader knows"}}`

// A module that reads its conversations itself (sessionfeed.PulledFeed) has
// three more: pulledCells.

// feedCells: cell feed/transcript (the transcript reads into the entries
// feed/entries.golden.json pins, the cursor at its end),
// feed/truncated-last-line, feed/unknown-record, feed/silent-turn and
// feed/format-version.
func feedCells(h harness.Harness, fx Fixtures, tmp string) ([]cell, []golden) {
	raw, missing := readFixture(fx, "feed/transcript.jsonl")
	if missing != "" {
		var out []cell
		for _, id := range []string{"feed/transcript", "feed/truncated-last-line", "feed/unknown-record", "feed/silent-turn"} {
			out = append(out, cell{id: id, status: missing})
		}
		return append(out, formatVersionCell()), nil
	}
	dir := filepath.Join(tmp, "feed")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return []cell{{id: "feed/transcript", status: err.Error()}}, nil
	}
	read := readerIn(h, dir, nil)

	whole, err := read("transcript.jsonl", raw, nil)
	base := cell{id: "feed/transcript", status: statusPass}
	var want *sessionfeed.Feed
	switch {
	case err != nil:
		base.status = "the feed fails on the recorded transcript: " + err.Error()
	case len(whole.Entries) == 0:
		base.status = "the recorded transcript reads into no entry"
	case whole.Cursor.Offset != int64(len(raw)):
		base.status = fmt.Sprintf("the cursor stops at byte %d of %d", whole.Cursor.Offset, len(raw))
	default:
		want = whole
	}
	cells := []cell{base}
	var gs []golden
	if want != nil {
		gs = append(gs, golden{path: filepath.Join(fx.Dir, "feed", "entries.golden.json"), got: entriesJSON(want)})
	}
	cells = append(cells,
		truncatedCell(read, raw, want),
		unknownRecordCell(read, raw, want),
		silentTurnCell(h, read, raw, want))
	if _, ok := harness.As[sessionfeed.PulledFeed](h); ok {
		return append(cells, pulledCells(h, fx, dir, read, raw, want)...), gs
	}
	return append(cells, formatVersionCell()), gs
}

// readerIn reads a transcript of h written under dir; env nil lets the
// module start no program.
func readerIn(h harness.Harness, dir string, env *harness.Env) feedReader {
	return func(name string, body []byte, after *sessionfeed.Cursor) (*sessionfeed.Feed, error) {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, body, 0o644); err != nil {
			return nil, err
		}
		return sessionfeed.Build([]sessionfeed.Conversation{{AgentSessionID: "conformance", Path: path, Harness: h.ID(), Env: env}}, after, nil)
	}
}

// pulledCells are the cells of a module that reads its conversations itself:
// feed/cursor-resume, feed/seq-gap (a lost record is fetched with the
// module's CLI, which answers feed/export.json) and feed/format-version,
// here a real check on feed/newer-format.jsonl.
func pulledCells(h harness.Harness, fx Fixtures, dir string, read feedReader, raw []byte, want *sessionfeed.Feed) []cell {
	resume, gap, version := cell{id: "feed/cursor-resume"}, cell{id: "feed/seq-gap"}, cell{id: "feed/format-version"}
	if want == nil {
		resume.status, gap.status, version.status = "feed/transcript does not pass", "feed/transcript does not pass", "feed/transcript does not pass"
		return []cell{resume, gap, version}
	}
	resume.status = resumeStatus(read, raw, want)
	if export, missing := readFixture(fx, "feed/export.json"); missing != "" {
		gap.status = missing
	} else if bin, err := printing(dir, export); err != nil {
		gap.status = err.Error()
	} else {
		env := harness.Env{Overrides: map[harness.ID]harness.Override{h.ID(): {Binary: func() (string, error) { return bin, nil }}}}
		gap.status = gapStatus(read, readerIn(h, dir, &env), raw, want)
	}
	if newer, missing := readFixture(fx, "feed/newer-format.jsonl"); missing != "" {
		version.status = missing
	} else {
		version.status = versionStatus(read, newer)
	}
	return []cell{resume, gap, version}
}

// printing is a program that prints out, whatever it is asked.
func printing(dir string, out []byte) (string, error) {
	doc, bin := filepath.Join(dir, "export.out"), filepath.Join(dir, "cli")
	if err := os.WriteFile(doc, out, 0o644); err != nil {
		return "", err
	}
	return bin, os.WriteFile(bin, []byte("#!/bin/sh\nexec /bin/cat '"+strings.ReplaceAll(doc, "'", `'\''`)+"'\n"), 0o755)
}

// resumeStatus: at every record, a read up to it and one on from its cursor
// give together what one read of the whole does.
func resumeStatus(read feedReader, raw []byte, want *sessionfeed.Feed) string {
	for i, b := range raw {
		if b != '\n' || i+1 == len(raw) {
			continue
		}
		f, err := read("resume.jsonl", raw[:i+1], nil)
		if err != nil {
			return fmt.Sprintf("the feed fails on the first %d bytes: %v", i+1, err)
		}
		cursor := f.Cursor
		rest, err := read("resume.jsonl", raw, &cursor)
		if err != nil {
			return fmt.Sprintf("the feed fails reading on from byte %d: %v", i+1, err)
		}
		if !bytes.Equal(entriesJSON(&sessionfeed.Feed{Entries: append(f.Entries, rest.Entries...)}), entriesJSON(&sessionfeed.Feed{Entries: want.Entries})) {
			return fmt.Sprintf("the entries read up to byte %d and on from it are not the whole transcript's", i+1)
		}
	}
	return statusPass
}

// gapStatus: with a record lost the feed is whole again once the CLI may be
// asked. Every record is tried whose loss changes the feed.
func gapStatus(alone, asking feedReader, raw []byte, want *sessionfeed.Feed) string {
	lines := bytes.SplitAfter(bytes.TrimRight(raw, "\n"), []byte("\n"))
	tried := 0
	for i := 1; i < len(lines)-1; i++ {
		body := bytes.Join(slices.Concat(lines[:i:i], lines[i+1:]), nil)
		body = append(body, '\n')
		f, err := alone(fmt.Sprintf("gap-alone-%d.jsonl", i), body, nil)
		if err != nil {
			return fmt.Sprintf("the feed fails without record %d: %v", i+1, err)
		}
		if bytes.Equal(entriesJSON(f), entriesJSON(want)) {
			continue
		}
		tried++
		f, err = asking(fmt.Sprintf("gap-%d.jsonl", i), body, nil)
		switch {
		case err != nil:
			return fmt.Sprintf("the feed fails on the lost record %d: %v", i+1, err)
		case !bytes.Equal(entriesJSON(f), entriesJSON(want)):
			return fmt.Sprintf("the feed without the lost record %d is not whole again", i+1)
		}
	}
	if tried == 0 {
		return "no lost record changes the recorded transcript's feed"
	}
	return statusPass
}

// versionStatus: a transcript with a record in a format the reader cannot
// read says so in the chat.
func versionStatus(read feedReader, newer []byte) string {
	f, err := read("newer.jsonl", newer, nil)
	if err != nil {
		return "the feed fails on a newer format: " + err.Error()
	}
	for _, e := range f.Entries {
		if e.Kind == sessionfeed.KindEvent && strings.Contains(e.Title, "format") {
			return statusPass
		}
	}
	return "nothing in the feed says that the format is newer than the reader"
}

type feedReader func(name string, body []byte, after *sessionfeed.Cursor) (*sessionfeed.Feed, error)

// truncatedCell: the writer is caught mid-line (the host closed, or the
// read raced the write): the transcript ends in the first half of its last
// record, with no newline. The half record is not read and the cursor stays
// at its start; once the record is whole (the writer finished, or the
// reader came back after a restart), a read on from that cursor gets the
// rest, and the two reads together are the whole transcript's entries:
// nothing lost, nothing twice.
func truncatedCell(read feedReader, raw []byte, want *sessionfeed.Feed) cell {
	c := cell{id: "feed/truncated-last-line"}
	if want == nil {
		c.status = "feed/transcript does not pass"
		return c
	}
	last := lastLine(raw)
	if len(last) < 2 {
		c.status = "the recorded transcript has no last line to cut"
		return c
	}
	start := len(bytes.TrimRight(raw, "\n")) - len(last)
	cut := append(append([]byte{}, raw[:start]...), last[:len(last)/2]...)
	f, err := read("truncated.jsonl", cut, nil)
	if err != nil {
		c.status = "the feed fails on a cut last line: " + err.Error()
		return c
	}
	if f.Cursor.Offset != int64(start) {
		c.status = fmt.Sprintf("a cut last line puts the cursor at byte %d, want %d (the cut record's start)", f.Cursor.Offset, start)
		return c
	}
	cursor := f.Cursor
	rest, err := read("truncated.jsonl", raw, &cursor)
	switch {
	case err != nil:
		c.status = "the feed fails reading on from the cut: " + err.Error()
	case rest.Cursor.Offset != int64(len(raw)):
		c.status = fmt.Sprintf("reading on from the cut stops at byte %d of %d", rest.Cursor.Offset, len(raw))
	case len(rest.Entries) == 0:
		c.status = "the cut record reads into no entry: end the recorded transcript with a record that does (a turn in progress)"
	case !bytes.Equal(entriesJSON(&sessionfeed.Feed{Entries: append(f.Entries, rest.Entries...)}), entriesJSON(&sessionfeed.Feed{Entries: want.Entries})):
		c.status = "the entries read before the cut and on from it are not the whole transcript's"
	default:
		c.status = statusPass
	}
	return c
}

// unknownRecordCell: a record of a kind the reader does not know (a newer
// agent wrote it) is passed over: the feed neither fails nor changes.
func unknownRecordCell(read feedReader, raw []byte, want *sessionfeed.Feed) cell {
	c := cell{id: "feed/unknown-record"}
	if want == nil {
		c.status = "feed/transcript does not pass"
		return c
	}
	// The unknown record goes before the last line, so a reader that stops
	// at it loses the entry after it.
	start := len(bytes.TrimRight(raw, "\n")) - len(lastLine(raw))
	body := append(append(append([]byte{}, raw[:start]...), unknownRecord+"\n"...), raw[start:]...)
	f, err := read("unknown.jsonl", body, nil)
	switch {
	case err != nil:
		c.status = "the feed fails on an unknown record: " + err.Error()
	case !bytes.Equal(entriesJSON(withoutIDs(f)), entriesJSON(withoutIDs(want))):
		c.status = "an unknown record changes the entries"
	case f.Cursor.Offset != int64(len(body)):
		c.status = fmt.Sprintf("an unknown record stops the cursor at byte %d of %d", f.Cursor.Offset, len(body))
	default:
		c.status = statusPass
	}
	return c
}

// silentTurnCell: an answer that says nothing is no chat line: with the last
// answer's text blank, or one of the module's own stand-ins for an empty
// reply (harness.SilentReplier), the feed is the transcript's without that
// answer, and the cursor still passes the record.
func silentTurnCell(h harness.Harness, read feedReader, raw []byte, want *sessionfeed.Feed) cell {
	c := cell{id: "feed/silent-turn"}
	if want == nil {
		c.status = "feed/transcript does not pass"
		return c
	}
	answer := want.Entries[len(want.Entries)-1]
	last := lastLine(raw)
	said, err := json.Marshal(answer.Text)
	if err != nil {
		c.status = err.Error()
		return c
	}
	if answer.Kind != sessionfeed.KindAgent || bytes.Count(last, said) != 1 {
		c.status = "the recorded transcript does not end with an answer whose text its last record holds once"
		return c
	}
	silent := []string{"", " \n"}
	if s, ok := harness.As[harness.SilentReplier](h); ok {
		silent = append(silent, s.SilentReplies()...)
	}
	without := &sessionfeed.Feed{Entries: want.Entries[:len(want.Entries)-1], Subagents: want.Subagents}
	start := len(bytes.TrimRight(raw, "\n")) - len(last)
	for i, text := range silent {
		quoted, err := json.Marshal(text)
		if err != nil {
			c.status = err.Error()
			return c
		}
		body := slices.Concat(raw[:start], bytes.Replace(last, said, quoted, 1), []byte("\n"))
		f, err := read(fmt.Sprintf("silent-%d.jsonl", i), body, nil)
		switch {
		case err != nil:
			c.status = fmt.Sprintf("the feed fails on the silent answer %q: %v", text, err)
		case !bytes.Equal(entriesJSON(f), entriesJSON(without)):
			c.status = fmt.Sprintf("the silent answer %q changes the entries", text)
		case f.Cursor.Offset != int64(len(body)):
			c.status = fmt.Sprintf("the silent answer %q stops the cursor at byte %d of %d", text, f.Cursor.Offset, len(body))
		default:
			continue
		}
		return c
	}
	c.status = statusPass
	return c
}

// formatVersionCell: a transcript written in a format version the reader
// cannot read should be refused by name. The session feed has no format
// version of the transcripts it parses itself, so the cell is a gap every
// module with such a feed declares.
func formatVersionCell() cell {
	return cell{id: "feed/format-version", status: "the session feed checks no transcript format version"}
}

// entriesJSON is the feed's entries and subagent entries, indented JSON.
func entriesJSON(f *sessionfeed.Feed) []byte {
	out, err := json.MarshalIndent(struct {
		Entries   []sessionfeed.Entry `json:"entries"`
		Subagents []sessionfeed.Entry `json:"subagents,omitempty"`
	}{f.Entries, f.Subagents}, "", "  ")
	if err != nil {
		return []byte(err.Error())
	}
	return append(out, '\n')
}

// withoutIDs is f with every entry id blanked: a reader may derive an id from
// the record's byte offset (Codex's legacy lines), which the inserted record
// moves.
func withoutIDs(f *sessionfeed.Feed) *sessionfeed.Feed {
	blank := func(es []sessionfeed.Entry) []sessionfeed.Entry {
		out := slices.Clone(es)
		for i := range out {
			out[i].ID = ""
		}
		return out
	}
	return &sessionfeed.Feed{Entries: blank(f.Entries), Subagents: blank(f.Subagents)}
}

// lastLine is raw's last non-empty line, without its newline.
func lastLine(raw []byte) []byte {
	lines := bytes.Split(bytes.TrimRight(raw, "\n"), []byte("\n"))
	return lines[len(lines)-1]
}
