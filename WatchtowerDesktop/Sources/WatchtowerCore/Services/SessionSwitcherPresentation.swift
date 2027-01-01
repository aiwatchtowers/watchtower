import Foundation

/// The collapsed header's session popover (board #251, variant H), kept out
/// of the views so it is testable. A running session also shows what its
/// workbench hooks reported (`SessionAgentStatus`, board #312).
package enum SessionSwitcherPresentation {
    /// A session's state (spec 2026-10-03-workbench-session-report §4b),
    /// decided by `SessionAgentStatus.effective`; `SessionStatePresentation`
    /// maps it to the dot's colour, glyph, fill and caption.
    package struct State: Equatable, Sendable {
        package enum Kind: Equatable, Sendable, CaseIterable {
            case notStarted
            /// Live, with no state reported during this run.
            case running
            case working
            case needsApproval
            /// The turn ended on a StopFailure.
            case failed
            /// An open ask of the session waits for the owner, live or not.
            case waitingOnAsk
            /// The turn is over and nothing waits for the owner.
            case stopped
            /// The agent called `finish_session`, live or not.
            case finished
            /// The main turn is over, background subagents run.
            case background
            /// Every open ask of the session is a check or a review: the
            /// agent waits for the owner's verdict, not a decision (#534).
            /// Live or not.
            case readyToCheck
            /// The turn is over and an open ask of the session is in the
            /// spec review author loop, hidden from the owner (board #1945).
            /// Live or not.
            case specReview
            /// Live, its own turn over with nothing for the owner (idle, or
            /// finished with no open ask), while a sub-session of it is live
            /// (PROJ-11, spec 2026-11-18 §6.5): its children work, not the
            /// owner. Go `StateSubSessionsWorking`.
            case subSessionsWorking
        }

        package let kind: Kind
        /// The process runs: the dot is filled, else a ring.
        package let live: Bool
        /// The session's open asks.
        package let openAsks: Int
        /// `agent_error` of a failed turn ('' when unknown); '' for any
        /// other kind.
        package let error: String
        /// The oldest open ask, the one a waiting caption names ("ask #12");
        /// nil without open asks.
        package let oldestAskID: Int64?
        /// The background agents a background session counts; 0 for any
        /// other kind.
        package let backgroundAgents: Int
        /// The background shells (`run_in_background` Bash) a background
        /// session counts, inside the shell cap (board #1712); 0 for any
        /// other kind.
        package let backgroundShells: Int
        /// Those of `openAsks` whose kind is `question` (#534), for every
        /// kind.
        package let openQuestionAsks: Int
        /// Those of `openAsks` whose kind is `review` (#534), for every kind.
        package let openReviewAsks: Int
        /// Why the Mac cannot watch a working session (`agent_watch_issue`:
        /// `missing`, `permission`, `compressed`, `unreadable`; spec
        /// 2026-11-05 §3.5; `lost`: `eventsLost`); nil when watched and for every other kind.
        package let watchIssue: String?
        /// The highest author-loop round of the session's open asks
        /// (board #1945); 0 for every other kind.
        package let specReviewRound: Int
        /// The session's live sub-sessions (the host runs them, spec
        /// 2026-11-18 §6.6), for every kind: the panel row's `· N
        /// sub-sessions`.
        package let liveSubSessions: Int
        /// Watchtower lost the agent's events (`SessionAgentStateRow.eventsLost`),
        /// for every kind: the kind is then the last known, not what is so.
        package let eventsLost: Bool
        /// The agent may be asking something in its terminal that no hook
        /// reports (`AgentSessionCaps.startPrompts`); false for every kind but
        /// `running`: a reported state or the process's end settles it.
        package let startPrompts: Bool

        /// `openQuestionAsks` nil = every open ask is a question: the
        /// reading before asks had kinds here, so a state built without them
        /// draws as it did.
        package init(
            kind: Kind,
            live: Bool,
            openAsks: Int = 0,
            error: String = "",
            oldestAskID: Int64? = nil,
            backgroundAgents: Int = 0,
            backgroundShells: Int = 0,
            openQuestionAsks: Int? = nil,
            openReviewAsks: Int = 0,
            watchIssue: String? = nil,
            specReviewRound: Int = 0,
            liveSubSessions: Int = 0,
            eventsLost: Bool = false,
            startPrompts: Bool = false
        ) {
            self.kind = kind
            self.eventsLost = eventsLost
            self.startPrompts = kind == .running && startPrompts
            self.liveSubSessions = liveSubSessions
            self.live = live
            self.openAsks = openAsks
            self.error = error
            self.oldestAskID = oldestAskID
            self.backgroundAgents = backgroundAgents
            self.backgroundShells = backgroundShells
            self.openQuestionAsks = openQuestionAsks ?? openAsks
            self.openReviewAsks = openReviewAsks
            self.watchIssue = kind == .working ? watchIssue : nil
            self.specReviewRound = kind == .specReview ? specReviewRound : 0
        }

        /// A permission prompt is on screen, or may be with nobody to tell
        /// (`eventsLost`).
        package var mayShowDialog: Bool { kind == .needsApproval || eventsLost }

        /// Asks are open and none is a question: each is a check or a
        /// review.
        package var asksAreOnlyChecks: Bool { openAsks > 0 && openQuestionAsks == 0 }

        /// Asks are open and every one is a review.
        package var asksAreOnlyReviews: Bool { asksAreOnlyChecks && openReviewAsks == openAsks }

        /// A background session whose only background work is shells
        /// (board #1712): a CI watch, a dev server, no agents.
        package var shellsOnly: Bool { kind == .background && backgroundAgents <= 0 && backgroundShells > 0 }

        /// Not running, no asks, not finished.
        package static let notStarted = Self(kind: .notStarted, live: false)

        /// A live session's state.
        package static func live(
            _ kind: Kind,
            openAsks: Int = 0,
            error: String = "",
            oldestAskID: Int64? = nil,
            backgroundAgents: Int = 0,
            backgroundShells: Int = 0,
            openQuestionAsks: Int? = nil,
            openReviewAsks: Int = 0,
            specReviewRound: Int = 0,
            liveSubSessions: Int = 0
        ) -> Self {
            Self(kind: kind, live: true, openAsks: openAsks, error: error, oldestAskID: oldestAskID,
                 backgroundAgents: backgroundAgents, backgroundShells: backgroundShells,
                 openQuestionAsks: openQuestionAsks, openReviewAsks: openReviewAsks,
                 specReviewRound: specReviewRound, liveSubSessions: liveSubSessions)
        }
    }

    package struct Row: Identifiable, Equatable, Sendable {
        package let session: TerminalSession
        package let state: State
        /// A workbench session's state caption (§4b) — what its state label
        /// shows and every site reads out: "Stopped", "Waiting for you · ask
        /// #12"; not started adds the age ("Not running · 5m"). A standalone
        /// terminal keeps its plain caption: nil while running, "not started
        /// · 5m" otherwise.
        package let caption: String?
        /// `#233` for a session working on a target.
        package let badge: String?
        /// ⌘1…⌘9 for the first nine rows of the panel order.
        package let shortcut: Int?
        /// Where the session's agent works (board #565): `⑂ mobile-a ·
        /// feature/x`, `main folder · main`, `worktree removed`. nil for a
        /// row the caller placed nowhere (a standalone terminal, a shell).
        package var place: SessionPlacePresentation.PlaceLabel?
        /// The sessions panel's nesting depth (spec 2026-11-18 §6.5): 0 at
        /// the top, one more per parent listed above it in the same list.
        package var depth = 0
        /// Whether the row's state line counts its sub-sessions. Not on a
        /// goal's umbrella in the panel: the fold under it counts them.
        package var countsSubSessions = true

        package var id: Int64 { session.id }

        /// Whether the row draws the state label (glyph and caption): a
        /// workbench session; a standalone terminal shows its plain caption.
        package var showsStateLabel: Bool { session.projectID != nil }

        /// The agent's name on a session of any agent but the registry's
        /// default (board #399), "unknown agent <id>" on a kind this build
        /// does not know (A7b, spec P1); the default agent's rows and shells
        /// carry no tag, so a default-only list looks as before.
        package var agentTag: String? {
            if session.kind.isUnsupported { return AgentKind.unknownLabel(session.kind.rawValue) }
            guard let agent = session.kind.agent, agent != .primary else { return nil }
            return agent.displayName
        }
    }

    /// The caption of a row whose kind this build does not know (A7b): it
    /// never starts, whatever its stored state says.
    package static let unsupportedCaption = "Not supported by this version"

    /// The highest ⌘N the switchers bind.
    package static let maxShortcut = 9

    /// `sessions` already in the panel's order (`orderedSessions`).
    /// Liveness decides first: a status of a session that is no longer live
    /// is ignored.
    package static func rows(
        _ sessions: [TerminalSession],
        liveIDs: Set<Int64>,
        statuses: [Int64: SessionAgentStatus],
        now: Date,
        places: [Int64: SessionPlacePresentation.PlaceLabel] = [:]
    ) -> [Row] {
        rows(sessions, liveIDs: liveIDs, statuses: statuses, now: now, shortcutOrder: sessions.map(\.id), places: places)
    }

    /// `rows` with ⌘1…⌘9 numbered over `shortcutOrder` instead of the listed
    /// order (the sessions panel's main list, then its open finished group,
    /// #480): a row whose id is not among the first nine of `shortcutOrder`
    /// gets no shortcut. `places` labels the rows it names (`Row.place`).
    package static func rows(
        _ sessions: [TerminalSession],
        liveIDs: Set<Int64>,
        statuses: [Int64: SessionAgentStatus],
        now: Date,
        shortcutOrder: [Int64],
        places: [Int64: SessionPlacePresentation.PlaceLabel] = [:]
    ) -> [Row] {
        var shortcuts: [Int64: Int] = [:]
        for (index, id) in shortcutOrder.prefix(maxShortcut).enumerated() where shortcuts[id] == nil {
            shortcuts[id] = index + 1
        }
        return sessions.map { session in
            let state = state(of: session.id, liveIDs: liveIDs, statuses: statuses)
            return Row(
                session: session,
                state: state,
                caption: caption(state, session: session, now: now),
                badge: session.targetID.map { "#\($0)" },
                shortcut: shortcuts[session.id],
                place: places[session.id]
            )
        }
    }

    /// A session's state. Liveness decides first: a status read while the
    /// session was live is ignored once it no longer is, and a live session
    /// without a status is plain running.
    package static func state(
        of sessionID: Int64,
        liveIDs: Set<Int64>,
        statuses: [Int64: SessionAgentStatus]
    ) -> State {
        let live = liveIDs.contains(sessionID)
        if let state = statuses[sessionID]?.state, state.live == live { return state }
        return live ? .live(.running) : .notStarted
    }

    /// A workbench session's §4b caption, with the age when not started; a
    /// standalone terminal's plain caption (nil while running).
    private static func caption(_ state: State, session: TerminalSession, now: Date) -> String? {
        if session.kind.isUnsupported { return unsupportedCaption }
        guard session.projectID != nil else {
            return state.live ? nil : notStartedCaption(session, now: now)
        }
        let caption = SessionStatePresentation.caption(for: state)
        guard state.kind == .notStarted,
              let age = TimeFormatting.shortAge(from: session.lastActiveAt, now: now) else { return caption }
        return "\(caption) · \(age)"
    }

    private static func notStartedCaption(_ session: TerminalSession, now: Date) -> String {
        TimeFormatting.shortAge(from: session.lastActiveAt, now: now).map { "not started · \($0)" } ?? "not started"
    }
}
