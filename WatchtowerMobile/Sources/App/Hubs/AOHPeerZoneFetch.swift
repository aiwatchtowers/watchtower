import Foundation
import os
import WatchtowerHostedRelay
import WatchtowerKit
import WatchtowerRelayProto

/// Reads the workspace's relay zone `peer/<workspace_link_id>` (AOH Task 31) for `AOHPeerZoneReader`: the lease, the
/// `removed/` records and the keyboxes, kept in memory between reads and brought up to date with `changes` from the
/// last sequence. The phone writes nothing there.
///
/// Failure paths: no relay session, an unreachable relay or any server refusal reads as `.failed` (the reader keeps
/// what it last knew); `NOT_FOUND` is the zone deleted (the host removed) and reads as `.gone`; `TOKEN_EXPIRED` drops
/// the cursor and reads the whole zone again in the same call. A read cut mid-way keeps the old cursor and records,
/// so the next read resumes; a relaunch starts from sequence 0 (nothing is kept on disk). A read that reaches its page
/// cap with the relay still saying "more" keeps the cursor it got to and reads `.failed`, never a partial set: a lease
/// on a page not read yet must not read as "no lease". One writer: the owning `AppEnvironment` on the main actor, one
/// read at a time; a call while one runs for the same zone awaits that read's result.
@MainActor
final class AOHPeerZoneFetch {
    typealias Changes = @Sendable (Relay_V1_Changes) async throws -> Relay_V1_ChangesResult

    /// The names the phone reads: the lease, removals and keyboxes (T34). Memory slices stay with the hosts.
    static func wanted(_ name: String) -> Bool {
        name == AOHLeaseRecord.recordName || name.hasPrefix(AOHPeerZoneReader.removedPrefix) || name.hasPrefix("kb/")
    }

    private static let logger = Logger(subsystem: "WatchtowerMobile", category: "AOHPeerZone")
    private static let pageLimit: UInt32 = 200
    private let changes: Changes?
    /// Pages per read; a relay that keeps saying "more" past them gets cut off, and the next read goes on from there.
    private let maxPages: Int
    private var zone: String?
    private var cursor: UInt64 = 0
    private var records: [String: AOHPeerZoneRecord] = [:]
    /// A whole-zone scan cut at the page cap: the next read goes on with `resync` from the cursor it reached.
    private var scanning = false
    private var running: (zone: String, task: Task<AOHPeerZoneRead, Never>)?

    /// `changes` is nil with no relay (the demo, tests that never read the zone): every read is `.failed`.
    init(changes: Changes?, maxPages: Int = 50) {
        self.changes = changes
        self.maxPages = maxPages
    }

    /// The phone's relay session's `changes`, nil while the relay is off.
    static func live(_ relay: SharedRelaySession) -> AOHPeerZoneFetch {
        AOHPeerZoneFetch { request in
            guard let session = try relay.session() else { throw HostedRelayError.unreachable }
            return try await session.changes(request)
        }
    }

    func read(zone: String) async -> AOHPeerZoneRead {
        // A read of another zone runs first; after each wait the one running now may be of this zone.
        while let running {
            let result = await running.task.value
            if running.zone == zone { return result }
            if self.running?.task == running.task { self.running = nil }
        }
        let task = Task { await self.readNow(zone: zone) }
        running = (zone, task)
        let result = await task.value
        if running?.task == task { running = nil }
        return result
    }

    private func readNow(zone: String) async -> AOHPeerZoneRead {
        guard let changes else { return .failed }
        if self.zone != zone {
            self.zone = zone
            cursor = 0
            records = [:]
            scanning = false
        }
        var cursor = cursor
        var records = records
        // A whole-zone scan sends `resync` on every page: the relay checks each page's cursor against its tombstone
        // floor, and a later page of a scan from 0 may still sit below it.
        var resync = cursor == 0 || scanning
        var restarted = false
        var pages = 0
        var complete = false
        do {
            while pages < maxPages {
                pages += 1
                var request = Relay_V1_Changes()
                request.zone = zone
                request.sinceSeq = cursor
                request.limit = Self.pageLimit
                request.resync = resync
                let result: Relay_V1_ChangesResult
                do {
                    result = try await changes(request)
                } catch HostedRelayError.server(code: .tokenExpired, _) where !restarted {
                    cursor = 0
                    records = [:]
                    resync = true
                    restarted = true
                    continue
                }
                for name in result.deleted { records[name] = nil }
                for record in result.changed where Self.wanted(record.name) {
                    let saved = record.serverSavedAtMs > 0
                        ? Date(timeIntervalSince1970: TimeInterval(record.serverSavedAtMs) / 1000) : nil
                    records[record.name] = AOHPeerZoneRecord(name: record.name, sealed: record.envelope, savedAt: saved)
                }
                cursor = max(cursor, result.newSeq)
                if !result.more {
                    complete = true
                    break
                }
            }
        } catch HostedRelayError.server(code: .notFound, _) {
            guard self.zone == zone else { return .gone }
            self.cursor = 0
            self.records = [:]
            scanning = false
            return .gone
        } catch {
            Self.logger.error("peer zone read failed")
            return .failed
        }
        guard self.zone == zone else { return .failed }
        self.cursor = cursor
        self.records = records
        scanning = resync && !complete
        guard complete else {
            Self.logger.info("peer zone read cut at the page cap")
            return .failed
        }
        return .records(records.values.sorted { $0.name < $1.name })
    }
}
