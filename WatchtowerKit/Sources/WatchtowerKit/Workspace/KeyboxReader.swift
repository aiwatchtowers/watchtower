import CryptoKit
import Foundation
import WatchtowerSync

// Task 34 (always-on hub spec §6.5): the phone's workspace key arrives in keyboxes `kb/<phone>/<epoch>` in the peer
// zone, one per epoch, written by the hub it is paired to (the Mac or the always-on host). This file opens them into
// the phone's ring; a record of an epoch no keybox gave yet stays `.unknownEpoch` (AOHWorkspace's waiting line) until
// the next read brings it. Pure logic: the app reads the zone and keeps the ring.

/// A hub whose keyboxes the phone trusts: its device id and signing key, from the phone's pairing with it.
public struct AOHKeyboxWriter: Sendable {
    public let hubID: UUID
    public let signingKey: Curve25519.Signing.PublicKey

    public init(hubID: UUID, signingKey: Curve25519.Signing.PublicKey) {
        self.hubID = hubID
        self.signingKey = signingKey
    }
}

/// Why a keybox did not open. Never carries a byte of the record or the key.
public enum AOHKeyboxError: Error, Equatable, Sendable {
    /// Not `kb/<device id>/<epoch>`, or addressed to another member.
    case notMine
    /// No trusted hub signed it for this phone, or it does not open under its name (renamed, changed).
    case unopenable
    /// It opened but does not carry a workspace key of the epoch its name and header give.
    case malformed
    /// The ring already holds another key of its epoch (Go `peer.ErrEpochConflict`): the held key stays.
    case conflict
}

public enum AOHKeyboxReader {
    /// The record name prefix (Go `peer.KeyboxPrefix`).
    public static let prefix = "kb/"
    /// The inner frame kind (Go `secure.peerKeyboxKind`).
    static let frameKind = "peer_keybox"

    /// Reads `kb/<member>/<epoch>` (Go `peer.ParseKeyboxName`): nil for any other name, a member that is not a
    /// canonical device id or a non-canonical epoch.
    public static func parseName(_ name: String) -> (member: UUID, epoch: UInt32)? {
        guard name.hasPrefix(prefix) else { return nil }
        let parts = name.dropFirst(prefix.count).split(separator: "/", omittingEmptySubsequences: false)
        guard parts.count == 2, let member = UUID(uuidString: String(parts[0])),
              member.uuidString == parts[0],
              let epoch = UInt32(parts[1]), epoch != 0, String(epoch) == parts[1]
        else { return nil }
        return (member, epoch)
    }

    /// The phone's own keybox name for epoch (Go `peer.KeyboxName`).
    public static func name(member: UUID, epoch: UInt32) -> String { "\(prefix)\(member.uuidString)/\(epoch)" }

    /// Opens one keybox addressed to `member` (Go `peer.OpenKeybox`) with any of the phone's agreement keys,
    /// trusting the hubs in `writers`.
    public static func open(
        name: String,
        sealed: Data,
        member: UUID,
        recipients: [Curve25519.KeyAgreement.PrivateKey],
        writers: [AOHKeyboxWriter]
    ) throws -> AOHWorkspaceKey {
        guard let parsed = parseName(name), parsed.member == member else { throw AOHKeyboxError.notMine }
        for writer in writers {
            let opened: (header: EnvelopeHeader, frame: InnerFrame)
            do {
                opened = try SealedBox.open(
                    sealed, envelopeClass: .keybox, recipients: recipients,
                    info: SealedBox.keyboxInfo(hubID: writer.hubID, deviceID: member),
                    context: .peer(wireName: name), verifier: writer.signingKey
                )
            } catch {
                continue // another writer's keybox, or not openable at all
            }
            guard opened.header.hubID == writer.hubID, opened.frame.kind == frameKind, opened.frame.id == name else {
                throw AOHKeyboxError.unopenable
            }
            let key = try decode(opened.frame.payload)
            guard key.epoch == parsed.epoch, opened.header.epoch == parsed.epoch else { throw AOHKeyboxError.malformed }
            return key
        }
        throw AOHKeyboxError.unopenable
    }

    /// Adds every keybox of `member` among `records` (the peer zone's live records, zone-free names) to `ring`.
    /// Other records are skipped; a keybox that does not open is reported by name and left out, the rest still
    /// open. Returns the epochs it added.
    @discardableResult
    public static func read(
        _ records: [(name: String, sealed: Data)],
        member: UUID,
        recipients: [Curve25519.KeyAgreement.PrivateKey],
        writers: [AOHKeyboxWriter],
        into ring: inout AOHWorkspaceKeyRing,
        failed: ((String, AOHKeyboxError) -> Void)? = nil
    ) -> [UInt32] {
        var added: [UInt32] = []
        for record in records {
            guard let parsed = parseName(record.name), parsed.member == member else { continue }
            do {
                let key = try open(
                    name: record.name, sealed: record.sealed, member: member, recipients: recipients, writers: writers
                )
                switch ring.key(epoch: key.epoch) {
                case nil:
                    ring.add(key)
                    added.append(key.epoch)
                case key:
                    break
                default:
                    failed?(record.name, .conflict)
                }
            } catch let error as AOHKeyboxError {
                failed?(record.name, error)
            } catch {
                failed?(record.name, .unopenable)
            }
        }
        return added.sorted()
    }

    /// Drops from `ring` every epoch below the oldest one `member` still has a keybox of among `records` (a whole
    /// read of the zone). A host deletes a member's boxes of the epochs it dropped (Go keeper, `EpochRetention`),
    /// and it drops an epoch only once nothing is sealed under it, so an epoch older than every box left is one no
    /// record needs. A read with no box of `member` at all (an unlink and regrant in between, a host not done
    /// writing) drops nothing. Returns the epochs it dropped.
    @discardableResult
    public static func retire(
        _ records: [(name: String, sealed: Data)],
        member: UUID,
        ring: inout AOHWorkspaceKeyRing
    ) -> [UInt32] {
        let boxed = records.compactMap { parseName($0.name) }.filter { $0.member == member }.map(\.epoch)
        guard let oldest = boxed.min() else { return [] }
        let dropped = ring.keys.map(\.epoch).filter { $0 < oldest }
        for epoch in dropped { ring.remove(epoch: epoch) }
        return dropped
    }

    /// The keybox payload (Go `peer.EncodeKeyPayload`): `{"id", "epoch", "secret" (base64)}`.
    private struct Payload: Decodable {
        let id: String
        let epoch: UInt32
        let secret: Data
    }

    static func decode(_ payload: Data) throws -> AOHWorkspaceKey {
        guard let decoded = try? JSONDecoder().decode(Payload.self, from: payload),
              let id = UUID(uuidString: decoded.id), decoded.epoch != 0,
              let key = AOHWorkspaceKey(id: id, epoch: decoded.epoch, secret: decoded.secret)
        else { throw AOHKeyboxError.malformed }
        return key
    }
}
