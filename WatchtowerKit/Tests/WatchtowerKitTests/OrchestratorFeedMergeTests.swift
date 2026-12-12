import Foundation
import XCTest
@testable import WatchtowerKit

/// `OrchestratorFeed.merge` puts the `orchestrator_feed` and `orchestrator_chat` records into one list by the hub's
/// order (orchestrator spec §5, §6.6); either record may be missing or garbled and the other one still shows.
final class OrchestratorFeedMergeTests: XCTestCase {
    static func message(_ id: Int64, at: String, key: String? = nil, text: String = "hi", role: String = "user") -> String {
        """
        {"id":"m\(id)","at":"\(at)","kind":"message","sort_key":"\(key ?? at)",
        "message":{"message_id":\(id),"role":"\(role)","text":"\(text)","status":"done","turn_id":"t1"}}
        """
    }

    static func watchman(_ id: Int64, at: String, key: String? = nil) -> String {
        """
        {"id":"w\(id)","at":"\(at)","kind":"watchman","sort_key":"\(key ?? at)",
        "watchman":{"session_id":57,"target_id":3,"session_title":"feature/billing","day":"2026-12-12",
        "items":[{"id":\(id),"source":"item","at":"\(at)","kind":"question","state":"finished","outcome":"decided"}]}}
        """
    }

