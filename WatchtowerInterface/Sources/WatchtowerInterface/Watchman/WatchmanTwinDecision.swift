/// A finished decision of Watchman's twin: done, not a check, a guard item (a stopped command) nor a
/// permission prompt sent back to be rewritten, and answered, approved or sent back. A queued, deciding, parked, handed or owner-first item is not. The one Swift copy of Go's `db.WatchmanTwinDecisionSQL`
/// (the Mac's `WatchmanFeedbackQueries.judgeableSQL`, which a Go drift guard pins): the Mac's journal and console and
/// the phone's Watchman console count and judge on it.
public enum WatchmanTwinDecision {
    /// The outcomes of a finished twin decision.
    public static let outcomes: Set<String> = ["answered", "approved", "changes"]

    /// The kinds that are never a decision to judge or count.
    private static let otherKinds: Set<String> = ["check", "guard"]

    /// The choice of a permission prompt sent back to the agent (Go's `watchmanSentBackSQL`): as stored, and as the
    /// phone's feed shows it (`db.WatchmanShownChoiceSQL`). A Go drift guard pins both.
    private static let sentBackChoices: Set<String> = ["rewrite", "Command sent back to rewrite"]

    /// A permission prompt that went back to the agent to be rewritten: a command that was handled, no decision.
    public static func isSentBack(kind: String, choice: String) -> Bool {
        kind == "permission" && sentBackChoices.contains(choice)
    }

    public static func isDecision(state: String, kind: String, outcome: String, choice: String) -> Bool {
        state == "done" && !otherKinds.contains(kind) && !isSentBack(kind: kind, choice: choice) && outcomes.contains(outcome)
    }
}
