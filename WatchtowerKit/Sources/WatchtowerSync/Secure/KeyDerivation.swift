import CryptoKit
import Foundation

public enum RelayDirection: String, Sendable, CaseIterable {
    case phoneToHub = "p2h"
    case hubToPhone = "h2p"
}

/// Every key, record-name, device-id and SAS derivation of the E2E scheme.
/// The byte layouts here are frozen by `Fixtures/e2e/kdf.json`.
public enum KeyDerivation {
    public static let zoneByte: [CloudZoneID: UInt8] = [.data: 1, .relay: 2]
    /// The peer zone's byte (Go `secure.ZonePeer`): the always-on hub's zone is no `CloudZoneID`.
    public static let peerZoneByte: UInt8 = 3

    /// HKDF-SHA256(ikm: X25519(own, peer), salt: linkNonce,
    /// info: "wt/relay/v1/" ‖ dir ‖ 0x00 ‖ hub_id(16) ‖ device_id(16) ‖ epoch u32 BE), 32 bytes.
    public static func relayKey(
        agreementPrivate: Curve25519.KeyAgreement.PrivateKey,
        peerPublic: Curve25519.KeyAgreement.PublicKey,
        linkNonce: Data,
        hubID: UUID,
        deviceID: UUID,
        epoch: UInt32,
        direction: RelayDirection
    ) throws -> SymmetricKey {
        let shared = try agreementPrivate.sharedSecretFromKeyAgreement(with: peerPublic)
        var info = Data("wt/relay/v1/\(direction.rawValue)".utf8)
        info.append(0)
        info.append(WireBytes.bytes(of: hubID))
        info.append(WireBytes.bytes(of: deviceID))
        WireBytes.append(epoch, to: &info)
        return shared.hkdfDerivedSymmetricKey(using: SHA256.self, salt: linkNonce, sharedInfo: info, outputByteCount: 32)
    }

    /// Bytes of each ephemeral public key in the `wt/relay/v2/` transcript.
    public static let ephemeralPublicKeyLength = 32

    /// The weekly relay key of a phone that offered an ephemeral key (`wt/relay/v2/`, relay client Phase 5):
    /// ikm = X25519(hub_eph, dev_eph) ‖ X25519(hub_kx, dev_kx), salt = linkNonce,
    /// info = "wt/relay/v2/" ‖ dir ‖ 0x00 ‖ hub_id(16) ‖ device_id(16) ‖ epoch u32 BE ‖ hub_eph_pub(32)
    ///   ‖ dev_eph_pub(32); HKDF-SHA256, 32 bytes. Either side passes its own private halves and the peer's publics;
    /// the two ephemeral publics always go hub first. An all-zero shared secret is refused.
    /// The parameters mirror the Go hub's `secure.EphemeralRelayKey` one for one.
    public static func ephemeralRelayKey( // swiftlint:disable:this function_parameter_count
        ownEphemeral: Curve25519.KeyAgreement.PrivateKey,
        peerEphemeral: Curve25519.KeyAgreement.PublicKey,
        ownStatic: Curve25519.KeyAgreement.PrivateKey,
        peerStatic: Curve25519.KeyAgreement.PublicKey,
        hubEphemeralPublic: Data,
        deviceEphemeralPublic: Data,
        linkNonce: Data,
        hubID: UUID,
        deviceID: UUID,
        epoch: UInt32,
        direction: RelayDirection
    ) throws -> SymmetricKey {
        guard hubEphemeralPublic.count == ephemeralPublicKeyLength,
              deviceEphemeralPublic.count == ephemeralPublicKeyLength
        else { throw E2EError.badEphemeralPublicKey }
        var ikm = try sharedSecretBytes(ownEphemeral, peerEphemeral)
        var staticShared = try sharedSecretBytes(ownStatic, peerStatic)
        ikm.append(staticShared)
        staticShared.resetBytes(in: 0 ..< staticShared.count)
        defer { ikm.resetBytes(in: 0 ..< ikm.count) }
        var info = Data("wt/relay/v2/\(direction.rawValue)".utf8)
        info.append(0)
        info.append(WireBytes.bytes(of: hubID))
        info.append(WireBytes.bytes(of: deviceID))
        WireBytes.append(epoch, to: &info)
        info.append(hubEphemeralPublic)
        info.append(deviceEphemeralPublic)
        return HKDF<SHA256>.deriveKey(
            inputKeyMaterial: SymmetricKey(data: ikm), salt: linkNonce, info: info, outputByteCount: 32)
    }

