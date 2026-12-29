import Foundation

/// The strings of the Watchman section in Project setup
/// (`docs/design/mockups/watchman-settings`); the first-run card that shared
/// them left with the project console (#3058).
package enum WatchmanSetupCopy {
    // MARK: Questions and errors

    package static let reviewsQuestion = "Who approves before work goes on?"
    package static let goalQuestionCaption = "Optional. What it steers toward on every decision here."

    package static func choice(_ choice: WatchmanMergeChoice) -> String {
        switch choice {
        case .off: "I merge everything"
        case .umbrella: "Watchman merges tasks, I merge into main"
        case .all: "Watchman merges everything"
        }
    }

    package static func readFailed(_ message: String) -> String { "Couldn't read the project's setup: \(message)" }
    package static func settingsFailed(_ message: String) -> String {
        "Couldn't read the Watchman settings: \(message)"
    }

    // MARK: The section

    package static let sectionTitle = "Watchman"
    package static let whoMerges = "Who merges"
    package static let whoMergesCaption = WatchmanMergeChoice.allCases.map(choice).joined(separator: " · ")
    package static let whoMergesOffNote = "Off: Watchman does not merge and asks the agent not to."
    package static let progressReport = "Progress report"
    package static let progressReportCaption = "While a goal is handed over, Watchman checks the plan and writes a "
        + "short report in the goal chat."
    package static let sessionsAtOnce = "Sessions at once"
    package static let sessionsAtOnceCaption = "How many sessions of one goal may run when Watchman starts another."
    package static let whoApproves = "Who approves"
    package static let whoApprovesCaption = "Yours wait in your asks. A change counts from the next review; "
        + "one already waiting for you stays yours."
    package static let limitsTitle = "Limits, all projects"
    package static let builtinLimits = "Built-in: main, releases, messages to people."
    package static let learningTitle = "Learning"
    package static let notLearning = "Not learning on this project yet"
    package static let noBacktest = "No backtest yet"
    package static let startLearning = "Start learning"
    package static let runBacktest = "Run backtest"
    package static let rulesTitle = "Learned rules"
    package static let workbenchGone = "This workbench was merged or deleted."

    // MARK: Who approves

    package static func reviewDoc(_ doc: WatchmanReviewDoc) -> String {
        switch doc {
        case .design: "Design"
        case .spec: "Spec"
        case .plan: "Plan"
        }
    }

    package static func reviewDocCaption(_ doc: WatchmanReviewDoc) -> String {
        switch doc {
        case .design: "mockups and layouts"
        case .spec: "what gets built"
        case .plan: "how it is split into tasks"
        }
    }

    package static func reviewer(_ reviewer: WatchmanReviewer) -> String {
        reviewer == .me ? "Me" : "Watchman"
    }

    /// The hand-over sheet's line once the project chose all three:
    /// "Approvals on this project: design and spec are yours; Watchman approves plans."
    package static func approvalsLine(_ choice: [WatchmanReviewDoc: WatchmanReviewer]) -> String {
        let mine = WatchmanReviewDoc.allCases.filter { choice[$0] != .watchman }
        let his = WatchmanReviewDoc.allCases.filter { choice[$0] == .watchman }
        let head = "Approvals on this project: "
        if his.isEmpty { return head + "design, spec and plan are yours." }
        if mine.isEmpty { return head + "Watchman approves designs, specs and plans." }
        let yours = list(mine.map(\.rawValue)) + (mine.count == 1 ? " is yours" : " are yours")
        return head + yours + "; Watchman approves " + list(his.map { $0.rawValue + "s" }) + "."
    }

    private static func list(_ items: [String]) -> String {
        switch items.count {
        case 0: ""
        case 1: items[0]
        default: items.dropLast().joined(separator: ", ") + " and " + (items.last ?? "")
        }
    }

    /// The Progress report menu's items (watchman-checkin mockup).
    package static func checkin(_ value: WatchmanCheckinEvery) -> String {
        switch value {
        case .off: "Off"
        case .every1h: "Every hour"
        default: "Every \(checkinPill(value))"
        }
    }

    /// The Progress report pill: "30 min", "2 h", or "Off".
    package static func checkinPill(_ value: WatchmanCheckinEvery) -> String {
        switch value {
        case .off: "Off"
        case .m15, .m30: "\(value.rawValue.dropLast()) min"
        default: "\(value.rawValue.dropLast()) h"
        }
    }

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
