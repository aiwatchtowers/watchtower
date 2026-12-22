import XCTest
@testable import WatchtowerMobile

/// Delete Relay Account's confirmation (#3349, mockup D2): the whole message for none, one, two and three Macs of each
/// kind, in the mockup's words.
final class RelayAccountDeletionCopyTests: XCTestCase {
    private let erases = "Relay erases your account, this iPhone's keys and its push token."
    private let tail = "Data still waiting for your towers expires within 14 days, backup copies within 35 days. "
        + "Your Apple subscription is not cancelled — cancel it in Apple's subscriptions."

    func testTheMockupsMessage() {
        XCTAssertEqual(
            RelayAccountDeletionCopy.message(unlinked: ["Home Mac"], onICloud: ["Work Mac"]),
            "Relay erases your account, this iPhone's keys and its push token. Home Mac is unlinked from this iPhone. "
                + "Work Mac stays linked over iCloud. Data still waiting for your towers expires within 14 days, backup copies "
                + "within 35 days. Your Apple subscription is not cancelled — cancel it in Apple's subscriptions."
        )
    }

    func testTheUnlinkedSentenceForEachCount() {
        let table: [([String], String?)] = [
            ([], nil),
            (["Home Mac"], "Home Mac is unlinked from this iPhone."),
            (["Home Mac", "Lab Mac"], "Home Mac and Lab Mac are unlinked from this iPhone."),
            (["Home Mac", "Lab Mac", "Studio Mac"], "Home Mac, Lab Mac and Studio Mac are unlinked from this iPhone.")
        ]
        for (names, sentence) in table {
            let expected = [erases, sentence, tail].compactMap(\.self).joined(separator: " ")
            XCTAssertEqual(RelayAccountDeletionCopy.message(unlinked: names, onICloud: []), expected, "\(names)")
        }
    }

    func testTheICloudSentenceForEachCount() {
        let table: [([String], String?)] = [
            ([], nil),
            (["Work Mac"], "Work Mac stays linked over iCloud."),
            (["Work Mac", "Studio Mac"], "Work Mac and Studio Mac stay linked over iCloud."),
            (["Work Mac", "Studio Mac", "Lab Mac"], "Work Mac, Studio Mac and Lab Mac stay linked over iCloud.")
        ]
        for (names, sentence) in table {
            let expected = [erases, sentence, tail].compactMap(\.self).joined(separator: " ")
            XCTAssertEqual(RelayAccountDeletionCopy.message(unlinked: [], onICloud: names), expected, "\(names)")
        }
    }

    func testBothSentencesInOrder() {
        XCTAssertEqual(
            RelayAccountDeletionCopy.message(unlinked: ["Home Mac", "Lab Mac"], onICloud: ["Work Mac", "Studio Mac", "Old Mac"]),
            "\(erases) Home Mac and Lab Mac are unlinked from this iPhone. Work Mac, Studio Mac and Old Mac stay linked over iCloud. \(tail)"
        )
    }
}
