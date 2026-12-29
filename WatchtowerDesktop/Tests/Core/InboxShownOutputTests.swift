import Foundation
import WatchtowerCore
import WatchtowerInterface
import XCTest

/// The Mac's card pane draws the document the tower's feed shows, not the
/// stored one, while both are the same version: the owner's Inbox rules may
/// have changed it since the automation wrote it (quiet start C19, C21).
final class InboxShownOutputTests: XCTestCase {
    private let stored = AutomationOutputCard(
        id: 7, automationID: 1, automationName: "Waiting for me", runID: 3, title: "Waiting for me", body: "Stored",
        priority: "medium", createdAt: Date(timeIntervalSince1970: 1_763_294_400), blocksJSON: "{stored}",
        outputKey: "waiting", contentHash: "h1")

    private func card(hash: String = "h1", blocks: String = "{shown}", unwritten: Bool = false) -> Card {
        Card(id: "o7", folderID: 1, cardKind: .artifact, title: "Waiting for me", sourceLine: "Waiting for me", preview: "",
             stamp: "2025-11-16T12:00:00Z", living: true, unread: true, priority: "medium", pinned: true, waiting: 0, waitingOlder: 0,
             group: .today, automation: CardAutomation(id: 1, name: "Waiting for me", builtinID: "waiting-for-me", runID: 3),
             blocks: blocks, body: "Shown", bodyClipped: false, link: "", contentHash: hash, unwritten: unwritten ? true : nil, actions: [], refFacts: [])
    }

    private func shown(_ card: Card) -> AutomationOutputCard? {
        InboxRecords.shown([stored], in: Feed(v: 1, builtAt: "", folders: [], cards: [card])).first
    }

    func testTheFeedsDocumentIsDrawn() throws {
        let output = try XCTUnwrap(shown(card()))
        XCTAssertEqual(output.blocksJSON, "{shown}")
        XCTAssertEqual(output.body, "Shown")
        XCTAssertFalse(output.isUnwritten)
        XCTAssertEqual(try XCTUnwrap(shown(card(unwritten: true))).isUnwritten, true)
    }

    func testAnotherVersionOrNoDocumentKeepsTheStoredRow() {
        XCTAssertEqual(shown(card(hash: "h2")), stored, "a stale feed")
        XCTAssertEqual(shown(card(blocks: "")), stored, "a card with no document")
        XCTAssertEqual(InboxRecords.shown([stored], in: nil), [stored])
    }
}
