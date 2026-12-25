package opencode

import (
	"context"
	"errors"
	"path/filepath"
	"sort"
	"time"

	"watchtower/internal/agentlog"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/db"
	"watchtower/internal/harness"
	"watchtower/internal/sessionfeed"
)

// OpenCode keeps its chats in a database Watchtower never opens, so agent
// analytics reads `session export` (AGENTLOG-09): once a conversation is idle,
// ended or replaced, and never inside a transaction.

// AnalyticsRoots: no files to walk, the conversations are pulled.
func (module) AnalyticsRoots(harness.Env) []string { return nil }

// AnalyticsReport: OpenCode talks to many vendors, and none of their cache
// rules is known here.
func (module) AnalyticsReport() harness.AnalyticsReport {
	return harness.AnalyticsReport{PauseKeepsCache: true}
}

// SessionsToImport is agentlog.AnalyticsPuller's choice of conversations.
func (module) SessionsToImport(rows []db.AgentConversation, cursors map[string]agentlogdb.AgentLogCursor,
	live func(int64) bool) []agentlog.ImportCandidate {
	hasCurrent := map[int64]bool{}
	for _, r := range rows {
		hasCurrent[r.RowID] = hasCurrent[r.RowID] || r.Current
	}
	var out []agentlog.ImportCandidate
	at, busy := map[string]int{}, map[string]bool{}
	for _, r := range rows {
		if !feedID.MatchString(r.SessionID) {
			continue // it would be a word of the export's argv
		}
		stamp, working := settledAt(r, hasCurrent[r.RowID], live)
		busy[r.SessionID] = busy[r.SessionID] || working
		if agentlogdb.CursorStamp(stamp) <= cursors[r.SessionID].IdleAt || stamp.IsZero() {
			continue
		}
		c := agentlog.ImportCandidate{SessionID: r.SessionID, RowID: r.RowID, Stamp: stamp, RunSince: r.RunSince}
		if i, ok := at[r.SessionID]; !ok {
			at[r.SessionID] = len(out)
			out = append(out, c)
		} else if stamp.After(out[i].Stamp) {
			out[i] = c
		}
	}
	idle := out[:0]
	for _, c := range out {
		if !busy[c.SessionID] {
			idle = append(idle, c)
		}
	}
	return idle
}

// settledAt is the moment up to which the conversation's row says it did all
// it had to; working instead when it is doing something now. A row whose
// program is gone keeps the state it died in, and a relaunch clears that
// state, so its new run's start stands for what the last one left.
func settledAt(r db.AgentConversation, rowHasCurrent bool, live func(int64) bool) (at time.Time, working bool) {
	switch {
	case !r.Current:
		at = later(r.ReplacedAt, r.FirstSeen)
		if !rowHasCurrent {
			at = later(at, r.RunSince)
		}
		if at.IsZero() {
			return at, false
		}
		return at.Add(time.Second), false // the ledger keeps whole seconds
	case r.State == "":
		return later(r.RunSince, r.FirstSeen), false
	case r.State != "waiting" && live(r.RowID):
		return time.Time{}, true
	}
	return r.StateAt, false
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// Import is agentlog.AnalyticsPuller's import of one conversation.
func (module) Import(ctx context.Context, r agentlog.ImportRequest) (*agentlog.ImportResult, error) {
	return importWith(ctx, newReader(), r)
}

func importWith(ctx context.Context, exports *reader, r agentlog.ImportRequest) (*agentlog.ImportResult, error) {
	path := "" // without the row the CLI runs as the owner's own does
	if r.Main != nil {
		var err error
		if path, err = logPath(r.Main, r.RowID); err != nil {
			return nil, err
		}
	}
	im := &importer{exports: exports, r: r, seen: map[string]bool{r.SessionID: true},
		res: &agentlog.ImportResult{Unknown: map[string]int{}}}
	if path != "" {
		im.dir = filepath.Dir(path)
	}
	doc, err := im.export(ctx, r.SessionID)
	switch {
	case errors.Is(err, errNoSession):
		return nil, agentlog.ErrNoSuchSession
	case err != nil:
		return nil, err
	case !r.Owns(doc.dir):
		return nil, agentlog.ErrForeignFolder
	}
	im.home = doc.dir
	if _, err := im.conversation(ctx, doc, lane{}, r.Cursors[r.SessionID].IdleAt, agentlogdb.CursorStamp(r.Stamp)); err != nil {
		return nil, err
	}
	return im.res, nil
}

// importer is one Import: the conversation and the sub-agents it started,
// each a conversation of its own with its own export and cursor.
type importer struct {
	exports *reader
	r       agentlog.ImportRequest
	dir     string // the row's config folder
	home    string // the folder the conversation ran in
	seen    map[string]bool
	tried   int // sub-agents exported
	res     *agentlog.ImportResult
}

// lane is where a conversation's rows go: the zero one is the root's own,
// a sub-agent's names it.
type lane struct {
	child string // the sub-agent's conversation id
	kind  string // the agent it runs
	depth int
}

func (im *importer) export(ctx context.Context, id string) (*exportDoc, error) {
	doc := &exportDoc{unknown: map[string]int{}}
	info, err := im.exports.export(ctx, im.r.Env, im.dir, id, doc)
	if err != nil {
		return nil, err
	}
	doc.setInfo(info)
	for kind, n := range doc.unknown {
		im.res.Unknown[kind] += n
	}
	return doc, nil
}

// conversation imports what doc has after its cursor: first the sub-agents
// named there, so that the cursor never passes one whose rows are not in the
// result. idle_at becomes settled when all of them were read to their end,
// and stays was otherwise.
func (im *importer) conversation(ctx context.Context, doc *exportDoc, l lane, was, settled string) (whole bool, err error) {
	old := im.r.Cursors[doc.id].LastMessageID
	from, last := doc.after(old)
	held, err := im.children(ctx, doc, from, l.depth+1)
	if err != nil {
		return false, err
	}
	for _, m := range doc.messages[from:] {
		if m.unfinished() || m.names(held) {
			break
		}
		last = first(m.id, last)
	}
	next := agentlogdb.AgentLogCursor{SessionID: doc.id, LastMessageID: last, IdleAt: settled}
	if len(held) > 0 {
		next.IdleAt = was
	}
	im.res.Conversations = append(im.res.Conversations, agentlog.ImportedConversation{Next: next, Batch: im.batch(doc, from, l)})
	return len(held) == 0, nil
}

// children imports the sub-agents named in the messages at from and later, and returns
// the ones the conversation still waits for: running, failed, or left for the
// next scan. The error is ctx's.
func (im *importer) children(ctx context.Context, doc *exportDoc, from, depth int) (held map[string]bool, err error) {
	refs := doc.children(from)
	sort.SliceStable(refs, func(i, j int) bool { // one that always fails goes last
		return im.r.Cursors[refs[i].id].ImportedAt < im.r.Cursors[refs[j].id].ImportedAt
	})
	held = map[string]bool{}
	for _, ref := range refs {
		if im.seen[ref.id] || depth > sessionfeed.MaxSubagentDepth || im.r.Cursors[ref.id].IdleAt > agentlogdb.CursorStamp(ref.at) {
			continue // read to its end after it was last named
		}
		if im.tried > 0 && im.r.Stop() {
			im.res.Incomplete, held[ref.id] = true, true
			continue
		}
		im.seen[ref.id] = true
		im.tried++
		read, err := im.child(ctx, doc.id, ref, depth)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			im.res.Failures = append(im.res.Failures, agentlog.ImportFailure{SessionID: ref.id, Err: err})
		}
		if err != nil || !read {
			held[ref.id] = true
		}
	}
	return held, nil
}

