package sessionfeed

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"watchtower/internal/peerorigin"
	"watchtower/internal/rollout"
)

const liveWindow = 4 << 20
const maxLiveAgents = 32
const maxLiveAgentCandidates = 128

// maxLiveMetas bounds the sidecar files one live poll reads. A long Claude
// session keeps a meta file for every agent it ever ran (finished ones too), so
// the bound is well above maxLiveAgentCandidates.
const maxLiveMetas = 1024

// liveMetaStale: an unfinished sidecar whose launch is outside the window and
// whose own transcript has been silent this long belongs to an agent killed
// with its process (its sidecar never gets "finished"), not a working one.
const liveMetaStale = time.Hour

// maxLiveSteps caps the current turn's step list; steps_more counts the cut.
const maxLiveSteps = 40

// Live is an on-demand, cursor-independent snapshot. Activity keeps its old
// meaning; completed actions and agent state live only in this new envelope.
type Live struct {
	ObservedAt      time.Time    `json:"observed_at"`
	Conversation    string       `json:"conversation"`
	TurnAt          time.Time    `json:"turn_at"`
	TurnActive      bool         `json:"turn_active"`
	Current         *LiveAction  `json:"current"`
	Latest          *LiveAction  `json:"latest"`
	Agents          []LiveAgent  `json:"agents"`
	AgentsState     string       `json:"agents_state"`
	AgentsMore      int          `json:"agents_more"`
	Steps           []LiveAction `json:"steps"`
	StepsMore       int          `json:"steps_more"`
	inspectedAgents int
	// lastDone is the turn's last completed action, kept past the turn's
	// end (Latest is not); see LastCompleted.
	lastDone *LiveAction
}

// LastCompleted is the last action the newest turn completed, nil when it
// completed none. Unlike Latest it survives the turn's end, for a reader
// that shows "last: …" once the agent stopped; Latest and the JSON stay as
// they are.
func (l *Live) LastCompleted() *LiveAction { return l.lastDone }

type LiveAction struct {
	ID          string    `json:"id"`
	Tool        string    `json:"tool"`
	Summary     string    `json:"summary"`
	StartedAt   time.Time `json:"started_at"`
	CompletedAt time.Time `json:"completed_at"`
	More        int       `json:"more"`
	// Detail is toolDetail of an open Claude call, for a reader that redacts
	// it. Codex's summaries are command lines or names, so it has none.
	Detail string `json:"-"`
}
type LiveAgent struct {
	Ref       SubagentRef `json:"ref"`
	StartedAt time.Time   `json:"started_at"`
	Action    *LiveAction `json:"action"`
	CanOpen   bool        `json:"can_open"`
	statusAt  time.Time
	resumedAt time.Time
}
type liveReader struct {
	live       *Live
	open       []LiveAction
	steps      []LiveAction
	stepIdx    map[string]int // step id -> index in steps
	agents     map[string]*LiveAgent
	codex      bool
	pulled     bool // agents come whole from the module: no file to inspect
	sidechain  bool
	path       string
	recognized bool
	cut        bool
}

// openRegular opens path for reading when it is a regular file. What is
// checked is what was opened: a link is not followed and a pipe put in the
// file's place does not block.
func openRegular(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, syscall.ELOOP) {
		return nil, errNotRegular
	}
	if err != nil {
		return nil, err
	}
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		_ = f.Close()
		return nil, errNotRegular
	}
	return f, nil
}

var errNotRegular = errors.New("live transcript is not a regular file")

