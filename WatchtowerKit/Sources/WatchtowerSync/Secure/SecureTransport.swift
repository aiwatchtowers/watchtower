import CryptoKit
import Foundation
import os

/// Seals what its role sends; opens what its role receives in RelayZone; DataZone reads pass through (the
/// replica opens on read). Record naming: `heartbeat` stays `heartbeat`; `device_grant-<id>` → `keybox-<id>`;
/// `hello-<id>` stays; signals keep their name; everything else → `KeyDerivation.recordName(K_meta, zone, kind, id)`
/// with `kind`/`id` the plain name split at its first `-` (`target-7` → `target`, `7`), so a plain name alone
/// (a delete) maps to the same wire name as the record it names.
///
/// Inner frame: `kind` = the plain `CloudRecord.kind`, `id` = the plain record name, plus the notify level and the
/// asset descriptor; the wire record keeps only `modifiedAt` and the asset file in the clear (F28: no notify level).
///
/// F1: also `CompactingTransport` and `SweepingTransport`, so the hydrator (`ReplicaHydrator`), `RelayFeed` and the
/// hub's `sweepBuffer` keep reaching the buffer through their casts.
///
/// Relay reads (`changes(in: .relay)`): the hub passes `.hello` through sealed (F4) with kind `hello`, opens
/// `.relayToHub` from a sender with an accepted epoch, and opens its own `.relayToPhone` echoes (F2); the phone opens
/// `.relayToPhone` under its own key and its own `.relayToHub` records. Everything else is dropped and reported
/// once per wire name through `onRejected`. Every opened record passes the rollback guard keyed by (wire name,
/// sender) (F3); signals (DataZone only) are refused here. A locked keychain makes `changes` throw
/// `SecureTransportError.keysUnavailable` so the consumer keeps its token and replays (Review Focus 1). `deletedRecordNames` are passed through as wire names.
public actor SecureTransport: CloudSyncTransport, CompactingTransport, SweepingTransport {
    private static let hubRelayKinds: Set<String> = [
        RelayRecordKind.action.rawValue, RelayRecordKind.recordingUpload.rawValue,
        RelayRecordKind.chatAttachment.rawValue, RelayRecordKind.workbenchUpload.rawValue,
        RelayRecordKind.device.rawValue
    ]
    /// The phone also seals and opens `control` (both directions); the Swift hub keeps dropping it as `unknownKind`.
    private static let phoneRelayKinds = hubRelayKinds.union([RelayRecordKind.control.rawValue])
    /// Kinds the phone opens only from the hub (`.relayToPhone`) and never seals: the hub's heartbeat copy (#2771).
    private static let phoneInboundKinds: Set<String> = [RelayRecordKind.heartbeat.rawValue]
    /// The reason of a hub heartbeat copy dropped because its epoch's keybox has not come yet (#2771).
    static let heartbeatCopyPendingReason = "heartbeatCopyEpochPending"
    private static let signalPrefix = "\(WireKind.signal)-"
    private static let keyboxPrefix = "keybox-"
    private static let grantPrefix = "\(SliceKind.deviceGrant.rawValue)-"
    private static let helloPrefix = "\(RelayRecordKind.hello.rawValue)-"
    private static let rolledBackReason = "rolledBack"
    /// The reason of a relay record sealed in an epoch whose keys this phone will never hold (`epochKeysGone`).
    static let epochGoneReason = "epochGone"
    /// How long the phone's relay feed replays a batch held by an epoch above its newest (`epochKeysPending`), from
    /// the first sighting (`relay_wait_since` in replica meta), before it parks (relay client Phase 5, F15/F26).
    public static let keyboxWaitCap: TimeInterval = 3600

    /// Internal only for `SecureTransport+Conditional.swift`; nothing else writes past the sealing layer.
    let inner: any CloudSyncTransport & Sendable
    /// Internal only for `SecureTransport+Conditional.swift`.
    let keys: any SecureKeyProvider
    private let rollback: any RollbackGuard
    private let names: (any WireNameIndex)?
    private let onRejected: (@Sendable (_ wireName: String, _ reason: String) -> Void)?
    /// Wire → plain names this process sealed or opened.
    private var knownNames: [String: String] = [:]
    /// "<wire name>|<reason>" already reported: another phone's records come back on every full read.
    private var reported: Set<String> = []
    /// The check behind `waitsForKeybox`, read without a hop to this actor.
    private static let alwaysWaits: @Sendable () -> Bool = { true }
    private let waitsForKeyboxCheck = OSAllocatedUnfairLock<@Sendable () -> Bool>(initialState: alwaysWaits)
    private let logger = Logger(subsystem: "WatchtowerKit", category: "SecureTransport")

    public init(
        inner: any CloudSyncTransport & Sendable,
        keys: any SecureKeyProvider,
        rollback: any RollbackGuard,
        names: (any WireNameIndex)? = nil,
        onRejected: (@Sendable (_ wireName: String, _ reason: String) -> Void)? = nil
    ) {
        self.inner = inner
        self.keys = keys
        self.rollback = rollback
        self.names = names
        self.onRejected = onRejected
    }

    /// Whether this phone has a source for the keybox a pending epoch waits for (relay client Phase 5). true by
    /// default; the session sets it (Task 13): false while the relay refuses this phone or the Mac moved, when the
    /// feed stops at a pending record at once, silently, instead of waiting. Nonisolated: the feed reads it with no
    /// suspension, so nothing can interleave between this read and the feed's park.
    nonisolated public var waitsForKeybox: @Sendable () -> Bool {
        waitsForKeyboxCheck.withLock { $0 }
    }

    /// Sets the keybox-source check (`waitsForKeybox`).
    nonisolated public func setWaitsForKeybox(_ check: @escaping @Sendable () -> Bool) {
        waitsForKeyboxCheck.withLock { $0 = check }
    }

    // MARK: - Naming

    nonisolated public func wireName(for record: CloudRecord) throws -> String {
        record.kind == WireKind.signal ? record.recordName : try wireName(plain: record.recordName, zone: record.zone)
    }

    /// The epoch this side seals under now (the phone: its newest keybox's).
    nonisolated public func currentEpoch() throws -> UInt32 {
        try keys.currentEpoch()
    }

    nonisolated public func wireName(plain: String, zone: CloudZoneID) throws -> String {
        if plain.hasPrefix(Self.signalPrefix) { return plain }
        switch zone {
        case .data:
            if plain == HeartbeatPayload.recordName { return plain }
            if plain.hasPrefix(Self.grantPrefix) {
                return Keybox.recordName(deviceID: Self.canonicalDeviceID(String(plain.dropFirst(Self.grantPrefix.count))))
            }
        case .relay:
            if plain.hasPrefix(Self.helloPrefix) { return plain }
        }
        let parts = Self.namingParts(plain)
        return KeyDerivation.recordName(metaKey: try keys.metaKey(), zone: zone, kind: parts.kind, id: parts.id)
    }

    /// The plain name of a sealed record (the rejected-record callback, Task 11): `names` first (persisted, F19),
    /// then the key-free names, then the records sealed or opened in this process.
    public func plainName(forWire wireName: String) -> String? {
        if let persisted = names?.plainName(forWire: wireName) { return persisted }
        if wireName == HeartbeatPayload.recordName || wireName.hasPrefix(Self.signalPrefix)
            || wireName.hasPrefix(Self.helloPrefix) {
            return wireName
        }
        if wireName.hasPrefix(Self.keyboxPrefix) {
            return Self.grantPrefix + wireName.dropFirst(Self.keyboxPrefix.count)
        }
        return knownNames[wireName]
    }

    /// The wire name of the hub's heartbeat copy in this phone's mailbox (#2771): one record per link, named as any
    /// relay record (plain `heartbeat` → kind `heartbeat`, id `""`) under the link's meta key, so it is recognised
    /// without opening. nil when the meta key is unavailable (keys locked, no link): then nothing is recognised and
    /// the record takes the normal path. The provider's other errors propagate. Derived on each call, never cached:
    /// only exception paths ask, and a cache would keep key-derived state past the key store's lock wipe.
    public func heartbeatCopyWireName() throws -> String? {
        let metaKey: SymmetricKey
        do { metaKey = try keys.metaKey() } catch SecureTransportError.keysUnavailable, KeyStoreError.locked {
            return nil
        }
        return KeyDerivation.recordName(metaKey: metaKey, zone: .relay, kind: RelayRecordKind.heartbeat.rawValue, id: "")
    }

    /// Whether `record` is the hub's heartbeat copy, by wire name (never by the outer kind, always `wt`).
    private func isHeartbeatCopy(_ record: CloudRecord) throws -> Bool {
        guard case .phone = keys.role else { return false }
        return try record.recordName == heartbeatCopyWireName()
    }

    private static func namingParts(_ plain: String) -> (kind: String, id: String) {
        guard let dash = plain.firstIndex(of: "-") else { return (plain, "") }
        return (String(plain[..<dash]), String(plain[plain.index(after: dash)...]))
    }

    /// F30: a device id is emitted as `uuidString`; a non-UUID id is left as it is.
    private static func canonicalDeviceID(_ raw: String) -> String {
        UUID(uuidString: raw)?.uuidString ?? raw
    }

    // MARK: - Sealing

    /// Plain → sealed wire record (kind "wt", payload = envelope, asset descriptor inside the frame).
    public func seal(_ record: CloudRecord) throws -> CloudRecord {
        let wire = try wireName(for: record)
        let context = EnvelopeContext(zone: record.zone, wireName: wire)
        let frame = InnerFrame(
            kind: record.kind, id: record.recordName, notifyLevel: record.notifyLevel, asset: record.asset,
            payload: record.payload)
        let envelope: Data
        switch keys.role {
        case .hub(let hubID):
            envelope = try sealAsHub(record, frame: frame, context: context, hubID: hubID)
        case let .phone(hubID, deviceID):
            envelope = try sealAsPhone(record, frame: frame, context: context, hubID: hubID, deviceID: deviceID)
        }
        knownNames[wire] = record.recordName
        return CloudRecord(
            recordName: wire, zone: record.zone, kind: WireKind.envelope, modifiedAt: record.modifiedAt,
            payload: envelope, notifyLevel: nil, assetFileURL: record.assetFileURL)
    }

    /// Opens a keybox envelope taken from a control (`transport_switched`'s `keybox`, relay client Phase 3) as the
    /// replica opens the data zone's: under its wire name `keybox-<DEVICE_ID>` on the data lane, signed by `hub_sig`
    /// and sealed to one of this phone's keys (`keyboxRecipients`: the offered ephemeral key, the current one, then
    /// `dev_kx`). Phone only, for this phone's own device id. A locked keychain throws `keysUnavailable`; no
    /// candidate opening it is the envelope's `authenticationFailed`. The envelope and the keys it carries are
    /// secrets: never logged.
    public func openKeybox(sealed: Data, deviceID: UUID) throws -> Keybox {
        guard case let .phone(hubID, own) = keys.role, own == deviceID else { throw SecureTransportError.wrongRole }
        let header = try Envelope.parse(sealed).header
        guard header.hubID == hubID else { throw EnvelopeError.wrongHub }
        guard header.senderID == hubID else { throw EnvelopeError.wrongSender }
        guard header.envelopeClass == .keybox else { throw EnvelopeError.wrongClass(header.envelopeClass) }
        let context = EnvelopeContext(zone: .data, wireName: Keybox.recordName(deviceID: deviceID.uuidString))
        let recipients: [Curve25519.KeyAgreement.PrivateKey]
        let verifier: Curve25519.Signing.PublicKey
        do {
            recipients = try keys.keyboxRecipients()
            verifier = try keys.hubSigningPublicKey()
        } catch KeyStoreError.locked {
            throw SecureTransportError.keysUnavailable
        }
        let frame = try SealedBox.open(
            sealed, envelopeClass: .keybox, recipients: recipients,
            info: SealedBox.keyboxInfo(hubID: hubID, deviceID: deviceID), context: context, verifier: verifier
        ).frame
        do { return try RelayCoder.makeDecoder().decode(Keybox.self, from: frame.payload) } catch {
            throw EnvelopeError.frameMalformed
        }
    }

    private func sealAsHub(_ record: CloudRecord, frame: InnerFrame, context: EnvelopeContext, hubID: UUID) throws -> Data {
        let epoch = try keys.currentEpoch()
        switch record.zone {
        case .data:
            if record.kind == SliceKind.deviceGrant.rawValue {
                let rawID = String(record.recordName.dropFirst(Self.grantPrefix.count))
                guard record.recordName.hasPrefix(Self.grantPrefix), let deviceID = UUID(uuidString: rawID),
                      let recipient = try keys.keyboxRecipient(deviceID: deviceID)
                else { throw SecureTransportError.noKeyboxRecipient(record.recordName) }
                return try SealedBox.seal(
                    frame, envelopeClass: .keybox, to: recipient, info: SealedBox.keyboxInfo(hubID: hubID, deviceID: deviceID),
                    hubID: hubID, senderID: hubID, epoch: epoch, seq: try keys.nextSeq(), context: context,
                    signer: try keys.hubSigner())
            }
            guard SliceKind(rawValue: record.kind) != nil else { throw SecureTransportError.unknownKind(record.kind) }
            let isAlert = record.kind == SliceKind.askAlert.rawValue
            return try EnvelopeSealer.sealSymmetric(
                frame, envelopeClass: isAlert ? .alert : .data,
                key: try isAlert ? keys.alertKey(epoch: epoch) : keys.dataKey(epoch: epoch),
                hubID: hubID, senderID: hubID, epoch: epoch, seq: try keys.nextSeq(), context: context,
                signer: try keys.hubSigner())
        case .relay:
            guard Self.hubRelayKinds.contains(record.kind) else { throw SecureTransportError.unknownKind(record.kind) }
            let recipient = try echoRecipient(record, hubID: hubID)
            return try EnvelopeSealer.sealSymmetric(
                frame, envelopeClass: .relayToPhone, key: try keys.relayKey(.hubToPhone, deviceID: recipient, epoch: epoch),
                hubID: hubID, senderID: hubID, epoch: epoch, seq: try keys.nextSeq(), context: context, signer: nil)
        }
    }

    /// F16: the authenticated sender of the record being answered; else the payload's `device_id`. The sealed info
    /// of the hub's own opened echo names the hub, so that one falls back to the payload too.
    private func echoRecipient(_ record: CloudRecord, hubID: UUID) throws -> UUID {
        if let sender = record.sealed?.senderID, sender != hubID { return sender }
        let object = try? JSONSerialization.jsonObject(with: record.payload) as? [String: Any]
        guard let raw = object?["device_id"] as? String, let deviceID = UUID(uuidString: raw) else {
            throw SecureTransportError.noRelayRecipient(record.recordName)
        }
        return deviceID
    }

    private func sealAsPhone(
        _ record: CloudRecord, frame: InnerFrame, context: EnvelopeContext, hubID: UUID, deviceID: UUID
    ) throws -> Data {
        guard record.zone == .relay else { throw SecureTransportError.wrongRole }
        let epoch = try keys.currentEpoch()
        if record.kind == RelayRecordKind.hello.rawValue {
            return try SealedBox.seal(
                frame, envelopeClass: .hello, to: try keys.hubAgreementPublicKey(),
                info: SealedBox.helloInfo(hubID: hubID, linkNonce: try keys.linkNonce()),
                hubID: hubID, senderID: deviceID, epoch: epoch, seq: try keys.nextSeq(), context: context,
                signer: try keys.deviceSigner())
        }
        guard Self.phoneRelayKinds.contains(record.kind) else { throw SecureTransportError.unknownKind(record.kind) }
        return try EnvelopeSealer.sealSymmetric(
            frame, envelopeClass: .relayToHub, key: try keys.relayKey(.phoneToHub, deviceID: deviceID, epoch: epoch),
            hubID: hubID, senderID: deviceID, epoch: epoch, seq: try keys.nextSeq(), context: context, signer: nil)
    }

    /// Sim rule 14: this phone's own stored p2h envelope, opened with its relay key at the envelope's epoch (the
    /// link's rule: that epoch's stored pair, else the static key) and sealed again under the current epoch's key
    /// with a fresh envelope seq, under the same wire name; the plain frame (an action's `action_seq` with it) is
    /// unchanged. nil when it does not open as this phone's own relay record, or its epoch's keys are gone for good
    /// (`epochKeysGone`, F7: the row is Not delivered). A locked keychain throws `keysUnavailable`.
    func reseal(ownEnvelope envelope: Data, wireName: String, modifiedAt: Date) throws -> CloudRecord? {
        guard case let .phone(hubID, deviceID) = keys.role else { throw SecureTransportError.wrongRole }
        do {
            guard let header = try? Envelope.parse(envelope).header, header.hubID == hubID, header.senderID == deviceID,
                  header.envelopeClass == .relayToHub
            else { return nil }
            let key = try keys.relayKey(.phoneToHub, deviceID: deviceID, epoch: header.epoch)
            let frame: InnerFrame
            do {
                frame = try EnvelopeSealer.openSymmetric(
                    envelope, accepting: [.relayToHub], context: EnvelopeContext(zone: .relay, wireName: wireName),
                    verifier: nil) { _ in key }.frame
            } catch is EnvelopeError {
                return nil
            }
            guard Self.phoneRelayKinds.contains(frame.kind), try self.wireName(plain: frame.id, zone: .relay) == wireName
            else { return nil }
            return try seal(CloudRecord(
                recordName: frame.id, zone: .relay, kind: frame.kind, modifiedAt: modifiedAt, payload: frame.payload,
                notifyLevel: frame.notifyLevel, asset: frame.asset))
        } catch KeyStoreError.locked {
            throw SecureTransportError.keysUnavailable
        } catch SecureTransportError.epochKeysGone {
            return nil
        }
    }

    // MARK: - CloudSyncTransport

    /// Sends already-sealed wire records unchanged (stored envelopes: outbox rows, uploads; Review Focus 2).
    public func saveSealed(_ records: [CloudRecord]) async throws {
        try await inner.save(records)
    }

    /// Seals every record (signals pass through unsealed, F12), then sends them in order.
    public func save(_ records: [CloudRecord]) async throws {
        let wire = try records.map { $0.kind == WireKind.signal ? $0 : try seal($0) }
        try await inner.save(wire)
    }

    /// Plain names → wire names.
    public func delete(recordNames: [String], in zone: CloudZoneID) async throws {
        let wire = try recordNames.map { try wireName(plain: $0, zone: zone) }
        try await inner.delete(recordNames: wire, in: zone)
    }

    /// A relay record in an epoch above the phone's newest (`epochKeysPending`) throws `keysUnavailable` here, as a
    /// lock does: the consumer keeps its token and replays. The phone's feed reads through `relayChanges`, which
    /// tells the two apart.
    public func changes(in zone: CloudZoneID, since token: CloudChangeToken?) async throws -> CloudChangeBatch {
        guard zone == .relay else { return filterDataSignals(try await inner.changes(in: zone, since: token)) }
        do {
            return try await relayChanges(since: token).batch
        } catch SecureTransportError.epochKeysPending {
            throw SecureTransportError.keysUnavailable
        }
    }

    /// The relay read with what the feed needs beyond the batch: `epochGone` counts the hub's records dropped because
    /// their epoch's keys are gone for good (the feed queues the unechoed actions again once for them). Throws
    /// `epochKeysPending` for a record whose epoch's keybox has not come yet, `keysUnavailable` for a lock.
    /// The hub's heartbeat copy (#2771) is replaceable, so it never holds the mailbox: in a pending epoch it is
    /// dropped and reported instead of throwing, and in a gone epoch it is not counted in `epochGone`.
    func relayChanges(since token: CloudChangeToken?) async throws -> (batch: CloudChangeBatch, epochGone: Int) {
        let batch = try await inner.changes(in: .relay, since: token)
        var changed: [CloudRecord] = []
        var gone = 0
        for record in batch.changed {
            let outcome: OpenOutcome
            do { outcome = try open(record) } catch SecureTransportError.epochKeysPending {
                guard try isHeartbeatCopy(record) else { throw SecureTransportError.epochKeysPending }
                report(record.recordName, reason: Self.heartbeatCopyPendingReason)
                continue
            }
            switch outcome {
            case .opened(let plain): changed.append(plain)
            case .unopenable(let reason):
                // Only the hub's records ask for a resend: the phone's own reflecting back carry nothing it lacks.
                if reason == Self.epochGoneReason,
                   (try? Envelope.parse(record.payload).header.envelopeClass) == .relayToPhone,
                   try !isHeartbeatCopy(record) { gone += 1 }
                report(record.recordName, reason: reason)
            case .rolledBack: break
            }
        }
        return (CloudChangeBatch(changed: changed, deletedRecordNames: batch.deletedRecordNames, newToken: batch.newToken), gone)
    }

    /// The hub's heartbeat copy among the relay changes since `token`, opened alone (#2771): the feed's mid-pull peek.
    /// Nothing else is opened and no token moves. nil when the meta key is unavailable, no copy is buffered, or the
    /// copy does not open (a gone epoch, an older version the rollback guard refuses); throws what opening throws
    /// (`keysUnavailable`, `epochKeysPending`). Reports nothing through `onRejected`: the fetch end reports the copy.
    func heartbeatCopy(since token: CloudChangeToken?) async throws -> CloudRecord? {
        guard case .phone = keys.role, let name = try heartbeatCopyWireName() else { return nil }
        let batch = try await inner.changes(in: .relay, since: token)
        guard let record = batch.changed.last(where: { $0.recordName == name }),
              case .opened(let plain) = try open(record),
              plain.kind == RelayRecordKind.heartbeat.rawValue else { return nil }
        return plain
    }

    /// DataZone envelopes pass through untouched (the replica verifies and opens them). A plaintext `sig` record
    /// passes only in the signal shape (F12): a `sig-` name and an empty payload; anything else is dropped and
    /// reported as `malformedSignal`, never handed to the consumer.
    private func filterDataSignals(_ batch: CloudChangeBatch) -> CloudChangeBatch {
        let changed = batch.changed.filter { record in
            guard record.kind == WireKind.signal else { return true }
            guard record.recordName.hasPrefix(Self.signalPrefix), record.payload.isEmpty else {
                report(record.recordName, reason: "malformedSignal")
                return false
            }
            return true
        }
        return CloudChangeBatch(changed: changed, deletedRecordNames: batch.deletedRecordNames, newToken: batch.newToken)
    }

    /// F1: forwards when `inner` conforms to `CompactingTransport`; otherwise a no-op (the cast a consumer used to
    /// skip, so nothing changes for an inner transport that buffers nothing).
    public func compact(in zone: CloudZoneID, keepSince token: CloudChangeToken) async throws {
        guard let compacting = inner as? any CompactingTransport else { return }
        try await compacting.compact(in: zone, keepSince: token)
    }

    /// F1: forwards when `inner` conforms to `SweepingTransport`; otherwise a no-op returning 0.
    @discardableResult
    public func sweepEvents(in zone: CloudZoneID, olderThan cutoff: Date, upTo token: CloudChangeToken) async throws -> Int {
        guard let sweeping = inner as? any SweepingTransport else { return 0 }
        return try await sweeping.sweepEvents(in: zone, olderThan: cutoff, upTo: token)
    }

    // MARK: - Hub relay hygiene (F2)

    /// The full-scan view of RelayZone: the opened records (`changes` semantics, own h2p echoes included) plus every
    /// record nobody here can open or the rollback guard refuses, by wire name, plaintext `modifiedAt` and reason.
    /// Reports nothing through `onRejected`.
    /// A record whose epoch's keybox has not come yet (the phone) is in neither list, only counted in `pending`: it is
    /// neither handled nor deleted, and the records around it are read (the plan's pending row: the side reader holds
    /// nothing back and drops nothing). A locked keychain still throws `keysUnavailable` for the whole scan.
    /// The phone's copy of the hub's heartbeat (#2771) that does not open is in neither list nor `pending`: the hub
    /// owns and overwrites it, so it neither holds a drain nor is aged out here.
    public func relayHygieneScan() async throws -> (opened: [CloudRecord], unopenable: [UnopenableRecord], pending: Int) {
        let batch = try await inner.changes(in: .relay, since: nil)
        var opened: [CloudRecord] = []
        var unopenable: [UnopenableRecord] = []
        var pending = 0
        for record in batch.changed {
            let outcome: OpenOutcome
            do { outcome = try open(record) } catch SecureTransportError.epochKeysPending {
                if try !isHeartbeatCopy(record) { pending += 1 }
                continue
            }
            switch outcome {
            case .opened(let plain): opened.append(plain)
            case .unopenable(let reason):
                guard try !isHeartbeatCopy(record) else { continue }
                unopenable.append(UnopenableRecord(
                    wireName: record.recordName, modifiedAt: record.modifiedAt, reason: reason,
                    origin: record.origin))
            case .rolledBack:
                // The server holds an older version than one already seen: hygiene must still be able to age it out.
                guard try !isHeartbeatCopy(record) else { continue }
                unopenable.append(UnopenableRecord(
                    wireName: record.recordName, modifiedAt: record.modifiedAt, reason: Self.rolledBackReason,
                    origin: record.origin))
            }
        }
        return (opened, unopenable, pending)
    }

    /// Deletes by wire name (records that never opened have no plain name).
    public func deleteWire(wireNames: [String], in zone: CloudZoneID) async throws {
        try await inner.delete(recordNames: wireNames, in: zone)
    }

    // MARK: - Opening

    enum OpenOutcome {
        case opened(CloudRecord)
        case unopenable(String)
        case rolledBack
    }

    /// Throws only `keysUnavailable` (a locked keychain), `epochKeysPending` (the phone: an epoch above its newest,
    /// whose keybox may yet come) and the provider's or the guard's other errors unchanged; everything about the
    /// record itself is an `.unopenable` outcome, `epochGone` included (the phone: an epoch it will never hold).
    func open(_ record: CloudRecord) throws -> OpenOutcome {
        // Signals live in DataZone only (D14), which passes through untouched; a "sig" record in RelayZone is
        // unauthenticated plaintext anyone could write, so it is never handed over.
        if record.kind == WireKind.signal { return .unopenable("signalInRelayZone") }
        do {
            return try openRelay(record)
        } catch KeyStoreError.locked {
            throw SecureTransportError.keysUnavailable
        }
    }

    private func openRelay(_ record: CloudRecord) throws -> OpenOutcome {
        let header: EnvelopeHeader
        do { header = try Envelope.parse(record.payload).header } catch let error as EnvelopeError {
            return .unopenable(Self.code(error))
        }
        guard header.hubID == keys.role.hubID else { return .unopenable("wrongHub") }
        let decrypted: Decrypted
        do {
            decrypted = try decrypt(record, header: header)
        } catch let error as EnvelopeError {
            // Wrong key, moved record, flipped bit, malformed frame: the record's fault, never the keychain's.
            return .unopenable(Self.code(error))
        } catch SecureTransportError.epochKeysGone {
            // The phone: an epoch it will never hold keys for (retired, or never sent to it). A hub never throws it.
            guard case .phone = keys.role else { throw SecureTransportError.epochKeysGone }
            return .unopenable(Self.epochGoneReason)
        }
        switch decrypted {
        case .passThrough(let sealed): return .opened(sealed)
        case .refused(let reason): return .unopenable(reason)
        case let .frame(opened, frame): return try accept(record, header: opened, frame: frame)
        }
    }

    private enum Decrypted {
        case frame(EnvelopeHeader, InnerFrame)
        case passThrough(CloudRecord)
        case refused(String)
    }

    /// Picks the key by role and class. Throws `EnvelopeError` for an envelope that does not open.
    private func decrypt(_ record: CloudRecord, header: EnvelopeHeader) throws -> Decrypted {
        let context = EnvelopeContext(zone: .relay, wireName: record.recordName)
        let opened: (header: EnvelopeHeader, frame: InnerFrame)?
        switch (keys.role, header.envelopeClass) {
        case (.hub, .hello):
            // F4: the hub cannot know which kept code's nonce the HPKE info uses; handleHello tries each.
            guard record.recordName.hasPrefix(Self.helloPrefix) else { return .refused("helloName") }
            return .passThrough(CloudRecord(
                recordName: record.recordName, zone: .relay, kind: RelayRecordKind.hello.rawValue,
                modifiedAt: record.modifiedAt, payload: record.payload, assetFileURL: record.assetFileURL,
                origin: record.origin, recordSeq: record.recordSeq))
        case (.hub, .relayToHub):
            opened = try openSymmetric(record, header: header, context: context, direction: .phoneToHub, device: header.senderID)
        case let (.hub(hubID), .relayToPhone):
            guard header.senderID == hubID else { return .refused("wrongSender") }
            opened = try openOwnEcho(record, header: header, context: context)
        case let (.phone(hubID, deviceID), .relayToPhone):
            guard header.senderID == hubID else { return .refused("wrongSender") }
            do {
                opened = try openSymmetric(record, header: header, context: context, direction: .hubToPhone, device: deviceID)
            } catch let error where Self.triesStatic(error) {
                guard let notice = try openStaticHubOnRelay(record, header: header, context: context, device: deviceID) else {
                    throw error
                }
                opened = notice
            }
        case let (.phone(_, deviceID), .relayToHub):
            guard header.senderID == deviceID else { return .refused("notForThisDevice") }
            opened = try openSymmetric(record, header: header, context: context, direction: .phoneToHub, device: deviceID)
        default:
            return .refused("class\(header.envelopeClass.rawValue)")
        }
        guard let opened else { return .refused("noRelayKey") }
        return .frame(opened.header, opened.frame)
    }

    /// Kind, name binding and the rollback guard for an opened relay frame.
    private func accept(_ record: CloudRecord, header: EnvelopeHeader, frame: InnerFrame) throws -> OpenOutcome {
        let kinds: Set<String>
        switch keys.role {
        case .hub: kinds = Self.hubRelayKinds
        case .phone:
            // A hub → phone-only kind sealed phone → hub (by this phone's key) is no kind this phone accepts.
            kinds = header.envelopeClass == .relayToPhone ? Self.phoneRelayKinds.union(Self.phoneInboundKinds)
                : Self.phoneRelayKinds
        }
        guard kinds.contains(frame.kind) else { return .unopenable("unknownKind") }
        // The AAD binds the wire name; this binds the frame's plain name to it, so a sender cannot file a
        // record under another record's plain name.
        guard try wireName(plain: frame.id, zone: .relay) == record.recordName else { return .unopenable("nameMismatch") }
        switch try rollback.check(wireName: record.recordName, senderID: header.senderID, epoch: header.epoch, seq: header.seq) {
        case .older:
            logger.notice("ignored an older version of relay record \(record.recordName, privacy: .public)")
            return .rolledBack
        case .newer:
            try rollback.record(wireName: record.recordName, senderID: header.senderID, epoch: header.epoch, seq: header.seq)
        case .same:
            break
        }
        knownNames[record.recordName] = frame.id
        return .opened(CloudRecord(
            recordName: frame.id, zone: .relay, kind: frame.kind, modifiedAt: record.modifiedAt, payload: frame.payload,
            notifyLevel: frame.notifyLevel, assetFileURL: record.assetFileURL,
            origin: record.origin,
            asset: frame.asset,
            sealed: SealedInfo(
                wireName: record.recordName, senderID: header.senderID, epoch: header.epoch, seq: header.seq,
                envelopeClass: header.envelopeClass),
            recordSeq: record.recordSeq))
    }

    /// nil when this side holds no relay key for the device at that epoch (unknown sender, epoch outside D10).
    /// An envelope that fails to open throws its `EnvelopeError`; the provider's errors propagate unchanged.
    private func openSymmetric(
        _ record: CloudRecord, header: EnvelopeHeader, context: EnvelopeContext, direction: RelayDirection, device: UUID
    ) throws -> (header: EnvelopeHeader, frame: InnerFrame)? {
        guard try keys.acceptsRelayEpoch(header.epoch, deviceID: device) else { return nil }
        let key = try keys.relayKey(direction, deviceID: device, epoch: header.epoch)
        return try EnvelopeSealer.openSymmetric(
            record.payload, accepting: [header.envelopeClass], context: context, verifier: nil) { _ in key }
    }

    /// The one exception to the phone's key rule (relay client Phase 5, "The scheme"): when no key of the rule opens
    /// an h2p record (a wrong key, an epoch whose keys are gone or still pending), the static key is tried, and what
    /// it opens is taken only if it is a `hub_on_relay` control. The hub clears a leaving phone's relay keys before it
    /// writes that notice, so it is sealed static; anything else opened that way stays unopenable, so an old `dev_kx`
    /// alone can at worst push the phone off the relay, visibly, and never forge an echo.
    private static func triesStatic(_ error: any Error) -> Bool {
        switch error {
        case EnvelopeError.authenticationFailed, SecureTransportError.epochKeysGone, SecureTransportError.epochKeysPending:
            return true
        default:
            return false
        }
    }

    /// nil when the static key does not open it or it is not a `hub_on_relay` control.
    private func openStaticHubOnRelay(
        _ record: CloudRecord, header: EnvelopeHeader, context: EnvelopeContext, device: UUID
    ) throws -> (header: EnvelopeHeader, frame: InnerFrame)? {
        let key = try keys.staticRelayKey(.hubToPhone, deviceID: device, epoch: header.epoch)
        guard let opened = try? EnvelopeSealer.openSymmetric(
            record.payload, accepting: [header.envelopeClass], context: context, verifier: nil, key: { _ in key }),
              opened.frame.kind == RelayRecordKind.control.rawValue,
              let control = try? RelayCoder.makeDecoder().decode(ControlPayload.self, from: opened.frame.payload),
              control.kind == .hubOnRelay else { return nil }
        return opened
    }

    /// F2: an h2p header names the hub, not the recipient, so the hub tries each linked device's h2p key.
    /// `authenticationFailed` under one device's key is the expected miss; nil when none opens it.
    private func openOwnEcho(
        _ record: CloudRecord, header: EnvelopeHeader, context: EnvelopeContext
    ) throws -> (header: EnvelopeHeader, frame: InnerFrame)? {
        for device in try keys.relayDeviceIDs() {
            do {
                if let opened = try openSymmetric(record, header: header, context: context, direction: .hubToPhone, device: device) {
                    return opened
                }
            } catch EnvelopeError.authenticationFailed {
                continue
            }
        }
        return nil
    }

    private func report(_ wireName: String, reason: String) {
        guard reported.insert("\(wireName)|\(reason)").inserted else { return }
        // Another phone's records in a shared zone are expected; the hub sees strangers in relayHygieneScan.
        logger.debug("dropped relay record \(wireName, privacy: .public): \(reason, privacy: .public)")
        onRejected?(wireName, reason)
    }

    private static func code(_ error: EnvelopeError) -> String {
        String(describing: error)
    }
}
