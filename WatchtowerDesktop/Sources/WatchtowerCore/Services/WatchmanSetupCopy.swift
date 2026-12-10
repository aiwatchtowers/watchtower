import Foundation

/// The strings of the project setup card and of the Watchman section in
/// Project setup (`docs/design/mockups/watchman-settings`). The card's hint
/// is the CLI's (`pre_fill.hint`).
package enum WatchmanSetupCopy {
    // MARK: The card

    package static func cardTitle(_ name: String) -> String { "Two things for \(name)" }
    package static let cardCaption = "Asked once per project. This only shapes how it drives the sessions you hand "
        + "it. It never releases and never writes to people."
    package static let mergeQuestion = "Who merges finished work?"
    package static let mergeQuestionCaption = "A big piece of work is split into tasks; each task is merged into "
        + "the feature's own branch, and that branch is merged into main once at the end."
    package static let goalQuestion = "Goal for this project"
    package static let goalQuestionCaption = "Optional. What it steers toward on every decision here."
    package static let goalPlaceholder = "e.g. Never touch billing without asking me. Prefer small PRs."

    package static func choice(_ choice: WatchmanMergeChoice) -> String {
        switch choice {
        case .off: "I merge everything"
        case .umbrella: "Watchman merges tasks, I merge into main"
        case .all: "Watchman merges everything"
        }
    }

    /// A Save that wrote nothing; the typed text stays.
    package static let goalChanged = "The goal changed meanwhile, so nothing was saved. Save again to replace it with yours."

    package static func readFailed(_ message: String) -> String { "Couldn't read the project's setup: \(message)" }
    package static func settingsFailed(_ message: String) -> String {
        "Couldn't read the Watchman settings: \(message)"
    }

    // MARK: The section

    package static let sectionTitle = "Watchman"
    package static let whoMerges = "Who merges"
    package static let whoMergesCaption = WatchmanMergeChoice.allCases.map(choice).joined(separator: " · ")
    package static let whoMergesOffNote = "Off: Watchman does not merge and asks the agent not to."
    package static let limitsTitle = "Limits, all projects"
    package static let builtinLimits = "Built-in: main, releases, messages to people, inventory."
    package static let learningTitle = "Learning"
    package static let notLearning = "Not learning on this project yet"
    package static let noBacktest = "No backtest yet"
    package static let startLearning = "Start learning"
    package static let runBacktest = "Run backtest"
    package static let rulesTitle = "Learned rules"
    package static let workbenchGone = "This workbench was merged or deleted."

    /// The menu pill's short title.
    package static func pill(_ choice: WatchmanMergeChoice) -> String {
        choice == .umbrella ? "Watchman merges tasks" : self.choice(choice)
    }

    /// "command · added from the chat 9 Dec": a command and a tool limit may
    /// share a pattern. "added 9 Dec" when it came another way or from before
    /// that was recorded.
    package static func limitDetail(_ limit: WatchmanProjectLimit, timeZone: TimeZone = .current) -> String {
        let how = limit.addedVia == "chat" ? "added from the chat" : "added"
        return WatchmanSettingsCopy.day(limit.createdAt, timeZone: timeZone).map { "\(limit.kind) · \(how) \($0)" }
            ?? "\(limit.kind) · \(how)"
    }

    /// A category's rules: `"Prefers small PRs" · pinned`.
    package static func rule(_ entry: WatchmanProfileEntry) -> String {
        (entry.lines.map { "\"\($0)\"" } + (entry.pinned ? ["pinned"] : [])).joined(separator: " · ")
    }

    /// The Learning row: the live line while something runs, else the CLI's
    /// `line`, else (an older CLI) what the status says.
    package static func learningText(
        row: WatchmanWorkbenchStatus, phase: WatchmanWorkbenchPhase, line: String?, timeZone: TimeZone = .current
    ) -> String {
        switch phase {
        case .notLearned: return notLearning
        case .learning: return WatchmanSettingsCopy.learningLine(row)
        case let .running(progress): return WatchmanSettingsCopy.runningLine(progress)
        case .neverRun, .failed, .results:
            if let line { return line }
            guard let done = row.lastDone else { return noBacktest }
            let day = WatchmanSettingsCopy.day(done.finishedAt ?? done.startedAt, timeZone: timeZone)
            return day.map { "Backtest \($0)" } ?? "Backtest done"
        }
    }
}