// LiveOf reads a bounded tail independently of the dialog cursor. A truncated
// lifecycle is explicitly unknown. It never writes a transcript or database.
func LiveOf(c Conversation, sidechain bool, now time.Time) (*Live, error) {
	pulled, isPulled := pulledOf(c)
	dialect := liveDialect(c)
	if !isPulled && dialect == nil {
		if err := c.known(); err != nil {
			return nil, err
		}
	}
	f, err := openRegular(c.Path)
	if err != nil {
		return nil, err
	}
	tail, cut, err := fileTail(f, liveWindow)
	if err != nil {
		return nil, err
	}
	live := &Live{ObservedAt: now.UTC(), Conversation: c.AgentSessionID, TurnActive: true, Agents: []LiveAgent{}, AgentsState: "known", Steps: []LiveAction{}}
	r := liveReader{live: live, agents: map[string]*LiveAgent{}, codex: c.Rollout() && !isPulled, pulled: isPulled, sidechain: sidechain, path: c.Path}
	// A Claude main session's agents come from its sidecar metadata, which
	// lists every agent it launched however long the transcript is; Codex and
	// a sidechain see their agents only in the window.
	if cut && (c.Rollout() || sidechain) {
		live.AgentsState = "unknown"
	}
	r.cut = cut
	// Only newline-terminated records are committed to a rollout.
	if last := bytes.LastIndexByte(tail, '\n'); last >= 0 {
		tail = tail[:last]
	} else {
		tail = nil
	}
	read := r.claudeLine
	switch {
	case isPulled:
		next := pulled.LiveLines(c)
		read = func(line []byte) {
			var e LiveEvent
			if err == nil {
				if e, err = next(line); err == nil {
					r.event(e)
				}
			}
		}
	case dialect != nil:
		live.AgentsState = "unknown" // no dialect tells of sub-agents
		read = func(line []byte) {
			if e, ok := dialect.LiveStep(line); ok {
				r.event(e)
			}
		}
	case c.Rollout():
		read = r.codexLine
	}
	for _, line := range bytes.Split(tail, []byte{'\n'}) {
		read(line)
	}
	if err != nil {
		return nil, err
	}
	if !r.recognized {
		return nil, fmt.Errorf("no supported activity records")
	}
	if len(r.open) > 0 && live.TurnActive {
		a := r.open[len(r.open)-1]
		a.More = len(r.open) - 1
		live.Current = &a
	}
	if !live.TurnActive {
		live.Current = nil
		live.Latest = nil
	} else if n := len(r.steps); n > maxLiveSteps {
		// The last maxLiveSteps by start order, plus any still-open step that
		// started earlier (a running timer must not vanish); steps_more counts
		// only the finished steps that were cut.
		for i, st := range r.steps {
			if i >= n-maxLiveSteps || st.CompletedAt.IsZero() {
				live.Steps = append(live.Steps, st)
			} else {
				live.StepsMore++
			}
		}
	} else {
		live.Steps = append(live.Steps, r.steps...)
	}
	if !c.Rollout() {
		r.claudeAgents()
	}
	r.reconcileAgents()
	return live, nil
}

// liveDialect is the module's own reader of the live activity; nil for
// Claude Code, Codex and a module without one.
func liveDialect(c Conversation) LiveRollouts {
	if !c.Rollout() {
		return nil
	}
	d, err := rolloutsOf(c.Harness)
	if err != nil {
		return nil
	}
	l, _ := d.(LiveRollouts)
	return l
}

