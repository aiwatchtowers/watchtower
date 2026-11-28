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
}
