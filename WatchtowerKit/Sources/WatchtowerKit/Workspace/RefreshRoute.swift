import Foundation

/// Where pull to refresh goes (spec §6.4, plan Task 28). The Swift side of Go's
/// `TestAOHRefreshRoutingByLeaseState` (`AOHRefreshRoutingByLeaseStateTests`).
///
/// A holder past the lease's TTL (a Pi that lost power) is read as free by `AOHPeerZoneReader` (the record's relay
/// save time), so it routes as a free lease that hub wrote last; once the other hub takes the lease the next zone
/// read routes there.
public enum AOHRefreshRoute: Equatable, Sendable {
    /// The lease holder's tower: it is awake and writing.
    case tower(hubID: String)
    /// The lease is free and the AOH released it idle: a host that sleeps between runs, woken through the relay (a
    /// later phase). On a Pi it is not reached: a Pi always holds the lease.
    case wake(hubID: String)
    /// The lease is free and the primary takes it next (it wrote last, or the AOH released it for the primary's
    /// hand-back): the primary's mailbox, read when the Mac is back.
    case mailbox(hubID: String)
    /// No workspace, or its lease not readable: this hub's refresh, as main does today.
    case asToday(hubID: String)

    public init(_ workspace: AOHWorkspace) {
        switch workspace.mode {
        case let .singleHub(hub):
            self = .asToday(hubID: hub)
        case .unreadable:
            self = .asToday(hubID: workspace.primaryHubID)
        case .held:
            if let holder = workspace.holderHubID {
                self = .tower(hubID: holder)
            } else {
                self = .asToday(hubID: workspace.primaryHubID)
            }
        case let .free(lastWriter, releasedForHandback):
            if lastWriter == workspace.aohHubID, !releasedForHandback {
                self = .wake(hubID: workspace.aohHubID)
            } else {
                self = .mailbox(hubID: workspace.primaryHubID)
            }
        }
    }
}