func (r *liveReader) reset(at time.Time) {
	r.live.TurnAt = at
	r.live.TurnActive = true
	r.live.Current = nil
	r.live.Latest = nil
	r.live.lastDone = nil
	r.open = nil
	r.steps = nil
	r.stepIdx = nil
}
func (r *liveReader) start(a LiveAction) {
	if a.ID == "" {
		return
	}
	r.live.TurnActive = true
	if i, ok := r.stepIdx[a.ID]; ok {
		r.steps[i] = a
	} else {
		if r.stepIdx == nil {
			r.stepIdx = map[string]int{}
		}
		r.stepIdx[a.ID] = len(r.steps)
		r.steps = append(r.steps, a)
	}
	for i := range r.open {
		if r.open[i].ID == a.ID {
			r.open[i] = a
			return
		}
	}
	r.open = append(r.open, a)
}
func (r *liveReader) complete(id string, at time.Time) {
	if i, ok := r.stepIdx[id]; ok {
		r.steps[i].CompletedAt = at
	}
	for i, a := range r.open {
		if a.ID == id {
			a.CompletedAt = at
			r.live.Latest = &a
			done := a
			r.live.lastDone = &done
			r.open = append(r.open[:i], r.open[i+1:]...)
			return
		}
	}
}
func (r *liveReader) claudeLine(line []byte) {
	var rec record
	if json.Unmarshal(line, &rec) != nil || (!r.sidechain && rec.IsSidechain) {
		return
	}
	at, _ := time.Parse(time.RFC3339Nano, rec.Timestamp)
	if rec.Type == "user" && (!rec.IsMeta || peerorigin.IsPeer(rec.Origin)) && !rec.IsCompact {
		if e, ok := userEntry(rec); ok {
			r.recognized = true
			if e.Kind == KindOwner || e.Kind == KindAskAnswer || e.Kind == KindWatchtower || e.Kind == KindPeer {
				r.reset(at)
			}
		} else if peerorigin.IsOwnSubagent(rec.Origin) { // a hand-back wakes the session: a new turn, no dialog entry
			r.recognized = true
			r.reset(at)
		}
		var blocks []block
		if json.Unmarshal(rec.Message.Content, &blocks) == nil {
			for _, b := range blocks {
				if b.Type == "tool_result" {
					r.recognized = true
					r.complete(b.ToolUseID, at)
					// A refused launch ("Agent type … not found") starts no agent
					// and writes no metadata; a launched one's metadata wins below.
					if a := r.agents[b.ToolUseID]; a != nil && b.IsError {
						a.Ref.Status = StatusFinished
					}
				}
			}
		}
	}
	if rec.Type != "assistant" {
		return
	}
	var blocks []block
	if json.Unmarshal(rec.Message.Content, &blocks) != nil {
		return
	}
	if len(blocks) > 0 {
		r.recognized = true
	}
	for _, b := range blocks {
		if b.Type == "tool_use" {
			r.start(LiveAction{ID: b.ID, Tool: b.Name, Summary: toolSummary(b.Name, b.Input), Detail: toolDetail(b.Name, b.Input), StartedAt: at})
			if b.Name == "Agent" || b.Name == "Task" {
				var in struct {
					Description string `json:"description"`
					Type        string `json:"subagent_type"`
				}
				_ = json.Unmarshal(b.Input, &in)
				r.agents[b.ID] = &LiveAgent{Ref: SubagentRef{ToolUseID: b.ID, Type: in.Type, Description: clipSummary(firstLine(in.Description)), Status: StatusUnknown}, StartedAt: at}
			}
		}
	}
	var envelope struct {
		Message struct {
			StopReason string `json:"stop_reason"`
		} `json:"message"`
	}
	_ = json.Unmarshal(line, &envelope)
	if envelope.Message.StopReason == "end_turn" {
		r.live.TurnActive = false
	}
}

func (r *liveReader) claudeAgents() {
	sessionDir := r.claudeSessionDir()
	metas, err := readLiveMetas(sessionDir)
	if err != nil || (r.cut && len(metas) == 0) {
		// No sidecars behind a cut window: launches before it are not seen.
		r.live.AgentsState = "unknown"
	}
	for id, m := range metas {
		a := r.agents[id]
		if r.sidechain && a == nil {
			continue
		}
		if a == nil && !m.Finished {
			stale, err := r.staleMeta(sessionDir, m.agentID)
			if err != nil {
				r.live.AgentsState = "unknown"
			}
			if stale {
				continue
			}
		}
		if a == nil {
			a = &LiveAgent{Ref: SubagentRef{ToolUseID: id, Type: m.AgentType, Description: clipSummary(firstLine(m.Description))}}
			r.agents[id] = a
		}
		a.Ref.AgentID = m.agentID
		if m.Finished {
			a.Ref.Status = StatusFinished
		} else {
			a.Ref.Status = StatusRunning
		}
	}
}

