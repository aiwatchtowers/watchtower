import CryptoKit
import Foundation
import XCTest
@testable import WatchtowerCore

/// The signed Stream Deck permission decision, version 3. The fixture is shared
/// with the plugin's Node tests, so the two sides cannot drift.
final class StreamDeckPermissionMessageTests: XCTestCase {
    private struct Fixture: Decodable {
        struct Example: Decodable {
            let toolName: String
            let summary: String
            let message: StreamDeckPermissionMessage

            private enum CodingKeys: String, CodingKey {
                case toolName = "tool_name"
                case summary
            }

            init(from decoder: Decoder) throws {
                let container = try decoder.container(keyedBy: CodingKeys.self)
                toolName = try container.decode(String.self, forKey: .toolName)
                summary = try container.decode(String.self, forKey: .summary)
                message = try StreamDeckPermissionMessage(from: decoder)
            }
        }

        /// The signing key, base64url text as the Keychain holds it.
        let key: String
        let permissionExamples: [Example]

        private enum CodingKeys: String, CodingKey {
            case key
            case permissionExamples = "permission_examples"
        }

        func signingKey() throws -> Data { try XCTUnwrap(CompanyBundle.decodeBase64URL(key)) }
    }

    private func fixture() throws -> Fixture {
        let url = URL(fileURLWithPath: #filePath)   // …/WatchtowerDesktop/Tests/Core/<this file>
            .deletingLastPathComponent()             // Tests/Core
            .deletingLastPathComponent()             // Tests
            .deletingLastPathComponent()             // WatchtowerDesktop
            .deletingLastPathComponent()             // repo root
            .appendingPathComponent("streamdeck/testdata/answer-mac.json")
        return try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
    }

    /// The plugin's signature, written apart from the app's own.
    private func sign(_ fields: [String], key: Data) -> String {
        let text = fields.map { "\($0.utf8.count):\($0)" }.joined()
        let code = HMAC<SHA256>.authenticationCode(for: Data(text.utf8), using: SymmetricKey(data: key))
        return code.map { String(format: "%02x", $0) }.joined()
    }

    private let good =
        #"{"v":3,"key":"k","request":7,"session":3,"behavior":"allow","nonce":"n","at":1700000000,"mac":"00"}"#
    private let goodMessage = StreamDeckPermissionMessage(
        v: 3, key: "k", request: 7, session: 3, behavior: .allow, nonce: "n", at: 1_700_000_000, mac: "00")

    func testEveryPermissionExampleVerifies() throws {
        let fixture = try fixture()
        let key = try fixture.signingKey()
        XCTAssertEqual(fixture.permissionExamples.count, 4)
        for example in fixture.permissionExamples {
            XCTAssertTrue(
                example.message.hasValidMAC(key: key, toolName: example.toolName, summary: example.summary),
                "request \(example.message.request)")
        }
    }

    func testAnyChangedPermissionFieldFails() throws {
        let fixture = try fixture()
        let key = try fixture.signingKey()
        let example = try XCTUnwrap(fixture.permissionExamples.first)
        let good = example.message
        let tool = example.toolName
        let summary = example.summary
        XCTAssertTrue(good.hasValidMAC(key: key, toolName: tool, summary: summary), "unchanged")
        func changed(
            v: Int? = nil,
            key: String? = nil,
            request: Int64? = nil,
            session: Int64? = nil,
            behavior: StreamDeckPermissionMessage.Behavior? = nil,
            nonce: String? = nil,
            at: Int64? = nil,
            mac: String? = nil
        ) -> StreamDeckPermissionMessage {
            StreamDeckPermissionMessage(
                v: v ?? good.v, key: key ?? good.key, request: request ?? good.request,
                session: session ?? good.session, behavior: behavior ?? good.behavior,
                nonce: nonce ?? good.nonce, at: at ?? good.at, mac: mac ?? good.mac)
        }
        let messages: [(String, StreamDeckPermissionMessage)] = [
            ("v", changed(v: 2)),
            ("key", changed(key: "11111111-1111-4111-8111-111111111112")),
            ("request", changed(request: good.request + 1)),
            ("session", changed(session: good.session + 1)),
            ("behavior", changed(behavior: .deny)),
            ("nonce", changed(nonce: "00000000-0000-4000-8000-000000000009")),
            ("at", changed(at: good.at + 1)),
            ("mac in upper case", changed(mac: good.mac.uppercased())),
            ("mac too short", changed(mac: String(good.mac.dropLast(2)))),
            ("empty mac", changed(mac: ""))
        ]
        for (field, message) in messages {
            XCTAssertFalse(message.hasValidMAC(key: key, toolName: tool, summary: summary), field)
        }
        XCTAssertFalse(good.hasValidMAC(key: key, toolName: "Write", summary: summary), "tool name")
        XCTAssertFalse(good.hasValidMAC(key: key, toolName: tool, summary: summary + " "), "summary")
        XCTAssertFalse(
            good.hasValidMAC(key: Data(key.reversed()), toolName: tool, summary: summary), "signing key")
    }

    /// The three messages below have the same values in the same places, so
    /// only the first signed field tells the kinds apart.
    func testAMACOfOneKindFailsForTheOthers() throws {
        let key = try fixture().signingKey()
        let rest = ["3", "k", "7", "3", "spec", "0", "allow", "n", "1700000000"]
        let kinds: [(name: String, field: String, verifies: (String) -> Bool)] = [
            ("answer", "watchtower-deck-answer", { mac in
                StreamDeckMessage(v: 3, key: "k", ask: 7, project: 3, option: 0, nonce: "n", at: 1_700_000_000, mac: mac)
                    .hasValidMAC(key: key, questionID: "spec", label: "allow")
            }),
            ("review", "watchtower-deck-review", { mac in
                StreamDeckReviewMessage(
                    v: 3, key: "k", ask: 7, project: 3, verdict: "allow", nonce: "n", at: 1_700_000_000, mac: mac)
                    .hasValidMAC(key: key, docType: "spec", title: "0")
            }),
            ("permission", "watchtower-deck-permission", { mac in
                StreamDeckPermissionMessage(
                    v: 3, key: "k", request: 7, session: 3, behavior: .allow, nonce: "n", at: 1_700_000_000, mac: mac)
                    .hasValidMAC(key: key, toolName: "spec", summary: "0")
            })
        ]
        for signer in kinds {
            let mac = sign([signer.field] + rest, key: key)
            for reader in kinds {
                XCTAssertEqual(
                    reader.verifies(mac), reader.name == signer.name, "\(signer.name) MAC on \(reader.name)")
            }
        }
    }

    func testAnUnknownBehaviorIsRefused() {
        XCTAssertEqual(StreamDeckPress.parse(good), .permission(goodMessage))
        XCTAssertNotNil(StreamDeckPress.parse(good.replacingOccurrences(of: #""allow""#, with: #""deny""#)))
        for behavior in ["Allow", "allow ", "always", ""] {
            let raw = good.replacingOccurrences(of: #""allow""#, with: "\"\(behavior)\"")
            XCTAssertNil(StreamDeckPermissionMessage.parse(raw), "behavior '\(behavior)'")
            XCTAssertNil(StreamDeckPress.parse(raw), "behavior '\(behavior)'")
        }
    }

    func testAMissingFieldOrAnOversizedMessageIsRefused() throws {
        XCTAssertEqual(StreamDeckPermissionMessage.parse(good), goodMessage)
        let fields = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(good.utf8)) as? [String: Any])
        XCTAssertEqual(fields.count, 8)
        for name in fields.keys {
            let rest = try JSONSerialization.data(withJSONObject: fields.filter { $0.key != name })
            let raw = try XCTUnwrap(String(bytes: rest, encoding: .utf8))
            XCTAssertNil(StreamDeckPermissionMessage.parse(raw), "no \(name)")
            XCTAssertNil(StreamDeckPress.parse(raw), "no \(name)")
        }

        // The limit counts bytes: spaces after the object keep it valid JSON.
        let padding = StreamDeckMessage.maxBytes - good.utf8.count
        let full = good + String(repeating: " ", count: padding)
        XCTAssertEqual(StreamDeckPress.parse(full), .permission(goodMessage), "4096 bytes")
        XCTAssertNil(StreamDeckPermissionMessage.parse(full + " "), "4097 bytes")
        XCTAssertNil(StreamDeckPress.parse(full + " "), "4097 bytes")

        XCTAssertNil(
            StreamDeckPress.parse(good.replacingOccurrences(of: #""request":7"#, with: #""request":"7""#)),
            "a string request")
    }

    func testVersionsOneAndTwoStillParse() {
        let answer = #"{"v":1,"key":"k","ask":7,"project":3,"option":0,"nonce":"n","at":1700000000,"mac":"00"}"#
        let review =
            #"{"v":2,"key":"k","ask":7,"project":3,"verdict":"approved","nonce":"n","at":1700000000,"mac":"00"}"#
        XCTAssertEqual(
            StreamDeckPress.parse(answer),
            .answer(StreamDeckMessage(
                v: 1, key: "k", ask: 7, project: 3, option: 0, nonce: "n", at: 1_700_000_000, mac: "00")))
        XCTAssertEqual(
            StreamDeckPress.parse(review),
            .review(StreamDeckReviewMessage(
                v: 2, key: "k", ask: 7, project: 3, verdict: "approved", nonce: "n", at: 1_700_000_000, mac: "00")))
        // Each version reads its own fields only.
        XCTAssertNil(StreamDeckPress.parse(answer.replacingOccurrences(of: #""v":1"#, with: #""v":3"#)))
        XCTAssertNil(StreamDeckPress.parse(review.replacingOccurrences(of: #""v":2"#, with: #""v":3"#)))
        XCTAssertNil(StreamDeckPress.parse(good.replacingOccurrences(of: #""v":3"#, with: #""v":1"#)))
        XCTAssertNil(StreamDeckPress.parse(good.replacingOccurrences(of: #""v":3"#, with: #""v":2"#)))
    }
}
