import Foundation

/// What the session strip's status chip opens (spec 2026-12-09
/// workbench-header-compact §3): the state's full caption, then what is
/// inside it — the background work (agents by name from the live feed;
/// shells counted only: Go keeps no list of a session's running shells), the
/// session's open asks, its sub-sessions, the error that stopped it and why it
/// is not watched.
/// Read only: every row leads somewhere, none starts anything.
package enum SessionStatusPopoverPresentation {
    package struct Ask: Equatable, Sendable {
        package let id: Int64
        package let title: String

        package init(id: Int64, title: String) {
            self.id = id
            self.title = title
        }
    }

    package struct Child: Equatable, Sendable {
        package let id: Int64
        package let title: String
        package let state: SessionSwitcherPresentation.State

        package init(id: Int64, title: String, state: SessionSwitcherPresentation.State) {
            self.id = id
            self.title = title
            self.state = state
        }
    }

    package struct Content: Equatable, Sendable {
        package let caption: String
        /// "2 agents · 1 background task" while background work runs, nil
        /// otherwise.
        package let background: String?
        package let asks: [Ask]
        package let children: [Child]
        /// The agent's error while the session is stopped on it.
        package let error: String?
        /// When the agent stopped on that error, when known.
        package let failedAt: Date?
        /// Why the session's state is not watched (the strip's ⚠).
        package let watchIssue: String?

        /// Nothing beyond the caption, which the tooltip already shows:
        /// the chip does not open.
        package var isEmpty: Bool {
            background == nil && asks.isEmpty && children.isEmpty && error == nil && watchIssue == nil
        }
    }

    package static func content(
        state: SessionSwitcherPresentation.State, asks: [Ask], children: [Child], failedAt: Date? = nil
    ) -> Content {
        let failed = state.kind == .failed
        // `StopFailure`'s error type (`rate_limit`) in words.
        let error = state.error.replacingOccurrences(of: "_", with: " ").trimmingCharacters(in: .whitespacesAndNewlines)
        return Content(
            caption: SessionStatePresentation.caption(for: state),
            background: background(state),
            asks: asks,
            children: children,
            error: failed ? (error.isEmpty ? "The agent stopped on an error." : "The agent stopped on: \(error).") : nil,
            failedAt: failed ? failedAt : nil,
            watchIssue: SessionStatePresentation.watchIssueHelp(for: state)
        )
    }

    /// A running background agent as the popover lists it.
    package struct Agent: Equatable, Sendable, Identifiable {
        package let id: String
        /// The agent's task ("review the diff"), else its type.
        package let name: String
        /// What it is doing now, when the feed knows.
        package let doing: String?
        package let startedAt: Date?
    }

    /// The live feed's running agents, the longest-running first; finished
    /// and unknown ones are left out. No feed → none (the count line stays).
    package static func agents(_ live: SessionFeedLive?) -> [Agent] {
        guard let live else { return [] }
        return live.agents
            .filter { $0.ref.status == "running" }
            .sorted { ($0.startedAt ?? .distantFuture) < ($1.startedAt ?? .distantFuture) }
            .map { agent in
                let task = agent.ref.description.trimmingCharacters(in: .whitespacesAndNewlines)
                let doing = agent.action?.summary.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
                return Agent(id: agent.id, name: task.isEmpty ? agent.ref.type : task,
                             doing: doing.isEmpty ? nil : doing, startedAt: agent.startedAt)
            }
    }

    /// The background line: agents, then shells, each only when running.
    package static func background(_ state: SessionSwitcherPresentation.State) -> String? {
        var parts: [String] = []
        switch state.backgroundAgents {
        case 0: break
        case 1: parts.append("1 agent")
        default: parts.append("\(state.backgroundAgents) agents")
        }
        switch state.backgroundShells {
        case 0: break
        case 1: parts.append("1 background task")
        default: parts.append("\(state.backgroundShells) background tasks")
        }
        return parts.isEmpty ? nil : parts.joined(separator: " · ")
    }
}
