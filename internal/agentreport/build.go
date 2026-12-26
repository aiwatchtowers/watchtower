package agentreport

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"watchtower/internal/agentkind"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/db"
)

// AgentAll is the report's filter for every agent's sessions.
const AgentAll = "all"

// ErrUnknownAgent refuses an agent filter that ValidAgent does not take.
var ErrUnknownAgent = errors.New("unknown agent")

// ErrSessionNotFound is BuildSession's error for a session the workbench
// does not have.
var ErrSessionNotFound = errors.New("session not found")

// ValidAgent says whether agent is a filter BuildOverview takes ("" = all).
func ValidAgent(agent string) bool {
	return agent == "" || agent == AgentAll || agentkind.IsAgent(agent)
}

// AgentChoices is the filters ValidAgent takes as one list, for usage text
// and refusals: AgentAll and every registered agent kind. It reads the
// registry at the call, so ask after the harness modules have registered.
func AgentChoices() string { return AgentAll + ", " + agentkind.Choices("or") }

// unknownAgent is ErrUnknownAgent for agent, with the filters there are.
func unknownAgent(agent string) error {
	return fmt.Errorf("%w %q (must be %s)", ErrUnknownAgent, agent, AgentChoices())
}

// agentsOf is the sorted agents of sessions that keep accepts (nil = every
// one); never nil.
func agentsOf(sessions []agentlogdb.AgentReportSession, keep func(agentlogdb.AgentReportSession) bool) []string {
	out := []string{}
	for _, s := range sessions {
		if (keep == nil || keep(s)) && !slices.Contains(out, s.Agent) {
			out = append(out, s.Agent)
		}
	}
	slices.Sort(out)
	return out
}

// Totals sums the whole window, old-format sessions included for cost and
// tokens; ActiveMS and AwayMS cover the sessions with a time model.
type Totals struct {
	Sessions           int                       `json:"sessions"`
	ActiveMS           int64                     `json:"active_ms"`
	AwayMS             int64                     `json:"away_ms"`
	CostUSD            float64                   `json:"cost_usd"`
	CostEstimatedCalls int                       `json:"cost_estimated_calls"`
	Tokens             agentlogdb.AgentLogTokens `json:"tokens"`
}

// SessionRow is one session's line in the overview. An old-format session
// (stored before the parser kept timing) has no time fields.
type SessionRow struct {
	UUID               string   `json:"session_uuid"`
	Agent              string   `json:"agent"`                // the agent kind
	CostEstimatedCalls int      `json:"cost_estimated_calls"` // API calls of a model without a price: tokens only, cost 0 ("no price")
	StartedAt          string   `json:"started_at"`
	EndedAt            string   `json:"ended_at"`
	Model              string   `json:"model"`
	Branch             string   `json:"branch"`
	ActiveMS           int64    `json:"active_ms"`
	CostUSD            float64  `json:"cost_usd"`
	AvgParallel        float64  `json:"avg_parallel"`
	OldFormat          bool     `json:"old_format"`
	PRs                []string `json:"prs"`
	// TokensNote says the session's API calls carry no token counts: its
	// agent's log records the calls without them ("tokens not reported by
	// <agent>"); "" when any call carries tokens, or there is no call.
	TokensNote string `json:"tokens_note,omitempty"`
	// ReportedNanoAIU is the session's AI units as its agent's log reports
	// them, in nano-units: absent when unknown, a 0 is a reported 0. It is
	// the agent's own unit, never turned into dollars.
	ReportedNanoAIU *int64 `json:"reported_nano_aiu,omitempty"`
}

