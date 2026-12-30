import Foundation

/// The words of a goal's progress on both devices (watchman-manager spec 5.1, 5.2, 5.4, 5.6): the Mac's panel and the
/// phone's screens say the same facts in the same words, so each rule and text is here once. The payloads differ, so
/// everything takes plain values.
public enum WatchmanGoalProgress {
    public static let noTasks = "No tasks under the goal yet"
    public static let elsewhereTitle = "The tasks are elsewhere"
    public static let doneWhen = "Done when"

    /// A task's stage, in the legend and on its row.
    public enum Stage: String, CaseIterable, Sendable {
        case merged
        case review = "in review"
        case coding
        case needsYou = "needs you"
        case waiting
        case planned

        public var word: String { rawValue }
    }

    /// "7 of 10 tasks".
    public static func tasksCount(merged: Int, total: Int) -> String { "\(merged) of \(total) tasks" }

    /// "Done when · 1 of 3".
    public static func doneWhen(met: Int, total: Int) -> String { "\(doneWhen) · \(met) of \(total)" }

    /// The first line that is not blank: a row has room for one. nil for a blank text.
    public static func firstLine(_ text: String) -> String? {
        text.split(whereSeparator: \.isNewline)
            .map { $0.trimmingCharacters(in: .whitespaces) }
            .first { !$0.isEmpty }
    }

    // MARK: The top line

    /// "All tasks merged · 1 criterion needs a rewrite"; nil: the ordinary line. The tower reads `held` before it
    /// counts the tasks, so one payload can carry it with an unmerged task: the payload's own count decides.
    public static func heldLine(held: Bool, merged: Int, tasks: Int, rewrites: Int) -> String? {
        guard held, tasks > 0, merged >= tasks, rewrites > 0 else { return nil }
        return "All tasks merged · " + (rewrites == 1 ? "1 criterion needs a rewrite" : "\(rewrites) criteria need a rewrite")
    }

    /// "17%", rounded: the share of merged tasks. 0% and 100% only when none or every one is.
    public static func percent(_ merged: Int, of total: Int) -> String {
        guard total > 0, merged > 0 else { return "0%" }
        guard merged < total else { return "100%" }
        return "\(min(99, max(1, Int((Double(merged) / Double(total) * 100).rounded()))))%"
    }

    /// "#88 Export pipeline · 22 tasks": a group its sessions work on under another target.
    public static func elsewhere(target: Int64, title: String, tasks: Int) -> String {
        "#\(target) \(title) · \(tasks == 1 ? "1 task" : "\(tasks) tasks")"
    }

    // MARK: A task's second line

    /// How long a line waits before it shows.
    public static let lineShowsAfter: TimeInterval = 5 * 60

    /// A line Watchman sent to the task's agent. `reason`: why it failed, or what holds it.
    public struct Line: Sendable {
        let state: String
        let reason: String
        /// nil: not known.
        let queuedAt: Date?

        public init(state: String, reason: String, queuedAt: Date?) {
            self.state = state
            self.reason = reason
            self.queuedAt = queuedAt
        }
    }

    /// What a task's second line is made of.
    public struct TaskFacts: Sendable {
        let doing: String
        let since: Date?
        let longCall: Bool
        let stalled: Bool
        let stalledSince: Date?
        let restartedAt: Date?
        let line: Line?

        public init(
            doing: String,
            since: Date?,
            longCall: Bool,
            stalled: Bool,
            stalledSince: Date?,
            restartedAt: Date?,
            line: Line?
        ) {
            self.doing = doing
            self.since = since
            self.longCall = longCall
            self.stalled = stalled
            self.stalledSince = stalledSince
            self.restartedAt = restartedAt
            self.line = line
        }
    }

    /// The line that is stuck, else since when the agent stands, else what it runs and since when; nil when none is
    /// known.
    public static func taskNote(_ task: TaskFacts, at now: Date, calendar: Calendar) -> String? {
        if let stuck = task.line.flatMap({ lineNote($0, at: now) }) { return stuck }
        if task.stalled { return stallNote(since: task.stalledSince, restartedAt: task.restartedAt, at: now, calendar: calendar) }
        return runNote(doing: task.doing, since: task.since, longCall: task.longCall, at: now)
    }

    /// "Running tests · 14 min", a long call with "Watchman asked you whether to restart"; nil without an open call.
    /// Under a minute it has no time.
    private static func runNote(doing: String, since: Date?, longCall: Bool, at now: Date) -> String? {
        guard let since, let call = firstLine(doing) else { return nil }
        return [call, duration(from: since, to: now), longCall ? "Watchman asked you whether to restart" : nil]
            .compactMap(\.self).joined(separator: " · ")
    }

