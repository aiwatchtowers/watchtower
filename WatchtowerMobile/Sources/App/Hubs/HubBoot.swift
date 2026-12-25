import Foundation
import os
import UIKit
import WatchtowerSync

/// Builds one hub's session on its own files (`HubPaths`). `row` is nil for
/// a hub that has no registry row yet (a link being made, an orphan being
/// cleared).
struct HubSessionFactory {
    let make: @MainActor (_ row: HubRow?, _ hubID: String, _ route: HubRoute, _ device: LinkedDevice?) throws -> HubSession
    /// A Relay link's pairing session for `hubID` (relay client Phase 3 Task 10): its transport reads and writes
    /// `pair/<slot>` on the relay store of the Mac `macDeviceID`. Unsupported unless the factory serves the relay.
    var makePairing: @MainActor (_ hubID: String, _ macDeviceID: String, _ slot: String) throws -> HubSession = { _, mac, _ in
        throw UnsupportedRouteError(route: .hostedRelay(macDeviceID: mac))
    }

    /// The transport of `hubID`'s other route, on that route's own store (relay client Phase 3 Task 12): the side
    /// mailbox reader's (`SideMailboxReader`). Unsupported unless the factory serves the route.
    var makeSide: @MainActor (_ hubID: String, _ route: HubRoute) throws -> SideTransport = { _, route in
        throw UnsupportedRouteError(route: route)
    }

    init(make: @escaping @MainActor (_ row: HubRow?, _ hubID: String, _ route: HubRoute, _ device: LinkedDevice?) throws -> HubSession) {
        self.make = make
    }

    /// The live app: the route's transport (`transports`: CloudKit, or the
    /// relay on the process's shared session) on the hub's own store for that
    /// route (`HubPaths.transportStorePath(_:route:)`, R12) and a session on
    /// the hub's replica and recordings folder, sharing
    /// the hold, with the battery counter and the boot's background work.
    /// The session seals and opens with `keys` (the Keychain) for its hub
    /// (mobile E2E); the transport store's folder and stash take class C
    /// (D8, `AppEnvironment.liveTransportStore`). `sleep` and `makeNetworkPath` are the sessions' own, for a test to set.
    static func live(
        paths: HubPaths,
        keys: any PhoneKeyStore,
        transports: TransportFactory = .cloudKit,
        sleep: @escaping @Sendable (Duration) async throws -> Void = { try await Task.sleep(for: $0) },
        makeNetworkPath: @escaping @Sendable () -> any NetworkPathReading = { SystemNetworkPath() }
    ) -> Self {
        let parts = LiveParts(paths: paths, keys: keys, transports: transports, sleep: sleep, makeNetworkPath: makeNetworkPath)
        var factory = Self { row, hubID, route, device in
            try session(hubID: hubID, route: route, link: row?.link, device: device, parts: parts) { store, energy in
                try transports.make(route, store, hubID, energy)
            }
        }
        factory.makePairing = { hubID, macDeviceID, slot in
            try session(
                hubID: hubID, route: .hostedRelay(macDeviceID: macDeviceID), link: nil, device: nil, parts: parts
            ) { store, energy in
                try transports.makePairing(macDeviceID, slot, store, energy)
            }
        }
        factory.makeSide = { hubID, route in
            // Refused before the route's store is opened, as a session's: no empty file for a route not served.
            guard transports.serves(route) else { throw UnsupportedRouteError(route: route) }
            let store = try AppEnvironment.liveTransportStore(path: paths.transportStorePath(hubID, route: route))
            do {
                return SideTransport(
                    transport: try transports.make(route, store, hubID, BatteryDiagnostics.shared.counter), store: store)
            } catch {
                try? store.close()
                throw error
            }
        }
        return factory
    }

    /// What every live session of the app is built with.
    private struct LiveParts {
        let paths: HubPaths
        let keys: any PhoneKeyStore
        let transports: TransportFactory
        let sleep: @Sendable (Duration) async throws -> Void
        let makeNetworkPath: @Sendable () -> any NetworkPathReading
    }