// Overview is the report of one workbench over a period (`agents report --json`).
type Overview struct {
	WorkbenchID int64  `json:"workbench_id"`
	Enabled     bool   `json:"enabled"`
	Since       string `json:"since"`
	Until       string `json:"until"`
	// Agent is the filter applied (AgentAll or an agent kind); Agents the agents
	// with sessions in the filtered period; AgentFilter every agent
	// with sessions in the unfiltered period, present only when there is more
	// than one.
	Agent       string        `json:"agent"`
	Agents      []string      `json:"agents"`
	AgentFilter []string      `json:"agent_filter,omitempty"`
	Totals      Totals        `json:"totals"`
	Time        TimeSplit     `json:"time"`
	Subagents   Subagents     `json:"subagents"`
	Commands    []CommandRow  `json:"commands"`
	Models      []ModelRow    `json:"models"`
	Hints       []Hint        `json:"hints"`
	Context     ContextReport `json:"context"`
	Skills      SkillsReport  `json:"skills"`
	Trouble     TroubleReport `json:"trouble"`
	Tasks       []TaskRow     `json:"tasks"`
	TasksMore   int           `json:"tasks_more"`
	// Spend is filled by AddSpend on the report path only; BuildOverview
	// leaves it empty (the coach never reads it).
	Spend SpendReport `json:"spend"`
	// TasksAgentMS and TasksCostUSD total every touched task, the ones past
	// TasksMax included (the coach divides them by len(Tasks)+TasksMore).
	TasksAgentMS      int64        `json:"-"`
	TasksCostUSD      float64      `json:"-"`
	Sessions          []SessionRow `json:"sessions"`
	OldFormatSessions int          `json:"old_format_sessions"`
	// Signals are the period's coach signal counts (CountSignals).
	Signals SignalCounts `json:"-"`
	Import  ImportState  `json:"import"`
	// period is the period's spend walk, kept for AddSpend.
	period *DaySpend
}

// ImportState is how far the workbench's history import got (spec D6):
// waiting_for_move (agentlog.db has no move marker yet, so no scan runs),
// not_started (no scan recorded progress yet), loading (the last scan
// stopped before the end of its listing) or done.
type ImportState struct {
	State       string `json:"state"`
	FilesStored int    `json:"files_stored"`
	UpdatedAt   string `json:"updated_at,omitempty"` // absent while waiting_for_move or not_started
}

// ImportStateOf maps a progress row (nil = none yet) to its state.
func ImportStateOf(p *agentlogdb.ImportProgress) ImportState {
	switch {
	case p == nil:
		return ImportState{State: "not_started"}
	case p.Complete:
		return ImportState{State: "done", FilesStored: p.FilesStored, UpdatedAt: p.UpdatedAt}
	default:
		return ImportState{State: "loading", FilesStored: p.FilesStored, UpdatedAt: p.UpdatedAt}
	}
}

// SessionDetail is one session's drill-down (`agents report --session`).
type SessionDetail struct {
	Session   SessionRow   `json:"session"`
	Time      TimeSplit    `json:"time"`
	Subagents Subagents    `json:"subagents"`
	Hints     []Hint       `json:"hints"`
	Lanes     []Lane       `json:"lanes"`
	Commands  []CommandRow `json:"commands"`
	// NoData says a terminal session of the workbench carries the uuid but no
	// rows of it are stored yet: only Session's uuid and agent are set.
	NoData bool `json:"no_data,omitempty"`
}

// built is everything BuildOverview and BuildSession derive from the rows.
type built struct {
	rows     []SessionRow
	views    map[string]SessionView
	agents   map[string]string                        // each session's agent
	events   map[string][]agentlogdb.AgentReportEvent // sessions with a time model only
	segments map[string][]Segment
	time     map[string]TimeSplit
	subs     map[string]Subagents
	lanes    map[string][]Lane
	totals   Totals
}