// staleMeta: the agent's own transcript, or its sidecar while no transcript is
// written yet, has been silent past liveMetaStale. An unreadable file is an error.
func (r *liveReader) staleMeta(sessionDir, agentID string) (bool, error) {
	base := filepath.Join(sessionDir, "subagents", "agent-"+agentID)
	st, err := os.Lstat(base + ".jsonl")
	if errors.Is(err, os.ErrNotExist) {
		st, err = os.Lstat(base + ".meta.json")
	}
	if err != nil {
		return false, err
	}
	return r.live.ObservedAt.Sub(st.ModTime()) > liveMetaStale, nil
}

func (r *liveReader) codexLine(line []byte) {
	var l RolloutLine
	if json.Unmarshal(line, &l) != nil {
		return
	}
	var p struct {
		Type             string                     `json:"type"`
		Name             string                     `json:"name"`
		Arguments        string                     `json:"arguments"`
		Input            string                     `json:"input"`
		CallID           string                     `json:"call_id"`
		Output           json.RawMessage            `json:"output"`
		NewThreadID      string                     `json:"new_thread_id"`
		ReceiverThreadID string                     `json:"receiver_thread_id"`
		Prompt           string                     `json:"prompt"`
		Status           json.RawMessage            `json:"status"`
		AgentStatuses    map[string]json.RawMessage `json:"agent_statuses"`
		Item             json.RawMessage            `json:"item"`
	}
	if json.Unmarshal(l.Payload, &p) != nil {
		return
	}
	at, _ := time.Parse(time.RFC3339Nano, l.Timestamp)
	if l.Type == "response_item" {
		if p.Type == "function_call" || p.Type == "custom_tool_call" || p.Type == "function_call_output" || p.Type == "custom_tool_call_output" {
			r.recognized = true
		}
		switch p.Type {
		case "function_call", "custom_tool_call":
			summary := codexSummary(p.Name, p.Arguments)
			if p.Type == "custom_tool_call" {
				summary = customToolSummary(p.Name, p.Input)
			}
			r.start(LiveAction{ID: p.CallID, Tool: p.Name, Summary: summary, StartedAt: at})
		case "function_call_output", "custom_tool_call_output":
			for _, a := range r.open {
				if a.ID == p.CallID {
					r.codexToolResult(a, p.Output, at)
					break
				}
			}
			r.complete(p.CallID, at)
		}
		return
	}
	if l.Type != "event_msg" {
		return
	}
	if p.Type == "task_started" || p.Type == "turn_started" || p.Type == "user_message" || p.Type == "agent_message" || p.Type == "item_completed" || p.Type == "item_started" || strings.HasPrefix(p.Type, "collab_") {
		r.recognized = true
	}
	switch p.Type {
	case "task_started", "turn_started":
		r.reset(at)
	case "task_complete", "task_completed", "turn_complete", "turn_aborted":
		r.live.TurnActive = false
		r.open = nil
		r.live.Latest = nil
	case "user_message":
		r.reset(at)
	case "item_completed", "item_started":
		var item struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(p.Item, &item)
		if item.Type == "UserMessage" || item.Type == "userMessage" {
			r.reset(at)
		}
		if strings.EqualFold(item.Type, "CollabAgentToolCall") || item.Type == "collab_agent_tool_call" {
			r.codexCollabItem(p.Item, at)
		}
	case "collab_agent_spawn_end":
		r.agent(p.NewThreadID, p.CallID, p.Prompt, normalizeAgentStatus(p.Status), at)
	case "collab_resume_end":
		r.resumeAgent(p.ReceiverThreadID, "", normalizeAgentStatus(p.Status), at)
	case "collab_close_end":
		r.agent(p.ReceiverThreadID, "", "", StatusFinished, at)
	case "collab_agent_interaction_end":
		r.agent(p.ReceiverThreadID, "", p.Prompt, normalizeAgentStatus(p.Status), at)
	case "collab_waiting_end":
		for id, status := range p.AgentStatuses {
			r.agent(id, "", "", normalizeAgentStatus(status), at)
		}
	default:
		if strings.HasPrefix(p.Type, "collab_") && !strings.HasSuffix(p.Type, "_begin") {
			r.live.AgentsState = "unknown"
		}
	}
}
func normalizeAgentStatus(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		var obj map[string]json.RawMessage
		if json.Unmarshal(raw, &obj) == nil {
			for k := range obj {
				s = k
				break
			}
		}
	}
	switch strings.ToLower(s) {
	case "running", "pendinginit", "pending_init":
		return StatusRunning
	case "completed", "errored", "shutdown", "interrupted", "closed":
		return StatusFinished
	default:
		return StatusUnknown
	}
}
func (r *liveReader) agent(id, toolID, description, status string, at time.Time) {
	if !codexIDRe.MatchString(id) {
		r.live.AgentsState = "unknown"
		return
	}
	a := r.agents[id]
	if a == nil {
		a = &LiveAgent{Ref: SubagentRef{ToolUseID: "codex:" + id, AgentID: id, Type: "Codex", Status: StatusUnknown}, StartedAt: at}
		r.agents[id] = a
	}
	// toolID is intentionally not the drill-in selector: resumes keep the id.
	_ = toolID
	if at.Before(a.statusAt) {
		return
	}
	if at.Equal(a.statusAt) && a.Ref.Status == StatusFinished && status == StatusRunning {
		return
	}
	a.statusAt = at
	if a.Ref.Status != StatusRunning && status == StatusRunning {
		a.StartedAt = at
	}
	if description != "" {
		a.Ref.Description = clipSummary(firstLine(description))
	}
	a.Ref.Status = status
}
func (r *liveReader) codexCollabItem(raw json.RawMessage, at time.Time) {
	var p struct {
		Tool          string   `json:"tool"`
		Status        string   `json:"status"`
		Prompt        string   `json:"prompt"`
		ReceiverIDs   []string `json:"receiverThreadIds"`
		ReceiverSnake []string `json:"receiver_thread_ids"`
		States        map[string]struct {
			Status json.RawMessage `json:"status"`
		} `json:"agentsStates"`
		StatesSnake map[string]struct {
			Status json.RawMessage `json:"status"`
		} `json:"agents_states"`
	}
	if json.Unmarshal(raw, &p) != nil {
		r.live.AgentsState = "unknown"
		return
	}
	if p.ReceiverIDs == nil {
		p.ReceiverIDs = p.ReceiverSnake
	}
	if p.States == nil {
		p.States = p.StatesSnake
	}
	for _, id := range p.ReceiverIDs {
		status := StatusUnknown
		if v, ok := p.States[id]; ok {
			status = normalizeAgentStatus(v.Status)
		}
		if (p.Tool == "closeAgent" || p.Tool == "close_agent") && p.Status == "completed" {
			status = StatusFinished
		}
		if p.Tool == "resumeAgent" || p.Tool == "resume_agent" {
			r.resumeAgent(id, p.Prompt, status, at)
		} else {
			r.agent(id, "", p.Prompt, status, at)
		}
	}
}
func (r *liveReader) codexToolResult(a LiveAction, raw json.RawMessage, at time.Time) {
	name := a.Tool
	if i := strings.LastIndexAny(name, "."); i >= 0 {
		name = name[i+1:]
	}
	if name != "spawn_agent" && name != "resume_agent" && name != "close_agent" && name != "wait" {
		return
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		raw = []byte(text)
	}
	var result struct {
		AgentID string          `json:"agent_id"`
		Status  json.RawMessage `json:"status"`
	}
	if json.Unmarshal(raw, &result) != nil {
		r.live.AgentsState = "unknown"
		return
	}
	if name == "wait" {
		var statuses map[string]json.RawMessage
		if json.Unmarshal(result.Status, &statuses) == nil {
			for id, status := range statuses {
				r.agent(id, "", "", normalizeAgentStatus(status), at)
			}
		}
		return
	}
	status := normalizeAgentStatus(result.Status)
	// A successful spawn response acknowledges a live child, not its completion.
	if name == "spawn_agent" && result.AgentID != "" && status == StatusUnknown {
		status = StatusRunning
	}
	if name == "close_agent" {
		status = StatusFinished
	}
	if result.AgentID != "" {
		if name == "resume_agent" {
			r.resumeAgent(result.AgentID, "", status, at)
		} else {
			r.agent(result.AgentID, a.ID, "", status, at)
		}
	}
}
func (r *liveReader) agentPath(ref SubagentRef) (string, bool) {
	if r.codex {
		return codexChildPath(r.path, r.live.Conversation, ref.AgentID)
	}
	if ref.AgentID == "" || strings.ContainsAny(ref.AgentID, "/\\.") {
		return "", false
	}
	path := filepath.Join(r.claudeSessionDir(), "subagents", "agent-"+ref.AgentID+".jsonl")
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() {
		return "", false
	}
	return path, true
}