    /// One live session on `route`'s store, its transport from `transport`.
    @MainActor
    private static func session(
        hubID: String,
        route: HubRoute,
        link: LinkRecord?,
        device: LinkedDevice?,
        parts: LiveParts,
        transport makeTransport: (TransportStore, EnergyCounter?) throws -> any LiveTransport
    ) throws -> HubSession {
        let (paths, transports) = (parts.paths, parts.transports)
        try paths.prepare(hubID)
        let energy = BatteryDiagnostics.shared.counter
        let active = UIApplication.shared.applicationState == .active
        // Refused before the route's store is opened: no empty file for a route the factory cannot serve.
        guard transports.serves(route) else { throw UnsupportedRouteError(route: route) }
        let transportStore = try AppEnvironment.liveTransportStore(path: paths.transportStorePath(hubID, route: route))
        let transport = try makeTransport(transportStore, energy)
        return try HubSession(
            transport: transport,
            replicaPath: paths.replicaPath(hubID),
            backend: .live,
            transportStore: transportStore,
            hubID: hubID,
            linkedDevice: device,
            keys: PhoneKeys(store: parts.keys, hubID: hubID),
            recordingsDirectory: paths.recordingsDirectory(hubID),
            chatCopyPath: paths.chatCopyPath(hubID),
            hold: RecordingHold(directory: paths.holdDirectory) { paths.recordingsDirectory($0) },
            route: route,
            link: link,
            // The wake behind the work-alert subscription, which stays on the hub's CloudKit route on the relay too.
            pushWake: transports.isAvailable() ? transports.wake : nil,
            startsActive: active,
            uploadRetriesAllowed: active,
            replicaObservesSuspension: true,
            sleep: parts.sleep,
            energy: energy,
            startWork: BackgroundWork.starter(),
            makeNetworkPath: parts.makeNetworkPath
        )
    }
}

/// The launch steps before any session opens (multi-hub F2): an F1 phone's
/// single link moves into the registry layout once, and hub directories
/// left by a link that never completed are cleared.
enum HubBoot {
    nonisolated private static let logger = Logger(subsystem: "WatchtowerMobile", category: "HubBoot")

    /// The SQLite side files that travel with a database, moved before it.
    private static let sideSuffixes = ["-wal", "-shm", "-journal"]

    /// The F1 Workbench choices, global before F2 (`DeviceSettings` keys
    /// them per hub now).
    private static let legacyDeviceKeys = ["typingRequested", "startSessions"]

    /// Moves an F1 phone into the registry layout, once: with an empty
    /// registry and a saved link, the link's replica, transport store and
    /// audio move into the hub's directories, its Workbench choices into
    /// the hub's keys, and the link into the registry (active); then the
    /// legacy link keys go. A failed move throws before the registry is
    /// written, so the next launch tries again from the same state. With
    /// an empty registry, no link and a pending one (a kill mid-link), the
    /// same files move into the pending hub's directories, nothing else
    /// changes (#221). With neither, the legacy replica and transport
    /// store (an unlinked phone's) are deleted; the audio stays.
    /// `legacyTransportStorePath` is `AppEnvironment.liveTransportStorePath()`
    /// (#232's move out of the group has run, or failed and points there).
    static func migrateF1(
        store: LinkStore,
        registry: HubRegistry,
        paths: HubPaths,
        legacyGroupDirectory: URL,
        legacyTransportStorePath: String,
        legacyRecordings: URL,
        defaults: UserDefaults,
        now: Date,
        fileManager: FileManager = .default
    ) throws {
        guard try registry.hubIDs().isEmpty else {
            // A kill between an earlier run's registry write and its key
            // removal left the keys: the registry has the link.
            if store.legacyLink != nil || store.holdsUnreadableLink || store.legacyGrantMissingSince != nil {
                store.clearLegacyLink()
                logger.notice("legacy link keys left next to the registry: cleared")
            }
            return
        }
        let legacyReplica = legacyGroupDirectory.appendingPathComponent("replica.sqlite")
        let legacyTransport = URL(fileURLWithPath: legacyTransportStorePath)
        guard let link = store.legacyLink else {
            // A link saved but unreadable (a newer build's) is not "no link":
            // its replica may hold unsent recordings. Nothing is touched; a
            // build that reads it migrates it.
            guard !store.holdsUnreadableLink else {
                logger.fault("saved link unreadable: the F1 files are kept, nothing migrated")
                return
            }
            // A link a kill left waiting (#221): its transport store queues the
            // device record not sent yet, so the files move into the pending
            // hub's directories, where the resumed wait picks them up. F1's
            // link restarted the transport on the pending hub, whose start bound
            // the store to it, so the session's start keeps it; a store bound to
            // no hub (the single-hub build's) is wiped there, as anywhere.
            if let pendingHubID = store.pending?.link.hubID, HubPaths.isValidHubID(pendingHubID) {
                try moveF1Files(
                    to: pendingHubID, replica: legacyReplica, transport: legacyTransport,
                    recordings: legacyRecordings, paths: paths, fileManager: fileManager
                )
                logger.notice("F1 files moved to the pending link's hub")
                return
            }
            for database in [legacyReplica, legacyTransport] {
                try removeDatabase(database, fileManager: fileManager)
            }
            return
        }
        let hubID = link.hubID
        guard HubPaths.isValidHubID(hubID) else {
            // Never a Mac's: no path is built from it, nothing is touched.
            logger.fault("saved link's hub id is not a plain name: nothing migrated")
            return
        }
        try moveF1Files(
            to: hubID, replica: legacyReplica, transport: legacyTransport,
            recordings: legacyRecordings, paths: paths, fileManager: fileManager
        )
        for key in legacyDeviceKeys {
            let legacy = "device.\(key)"
            let own = "hub.\(hubID).device.\(key)"
            if defaults.object(forKey: own) == nil, let value = defaults.object(forKey: legacy) as? Bool {
                defaults.set(value, forKey: own)
            }
            defaults.removeObject(forKey: legacy)
        }
        try registry.upsert(link, now: now)
        try registry.setActive(hubID)
        try registry.setGrantMissingSince(store.legacyGrantMissingSince, for: hubID)
        store.clearLegacyLink()
        logger.notice("F1 link moved into the hub registry")
    }

