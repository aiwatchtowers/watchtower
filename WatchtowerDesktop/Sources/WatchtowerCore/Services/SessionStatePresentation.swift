import Foundation

/// How a session's state is drawn (spec 2026-10-03-workbench-session-report
/// §4b): the dot's colour, the glyph beside it, fill or ring, and the
/// caption every site also sets as the accessibility label. Pure, so the
/// table is testable; the views map `Tone` to system colours.
package enum SessionStatePresentation {
    package typealias State = SessionSwitcherPresentation.State

    /// The dot's colour: system green, orange, blue, red, purple (Ready
    /// to check, #534), or `.secondary`.
    package enum Tone: Equatable, Sendable {
        case green, orange, blue, red, purple, secondary
    }

    package static func color(for state: State) -> Tone {
        switch state.kind {
        case .working, .running, .background, .specReview, .subSessionsWorking: .green
        case .waitingOnAsk, .needsApproval: .orange
        case .readyToCheck: .purple
        case .finished: state.openAsks > 0 ? .orange : .blue
        case .failed: .red
        case .stopped, .notStarted: .secondary
        }
    }

    /// The SF Symbol beside the dot; nil for none. A working or background
    /// session's ask glyph comes with the open-ask count: `checklist` while
    /// every open ask is a check or a review (#534), else `questionmark`.
    package static func glyph(for state: State) -> String? {
        switch state.kind {
        case .working: state.openAsks > 0 ? askGlyph(state) : nil
        case .background: state.openAsks > 0 ? askGlyph(state) : state.shellsOnly ? "hourglass" : "person.2.fill"
        case .waitingOnAsk: "questionmark"
        case .readyToCheck: "checklist"
        case .specReview: "doc.text.magnifyingglass"
        // As Agents working with shells only: the turn ended, others work.
        case .subSessionsWorking: "hourglass"
        case .needsApproval: "hand.raised.fill"
        case .finished: "checkmark"
        case .stopped: "pause.fill"
        case .failed: "exclamationmark"
        case .running, .notStarted: nil
        }
    }

    private static func askGlyph(_ state: State) -> String {
        state.asksAreOnlyChecks ? "checklist" : "questionmark"
    }

    /// A session that is not live draws a ring in its kind's colour.
    package static func isRing(_ state: State) -> Bool { !state.live }

    /// A live session whose background agents run pulses its dot.
    package static func pulses(_ state: State) -> Bool { state.live && state.kind == .background }

    /// The caption naming the state's own oldest open ask.
    package static func caption(for state: State) -> String {
        caption(for: state, oldestAskID: state.oldestAskID)
    }

    /// `oldestAskID` names the ask a waiting or ready session points at
    /// ("ask #12"); without it the caption reads "Waiting for you" /
    /// "Ready to check".
    package static func caption(for state: State, oldestAskID: Int64?) -> String {
        switch state.kind {
        case .working:
            workingCaption(state)
        case .waitingOnAsk:
            "Waiting for you" + askSuffix(state, oldestAskID: oldestAskID)
        case .readyToCheck:
            (state.asksAreOnlyReviews ? "Ready for review" : "Ready to check")
                + askSuffix(state, oldestAskID: oldestAskID)
        case .needsApproval:
            "Needs approval"
        case .specReview:
            specReviewCaption(round: state.specReviewRound)
        case .finished:
            state.openAsks > 0 ? "Finished · \(asksOpen(state.openAsks))" : "Finished"
        case .stopped:
            // Turn over, the agent at its prompt (board #1712: "Stopped"
            // read as a dead session). The kind keeps its `stopped` id.
            "Idle"
        case .background:
            backgroundCaption(state)
        case .subSessionsWorking:
            subSessionsWorkingCaption
        case .failed:
            errorCaption(state.error)
        case .running:
            state.startPrompts ? "May be waiting in the terminal" : "Running"
        case .notStarted:
            "Not running"
        }
    }

    /// The session strip's status chip (spec 2026-12-09
    /// workbench-header-compact §3): a word or two beside the glyph — the
    /// full caption is the chip's tooltip and accessibility label.
    package static func shortCaption(for state: State) -> String {
        switch state.kind {
        case .working: "Working"
        case .background: backgroundShort(state)
        case .waitingOnAsk: state.oldestAskID.map { "Ask #\($0)" } ?? "Waiting for you"
        case .readyToCheck:
            (state.asksAreOnlyReviews ? "Review" : "Check") + (state.oldestAskID.map { " #\($0)" } ?? "")
        case .needsApproval: "Approval"
        case .specReview: state.specReviewRound > 0 ? "Spec · round \(state.specReviewRound)" : "Spec review"
        case .finished: "Finished"
        case .stopped: "Idle"
        case .subSessionsWorking: "Sub-sessions"
        case .failed: "Error"
        case .running: state.startPrompts ? "Check terminal" : "Running"
        case .notStarted: "Not running"
        }
    }

    private static func backgroundShort(_ state: State) -> String {
        switch (state.backgroundAgents, state.backgroundShells) {
        case (1, _): "1 agent"
        case (2..., _): "\(state.backgroundAgents) agents"
        case (_, 1): "1 task"
        case (_, 2...): "\(state.backgroundShells) tasks"
        default: "Agents"
        }
    }

    /// The chip's tooltip: the full caption, then why a session is not
    /// watched.
    package static func chipHelp(for state: State) -> String {
        [caption(for: state), watchIssueHelp(for: state)].compactMap(\.self).joined(separator: "\n")
    }

    /// A parent whose turn ended while its sub-sessions work (PROJ-11,
    /// spec 2026-11-18 §6.5); Go's hub caption is the same.
    package static let subSessionsWorkingCaption = "Sub-sessions working"

    /// "Spec review · round 2": the session's spec waits on the reviewer
    /// or on its author (board #1945); the round alone when it is unknown.
    package static func specReviewCaption(round: Int) -> String {
        round > 0 ? "Spec review · round \(round)" : "Spec review"
    }

    /// "Working", or "Working · not watched" for a session the Mac cannot
    /// watch (U6), with the open asks.
    private static func workingCaption(_ state: State) -> String {
        let working = state.watchIssue == nil ? "Working" : "Working · not watched"
        return state.openAsks > 0 ? "\(working) · \(asksOpen(state.openAsks))" : working
    }

    /// The tooltip of a not-watched session (U6): why, in words, and when
    /// watching starts again; nil for every other state. The hub publishes
    /// it as `watch_help` and the phone shows it as given. Go's `watchHelp`;
    /// the Kit fixture `workbench/watch_help.json` pins both. A code this
    /// does not know reads as `unreadable`.
    package static func watchIssueHelp(for state: State) -> String? {
        guard let issue = state.watchIssue else { return nil }
        // No next prompt brings a lost stream back, only a new run does.
        if issue == "lost" {
            return "Watchtower lost this agent's events, so it can't tell what the agent is doing. Start the session again."
        }
        if issue == "silent" {
            return "Watchtower's plugin did not answer, so Watchtower stopped the session. Restart the session."
        }
        let reason = switch issue {
        case "missing": "Watchtower can't find this session's log."
        case "permission": "Watchtower isn't allowed to read this session's log."
        case "compressed": "This session's log is compressed, so Watchtower can't read it."
        default: "Watchtower can't read this session's log."
        }
        return "\(reason) Watching starts again with the next prompt."
    }

    /// `StopFailure`'s error type (`rate_limit`) read as words: "Error: rate
    /// limit"; none → "Stopped on an error".
    private static func errorCaption(_ error: String) -> String {
        let words = error.replacingOccurrences(of: "_", with: " ").trimmingCharacters(in: .whitespaces)
        return words.isEmpty ? "Stopped on an error" : "Error: \(words)"
    }

    /// "Agents working" (no count shown), "1 agent working", "N agents
    /// working"; with no agents but shells "Background task running", "N
    /// background tasks running" (board #1712); with the open asks.
    private static func backgroundCaption(_ state: State) -> String {
        let agents = switch (state.backgroundAgents, state.backgroundShells) {
        case (1, _): "1 agent working"
        case (2..., _): "\(state.backgroundAgents) agents working"
        case (_, 1): "Background task running"
        case (_, 2...): "\(state.backgroundShells) background tasks running"
        default: "Agents working"
        }
        return state.openAsks > 0 ? "\(agents) · \(asksOpen(state.openAsks))" : agents
    }

    /// " · ask #12 · 3 asks": the ask named, the count when more than one.
    private static func askSuffix(_ state: State, oldestAskID: Int64?) -> String {
        (oldestAskID.map { " · ask #\($0)" } ?? "") + (state.openAsks > 1 ? " · \(state.openAsks) asks" : "")
    }

    private static func asksOpen(_ count: Int) -> String {
        count == 1 ? "1 ask open" : "\(count) asks open"
    }
}
