@testable import WatchtowerCore
import XCTest

/// What the goal chat makes of the key of a row Watchman wrote.
final class WatchmanChatMarkTests: XCTestCase {
    /// A key this build has no mark for is a plain system row: no buttons and no decision behind it.
    func testUnknownKeysArePlainNotes() {
        for key in ["watchman:handover:1", "watchman:guard:5", "watchman:status:9", "watchman:session:3:waiting:x"] {
            XCTAssertEqual(WatchmanChatMark(clientKey: key), .note, key)
        }
    }
}
