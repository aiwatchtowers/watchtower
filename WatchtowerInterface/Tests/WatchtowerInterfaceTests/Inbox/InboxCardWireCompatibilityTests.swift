import Foundation
import WatchtowerInterface
import XCTest

/// A card from a tower that predates `waiting` and `group` (or a cached hub
/// record of one) still decodes: Go tags both `omitempty` with
/// `swift:"zero"`, so a missing key reads as 0 and `.unknown("")`, and a
/// zero is left out on encode as Go leaves it out.
final class InboxCardWireCompatibilityTests: XCTestCase {
    func testACardWithoutWaitingAndGroupDecodes() throws {
        let golden = try XCTUnwrap(InboxFixtures.golden().cards.first { $0.id == "a5" })
        var object = try XCTUnwrap(JSONSerialization.jsonObject(with: JSONEncoder().encode(golden)) as? [String: Any])
        XCTAssertNotNil(object["waiting"])
        XCTAssertNotNil(object["group"])
        object["waiting"] = nil
        object["group"] = nil

        let card = try JSONDecoder().decode(Card.self, from: JSONSerialization.data(withJSONObject: object))
        XCTAssertEqual(card.id, "a5")
        XCTAssertEqual(card.waiting, 0)
        XCTAssertEqual(card.group, .unknown(""))
    }

    func testZeroWaitingAndEmptyGroupAreLeftOut() throws {
        var card = try XCTUnwrap(InboxFixtures.golden().cards.first { $0.id == "a5" })
        card.waiting = 0
        card.group = .unknown("")
        let object = try XCTUnwrap(JSONSerialization.jsonObject(with: JSONEncoder().encode(card)) as? [String: Any])
        XCTAssertNil(object["waiting"])
        XCTAssertNil(object["group"])
    }

    /// A ref fact from a tower that predates the row's own words: `title` and
    /// `subtitle` read as "" and are left out on encode when empty.
    func testARefFactWithoutTheRowsWordsDecodes() throws {
        let json = """
        {"kind":"inbox_item","id":1,"open":true,"waits":true,"reply":false,"reply_waiting":false,"link":"",\
        "trigger_type":"","custom":false,"linked_target_id":0,"idea_kind":"","idea_status":""}
        """
        let facts = try JSONDecoder().decode(RefFacts.self, from: Data(json.utf8))
        XCTAssertEqual(facts.title, "")
        XCTAssertEqual(facts.subtitle, "")
        let object = try XCTUnwrap(JSONSerialization.jsonObject(with: JSONEncoder().encode(facts)) as? [String: Any])
        XCTAssertNil(object["title"])
        XCTAssertNil(object["subtitle"])
    }

    /// A brief card from a tower that predates its History: `history` reads
    /// as empty and `history_more` as false (left out on encode when false);
    /// a request without `history_before` asks for the first page.
    func testABriefWithoutHistoryDecodes() throws {
        let json = #"{"kind":"morning_brief","items":[],"attention":[]}"#
        let section = try JSONDecoder().decode(LegacySection.self, from: Data(json.utf8))
        XCTAssertEqual(section.history, [])
        XCTAssertFalse(section.historyMore)
        let object = try XCTUnwrap(JSONSerialization.jsonObject(with: JSONEncoder().encode(section)) as? [String: Any])
        XCTAssertNil(object["history_more"])

        let request = try JSONDecoder().decode(FeedRequest.self, from: Data(#"{"day":"2026-11-14"}"#.utf8))
        XCTAssertNil(request.historyBefore)
    }

    /// A More entry from a tower that predates the limit tiers: `group` reads
    /// as "" (Limit's cut) and `waiting` as 0, both left out on encode when
    /// empty; a request without `earlier_limit` folds nothing.
    func testAMoreWithoutGroupAndWaitingDecodes() throws {
        let more = try JSONDecoder().decode(FolderMore.self, from: Data(#"{"folder_id":3,"count":7}"#.utf8))
        XCTAssertEqual(more, FolderMore(folderID: 3, count: 7, group: "", waiting: 0, waitingOlder: 0))
        let object = try XCTUnwrap(JSONSerialization.jsonObject(with: JSONEncoder().encode(more)) as? [String: Any])
        XCTAssertNil(object["group"])
        XCTAssertNil(object["waiting"])

        let cut = FolderMore(folderID: 3, count: 7, group: "earlier", waiting: 4, waitingOlder: 0)
        XCTAssertEqual(try JSONDecoder().decode(FolderMore.self, from: JSONEncoder().encode(cut)), cut)

        let request = try JSONDecoder().decode(FeedRequest.self, from: Data(#"{"limit":300}"#.utf8))
        XCTAssertNil(request.earlierLimit)
    }

    func testABriefHistoryRoundTrips() throws {
        let json = #"""
        {"kind":"morning_brief","items":[],"attention":[],"history_more":true,
         "history":[{"date":"2026-11-15","stamp":"2026-11-15T08:00:00Z","unread":true,"title":"2 meetings · 1 urgent"}]}
        """#
        let section = try JSONDecoder().decode(LegacySection.self, from: Data(json.utf8))
        XCTAssertEqual(section.history, [BriefDay(date: "2026-11-15", stamp: "2026-11-15T08:00:00Z", unread: true,
                                                  title: "2 meetings · 1 urgent")])
        XCTAssertTrue(section.historyMore)
        XCTAssertEqual(try JSONDecoder().decode(LegacySection.self, from: JSONEncoder().encode(section)), section)
    }
}
