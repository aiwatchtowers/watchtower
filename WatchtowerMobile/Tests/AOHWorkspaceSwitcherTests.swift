import Foundation
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The switcher's line for the workspace's always-on host (AOH Phase 1 UI spec §5.1, Task 31): one state at a time,
/// in the order needs you → away → catching up → keeping things going; a case per state, per pair where two apply,
/// and per reason line (`background_ai: paused` and `removed_suspected` included). The hub list's line and the
/// workspace's pairing are here too: the host is a line under its tower, never a hub of its own.
final class AOHWorkspaceSwitcherTests: XCTestCase {
    private let now = Date(timeIntervalSince1970: 1_900_000_000)

    static func heartbeat(
        updatedAt: Date,
        hubID: String = "hub-host",
        reason: String? = nil,
        backgroundAI: BackgroundAIStatus? = nil,
        link: HeartbeatAOHLink? = nil
    ) -> HeartbeatPayload {
        HeartbeatPayload(
            updatedAt: updatedAt, appVersion: "1.0", hubID: hubID, macName: "Pi at home", flavor: .default,
            lastPublishAt: updatedAt, lastRelayAt: updatedAt, relayBacklog: 0, accounts: [], enabledAt: updatedAt,
            ownerUser: "_owner-acme", sharing: .none, backgroundAI: backgroundAI, aohReason: reason, aohLink: link
        )
    }

    private func line(age: TimeInterval = 30, holds: Bool, reason: String? = nil, ai: BackgroundAIStatus? = nil) -> AOHSwitcherLine? {
        AOHSwitcherLine.line(
            heartbeat: Self.heartbeat(updatedAt: now.addingTimeInterval(-age), reason: reason, backgroundAI: ai),
            holds: holds, now: now
        )
    }

    // MARK: - Each state

    func testHoldingAndOnlineKeepsThingsGoing() {
        XCTAssertEqual(line(holds: true), AOHSwitcherLine(title: "Always-on host is keeping things going", reason: nil))
    }

    func testHoldingWithAHeartbeatFiveMinutesOldIsAway() {
        XCTAssertEqual(line(age: 25 * 60, holds: true)?.title, "The always-on host is away · last seen 25 min ago")
        XCTAssertNil(line(age: 25 * 60, holds: true)?.reason)
        XCTAssertEqual(line(age: AOHSwitcherLine.awayAfter - 1, holds: true)?.title, TowerText.aohKeepingLine, "under 5 min: still keeping")
    }

    func testReseedingIsCatchingUpWhetherOrNotItHolds() {
        XCTAssertEqual(line(holds: true, reason: "reseeding"), AOHSwitcherLine(title: "The always-on host is catching up", reason: nil))
        XCTAssertEqual(line(holds: false, reason: "reseeding")?.title, TowerText.aohCatchingUp)
    }

    func testStandbyOrNoHeartbeatSaysNothing() {
        XCTAssertNil(line(holds: false), "standby with nothing to say")
        XCTAssertNil(line(age: 3_600, holds: false), "an old standby heartbeat is not away: the tower holds")
        XCTAssertNil(AOHSwitcherLine.line(heartbeat: nil, holds: true, now: now), "no heartbeat yet")
    }

    // MARK: - Each reason line

    func testEveryReasonTheOwnerActsOnNeedsYouWithItsLine() {
        let expected = [
            "llm_route_refused": "It needs an API key",
            "llm_login_expired": "Its AI sign-in expired",
            "clock_unsynced": "Its clock is off",
            "format_mismatch": "It needs an update",
            "account_unmapped": "An account waits for a sign-in on it",
            "needs_relay": "Its relay account refused it",
            "removed_suspected": "It lost access to the workspace"
        ]
        XCTAssertEqual(Set(TowerText.aohReasonLines.keys), Set(expected.keys), "the spec's list, no more")
        for (reason, second) in expected {
            XCTAssertEqual(line(holds: true, reason: reason), AOHSwitcherLine(title: "The always-on host needs you", reason: second), reason)
            XCTAssertEqual(line(holds: false, reason: reason)?.reason, second, "\(reason) in standby too")
        }
    }

    func testBackgroundAIPausedByTheOwnerNeedsYou() {
        XCTAssertEqual(line(holds: true, ai: .paused), AOHSwitcherLine(title: TowerText.aohNeedsYou, reason: "Its background AI is paused"))
        XCTAssertEqual(line(holds: true, ai: .organization)?.title, TowerText.aohKeepingLine, "the organization's pause is not the owner's to lift")
        XCTAssertEqual(line(holds: true, ai: .allowed)?.title, TowerText.aohKeepingLine)
    }

    func testAnUnknownReasonSaysNothingOfItsOwn() {
        XCTAssertEqual(line(holds: true, reason: "from_a_newer_host")?.title, TowerText.aohKeepingLine)
    }

