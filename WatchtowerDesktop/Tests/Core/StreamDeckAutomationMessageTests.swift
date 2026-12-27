import CryptoKit
import Foundation
import GRDB
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// The signed Stream Deck automation start, version 4, and which automations a
/// key shows and how it starts one. Both fixtures are shared with the plugin's
/// Node tests, so the two sides cannot drift.
final class StreamDeckAutomationMessageTests: XCTestCase {
    private struct Fixture: Decodable {
        struct Example: Decodable {
            let label: String
            let confirmedHash: String
            let message: StreamDeckAutomationMessage

            private enum CodingKeys: String, CodingKey {
                case label
                case confirmedHash = "confirmed_hash"
            }

            init(from decoder: Decoder) throws {
                let container = try decoder.container(keyedBy: CodingKeys.self)
                label = try container.decode(String.self, forKey: .label)
                confirmedHash = try container.decode(String.self, forKey: .confirmedHash)
                message = try StreamDeckAutomationMessage(from: decoder)
            }
        }

        /// The signing key, base64url text as the Keychain holds it.
        let key: String
        let automationExamples: [Example]

        private enum CodingKeys: String, CodingKey {
            case key
            case automationExamples = "automation_examples"
        }

        func signingKey() throws -> Data { try XCTUnwrap(CompanyBundle.decodeBase64URL(key)) }
    }

    private struct KeyFixture: Decodable {
        let cases: [KeyCase]
    }

    private struct KeyCase: Decodable {
        struct Expect: Decodable, Equatable {
            let startable: Bool
            let form: String
            let asksFirst: Bool
            let label: String

            private enum CodingKeys: String, CodingKey {
                case startable, form, label
                case asksFirst = "asks_first"
            }
        }

        let name: String
        /// Columns of `automations`.
        let row: [String: Column]
        let expect: Expect
    }

    private enum Column: Decodable {
        case null
        case int(Int64)
        case text(String)

        init(from decoder: Decoder) throws {
            let container = try decoder.singleValueContainer()
            if container.decodeNil() {
                self = .null
            } else if let value = try? container.decode(Int64.self) {
                self = .int(value)
            } else {
                self = .text(try container.decode(String.self))
            }
        }