// assemble models every session of sessions; allEvents are keyed by uuid.
// A row counts its session's every call; the totals count the calls in
// [from, to] only (zero = open; a ts that does not parse is inside), the
// window the spend walk charges, so the spend categories add up to them.
func assemble(sessions []agentlogdb.AgentReportSession, allEvents map[string][]agentlogdb.AgentReportEvent, from, to time.Time) built {
	w := spendWalk{from: from, to: to}
	b := built{
		rows: []SessionRow{}, views: map[string]SessionView{}, agents: map[string]string{}, events: map[string][]agentlogdb.AgentReportEvent{},
		segments: map[string][]Segment{}, time: map[string]TimeSplit{}, subs: map[string]Subagents{}, lanes: map[string][]Lane{},
	}
	for _, s := range sessions {
		evs := allEvents[s.SessionUUID]
		b.agents[s.SessionUUID] = s.Agent
		row := SessionRow{UUID: s.SessionUUID, Agent: s.Agent, StartedAt: s.StartedAt, EndedAt: s.EndedAt, Model: s.Model,
			Branch: s.GitBranch, OldFormat: s.OldFormat, PRs: []string{}, ReportedNanoAIU: s.ReportedNanoAIU}
		var in, out, read, w5m, w1h int64
		compactions, calls := 0, 0
		for _, e := range evs {
			switch e.Kind {
			case "api_call":
				calls++
				row.CostUSD += e.CostUSD
				if e.CostEstimated {
					row.CostEstimatedCalls++
				}
				in += e.InputTokens
				out += e.OutputTokens
				read += e.CacheReadTokens
				w5m += e.CacheWrite5mTokens
				w1h += e.CacheWrite1hTokens
				if w.inWindow(e.TS) {
					if e.CostEstimated {
						b.totals.CostEstimatedCalls++
					}
					b.totals.CostUSD += e.CostUSD
					b.totals.Tokens.Input += e.InputTokens
					b.totals.Tokens.Output += e.OutputTokens
					b.totals.Tokens.CacheRead += e.CacheReadTokens
					b.totals.Tokens.CacheWrite5m += e.CacheWrite5mTokens
					b.totals.Tokens.CacheWrite1h += e.CacheWrite1hTokens
				}
			case "compaction":
				compactions++
			case "pr_link":
				if e.Target != "" && !slices.Contains(row.PRs, e.Target) {
					row.PRs = append(row.PRs, e.Target)
				}
			}
		}
		if calls > 0 && in+out+read+w5m+w1h == 0 {
			row.TokensNote = tokensNotReported(s.Agent)
		}
		b.totals.Sessions++
		if !s.OldFormat {
			ts, segs := SessionTime(evs)
			sa, lanes := SessionSubagents(evs)
			row.ActiveMS = ts.ActiveMS
			row.AvgParallel = sa.AvgParallel
			b.events[s.SessionUUID] = evs
			b.segments[s.SessionUUID] = segs
			b.time[s.SessionUUID] = ts
			b.subs[s.SessionUUID] = sa
			b.lanes[s.SessionUUID] = lanes
			b.views[s.SessionUUID] = SessionView{UUID: s.SessionUUID, Time: ts, Subagents: sa, CostUSD: row.CostUSD,
				Compactions: compactions, CacheReadShare: cacheReadShare(in, read, w5m, w1h)}
		}
		b.rows = append(b.rows, row)
	}
	return b
}

