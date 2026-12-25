import Foundation
import XCTest
@testable import WatchtowerCore

/// The signed Stream Deck answer. The fixture is shared with the plugin's Node
/// tests, so the two sides cannot drift.
final class StreamDeckMessageTests: XCTestCase {
    private struct Fixture: Decodable {
        struct Example: Decodable {
            let questionID: String
            let label: String
            let message: StreamDeckMessage

            private enum CodingKeys: String, CodingKey {
                case questionID = "question_id"
                case label
            }

            init(from decoder: Decoder) throws {
                let container = try decoder.container(keyedBy: CodingKeys.self)
                questionID = try container.decode(String.self, forKey: .questionID)
                label = try container.decode(String.self, forKey: .label)
                message = try StreamDeckMessage(from: decoder)
            }
        }

        /// The signing key, base64url text as the Keychain holds it.
        let key: String
        let examples: [Example]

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

    func testEveryFixtureExampleVerifies() throws {
        let fixture = try fixture()
        let key = try fixture.signingKey()
        XCTAssertEqual(fixture.examples.count, 3)
        for example in fixture.examples {
            XCTAssertTrue(
                example.message.hasValidMAC(key: key, questionID: example.questionID, label: example.label),
                "ask \(example.message.ask)")
        }
    }

    func testAnyChangedFieldFailsTheMAC() throws {
        let fixture = try fixture()
        let key = try fixture.signingKey()
        let example = try XCTUnwrap(fixture.examples.first)
        let good = example.message
        func changed(
            v: Int? = nil,
            key: String? = nil,
            ask: Int64? = nil,
            project: Int64? = nil,
            option: Int? = nil,
            nonce: String? = nil,
            at: Int64? = nil,
            mac: String? = nil
        ) -> StreamDeckMessage {
            StreamDeckMessage(
                v: v ?? good.v, key: key ?? good.key, ask: ask ?? good.ask, project: project ?? good.project,
                option: option ?? good.option, nonce: nonce ?? good.nonce, at: at ?? good.at, mac: mac ?? good.mac)
        }
        let messages: [(String, StreamDeckMessage)] = [
            ("v", changed(v: 2)),
            ("key", changed(key: "11111111-1111-4111-8111-111111111112")),
            ("ask", changed(ask: 8)),
            ("project", changed(project: 4)),
            ("option", changed(option: 1)),
            ("nonce", changed(nonce: "00000000-0000-4000-8000-000000000002")),
            ("at", changed(at: good.at + 1)),
            ("mac", changed(mac: "4" + good.mac.dropFirst())),
            ("mac in upper case", changed(mac: good.mac.uppercased())),
            ("mac too short", changed(mac: String(good.mac.dropLast(2)))),
            ("mac too long", changed(mac: good.mac + "00")),
            ("mac not hex", changed(mac: "zz" + good.mac.dropFirst(2))),
            ("empty mac", changed(mac: ""))
        ]
        for (field, message) in messages {
            XCTAssertFalse(
                message.hasValidMAC(key: key, questionID: example.questionID, label: example.label), field)
        }
        XCTAssertFalse(good.hasValidMAC(key: key, questionID: "q2", label: example.label), "question id")
        XCTAssertFalse(good.hasValidMAC(key: key, questionID: example.questionID, label: "No"), "label")
        XCTAssertFalse(
            good.hasValidMAC(key: Data(key.reversed()), questionID: example.questionID, label: example.label), "signing key")
    }

    func testParseRefuses() throws {
        let good = #"{"v":1,"key":"k","ask":7,"project":3,"option":0,"nonce":"n","at":1700000000,"mac":"00"}"#
        XCTAssertEqual(
            StreamDeckMessage.parse(good),
            StreamDeckMessage(v: 1, key: "k", ask: 7, project: 3, option: 0, nonce: "n", at: 1_700_000_000, mac: "00"))

        // The limit counts bytes: spaces after the object keep it valid JSON.
        let padding = StreamDeckMessage.maxBytes - good.utf8.count
        XCTAssertNotNil(StreamDeckMessage.parse(good + String(repeating: " ", count: padding)), "4096 bytes")
        XCTAssertNil(StreamDeckMessage.parse(good + String(repeating: " ", count: padding + 1)), "4097 bytes")
        let wide = good.replacingOccurrences(of: #""k""#, with: "\"\(String(repeating: "я", count: 2048))\"")
        XCTAssertLessThan(wide.count, StreamDeckMessage.maxBytes)
        XCTAssertNil(StreamDeckMessage.parse(wide), "over 4096 bytes in fewer characters")

        XCTAssertNil(StreamDeckMessage.parse(""), "empty")
        XCTAssertNil(StreamDeckMessage.parse("not json"), "not JSON")
        XCTAssertNil(StreamDeckMessage.parse("[\(good)]"), "not an object")
        XCTAssertNil(
            StreamDeckMessage.parse(good.replacingOccurrences(of: #""project":3,"#, with: "")), "a missing field")
        XCTAssertNil(
            StreamDeckMessage.parse(good.replacingOccurrences(of: #""ask":7"#, with: #""ask":"7""#)), "a string ask")
    }
}
