import XCTest
@testable import ChatUI

/// The `‹ i/n ›` switcher the main chat's row and the Watchman goal chat share (#3014 D7b).
final class ChatBranchSwitcherTests: XCTestCase {
    func testArrowsStepTheIndex() {
        XCTAssertNil(ChatBranchSwitcher.target(-1, from: 1, count: 3), "‹ is off on the first version")
        XCTAssertEqual(ChatBranchSwitcher.target(1, from: 1, count: 3), 2)
        XCTAssertEqual(ChatBranchSwitcher.target(-1, from: 3, count: 3), 2)
        XCTAssertNil(ChatBranchSwitcher.target(1, from: 3, count: 3), "› is off on the last version")
        XCTAssertNil(ChatBranchSwitcher.target(1, from: 1, count: 0), "no versions, no step")
    }
}