// tokensNotReported is a SessionRow's TokensNote for agent.
func tokensNotReported(agent string) string {
	return "tokens not reported by " + cmp.Or(agentkind.Kind(agent).DisplayName(), agent)
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func eventsByUUID(events []agentlogdb.AgentReportEvent) map[string][]agentlogdb.AgentReportEvent {
	by := map[string][]agentlogdb.AgentReportEvent{}
	for _, e := range events {
		by[e.SessionUUID] = append(by[e.SessionUUID], e)
	}
	return by
}

func flatten(by map[string][]agentlogdb.AgentReportEvent) []agentlogdb.AgentReportEvent {
	var out []agentlogdb.AgentReportEvent
	for _, evs := range by {
		out = append(out, evs...)
	}
	return out
}

// BuildOverview reports a workbench's sessions of agent (AgentAll or an agent
// kind; "" = all, anything else is ErrUnknownAgent) that started or ended at or
// after since (zero = all) up to now, with the hints written in lang. It
// answers whatever the analytics switch: an off workbench shows the rows it
// has. main (watchtower.db: the switch, the board) and al (agentlog.db) are
// only read.
func BuildOverview(main *db.DB, al *agentlogdb.DB, workbenchID int64, since, now time.Time, lang Lang, agent string) (*Overview, error) {
	if !ValidAgent(agent) {
		return nil, unknownAgent(agent)
	}
	if agent == "" {
		agent = AgentAll
	}
	enabled, err := main.WorkbenchAgentAnalytics(workbenchID)
	if err != nil {
		return nil, err
	}
	sinceStr := ""
	ov := &Overview{WorkbenchID: workbenchID, Enabled: enabled, Until: now.UTC().Format(time.RFC3339), Agent: agent}
	if !since.IsZero() {
		sinceStr = since.UTC().Format(tsLayout)
		ov.Since = since.UTC().Format(time.RFC3339)
	}
	moved, err := al.Moved()
	if err != nil {
		return nil, err
	}
	progress, err := al.ImportProgress(workbenchID)
	if err != nil {
		return nil, err
	}
	ov.Import = ImportStateOf(progress)
	if !moved {
		// Durable, unlike a failed Turn On's error: the pane says why nothing loads.
		ov.Import = ImportState{State: "waiting_for_move"}
	}
	// Nothing after now: a session that starts later is not part of this period.
	nowStr := now.UTC().Format(tsLayout)
	// The unfiltered period's sessions decide agent_filter; a filter then
	// keeps its agent's.
	sessions, err := al.AgentReportSessions(workbenchID, sinceStr, nowStr, "")
	if err != nil {
		return nil, err
	}
	sessions = slices.DeleteFunc(sessions, func(s agentlogdb.AgentReportSession) bool { return s.StartedAt > nowStr })
	present := agentsOf(sessions, nil)
	if agent != AgentAll {
		sessions = slices.DeleteFunc(sessions, func(s agentlogdb.AgentReportSession) bool { return s.Agent != agent })
	}
	ov.Agents = agentsOf(sessions, nil)
	if len(present) > 1 {
		ov.AgentFilter = present
	}
	uuids := make([]string, len(sessions))
	for i, s := range sessions {
		uuids[i] = s.SessionUUID
	}
	events, err := al.AgentReportEvents(uuids)
	if err != nil {
		return nil, err
	}
	targets, err := main.AgentReportTargets(workbenchID)
	if err != nil {
		return nil, err
	}
	allEvents := eventsByUUID(events)
	b := assemble(sessions, allEvents, since, now)
	wb, err := main.GetWorkbench(workbenchID)
	if err != nil {
		return nil, err
	}
	var spend map[string]*DaySpend
	var periodSpend *DaySpend
	ov.Context, ov.Skills, spend, periodSpend, err = loadBlocks(al, sessions, allEvents, wb.FolderPath, since, now)
	if err != nil {
		return nil, err
	}
	ov.Trouble, err = loadTrouble(al, sessions, allEvents, now)
	if err != nil {
		return nil, err
	}
	ov.Context.Lead, ov.Skills.Lead, ov.Trouble.Lead = leads(lang, ov.Context, ov.Skills, ov.Trouble)

	for _, r := range b.rows {
		if r.OldFormat {
			ov.OldFormatSessions++
		}
	}
	for _, id := range uuids {
		ts, ok := b.time[id]
		if !ok {
			continue
		}
		ov.Time.plus(ts)
		ov.Subagents.plus(b.subs[id])
	}
	ov.Time.seal()
	ov.Totals = b.totals
	ov.Totals.ActiveMS, ov.Totals.AwayMS = ov.Time.ActiveMS, ov.Time.AwayMS
	ov.period, ov.Spend = periodSpend, emptySpend()

	// The model rows count the calls the totals count: those in [since, now].
	win := spendWalk{from: since, to: now}
	ov.Models = nonNil(Models(slices.DeleteFunc(flatten(allEvents), func(e agentlogdb.AgentReportEvent) bool {
		return !win.inWindow(e.TS)
	})))
	ov.Commands = nonNil(Commands(flatten(b.events)))
	tasks := touched(Tasks(targets, b.segments, b.events, now))
	ov.Tasks, ov.TasksMore = capTasks(tasks)
	for _, r := range tasks {
		ov.TasksAgentMS += r.AgentMS
		ov.TasksCostUSD += r.CostUSD
	}
	hin := HintInput{Lang: lang, Context: ov.Context, Skills: ov.Skills, Trouble: ov.Trouble, Sessions: b.views, Agents: b.agents,
		Tasks:   tasks,
		Targets: targets, Events: b.events, Since: since, Now: now, Spend: spend}
	ov.Signals = CountSignals(hin, hintSessions(hin))
	hin.Signals = &ov.Signals
	ov.Hints = nonNil(Hints(hin))
	ov.Sessions = b.rows
	return ov, nil
}

// loadBlocks reads the baseline parts and the skill listing of the sessions
// with the v2 facts and measures the context and skills blocks, the context
// rows priced by the spend walk of the same sessions (attachContextCosts),
// that walk per session, its calls in [from, to] (the hints C4–C5; zero =
// open), and its sum over every session (the spend block); folder is the
// workbench folder for the disk sizes ("" = none).
func loadBlocks(al *agentlogdb.DB, sessions []agentlogdb.AgentReportSession, events map[string][]agentlogdb.AgentReportEvent,
	folder string, from, to time.Time) (ContextReport, SkillsReport, map[string]*DaySpend, *DaySpend, error) {
	var facts []string
	for _, s := range sessions {
		if s.Facts {
			facts = append(facts, s.SessionUUID)
		}
	}
	var parts []agentlogdb.AgentContextPart
	var listing []agentlogdb.AgentSkillListed
	if len(facts) > 0 {
		var err error
		if parts, err = al.AgentReportContextParts(facts); err != nil {
			return ContextReport{}, SkillsReport{}, nil, nil, err
		}
		if listing, err = al.AgentReportSkillListing(facts); err != nil {
			return ContextReport{}, SkillsReport{}, nil, nil, err
		}
	}
	ctx := Context(sessions, events, parts, folder)
	total, all, by := walkSpend(sessions, events, parts, listing, from, to)
	attachContextCosts(&ctx, total)
	return ctx, Skills(sessions, events, parts, listing), by, all, nil
}

// loadTrouble reads the subagents of the sessions with the v2 facts and
// measures the trouble block as of now.
func loadTrouble(al *agentlogdb.DB, sessions []agentlogdb.AgentReportSession, events map[string][]agentlogdb.AgentReportEvent,
	now time.Time) (TroubleReport, error) {
	var facts []string
	for _, s := range sessions {
		if s.Facts {
			facts = append(facts, s.SessionUUID)
		}
	}
	var subs []agentlogdb.AgentSubagent
	if len(facts) > 0 {
		var err error
		if subs, err = al.AgentReportSubagents(facts); err != nil {
			return TroubleReport{}, err
		}
	}
	return Trouble(sessions, events, subs, now), nil
}

// touched keeps the task rows the period's sessions worked on (agent time,
// cost or a session naming the target), the costliest first, then by agent
// time; a board of hundreds of untouched targets would otherwise list them all.
func touched(rows []TaskRow) []TaskRow {
	out := slices.DeleteFunc(rows, func(r TaskRow) bool { return r.AgentMS == 0 && r.CostUSD == 0 && len(r.Sessions) == 0 })
	slices.SortStableFunc(out, func(a, b TaskRow) int {
		return cmp.Or(cmp.Compare(b.CostUSD, a.CostUSD), cmp.Compare(b.AgentMS, a.AgentMS), cmp.Compare(a.TargetID, b.TargetID))
	})
	return nonNil(out)
}

// TasksMax is how many touched tasks the overview lists.
const TasksMax = 50

// capTasks keeps the first TasksMax rows of touched's order and counts the rest.
func capTasks(rows []TaskRow) ([]TaskRow, int) {
	if len(rows) <= TasksMax {
		return rows, 0
	}
	return rows[:TasksMax], len(rows) - TasksMax
}

// BuildSession drills into one session of the workbench as of now, with the
// hints written in lang. Its lanes start with the main agent's (AgentID "")
// unless the session is old-format.
func BuildSession(main *db.DB, al *agentlogdb.DB, workbenchID int64, sessionUUID string, now time.Time, lang Lang) (*SessionDetail, error) {
	all, err := al.AgentReportSessions(workbenchID, "", "", "")
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(all, func(s agentlogdb.AgentReportSession) bool { return s.SessionUUID == sessionUUID })
	if i < 0 {
		return notImported(main, workbenchID, sessionUUID)
	}
	events, err := al.AgentReportEvents([]string{sessionUUID})
	if err != nil {
		return nil, err
	}
	targets, err := main.AgentReportTargets(workbenchID)
	if err != nil {
		return nil, err
	}
	by := eventsByUUID(events)
	b := assemble(all[i:i+1], by, time.Time{}, time.Time{})
	det := &SessionDetail{Session: b.rows[0], Time: b.time[sessionUUID], Subagents: b.subs[sessionUUID],
		Lanes: []Lane{}, Commands: nonNil(Commands(b.events[sessionUUID]))}
	if segs, ok := b.segments[sessionUUID]; ok {
		det.Lanes = append(det.Lanes, Lane{AgentID: "", Segments: nonNil(segs)})
		det.Lanes = append(det.Lanes, b.lanes[sessionUUID]...)
	}
	folder, err := sessionFolder(main, workbenchID, all[i])
	if err != nil {
		return nil, err
	}
	// The whole session (no window): its C4–C5 scale over its own span.
	ctx, skills, spend, _, err := loadBlocks(al, all[i:i+1], by, folder, time.Time{}, time.Time{}) // the folder: C1's open_file fix
	if err != nil {
		return nil, err
	}
	trouble, err := loadTrouble(al, all[i:i+1], by, now)
	if err != nil {
		return nil, err
	}
	ctx.Lead, skills.Lead, trouble.Lead = leads(lang, ctx, skills, trouble)
	tasks := Tasks(targets, b.segments, b.events, now)
	det.Hints = nonNil(Hints(HintInput{Lang: lang, Context: ctx, Skills: skills, Trouble: trouble, Sessions: b.views, Agents: b.agents, Tasks: tasks,
		Targets: targets, Events: b.events, Now: now, Spend: spend, WholeSession: true}))
	return det, nil
}

// notImported answers for a session without stored rows: "no imported data" when a
// terminal session of the workbench carries its uuid, else not found.
func notImported(main *db.DB, workbenchID int64, sessionUUID string) (*SessionDetail, error) {
	kind, err := main.WorkbenchAgentSessionKind(workbenchID, sessionUUID)
	if err != nil {
		return nil, err
	}
	if kind == "" {
		return nil, fmt.Errorf("session %s not found in workbench %d: %w", sessionUUID, workbenchID, ErrSessionNotFound)
	}
	return &SessionDetail{NoData: true, Session: SessionRow{UUID: sessionUUID, Agent: kind, PRs: []string{}},
		Hints: []Hint{}, Lanes: []Lane{}, Commands: []CommandRow{}}, nil
}

// sessionFolder is the bench folder agent session s ran for (its terminal
// row's folder, db.SessionFolderPath; spec §6.9): the folder whose CLAUDE.md
// and rules the session's context block measures. A session with no
// terminal row on the workbench reads the workbench folder.
func sessionFolder(main *db.DB, workbenchID int64, s agentlogdb.AgentReportSession) (string, error) {
	// The lookup is chosen by the agent's own key, not by a name check; an
	// agent without its own goes through the agent session ledger.
	untagged := main.ClaudeTerminalSessionIDs // also for a session with no agent of this version
	lookups := map[string]func([]string) (map[string]int64, error){
		string(agentkind.Claude): untagged,
		string(agentkind.Codex):  main.CodexTerminalSessionIDs,
	}
	lookup, known := lookups[s.Agent]
	switch {
	case known:
	case s.Agent != "" && agentkind.IsAgent(s.Agent): // another agent's rows on this workbench, by its own kind
		lookup = func(u []string) (map[string]int64, error) {
			return main.LedgerTerminalSessionIDs(workbenchID, s.Agent, u)
		}
	default:
		lookup = untagged
	}
	ids, err := lookup([]string{s.SessionUUID})
	if err != nil {
		return "", err
	}
	if id, ok := ids[s.SessionUUID]; ok {
		row, err := main.GetTerminalSession(id)
		if err != nil {
			return "", err
		}
		if row.WorkbenchID.Valid && row.WorkbenchID.Int64 == workbenchID {
			path, _, err := main.SessionFolderPath(context.Background(), id)
			return path, err
		}
	}
	wb, err := main.GetWorkbench(workbenchID)
	if err != nil {
		return "", err
	}
	return wb.FolderPath, nil
}