    /// Hub directories with no registry row, other than `pendingHubID`'s
    /// (a link waiting for its grant), belong to a link that never
    /// completed: a session built on each (never started) hands its
    /// recordings to the hold, then its files are deleted. A hand-over that
    /// reports a problem keeps the hub's files for the next launch.
    @MainActor
    static func removeOrphans(
        registry: HubRegistry,
        paths: HubPaths,
        keeping pendingHubID: String?,
        factory: HubSessionFactory
    ) async throws {
        try await removeOrphans(registry: registry, paths: paths, keepingAll: Set([pendingHubID].compactMap { $0 }), factory: factory)
    }

    /// `removeOrphans(keeping:)` keeping every hub in `kept` (the pending link's and the confirmed Relay links').
    @MainActor
    static func removeOrphans(
        registry: HubRegistry,
        paths: HubPaths,
        keepingAll kept: Set<String>,
        factory: HubSessionFactory
    ) async throws {
        let linked = Set(try registry.hubIDs())
        for hubID in try paths.hubIDsOnDisk() where !linked.contains(hubID) && !kept.contains(hubID) {
            let session = try factory.make(nil, hubID, .cloudKit(.private), nil)
            // Stopped before its boot runs: no engine starts, no fetch.
            session.stop()
            await session.shutDown()
            let handover = await session.handOverRecordings(stoppedCapture: nil, keep: true)
            session.closeDatabases()
            if let problem = handover.problem {
                // Audio the hold could not take may still be in the hub's
                // folder: nothing is deleted, the next launch tries again.
                logger.error("orphan hub kept, recordings not handed over: \(problem, privacy: .public)")
                continue
            }
            try paths.removeHubFiles(hubID)
            logger.notice("removed the files of a link that never completed")
        }
    }

    // MARK: - Files

    /// The F1 replica, transport store and audio into `hubID`'s directories.
    private static func moveF1Files(
        to hubID: String,
        replica: URL,
        transport: URL,
        recordings: URL,
        paths: HubPaths,
        fileManager: FileManager
    ) throws {
        try paths.prepare(hubID)
        try moveDatabase(replica, to: URL(fileURLWithPath: paths.replicaPath(hubID)), fileManager: fileManager)
        try moveDatabase(transport, to: URL(fileURLWithPath: paths.transportStorePath(hubID)), fileManager: fileManager)
        try moveAudio(from: recordings, to: paths.recordingsDirectory(hubID), fileManager: fileManager)
    }

    /// Moves a SQLite database and its side files: the side files first and
    /// the database last, so a database at `target` means the move is done.
    /// A missing file is skipped; a side file already at `target` (an
    /// earlier attempt's) is replaced by the live one.
    private static func moveDatabase(_ source: URL, to target: URL, fileManager: FileManager) throws {
        for suffix in sideSuffixes {
            let from = URL(fileURLWithPath: source.path + suffix)
            guard fileManager.fileExists(atPath: from.path) else { continue }
            let to = URL(fileURLWithPath: target.path + suffix)
            if fileManager.fileExists(atPath: to.path) {
                try fileManager.removeItem(at: to)
            }
            try fileManager.moveItem(at: from, to: to)
        }
        guard fileManager.fileExists(atPath: source.path) else { return }
        try fileManager.moveItem(at: source, to: target)
    }

    private static func removeDatabase(_ database: URL, fileManager: FileManager) throws {
        for path in [database.path] + sideSuffixes.map({ database.path + $0 }) where fileManager.fileExists(atPath: path) {
            try fileManager.removeItem(atPath: path)
        }
    }

    /// Every non-hidden regular file of `source` (the hold and `hubs` are
    /// folders and stay). A name already taken in `target` keeps its source.
    private static func moveAudio(from source: URL, to target: URL, fileManager: FileManager) throws {
        guard fileManager.fileExists(atPath: source.path) else { return }
        let files = try fileManager.contentsOfDirectory(
            at: source,
            includingPropertiesForKeys: [.isRegularFileKey],
            options: [.skipsHiddenFiles]
        )
        for file in files where try file.resourceValues(forKeys: [.isRegularFileKey]).isRegularFile == true {
            let destination = target.appendingPathComponent(file.lastPathComponent)
            guard !fileManager.fileExists(atPath: destination.path) else {
                logger.warning("recording \(file.lastPathComponent, privacy: .public) already in the hub's folder: kept in place")
                continue
            }
            try fileManager.moveItem(at: file, to: destination)
        }
    }
}