    /// The raw X25519 secret; the all-zero one (a low-order peer key) throws.
    private static func sharedSecretBytes(
        _ own: Curve25519.KeyAgreement.PrivateKey, _ peer: Curve25519.KeyAgreement.PublicKey
    ) throws -> Data {
        let shared = try own.sharedSecretFromKeyAgreement(with: peer).withUnsafeBytes { Data($0) }
        try refuseAllZero(shared)
        return shared
    }

    /// Throws `allZeroSharedSecret` for an all-zero secret. Constant-time: an OR-fold over every byte, with no
    /// early exit on secret bytes (Go's `crypto/ecdh` makes the same check the same way).
    static func refuseAllZero(_ secret: Data) throws {
        let folded = secret.reduce(UInt8(0)) { $0 | $1 }
        guard folded != 0 else { throw E2EError.allZeroSharedSecret }
    }

    /// base32(HMAC-SHA256(K_meta, "wt/name/v1" ‖ zone u8 ‖ kind_len u8 ‖ kind ‖ id utf8)[0..<16]),
    /// 26 lowercase characters. Kinds longer than 255 bytes do not exist; they are clamped, not trapped.
    public static func recordName(metaKey: SymmetricKey, zone: CloudZoneID, kind: String, id: String) -> String {
        var message = Data("wt/name/v1".utf8)
        message.append(zoneByte[zone] ?? 0)
        let kindBytes = Data(kind.utf8).prefix(255)
        message.append(UInt8(kindBytes.count))
        message.append(kindBytes)
        message.append(Data(id.utf8))
        let mac = HMAC<SHA256>.authenticationCode(for: message, using: metaKey)
        return WireBytes.base32(Data(mac).prefix(16))
    }

    /// UUID of SHA-256("wt/device-id/v1" ‖ dev_sig_pub)[0..<16] (D7).
    public static func deviceID(signingPublicKey: Curve25519.Signing.PublicKey) -> UUID {
        var input = Data("wt/device-id/v1".utf8)
        input.append(signingPublicKey.rawRepresentation)
        let digest = Data(SHA256.hash(data: input)).prefix(16)
        // 16 bytes by construction.
        return WireBytes.uuid(Data(digest)) ?? UUID(uuid: (0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0))
    }

    /// Which link code a waiting keybox answers (SAS v2): base64url of SHA-256("wt/link-code/v1" ‖ link_nonce)[0..<16].
    /// The phone shows a code only from a waiting keybox whose tag is its own scan's.
    public static func linkCodeTag(linkNonce: Data) -> String {
        var input = Data("wt/link-code/v1".utf8)
        input.append(linkNonce)
        return WireBytes.base64URL(Data(SHA256.hash(data: input)).prefix(16))
    }

    /// Bytes of the hub's confirm nonce (SAS v2).
    public static let confirmNonceLength = 32

    /// SAS v2 (final review I-1): the hub draws `confirm_nonce` only after it accepted the hello, whose device keys
    /// are thereby committed, and delivers it in the waiting keybox; a phone's keys chosen offline cannot aim at a
    /// code.
    /// Transcript T = SHA-256("wt/sas/v2" ‖ hub_id(16) ‖ nonce ‖ hub_sig_pub ‖ hub_kx_pub ‖ dev_sig_pub ‖ dev_kx_pub
    ///   ‖ confirm_nonce);
    /// okm = HKDF-SHA256(ikm: T, salt: nonce, info: "wt/sas/v2", 4 bytes);
    /// four decimal digits of UInt32(bigEndian okm) % 10_000 (D6).
    public static func sas(
        hubID: UUID,
        linkNonce: Data,
        hubSigning: Curve25519.Signing.PublicKey,
        hubAgreement: Curve25519.KeyAgreement.PublicKey,
        deviceSigning: Curve25519.Signing.PublicKey,
        deviceAgreement: Curve25519.KeyAgreement.PublicKey,
        confirmNonce: Data
    ) -> String {
        var transcript = Data("wt/sas/v2".utf8)
        transcript.append(WireBytes.bytes(of: hubID))
        transcript.append(linkNonce)
        transcript.append(hubSigning.rawRepresentation)
        transcript.append(hubAgreement.rawRepresentation)
        transcript.append(deviceSigning.rawRepresentation)
        transcript.append(deviceAgreement.rawRepresentation)
        transcript.append(confirmNonce)
        let digest = Data(SHA256.hash(data: transcript))
        let okm = HKDF<SHA256>.deriveKey(
            inputKeyMaterial: SymmetricKey(data: digest), salt: linkNonce,
            info: Data("wt/sas/v2".utf8), outputByteCount: 4)
        let value = okm.withUnsafeBytes { WireBytes.readUInt32(Data($0), at: 0) } ?? 0
        return String(format: "%04u", value % 10_000)
    }
}
