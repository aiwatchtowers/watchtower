package opencode

import (
	"context"
	"errors"
	"path/filepath"
	"sort"
	"strings"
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
// rules is known here. The export import stores no compaction and no blocked
// call.
func (module) AnalyticsReport() harness.AnalyticsReport {
	return harness.AnalyticsReport{TextVariant: ".opencode", PauseKeepsCache: true, ListPriceModel: listPriceModel}
}

// listedVendors are the providers that are the vendor itself, with how its
// model ids begin. A cloud, a gateway or a subscription (amazon-bedrock,
// google-vertex, azure, openrouter, github-copilot, opencode) sells the same
// models on terms of its own, so none of them is here.
var listedVendors = map[string]string{"anthropic": "claude-", "openai": "gpt-"}

// listPriceModel is a stored "provider/model" as the price table's id, "" for
// one that is not a listed vendor's own. The table takes exact ids only, so
// what follows the provider is left as it is.
func listPriceModel(stored string) string {
	provider, id, _ := strings.Cut(stored, "/")
	if prefix := listedVendors[provider]; prefix != "" && strings.HasPrefix(id, prefix) {
		return id
	}
	return ""
}

// childRetryEvery is how long a conversation that waits only for a sub-agent
// at work is left alone while nothing says that anything changed. The
// sub-agent's end is no idle of its row, so without a last look now and then
// its rows would come only with the owner's next turn.
const childRetryEvery = time.Hour

// SessionsToImport is agentlog.AnalyticsPuller's choice of conversations.
func (module) SessionsToImport(rows []db.AgentConversation, cursors map[string]agentlogdb.AgentLogCursor,
	now time.Time, live func(int64) bool) []agentlog.ImportCandidate {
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
		if stamp.IsZero() {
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
	// Only the newest row of a conversation says whether there is anything to
	// read: an older one that ended knows nothing of the sub-agents at work.
	todo := out[:0]
	for _, c := range out {
		cursor := cursors[c.SessionID]
		if busy[c.SessionID] || agentlogdb.CursorStamp(c.Stamp) <= cursor.IdleAt || waits(cursor, c.Stamp, now) && live(c.RowID) {
			continue
		}
		todo = append(todo, c)
	}
	return todo
}

// waits says that the conversation was read for stamp, less than
// childRetryEvery ago, and that all that was missing is a sub-agent's end. A
// clock set back does not make it wait longer.
func waits(c agentlogdb.AgentLogCursor, stamp, now time.Time) bool {
	since := now.Sub(agentlogdb.ParseCursorStamp(c.ImportedAt))
	return c.WaitingAt == agentlogdb.CursorStamp(stamp) && since >= 0 && since < childRetryEvery
}

// settledAt is the moment up to which the conversation's row says it did all
// it had to; working instead when it is doing something now. A row whose
// program is gone keeps the state it died in, and a relaunch clears that
// state, so its new run's start stands for what the last one left. A row that
// never had a state (the plugin did not load) is read once as it runs, and
// again when its program is gone: that is a moment after the start.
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
		at = later(r.RunSince, r.FirstSeen)
		if !at.IsZero() && !live(r.RowID) {
			at = at.Add(time.Millisecond)
		}
		return at, false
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
	im := &importer{exports: exports, r: r, seen: map[string]hold{r.SessionID: holdNone},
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
	if _, err := im.conversation(ctx, doc, lane{}, agentlogdb.CursorStamp(r.Stamp), holdNone); err != nil {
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
	// seen is what each conversation read in this Import still waits for;
	// two parents may name the same sub-agent.
	seen map[string]hold
	// spent: a sub-agent was read whose rows were not stored before, or a
	// stored one with all below it. The next one is for the budget to allow.
	spent bool
	res   *agentlog.ImportResult
}

// hold is what keeps a conversation from being read to its end.
type hold int

const (
	holdNone    hold = iota
	holdWorking      // it, or a sub-agent below it, is still at work
	holdBlocked      // a sub-agent failed or is left for the next scan
)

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
	if err := doc.setInfo(info); err != nil {
		return nil, err
	}
	for kind, n := range doc.unknown {
		im.res.Unknown[kind] += n
	}
	return doc, nil
}

// conversation imports what doc has after its cursor: first the sub-agents
// named there, so that the cursor never passes one whose rows are not in the
// result. idle_at becomes settled when nothing holds the conversation, self
// (what the caller knows of it) included, and stays as it was otherwise.
func (im *importer) conversation(ctx context.Context, doc *exportDoc, l lane, settled string, self hold) (hold, error) {
	old := im.r.Cursors[doc.id]
	from, last := doc.after(old.LastMessageID)
	held, why, err := im.children(ctx, doc, from, l.depth+1)
	if err != nil {
		return holdBlocked, err
	}
	why = max(why, self)
	passed := false // the cursor is at a message that stays before it
	for {
		to := doc.slice(from, im.r.MaxRows, l.child == "")
		for _, m := range doc.messages[from:to] {
			if passed = passed || m.unfinished() || m.names(held); !passed {
				last = first(m.id, last)
			}
		}
		next := agentlogdb.AgentLogCursor{SessionID: doc.id, LastMessageID: last, IdleAt: old.IdleAt}
		end := to == len(doc.messages)
		switch {
		case end && why == holdNone:
			next.IdleAt = settled
		case end && why == holdWorking:
			next.WaitingAt = agentlogdb.CursorStamp(im.r.Stamp)
		}
		im.res.Conversations = append(im.res.Conversations, agentlog.ImportedConversation{Next: next, Batch: im.batch(doc, from, to, l)})
		if end {
			return why, nil
		}
		from = to
	}
}

// children imports the sub-agents named in the messages at from and later, and returns
// the ones the conversation still waits for, with the strongest reason. The
// error is ctx's.
func (im *importer) children(ctx context.Context, doc *exportDoc, from, depth int) (held map[string]bool, why hold, err error) {
	refs := doc.children(from)
	if depth > sessionfeed.MaxSubagentDepth {
		if len(refs) > 0 {
			im.res.Unknown["subagent-too-deep"] += len(refs)
		}
		return nil, holdNone, nil
	}
	// The longest untried goes first, so each gets its turn whatever became of
	// the others. Only one read for this very idle and found at work steps
	// back, and no longer than a whole conversation would (waits).
	now := im.r.Now()
	steppedBack := func(ref childRef) bool {
		return waits(im.r.Cursors[ref.id], im.r.Stamp, now) && !im.r.Ended()
	}
	sort.SliceStable(refs, func(i, j int) bool {
		if a, b := steppedBack(refs[i]), steppedBack(refs[j]); a != b {
			return b
		}
		return im.r.Cursors[refs[i].id].ImportedAt < im.r.Cursors[refs[j].id].ImportedAt
	})
	held = map[string]bool{}
	for _, ref := range refs {
		if got, ok := im.seen[ref.id]; ok {
			if got != holdNone {
				held[ref.id], why = true, max(why, got)
			}
			continue
		}
		if im.r.Cursors[ref.id].IdleAt > agentlogdb.CursorStamp(ref.at) {
			continue // read to its end after it was last named
		}
		if im.r.Cursors[notChildOf(doc.id, ref.id)].Revision > 0 {
			continue
		}
		if im.spent && im.r.Stop() {
			im.res.Incomplete, held[ref.id], why = true, true, holdBlocked
			continue
		}
		im.seen[ref.id] = holdNone // for one below that names it again
		// One stored before is only the way to those below it, which may use
		// the export a spent budget still allows.
		im.spent = im.spent || im.r.Cursors[ref.id].Revision == 0
		got, err := im.child(ctx, doc.id, ref, depth)
		im.spent = true
		if ctx.Err() != nil {
			return nil, holdBlocked, ctx.Err()
		}
		if err != nil {
			im.res.Failures = append(im.res.Failures, agentlog.ImportFailure{SessionID: ref.id, Err: err})
			got = holdBlocked
		}
		if _, ok := im.seen[ref.id]; ok {
			im.seen[ref.id] = got
		}
		if got != holdNone {
			held[ref.id], why = true, max(why, got)
		}
	}
	return held, why, nil
}

// notChildOf is the cursor that says that parent names child but did not start
// it. It is no cursor of child's own: that one would tell the conversation
// that did start it that its rows are stored.
func notChildOf(parent, child string) string { return parent + "/" + child }

// child imports one sub-agent; holdNone says that nothing more of it is to
// come.
func (im *importer) child(ctx context.Context, parent string, ref childRef, depth int) (hold, error) {
	asked := im.r.Now() // what it writes from here on is not in the export
	doc, err := im.export(ctx, ref.id)
	switch {
	case errors.Is(err, errNoSession):
		im.res.Conversations = append(im.res.Conversations, agentlog.ImportedConversation{Next: agentlogdb.AgentLogCursor{
			SessionID: ref.id, LastMessageID: im.r.Cursors[ref.id].LastMessageID, IdleAt: agentlogdb.CursorStamp(asked)}})
		return holdNone, nil
	case err != nil:
		return holdBlocked, err
	case doc.parent == "" || doc.updated.IsZero():
		return holdBlocked, errFormat // whose it is, or whether it still runs, is not said
	case doc.parent != parent:
		// Another conversation's, which is still to read it: here or in a later
		// Import. A parent never changes, so this one need not ask again.
		delete(im.seen, ref.id)
		im.res.Conversations = append(im.res.Conversations, agentlog.ImportedConversation{Next: agentlogdb.AgentLogCursor{
			SessionID: notChildOf(parent, ref.id), IdleAt: agentlogdb.CursorStamp(asked)}})
		return holdNone, nil
	}
	self := holdWorking
	if doc.idleSince(ref.at) || ref.finished || doc.updated.Before(im.r.RunSince) || im.r.Ended() {
		self = holdNone
	}
	l := lane{child: ref.id, kind: programName(first(doc.agent, ref.agent)), depth: depth}
	return im.conversation(ctx, doc, l, agentlogdb.CursorStamp(asked), self)
}

// batch is the rows of doc's messages from up to to. Everything in it is keyed
// by ids, so a message mapped again writes the same rows.
func (im *importer) batch(doc *exportDoc, from, to int, l lane) agentlogdb.AgentLogBatch {
	b := &batch{im: im, doc: doc, lane: l, session: im.r.SessionID}
	b.out.Lane = l.child
	for i, m := range doc.messages[from:to] {
		b.message(from+i, m)
	}
	if b.linksChildren() {
		for _, ref := range childrenOf(doc.messages[from:to]) {
			b.out.Subagents = append(b.out.Subagents, agentlogdb.AgentSubagent{SessionUUID: b.session, AgentID: ref.id,
				AgentType: programName(ref.agent), Depth: l.depth + 1, SpawnLink: true})
		}
	}
	if l.child != "" && to == len(doc.messages) {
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

// linksChildren is false at the depth where sub-agents are counted, not read.
func (b *batch) linksChildren() bool { return b.lane.depth < sessionfeed.MaxSubagentDepth }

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
	if m.isCall() {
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
	if t.child != "" && b.linksChildren() {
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
