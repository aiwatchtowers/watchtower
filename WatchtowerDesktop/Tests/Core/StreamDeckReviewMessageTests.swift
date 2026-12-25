import CryptoKit
import Foundation
import GRDB
import XCTest
@testable import WatchtowerCore

/// The signed Stream Deck approval, version 2. Both fixtures are shared with
/// the plugin's Node tests, so the two sides cannot drift.
final class StreamDeckReviewMessageTests: XCTestCase {
    private struct Fixture: Decodable {
        struct Example: Decodable {
            let docType: String
            let title: String
            let message: StreamDeckReviewMessage

            private enum CodingKeys: String, CodingKey {
                case docType = "doc_type"
                case title
            }

            init(from decoder: Decoder) throws {
                let container = try decoder.container(keyedBy: CodingKeys.self)
                docType = try container.decode(String.self, forKey: .docType)
                title = try container.decode(String.self, forKey: .title)
                message = try StreamDeckReviewMessage(from: decoder)
            }
        }

        /// The signing key, base64url text as the Keychain holds it.
        let key: String
        let reviewExamples: [Example]

        private enum CodingKeys: String, CodingKey {
            case key
            case reviewExamples = "review_examples"
        }

        func signingKey() throws -> Data { try XCTUnwrap(CompanyBundle.decodeBase64URL(key)) }
    }

    private struct ReadyFixture: Decodable {
        let cases: [ReadyCase]
    }

    private struct ReadyCase: Decodable {
        let name: String
        let row: StoredRow?
        let deck: String
    }

    private struct StoredRow: Decodable {
        let status: String
        let loop: String
        let loopEnd: String
        let ledger: String
        let openItems: String

        private enum CodingKeys: String, CodingKey {
            case status, loop, ledger
            case loopEnd = "loop_end"
            case openItems = "open_items"
        }
    }

