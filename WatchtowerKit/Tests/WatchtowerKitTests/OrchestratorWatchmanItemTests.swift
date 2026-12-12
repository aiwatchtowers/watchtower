import Foundation
import XCTest
@testable import WatchtowerKit

/// The phone reads parked and unsure from the tower's own feed entry (`internal/tower/api/testdata`), the golden Go
/// round-trips: a parked item is `state = done, outcome = parked`, an unsure one carries `unsure`.
final class OrchestratorWatchmanItemTests: XCTestCase {
    private static let goGolden = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent() // WatchtowerKitTests
        .deletingLastPathComponent() // Tests
        .deletingLastPathComponent() // WatchtowerKit
        .deletingLastPathComponent() // repository root
        .appendingPathComponent("internal/tower/api/testdata/OrchestratorFeed.json")

    private func goldenItems() throws -> [OrchestratorWatchmanGroup.Item] {
        var object = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(contentsOf: Self.goGolden)) as? [String: Any])
        object["workbench_id"] = 1 // the slice record's own field
        let record = try XCTUnwrap(OrchestratorRecord.decode(JSONSerialization.data(withJSONObject: object)))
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
        XCTAssertFalse(unsure.isParked)

        XCTAssertTrue(parked.isParked)
        XCTAssertFalse(parked.isDecided, "a park is no decision")
        XCTAssertFalse(parked.isUnsure)

        XCTAssertTrue(sure.isDecided)
        XCTAssertFalse(sure.isUnsure)

        // OK / Correct… given: still an unsure decision, but nothing is owed on it any more.
        let judged = try XCTUnwrap(items[12])
        XCTAssertTrue(unsure.owesFeedback)
        XCTAssertTrue(judged.isUnsure)
        XCTAssertEqual(judged.feedback, "ok")
        XCTAssertFalse(judged.owesFeedback)
    }

    /// The Mac's rule (`WatchmanFeedbackQueries.isTwinDecision`): a logged decision, or a finished non-check item
    /// answered, approved or sent back. A stall's park is journalled unsure (D43) but is not counted unsure.
    func testDecidedMatchesTheMac() {
        typealias Item = OrchestratorWatchmanGroup.Item
        XCTAssertTrue(Item(id: 1, source: "decision").isDecided)
        XCTAssertTrue(Item(id: 2, kind: "ask", state: "done", outcome: "changes").isDecided)
        XCTAssertFalse(Item(id: 3, kind: "check", state: "done", outcome: "answered").isDecided)
        XCTAssertFalse(Item(id: 4, kind: "ask", state: "deciding", outcome: "").isDecided)
        XCTAssertFalse(Item(id: 5, kind: "ask", state: "done", outcome: "handed").isDecided)
        XCTAssertFalse(Item(id: 6, kind: "ask", state: "done", outcome: "parked", unsure: true).isUnsure)
    }
}
