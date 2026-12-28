import Foundation
import WatchtowerSync

/// Whether a hub's session is the one on screen (multi-hub spec §5.3).
enum SessionRole: Equatable, Sendable {
    case active
    case inactive
}

/// How often a session fetches by itself (multi-hub spec §5.3, board
/// #724). Whether the app is active at all is `HubSession.isActive`'s
/// job: every session's poll pauses while it is not.
enum SessionCadence {
    /// The safety poll of the session on screen (owner decision Q1, board
    /// #724): pushes bring changes, the poll is the net under them.
    static let safetyPollInterval: Duration = .seconds(60)
    /// The poll of a session not on screen with nothing on its way.
    static let inactivePollInterval: Duration = .seconds(300)

    /// The safety poll's wait before its next cycle: an inactive session
    /// with unsent work polls like the active one, so its echoes come back.
    static func pollInterval(role: SessionRole, hasPendingWork: Bool) -> Duration {
        switch role {
        case .active: safetyPollInterval
        case .inactive: hasPendingWork ? safetyPollInterval : inactivePollInterval
        }
    }

    /// How often the mailbox on the hub's other transport is looked at while the app is active (relay client Phase 3
    /// Task 12): a relay outage's CloudKit poll (sim rule 12, `TransportFollowerPolicy.otherMailboxEvery`) and the
    /// drain of a mailbox the phone left (rule 15).
    static let otherMailboxInterval: Duration = .seconds(TransportFollowerPolicy.otherMailboxEvery)

    /// How often a pending switch of transport looks for the hub's answer while the app is active: as
    /// often as `resumeAfterFetch()` allows itself, which does not hold a tick back (`resumeOnTimer()`).
    static let pendingSwitchInterval: Duration = .seconds(RelayUpgrade.resumeInterval)

    /// How long a route move lets the old session's fetches run on iCloud before it stops that transport
    /// (`HubSession.endFetchesForRouteMove`).
    static let routeMoveFetchGrace: Duration = .seconds(10)

    /// The return to the foreground fetches at once unless the last
    /// successful fetch is younger than this: a Control Center peek for
    /// the session on screen, five minutes for the others.
    static func foregroundRefetchAfter(role: SessionRole) -> TimeInterval {
        switch role {
        case .active: 5
        case .inactive: 300
        }
    }
}
