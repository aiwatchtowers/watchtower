import Foundation
import GRDB

/// What a Claude Code session's workbench hooks last reported
/// (`terminal_sessions.agent_state`, migration 00098). Go is the only writer;
/// the Desktop reads it and never resets it.
package enum SessionAgentState: String, Sendable {
    case working, waiting, approval
}

/// One row of `TerminalSessionQueries.fetchAgentStates`: the stored state of
/// a session — the hook state, finished, the error, its open asks — and what
/// a notice about it names.
package struct SessionAgentStateRow: Decodable, FetchableRecord, Equatable, Sendable {
    package var id: Int64
    package var projectID: Int64?
    package var title: String
    /// The raw column; a value this build does not know reads as no state.
    package var agentState: String?
    /// UTC with milliseconds, `2026-10-03T12:34:56.789Z`.
    package var agentStateAt: String?
    /// nil for a standalone terminal or a workbench that no longer exists.
    package var workbenchName: String?
    /// Set by `finish_session` (same format as `agentStateAt`); nil = not
    /// finished. Any `working` write clears it.
    package var finishedAt: String?
    /// The last `finish_session` summary, kept after `finishedAt` clears.
    package var finishSummary: String
    /// The `agentStateAt` of the StopFailure write that set it; nil = no
    /// error.
    package var agentFailedAt: String?
    /// The StopFailure error type; '' when unknown.
    package var agentError: String
    /// The session's `owner_asks` with `status = 'open'`.
    package var openAsks: Int
    /// The oldest of those asks; nil when none is open.
    package var oldestOpenAskID: Int64?
    /// Those of the open asks whose kind is `question` (#534): one keeps
    /// the session the owner's move; none, with asks open, is Ready to
    /// check.
    package var openQuestionAsks: Int
    /// Those of the open asks whose kind is `review` (#534); the rest of
    /// the non-question asks are checks.
    package var openReviewAsks: Int
    /// The background agents the last Stop or subagent report counted
    /// (migration 00106); nil = never reported.
    package var agentBackground: Int?
    /// When that count was reported (same format as `agentStateAt`).
    package var agentBackgroundAt: String?
    /// The background shells (`run_in_background` Bash) the same Stop
    /// counted beside `agentBackground` (migration 00186, board #1712),
    /// stamped by `agentBackgroundAt`; nil = none, unknown, or a database
    /// without the column.
    package var agentBackgroundShells: Int?
    /// The Chat question the Stop ask guard recorded (migration 00107, Go
    /// writes only): JSON `{"question", "options"}`; nil = none.
    package var chatQuestion: String?
    /// When it was recorded (same format as `agentStateAt`), kept raw: the
    /// escalation passes it back to Go verbatim as `--at`.
    package var chatQuestionAt: String?
    /// When the hooks last stored the main agent's working directory
    /// (migration 00110, board #565); nil = none, or a database without the
    /// column. Only a change of it is used: the sessions' places re-read
    /// their cwds then.
    package var agentCwdAt: String?
    /// `terminal_sessions.kind` (`claude`, `codex`, a shell's kind); nil for
    /// a row built without it. A working codex row's failed turn is read
    /// from its rollout by the session probe (board #959).
    package var kind: String?
    /// Why the session host's rollout watch cannot read this working codex
    /// row's rollout (migration 00175, Go writes): `missing`, `permission`,
    /// `compressed` or `unreadable`; nil = watched, or a database without
    /// the column. A hook-plugin agent's row holds only `unreadable`, and
    /// there it means `eventsLost`.
    package var agentWatchIssue: String?
    /// The highest round among the session's open asks hidden in the spec
    /// review author loop (`SpecLoopRoundSQL` in Go); 0 = none in the loop.
    package var specReviewRound: Int
    /// `terminal_sessions.parent_session_id` (migration 00209): the session
    /// that started this one as its sub-session; nil for a top-level row or
    /// a database without the column.
    package var parentSessionID: Int64?
    /// The session's delivered agent messages that may still sit typed in
    /// its prompt (`typed_not_submitted`, `prompt_cleared_at` NULL; spec
    /// 2026-11-18 §6.6); 0 for a database without them.
    package var promptMessages: Int
    /// A pending `permission_requests` row of a call that may be drawing a
    /// dialog of its own in the terminal (migration 00268, #3700): lines
    /// wait from the call's start, before the state says approval. False for
    /// a database without the column.
    package var terminalDialog: Bool
    /// The request the Workchat's card shows
    /// (`TerminalSessionQueries.shownRequestClause`): a pending ordinary
    /// prompt, else the newest dialog past
    /// `SessionAgentStatus.terminalDialogDelay`. nil with neither.
    package var shownRequestID: Int64?
    /// `terminal_sessions.agent_open_tools` (migration 00274, Go writes): the
    /// tool calls open now, JSON conversation -> step -> stamp, of an agent
    /// that reports no permission prompt; nil = none, or a database without
    /// the column. Read through `SessionAgentStatus.toolCallOpen`.
    package var agentOpenTools: String?
    /// `KeptToolChanges.unrecorded` of the row's own kind: from then on
    /// `agentOpenTools` misses a call. Set by the reader of the rows, not a column.
    package var toolsUnrecordedAt: Date?
    /// `terminal_sessions.start_notice` (migration 00184), which every launch keeps current (`HookNotice`); nil = none,
    /// or a database without the column.
    package var startNotice: String?

    package init(
        id: Int64,
        projectID: Int64?,
        title: String,
        agentState: String?,
        agentStateAt: String?,
        workbenchName: String?,
        finishedAt: String? = nil,
        finishSummary: String = "",
        agentFailedAt: String? = nil,
        agentError: String = "",
        openAsks: Int = 0,
        oldestOpenAskID: Int64? = nil,
        openQuestionAsks: Int? = nil,
        openReviewAsks: Int = 0,
        agentBackground: Int? = nil,
        agentBackgroundAt: String? = nil,
        agentBackgroundShells: Int? = nil,
        chatQuestion: String? = nil,
        chatQuestionAt: String? = nil,
        agentCwdAt: String? = nil,
        kind: String? = nil,
        agentWatchIssue: String? = nil,
        specReviewRound: Int = 0,
        parentSessionID: Int64? = nil,
        promptMessages: Int = 0,
        terminalDialog: Bool = false,
        shownRequestID: Int64? = nil,
        agentOpenTools: String? = nil,
        startNotice: String? = nil
    ) {
        self.agentOpenTools = agentOpenTools
        self.shownRequestID = shownRequestID
        self.terminalDialog = terminalDialog
        self.startNotice = startNotice
        self.parentSessionID = parentSessionID
        self.promptMessages = promptMessages
        self.id = id
        self.projectID = projectID
        self.title = title
        self.agentState = agentState
        self.agentStateAt = agentStateAt
        self.workbenchName = workbenchName
        self.finishedAt = finishedAt
        self.finishSummary = finishSummary
        self.agentFailedAt = agentFailedAt
        self.agentError = agentError
        self.openAsks = openAsks
        self.oldestOpenAskID = oldestOpenAskID
        // nil = every open ask is a question: the reading before asks had
        // kinds here (#534), so a row built without them keeps its state.
        self.openQuestionAsks = openQuestionAsks ?? openAsks
        self.openReviewAsks = openReviewAsks
        self.agentBackground = agentBackground
        self.agentBackgroundAt = agentBackgroundAt
        self.agentBackgroundShells = agentBackgroundShells
        self.chatQuestion = chatQuestion
        self.chatQuestionAt = chatQuestionAt
        self.agentCwdAt = agentCwdAt
        self.kind = kind
        self.agentWatchIssue = agentWatchIssue
        self.specReviewRound = specReviewRound
    }

    package var stored: SessionAgentState? { agentState.flatMap(SessionAgentState.init(rawValue:)) }

    /// The row's agent; nil for a shell or a row built without a kind.
    package var agent: AgentKind? { kind.flatMap(AgentKind.init(rawValue:)) }

    /// Watchtower lost this agent's events: its plugin reported (the mark's
    /// one writer, Go `db.MarkHookPluginLost`) that the event stream is gone, so nobody can tell the session's state,
    /// a permission prompt on screen included. The one reader of the pair
    /// "hook-plugin agent + `unreadable`" here (Go `db.EventsLost`). The
    /// stored code is `unreadable` because the column's CHECK has no code of
    /// its own for it; a hook-plugin agent has no rollout, so the watch never
    /// writes the code for one. Every screen and check reads this, never the
    /// pair; the code shown is `lost`. Only a new run clears it.
    package var eventsLost: Bool {
        agentWatchIssue == "unreadable" && agent?.row?.caps.hookPlugin == true
    }

    /// The code the row shows (Go `db.WatchIssueCode`): `lost` when its events
    /// are, `silent` for a hook-plugin agent's `missing` (it has no log to
    /// miss: the session host stopped the run because its plugin did not
    /// answer), else the stored one.
    package var watchIssueCode: String? {
        if eventsLost { return "lost" }
        return agentWatchIssue == "missing" && agent?.row?.caps.hookPlugin == true ? "silent" : agentWatchIssue
    }

    package enum CodingKeys: String, CodingKey {
        case id, title
        case projectID = "project_id"
        case agentState = "agent_state"
        case agentStateAt = "agent_state_at"
        case workbenchName = "workbench_name"
        case finishedAt = "finished_at"
        case finishSummary = "finish_summary"
        case agentFailedAt = "agent_failed_at"
        case agentError = "agent_error"
        case openAsks = "open_asks"
        case oldestOpenAskID = "oldest_open_ask_id"
        case openQuestionAsks = "open_question_asks"
        case openReviewAsks = "open_review_asks"
        case agentBackground = "agent_background"
        case agentBackgroundAt = "agent_background_at"
        case agentBackgroundShells = "agent_background_shells"
        case chatQuestion = "chat_question"
        case chatQuestionAt = "chat_question_at"
        case agentCwdAt = "agent_cwd_at"
        case kind
        case agentWatchIssue = "agent_watch_issue"
        case specReviewRound = "spec_review_round"
        case parentSessionID = "parent_session_id"
        case promptMessages = "prompt_messages"
        case terminalDialog = "terminal_dialog"
        case agentOpenTools = "agent_open_tools"
        case shownRequestID = "shown_request_id"
        case startNotice = "start_notice"
    }
}

