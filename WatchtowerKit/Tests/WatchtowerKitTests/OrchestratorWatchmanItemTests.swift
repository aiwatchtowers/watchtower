import Foundation
import XCTest
@testable import WatchtowerKit

/// The phone reads parked and unsure from an `orchestrator_feed` record (`Fixtures/workbench/orchestrator_feed.json`,
/// the feed entries of the tower command's golden, which went with the console in #3058): a parked item is
/// `state = done, outcome = parked`, an unsure one carries `unsure`.
final class OrchestratorWatchmanItemTests: XCTestCase {
    private static let fixture = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent() // WatchtowerKitTests
        .deletingLastPathComponent() // Tests
        .appendingPathComponent("Fixtures/workbench/orchestrator_feed.json")

    private func goldenItems() throws -> [OrchestratorWatchmanGroup.Item] {
        let record = try XCTUnwrap(OrchestratorRecord.decode(Data(contentsOf: Self.fixture)))
        for entry in record.entries {
            if case .watchman(let group) = entry.body { return group.items }
        }
        XCTFail("the golden's watchman entry is missing or does not decode")
        return []
    }

    func testGoldenItemsReadParkedAndUnsure() throws {
        let items = Dictionary(uniqueKeysWithValues: try goldenItems().map { ($0.id, $0) })
        let unsure = try XCTUnwrap(items[9]), parked = try XCTUnwrap(items[10]), sure = try XCTUnwrap(items[11])

        XCTAssertTrue(unsure.isUnsure)
        XCTAssertTrue(unsure.isDecided)

        XCTAssertEqual(parked.outcome, "parked")
        XCTAssertFalse(parked.isDecided, "a park is no decision")
        XCTAssertFalse(parked.isUnsure)

        XCTAssertTrue(sure.isDecided)
        XCTAssertFalse(sure.isUnsure)

        // OK / Correct… given: still an unsure decision.
        let judged = try XCTUnwrap(items[12])
        XCTAssertTrue(judged.isUnsure)
        XCTAssertEqual(judged.feedback, "ok")
    }

    /// The Mac's rule (`WatchmanTwinDecision.isDecision`): a logged decision, or a finished non-check item
    /// answered, approved or sent back. A stall's park is journalled unsure (D43) but is not counted unsure.
    func testDecidedMatchesTheMac() {
        typealias Item = OrchestratorWatchmanGroup.Item
        XCTAssertTrue(Item(id: 1, source: "decision").isDecided)
        XCTAssertTrue(Item(id: 2, kind: "ask", state: "done", outcome: "changes").isDecided)
        XCTAssertFalse(Item(id: 3, kind: "check", state: "done", outcome: "answered").isDecided)
        XCTAssertFalse(Item(id: 4, kind: "ask", state: "deciding", outcome: "").isDecided)
        XCTAssertFalse(Item(id: 5, kind: "ask", state: "done", outcome: "handed").isDecided)
        XCTAssertFalse(Item(id: 6, kind: "ask", state: "done", outcome: "parked", unsure: true).isUnsure)
        // A prompt sent back to be rewritten comes with its title; the model's own deny is a decision.
        let sentBack = Item(id: 7, kind: "permission", state: "done", outcome: "answered", choice: "Command sent back to rewrite", unsure: true)
        XCTAssertFalse(sentBack.isDecided)
        XCTAssertFalse(sentBack.isUnsure)
        XCTAssertTrue(Item(id: 8, kind: "permission", state: "done", outcome: "answered", choice: "deny").isDecided)
    }
}
