package codex

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"watchtower/internal/agentfiles"
	"watchtower/internal/sessionfeed"
)

type codexEvent struct {
	Type    string          `json:"type"`
	Message json.RawMessage `json:"message"` // legacy user_message / agent_message
	Item    struct {
		Type    string `json:"type"`
		ID      string `json:"id"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"item"` // paginated item_completed
}

// ParseRollout reads complete lines of a Codex rollout from r (positioned at
// startOffset) and returns the chat entries they produce, like Parse does for
// a Claude Code transcript. Two dialects are read per line: paginated
// `event_msg` `item_completed` (UserMessage / AgentMessage items) and legacy
// `event_msg` `user_message` / `agent_message`. `compacted` lines
// repeat that text and are skipped; `response_item` function calls of
// send_to_session / start_session (and their outputs) become outgoing peer
// entries, the only part of them the chat shows. r carries rollout text:
// a compressed file is decompressed by the caller (rollout.Open, as Build
// does).
func ParseRollout(r io.Reader, startOffset int64, conv string) (*sessionfeed.Result, error) {
	res := &sessionfeed.Result{Offset: startOffset, Unknown: map[string]int{}}
	br := bufio.NewReaderSize(r, 64<<10)
	peers := sessionfeed.NewPeerTracker(res, conv)
	for {
		lineStart := res.Offset
		raw, n, complete, err := agentfiles.NextLine(br, sessionfeed.MaxLineBytes)
		if !complete {
			if err != nil && !errors.Is(err, io.EOF) {
				return nil, fmt.Errorf("reading rollout: %w", err)
			}
			break
		}
		res.Offset += n
		if raw == nil {
			res.Skipped++
			res.PassOver(lineStart, nil)
			continue
		}
		var l sessionfeed.RolloutLine
		if json.Unmarshal(raw, &l) != nil {
			res.Unknown["<invalid>"]++
			res.PassOver(lineStart, raw)
			continue
		}
		at, _ := time.Parse(time.RFC3339Nano, l.Timestamp)
		if l.Type == "response_item" {
			peers.CodexLine(l.Payload, at)
			continue
		}
		if l.Type != "event_msg" {
			continue
		}
		e, ok, readable := codexEntry(l.Payload, lineStart)
		if !readable {
			res.PassOver(lineStart, raw)
		}
		if ok {
			e.At, e.Conversation = at, conv
			res.Entries = append(res.Entries, e)
		}
	}
	return res, nil
}

// codexEntry maps one event_msg payload to a chat entry. Ids of the legacy
// dialect, which carries none, are "L<line offset>": stable across re-reads.
// readable is false for an event in an unknown form.
func codexEntry(payload json.RawMessage, lineStart int64) (e sessionfeed.Entry, ok, readable bool) {
	var ev codexEvent
	if json.Unmarshal(payload, &ev) != nil {
		return sessionfeed.Entry{}, false, false
	}
	legacyID := "L" + strconv.FormatInt(lineStart, 10)
	switch ev.Type {
	case "user_message":
		var msg string
		if json.Unmarshal(ev.Message, &msg) != nil {
			return sessionfeed.Entry{}, false, false
		}
		e, ok = codexOwnerEntry(legacyID, msg)
		return e, ok, true
	case "agent_message":
		var msg string
		if json.Unmarshal(ev.Message, &msg) != nil || strings.TrimSpace(msg) == "" {
			return sessionfeed.Entry{}, false, true
		}
		return sessionfeed.Entry{ID: legacyID, Kind: sessionfeed.KindAgent, Text: strings.TrimSpace(msg)}, true, true
	case "item_completed":
		text := codexItemText(ev)
		id := ev.Item.ID
		if id == "" {
			id = legacyID
		}
		switch ev.Item.Type {
		case "UserMessage":
			e, ok = codexOwnerEntry(id, text)
			return e, ok, true
		case "AgentMessage":
			if text == "" {
				return sessionfeed.Entry{}, false, true
			}
			return sessionfeed.Entry{ID: id, Kind: sessionfeed.KindAgent, Text: text}, true, true
		}
	}
	return sessionfeed.Entry{}, false, true
}

// OwnerPart implements sessionfeed.OwnerRecords by the rules of codexEntry.
func (module) OwnerPart(_ sessionfeed.Conversation, rec sessionfeed.Part) (sessionfeed.Part, bool) {
	typ := rec.Get("payload", "type")
	switch {
	case rec.Get("type").Not("event_msg"):
		return sessionfeed.Part{}, false
	case typ.Is("user_message"):
		return rec.Get("payload", "message"), true
	case typ.Is("item_completed"):
		return rec.Get("payload", "item", "content"), !rec.Get("payload", "item", "type").Not("UserMessage")
	}
	_, known := typ.Text()
	return sessionfeed.Part{}, !known
}

func codexOwnerEntry(id, text string) (sessionfeed.Entry, bool) {
	e, ok := sessionfeed.ClassifyUserText(id, text)
	if ok && e.Kind == sessionfeed.KindOwner && strings.HasPrefix(e.Text, sessionfeed.BriefPrefix) {
		e.Kind = sessionfeed.KindBrief
	}
	return e, ok
}

// codexItemText joins the text parts of a paginated message item.
func codexItemText(ev codexEvent) string {
	var parts []string
	for _, p := range ev.Item.Content {
		if strings.EqualFold(p.Type, "text") && strings.TrimSpace(p.Text) != "" {
			parts = append(parts, p.Text)
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

// LocateRollout finds the rollout of a Codex session: the stored path when it
// is an absolute regular file named for the session, else a glob over the
// date folders under codexHome/sessions. ok is false when none exists.
func LocateRollout(codexHome, sessionID, storedPath string) (string, bool) {
	if !sessionfeed.IsCodexThreadID(sessionID) {
		return "", false
	}
	base := filepath.Base(storedPath)
	if filepath.IsAbs(storedPath) && strings.HasPrefix(base, "rollout-") && strings.HasSuffix(base, "-"+sessionID+".jsonl") {
		if st, err := os.Stat(storedPath); err == nil && st.Mode().IsRegular() {
			return storedPath, true
		}
	}
	if codexHome == "" {
		return "", false
	}
	root, err := filepath.EvalSymlinks(filepath.Join(codexHome, "sessions"))
	if err != nil {
		return "", false
	}
	matches, _ := filepath.Glob(filepath.Join(root, "*", "*", "*", "rollout-*-"+sessionID+".jsonl"))
	for _, m := range matches {
		resolved, err := filepath.EvalSymlinks(m)
		if err == nil && strings.HasPrefix(resolved, root+string(filepath.Separator)) {
			return resolved, true
		}
	}
	return "", false
}
