import Foundation
import GRDB
import Observation
import os
import WatchtowerKit
import WatchtowerSync

/// The `usage` slice as the usage line, the Apps tile and the Usage screen draw it (iPhone usage spec): the tower's
/// one `usage-tower` record, decoded. No record is `nil` (no line, "Not on this Mac yet"); a record that does not
/// decode is `nil` too, counted in `skippedRecords`, never dropped silently.
struct UsageReplicaSnapshot: Equatable {
    var usage: UsageSnapshot?
    /// Undecodable `usage` records in this read.
    var skippedRecords = 0

    /// Reads from an ALREADY-OPEN database, so it runs inside a ValueObservation fetch. An unchanged change stamp
    /// comes from `cache` undecoded; the default fresh cache decodes.
    static func read(from db: Database, store: ReplicaStore, cache: ReplicaDecodeCache = ReplicaDecodeCache()) throws -> Self {
        let versions = try store.kindVersions([.usage], from: db)
        return try cache.value(SliceKind.usage.rawValue, version: versions[.usage] ?? 0) {
            let decoder = RelayCoder.makeDecoder()
            var snapshot = Self()
            // The hub publishes one record; a second one would be a newer hub's, so the first that decodes wins.
            for payload in try store.payloads(of: .usage, from: db) {
                do {
                    let usage = try decoder.decode(UsageSnapshot.self, from: payload)
                    if snapshot.usage == nil { snapshot.usage = usage }
                } catch {
                    snapshot.skippedRecords += 1
                }
            }
            return snapshot
        }
    }
}

/// Live usage replica state for one hub: one observation over the replica's change stamps, started with the hub's
/// session (`HubSession.startReplicaModels`) and released with it; only a `usage` write decodes again.
@MainActor
@Observable
final class UsageReplicaModel {
    private(set) var snapshot: UsageSnapshot?
    private(set) var skippedRecords = 0
    /// The decoded record between reads.
    @ObservationIgnored let decodeCache = ReplicaDecodeCache()
    @ObservationIgnored private var cancellable: ResilientObservation?
    nonisolated private static let logger = Logger(subsystem: "WatchtowerMobile", category: "UsageReplicaModel")

    func start(store: ReplicaStore, gate: ReplicaObservationGate? = nil) {
        guard cancellable == nil else { return }
        let cache = decodeCache
        cancellable = ResilientObservation(
            name: "usage",
            reader: store.reader,
            gate: gate,
            observation: {
                ValueObservation.tracking(regions: [ReplicaStore.kindVersionsRegion]) { db in
                    try UsageReplicaSnapshot.read(from: db, store: store, cache: cache)
                }
                .removeDuplicates()
            },
            onChange: { [weak self] value in self?.receive(value) }
        )
    }

    /// Logs the skipped records only when their count changes.
    private func receive(_ value: UsageReplicaSnapshot) {
        if value.skippedRecords != skippedRecords, value.skippedRecords > 0 {
            Self.logger.warning("\(value.skippedRecords) undecodable usage records skipped")
        }
        skippedRecords = value.skippedRecords
        if snapshot != value.usage { snapshot = value.usage }
    }
}

extension AppEnvironment {
    /// The usage numbers' context at `now` for the active hub: away by the Inbox's rule (`macReachability`), off when
    /// the organization's policy turns the Inbox off on the Mac.
    func usageContext(now: Date) -> UsageContext {
        UsageContext(
            now: now,
            towerAway: !macReachability(now: now).isOnline,
            policyOff: workbenchReplica.snapshot.heartbeat?.capabilities?.inbox == InboxCapability.policyOff
        )
    }
}
