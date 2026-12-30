import Foundation

/// The words of a goal's progress on both devices (watchman-manager spec 5.1, 5.2, 5.4, 5.6): the Mac's panel and the
/// phone's screens say the same facts in the same words, so each rule and text is here once. The payloads differ, so
/// everything takes plain values.
public enum WatchmanGoalProgress {
    public static let noTasks = "No tasks under the goal yet"
    public static let elsewhereTitle = "The tasks are elsewhere"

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

    /// "Running tests · 14 min", a long call with "Watchman asked you whether to restart"; nil without an open call.
    /// Under a minute it has no time.
    public static func runNote(doing: String, since: Date?, longCall: Bool, at now: Date) -> String? {
        guard !doing.isEmpty, let since else { return nil }
        var parts = [doing]
        if now.timeIntervalSince(since) >= 60 { parts.append(duration(from: since, to: now)) }
        if longCall { parts.append("Watchman asked you whether to restart") }
        return parts.joined(separator: " · ")
    }

    /// "Watchman’s line waits 11 min: the agent is busy", "Watchman’s line was not delivered: the session is closed";
    /// nil for one that waits less than five minutes or arrived. `reason` is the row's own: why it failed, or what
    /// holds it.
    public static func lineNote(state: String, reason: String, queuedAt: Date, at now: Date) -> String? {
        switch state {
        case "failed":
            return failure(reason).map { "Watchman’s line was not delivered: \($0)" } ?? "Watchman’s line: delivery not confirmed"
        case "queued", "delivering":
            guard now.timeIntervalSince(queuedAt) >= lineShowsAfter else { return nil }
            let waits = "Watchman’s line waits \(duration(from: queuedAt, to: now))"
            return hold(reason).map { "\(waits): \($0)" } ?? waits
        default: return nil
        }
    }

    /// The words of `AgentLineState` (the Mac's chat card) and of Go's `internal/chatengine/line_state.go`.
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

    /// "14 min", "2 h 10 min".
    private static func duration(from start: Date, to end: Date) -> String {
        let minutes = max(0, Int(end.timeIntervalSince(start) / 60))
        return minutes < 60 ? "\(minutes) min" : "\(minutes / 60) h \(minutes % 60) min"
    }

    // MARK: A criterion of "Done when"

    public enum Verdict: Sendable { case met, notMet, open }

    /// What a criterion's row says at its end and under it.
    public struct CriterionLine: Equatable, Sendable {
        public let meta: String
        public let note: String?
    }

    /// `waitsFor`: its unmerged tasks by their number in the task list, in the list's order. `judgedAfterMerge`: the
    /// judge read it after the last of its tasks was merged.
    public static func criterion(
        _ verdict: Verdict,
        why: String,
        tasks: Int,
        merged: Int,
        waitsFor: [(number: Int, title: String)],
        uncheckable: Bool,
        judgedAfterMerge: Bool
    ) -> CriterionLine {
        switch verdict {
        case .met: return CriterionLine(meta: "met", note: nil)
        case .notMet: return CriterionLine(meta: "not met", note: why.isEmpty ? nil : why)
        case .open: break
        }
        if uncheckable {
            return CriterionLine(
                meta: "rewrite", note: "No test, review or task can show this. Watchman proposes a wording.")
        }
        guard tasks > 0 else { return CriterionLine(meta: "open", note: nil) }
        guard merged >= tasks else {
            return CriterionLine(meta: "\(merged) of \(tasks) tasks", note: waits(waitsFor))
        }
        guard judgedAfterMerge else { return CriterionLine(meta: "all tasks merged", note: "Being checked now") }
        return CriterionLine(meta: "all tasks merged", note: why.isEmpty ? nil : "Not shown yet: \(why)")
    }

    /// "Waits for 8 · Table of sent items", "Waits for 8, 9".
    private static func waits(_ tasks: [(number: Int, title: String)]) -> String? {
        guard let first = tasks.first else { return nil }
        guard tasks.count > 1 else { return "Waits for \(first.number) · \(first.title)" }
        return "Waits for " + tasks.map { String($0.number) }.joined(separator: ", ")
    }
}
