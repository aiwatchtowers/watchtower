import Foundation

/// What the phone read of the workspace's peer zone `peer/<workspace link>` on its last pass (the glue reads the
/// zone; this is its outcome).
public enum AOHPeerZoneView: Equatable, Sendable {
    /// Positive evidence that the zone is gone: the relay says it does not exist (deleted after an AOH was removed,
    /// spec §6.5). Only this, or a `removed/<aoh>` record, marks the AOH removed (and a failed read that carries
    /// either forward, see `seenRemovals`).
    case gone
    /// The zone did not answer for the phone: refused (the host has not registered the phone as a reader yet, an
    /// ACL glitch), a relay error, no read yet. No evidence of anything: the primary serves (mode `.singleHub`) and
    /// nothing is marked, but both replicas still settle an overlay and a `not_holder` rechecks; the next read
    /// decides. `removed`: the previous workspace's `seenRemovals` (a `removed/<aoh>` record or a gone zone seen
    /// before) — a removal is final, so a failed read never brings a removed AOH back.
    case unavailable(removed: Set<String>)
    /// The zone answered. `lease`: the opened `lease` record, nil when there is none. `removed`: the hub ids that
    /// have a `removed/<aoh>` record (its signature is checked by the glue, Task 35).
    case readable(lease: AOHLeaseRecord?, removed: Set<String>)
    /// The zone answered but its `lease` record does not open. `error`: `.unknownEpoch` — the epoch's keybox has
    /// not reached the phone yet (Task 34's waiting line); `.tampered` / `.malformed` — a bad record no keybox
    /// fixes. `lastKnown`: the last lease this phone opened (the glue keeps it); while it waits for a key routing
    /// and slices go on it (a resend waits for the key instead, `AOHResendPolicy`).
    /// `removed` as above.
    case leaseUnreadable(AOHPeerRecordError, lastKnown: AOHLeaseRecord?, removed: Set<String>)
}

/// One workspace, two hubs (spec §6.4): the phone's view of who writes now, built from the hubs it is paired to
/// and its last read of the peer zone. A value: the glue builds a new one after each zone read; every routing
/// decision (RefreshRoute, SliceSource, ResendPolicy, OverlayMatcher) is a function of it. The phone only reads:
/// the lease is written by the hosts alone, each by a conditional write on the record's seq, so a read is a
/// snapshot that may already be stale; every rule below stays safe on a stale read.
///
/// **No workspace** (plan Task 28): with no lease record, no `peer` zone, or a `removed/<aoh>` record, the model
/// is a single hub — the primary, the hub that is left (only an AOH is ever removed) — and everything acts as main
/// does today. An unavailable zone also serves from the primary, without ending the workspace (see `.unavailable`).
/// The AOH's hub is `removedFromWorkspace` on a `removed/` record, a gone zone, or a failed read after a removal
/// was seen; a readable zone with no lease record yet (a link not finished) or an unavailable zone with no removal
/// seen falls back without marking it, so a transient state never offers "Forget".
public struct AOHWorkspace: Equatable, Sendable {
    /// Who writes the workspace now.
    public enum Mode: Equatable, Sendable {
        /// No workspace: one hub, as main.
        case singleHub(String)
        /// The lease is held by this hub.
        case held(by: String)
        /// The lease is free; it was last held by `lastWriter` (nil: the record names none). `releasedForHandback`:
        /// that release answered a hand-back request, so the other hub takes the lease next (Go
        /// `Record.ReleasedForHandback`).
        case free(lastWriter: String?, releasedForHandback: Bool)
        /// The lease record does not open and there is no last known lease to go on: the primary serves, as main.
        case unreadable(AOHPeerRecordError)
    }

    public let primaryHubID: String
    public let aohHubID: String
    public let zone: AOHPeerZoneView

    public init(primaryHubID: String, aohHubID: String, zone: AOHPeerZoneView) {
        self.primaryHubID = primaryHubID
        self.aohHubID = aohHubID
        self.zone = zone
    }

    public var mode: Mode {
        switch zone {
        case .gone, .unavailable:
            return .singleHub(primaryHubID)
        case let .leaseUnreadable(error, lastKnown, removed):
            if removed.contains(aohHubID) { return .singleHub(primaryHubID) }
            // Waiting for a keybox: the last lease opened is the best known; a bad record is not trusted at all.
            if case .unknownEpoch = error, let lastKnown { return Self.mode(of: lastKnown) }
            return .unreadable(error)
        case let .readable(lease, removed):
            guard let lease, !removed.contains(aohHubID) else { return .singleHub(primaryHubID) }
            return Self.mode(of: lease)
        }
    }

    private static func mode(of lease: AOHLeaseRecord) -> Mode {
        if let holder = lease.holder { return .held(by: holder) }
        return .free(lastWriter: lease.lastWriter, releasedForHandback: lease.releasedForHandback)
    }

    /// The phone shows Task 34's line "Newer items are waiting for the always-on host.": the lease is of an epoch
    /// whose keybox has not arrived.
    public var isWaitingForKey: Bool {
        guard case let .leaseUnreadable(.unknownEpoch, _, removed) = zone else { return false }
        return !removed.contains(aohHubID)
    }

    /// The AOH's hub shows "Removed from the workspace" with "Forget" (Task 31).
    public func isRemovedFromWorkspace(_ hubID: String) -> Bool {
        guard hubID == aohHubID else { return false }
        switch zone {
        case .gone: return true
        case let .unavailable(removed), let .readable(_, removed), let .leaseUnreadable(_, _, removed):
            return removed.contains(hubID)
        }
    }

    /// The hubs whose replicas belong to the workspace now: both, or the one left. A failed zone read
    /// (`.unavailable`) keeps both unless the AOH was removed: an act the AOH applied must still settle from its
    /// replica.
    public var replicaHubIDs: [String] {
        if !isAwaitingZoneRead, case .singleHub = mode { return [primaryHubID] }
        return [primaryHubID, aohHubID]
    }

    /// The removals this workspace has seen, to carry into the next read when it fails:
    /// `.unavailable(removed: previous.seenRemovals)`. A gone zone counts as the AOH's removal.
    public var seenRemovals: Set<String> {
        switch zone {
        case .gone: return [aohHubID]
        case let .unavailable(removed), let .readable(_, removed), let .leaseUnreadable(_, _, removed): return removed
        }
    }

    /// The last zone read failed and nothing seen before ended the workspace: no evidence either way.
    var isAwaitingZoneRead: Bool {
        guard case let .unavailable(removed) = zone else { return false }
        return !removed.contains(aohHubID)
    }

    /// The hub that writes the briefing, Inbox and day plan now: the holder, else the last writer while the lease
    /// is free (spec §6.4), else the primary. A hub id the workspace does not know (never written in Phase 1)
    /// counts as none.
    public var holderSideHubID: String {
        switch mode {
        case let .singleHub(hub): return hub
        case .unreadable: return primaryHubID
        case let .held(by: hub): return known(hub) ?? primaryHubID
        case let .free(lastWriter, _): return lastWriter.flatMap(known) ?? primaryHubID
        }
    }

    /// The hub holding the lease now, nil when it is free, unknown or there is no workspace.
    public var holderHubID: String? {
        if case let .held(by: hub) = mode { return known(hub) }
        return nil
    }

    func known(_ hub: String) -> String? {
        hub == primaryHubID || hub == aohHubID ? hub : nil
    }
}