        var value: DatabaseValue {
            switch self {
            case .null: .null
            case .int(let value): value.databaseValue
            case .text(let value): value.databaseValue
            }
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

    private let good =
        #"{"v":4,"key":"k","automation":7,"confirmed":0,"nonce":"n","at":1700000000,"mac":"00"}"#
    private let goodMessage = StreamDeckAutomationMessage(
        v: 4, key: "k", automation: 7, confirmed: 0, nonce: "n", at: 1_700_000_000, mac: "00")

    func testEveryAutomationExampleVerifies() throws {
        let fixture = try fixture()
        let key = try fixture.signingKey()
        XCTAssertEqual(fixture.automationExamples.count, 4)
        XCTAssertEqual(Set(fixture.automationExamples.map(\.message.confirmed)), [0, 1])
        for example in fixture.automationExamples {
            XCTAssertTrue(
                example.message.hasValidMAC(key: key, label: example.label, confirmedHash: example.confirmedHash),
                "automation \(example.message.automation)")
        }
    }

    func testAnyChangedAutomationFieldFails() throws {
        let fixture = try fixture()
        let key = try fixture.signingKey()
        let example = try XCTUnwrap(fixture.automationExamples.first)
        let good = example.message
        let label = example.label
        let hash = example.confirmedHash
        XCTAssertTrue(good.hasValidMAC(key: key, label: label, confirmedHash: hash), "unchanged")
        func changed(
            v: Int? = nil,
            key: String? = nil,
            automation: Int64? = nil,
            confirmed: Int? = nil,
            nonce: String? = nil,
            at: Int64? = nil,
            mac: String? = nil
        ) -> StreamDeckAutomationMessage {
            StreamDeckAutomationMessage(
                v: v ?? good.v, key: key ?? good.key, automation: automation ?? good.automation,
                confirmed: confirmed ?? good.confirmed, nonce: nonce ?? good.nonce, at: at ?? good.at,
                mac: mac ?? good.mac)
        }
        let messages: [(String, StreamDeckAutomationMessage)] = [
            ("v", changed(v: 3)),
            ("key", changed(key: "11111111-1111-4111-8111-111111111112")),
            ("automation", changed(automation: good.automation + 1)),
            ("confirmed", changed(confirmed: 1 - good.confirmed)),
            ("nonce", changed(nonce: "00000000-0000-4000-8000-000000000009")),
            ("at", changed(at: good.at + 1)),
            ("mac in upper case", changed(mac: good.mac.uppercased())),
            ("mac too short", changed(mac: String(good.mac.dropLast(2)))),
            ("empty mac", changed(mac: ""))
        ]
        for (field, message) in messages {
            XCTAssertFalse(message.hasValidMAC(key: key, label: label, confirmedHash: hash), field)
        }
        XCTAssertFalse(good.hasValidMAC(key: key, label: label + " ", confirmedHash: hash), "label")
        XCTAssertFalse(good.hasValidMAC(key: key, label: label, confirmedHash: hash + "0"), "confirmed hash")
        XCTAssertFalse(
            good.hasValidMAC(key: Data(key.reversed()), label: label, confirmedHash: hash), "signing key")
    }

    /// Each kind reads its own values signed under every kind's name, so only
    /// the first signed field tells the kinds apart.
    func testAMACOfOneKindFailsForTheOthers() throws {
        let key = try fixture().signingKey()
        let kinds: [(name: String, rest: [String], verifies: (String) -> Bool)] = [
            ("watchtower-deck-answer", ["4", "k", "7", "3", "q", "0", "yes", "n", "1700000000"], { mac in
                StreamDeckMessage(v: 4, key: "k", ask: 7, project: 3, option: 0, nonce: "n", at: 1_700_000_000, mac: mac)
                    .hasValidMAC(key: key, questionID: "q", label: "yes")
            }),
            ("watchtower-deck-review", ["4", "k", "7", "3", "spec", "t", "approved", "n", "1700000000"], { mac in
                StreamDeckReviewMessage(
                    v: 4, key: "k", ask: 7, project: 3, verdict: "approved", nonce: "n", at: 1_700_000_000, mac: mac)
                    .hasValidMAC(key: key, docType: "spec", title: "t")
            }),
            ("watchtower-deck-permission", ["4", "k", "7", "3", "Bash", "ls", "allow", "n", "1700000000"], { mac in
                StreamDeckPermissionMessage(
                    v: 4, key: "k", request: 7, session: 3, behavior: .allow, nonce: "n", at: 1_700_000_000, mac: mac)
                    .hasValidMAC(key: key, toolName: "Bash", summary: "ls")
            }),
            ("watchtower-deck-automation", ["4", "k", "7", "Nightly check", "h1", "0", "n", "1700000000"], { mac in
                StreamDeckAutomationMessage(
                    v: 4, key: "k", automation: 7, confirmed: 0, nonce: "n", at: 1_700_000_000, mac: mac)
                    .hasValidMAC(key: key, label: "Nightly check", confirmedHash: "h1")
            })
        ]
        for reader in kinds {
            for signer in kinds {
                XCTAssertEqual(
                    reader.verifies(sign([signer.name] + reader.rest, key: key)), reader.name == signer.name,
                    "\(signer.name) MAC on \(reader.name)")
            }
        }
    }

    func testAWrongConfirmedAMissingFieldOrAnOversizedMessageIsRefused() throws {
        XCTAssertEqual(StreamDeckAutomationMessage.parse(good), goodMessage)
        XCTAssertEqual(StreamDeckPress.parse(good), .automation(goodMessage))
        XCTAssertNotNil(StreamDeckPress.parse(good.replacingOccurrences(of: #""confirmed":0"#, with: #""confirmed":1"#)))
        for confirmed in ["2", "-1", #""1""#, "true", "false", "null"] {
            let raw = good.replacingOccurrences(of: #""confirmed":0"#, with: "\"confirmed\":\(confirmed)")
            XCTAssertNil(StreamDeckAutomationMessage.parse(raw), "confirmed \(confirmed)")
            XCTAssertNil(StreamDeckPress.parse(raw), "confirmed \(confirmed)")
        }

        let fields = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(good.utf8)) as? [String: Any])
        XCTAssertEqual(fields.count, 7)
        for name in fields.keys {
            let rest = try JSONSerialization.data(withJSONObject: fields.filter { $0.key != name })
            let raw = try XCTUnwrap(String(bytes: rest, encoding: .utf8))
            XCTAssertNil(StreamDeckAutomationMessage.parse(raw), "no \(name)")
            XCTAssertNil(StreamDeckPress.parse(raw), "no \(name)")
        }

        // The limit counts bytes: spaces after the object keep it valid JSON.
        let padding = StreamDeckMessage.maxBytes - good.utf8.count
        let full = good + String(repeating: " ", count: padding)
        XCTAssertEqual(StreamDeckPress.parse(full), .automation(goodMessage), "4096 bytes")
        XCTAssertNil(StreamDeckAutomationMessage.parse(full + " "), "4097 bytes")
        XCTAssertNil(StreamDeckPress.parse(full + " "), "4097 bytes")

        for version in ["5", #""4""#] {
            let raw = good.replacingOccurrences(of: #""v":4"#, with: "\"v\":\(version)")
            XCTAssertNil(StreamDeckPress.parse(raw), "version \(version)")
        }
    }

    func testVersionsOneToThreeStillParse() {
        let answer = #"{"v":1,"key":"k","ask":7,"project":3,"option":0,"nonce":"n","at":1700000000,"mac":"00"}"#
        let review =
            #"{"v":2,"key":"k","ask":7,"project":3,"verdict":"approved","nonce":"n","at":1700000000,"mac":"00"}"#
        let permission =
            #"{"v":3,"key":"k","request":7,"session":3,"behavior":"allow","nonce":"n","at":1700000000,"mac":"00"}"#
        XCTAssertEqual(
            StreamDeckPress.parse(answer),
            .answer(StreamDeckMessage(
                v: 1, key: "k", ask: 7, project: 3, option: 0, nonce: "n", at: 1_700_000_000, mac: "00")))
        XCTAssertEqual(
            StreamDeckPress.parse(review),
            .review(StreamDeckReviewMessage(
                v: 2, key: "k", ask: 7, project: 3, verdict: "approved", nonce: "n", at: 1_700_000_000, mac: "00")))
        XCTAssertEqual(
            StreamDeckPress.parse(permission),
            .permission(StreamDeckPermissionMessage(
                v: 3, key: "k", request: 7, session: 3, behavior: .allow, nonce: "n", at: 1_700_000_000, mac: "00")))
        // Each version reads its own fields only.
        for (raw, version) in [(answer, 1), (review, 2), (permission, 3)] {
            XCTAssertNil(
                StreamDeckPress.parse(raw.replacingOccurrences(of: "\"v\":\(version)", with: #""v":4"#)),
                "version \(version) as 4")
            XCTAssertNil(
                StreamDeckPress.parse(good.replacingOccurrences(of: #""v":4"#, with: "\"v\":\(version)")),
                "version 4 as \(version)")
        }
    }

    func testEverySharedAutomationCase() throws {
        let cases = try JSONDecoder().decode(KeyFixture.self, from: testdata("automation-keys.json")).cases
        XCTAssertEqual(Set(cases.map(\.name)).count, cases.count, "each case has its own name")
        XCTAssertEqual(Set(cases.map(\.expect.form)), ["none", "readable", "unreadable"])
        for item in cases {
            let automation = try stored(item.row)
            let blank = QuickRunRow(
                id: automation.id, name: "", group: .personal, kind: .manual, asksFirst: false, state: .runnable,
                lastRun: nil)
            let row = QuickRunCatalog.current(blank, automation: automation)
            let form = row.formUnreadable ? "unreadable" : row.inputs.isEmpty ? "none" : "readable"
            let got = KeyCase.Expect(
                startable: automation.isDeckStartable, form: form, asksFirst: row.confirmsFirst,
                label: automation.deckLabel)
            XCTAssertEqual(got, item.expect, item.name)
            // The MAC signs bytes; `==` holds composed and decomposed text equal.
            XCTAssertEqual(Array(got.label.utf8), Array(item.expect.label.utf8), item.name)
        }
    }

    /// `columns` stored in an empty test database and read back as the app
    /// reads an automation.
    private func stored(_ columns: [String: Column]) throws -> Automation {
        let names = columns.keys.sorted()
        let marks = Array(repeating: "?", count: names.count).joined(separator: ", ")
        let values = names.compactMap { columns[$0]?.value }
        return try TestDatabase.create().write { db in
            try db.execute(
                sql: "INSERT INTO automations (\(names.joined(separator: ", "))) VALUES (\(marks))",
                arguments: StatementArguments(values))
            return try XCTUnwrap(AutomationQueries.fetchAutomation(db, id: db.lastInsertedRowID))
        }
    }
}
