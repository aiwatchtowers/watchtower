import Foundation
import WatchtowerKit
import WatchtowerSync
import XCTest

/// The `watchman_session` record as the tower's `watchmanSessionPayload` writes it.
final class WatchmanSessionDecodingTests: XCTestCase {
    private func decode(_ json: String) throws -> WatchmanSession {
        try WatchmanSession.decode(payload: Data(json.utf8))
    }

    func testWholeRecord() throws {
        let record = try decode("""
        {"session_id":412,"target_id":318,"armed":true,"since":1765000000,"armed_by":"phone","instruction":"Be brief",
        "goal":{"target_id":318,"text":"Export","revision":3,"reached_at":1765000100,"criteria":[
          {"id":1,"text":"Tests pass","verdict":"not_met","why":"Two fail","evidence":[{"kind":"test","ref":"a_test.go","label":"A"}]}]},
        "merging":{"value":"umbrella","source":"project"},
        "progress":{"target_id":318,"met":2,"total":5,"merged":4,"tasks":7,"running":2,"rounds_today":3,"decisions":9,"corrections":1,
          "items":[{"target_id":5,"title":"Atomic","stage":"review","blocked":false,"now":"go test","changed_at":1765000000,
            "session_id":412,"rounds":[{"start":1765000000,"end":1765000060,"sent_back":true},{"start":1765000090,"sent_back":false}]}],
          "timeline":[{"at":1765000000,"kind":"criterion","text":"Not met","ref":"criterion:1"}]},
        "journal":[{"at":1765000030,"kind":"watchman","text":"Which cache? → SQLite","ref":"item:7"}]}
        """)
        XCTAssertEqual(record.since, Date(timeIntervalSince1970: 1_765_000_000))
        XCTAssertTrue(record.hasOwnArming)
        XCTAssertEqual(record.instruction, "Be brief")
        XCTAssertEqual(record.goal?.criteria.first?.verdict, .notMet)
        XCTAssertEqual(record.goal?.criteria.first?.evidence.first?.ref, "a_test.go")
        XCTAssertEqual(record.goal?.reachedAt, Date(timeIntervalSince1970: 1_765_000_100))
        XCTAssertEqual(record.merging, .stored(.umbrella))
        XCTAssertEqual(record.progress?.items.first?.rounds.map(\.sentBack), [true, false])
        XCTAssertNil(record.progress?.items.first?.rounds.last?.end)
        XCTAssertEqual(record.progress?.timeline.first?.ref, "criterion:1")
        XCTAssertEqual(record.journal?.map(\.ref), ["item:7"], "the session's own journal, apart from the goal's timeline")
    }

    func testSmallestRecord() throws {
        let record = try decode(#"{"session_id":1,"target_id":0,"armed":false,"merging":{"value":"all","source":"default"}}"#)
        XCTAssertEqual(record.merging, .notSet)
        XCTAssertNil(record.goal)
        XCTAssertNil(record.progress)
        XCTAssertNil(record.journal, "no journal field: the tower did not read it (an older tower, or a failed read)")
        XCTAssertFalse(record.hasOwnArming)
    }

    /// A read journal with nothing today is an empty list, not "unavailable".
    func testEmptyJournalIsReadButEmpty() throws {
        let record = try decode(#"{"session_id":1,"target_id":0,"armed":false,"merging":{"value":"all","source":"default"},"journal":[]}"#)
        XCTAssertEqual(record.journal, [])
    }

    /// Anything that is not plainly a stored or an unset choice is no choice.
    func testMergingThatDoesNotReadIsUnknown() throws {
        for merging in [
            "", #","merging":null"#, #","merging":{}"#, #","merging":"all""#, #","merging":{"value":"","source":""}"#,
            #","merging":{"value":"sometimes","source":"project"}"#, #","merging":{"value":"all","source":"team"}"#
        ] {
            let record = try decode(#"{"session_id":1,"target_id":0,"armed":false\#(merging)}"#)
            XCTAssertEqual(record.merging, .unknown, merging)
        }
    }
}