// A child is discovered only under the rollout's sessions root, by UUID,
// and must declare this exact parent in session_meta. A transcript-provided
// path is never accepted. Symlinked files and escaped directories are refused.
func codexChildPath(parentPath, parentID, childID string) (string, bool) {
	if !codexIDRe.MatchString(childID) {
		return "", false
	}
	root := filepath.Dir(parentPath)
	for range 3 {
		root = filepath.Dir(root)
	}
	if filepath.Base(root) != "sessions" {
		return "", false
	}
	matches, _ := filepath.Glob(filepath.Join(root, "*", "*", "*", "rollout-*-"+childID+".jsonl"))
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", false
	}
	for _, path := range matches {
		st, e := os.Lstat(path)
		if e != nil || !st.Mode().IsRegular() {
			continue
		}
		resolved, e := filepath.EvalSymlinks(path)
		if e != nil || !strings.HasPrefix(resolved, resolvedRoot+string(filepath.Separator)) {
			continue
		}
		f, _, e := rollout.Open(path)
		if e != nil {
			continue
		}
		// Metadata is first; read only a small fixed prefix, never arbitrary
		// file data (of a compressed child, only its first decompressed bytes).
		buf := make([]byte, 64<<10)
		n, _ := io.ReadFull(f, buf)
		_ = f.Close()
		first, _, ok := bytes.Cut(buf[:n], []byte{'\n'})
		if !ok {
			continue
		}
		if id, parent, ok := CodexChildMeta(first); ok && id == childID && parent == parentID {
			return path, true
		}
	}
	return "", false
}

