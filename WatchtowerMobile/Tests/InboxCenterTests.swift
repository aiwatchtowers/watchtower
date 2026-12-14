import Foundation
import WatchtowerInterface
import XCTest
@testable import WatchtowerMobile

/// The Inbox tab's badge (Home switches D12): only New waits on the badge — the shown folders' `waiting` less their
/// `waitingOlder`, both Go's — while the hub publishes the Inbox.
@MainActor
final class InboxCenterTests: XCTestCase {
    typealias Seed = DemoSeed.Inbox

    func testBadgeCountsNew() {
        let center = InboxCenter.detached()
        XCTAssertEqual(center.badge(capability: "on"), 0, "nothing read yet")

        var root = Seed.folder(Seed.rootID, .root, "Inbox", parent: nil, position: 0, count: 7, waiting: 7)
        root.waitingOlder = 4
        center.showForTour(feed: Feed(v: 1, builtAt: "", folders: [root], cards: []))
        XCTAssertEqual(center.badge(capability: "on"), 3, "7 waiting, 4 of them older than 7 days")
        XCTAssertEqual(center.badge(capability: nil), 0, "an older hub, or the policy's leftovers, count nothing")
    }
}