    private func testdata(_ name: String) throws -> Data {
        let url = URL(fileURLWithPath: #filePath)   // …/WatchtowerDesktop/Tests/Core/<this file>
            .deletingLastPathComponent()             // Tests/Core
            .deletingLastPathComponent()             // Tests
            .deletingLastPathComponent()             // WatchtowerDesktop
            .deletingLastPathComponent()             // repo root
            .appendingPathComponent("streamdeck/testdata/\(name)")
        return try Data(contentsOf: url)
    }

    private func fixture() throws -> Fixture {
        try JSONDecoder().decode(Fixture.self, from: testdata("answer-mac.json"))
    }

    /// The plugin's signature, written apart from the app's own.
    private func sign(_ fields: [String], key: Data) -> String {
        let text = fields.map { "\($0.utf8.count):\($0)" }.joined()
        let code = HMAC<SHA256>.authenticationCode(for: Data(text.utf8), using: SymmetricKey(data: key))
        return code.map { String(format: "%02x", $0) }.joined()
    }

    private let good = #"{"v":2,"key":"k","ask":7,"project":3,"verdict":"approved","nonce":"n","at":1700000000,"mac":"00"}"#
    private let goodMessage = StreamDeckReviewMessage(
        v: 2, key: "k", ask: 7, project: 3, verdict: "approved", nonce: "n", at: 1_700_000_000, mac: "00")

    func testEveryReviewExampleVerifies() throws {
        let fixture = try fixture()
        let key = try fixture.signingKey()
        XCTAssertEqual(fixture.reviewExamples.count, 3)
        for example in fixture.reviewExamples {
            XCTAssertTrue(
                example.message.hasValidMAC(key: key, docType: example.docType, title: example.title),
                "ask \(example.message.ask)")
        }
    }

    func testAnyChangedReviewFieldFails() throws {
        let fixture = try fixture()
        let key = try fixture.signingKey()
        let example = try XCTUnwrap(fixture.reviewExamples.first)
        let good = example.message
        XCTAssertTrue(good.hasValidMAC(key: key, docType: example.docType, title: example.title), "unchanged")
        func changed(
            v: Int? = nil,
            key: String? = nil,
            ask: Int64? = nil,
            project: Int64? = nil,
            verdict: String? = nil,
            nonce: String? = nil,
            at: Int64? = nil,
            mac: String? = nil
        ) -> StreamDeckReviewMessage {
            StreamDeckReviewMessage(
                v: v ?? good.v, key: key ?? good.key, ask: ask ?? good.ask, project: project ?? good.project,
                verdict: verdict ?? good.verdict, nonce: nonce ?? good.nonce, at: at ?? good.at, mac: mac ?? good.mac)
        }
        let messages: [(String, StreamDeckReviewMessage)] = [
            ("v", changed(v: 1)),
            ("key", changed(key: "11111111-1111-4111-8111-111111111112")),
            ("ask", changed(ask: good.ask + 1)),
            ("project", changed(project: good.project + 1)),
            ("verdict", changed(verdict: "changes")),
            ("nonce", changed(nonce: "00000000-0000-4000-8000-000000000009")),
            ("at", changed(at: good.at + 1)),
            ("mac in upper case", changed(mac: good.mac.uppercased())),
            ("mac too short", changed(mac: String(good.mac.dropLast(2)))),
            ("empty mac", changed(mac: ""))
        ]
        for (field, message) in messages {
            XCTAssertFalse(message.hasValidMAC(key: key, docType: example.docType, title: example.title), field)
        }
        XCTAssertFalse(good.hasValidMAC(key: key, docType: "plan", title: example.title), "document type")
        XCTAssertFalse(good.hasValidMAC(key: key, docType: example.docType, title: example.title + " "), "title")
        XCTAssertFalse(
            good.hasValidMAC(key: Data(key.reversed()), docType: example.docType, title: example.title), "signing key")
    }

    /// The two messages below have the same values in the same places, so only
    /// the first signed field tells the kinds apart.
    func testAMACOfOneKindFailsForTheOther() throws {
        let key = try fixture().signingKey()
        let rest = ["2", "k", "7", "3", "spec", "0", "approved", "n", "1700000000"]
        let answerMAC = sign(["watchtower-deck-answer"] + rest, key: key)
        let reviewMAC = sign(["watchtower-deck-review"] + rest, key: key)
        func answerVerifies(_ mac: String) -> Bool {
            StreamDeckMessage(v: 2, key: "k", ask: 7, project: 3, option: 0, nonce: "n", at: 1_700_000_000, mac: mac)
                .hasValidMAC(key: key, questionID: "spec", label: "approved")
        }
        func reviewVerifies(_ mac: String) -> Bool {
            StreamDeckReviewMessage(
                v: 2, key: "k", ask: 7, project: 3, verdict: "approved", nonce: "n", at: 1_700_000_000, mac: mac)
                .hasValidMAC(key: key, docType: "spec", title: "0")
        }
        XCTAssertTrue(answerVerifies(answerMAC))
        XCTAssertTrue(reviewVerifies(reviewMAC))
        XCTAssertFalse(answerVerifies(reviewMAC), "an approval's MAC on an answer")
        XCTAssertFalse(reviewVerifies(answerMAC), "an answer's MAC on an approval")
    }

    func testAWrongVerdictIsRefused() {
        XCTAssertEqual(StreamDeckPress.parse(good), .review(goodMessage))
        for verdict in ["changes", "Approved", "approved ", ""] {
            let raw = good.replacingOccurrences(of: #""approved""#, with: "\"\(verdict)\"")
            XCTAssertNil(StreamDeckPress.parse(raw), "verdict '\(verdict)'")
        }
    }

    func testAMissingFieldOrAnOversizedMessageIsRefused() throws {
        XCTAssertEqual(StreamDeckReviewMessage.parse(good), goodMessage)
        let fields = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(good.utf8)) as? [String: Any])
        XCTAssertEqual(fields.count, 8)
        for name in fields.keys {
            let rest = try JSONSerialization.data(withJSONObject: fields.filter { $0.key != name })
            let raw = try XCTUnwrap(String(bytes: rest, encoding: .utf8))
            XCTAssertNil(StreamDeckReviewMessage.parse(raw), "no \(name)")
            XCTAssertNil(StreamDeckPress.parse(raw), "no \(name)")
        }

        // The limit counts bytes: spaces after the object keep it valid JSON.
        let padding = StreamDeckMessage.maxBytes - good.utf8.count
        let full = good + String(repeating: " ", count: padding)
        XCTAssertEqual(StreamDeckPress.parse(full), .review(goodMessage), "4096 bytes")
        XCTAssertNil(StreamDeckReviewMessage.parse(full + " "), "4097 bytes")
        XCTAssertNil(StreamDeckPress.parse(full + " "), "4097 bytes")

        XCTAssertNil(StreamDeckPress.parse(""), "empty")
        XCTAssertNil(StreamDeckPress.parse("not json"), "not JSON")
        XCTAssertNil(StreamDeckPress.parse("[\(good)]"), "not an object")
        XCTAssertNil(
            StreamDeckPress.parse(good.replacingOccurrences(of: #""ask":7"#, with: #""ask":"7""#)), "a string ask")
        for version in ["0", "3", #""2""#] {
            let raw = good.replacingOccurrences(of: #""v":2"#, with: "\"v\":\(version)")
            XCTAssertNil(StreamDeckPress.parse(raw), "version \(version)")
        }
    }

    func testVersionOneStillParses() {
        let answer = #"{"v":1,"key":"k","ask":7,"project":3,"option":0,"nonce":"n","at":1700000000,"mac":"00"}"#
        XCTAssertEqual(
            StreamDeckPress.parse(answer),
            .answer(StreamDeckMessage(
                v: 1, key: "k", ask: 7, project: 3, option: 0, nonce: "n", at: 1_700_000_000, mac: "00")))
        // Each version reads its own fields only.
        XCTAssertNil(StreamDeckPress.parse(answer.replacingOccurrences(of: #""v":1"#, with: #""v":2"#)))
        XCTAssertNil(StreamDeckPress.parse(good.replacingOccurrences(of: #""v":2"#, with: #""v":1"#)))
    }

    /// The shared cases read in Swift as they claim: a broken ledger or list of
    /// open items is unreadable, and a ready one has only `resolved` entries.
    func testTheSharedReviewRowsReadAsTheyClaim() throws {
        let cases = try JSONDecoder().decode(ReadyFixture.self, from: testdata("review-ready.json")).cases
        XCTAssertEqual(Set(cases.map(\.deck)), ["ready", "open", "other"])
        XCTAssertEqual(Set(cases.map(\.name)).count, cases.count, "each case has its own name")
        let broken = ["not json", "{}", #"["x"]"#]
        for item in cases {
            guard let stored = item.row else { continue }
            let row = try SpecReviewRow(row: Row([
                "ask_id": 1, "status": stored.status, "reason": "", "provider": "", "model": "", "dropped": 0,
                "attempt": 0, "result": "", "loop": stored.loop, "round": 1, "loop_end": stored.loopEnd,
                "open_items": stored.openItems, "ledger": stored.ledger
            ]))
            XCTAssertNotEqual(row.status, .unknown, item.name)
            XCTAssertEqual(
                row.loopUnreadable, broken.contains(stored.ledger) || broken.contains(stored.openItems), item.name)
            if item.deck == "ready" {
                XCTAssertTrue(row.ledger.allSatisfy { $0.verdict == "resolved" }, item.name)
            }
        }
    }
}
