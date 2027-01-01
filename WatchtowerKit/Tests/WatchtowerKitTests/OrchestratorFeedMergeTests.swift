import Foundation
import XCTest
@testable import WatchtowerKit

/// `OrchestratorFeed.entries` reads the `orchestrator_feed` record (the Watchman groups and the merge cards) in the
/// hub's order (orchestrator spec §5, §6.6). The console's `orchestrator_chat` went with #3058: its entry kinds
/// (`message`, `action`, `coach`) read as unknown and hide only themselves.
final class OrchestratorFeedMergeTests: XCTestCase {
    static func watchman(_ id: Int64, at: String, key: String? = nil) -> String {
        """
        {"id":"w\(id)","at":"\(at)","kind":"watchman","sort_key":"\(key ?? at)",
        "watchman":{"session_id":57,"target_id":3,"session_title":"feature/billing","day":"2026-12-12",
        "items":[{"id":\(id),"source":"item","at":"\(at)","kind":"question","state":"finished","outcome":"decided"}]}}
        """
    }

    static func merge(_ id: Int64, at: String, key: String? = nil) -> String {
        """
        {"id":"g\(id)","at":"\(at)","kind":"merge","sort_key":"\(key ?? at)",
        "merge":{"item_id":\(id),"session_id":57,"target_id":3,"since":"\(at)",
        "card":{"pr":0,"base":"main","branch":"feature/billing","title":"Billing","has_ci":false,
        "not_landed_at":"2026-12-12T10:05:00Z"},"ask":""}}
        """
    }

