import CryptoKit
import Foundation

/// Checks a `removed/<aoh host id>` record's content (Go `link.OpenRemoval`, Task 35): any zone member that holds
/// the workspace key can seal a record (the AOH itself can), so the phone honours a removal only when the
/// primary's RelayAuth key signed it for this link and this host. The plaintext is Go's `removalWire`:
/// `{"workspace_link_id", "aoh", "at", "sig"}`, `sig` (base64) an Ed25519 signature over `"watchtower aoh removed
/// v1\0"` and the JSON of the first three fields in that order, `at` in UTC as Go writes it.
public struct AOHRemovalVerifier: Sendable {
    public let workspaceLinkID: String
    public let primaryRelayAuth: Curve25519.Signing.PublicKey

    public init(workspaceLinkID: String, primaryRelayAuth: Curve25519.Signing.PublicKey) {
        self.workspaceLinkID = workspaceLinkID
        self.primaryRelayAuth = primaryRelayAuth
    }

    /// Go `removalContext`.
    static let context = Data("watchtower aoh removed v1\u{0}".utf8)

    /// true when `plain` (the opened record of `name`) is the primary's removal of the host `name` names from this
    /// link. Anything else — another link or host, a bad signature, a field it cannot rebuild Go's bytes of — is
    /// false.
    public func accepts(name: String, plain: Data) -> Bool {
        guard name.hasPrefix(AOHPeerZoneReader.removedPrefix),
              let object = try? JSONSerialization.jsonObject(with: plain) as? [String: Any],
              let link = object["workspace_link_id"] as? String, let aoh = object["aoh"] as? String,
              let at = object["at"] as? String, let sigText = object["sig"] as? String,
              let sig = Data(base64Encoded: sigText),
              link == workspaceLinkID, aoh == String(name.dropFirst(AOHPeerZoneReader.removedPrefix.count)),
              let signed = Self.signedBytes(workspaceLinkID: link, aoh: aoh, at: at)
        else { return false }
        return primaryRelayAuth.isValidSignature(sig, for: signed)
    }

    /// Go `Removal.signedBytes` for the fields as the record carries them; nil when a field holds a character Go's
    /// JSON would escape (no link id, host id or RFC 3339 time does), since the phone does not rebuild that.
    public static func signedBytes(workspaceLinkID: String, aoh: String, at: String) -> Data? {
        let plain = { (text: String) in
            text.unicodeScalars.allSatisfy { $0.value >= 0x20 && $0.value < 0x7F && !"\"\\<>&".unicodeScalars.contains($0) }
        }
        guard plain(workspaceLinkID), plain(aoh), plain(at) else { return nil }
        let json = #"{"workspace_link_id":"\#(workspaceLinkID)","aoh":"\#(aoh)","at":"\#(at)"}"#
        return context + Data(json.utf8)
    }
}
