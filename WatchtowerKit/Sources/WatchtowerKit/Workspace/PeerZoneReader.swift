import Foundation

/// One record of `peer/<workspace link>` as the relay returned it: its zone-free name, its sealed bytes and the
/// relay's clock at its last save (`server_saved_at_ms`; nil when the relay sent none).
public struct AOHPeerZoneRecord: Equatable, Sendable {
    public let name: String
    public let sealed: Data
    public let savedAt: Date?

    public init(name: String, sealed: Data, savedAt: Date?) {
        self.name = name
        self.sealed = sealed
        self.savedAt = savedAt
    }
}

/// One read of the peer zone (Task 31): the relay said the zone does not exist, the read failed (no answer, a
/// refusal — a phone dropped as a reader gets `forbidden`, which is no evidence the zone is gone), or its records.
public enum AOHPeerZoneRead: Equatable, Sendable {
    case gone
    case failed
    case records([AOHPeerZoneRecord])
}

/// Turns a peer-zone read into the workspace model's `AOHPeerZoneView` (Task 31). Pure: the phone does the relay
/// paging and keeps the previous view, which carries what a failed read must not lose.
public enum AOHPeerZoneReader {
    /// Go `lease.TTL`: a holder that has not saved the lease for this long (by the relay's save time) holds
    /// nothing, and the lease is free to take (spec §6.1). Task 28 deferred it to the glue.
    public static let leaseTTL: TimeInterval = 600
    /// Go `peer.RemovedPrefix`: `removed/<aoh host id>`.
    public static let removedPrefix = "removed/"

    /// The view is in the phone's hub ids, the ids `AOHWorkspace` is built with: the lease and the `removed/` names
    /// carry the link's host ids (aoh.json's `hub_id`, each hub's heartbeat `aoh_link`), and `hubIDs` maps them
    /// (an id it does not hold stays as it is, and the workspace model counts it as no hub). `previous` is the last
    /// view of this workspace (nil before the first read); `aohHubID` the AOH's hub, which a gone zone removes.
    /// `now` is the phone's clock: a skewed clock moves the TTL by its skew, and a holder read as free stays the
    /// slices' side (its `lastWriter`), so only the New chat gate and the refresh route see it. A `removed/`
    /// record counts only when it opens under `ring` and `removals` accepts it (the primary signed it, Task 35);
    /// with no verifier (the phone does not know the primary's RelayAuth key) no record removes the host — a gone
    /// zone still does.
    public static func view(
        _ read: AOHPeerZoneRead,
        ring: AOHWorkspaceKeyRing,
        removals verifier: AOHRemovalVerifier?,
        previous: AOHPeerZoneView?,
        hubIDs: [String: String] = [:],
        aohHubID: String,
        now: Date
    ) -> AOHPeerZoneView {
        let hub = { (host: String) in hubIDs[host] ?? host }
        let before = removals(of: previous, aohHubID: aohHubID)
        switch read {
        case .gone:
            return .gone
        case .failed:
            return .unavailable(removed: before)
        case let .records(records):
            var removed = before
            var leaseRecord: AOHPeerZoneRecord?
            for record in records {
                if record.name == AOHLeaseRecord.recordName {
                    leaseRecord = record
                } else if record.name.hasPrefix(removedPrefix),
                          let plain = try? AOHPeerRecord.open(name: record.name, sealed: record.sealed, ring: ring),
                          verifier?.accepts(name: record.name, plain: plain) == true {
                    removed.insert(hub(String(record.name.dropFirst(removedPrefix.count))))
                }
            }
            guard let leaseRecord else { return .readable(lease: nil, removed: removed) }
            do {
                let lease = mapped(try AOHLeaseRecord.open(leaseRecord.sealed, ring: ring), hub)
                return .readable(lease: expiring(lease, savedAt: leaseRecord.savedAt, now: now), removed: removed)
            } catch {
                let error = error as? AOHPeerRecordError ?? .malformed
                return .leaseUnreadable(error, lastKnown: lastLease(of: previous), removed: removed)
            }
        }
    }

    /// `lease` with a holder past the TTL read as free, that holder its last writer.
    static func expiring(_ lease: AOHLeaseRecord, savedAt: Date?, now: Date) -> AOHLeaseRecord {
        guard let holder = lease.holder, let savedAt, now.timeIntervalSince(savedAt) >= leaseTTL else { return lease }
        return AOHLeaseRecord(
            holder: nil, epoch: lease.epoch, finalSeq: lease.finalSeq, lastWriter: lease.lastWriter ?? holder,
            handbackRequested: lease.handbackRequested, releasedForHandback: lease.releasedForHandback,
            format: lease.format, version: lease.version
        )
    }

    /// `lease` with its host ids as hub ids.
    static func mapped(_ lease: AOHLeaseRecord, _ hub: (String) -> String) -> AOHLeaseRecord {
        AOHLeaseRecord(
            holder: lease.holder.map(hub), epoch: lease.epoch,
            finalSeq: Dictionary(lease.finalSeq.map { (hub($0.key), $0.value) }) { max($0, $1) },
            lastWriter: lease.lastWriter.map(hub), handbackRequested: lease.handbackRequested,
            releasedForHandback: lease.releasedForHandback, format: lease.format, version: lease.version
        )
    }

    public static func removals(of view: AOHPeerZoneView?, aohHubID: String) -> Set<String> {
        switch view {
        case nil: return []
        case .gone: return [aohHubID]
        case let .unavailable(removed), let .readable(_, removed), let .leaseUnreadable(_, _, removed): return removed
        }
    }

    static func lastLease(of view: AOHPeerZoneView?) -> AOHLeaseRecord? {
        switch view {
        case let .readable(lease, _): return lease
        case let .leaseUnreadable(_, lastKnown, _): return lastKnown
        case nil, .gone, .unavailable: return nil
        }
    }
}