    static func record(_ entries: [String], chat: Bool = false) -> Data {
        let head = chat
            ? #"{"workbench_id":7,"conversation_id":12,"turn_running":true,"#
                + #""now":{"body":"Two sessions run.","built_at":"2026-12-12T14:02:00Z","error":"","paused":false},"#
            : #"{"workbench_id":7,"#
        return Data((head + #""entries":["# + entries.joined(separator: ",") + "]}").utf8)
    }

    func testBothRecordsInOneOrder() {
        let log = Self.record([
            Self.watchman(1, at: "2026-12-12T10:00:00Z"), Self.watchman(2, at: "2026-12-12T12:00:00.5Z")
        ])
        let chat = Self.record([Self.message(1, at: "2026-12-12T11:00:00.123456789Z")], chat: true)
        XCTAssertEqual(OrchestratorFeed.merge(log: log, chat: chat).map(\.id), ["w1", "m1", "w2"])
        let read = OrchestratorRecord.decode(chat)
        XCTAssertEqual(read?.conversationID, 12)
        XCTAssertEqual(read?.turnRunning, true)
        XCTAssertEqual(read?.now?.body, "Two sessions run.")
    }

    func testEitherRecordMissing() {
        let log = Self.record([Self.watchman(1, at: "2026-12-12T10:00:00Z")])
        let chat = Self.record([Self.message(1, at: "2026-12-12T11:00:00Z")], chat: true)
        XCTAssertEqual(OrchestratorFeed.merge(log: log, chat: nil).map(\.id), ["w1"])
        XCTAssertEqual(OrchestratorFeed.merge(log: nil, chat: chat).map(\.id), ["m1"])
        XCTAssertEqual(OrchestratorFeed.merge(log: nil, chat: nil), [])
    }

    /// Equal sort keys (or none) fall back to the time, then the id.
    func testEqualTimes() {
        let at = "2026-12-12T10:00:00Z"
        let log = Self.record([Self.watchman(2, at: at, key: "k"), Self.watchman(1, at: at, key: "k")])
        let chat = Self.record([Self.message(3, at: at, key: "k")], chat: true)
        XCTAssertEqual(OrchestratorFeed.merge(log: log, chat: chat).map(\.id), ["m3", "w1", "w2"])
    }

    /// The hub's sort key orders entries whose times would not (its kind rank within one nanosecond).
    func testSortKeyWins() {
        let at = "2026-12-12T10:00:00Z"
        let chat = Self.record([Self.message(2, at: at, key: "1.0"), Self.message(1, at: at, key: "1.1")], chat: true)
        XCTAssertEqual(OrchestratorFeed.merge(log: nil, chat: chat).map(\.id), ["m2", "m1"])
    }

    func testUnknownKindSkipped() {
        let chat = Self.record([
            #"{"id":"x1","at":"2026-12-12T09:00:00Z","kind":"hologram","sort_key":"a","hologram":{}}"#,
            Self.message(1, at: "2026-12-12T10:00:00Z"),
            #"{"id":"a1","at":"2026-12-12T09:30:00Z","kind":"action","sort_key":"b"}"#
        ], chat: true)
        XCTAssertEqual(
            OrchestratorFeed.merge(log: nil, chat: chat).map(\.id), ["m1"],
            "an unknown kind, and a known one without its body, hide only themselves"
        )
    }

    func testGarbledRecordLeavesTheOther() {
        let log = Self.record([Self.watchman(1, at: "2026-12-12T10:00:00Z")])
        XCTAssertEqual(OrchestratorFeed.merge(log: log, chat: Data("{\"workbench_id\":".utf8)).map(\.id), ["w1"])
        XCTAssertEqual(OrchestratorFeed.merge(log: Data("garbage".utf8), chat: nil), [])
    }

    func testSameEntryInBothShowsOnce() {
        let entry = Self.message(1, at: "2026-12-12T10:00:00Z")
        XCTAssertEqual(
            OrchestratorFeed.merge(log: Self.record([entry]), chat: Self.record([entry], chat: true)).map(\.id), ["m1"]
        )
    }

    func testActionResultAndMergeCard() throws {
        let chat = Self.record([
            #"""
            {"id":"a5","at":"2026-12-12T10:00:00Z","kind":"action","sort_key":"a",
            "action":{"action_id":5,"tool":"take_back","args_json":"{}","reason":"","status":"applied",
            "result_json":"{\"line\":\"Took back #57\",\"session_id\":57,\"undo_until\":\"2026-12-12T10:00:38Z\"}",
            "error":"","turn_id":"t1","cleared":false,"moved_from":0,"undo":{"kind":"take_back","undone_at":""}}}
            """#,
            #"""
            {"id":"g1","at":"2026-12-12T10:01:00Z","kind":"merge","sort_key":"b",
            "merge":{"item_id":9,"session_id":57,"target_id":3,"since":"2026-12-12T10:01:00Z",
            "card":{"pr":0,"base":"main","branch":"feature/billing","title":"Billing","has_ci":false,
            "not_landed_at":"2026-12-12T10:05:00Z"},"ask":""}}
            """#
        ], chat: true)
        let entries = OrchestratorFeed.merge(log: nil, chat: chat)
        guard case let .action(action) = entries.first?.body else { return XCTFail("no action") }
        XCTAssertEqual(action.result?.line, "Took back #57")
        XCTAssertEqual(action.result?.sessionID, 57)
        XCTAssertEqual(action.result?.undoUntil, OrchestratorTime.parse("2026-12-12T10:00:38Z"))
        XCTAssertEqual(action.undo?.kind, "take_back")
        guard case let .merge(merge) = entries.last?.body else { return XCTFail("no merge") }
        XCTAssertEqual(merge.card.pr, 0)
        XCTAssertFalse(merge.card.hasCI)
        XCTAssertEqual(merge.card.notLandedAt, "2026-12-12T10:05:00Z")
    }

    /// Only some entries carry the hub's key (an older tower): still one total order — time, then key ("" first),
    /// then id — whatever order the entries come in. The old rule (key only when both have one, else time, then id)
    /// made a cycle here: m1 < m2 by id, m2 < m3 by id, m3 < m1 by key.
    func testMixedSortKeysAreOneOrder() {
        let at = "2026-12-12T10:00:00Z"
        let ns = "1797069600000000000"
        let entries = [
            Self.message(1, at: at, key: ns + ".1.00000000000000000001.m1"),
            Self.message(2, at: at, key: ""),
            Self.message(3, at: at, key: ns + ".0.00000000000000000003.m3")
        ]
        for order in [[0, 1, 2], [2, 1, 0], [1, 2, 0], [2, 0, 1], [0, 2, 1], [1, 0, 2]] {
            let chat = Self.record(order.map { entries[$0] }, chat: true)
            XCTAssertEqual(OrchestratorFeed.merge(log: nil, chat: chat).map(\.id), ["m2", "m3", "m1"], "input order \(order)")
        }
    }

    /// A far-future `at` on an entry without a key orders after the rest instead of overflowing nanoseconds.
    func testFarFutureTimeDoesNotOverflow() {
        let entries = [
            Self.message(1, at: "9999-12-31T00:00:00Z", key: ""),
            Self.message(2, at: "2026-12-12T10:00:00Z", key: "1797069600000000000.0.00000000000000000002.m2")
        ]
        let chat = Self.record(entries, chat: true)
        XCTAssertEqual(OrchestratorFeed.merge(log: nil, chat: chat).map(\.id), ["m2", "m1"])
    }

    /// Before 1970 a key's nanoseconds and a keyless `at` split into seconds the same way (floored, a fraction
    /// never negative): -1.5 s keyed stands before -1.4 s keyless.
    func testPre1970KeyedAndKeylessAgree() {
        let entries = [
            Self.message(1, at: "1969-12-31T23:59:58.600Z", key: ""),
            Self.message(2, at: "1969-12-31T23:59:58.500Z", key: "-1500000000.0.00000000000000000002.m2")
        ]
        for order in [entries, entries.reversed()] {
            XCTAssertEqual(OrchestratorFeed.merge(log: nil, chat: Self.record(order, chat: true)).map(\.id), ["m2", "m1"])
        }
    }

    /// The merge card's Open PR link: an http(s) page opens; none, an empty one or another scheme is no link.
    func testMergeCardPRURL() throws {
        func card(_ extra: String) throws -> OrchestratorMerge.Card {
            let json = #"{"pr":12,"base":"main","branch":"feature/billing","title":"B""# + extra + "}"
            return try JSONDecoder().decode(OrchestratorMerge.Card.self, from: Data(json.utf8))
        }
        XCTAssertEqual(try card(#","pr_url":"https://github.com/acme/acme-web/pull/12""#).prURL?.absoluteString,
                       "https://github.com/acme/acme-web/pull/12")
        XCTAssertNil(try card("").prURL)
        XCTAssertNil(try card(#","pr_url":"""#).prURL)
        XCTAssertNil(try card(#","pr_url":"javascript:alert(1)""#).prURL)
    }

    /// One default for a card without `has_ci`, decoded or built: no CI claimed.
    func testHasCIDefaultIsOne() throws {
        let decoded = try JSONDecoder().decode(OrchestratorMerge.Card.self, from: Data(#"{"pr":1,"base":"main","branch":"b","title":"t"}"#.utf8))
        let built = OrchestratorMerge.Card(pr: 1, base: "main", branch: "b", title: "t")
        XCTAssertEqual(decoded, built)
        XCTAssertFalse(built.hasCI)
    }
}
