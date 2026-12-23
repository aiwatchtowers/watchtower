import Foundation
import XCTest
@testable import WatchtowerMobile

/// The hub list over the phone's one workspace (AOH Phase 1 UI spec §5.1, §5.4, Task 31): the host is a line under
/// its tower and never a row of the switcher; a host that left the workspace is a row of its own, "Removed from the
/// workspace", with Forget only; a hub the Mac removed is left as it is.
@MainActor
final class HubListModelTests: XCTestCase {
    private let now = Date(timeIntervalSince1970: 1_900_000_000)
    private let pair = AOHWorkspacePair(
        workspaceLinkID: "ws-1", primaryHubID: "hub-tower", aohHubID: "hub-host", primaryHostID: "host-tower", aohHostID: "host-pi"
    )

    private func item(_ id: String, _ name: String, active: Bool = false, asks: Int = 0, removedByMac: Bool = false) -> HubListItem {
        HubListItem(
            id: id, name: name, flavor: nil, online: true, offlineDays: nil, openAsks: asks, isActive: active,
            removedByMac: removedByMac, unopened: false, canForget: removedByMac, problem: nil, lastHeartbeat: now
        )
    }

    private var items: [HubListItem] {
        [item("hub-tower", "Work Mac", active: true), item("hub-host", "Pi at home", asks: 2), item("hub-home", "Home Mac")]
    }

    func testNoWorkspaceLeavesTheListAsItWas() {
        XCTAssertEqual(HubListModel.workspace(items, nil), items)
        XCTAssertEqual(HubListModel.switcherItems(items), items)
    }

    func testTheHostIsALineUnderItsTowerAndNoSwitcherRow() {
        let listed = HubListModel.workspace(items, AOHWorkspaceListing(pair: pair, removed: false, aohHolds: true))
        XCTAssertEqual(listed.map(\.id), ["hub-tower", "hub-host", "hub-home"], "registry order kept for Settings → Towers")
        XCTAssertEqual(listed[0].workspaceLine, "Always-on host: Pi at home · keeping things going")
        XCTAssertEqual(listed[1].workspaceRole, .host)
        XCTAssertNil(listed[2].workspaceLine)
        XCTAssertEqual(HubListModel.switcherItems(listed).map(\.id), ["hub-tower", "hub-home"], "the host cannot be switched to")

        let standby = HubListModel.workspace(items, AOHWorkspaceListing(pair: pair, removed: false, aohHolds: false))
        XCTAssertEqual(standby[0].workspaceLine, "Always-on host: Pi at home · standby")
    }

    func testARemovedHostIsARowWithForgetOnlyAndTheTowerShowsAlone() {
        let listed = HubListModel.workspace(items, AOHWorkspaceListing(pair: pair, removed: true, aohHolds: false))
        let host = listed[1]
        XCTAssertEqual(host.workspaceRole, .removedFromWorkspace)
        XCTAssertFalse(host.online)
        XCTAssertTrue(host.canForget, "Forget is main's remove-hub path")
        XCTAssertFalse(host.showsDot)
        XCTAssertEqual(host.statusText, "Removed from the workspace")
        XCTAssertNil(listed[0].workspaceLine, "the tower is a single hub again")
        XCTAssertEqual(HubListModel.switcherItems(listed).map(\.id), ["hub-tower", "hub-host", "hub-home"], "its entry stays until Forget")

        let row = HubSwitcherRowModel(host, now: now)
        XCTAssertEqual(row.status, "Removed from the workspace")
        XCTAssertFalse(row.isEnabled, "it cannot be switched to")
        XCTAssertFalse(row.showsDot)
    }

    func testAHostTheMacRemovedKeepsItsOwnRow() {
        let removed = [item("hub-tower", "Work Mac", active: true), item("hub-host", "Pi at home", removedByMac: true)]
        let listed = HubListModel.workspace(removed, AOHWorkspaceListing(pair: pair, removed: true, aohHolds: false))
        XCTAssertEqual(listed[1].workspaceRole, .none)
        XCTAssertEqual(listed[1], removed[1])
    }
}
