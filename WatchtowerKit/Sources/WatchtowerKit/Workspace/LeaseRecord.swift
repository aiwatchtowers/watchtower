import CryptoKit
import Foundation
import WatchtowerSync

// The always-on hub's workspace on the phone (always-on hub spec §6.4): one workspace, two hubs — the primary (the
// Mac) and the always-on host (AOH). The hosts share a relay zone `peer/<workspace link>` the phone reads; its
// `lease` record says which hub writes now. This file opens that record; RefreshRoute, SliceSource, ResendPolicy
// and OverlayMatcher turn it into the phone's routing. Pure logic only: the glue (HubRegistry, HubSession,
// OverlayBook) lives in the app.

/// One epoch of the workspace key (Go `peer.WorkspaceKey`): the phone gets it from its keybox `kb/<phone>/<epoch>`
/// (Task 34's KeyboxReader). `id` is the canonical UUID the sealed records carry next to the epoch, so a key of the
/// same epoch from another workspace never opens them.
public struct AOHWorkspaceKey: Equatable, Sendable {
    public let id: UUID
    public let epoch: UInt32
    public let secret: SymmetricKey

    /// nil unless `secret` is 32 bytes and not all zero (an unset key).
    public init?(id: UUID, epoch: UInt32, secret: Data) {
        guard secret.count == 32, secret.contains(where: { $0 != 0 }) else { return nil }
        self.id = id
        self.epoch = epoch
        self.secret = SymmetricKey(data: secret)
    }

    public static func == (lhs: Self, rhs: Self) -> Bool {
        lhs.id == rhs.id && lhs.epoch == rhs.epoch
            && lhs.secret.withUnsafeBytes { a in rhs.secret.withUnsafeBytes { b in a.elementsEqual(b) } }
    }
}

/// The phone's workspace key ring: the epochs its keyboxes gave it (Go `peer.KeyRing`).
public struct AOHWorkspaceKeyRing: Equatable, Sendable {
    private var byEpoch: [UInt32: AOHWorkspaceKey]

    public init(_ keys: [AOHWorkspaceKey] = []) {
        byEpoch = Dictionary(keys.map { ($0.epoch, $0) }) { _, new in new }
    }

    public func key(epoch: UInt32) -> AOHWorkspaceKey? { byEpoch[epoch] }

    /// Every held key, oldest epoch first.
    public var keys: [AOHWorkspaceKey] { byEpoch.values.sorted { $0.epoch < $1.epoch } }

    /// Adds (or replaces) the key of its epoch.
    public mutating func add(_ key: AOHWorkspaceKey) { byEpoch[key.epoch] = key }

    /// Takes the key of `epoch` out; nothing when the ring lacks it.
    public mutating func remove(epoch: UInt32) { byEpoch[epoch] = nil }
}

/// Why a peer record did not open (Go `peer.ErrUnknownEpoch`, `ErrTampered`, `ErrMalformed`). Never carries a byte
/// of the record or the key.
public enum AOHPeerRecordError: Error, Equatable, Sendable {
    /// Sealed under an epoch the ring lacks, or the ring's key of that epoch has another id: the phone waits for
    /// its keybox ("waiting for the always-on host", Task 34), it is not an error loop.
    case unknownEpoch(UInt32)
    /// The epoch's key does not open it under this name: renamed on the relay, or a bit changed.
    case tampered
    /// Not a version-1 peer record.
    case malformed
}

/// A sealed peer record (Go `internal/hub/secure/peer.go`, version 1):
///
///     magic "WTP" | version u8 (1) | epoch u32 BE | key id (16) | seal nonce (24) | ChaCha20-Poly1305 ciphertext ‖ tag (16)
///     record key = HKDF-SHA256(ikm: workspace key, salt: seal nonce, info: "wt/peer/record/v1")
///     AEAD nonce = 12 zero bytes; AAD = the 48 header bytes ‖ "wt/peer/name/v1" ‖ name_len u16 BE ‖ name
///
/// The phone only opens: it never writes a peer record.
public enum AOHPeerRecord {
    static let magic = Data("WTP".utf8)
    static let format: UInt8 = 1
    static let headerLength = 3 + 1 + 4 + 16 + 24
    static let tagLength = 16
    /// Go `secure.MaxEnvelopeBytes`; the Kit's single source is `Envelope.maxBytes`.
    static let maxBytes = Envelope.maxBytes
    static let maxNameBytes = 1024

    /// The epoch the record names, read without opening it.
    public static func epoch(of sealed: Data) throws -> UInt32 {
        try header(sealed).epoch
    }