// CodexChildMeta reads a rollout's first line: the thread id of its
// session_meta and its parent thread (parent_thread_id, else the parent its
// source names), ok false when the line is not a session_meta. The one check
// both readers of Codex sub-agents use (the feed and the analytics importer
// through sessionagent's ChildImportFile).
func CodexChildMeta(firstLine []byte) (id, parent string, ok bool) {
	var meta struct {
		Type    string `json:"type"`
		Payload struct {
			ID     string          `json:"id"`
			Source json.RawMessage `json:"source"`
			Parent string          `json:"parent_thread_id"`
		} `json:"payload"`
	}
	if json.Unmarshal(firstLine, &meta) != nil || meta.Type != "session_meta" || meta.Payload.ID == "" {
		return "", "", false
	}
	return meta.Payload.ID, cmp.Or(meta.Payload.Parent, sourceParent(meta.Payload.Source)), true
}

func sourceParent(raw json.RawMessage) string {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return ""
	}
	var parent string
	if json.Unmarshal(obj["parent_thread_id"], &parent) == nil && parent != "" {
		return parent
	}
	for _, key := range []string{"subagent", "thread_spawn", "threadSpawn"} {
		if p := sourceParent(obj[key]); p != "" {
			return p
		}
	}
	return ""
}

// One bounded read for a child's current call and own lifecycle. No nested
// snapshot/agent traversal happens during a routine poll.
func codexChildHint(path string) (*LiveAction, string, time.Time, error) {
	tail, err := ReadTail(path, activityWindow)
	if err != nil {
		return nil, "", time.Time{}, err
	}
	if i := bytes.LastIndexByte(tail, '\n'); i >= 0 {
		tail = tail[:i]
	} else {
		tail = nil
	}
	calls := codexOpenCalls(tail)
	var action *LiveAction
	if len(calls) > 0 {
		a := calls[len(calls)-1]
		action = &LiveAction{ID: a.id, Tool: a.tool, Summary: a.summary, StartedAt: a.at}
	}
	status := ""
	var at time.Time
	for _, line := range bytes.Split(tail, []byte{'\n'}) {
		var l RolloutLine
		var p struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(line, &l) != nil || l.Type != "event_msg" || json.Unmarshal(l.Payload, &p) != nil {
			continue
		}
		switch p.Type {
		case "task_started", "turn_started", "user_message":
			status = StatusRunning
		case "task_complete", "task_completed", "turn_complete", "turn_aborted":
			status = StatusFinished
		default:
			continue
		}
		at, _ = time.Parse(time.RFC3339Nano, l.Timestamp)
	}
	if status == StatusFinished {
		action = nil
	}
	return action, status, at, nil
}

