import Foundation
import os
import WatchtowerKit
import WatchtowerSync

/// The phone's one workspace (AOH Task 31): two paired hubs — a tower (the primary) and its always-on host — whose
/// heartbeats name each other's link host id under one workspace link (`HeartbeatAOHLink`). The phone keys its hubs
/// by the heartbeat's hub id; the lease and the `removed/` records name the link's host ids (aoh.json's `hub_id`),
/// so `hubIDs` maps one onto the other.
struct AOHWorkspacePair: Codable, Equatable, Sendable {
    let workspaceLinkID: String
    let primaryHubID: String
    let aohHubID: String
    let primaryHostID: String
    let aohHostID: String

    /// The workspace's relay zone (Go `transport.PeerZone`).
    var zone: String { "peer/\(workspaceLinkID)" }

    /// The link host ids as the phone's hub ids.
    var hubIDs: [String: String] { [primaryHostID: primaryHubID, aohHostID: aohHubID] }

    /// The pair the heartbeats name: a primary and an AOH under one link id, each naming the other's host id. Only
    /// both sides together form a workspace, so a stale or forged one-sided claim pairs nothing. Deterministic over
    /// more than one candidate (the lowest hub ids win; Phase 1 links one host).
    static func find(_ heartbeats: [String: HeartbeatPayload]) -> Self? {
        let linked = heartbeats.compactMap { hubID, heartbeat in heartbeat.aohLink.map { (hubID, $0) } }
            .sorted { $0.0 < $1.0 }
        for (primaryHub, primary) in linked where primary.role == .primary {
            for (aohHub, aoh) in linked where aoh.role == .aoh && aohHub != primaryHub
                && aoh.workspaceLinkID == primary.workspaceLinkID
                && aoh.hostID == primary.peerHostID && aoh.peerHostID == primary.hostID {
                return Self(
                    workspaceLinkID: primary.workspaceLinkID, primaryHubID: primaryHub, aohHubID: aohHub,
                    primaryHostID: primary.hostID, aohHostID: aoh.hostID
                )
            }
        }
        return nil
    }

    func contains(_ hubID: String) -> Bool { hubID == primaryHubID || hubID == aohHubID }
}

/// The last workspace this phone saw, kept across launches (`UserDefaults`), so the removed host's entry (spec §5.4)
/// survives the primary's heartbeat dropping its link and a relaunch: after a removal the heartbeats pair nothing,
/// and only this remembers which hub was the host.
///
/// Writers: `AppEnvironment.refreshWorkspace` (a pair the heartbeats name; a removal a zone read saw) and
/// `AppEnvironment.forgetWorkspace(hubID:)` (Forget of either hub). Both run on the main actor, so the last call
/// wins. A removal of the same link that only a gone zone told (a relay that once answered NOT_FOUND by mistake) is
/// undone by a later read that finds the zone again with no `removed/` record for the host (`unmarkRemoved`); one an
/// opened `removed/` record confirmed is never undone (a record the relay's retention later drops does not bring the
/// host back); a new link id is a new workspace.
struct AOHWorkspaceMemory {
    struct Entry: Codable, Equatable {
        var pair: AOHWorkspacePair
        /// A `removed/<aoh>` record or a gone zone was seen for this link.
        var removed: Bool
        /// The removal was read from an opened `removed/<aoh>` record, not only from a gone zone: it stays.
        var confirmed = false

        init(pair: AOHWorkspacePair, removed: Bool, confirmed: Bool = false) {
            self.pair = pair
            self.removed = removed
            self.confirmed = confirmed
        }

        init(from decoder: Decoder) throws {
            let container = try decoder.container(keyedBy: CodingKeys.self)
            pair = try container.decode(AOHWorkspacePair.self, forKey: .pair)
            removed = try container.decode(Bool.self, forKey: .removed)
            // An entry written before the field read as unconfirmed: the next whole read confirms it or undoes it.
            confirmed = try container.decodeIfPresent(Bool.self, forKey: .confirmed) ?? false
        }
    }

    static let key = "aoh.workspace.v1"
    private static let logger = Logger(subsystem: "WatchtowerMobile", category: "AOHWorkspace")
    let defaults: UserDefaults

    var entry: Entry? {
        guard let data = defaults.data(forKey: Self.key) else { return nil }
        do {
            return try JSONDecoder().decode(Entry.self, from: data)
        } catch {
            // A damaged value pairs nothing: the next heartbeats pair again, and the zone read marks a removal again.
            Self.logger.error("workspace memory unreadable")
            return nil
        }
    }

    /// The pair the heartbeats name now. The same link keeps its removal; another link replaces the entry.
    func remember(_ pair: AOHWorkspacePair) {
        if let entry, entry.pair == pair { return }
        if let entry, entry.pair.workspaceLinkID == pair.workspaceLinkID, entry.removed {
            // A record confirmed the removal of that host only: another host under the link reads its own.
            write(Entry(pair: pair, removed: true, confirmed: entry.confirmed && entry.pair.aohHostID == pair.aohHostID))
        } else {
            write(Entry(pair: pair, removed: false))
        }
    }

    /// `confirmed`: an opened `removed/` record said so. A confirmed removal stays confirmed.
    func markRemoved(_ pair: AOHWorkspacePair, confirmed: Bool = false) {
        let confirmed = confirmed || (entry?.pair == pair && entry?.confirmed == true)
        let next = Entry(pair: pair, removed: true, confirmed: confirmed)
        guard entry != next else { return }
        write(next)
    }

    /// Undoes only a removal no opened record confirmed.
    func unmarkRemoved(_ pair: AOHWorkspacePair) {
        guard entry == Entry(pair: pair, removed: true, confirmed: false) else { return }
        write(Entry(pair: pair, removed: false))
    }

    func clear() { defaults.removeObject(forKey: Self.key) }

    private func write(_ entry: Entry) {
        do {
            defaults.set(try JSONEncoder().encode(entry), forKey: Self.key)
        } catch {
            Self.logger.error("workspace memory not written")
        }
    }
}
