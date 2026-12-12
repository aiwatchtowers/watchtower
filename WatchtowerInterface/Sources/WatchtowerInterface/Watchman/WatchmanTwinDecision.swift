/// A finished decision of Watchman's twin: done, not a check, and answered, approved or sent back. A queued, deciding,
/// parked, handed or owner-first item and a check are not. The one Swift copy of Go's `db.WatchmanTwinDecisionSQL`
/// (the Mac's `WatchmanFeedbackQueries.judgeableSQL`, which a Go drift guard pins): the Mac's journal and console and
/// the phone's Watchman console count and judge on it.
public enum WatchmanTwinDecision {
    /// The outcomes of a finished twin decision.
    public static let outcomes: Set<String> = ["answered", "approved", "changes"]

    public static func isDecision(state: String, kind: String, outcome: String) -> Bool {
        state == "done" && kind != "check" && outcomes.contains(outcome)
    }
}
