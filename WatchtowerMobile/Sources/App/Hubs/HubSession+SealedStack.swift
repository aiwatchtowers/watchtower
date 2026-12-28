import Foundation
import WatchtowerHostedRelay
@_spi(DemoTransport) import WatchtowerSync

/// The sealed stack a session is built on: replica, keys and the transport's seal, and the boot-time checks
/// around them. Split out of `HubSession.swift` to keep it under the file-length cap.
extension HubSession {

    /// The transport a route talks over.
    nonisolated static func transportKind(of route: HubRoute) -> TransportKind {
        route.cloudKitScope != nil ? .cloudKit : .relay
    }

    /// The replica keeps the hub's envelopes and opens them with the phone's key store; the outbox, the uploader
    /// and the link flow seal, and the feed opens, through one SecureTransport. Without device keys or a hub
    /// every seal throws keysUnavailable and the replica refuses every batch. F29: the seq ceiling persists in
    /// the replica; a wipe carries the old one over (`seqFloor`).
    static func sealedStack(
        transport: any CloudSyncTransport & Sendable,
        replicaPath: String,
        keys: PhoneKeys?,
        seqFloor: UInt64,
        observesSuspension: Bool,
        route: HubRoute?
    ) throws -> (store: ReplicaStore, secure: SecureTransport, keys: any SecureKeyProvider, hasDeviceKeys: Bool) {
        let wired = try deviceKeys(keys)
        let phoneKeys = wired?.keys ?? PhoneKeys.unlinked()
        // The key-less store is in memory: creating its throwaway identity touches no Keychain.
        let keyDeviceID = try wired?.deviceID ?? phoneKeys.store.identity().deviceID
        let store = try ReplicaStore(
            path: replicaPath,
            opener: EnvelopeReplicaOpener(hubID: phoneKeys.hubID, deviceID: keyDeviceID, keys: phoneKeys.store),
            observesSuspension: observesSuspension
        )
        // The tokens belong to one route's transport store (R12): a session on another route reads its own from the
        // start and sweeps what that full read did not return. A kill mid-move is healed here too.
        if let route, try store.adoptRoute(transportKind(of: route).rawValue) {
            logger.notice("the hub's route changed: the replica re-reads it")
        }
        try persistSeqFloor(seqFloor, in: store)
        let seq = SeqAllocator(
            load: { max(try store.envelopeSeqCeiling(), seqFloor) },
            store: { try store.setEnvelopeSeqCeiling($0) }
        )
        let keys = try PhoneKeyProvider(store: phoneKeys.store, hubID: phoneKeys.hubID, seq: seq)
        let secure = SecureTransport(inner: transport, keys: keys, rollback: store)
        return (store, secure, keys, wired != nil)
    }

    /// A route return onto a transport store whose cursor is above 0 reports no load by itself (board #1497): a
    /// pending sweep asks the relay transport for the whole data zone again, unless a load is already running.
    static func restartPendingLoad(_ transport: any CloudSyncTransport, _ store: ReplicaStore) throws {
        guard let relay = transport as? HostedRelayTransport, try store.sweepsAfterFullPull() else { return }
        try relay.restartDataLoadIfIdle()
    }

    /// Final review (Phone I-2, Desktop I-1): the floor a wipe carried over is stored in the new replica at
    /// once, not at its first seal, so a second wipe before any seal (Unlink, then a scan) carries it on
    /// instead of reading 0. An unreadable stored ceiling is replaced by the floor.
    static func persistSeqFloor(_ seqFloor: UInt64, in store: ReplicaStore) throws {
        guard seqFloor > 0 else { return }
        let stored: UInt64
        do {
            stored = try store.envelopeSeqCeiling()
        } catch ReplicaStoreError.unreadableSeqCeiling {
            stored = 0
        }
        if stored < seqFloor {
            try store.setEnvelopeSeqCeiling(seqFloor)
        }
    }

    /// Each session seals for, and opens with, its own hub's keys only (the demo runs its Macs on the demo
    /// pairing): another hub's keys throw. Returns whether the hub's link keys are stored; a hub without them
    /// has its transport store's queue wiped here, before anything could start its engine.
    static func ownHubLink(
        _ keys: PhoneKeys?, hubID: String, kind: SessionBackend, transportStore: TransportStore?
    ) throws -> HubLinkPresence {
        guard kind == .live else { return .present }
        if let keys, keys.hubID != hubID {
            throw HubSessionError.keysOfAnotherHub
        }
        let presence = linkPresence(keys)
        if presence == .absent {
            dropUnsentQueue(of: transportStore)
        }
        return presence
    }

    /// Whether `keys`' hub has its link keys stored; nil keys have none.
    static func linkPresence(_ keys: PhoneKeys?) -> HubLinkPresence {
        guard let keys else { return .absent }
        do {
            return try keys.store.hubSigningKey(keys.hubID) != nil ? .present : .absent
        } catch {
            logger.warning("hub link keys unreadable: \(String(describing: error), privacy: .public)")
            return .unknown
        }
    }

    /// Empties a key-less hub's transport store before anything could start
    /// its engine: nothing it holds may reach CloudKit.
    static func dropUnsentQueue(of transportStore: TransportStore?) {
        guard let transportStore else { return }
        do {
            try transportStore.wipe()
        } catch {
            logger.error("key-less hub's send queue not wiped: \(error.localizedDescription, privacy: .public)")
        }
    }

    /// `keys` when they can seal for their hub: the store holds a device id
    /// (read, never created: F14) and the hub id is a UUID.
    static func deviceKeys(_ keys: PhoneKeys?) throws -> (keys: PhoneKeys, deviceID: UUID)? {
        guard let keys, UUID(uuidString: keys.hubID) != nil, let deviceID = try keys.store.deviceID() else { return nil }
        return (keys, deviceID)
    }
}
