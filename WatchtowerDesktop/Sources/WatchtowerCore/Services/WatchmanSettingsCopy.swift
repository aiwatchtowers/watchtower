import Foundation

/// The strings of Watchman's learning, rules and goal editing, pinned by
/// `WatchmanSettingsCopyTests`; the rest of Project setup's are in
/// `WatchmanSetupCopy`.
package enum WatchmanSettingsCopy {
    // MARK: Learning

    package static let loading = "Reading Watchman's status…"
    package static let retry = "Retry"

    /// A workbench whose commits could not be counted in time has no estimate.
    package static let estimateUnavailable = "Couldn't count its decisions in time (a large repository)."

    /// "~1 850 decisions · est. 1.6 M tokens".
    package static func estimateLine(_ estimate: WatchmanEstimate) -> String {
        "~\(count(estimate.decisions)) decisions · est. \(tokens(estimate.tokens)) tokens"
    }

    /// The busy line of a workbench that learns: "Learning… 340 of 1 850"
    /// (written capped at the estimate until learning is done).
    package static func learningLine(_ row: WatchmanWorkbenchStatus) -> String {
        if let learning = row.learning, learning.estimated > 0 {
            let written = learning.done ? learning.written : min(learning.written, learning.estimated)
            return "Learning… \(count(written)) of \(count(learning.estimated))"
        }
        if let estimate = row.estimate, estimate.decisions > 0 {
            return "Learning… 0 of \(count(estimate.decisions))"
        }
        return "Learning…"
    }

    package static func readFailed(_ message: String) -> String {
        "Couldn't read Watchman's status: \(message)"
    }

    package static func refreshFailed(_ message: String) -> String {
        "Couldn't refresh Watchman's status: \(message). Showing the last one read."
    }

    package static func learnFailed(_ message: String) -> String {
        "Learning stopped: \(message). Watchman stays on; the daemon continues in its next cycles."
    }

    // MARK: Editing (phase 2)

    package static let edit = "Edit"
    package static let unpin = "Unpin"
    package static let save = "Save"
    package static let cancel = "Cancel"
    package static let remove = "Remove"

    /// "Couldn't save: <the CLI's error>".
    package static func saveFailed(_ message: String) -> String { "Couldn't save: \(message)" }
    package static func unpinFailed(_ message: String) -> String { "Couldn't unpin: \(message)" }
    package static func removeFailed(_ message: String) -> String { "Couldn't remove the limit: \(message)" }

    // MARK: Profile

    package static let profileEmpty = "No rules yet: a category needs at least 5 learned decisions. "
        + "They are rebuilt weekly."
    package static let profilePinnedNote = "Saving pins this text: the weekly rebuild leaves it until you unpin it."
    package static let profileEmptyText = "Write at least one rule line."
    package static let profileLoading = "Reading what Watchman learned…"

    package static func profileTooLong(lines: Int) -> String {
        "At most \(WatchmanProfileEntry.maxLines) lines; this text has \(lines)."
    }

    package static func profileReadFailed(_ message: String) -> String {
        "Couldn't read what Watchman learned: \(message)"
    }

    // MARK: Project goal (#2707)

    package static let goalTitle = "Goal"
    package static let goalCaption = "What Watchman works toward in every session you hand it in this workbench. "
        + "A target's or a session's instruction refines it. An empty goal clears it."

    package static func goalReadFailed(_ message: String) -> String { "Couldn't read the goal: \(message)" }

    /// "Saved 08:52" after a save in this app run.
    package static func goalSaved(_ at: Date, timeZone: TimeZone = .current) -> String {
        "Saved \(stamp(at, "HH:mm", timeZone))"
    }

    /// A Goal Save that wrote nothing (#2727 §6), in the banner above the
    /// field; the typed text stays in the field.
    package static let goalChanged = "The goal changed since you opened it (a workbench merge or another save). "
        + "Your text is kept below — Reload shows the saved goal."
    package static let goalBenchGone = "This workbench was merged or deleted — the goal was not saved"
    package static let goalTooLarge = "The goal is over 64 KiB — it was not saved; Watchman keeps at most 2000 characters"
    package static let goalContainsNUL = "The goal contains a NUL character — it was not saved"
    package static let reload = "Reload"

    // MARK: Hard limits

    /// The confirmation before **Remove**.
    package static func removeConfirmTitle(_ limit: WatchmanProjectLimit) -> String {
        "Remove the \(limit.kind) limit “\(limit.pattern)”?"
    }
    /// The second heading: stops that are not the owner's by themselves
    /// (`checked` of `watchman limits list --json`).
    package static let checkedTitle = "Checked by Watchman"
    package static let checkedLimits = "Commands it cannot read, files outside the project."
    package static let removeConfirmMessage = "Watchman may then take this action for you while it holds a session."

    // MARK: Backtest

    package static let runningButton = "Running…"
    package static let busy = "A backtest is already running — this section updates when it finishes."

    /// The workbench's line while the relabel pass runs.
    package static func relabelling(left: Int) -> String {
        "Sorting earlier decisions: \(count(left)) left · the backtest runs after it"
    }

    /// "Backtest running · ux_text, 18 of 30 · 3 of 8 categories done".
    package static func runningLine(_ progress: String) -> String {
        progress.isEmpty ? "Backtest running · starting" : "Backtest running · \(progress)"
    }

    /// The share of the run done, read from the progress line
    /// (`"<category>, <i> of <n> · <k> of 8 categories done"`); nil when the
    /// line has another shape (the bar then spins).
    package static func progressFraction(_ progress: String) -> Double? {
        let numbers = progress.split { !$0.isNumber }.compactMap { Int($0) }
        guard numbers.count >= 4, numbers[1] > 0, numbers[3] > 0 else { return nil }
        let (item, items, done, total) = (numbers[0], numbers[1], numbers[2], numbers[3])
        return min(1, (Double(done) + Double(item) / Double(items)) / Double(total))
    }

    /// The failed or interrupted run's line; the last results stay below it.
    package static func failedLine(_ message: String, hasResults: Bool) -> String {
        let reason = message.isEmpty || message == "interrupted" ? "it was interrupted" : message
        let tail = hasResults ? "Nothing changed; the last results stay." : "Nothing changed."
        return "The backtest stopped: \(trimmedSentence(reason)). \(tail)"
    }

    package static func analyticsOffNote(name: String) -> String {
        "Agent analytics is off on \(name), so your typed corrections there are not used."
    }

    // MARK: Formatting

    /// Thousands grouped with a space: 1850 → "1 850".
    package static func count(_ value: Int) -> String {
        let digits = String(abs(value))
        var groups: [Substring] = []
        var end = digits.endIndex
        while end > digits.startIndex {
            let start = digits.index(end, offsetBy: -3, limitedBy: digits.startIndex) ?? digits.startIndex
            groups.insert(digits[start..<end], at: 0)
            end = start
        }
        return (value < 0 ? "-" : "") + groups.joined(separator: " ")
    }

    /// Whole thousands below a million, one decimal above:
    /// 1 600 000 → "1.6 M", 500 000 → "500 k", 1 750 → "2 k", 900 → "900".
    package static func tokens(_ value: Int) -> String {
        let thousands = Int((Double(value) / 1_000).rounded())
        if thousands >= 1_000 { return String(format: "%.1f M", Double(value) / 1_000_000) }
        if value >= 1_000 { return "\(thousands) k" }
        return "\(value)"
    }

    private static func trimmedSentence(_ text: String) -> String {
        var line = text.split(whereSeparator: \.isNewline).first.map(String.init) ?? text
        while line.hasSuffix(".") { line.removeLast() }
        return line
    }

    private static func date(_ text: String?) -> Date? {
        guard let text, !text.isEmpty else { return nil }
        let plain = ISO8601DateFormatter()
        if let value = plain.date(from: text) { return value }
        let fractional = ISO8601DateFormatter()
        fractional.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return fractional.date(from: text)
    }

    /// "9 Dec" of an RFC 3339 stamp; nil when it cannot be read.
    package static func day(_ text: String?, timeZone: TimeZone = .current) -> String? {
        date(text).map { stamp($0, "d MMM", timeZone) }
    }

    private static func stamp(_ date: Date, _ format: String, _ timeZone: TimeZone) -> String {
        let formatter = DateFormatter()
        formatter.locale = Locale(identifier: "en_US_POSIX")
        formatter.timeZone = timeZone
        formatter.dateFormat = format
        return formatter.string(from: date)
    }
}
