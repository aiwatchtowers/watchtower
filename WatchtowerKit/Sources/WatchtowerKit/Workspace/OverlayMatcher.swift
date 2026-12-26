import Foundation

/// When an Inbox act's optimistic overlay leaves (spec §6.4, live link R5): it settles once the act's effect shows
/// in the replica of any hub of the workspace — across a lease move the effect lands in the new holder's replica,
/// not the one the act went to — else it expires: 600 s after the tower's `applied` echo (`appliedWait`, a slice that
/// never comes, #2576), or with no echo 600 s after the tap (`expiry`), visibly, as today. With no workspace only the hub left counts: a removed
/// AOH's replica settles nothing (a failed zone read is not "no workspace": both count).
public enum AOHOverlayMatcher {
    public static let appliedWait: TimeInterval = 600
    public static let expiry: TimeInterval = 600

    public enum Verdict: Equatable, Sendable {
        /// Still shown.
        case pending
        /// The effect shows in this hub's replica: the overlay goes.
        case settled(hubID: String)
        /// The overlay goes without the effect: today's pending or failed row takes over.
        case expired
    }

    /// `createdAt`: the tap. `echoAt`: when the tower's `applied` echo came, nil before it. `effectShown(hub)`:
    /// whether that hub's replica shows the act's effect. The holder-side hub is asked first.
    public static func verdict(
        createdAt: Date, echoAt: Date?, now: Date, workspace: AOHWorkspace, effectShown: (String) -> Bool
    ) -> Verdict {
        let first = workspace.holderSideHubID
        let hubs = [first] + workspace.replicaHubIDs.filter { $0 != first }
        if let hub = hubs.first(where: effectShown) { return .settled(hubID: hub) }
        return now >= deadline(createdAt: createdAt, echoAt: echoAt) ? .expired : .pending
    }

    /// When the overlay leaves by time alone.
    public static func deadline(createdAt: Date, echoAt: Date?) -> Date {
        guard let echoAt else { return createdAt.addingTimeInterval(expiry) }
        return echoAt.addingTimeInterval(appliedWait)
    }
}