/// A session's effective status — what the dots, captions and notices show
/// (spec 2026-10-03-session-agent-state, decisions 9–12; the state set of
/// spec 2026-10-03-workbench-session-report §4b).
package struct SessionAgentStatus: Equatable, Sendable {
    package let sessionID: Int64
    package let workbenchID: Int64?
    package let workbenchName: String?
    package let title: String
    package private(set) var state: SessionSwitcherPresentation.State
    /// The trusted hook state's `agent_state_at`; nil when no hook state is
    /// trusted (not live, or none written during this run).
    package private(set) var at: String?
    package private(set) var permissionPromptOnScreen = false
    /// The row holds the current run's mark and no state: a stamp of this
    /// run that the SessionStart hook writes only for a folder with the
    /// session state hooks (Go `MarkTerminalAgentRun`, board #396) — the
    /// hooks run, and the agent has not started a turn.
    package let runMarked: Bool
    /// The last `finish_session` summary ('' when none), a finished
    /// notice's body.
    package let finishSummary: String
    /// The row's `finished_at` (nil while not finished): the sessions
    /// panel's finished group orders by it (#480).
    package let finishedAt: String?
    /// An agent's message may still sit typed in the session's prompt
    /// (spec 2026-11-18 §6.6): the row and the pane say so.
    package let messageInPrompt: Bool
    /// A call of this live session may be drawing a dialog of its own in
    /// the terminal (`SessionAgentStateRow.terminalDialog`, #3700).
    package let terminalDialog: Bool
    /// A tool call of this run is open, in any conversation of the session's
    /// terminal (`toolCallOpen(_:startedAt:)`): it may wait at a permission
    /// prompt its agent does not report, so a line's Return is held. The
    /// state shown stays `working`.
    package let toolCallOpen: Bool
    /// The request the Workchat's card shows, by its id
    /// (`SessionAgentStateRow.shownRequestID`). It can move with nothing else
    /// here changing: a dialog passes the delay by the clock alone, and an
    /// ordinary prompt is decided beside an open dialog.
    package let shownRequestID: Int64?
    /// How long a call that may draw its own dialog runs before it shows, so
    /// one that returns at once flashes nothing: Go's `terminalDialogDelay`
    /// (`cmd/workbench_terminal_dialog.go`).
    package static let terminalDialogDelay: TimeInterval = 3
    /// Nothing may be typed: a permission prompt is on screen, or a dialog
    /// of a terminal-only call may be (Go `sessionstate.DialogUp`).
    package var promptUp: Bool { state.kind == .needsApproval || terminalDialog }
    /// The session's last launch could not put the agent's hooks in (its start notice says so, `HookNotice`): no hook
    /// reports in this run, so its state is not known.
    package let hooksMissing: Bool

    package init(
        sessionID: Int64,
        workbenchID: Int64?,
        workbenchName: String?,
        title: String,
        state: SessionSwitcherPresentation.State,
        at: String?,
        runMarked: Bool = false,
        finishSummary: String = "",
        finishedAt: String? = nil,
        messageInPrompt: Bool = false,
        terminalDialog: Bool = false,
        toolCallOpen: Bool = false,
        shownRequestID: Int64? = nil,
        hooksMissing: Bool = false
    ) {
        self.shownRequestID = shownRequestID
        self.terminalDialog = terminalDialog
        self.toolCallOpen = toolCallOpen
        self.hooksMissing = hooksMissing
        self.messageInPrompt = messageInPrompt
        self.sessionID = sessionID
        self.workbenchID = workbenchID
        self.workbenchName = workbenchName
        self.title = title
        self.state = state
        self.at = at
        self.runMarked = runMarked
        self.finishSummary = finishSummary
        self.finishedAt = finishedAt
    }

    /// The §4b order over a row: the hook states count only for a live
    /// session and only when written during the current process run
    /// (`agent_state_at ≥ startedAt`, decision 9) — a state from an earlier
    /// run, an unknown start time or an unreadable stamp counts as none,
    /// never a dead run's state. `finished` and the open asks are not
    /// run-scoped, so they show whether the session runs or not. No
    /// staleness timeout on a hook state: a turn may work for an hour; the
    /// background count's end is `policy`'s alone, read at `now` (#411),
    /// unless `displayOver` — two failed staleness probes in a row for this
    /// count (spec 2026-10-10-session-background-agents §10): then the count
    /// reads as over, with no write. `liveChildren`: the row's live
    /// sub-sessions (`liveChildren(_:liveIDs:)`); a live row resting idle,
    /// or finished with no open ask, while one is live is
    /// `subSessionsWorking` (PROJ-11, spec 2026-11-18 §6.5; Go `Resolve`).
    package static func effective(
        row: SessionAgentStateRow,
        live: Bool,
        startedAt: Date?,
        now: Date,
        policy: SessionBackgroundPolicy = .current,
        displayOver: Bool = false,
        liveChildren: Int = 0
    ) -> SessionSwitcherPresentation.State {
        let hook = live ? trustedHook(row, startedAt: startedAt) : nil
        let failed = hook == .waiting && row.agentFailedAt != nil && row.agentFailedAt == row.agentStateAt
        let background = hook == .waiting && !failed && !displayOver
            ? backgroundWork(row, now: now, policy: policy) : nil
        let kind: SessionSwitcherPresentation.State.Kind
        if hook == .approval {
            kind = .needsApproval
        } else if failed {
            kind = .failed
        } else if hook == .working {
            kind = .working
        } else if background != nil {
            kind = .background
        } else {
            kind = restingKind(row, turnEnded: hook == .waiting, live: live)
        }
        // Background shells alone do not hold the wait on children back: the
        // turn rests as it would without them (Go `Resolve`).
        let resting = kind == .background && background?.agents == 0
            ? restingKind(row, turnEnded: true, live: live) : kind
        let waitsOnChildren = live && liveChildren > 0
            && (resting == .stopped || (resting == .finished && row.openAsks == 0))
        return SessionSwitcherPresentation.State(
            kind: waitsOnChildren ? .subSessionsWorking : kind, live: live, openAsks: row.openAsks,
            error: failed ? row.agentError : "",
            oldestAskID: row.openAsks > 0 ? row.oldestOpenAskID : nil,
            backgroundAgents: background?.agents ?? 0, backgroundShells: background?.shells ?? 0,
            openQuestionAsks: row.openQuestionAsks, openReviewAsks: row.openReviewAsks,
            watchIssue: row.watchIssueCode, specReviewRound: row.specReviewRound,
            liveSubSessions: liveChildren, eventsLost: row.eventsLost,
            startPrompts: row.agent?.session.caps.startPrompts == true
        )
    }

    /// Each parent's live sub-sessions among `rows` (spec 2026-11-18 §6.6:
    /// live = the host runs it; Go `CountLiveChildren`), by parent id.
    package static func liveChildren(_ rows: [SessionAgentStateRow], liveIDs: Set<Int64>) -> [Int64: Int] {
        var counts: [Int64: Int] = [:]
        for row in rows where liveIDs.contains(row.id) {
            if let parent = row.parentSessionID { counts[parent, default: 0] += 1 }
        }
        return counts
    }

    /// The order's tail, once no hook state of the run claims the row:
    /// ready to check (open asks, none a question — #534) > finished > open
    /// ask > spec review (a hidden author-loop ask) > stopped > running > not started.
    private static func restingKind(
        _ row: SessionAgentStateRow, turnEnded: Bool, live: Bool
    ) -> SessionSwitcherPresentation.State.Kind {
        if row.openAsks > 0 && row.openQuestionAsks == 0 { return .readyToCheck }
        if row.finishedAt != nil { return .finished }
        if row.openAsks > 0 { return .waitingOnAsk }
        if row.specReviewRound > 0 { return .specReview }
        if turnEnded { return .stopped }
        return live ? .running : .notStarted
    }

    /// The row's background work while `policy` says it runs: the agent
    /// count (0 when only shells run) and the shells still inside
    /// `policy`'s shell cap (board #1712); nil without a count, with an
    /// unreadable report stamp, or once both are over.
    private static func backgroundWork(
        _ row: SessionAgentStateRow, now: Date, policy: SessionBackgroundPolicy
    ) -> (agents: Int, shells: Int)? {
        guard let count = row.agentBackground,
              let reported = row.agentBackgroundAt.flatMap(parseStamp) else { return nil }
        let agentsRun = policy.verdict(count: count, lastReport: reported, now: now) == .running
        let shells = policy.shellsRun(shells: row.agentBackgroundShells ?? 0, lastReport: reported, now: now)
            ? row.agentBackgroundShells ?? 0 : 0
        guard agentsRun || shells > 0 else { return nil }
        return (agentsRun ? count : 0, shells)
    }

    /// The row's hook state when it was written during the run started at
    /// `startedAt`; nil otherwise. Once the events are lost it reads working
    /// whatever a late hook stored (Go `trustedHook`).
    package static func trustedHook(_ row: SessionAgentStateRow, startedAt: Date?) -> SessionAgentState? {
        guard writtenThisRun(row, startedAt: startedAt) else { return nil }
        return row.eventsLost ? .working : row.stored
    }

    /// Whether the row's `agent_state_at` was written during the run
    /// started at `startedAt` (an unknown start or an unreadable stamp: no).
    private static func writtenThisRun(_ row: SessionAgentStateRow, startedAt: Date?) -> Bool {
        guard let startedAt, let at = row.agentStateAt.flatMap(parseStamp) else { return false }
        return at >= startedAt
    }

    /// Whether `stored`, an `agent_open_tools` value, holds a call opened
    /// during the run started at `startedAt` (Go `db.ToolCallOpen`): a call an
    /// earlier run left behind is not open. A value that cannot be read, or a
    /// run whose start is unknown, counts as open: it only holds a Return.
    package static func toolCallOpen(_ stored: String?, startedAt: Date?) -> Bool {
        guard let stored else { return false }
        guard let calls = try? JSONDecoder().decode([String: [String: String]].self, from: Data(stored.utf8)) else { return true }
        return calls.values.flatMap(\.values).contains { stamp in
            guard let opened = parseStamp(stamp), let startedAt else { return true }
            return opened >= startedAt
        }
    }

    /// `toolCallOpen` of `row`, or a tool change of this run that did not
    /// reach the database: its calls are not known then (Go
    /// `sessionstate.Read`).
    private static func toolCallOpen(_ row: SessionAgentStateRow, startedAt: Date?) -> Bool {
        if let unrecorded = row.toolsUnrecordedAt, startedAt.map({ unrecorded >= $0 }) ?? true { return true }
        return toolCallOpen(row.agentOpenTools, startedAt: startedAt)
    }

    /// The agent's turn is over and it sits at its prompt: a trusted
    /// `waiting` of the current run (stopped, failed, background agents
    /// running, or finished/waiting on an ask/ready to check over a turn
    /// end) — where a hand-off may press Return.
    package var isAtPrompt: Bool {
        guard state.live, at != nil, !eventsLost, !terminalDialog else { return false }
        switch state.kind {
        case .stopped, .failed, .finished, .waitingOnAsk, .readyToCheck, .background, .specReview,
             .subSessionsWorking: return true
        case .notStarted, .running, .working, .needsApproval: return false
        }
    }

    /// The session's hooks wrote during its current run — a hook state or
    /// the run's mark — so a permission prompt on screen would show as
    /// `needsApproval`: an ask's answer may get its Return (PROJ-12). Never
    /// once the events are lost: a prompt would show nothing then.
    package var hooksReported: Bool { !eventsLost && (at != nil || runMarked) }

    /// `SessionAgentStateRow.eventsLost` (Go `sessionstate.EventsLost`).
    package var eventsLost: Bool { state.eventsLost }

    /// A permission prompt is on screen, or may be with nobody to tell: no
    /// line is pasted, no Return and no Esc is sent (Go
    /// `sessionstate.MayShowDialog`).
    package var mayShowDialog: Bool { state.mayShowDialog }

    /// Whether this status still holds for a run started at `startedAt`:
    /// one without a trusted hook state always does, one with it only when
    /// that state was written during that run (decision 9 again, for a run that began after the read).
    /// A status holding only the run's mark carries no `at` (the row's mark
    /// has its `agent_state_at`, which only `resolve` checks), so it holds
    /// for no run here: only a fresh `resolve` vouches for it.
    package func isTrusted(startedAt: Date?) -> Bool {
        guard let at else { return !runMarked }
        guard let startedAt, let stamp = Self.parseStamp(at) else { return false }
        return stamp >= startedAt
    }

    /// The host reports the visible permission dialog even when no hook changed.
    /// Its report carries no timestamp for the new state.
    package func showingCodexPrompt(_ open: Bool) -> Self {
        guard state.live else { return self }
        var shown = self
        shown.permissionPromptOnScreen = open
        let kind: SessionSwitcherPresentation.State.Kind
        if open {
            guard state.kind != .needsApproval else { return shown }
            kind = .needsApproval
        } else {
            guard state.kind == .needsApproval else { return self }
            kind = .working
        }
        shown.at = nil
        shown.state = .init(
            kind: kind, live: true, openAsks: state.openAsks, oldestAskID: state.oldestAskID,
            openQuestionAsks: state.openQuestionAsks, openReviewAsks: state.openReviewAsks, liveSubSessions: state.liveSubSessions,
            eventsLost: state.eventsLost
        )
        return shown
    }

    /// The statuses of `rows`, keyed by session id; liveness comes from
    /// `liveIDs`, the background count is judged at `now`, and reads as over
    /// for the sessions in `displayOver`.
    package static func resolve(
        _ rows: [SessionAgentStateRow],
        liveIDs: Set<Int64>,
        startedAt: [Int64: Date],
        now: Date,
        policy: SessionBackgroundPolicy = .current,
        displayOver: Set<Int64> = []
    ) -> [Int64: Self] {
        var result: [Int64: Self] = [:]
        let children = liveChildren(rows, liveIDs: liveIDs)
        for row in rows {
            let live = liveIDs.contains(row.id)
            let trusted = live && trustedHook(row, startedAt: startedAt[row.id]) != nil
            // The run's mark: no state at all — a value this build does not
            // know may be a dialog of its own, so it vouches for nothing.
            let marked = live && row.agentState == nil && writtenThisRun(row, startedAt: startedAt[row.id])
            result[row.id] = Self(
                sessionID: row.id,
                workbenchID: row.projectID,
                workbenchName: row.workbenchName,
                title: row.title,
                state: effective(row: row, live: live, startedAt: startedAt[row.id], now: now, policy: policy,
                                 displayOver: displayOver.contains(row.id), liveChildren: children[row.id] ?? 0),
                at: trusted ? row.agentStateAt : nil,
                runMarked: marked,
                finishSummary: row.finishSummary,
                finishedAt: row.finishedAt,
                messageInPrompt: row.promptMessages > 0,
                terminalDialog: live && row.terminalDialog,
                toolCallOpen: live && toolCallOpen(row, startedAt: startedAt[row.id]),
                shownRequestID: live ? row.shownRequestID : nil,
                hooksMissing: HookNotice.saysHooksMissing(row.startNotice ?? "", agent: row.agent?.displayName ?? "")
            )
        }
        return result
    }

    // Go writes the column in UTC; the parser pins UTC too (dual-path
    // datetime rule), whatever the process time zone.
    private static let stampFormatter: ISO8601DateFormatter = {
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        formatter.timeZone = TimeZone(identifier: "UTC")
        return formatter
    }()

    /// Parses an `agent_state_at` stamp; nil for anything else. Only a
    /// stamp that formats back to itself counts: that refuses the near
    /// misses the formatter alone would take and Go's parser refuses — two
    /// fraction digits, an offset instead of `Z`, a day or hour past the end
    /// (`2026-02-30`, `24:00`) — and keeps a stamp read and written back
    /// byte-identical (the shared fixture `internal/db/testdata/stamps`).
    package static func parseStamp(_ stamp: String) -> Date? {
        guard let date = stampFormatter.date(from: stamp), formatStamp(date) == stamp else { return nil }
        return date
    }

    /// `at` in the `agent_state_at` layout Go writes (`db.AgentStateStamp`,
    /// pinned by `internal/db/testdata/stamps`): UTC, the milliseconds
    /// truncated as Go's formatter does, a literal `Z` — for the columns the
    /// Desktop writes in that layout (`owner_presence.seen_at`).
    package static func formatStamp(_ at: Date) -> String {
        // Rounded to the microsecond first: a `Date` holds a binary double,
        // so an exact millisecond may sit just under its own value.
        // Floor division, as Go's: a pre-epoch instant keeps a positive
        // fraction of the second before it.
        let micros = Int64((at.timeIntervalSince1970 * 1_000_000).rounded())
        let millis = micros >= 0 ? micros / 1000 : (micros - 999) / 1000
        let seconds = millis >= 0 ? millis / 1000 : (millis - 999) / 1000
        let whole = secondsFormatter.string(from: Date(timeIntervalSince1970: TimeInterval(seconds)))
        return whole + "." + String(format: "%03lld", millis - seconds * 1000) + "Z"
    }

    /// The stamp up to its whole seconds, UTC and the Gregorian calendar
    /// whatever the process locale.
    private static let secondsFormatter: DateFormatter = {
        let formatter = DateFormatter()
        formatter.locale = Locale(identifier: "en_US_POSIX")
        formatter.calendar = Calendar(identifier: .gregorian)
        formatter.timeZone = TimeZone(identifier: "UTC")
        formatter.dateFormat = "yyyy-MM-dd'T'HH:mm:ss"
        return formatter
    }()
}