// A resume is a new interval, even when a provider's timestamp resolution
// gives it the same stamp as the previous terminal event.
func (r *liveReader) resumeAgent(id, description, status string, at time.Time) {
	r.agent(id, "", description, status, at)
	a := r.agents[id]
	if a == nil || at.Before(a.statusAt) || status != StatusRunning {
		return
	}
	a.Ref.Status = StatusRunning
	a.statusAt = at
	a.resumedAt = at
	a.StartedAt = at
}

// Inspect a bounded, newest-first set before applying the visible cap. A
// parent's stale spawn acknowledgement is not proof a child still runs.
func (r *liveReader) reconcileAgents() {
	ids := make([]string, 0, len(r.agents))
	for id := range r.agents {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		a, b := r.agents[ids[i]], r.agents[ids[j]]
		// Explicitly terminal parents need not displace potentially active
		// candidates from the bounded inspection budget.
		if (a.Ref.Status == StatusFinished) != (b.Ref.Status == StatusFinished) {
			return b.Ref.Status == StatusFinished
		}
		at, bt := a.statusAt, b.statusAt
		if at.IsZero() {
			at = a.StartedAt
		}
		if bt.IsZero() {
			bt = b.StartedAt
		}
		if at.Equal(bt) {
			return ids[i] > ids[j]
		}
		return at.After(bt)
	})
	if len(ids) > maxLiveAgentCandidates {
		// Claude main: statuses come from sidecars and finished agents sort
		// last, so dropping only those leaves the working set complete. A
		// Codex child can still turn running on inspection.
		if r.codex || r.pulled || r.sidechain || r.agents[ids[maxLiveAgentCandidates]].Ref.Status != StatusFinished {
			r.live.AgentsState = "unknown"
		}
		ids = ids[:maxLiveAgentCandidates]
	}
	claudePaths := map[string]string{} // id -> transcript; read only for visible rows
	for _, id := range ids {
		a := r.agents[id]
		r.live.inspectedAgents++
		if path, ok := r.agentPath(a.Ref); ok && !r.pulled {
			a.CanOpen = true
			if !r.codex {
				claudePaths[id] = path
			} else {
				action, status, at, err := codexChildHint(path)
				if err != nil {
					a.Ref.Status = StatusUnknown
				} else {
					newer := at.After(a.statusAt)
					equalTerminal := at.Equal(a.statusAt) && status == StatusFinished && !at.Equal(a.resumedAt)
					if status != "" && (newer || equalTerminal) {
						if status == StatusRunning && a.Ref.Status != StatusRunning {
							a.StartedAt = at
						}
						a.Ref.Status = status
						a.statusAt = at
					}
					if a.Ref.Status == StatusRunning {
						a.Action = action
					}
				}
			}
		}
		if a.Ref.Status == StatusUnknown {
			r.live.AgentsState = "unknown"
		}
	}
	// Reconciliation can finish old children: only now choose visible rows.
	sort.Slice(ids, func(i, j int) bool {
		a, b := r.agents[ids[i]], r.agents[ids[j]]
		if (a.Ref.Status == StatusFinished) != (b.Ref.Status == StatusFinished) {
			return b.Ref.Status == StatusFinished
		}
		if a.StartedAt.Equal(b.StartedAt) {
			return ids[i] < ids[j]
		}
		return a.StartedAt.Before(b.StartedAt)
	})
	for _, id := range ids {
		a := r.agents[id]
		if len(r.live.Agents) >= maxLiveAgents {
			if a.Ref.Status == StatusRunning {
				r.live.AgentsMore++
			}
			continue
		}
		// A Claude child's open call changes no status or order, so only the
		// visible rows pay for reading their transcript tails.
		if path, ok := claudePaths[id]; ok {
			if activity, err := ActivityOf(path, false, true); err == nil && activity != nil {
				a.Action = &LiveAction{Tool: activity.Tool, Summary: activity.Summary, StartedAt: activity.StartedAt}
			}
		}
		r.live.Agents = append(r.live.Agents, *a)
	}
}

