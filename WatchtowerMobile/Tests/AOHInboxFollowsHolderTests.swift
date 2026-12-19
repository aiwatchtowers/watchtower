import Foundation
import WatchtowerKit
import XCTest
@testable import WatchtowerMobile

/// AOH Task 31, UI spec §5.2: the Inbox tab on the workspace's tower shows the Inbox of the hub that writes it now
/// — the holder, the last writer while the lease is free, the tower when the zone cannot be read — and the host is
/// never a hub of its own on screen.
@MainActor
final class AOHInboxFollowsHolderTests: XCTestCase {
    private func workspace() async throws -> AOHWorkspaceFixture {
        let fixture = try AOHWorkspaceFixture(self, defaults: try makeDefaults())
        try await fixture.publishHeartbeats()
        let pair = try XCTUnwrap(fixture.env.aohPair, "the heartbeats pair the tower and its host")
        XCTAssertEqual(pair.primaryHubID, AOHWorkspaceFixture.tower)
        XCTAssertEqual(pair.aohHubID, AOHWorkspaceFixture.host)
        return fixture
    }

    func testTheInboxIsTheHoldersAndFollowsTheLeaseBack() async throws {
        let fixture = try await workspace()
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(fixture.env.activeHubID, AOHWorkspaceFixture.tower, "the tower stays the hub on screen")
        XCTAssertEqual(fixture.env.inboxSession.hubID, AOHWorkspaceFixture.host, "the host holds: its Inbox")
        XCTAssertTrue(fixture.env.aohHolds)
        XCTAssertEqual(fixture.host.role, .active, "the Inbox's hub keeps the active pace")
        XCTAssertEqual(fixture.tower.role, .active)

        // The tower took the lease back (hand-back).
        fixture.lease(holder: AOHWorkspaceFixture.towerHost, lastWriter: AOHWorkspaceFixture.towerHost)
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(fixture.env.inboxSession.hubID, AOHWorkspaceFixture.tower)
        XCTAssertFalse(fixture.env.aohHolds)
        XCTAssertEqual(fixture.host.role, .inactive)
    }

    func testAFreeLeaseStaysWithItsLastWriter() async throws {
        let fixture = try await workspace()
        fixture.lease(holder: nil, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(fixture.env.inboxSession.hubID, AOHWorkspaceFixture.host)
        XCTAssertFalse(fixture.env.aohHolds, "free: nobody holds, Chats keeps New chat")
    }

    /// The relay cut before any read: no evidence of a holder, the tower serves.
    func testAZoneThatCannotBeReadServesFromTheTower() async throws {
        let fixture = try await workspace()
        fixture.zone.set(.unreachable)
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(fixture.env.inboxSession.hubID, AOHWorkspaceFixture.tower)
        XCTAssertNil(fixture.env.aohSwitcherLine(now: fixture.now).flatMap(\.reason))
    }

    /// The host was on screen (a phone from before the workspace): a zone read puts its tower there.
    func testTheHostOnScreenGivesWayToItsTower() async throws {
        let fixture = try await workspace()
        fixture.env.activate(AOHWorkspaceFixture.host)
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(fixture.env.activeHubID, AOHWorkspaceFixture.tower)
        XCTAssertEqual(fixture.env.inboxSession.hubID, AOHWorkspaceFixture.host)
    }

    /// The switcher lists the tower alone with the host's line; the host has no row of its own.
    func testTheSwitcherShowsOneWorkspace() async throws {
        let fixture = try await workspace()
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        let items = HubListModel.switcherItems(fixture.env.hubListItems(rows(fixture.now), now: fixture.now))
        XCTAssertEqual(items.map(\.id), [AOHWorkspaceFixture.tower])
        XCTAssertEqual(items.first?.workspaceLine, TowerText.aohListLine(hostName: "Pi at home", holds: true))
    }
}

@MainActor
func rows(_ now: Date) -> [HubRow] {
    [(AOHWorkspaceFixture.tower, "Acme Mac", 0), (AOHWorkspaceFixture.host, "Pi at home", 1)].map { hub, mac, order in
        HubRow(
            link: LinkRecord(
                hubID: hub, macName: mac, scope: .private, ownerName: "_owner-acme", userRecordName: "_owner-acme",
                nonce: "nonce-\(hub)", dataShareURL: nil, relayShareURL: nil, deviceID: TestPhone.deviceID(), linkedAt: nil
            ),
            flavor: nil, sortOrder: order, state: .linked, grantMissingSince: nil,
            lastHeartbeatAt: now.addingTimeInterval(-60), linkedOn: now.addingTimeInterval(-30 * 86_400)
        )
    }
}
