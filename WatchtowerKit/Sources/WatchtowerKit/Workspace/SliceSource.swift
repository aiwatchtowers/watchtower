import Foundation
import WatchtowerSync

/// Which hub's replica a slice is read from (spec §6.4): the briefing, Inbox and day-plan slices come from the
/// hub that writes them now (the lease holder, or the last writer while the lease is free); the workbench and the
/// rest of the shared state from the primary. A hub's own records (its heartbeat, its device grants, its accounts,
/// its recording jobs) are not workspace slices: each is read from that hub's replica. With no workspace every
/// slice comes from the one hub.
public enum AOHSliceSource {
    /// The kinds the holder writes: the briefing, the Inbox (`inbox_folder-*`, `inbox_card-*`, the Morning brief
    /// legacy card among them; the pre-POC `inbox_item`) and the day plan.
    public static let holderKinds: Set<SliceKind> = [
        .briefing, .inboxItem, .inboxFolder, .inboxCard, .dayPlan, .dayPlanItem
    ]

    /// The kinds every hub writes about itself.
    public static let perHubKinds: Set<SliceKind> = [
        .heartbeat, .deviceGrant, .recordingJob, .slackAccount, .googleAccount, .jiraAccount
    ]

    /// The hub whose replica shows `kind`; nil for `perHubKinds`, read from the hub the record is about.
    public static func hubID(for kind: SliceKind, in workspace: AOHWorkspace) -> String? {
        if perHubKinds.contains(kind) { return nil }
        return holderKinds.contains(kind) ? workspace.holderSideHubID : workspace.primaryHubID
    }
}
