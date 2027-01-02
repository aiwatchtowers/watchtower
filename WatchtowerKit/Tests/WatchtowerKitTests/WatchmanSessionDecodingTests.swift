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

    /// A sub-session covered through its parent names it; an older tower's record has no such key.
    func testCoveringSession() throws {
        let covered = try decode(#"{"session_id":14,"target_id":0,"armed":true,"armed_session_id":12,"merging":{"value":"all","source":"project"}}"#)
        XCTAssertEqual(covered.armedSessionID, 12)
        XCTAssertFalse(covered.hasOwnArming)
        let older = try decode(#"{"session_id":14,"target_id":0,"armed":true,"merging":{"value":"all","source":"project"}}"#)
        XCTAssertEqual(older.armedSessionID, 0)
        XCTAssertTrue(older.hasOwnArming)
    }

    /// A session another one of its goal stands for names that umbrella, and says when it waits for the owner; an older
    /// tower has neither key.
    func testUmbrellaAndWaitsForOwner() throws {
        let under = try decode("""
        {"session_id":14,"target_id":320,"armed":true,"armed_session_id":12,"umbrella_session_id":12,"waits_for_owner":true,
        "merging":{"value":"all","source":"project"}}
        """)
        XCTAssertEqual(under.umbrellaSessionID, 12)
        XCTAssertTrue(under.waitsForOwner)
        let without = try decode(#"{"session_id":12,"target_id":318,"armed":true,"merging":{"value":"all","source":"project"}}"#)
        XCTAssertEqual(without.umbrellaSessionID, 0)
        XCTAssertFalse(without.waitsForOwner)
    }

    /// The umbrella itself has the key with 0; without the key the tower is from before umbrellas.
    func testKnowsUmbrellasByTheKey() throws {
        for (key, umbrella, knows) in [
            ("", Int64(0), false), (#""umbrella_session_id":0,"#, 0, true), (#""umbrella_session_id":7,"#, 7, true)
        ] {
            let record = try decode(
                #"{"session_id":12,"target_id":318,"armed":true,\#(key)"merging":{"value":"all","source":"project"}}"#)
            XCTAssertEqual(record.umbrellaSessionID, umbrella, key)
            XCTAssertEqual(record.knowsUmbrellas, knows, key)
        }
        XCTAssertTrue(WatchmanSession(sessionID: 12).knowsUmbrellas)
    }

    /// Decisions, a criterion's history, drafted-from, and a task's Serves and Changes (task 10b).
    func testDecisionsHistoryServesAndChanges() throws {
        let record = try decode("""
        {"session_id":412,"target_id":318,"armed":true,"merging":{"value":"all","source":"project"},
        "goal":{"target_id":318,"text":"Export","revision":3,"drafted_from":318,
          "criteria":[{"id":1,"text":"Tests pass","verdict":"met",
            "history":[{"at":1765000000,"verdict":"open","by":"owner_edit","drafted_from":318},
                       {"at":1765000100,"verdict":"met","why":"All green","by":"judge"}]}],
          "decisions":[{"item_id":7,"message_id":91,"session_id":412,"kind":"ask","outcome":"answered","question":"Which cache?",
            "choice":"SQLite","decided_at":1765000200,"feedback":"corrected","feedback_text":"Redis","judgeable":true,
            "correction_problem":"its session is not running on this Mac"},
            {"item_id":6,"message_id":80,"session_id":412,"kind":"permission","outcome":"answered","question":"Run tests?",
            "choice":"Allow","decided_at":1765000150,"feedback":"corrected","feedback_text":"Ask me first","judgeable":true,
            "correction_sent_at":1765000300},
            {"item_id":5,"message_id":70,"session_id":412,"kind":"ask","outcome":"answered","question":"Keep v1?",
            "choice":"No","decided_at":1765000100,"feedback":"corrected","feedback_text":"Keep it","judgeable":true,
            "correction_unconfirmed":true}]},
        "progress":{"target_id":318,"met":1,"total":1,"merged":0,"tasks":1,
          "items":[{"target_id":5,"title":"Atomic","stage":"review","serves":[1],
            "changes":{"pr":42,"pr_state":"OPEN","branch":"wt/5","additions":212,"deletions":38,"commits":["abc1234"]}}],"timeline":[]}}
        """)
        let goal = try XCTUnwrap(record.goal)
        XCTAssertEqual(goal.draftedFrom, 318)
        XCTAssertEqual(goal.decisions.map(\.itemID), [7, 6, 5])
        XCTAssertEqual(goal.decisions.first?.decidedAt, Date(timeIntervalSince1970: 1_765_000_200))
        XCTAssertEqual(goal.decisions.map(\.isNew), [false, false, false])
        XCTAssertEqual(goal.decisions.map(\.correctionUnconfirmed), [false, false, true], "absent: false")
        XCTAssertEqual(goal.decision(messageID: 80)?.feedbackText, "Ask me first")
        XCTAssertEqual(goal.decision(messageID: 80)?.correctionSentAt, Date(timeIntervalSince1970: 1_765_000_300))
        XCTAssertNil(goal.decision(messageID: 91)?.correctionSentAt, "absent until the Mac sends it")
        XCTAssertEqual(goal.decision(messageID: 91)?.correctionProblem, "its session is not running on this Mac")
        XCTAssertEqual(goal.decision(messageID: 80)?.correctionProblem, "", "absent: nothing to say")
        XCTAssertNil(goal.decision(messageID: 1))
        XCTAssertEqual(goal.criteria.first?.history.map(\.by), ["owner_edit", "judge"])
        XCTAssertEqual(goal.criteria.first?.history.first?.draftedFrom, 318)
        XCTAssertEqual(goal.criteria.first?.history.last?.why, "All green")
        let item = try XCTUnwrap(record.progress?.items.first)
        XCTAssertEqual(item.serves, [1])
        XCTAssertEqual(item.changes, .init(pr: 42, prState: "OPEN", branch: "wt/5", additions: 212, deletions: 38, commits: ["abc1234"]))
        XCTAssertFalse(item.changes.isEmpty)
    }

    /// An older tower sends none of them: nothing to show, and a decision without `judgeable` offers no OK.
    func testOlderTowerHasNoneOfThem() throws {
        let record = try decode("""
        {"session_id":1,"target_id":5,"armed":true,"merging":{"value":"all","source":"project"},
        "goal":{"target_id":5,"text":"G","revision":1,"criteria":[{"id":1,"text":"C","verdict":"open"}]},
        "progress":{"target_id":5,"met":0,"total":1,"merged":0,"tasks":1,"items":[{"target_id":6,"title":"T","stage":"build"}],"timeline":[]}}
        """)
        XCTAssertEqual(record.goal?.draftedFrom, 0)
        XCTAssertEqual(record.goal?.decisions, [])
        XCTAssertEqual(record.goal?.criteria.first?.history, [])
        XCTAssertEqual(record.progress?.items.first?.serves, [])
        XCTAssertTrue(record.progress?.items.first?.changes.isEmpty == true)
        let bare = try decode("""
        {"session_id":1,"target_id":5,"armed":true,"merging":{"value":"all","source":"project"},
        "goal":{"target_id":5,"text":"G","revision":1,"criteria":[],"decisions":[{"item_id":3,"message_id":4}]}}
        """)
        XCTAssertEqual(bare.goal?.decisions.first?.isNew, false)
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