    /// "Stalled: no step for 21 min · restarted at 14:02"; nil without the stall's start (an older tower) or under a
    /// minute. A restart that failed is not in the payload, so it is not said here.
    private static func stallNote(since: Date?, restartedAt: Date?, at now: Date, calendar: Calendar) -> String? {
        guard let since, let stood = duration(from: since, to: now) else { return nil }
        let stall = "Stalled: no step for \(stood)"
        return restartedAt.map { "\(stall) · restarted at \(clock($0, calendar))" } ?? stall
    }

    /// "Watchman’s line waits 11 min: the agent is busy", "Watchman’s line was not delivered: the session is closed";
    /// nil for one that waits less than five minutes or arrived.
    public static func lineNote(_ line: Line, at now: Date) -> String? {
        switch line.state {
        case "failed":
            return failure(line.reason).map { "Watchman’s line was not delivered: \($0)" } ?? "Watchman’s line: delivery not confirmed"
        case "queued", "delivering":
            guard let queued = line.queuedAt, now.timeIntervalSince(queued) >= lineShowsAfter,
                  let waited = duration(from: queued, to: now) else { return nil }
            let waits = "Watchman’s line waits \(waited)"
            return hold(line.reason).map { "\(waits): \($0)" } ?? waits
        default: return nil
        }
    }

    /// The words of `AgentLineState` (the Mac's chat card, whose test compares the two) and of Go's
    /// `internal/chatengine/line_state.go`.
    private static func hold(_ reason: String) -> String? {
        switch reason {
        case "agent_busy": "the agent is busy"
        case "needs_approval", "held_dialog": "the agent asks for a permission"
        case "prompt_has_text": "the session’s input holds unsent text"
        default: nil
        }
    }

    /// nil: the line may have gone in, so it is not called undelivered.
    private static func failure(_ reason: String) -> String? {
        switch reason {
        case "delivery_unknown", "unknown_after_restart": nil
        case "not_running": "the session is not running"
        case "not_found", "not_a_peer": "the session is closed"
        case "left_goal: the session left this goal": "the session left this goal"
        case "prompt_not_cleared": "the session’s input held unsent text"
        case "expired": "the session could not take it in time"
        case "folder_gone": "the session’s folder is gone"
        case "too_large": "the line is too long"
        default: "the session cannot take typed lines"
        }
    }

    /// "14 min", "2 h", "2 h 10 min"; nil under a minute.
    private static func duration(from start: Date, to end: Date) -> String? {
        let minutes = Int(end.timeIntervalSince(start) / 60)
        guard minutes > 0 else { return nil }
        if minutes < 60 { return "\(minutes) min" }
        return minutes.isMultiple(of: 60) ? "\(minutes / 60) h" : "\(minutes / 60) h \(minutes % 60) min"
    }

    /// "14:02" in the calendar's zone.
    private static func clock(_ date: Date, _ calendar: Calendar) -> String {
        let parts = calendar.dateComponents([.hour, .minute], from: date)
        return String(format: "%02d:%02d", parts.hour ?? 0, parts.minute ?? 0)
    }

    // MARK: A criterion of "Done when"

    public enum Verdict: Sendable { case met, notMet, open }

    /// What a criterion's row says at its end and under it.
    public struct CriterionLine: Equatable, Sendable {
        public let meta: String
        public let note: String?
    }

    /// `waitsFor`: its unmerged tasks by their number in the task list, in the board's order. `judgedAfterMerge`: the
    /// judge read it after the last of its tasks was merged. Of `why` only the first line is said.
    public static func criterion(
        _ verdict: Verdict,
        why: String,
        tasks: Int,
        merged: Int,
        waitsFor: [(number: Int, title: String)],
        uncheckable: Bool,
        judgedAfterMerge: Bool
    ) -> CriterionLine {
        let why = firstLine(why)
        switch verdict {
        case .met: return CriterionLine(meta: "met", note: nil)
        case .notMet: return CriterionLine(meta: "not met", note: why)
        case .open: break
        }
        if uncheckable {
            return CriterionLine(
                meta: "rewrite", note: "No test, review or task can show this. Watchman proposes a wording.")
        }
        guard tasks > 0 else { return CriterionLine(meta: "open", note: nil) }
        guard merged >= tasks else {
            return CriterionLine(meta: tasksCount(merged: merged, total: tasks), note: waits(waitsFor))
        }
        guard judgedAfterMerge else { return CriterionLine(meta: "all tasks merged", note: "Being checked now") }
        return CriterionLine(meta: "all tasks merged", note: why.map { "Not shown yet: \($0)" })
    }

    /// "Waits for 8 · Table of sent items", "Waits for 8, 9"; "Waits for 8" for one whose title did not arrive.
    private static func waits(_ tasks: [(number: Int, title: String)]) -> String? {
        guard let first = tasks.first else { return nil }
        if tasks.count == 1, !first.title.isEmpty { return "Waits for \(first.number) · \(first.title)" }
        return "Waits for " + tasks.map { String($0.number) }.joined(separator: ", ")
    }
}