    /// Opens a record read from the peer zone under its zone-free name with the ring's key of its epoch.
    public static func open(name: String, sealed: Data, ring: AOHWorkspaceKeyRing) throws -> Data {
        let sealed = Data(sealed) // indices from 0
        let head = try header(sealed)
        guard let key = ring.key(epoch: head.epoch), key.id == head.keyID else {
            throw AOHPeerRecordError.unknownEpoch(head.epoch)
        }
        let nameBytes = Data(name.utf8)
        guard !nameBytes.isEmpty, nameBytes.count <= maxNameBytes else { throw AOHPeerRecordError.tampered }
        let sealNonce = sealed.subdata(in: headerLength - 24 ..< headerLength)
        let recordKey = HKDF<SHA256>.deriveKey(
            inputKeyMaterial: key.secret, salt: sealNonce, info: Data("wt/peer/record/v1".utf8), outputByteCount: 32
        )
        var aad = sealed.subdata(in: 0 ..< headerLength)
        aad.append(Data("wt/peer/name/v1".utf8))
        aad.append(UInt8(nameBytes.count >> 8))
        aad.append(UInt8(nameBytes.count & 0xff))
        aad.append(nameBytes)
        do {
            let box = try ChaChaPoly.SealedBox(
                nonce: ChaChaPoly.Nonce(data: Data(count: 12)),
                ciphertext: sealed.subdata(in: headerLength ..< sealed.count - tagLength),
                tag: sealed.subdata(in: sealed.count - tagLength ..< sealed.count)
            )
            return try ChaChaPoly.open(box, using: recordKey, authenticating: aad)
        } catch {
            throw AOHPeerRecordError.tampered
        }
    }

    private static func header(_ sealed: Data) throws -> (epoch: UInt32, keyID: UUID) {
        let bytes = [UInt8](sealed.prefix(headerLength))
        guard sealed.count >= headerLength + tagLength, sealed.count <= maxBytes,
              Data(bytes[0 ..< 3]) == magic, bytes[3] == format
        else { throw AOHPeerRecordError.malformed }
        let epoch = bytes[4 ..< 8].reduce(UInt32(0)) { $0 << 8 | UInt32($1) }
        let id = bytes[8 ..< 24]
        let uuid = UUID(uuid: (
            id[8], id[9], id[10], id[11], id[12], id[13], id[14], id[15],
            id[16], id[17], id[18], id[19], id[20], id[21], id[22], id[23]
        ))
        return (epoch, uuid)
    }
}

/// The lease record's plain text (Go `lease.Record`, spec §6.1): who writes the workspace now. The phone reads it
/// to route; only a host holding or taking the lease writes it, with the relay's conditional write, so the phone
/// never sees two holders at once — a read made during a move is just older (the resend path covers it).
public struct AOHLeaseRecord: Decodable, Equatable, Sendable {
    /// The holding hub's id; nil when the lease is free (Go writes `""`).
    public let holder: String?
    /// The lease epoch (≥ 1; a record of epoch 0 is malformed).
    public let epoch: UInt64
    /// Per writer host: the last journal batch it shipped before the release.
    public let finalSeq: [String: UInt64]
    /// The hub that wrote it last as holder; nil on a record without one.
    public let lastWriter: String?
    public let handbackRequested: Bool
    public let releasedForHandback: Bool
    public let format: Int
    public let version: String?

    /// The record's zone-free name in `peer/<workspace link>` (Go `peer.LeaseName`).
    public static let recordName = "lease"

    public init(
        holder: String?,
        epoch: UInt64,
        finalSeq: [String: UInt64] = [:],
        lastWriter: String?,
        handbackRequested: Bool = false,
        releasedForHandback: Bool = false,
        format: Int = 0,
        version: String? = nil
    ) {
        self.holder = holder.flatMap { $0.isEmpty ? nil : $0 }
        self.epoch = epoch
        self.finalSeq = finalSeq
        self.lastWriter = lastWriter.flatMap { $0.isEmpty ? nil : $0 }
        self.handbackRequested = handbackRequested
        self.releasedForHandback = releasedForHandback
        self.format = format
        self.version = version.flatMap { $0.isEmpty ? nil : $0 }
    }

    enum CodingKeys: String, CodingKey {
        case holder, epoch, format, version
        case finalSeq = "final_seq"
        case lastWriter = "last_writer"
        case handbackRequested = "handback_requested"
        case releasedForHandback = "released_for_handback"
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        self.init(
            holder: try c.decodeIfPresent(String.self, forKey: .holder),
            epoch: try c.decode(UInt64.self, forKey: .epoch),
            finalSeq: try c.decodeIfPresent([String: UInt64].self, forKey: .finalSeq) ?? [:],
            lastWriter: try c.decodeIfPresent(String.self, forKey: .lastWriter),
            handbackRequested: try c.decodeIfPresent(Bool.self, forKey: .handbackRequested) ?? false,
            releasedForHandback: try c.decodeIfPresent(Bool.self, forKey: .releasedForHandback) ?? false,
            format: try c.decodeIfPresent(Int.self, forKey: .format) ?? 0,
            version: try c.decodeIfPresent(String.self, forKey: .version)
        )
    }

    /// Opens and decodes the sealed `lease` record. A record of epoch 0 (`null`, `{}`) is malformed, as in Go.
    public static func open(_ sealed: Data, ring: AOHWorkspaceKeyRing) throws -> Self {
        let plain = try AOHPeerRecord.open(name: recordName, sealed: sealed, ring: ring)
        guard let record = try? JSONDecoder().decode(Self.self, from: plain), record.epoch > 0 else {
            throw AOHPeerRecordError.malformed
        }
        return record
    }
}