    static func record(_ entries: [String]) -> OrchestratorRecord? {
        OrchestratorRecord.decode(Data((#"{"workbench_id":7,"more":true,"entries":["# + entries.joined(separator: ",") + "]}").utf8))
    }

    func testOneRecordInTheHubsOrder() {
        let record = Self.record([
            Self.watchman(2, at: "2026-12-12T12:00:00.5Z"), Self.merge(1, at: "2026-12-12T11:00:00.123456789Z"),
            Self.watchman(1, at: "2026-12-12T10:00:00Z")
        ])
        XCTAssertEqual(OrchestratorFeed.entries(record).map(\.id), ["w1", "g1", "w2"])
        XCTAssertEqual(record?.workbenchID, 7)
        XCTAssertEqual(record?.more, true)
    }

    func testMissingRecordHasNoEntries() {
        XCTAssertEqual(OrchestratorFeed.entries(nil), [])
    }

    /// Equal sort keys (or none) fall back to the time, then the id.
    func testEqualTimes() {
        let at = "2026-12-12T10:00:00Z"
        let record = Self.record([Self.watchman(2, at: at, key: "k"), Self.merge(3, at: at, key: "k"), Self.watchman(1, at: at, key: "k")])
        XCTAssertEqual(OrchestratorFeed.entries(record).map(\.id), ["g3", "w1", "w2"])
    }

    /// The hub's sort key orders entries whose times would not (its kind rank within one nanosecond).
    func testSortKeyWins() {
        let at = "2026-12-12T10:00:00Z"
        let record = Self.record([Self.watchman(2, at: at, key: "1.0"), Self.watchman(1, at: at, key: "1.1")])
        XCTAssertEqual(OrchestratorFeed.entries(record).map(\.id), ["w2", "w1"])
    }

    /// An unknown kind, the console's kinds an older Mac may still write, and a known kind without its body hide only
    /// themselves.
    func testUnknownKindSkipped() {
        let record = Self.record([
            #"{"id":"x1","at":"2026-12-12T09:00:00Z","kind":"hologram","sort_key":"a","hologram":{}}"#,
            Self.watchman(1, at: "2026-12-12T10:00:00Z"),
            #"""
            {"id":"m1","at":"2026-12-12T09:10:00Z","kind":"message","sort_key":"b",
            "message":{"message_id":1,"role":"user","text":"hi","status":"done","turn_id":"t1"}}
            """#,
            #"{"id":"a1","at":"2026-12-12T09:20:00Z","kind":"action","sort_key":"c","action":{"action_id":1,"tool":"x","status":"applied"}}"#,
            #"{"id":"c1","at":"2026-12-12T09:30:00Z","kind":"coach","sort_key":"d","coach":{"proposal_id":1,"title":"t","why":"w"}}"#,
            #"{"id":"g2","at":"2026-12-12T09:40:00Z","kind":"merge","sort_key":"e"}"#
        ])
        XCTAssertEqual(OrchestratorFeed.entries(record).map(\.id), ["w1"])
    }

    /// A record that does not decode is no record; the console fields an older Mac's record carries are ignored.
    func testGarbledRecord() {
        XCTAssertNil(OrchestratorRecord.decode(Data("{\"workbench_id\":".utf8)))
        XCTAssertNil(OrchestratorRecord.decode(Data("garbage".utf8)))
        let old = Data(#"""
        {"workbench_id":7,"conversation_id":12,"turn_running":true,"now":{"body":"Two sessions run."},"entries":[]}
        """#.utf8)
        XCTAssertEqual(OrchestratorRecord.decode(old)?.entries, [])
    }

    func testRepeatedIDShowsOnce() {
        let entry = Self.merge(1, at: "2026-12-12T10:00:00Z")
        XCTAssertEqual(OrchestratorFeed.entries(Self.record([entry, entry])).map(\.id), ["g1"])
    }

    func testMergeCard() throws {
        let entries = OrchestratorFeed.entries(Self.record([Self.merge(9, at: "2026-12-12T10:01:00Z")]))
        guard case let .merge(merge) = entries.first?.body else { return XCTFail("no merge") }
        XCTAssertEqual(merge.itemID, 9)
        XCTAssertEqual(merge.sessionID, 57)
        XCTAssertEqual(merge.card.pr, 0)
        XCTAssertFalse(merge.card.hasCI)
        XCTAssertEqual(merge.card.notLandedAt, "2026-12-12T10:05:00Z")
    }

    /// Only some entries carry the hub's key (an older tower): still one total order — time, then key ("" first),
    /// then id — whatever order the entries come in. The old rule (key only when both have one, else time, then id)
    /// made a cycle here: w1 < w2 by id, w2 < w3 by id, w3 < w1 by key.
    func testMixedSortKeysAreOneOrder() {
        let at = "2026-12-12T10:00:00Z"
        let ns = "1797069600000000000"
        let entries = [
            Self.watchman(1, at: at, key: ns + ".1.00000000000000000001.w1"),
            Self.watchman(2, at: at, key: ""),
            Self.watchman(3, at: at, key: ns + ".0.00000000000000000003.w3")
        ]
        for order in [[0, 1, 2], [2, 1, 0], [1, 2, 0], [2, 0, 1], [0, 2, 1], [1, 0, 2]] {
            let record = Self.record(order.map { entries[$0] })
            XCTAssertEqual(OrchestratorFeed.entries(record).map(\.id), ["w2", "w3", "w1"], "input order \(order)")
        }
    }

    /// A far-future `at` on an entry without a key orders after the rest instead of overflowing nanoseconds.
    func testFarFutureTimeDoesNotOverflow() {
        let record = Self.record([
            Self.watchman(1, at: "9999-12-31T00:00:00Z", key: ""),
            Self.watchman(2, at: "2026-12-12T10:00:00Z", key: "1797069600000000000.0.00000000000000000002.w2")
        ])
        XCTAssertEqual(OrchestratorFeed.entries(record).map(\.id), ["w2", "w1"])
    }

    /// Before 1970 a key's nanoseconds and a keyless `at` split into seconds the same way (floored, a fraction
    /// never negative): -1.5 s keyed stands before -1.4 s keyless.
    func testPre1970KeyedAndKeylessAgree() {
        let entries = [
            Self.watchman(1, at: "1969-12-31T23:59:58.600Z", key: ""),
            Self.watchman(2, at: "1969-12-31T23:59:58.500Z", key: "-1500000000.0.00000000000000000002.w2")
        ]
        for order in [entries, entries.reversed()] {
            XCTAssertEqual(OrchestratorFeed.entries(Self.record(order)).map(\.id), ["w2", "w1"])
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

    /// `settle_held` says why a "Settle anyway" waits; a check that replaced the settle, or a card without the key (an
    /// older tower), says nothing.
    func testHeldSettleSaysWhy() throws {
        func line(_ extra: String, ask: String) throws -> String? {
            let json = #"{"item_id":9,"card":{"pr":0,"base":"main","branch":"b","title":"t""# + extra + #"},"ask":""# + ask + "\"}"
            return try JSONDecoder().decode(OrchestratorMerge.self, from: Data(json.utf8)).heldSettleLine
        }
        XCTAssertEqual(try line(#","settle_held":true"#, ask: "settle"),
                       "Not settled yet: Watchman could not read the umbrella task's repository. It keeps trying.")
        XCTAssertNil(try line(#","settle_held":true"#, ask: "check"))
        XCTAssertNil(try line(#","settle_held":true"#, ask: ""))
        XCTAssertNil(try line("", ask: "settle"))
    }

    /// Why the merge is the owner's is read as the tower wrote it, an unknown word too; a card without the key (an
    /// older tower) has none.
    func testReasonDecodes() throws {
        func reason(_ extra: String) throws -> String {
            let json = #"{"pr":12,"base":"main","branch":"b","title":"t""# + extra + "}"
            return try JSONDecoder().decode(OrchestratorMerge.Card.self, from: Data(json.utf8)).reason
        }
        XCTAssertEqual(try reason(#","reason":"owner_wrote""#), "owner_wrote")
        XCTAssertEqual(try reason(#","reason":"later_reason""#), "later_reason")
        XCTAssertEqual(try reason(""), "")
        // Only a string is a reason: `null` or another type is none, and the card still reads.
        for other in ["null", "5", "true", #"{"kind":"owner_wrote"}"#, #"["owner_wrote"]"#] {
            XCTAssertEqual(try? reason(#","reason":"# + other), "", other)
        }
    }

    /// One default for a card without `has_ci`, decoded or built: no CI claimed.
    func testHasCIDefaultIsOne() throws {
        let decoded = try JSONDecoder().decode(OrchestratorMerge.Card.self, from: Data(#"{"pr":1,"base":"main","branch":"b","title":"t"}"#.utf8))
        let built = OrchestratorMerge.Card(pr: 1, base: "main", branch: "b", title: "t")
        XCTAssertEqual(decoded, built)
        XCTAssertFalse(built.hasCI)
    }
}
