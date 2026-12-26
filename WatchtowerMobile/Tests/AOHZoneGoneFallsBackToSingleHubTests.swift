import Foundation
import WatchtowerKit
import XCTest
@testable import WatchtowerMobile

/// AOH Task 31, UI spec §5.4: the host removed mid-session (its `removed/` record, or the whole zone deleted) — the
/// tower shows alone and keeps the Inbox and refresh, the host's entry says "Removed from the workspace" and offers
/// Forget, the removal outlives the tower's heartbeat dropping its link and a relaunch, and Forget takes the entry
/// away (main's remove-hub path).
@MainActor
final class AOHZoneGoneFallsBackToSingleHubTests: XCTestCase {
    private func heldByHost(_ defaults: UserDefaults) async throws -> AOHWorkspaceFixture {
        let fixture = try AOHWorkspaceFixture(self, defaults: defaults)
        try await fixture.publishHeartbeats()
        fixture.lease(holder: AOHWorkspaceFixture.piHost, lastWriter: AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(fixture.env.inboxSession.hubID, AOHWorkspaceFixture.host)
        return fixture
    }

    private func hostItem(_ fixture: AOHWorkspaceFixture) -> HubListItem? {
        fixture.env.hubListItems(rows(fixture.now), now: fixture.now).first { $0.id == AOHWorkspaceFixture.host }
    }

    private func assertSingleHub(_ fixture: AOHWorkspaceFixture, file: StaticString = #filePath, line: UInt = #line) {
        let env = fixture.env
        XCTAssertEqual(env.inboxSession.hubID, AOHWorkspaceFixture.tower, "the Inbox is the tower's", file: file, line: line)
        XCTAssertFalse(env.aohHolds, file: file, line: line)
        XCTAssertNil(env.aohSwitcherLine(now: fixture.now), file: file, line: line)
        let item = hostItem(fixture)
        XCTAssertEqual(item?.workspaceRole, .removedFromWorkspace, file: file, line: line)
        XCTAssertEqual(item?.canForget, true, file: file, line: line)
        XCTAssertEqual(item?.online, false, file: file, line: line)
        let switcher = HubListModel.switcherItems(env.hubListItems(rows(fixture.now), now: fixture.now))
        XCTAssertNil(switcher.first { $0.id == AOHWorkspaceFixture.tower }?.workspaceLine, "no host line", file: file, line: line)
    }

    func testTheZoneDeletedMidSessionLeavesTheTowerAlone() async throws {
        let fixture = try await heldByHost(try makeDefaults())
        fixture.zone.set(.gone)
        await fixture.env.refreshWorkspace()
        assertSingleHub(fixture)

        // Refresh keeps working from the tower: the route names it, and the removed host is never fetched.
        XCTAssertEqual(fixture.env.workspaceRefreshHubs(active: AOHWorkspaceFixture.tower), [AOHWorkspaceFixture.tower])
        _ = await fixture.env.refreshWorkspaceHubs(.pull, active: fixture.tower)
        XCTAssertEqual(fixture.env.activeHubID, AOHWorkspaceFixture.tower)
    }

    func testARemovedRecordEndsTheWorkspaceWithTheLeaseStillThere() async throws {
        let fixture = try await heldByHost(try makeDefaults())
        fixture.removeHost()
        await fixture.env.refreshWorkspace()
        assertSingleHub(fixture)
    }

    /// After the removal the tower's heartbeat drops its link and the relay goes quiet: only the memory knows the
    /// host, and a failed read never brings the workspace back.
    func testTheRemovalOutlivesTheTowersHeartbeatAndAFailedRead() async throws {
        let fixture = try await heldByHost(try makeDefaults())
        fixture.zone.set(.gone)
        await fixture.env.refreshWorkspace()
        try await fixture.publishHeartbeats(towerLinked: false)
        fixture.zone.set(.unreachable)
        await fixture.env.refreshWorkspace()
        assertSingleHub(fixture)
    }

    /// A relaunch on the same defaults: the removal is read back before any zone read.
    func testARelaunchKeepsTheRemoval() async throws {
        let defaults = try makeDefaults()
        let first = try await heldByHost(defaults)
        first.zone.set(.gone)
        await first.env.refreshWorkspace()

        let second = try AOHWorkspaceFixture(self, defaults: defaults)
        try await second.publishHeartbeats(towerLinked: false)
        second.zone.set(.unreachable)
        assertSingleHub(second)
    }

    /// A NOT_FOUND the relay answered by mistake: a later read finds the zone with the lease and no `removed/`
    /// record for the host, and the workspace comes back (the memory's removal undone).
    func testAZoneFoundAgainWithoutARemovalUndoesTheRemoval() async throws {
        let fixture = try await heldByHost(try makeDefaults())
        fixture.zone.set(.gone)
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(fixture.env.aohRemembered?.removed, true)
        fixture.zone.set(.live)
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(fixture.env.aohRemembered?.removed, false)
        XCTAssertEqual(fixture.env.inboxSession.hubID, AOHWorkspaceFixture.host, "the holder's Inbox again")
        XCTAssertEqual(
            fixture.env.workspaceRefreshHubs(active: AOHWorkspaceFixture.tower),
            [AOHWorkspaceFixture.tower, AOHWorkspaceFixture.host]
        )
    }

    /// A NOT_FOUND, then a failed read (which keeps the removal in its view), then the whole zone with no removal:
    /// the removal carried through the failed read is not carried into the whole read.
    func testAFailedReadBetweenKeepsNoRemovalPastAWholeRead() async throws {
        let fixture = try await heldByHost(try makeDefaults())
        fixture.zone.set(.gone)
        await fixture.env.refreshWorkspace()
        fixture.zone.set(.unreachable)
        await fixture.env.refreshWorkspace()
        fixture.zone.set(.live)
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(fixture.env.aohRemembered?.removed, false)
        XCTAssertEqual(fixture.env.inboxSession.hubID, AOHWorkspaceFixture.host)
    }

    /// A `removed/` record the phone cannot open yet (its key not here) still keeps the removal.
    func testAZoneFoundAgainWithAnUnopenedRemovalKeepsIt() async throws {
        let fixture = try await heldByHost(try makeDefaults())
        fixture.zone.set(.gone)
        await fixture.env.refreshWorkspace()
        // Sealed under an epoch the ring lacks yet: the keybox may bring it, so the removal stays pending.
        let name = AOHPeerZoneReader.removedPrefix + AOHWorkspaceFixture.piHost
        var sealed = AOHWorkspaceFixture.seal(Data("{}".utf8), name: name)
        sealed.replaceSubrange(4 ..< 8, with: [0, 0, 0, 9])
        fixture.zone.put(name, sealed, savedAt: fixture.now)
        fixture.zone.set(.live)
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(fixture.env.aohRemembered?.removed, true)
        XCTAssertEqual(fixture.env.aohRemembered?.confirmed, false)
        assertSingleHub(fixture)
    }

    /// A forged or foreign `removed/` record (it opens under no key, not even a later one) is ignored: the zone found
    /// again undoes the NOT_FOUND's removal.
    func testAZoneFoundAgainWithAForgedRemovalUndoesTheRemoval() async throws {
        let fixture = try await heldByHost(try makeDefaults())
        fixture.zone.set(.gone)
        await fixture.env.refreshWorkspace()
        fixture.zone.put(AOHPeerZoneReader.removedPrefix + AOHWorkspaceFixture.piHost, Data("not-openable".utf8), savedAt: fixture.now)
        fixture.zone.set(.live)
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(fixture.env.aohRemembered?.removed, false)
        XCTAssertEqual(fixture.env.inboxSession.hubID, AOHWorkspaceFixture.host, "the host holds again")
    }

    /// A removal an opened record confirmed stays when the record later goes (the relay's retention drops it) and
    /// across a relaunch.
    func testAConfirmedRemovalStaysWhenItsRecordGoes() async throws {
        let defaults = try makeDefaults()
        let fixture = try await heldByHost(defaults)
        fixture.removeHost()
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(fixture.env.aohRemembered?.confirmed, true)
        fixture.zone.drop(AOHPeerZoneReader.removedPrefix + AOHWorkspaceFixture.piHost)
        await fixture.env.refreshWorkspace()
        XCTAssertEqual(AOHPeerZoneReader.removals(of: fixture.env.aohZone, aohHubID: AOHWorkspaceFixture.host), [],
                       "the read saw no removed/ record")
        XCTAssertEqual(fixture.env.aohRemembered?.removed, true)
        XCTAssertEqual(AOHWorkspaceMemory(defaults: defaults).entry?.confirmed, true)
        assertSingleHub(fixture)
    }

    /// A zone found again that still holds the host's `removed/` record keeps the removal.
    func testAZoneFoundAgainWithTheRemovalKeepsIt() async throws {
        let fixture = try await heldByHost(try makeDefaults())
        fixture.zone.set(.gone)
        await fixture.env.refreshWorkspace()
        fixture.removeHost()
        fixture.zone.set(.live)
        await fixture.env.refreshWorkspace()
        assertSingleHub(fixture)
    }

    func testForgetTakesTheHostsEntryAway() async throws {
        let fixture = try await heldByHost(try makeDefaults())
        fixture.zone.set(.gone)
        await fixture.env.refreshWorkspace()
        fixture.host.stop()
        fixture.env.remove(AOHWorkspaceFixture.host)
        XCTAssertNil(fixture.env.sessions[AOHWorkspaceFixture.host])
        XCTAssertNil(fixture.env.aohPair)
        XCTAssertNil(fixture.env.aohRemembered, "Forget ends the workspace on this phone")
        XCTAssertEqual(fixture.env.inboxSession.hubID, AOHWorkspaceFixture.tower)
    }
}