// child imports one sub-agent; read says that nothing more of it is to come.
func (im *importer) child(ctx context.Context, parent string, ref childRef, depth int) (read bool, err error) {
	asked := im.r.Now() // what it writes from here on is not in the export
	doc, err := im.export(ctx, ref.id)
	switch {
	case errors.Is(err, errNoSession):
		im.res.Conversations = append(im.res.Conversations, agentlog.ImportedConversation{Next: agentlogdb.AgentLogCursor{
			SessionID: ref.id, LastMessageID: im.r.Cursors[ref.id].LastMessageID, IdleAt: agentlogdb.CursorStamp(asked)}})
		return true, nil
	case err != nil:
		return false, err
	case doc.parent != parent:
		return true, nil // another conversation's: nothing of it is stored
	}
	ended := doc.idleSince(ref.at) || ref.finished || doc.updated.Before(im.r.RunSince) || im.r.Ended()
	was := im.r.Cursors[ref.id].IdleAt
	settled := was
	if ended {
		settled = agentlogdb.CursorStamp(asked)
	}
	l := lane{child: ref.id, kind: programName(first(doc.agent, ref.agent)), depth: depth}
	whole, err := im.conversation(ctx, doc, l, was, settled)
	return whole && ended, err
}

// batch is the rows of doc's messages at from and later. Everything in it is keyed
// by ids, so a message mapped again writes the same rows.
func (im *importer) batch(doc *exportDoc, from int, l lane) agentlogdb.AgentLogBatch {
	b := &batch{im: im, doc: doc, lane: l, session: im.r.SessionID}
	b.out.Lane = l.child
	for i, m := range doc.messages[from:] {
		b.message(from+i, m)
	}
	for _, ref := range doc.children(from) {
		b.out.Subagents = append(b.out.Subagents, agentlogdb.AgentSubagent{SessionUUID: b.session, AgentID: ref.id,
			AgentType: programName(ref.agent), Depth: l.depth + 1, SpawnLink: true})
	}
	if l.child != "" {
		b.out.Subagents = append(b.out.Subagents, agentlogdb.AgentSubagent{SessionUUID: b.session, AgentID: l.child,
			AgentType: l.kind, Depth: l.depth, Finished: doc.outcome(im.r.Ended)})
	}
	b.sessionRow()
	return b.out
}

const analyticsTime = "2006-01-02T15:04:05.000Z"

type batch struct {
	im      *importer
	doc     *exportDoc
	lane    lane
	session string
	model   string
	out     agentlogdb.AgentLogBatch
}