// Metadata absence is a known empty set; unreadability/malformed files are
// not. Limit every sidecar read and the number examined during a live poll.
func readLiveMetas(sessionDir string) (map[string]subagentMeta, error) {
	dir := filepath.Join(sessionDir, "subagents")
	out := map[string]subagentMeta{}
	st, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	if !st.IsDir() {
		return out, fmt.Errorf("subagent metadata is not a directory")
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return out, err
	}
	var firstErr error
	examined := 0
	for _, entry := range files {
		name := entry.Name()
		if !strings.HasPrefix(name, "agent-") || !strings.HasSuffix(name, ".meta.json") {
			continue
		}
		if examined >= maxLiveMetas {
			firstErr = fmt.Errorf("subagent metadata exceeds live budget")
			break
		}
		examined++
		path := filepath.Join(dir, name)
		st, e := os.Lstat(path)
		if e != nil || !st.Mode().IsRegular() || st.Size() > 64<<10 {
			firstErr = fmt.Errorf("subagent metadata unavailable")
			continue
		}
		f, e := os.Open(path)
		if e != nil {
			firstErr = e
			continue
		}
		raw, e := io.ReadAll(io.LimitReader(f, (64<<10)+1))
		_ = f.Close()
		if e != nil {
			firstErr = e
			continue
		}
		if len(raw) > 64<<10 {
			firstErr = fmt.Errorf("subagent metadata exceeds live budget")
			continue
		}
		var m subagentMeta
		if json.Unmarshal(raw, &m) != nil || m.ToolUseID == "" {
			firstErr = fmt.Errorf("invalid subagent metadata")
			continue
		}
		m.agentID = strings.TrimSuffix(strings.TrimPrefix(name, "agent-"), ".meta.json")
		out[m.ToolUseID] = m
	}
	return out, firstErr
}

// Claude stores every descendant beside its parent in the root session's
// flat subagents directory; the sidechain's own stem is not a session dir.
func (r *liveReader) claudeSessionDir() string {
	if r.sidechain {
		return filepath.Dir(filepath.Dir(r.path))
	}
	return strings.TrimSuffix(r.path, ".jsonl")
}
