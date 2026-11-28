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
}