    // MARK: - Pairs where two states apply

    func testNeedsYouWinsOverAway() {
        XCTAssertEqual(line(age: 3_600, holds: true, reason: "clock_unsynced")?.title, TowerText.aohNeedsYou, "the owner can act on it")
    }

    func testNeedsYouWinsOverCatchingUpAndKeeping() {
        XCTAssertEqual(line(holds: true, reason: "reseeding", ai: .paused)?.title, TowerText.aohNeedsYou)
    }

    func testAwayWinsOverCatchingUp() {
        let away = TowerText.aohAwayLine(lastSeen: now.addingTimeInterval(-600), now: now)
        XCTAssertEqual(line(age: 600, holds: true, reason: "reseeding")?.title, away)
    }

    func testRemovedSuspectedThatNoLongerReachesTheRelayIsAway() {
        let away = line(age: 600, holds: false, reason: "removed_suspected")
        XCTAssertEqual(away?.title, TowerText.aohAwayLine(lastSeen: now.addingTimeInterval(-600), now: now))
        XCTAssertNil(away?.reason)
    }

    // MARK: - The pair

    static func link(_ role: HeartbeatAOHLink.Role, workspace: String = "ws-1") -> HeartbeatAOHLink {
        role == .primary
            ? HeartbeatAOHLink(workspaceLinkID: workspace, role: .primary, hostID: "host-tower", peerHostID: "host-pi")
            : HeartbeatAOHLink(workspaceLinkID: workspace, role: .aoh, hostID: "host-pi", peerHostID: "host-tower")
    }

    func testBothSidesNamingEachOtherPairTheHubs() throws {
        let pair = try XCTUnwrap(AOHWorkspacePair.find([
            "hub-tower": Self.heartbeat(updatedAt: now, hubID: "hub-tower", link: Self.link(.primary)),
            "hub-host": Self.heartbeat(updatedAt: now, link: Self.link(.aoh)),
            "hub-home": Self.heartbeat(updatedAt: now, hubID: "hub-home")
        ]))
        XCTAssertEqual(pair, AOHWorkspacePair(
            workspaceLinkID: "ws-1", primaryHubID: "hub-tower", aohHubID: "hub-host", primaryHostID: "host-tower", aohHostID: "host-pi"
        ))
        XCTAssertEqual(pair.zone, "peer/ws-1")
        XCTAssertEqual(pair.hubIDs, ["host-tower": "hub-tower", "host-pi": "hub-host"], "the lease's host ids onto the phone's hub ids")
    }

    func testAOneSidedOrMismatchedClaimPairsNothing() {
        let tower = Self.heartbeat(updatedAt: now, hubID: "hub-tower", link: Self.link(.primary))
        XCTAssertNil(AOHWorkspacePair.find(["hub-tower": tower]), "the host unseen")
        XCTAssertNil(AOHWorkspacePair.find([
            "hub-tower": tower, "hub-host": Self.heartbeat(updatedAt: now, link: Self.link(.aoh, workspace: "ws-other"))
        ]), "another workspace link")
        XCTAssertNil(AOHWorkspacePair.find([
            "hub-tower": tower,
            "hub-host": Self.heartbeat(updatedAt: now, link: HeartbeatAOHLink(
                workspaceLinkID: "ws-1", role: .aoh, hostID: "host-other", peerHostID: "host-tower"))
        ]), "a host the tower does not name")
    }

    func testTheMemoryKeepsARemovalForTheSameLinkOnly() throws {
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "aoh-memory-\(UUID().uuidString)"))
        let memory = AOHWorkspaceMemory(defaults: defaults)
        let pair = AOHWorkspacePair(
            workspaceLinkID: "ws-1", primaryHubID: "hub-tower", aohHubID: "hub-host", primaryHostID: "host-tower", aohHostID: "host-pi"
        )
        memory.remember(pair)
        XCTAssertEqual(memory.entry, .init(pair: pair, removed: false))
        memory.markRemoved(pair)
        memory.remember(pair)
        XCTAssertEqual(memory.entry?.removed, true, "the heartbeats naming the pair again do not undo a removal")
        let relinked = AOHWorkspacePair(
            workspaceLinkID: "ws-2", primaryHubID: "hub-tower", aohHubID: "hub-host", primaryHostID: "host-tower", aohHostID: "host-pi"
        )
        memory.remember(relinked)
        XCTAssertEqual(memory.entry, .init(pair: relinked, removed: false), "a new link is a new workspace")
        defaults.set(Data("not json".utf8), forKey: AOHWorkspaceMemory.key)
        XCTAssertNil(memory.entry, "a damaged value pairs nothing")
        memory.clear()
        XCTAssertNil(defaults.data(forKey: AOHWorkspaceMemory.key))
    }
}