func (b *batch) key(kind, id string) string { return kind + ":" + b.ref(id) }

// ref names a message or a call: their ids are unique only in a conversation.
func (b *batch) ref(id string) string { return source(b.doc.id) + "/" + id }

func source(id string) string { return string(ID) + ":" + id }

func (b *batch) add(i int, at time.Time, e agentlogdb.AgentLogEvent) {
	e.SessionUUID, e.TS = b.session, at.Format(analyticsTime)
	e.AgentID, e.IsSidechain = b.lane.child, b.lane.child != ""
	e.SrcPath, e.SrcOffset = source(b.doc.id), int64(i)
	b.out.Events = append(b.out.Events, e)
}

func (b *batch) message(i int, m docMessage) {
	if m.trigger != "" && b.lane.child == "" { // a sub-agent has no owner
		b.add(i, m.created, agentlogdb.AgentLogEvent{Key: b.key("owner_turn", m.id), Kind: "owner_turn", Trigger: m.trigger})
	}
	if m.kind != kindAssistant {
		return
	}
	if (m.done || m.cost != nil) && (m.tokens != nil || m.cost != nil) {
		b.call(i, m)
	}
	for _, t := range m.tools {
		b.tool(i, t)
	}
}

// call is one answer of the model. The cost is OpenCode's own (0 for a local
// model is a price too), so no price table of ours ever replaces it.
//
// OpenCode counts reasoning beside the output, and output_tokens holds both,
// as for the other agents (thinking_tokens is a part of it). That the two are
// apart is seen in its ACP usage, whose total is the sum of the four; every
// captured export has a reasoning of 0 and proves neither.
func (b *batch) call(i int, m docMessage) {
	e := agentlogdb.AgentLogEvent{Key: b.key("api_call", m.id), Kind: "api_call", Name: m.model,
		PriceVersion: agentlogdb.PriceReported, CostEstimated: m.cost == nil}
	if m.cost != nil {
		e.CostUSD = *m.cost
	}
	if t := m.tokens; t != nil {
		e.InputTokens, e.OutputTokens, e.ThinkingTokens = t.Input, t.Output+t.Reasoning, t.Reasoning
		e.CacheReadTokens, e.CacheWrite5mTokens = t.Cache.Read, t.Cache.Write
	}
	at := m.answered
	for _, t := range m.tools { // a tool may start before the answer's end: the call comes first
		if t.at.Before(at) {
			at = t.at
		}
	}
	b.add(i, at, e)
	b.model = m.model
}

func (b *batch) tool(i int, t docTool) {
	use := b.ref(t.id)
	e := agentlogdb.AgentLogEvent{Key: "tool:" + use, Kind: "tool", Name: t.name, Target: b.target(t), Outcome: "pending"}
	b.add(i, t.at, e)
	if t.child != "" {
		b.out.Spawns = append(b.out.Spawns, agentlogdb.AgentSpawn{Key: e.Key, AgentID: t.child})
	}
	if t.outcome != "" {
		b.out.ToolResults = append(b.out.ToolResults, agentlogdb.AgentToolResult{ToolUseID: use, TS: t.ended.Format(analyticsTime),
			Outcome: t.outcome, ErrorClass: t.errorClass, ResultBytes: t.size, Background: t.child != ""})
	}
}

// target is what t touched, without content (AGENTLOG-01).
func (b *batch) target(t docTool) string {
	if t.path == "" {
		return t.target
	}
	path, folder := t.path, b.im.r.Folder
	if !filepath.IsAbs(path) {
		path = filepath.Join(b.doc.dir, path)
	}
	got := agentlog.RelativeTarget(path, folder)
	if got != outsideTarget {
		return got
	}
	// The session may name the workbench folder by a link (/tmp).
	inside, err := filepath.Rel(b.doc.dir, path)
	if err != nil || agentlog.RelativeTarget(path, b.doc.dir) == outsideTarget {
		return got
	}
	return agentlog.RelativeTarget(filepath.Join(realPath(b.doc.dir), inside), realPath(folder))
}

const outsideTarget = "<outside>"

func realPath(path string) string {
	if r, err := filepath.EvalSymlinks(path); err == nil {
		return r
	}
	return path
}

// sessionRow puts the root conversation's row before its events. A
// sub-agent's batch may come first: it leaves the times and the model, which
// the store takes from the batch that ends last, to the root's own.
func (b *batch) sessionRow() {
	if len(b.out.Events) == 0 {
		return
	}
	s := agentlogdb.AgentLogSession{SessionUUID: b.session, SourcePath: source(b.session), HomeCWD: b.im.home}
	if b.lane.child == "" {
		s.Model, s.StartedAt = b.model, b.out.Events[0].TS
		for _, e := range b.out.Events {
			s.StartedAt, s.EndedAt = min(s.StartedAt, e.TS), max(s.EndedAt, e.TS)
		}
	}
	b.out.Sessions = []agentlogdb.AgentLogSession{s}
}

// programName is name when it is the plain name of an agent or a tool.
func programName(name string) string {
	if agentlog.IsProgramName(name) {
		return name
	}
	return ""
}
