import CryptoKit
import Foundation
@testable import WatchtowerCore

extension StreamDeckMessage {
    /// This press with the MAC the plugin would put on it (spec 2026-12-25
    /// Stream Deck answers §4), written apart from the app's own signing.
    /// `key` is the 32 decoded bytes.
    func signed(key bytes: Data, questionID: String, label: String) -> StreamDeckMessage {
        let fields = [
            "watchtower-deck-answer", "\(v)", key, "\(ask)", "\(project)", questionID, "\(option)", label, nonce, "\(at)"
        ].map { "\($0.utf8.count):\($0)" }.joined()
        let code = HMAC<SHA256>.authenticationCode(for: Data(fields.utf8), using: SymmetricKey(data: bytes))
        return StreamDeckMessage(
            v: v, key: key, ask: ask, project: project, option: option, nonce: nonce, at: at,
            mac: code.map { String(format: "%02x", $0) }.joined())
    }

    func json() throws -> String {
        String(bytes: try JSONEncoder().encode(self), encoding: .utf8) ?? ""
    }
}

extension StreamDeckReviewMessage {
    /// This approval with the MAC the plugin would put on it (spec 2026-12-25
    /// Stream Deck reviews §3), written apart from the app's own signing.
    /// `key` is the 32 decoded bytes.
    func signed(key bytes: Data, docType: String, title: String) -> StreamDeckReviewMessage {
        let fields = [
            "watchtower-deck-review", "\(v)", key, "\(ask)", "\(project)", docType, title, verdict, nonce, "\(at)"
        ].map { "\($0.utf8.count):\($0)" }.joined()
        let code = HMAC<SHA256>.authenticationCode(for: Data(fields.utf8), using: SymmetricKey(data: bytes))
        return StreamDeckReviewMessage(
            v: v, key: key, ask: ask, project: project, verdict: verdict, nonce: nonce, at: at,
            mac: code.map { String(format: "%02x", $0) }.joined())
    }

    func json() throws -> String {
        String(bytes: try JSONEncoder().encode(self), encoding: .utf8) ?? ""
    }
}

extension StreamDeckPermissionMessage {
    /// This press with the MAC the plugin would put on it (spec 2026-12-26
    /// Stream Deck permissions §3), written apart from the app's own signing.
    /// `key` is the 32 decoded bytes; `kind` is another one only to forge.
    func signed(
        key bytes: Data, toolName: String, summary: String, kind: String = "watchtower-deck-permission"
    ) -> StreamDeckPermissionMessage {
        let fields = [
            kind, "\(v)", key, "\(request)", "\(session)", toolName, summary, behavior.rawValue, nonce, "\(at)"
        ].map { "\($0.utf8.count):\($0)" }.joined()
        let code = HMAC<SHA256>.authenticationCode(for: Data(fields.utf8), using: SymmetricKey(data: bytes))
        return StreamDeckPermissionMessage(
            v: v, key: key, request: request, session: session, behavior: behavior, nonce: nonce, at: at,
            mac: code.map { String(format: "%02x", $0) }.joined())
    }

    func json() throws -> String {
        String(bytes: try JSONEncoder().encode(self), encoding: .utf8) ?? ""
    }
}

extension StreamDeckAutomationMessage {
    /// This press with the MAC the plugin would put on it (spec 2026-12-27
    /// Stream Deck workbench screens §5), written apart from the app's own
    /// signing. `key` is the 32 decoded bytes; `kind` is another one only to
    /// forge.
    func signed(
        key bytes: Data, label: String, confirmedHash: String, kind: String = "watchtower-deck-automation"
    ) -> StreamDeckAutomationMessage {
        let fields = [
            kind, "\(v)", key, "\(automation)", label, confirmedHash, "\(confirmed)", nonce, "\(at)"
        ].map { "\($0.utf8.count):\($0)" }.joined()
        let code = HMAC<SHA256>.authenticationCode(for: Data(fields.utf8), using: SymmetricKey(data: bytes))
        return StreamDeckAutomationMessage(
            v: v, key: key, automation: automation, confirmed: confirmed, nonce: nonce, at: at,
            mac: code.map { String(format: "%02x", $0) }.joined())
    }

    func json() throws -> String {
        String(bytes: try JSONEncoder().encode(self), encoding: .utf8) ?? ""
    }
}
