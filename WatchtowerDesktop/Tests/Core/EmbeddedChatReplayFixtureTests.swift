import XCTest
@testable import WatchtowerCore

/// `internal/chat/testdata/embedded_replay_cases.json` pins Go's port of the
/// embedded replay (`chat.BuildEmbeddedReplay`, which the composed Tune turn
/// sends) to this Swift `EmbeddedChatReplay.block` every other embedded
/// surface sends: Go's `TestEmbeddedReplay_MatchesTheSwiftCases` reads the
/// same cases (dual path, spec 2026-11-28 "Where the prompt lives").
final class EmbeddedChatReplayFixtureTests: XCTestCase {
    private struct Fixture: Decodable {
        let cases: [Case]
    }

    private struct Case: Decodable {
        let name: String
        let rows: [Row]
        let turnID: String
        let prompt: String
        let cap: Int
        let historyTools: Bool
        let want: String?

        enum CodingKeys: String, CodingKey {
            case name, rows, prompt, cap, want
            case turnID = "turn_id"
            case historyTools = "history_tools"
        }
    }

    private struct Row: Decodable {
        let role: String
        let status: String
        let text: String
        let turnID: String

        enum CodingKeys: String, CodingKey {
            case role, status, text
            case turnID = "turn_id"
        }
    }

    private static func fixture() throws -> Fixture {
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // Core
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // WatchtowerDesktop
            .deletingLastPathComponent() // repo root
            .appendingPathComponent("internal/chat/testdata/embedded_replay_cases.json")
        return try JSONDecoder().decode(Fixture.self, from: Data(contentsOf: url))
    }

    func testMatchesTheGoCases() throws {
        let cases = try Self.fixture().cases
        XCTAssertGreaterThanOrEqual(cases.count, 9, "the send, Retry, new message and cap cases")
        for item in cases {
            let messages = item.rows.enumerated().map { index, row in
                ChatMessageRecord(id: Int64(index + 1), conversationID: 1, role: row.role, text: row.text,
                                  createdAt: Double(index), turnID: row.turnID, status: row.status)
            }
            let got = EmbeddedChatReplay.block(messages: messages, before: item.turnID, prompt: item.prompt,
                                               capCharacters: item.cap, historyTools: item.historyTools)
            XCTAssertEqual(got, item.want, item.name)
        }
    }
}
