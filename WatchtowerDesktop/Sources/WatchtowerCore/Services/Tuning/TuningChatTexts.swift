import Foundation

/// Every visible string of the Analytics pane's tuning panel (spec
/// 2026-11-28 §2.3) and the coach's repository-edit lines, in one place and
/// tested in `TuningChatTextsTests`. Views read text from here.
package enum TuningChatTexts {
    // MARK: Panel

    package static let title = "Tuning"
    package static let tune = "Tune"
    package static let tuneIcon = "slider.horizontal.3"
    package static let tuneHelp = "Tune prompts, skills and agent instructions in a workbench session"
    package static let openInTerminal = "Open in Terminal"
    package static let newSession = "New Tuning Session"
    package static let starting = "Starting a tuning session in this workbench folder…"
    /// The header's status line while a start runs.
    package static let startingStatus = "Starting…"
    package static let tryAgain = "Try Again"
    package static let resume = "Resume"

    /// The header's status line: the agent and whether its process runs.
    package static func status(agent: String, running: Bool) -> String {
        "\(agent) · \(running ? "running" : "not running")"
    }

    /// The header's status line of a session that ended with `finish_session`.
    package static func finishedStatus(agent: String) -> String { "\(agent) · finished" }

    /// A start that failed with an error of no reported line of its own.
    package static func startFailed(_ message: String) -> String { "Couldn't start the session: \(message)" }

    // MARK: Figures

    package struct Figures: Equatable, Sendable {
        package var days: Int
        package var sessions: Int
        package var tasks: Int
        package var costUSD: Double
        package var perTaskUSD: Double?
        package var previousPerTaskUSD: Double?

        package init(
            days: Int,
            sessions: Int,
            tasks: Int,
            costUSD: Double,
            perTaskUSD: Double? = nil,
            previousPerTaskUSD: Double? = nil
        ) {
            self.days = days
            self.sessions = sessions
            self.tasks = tasks
            self.costUSD = costUSD
            self.perTaskUSD = perTaskUSD
            self.previousPerTaskUSD = previousPerTaskUSD
        }
    }

    package static func figures(_ f: Figures) -> String {
        var parts = [count(f.days, "day"), count(f.sessions, "session"), count(f.tasks, "task"), money(f.costUSD)]
        if let perTask = f.perTaskUSD {
            var part = "\(money(perTask)) per task"
            if let previous = f.previousPerTaskUSD { part += " (was \(money(previous)))" }
            parts.append(part)
        }
        return parts.joined(separator: " · ")
    }

    // MARK: Workbench repository files (spec §4.3a, D66–D68)

    /// The Accepted edits row of a repository edit not committed yet.
    package static let awaitingCommit = "Accepted · waiting for your commit"
    /// The Accepted edits row of a repository edit not committed 30 days after Accept.
    package static let notCommitted = "Not committed in 30 days — not measured"

    /// The Accepted edits row after Roll Back of a repository file.
    package static func rolledBackRepoFile(path: String) -> String {
        "Rolled back · restored \(path) — commit it yourself"
    }

    /// The card's error line for CLI code `dirty` (Go `coach.RepoDirtyLine`).
    package static func repoDirty(path: String) -> String {
        "\(path) has uncommitted changes — commit or discard them, then press Accept again."
    }

    /// The card's error line for CLI code `not_git` (Go `coach.RepoNotGitLine`).
    package static let repoNotGit = "This workbench folder is not a git repository: "
        + "Watchtower changes files here only where you can review and commit the change."

    // MARK: Helpers

    private static func count(_ n: Int, _ noun: String) -> String { "\(n) \(noun)\(n == 1 ? "" : "s")" }

    private static func money(_ usd: Double) -> String { String(format: "$%.2f", usd) }
}
