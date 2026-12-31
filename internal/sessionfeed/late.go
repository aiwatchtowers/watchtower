package sessionfeed

import (
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// LateFiller returns a function that writes into entries what BuildContext
// adds to the parsed records, all of which can change without a new byte in
// the transcript: subagents' ids and statuses, ask answers and task results.
//
// entries is the whole chat of convs as the parsers returned it (never filled
// before: a filled value cannot be told from a parsed one), in order, each
// entry with its Conversation. No conversation may be a PulledFeed's. The
// entries' Subagent and Task are written through, so the caller passes copies.
//
// The function remembers the handbacks of the sidecar transcripts it read and
// reads one again only when its file changed. It is not safe for concurrent
// use.
func LateFiller() func(convs []Conversation, entries []Entry, asks AskLookup) {
	known := map[string]sidecarHandbacks{}
	return func(convs []Conversation, entries []Entry, asks AskLookup) {
		dirOf := make(map[string]string, len(convs))
		for _, c := range convs {
			dirOf[c.AgentSessionID] = strings.TrimSuffix(c.Path, ".jsonl")
		}
		fillAskAnswers(entries, asks)
		used := map[string]sidecarHandbacks{}
		for i := 0; i < len(entries); {
			j := i + 1
			for j < len(entries) && entries[j].Conversation == entries[i].Conversation {
				j++
			}
			dir, run := dirOf[entries[i].Conversation], entries[i:j]
			ResolveSubagents(dir, run)
			fillTaskResults(dir, run, handbacksOf(dir, run, known, used))
			i = j
		}
		known = used
	}
}

// sidecarHandbacks is what one sidecar transcript held when it was info.
type sidecarHandbacks struct {
	info os.FileInfo
	list []handback
}

// handbacksOf is the handbacks of the sidecars fillTaskResults will ask for,
// by path: from known when the file is still the same, else read. used gets
// each. A sidecar that cannot be read is left out: fillTaskResults then tries
// it itself and logs why.
func handbacksOf(sessionDir string, entries []Entry, known, used map[string]sidecarHandbacks) map[string][]handback {
	out := map[string][]handback{}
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
		if _, done := out[path]; done {
			continue
		}
		// Taken before the read: a file that grows meanwhile is read again.
		info, err := lstatSidecar(path)
		if err != nil {
			continue
		}
		h, ok := known[path]
		if !ok || !os.SameFile(h.info, info) || h.info.Size() != info.Size() || !h.info.ModTime().Equal(info.ModTime()) {
			list, err := scanHandbacks(path)
			if err != nil {
				continue
			}
			for k := range list { // only what fillTaskResults shows, not the whole report
				list[k].text = strings.Clone(resultHead(list[k].text))
			}
			h = sidecarHandbacks{info: info, list: list}
		}
		used[path], out[path] = h, h.list
	}
	return out
}

// resultHead is the start of a handback that gives the same task result as
// all of it. It ends in a character that is no space: fillTaskResults trims
// the paragraph before it cuts it.
func resultHead(text string) string {
	p := firstParagraph(text)
	n := 0
	for i, r := range p {
		if n++; n > maxTaskResultRunes && !unicode.IsSpace(r) {
			// An invalid byte is one wide, its rune is not.
			_, size := utf8.DecodeRuneInString(p[i:])
			return p[:i+size]
		}
	}
	return p
}
