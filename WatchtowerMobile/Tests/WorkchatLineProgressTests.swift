import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// "Agent took it" under a submitted line (#2936, spec 2026-12-13 §3.2).
final class WorkchatLineProgressTests: XCTestCase {
    private let delivered = Date(timeIntervalSince1970: 1_700_000_000)

    private func session(_ kind: String, stateAt: Date?, glyph: String? = nil) throws -> TerminalSessionState {
        var overrides: [String: Any] = ["state_kind": kind]
        if let glyph { overrides["state_glyph"] = glyph }
        if let stateAt { overrides["state_at"] = stateAt.timeIntervalSince1970 }
        return try mirror(TerminalSessionState.self, DemoSeed.JSON.session(31, workbench: 7, overrides))
    }

    private func caption(_ delivery: SessionInputDelivery, _ session: TerminalSessionState, stale: Bool = false) -> String? {
        WorkchatLineProgress.caption(delivery: delivery, deliveredAt: delivered, session: session, stale: stale)
    }

    func testSubmittedThenWorkingSaysTaken() throws {
        XCTAssertEqual(caption(.submitted, try session("working", stateAt: delivered.addingTimeInterval(0.5))), "Agent took it")
    }

    /// The agent may start before the phone sees the echo: a 2 s lead.
    func testWorkingJustBeforeDeliverySaysTaken() throws {
        XCTAssertEqual(caption(.submitted, try session("working", stateAt: delivered.addingTimeInterval(-1.5))), "Agent took it")
        XCTAssertNil(caption(.submitted, try session("working", stateAt: delivered.addingTimeInterval(-3))))
    }

    /// Working only for background agents or shells (the hub's background glyphs) is not the agent taking the line.
    func testBackgroundWorkNeverClaimsTaken() throws {
        let justBefore = delivered.addingTimeInterval(-1)
        XCTAssertNil(caption(.submitted, try session("working", stateAt: justBefore, glyph: "hourglass")))
        XCTAssertNil(caption(.submitted, try session("working", stateAt: justBefore, glyph: "person.2.fill")))
        XCTAssertEqual(caption(.submitted, try session("working", stateAt: justBefore)), "Agent took it")
    }

    func testQueuedLineNeverClaimsTaken() throws {
        XCTAssertNil(caption(.queued, try session("working", stateAt: delivered.addingTimeInterval(1))))
    }

    /// A queued line on a record that does not advertise while-working input reads "Sent" (`resolved`), but the
    /// Mac queued it: never "Agent took it".
    func testQueuedLineResolvedAsSubmittedNeverClaimsTaken() throws {
        var noWhileWorking = DemoSeed.JSON.session(31, workbench: 7, ["state_kind": "working"])
        noWhileWorking["state_at"] = delivered.addingTimeInterval(1).timeIntervalSince1970
        noWhileWorking["phone"] = ["input": true, "input_while_working": false, "permission_answer": true, "interrupt": true]
        let held = try mirror(TerminalSessionState.self, noWhileWorking)
        XCTAssertEqual(SessionInputDelivery.queued.resolved(for: held), .submitted)
        XCTAssertNil(caption(.queued, held))
    }

    /// The Mac is away (or the chat is the kept copy): a cached Working state that qualifies claims nothing.
    func testMacAwayCachedWorkingNeverClaimsTaken() throws {
        let session = try session("working", stateAt: delivered.addingTimeInterval(1))
        XCTAssertEqual(caption(.submitted, session), "Agent took it")
        XCTAssertNil(caption(.submitted, session, stale: true))
    }

    func testTypedLineNeverClaimsTaken() throws {
        XCTAssertNil(caption(.typed, try session("working", stateAt: delivered.addingTimeInterval(1))))
    }

    func testIdleAfterTurnShowsEchoNotTaken() throws {
        XCTAssertNil(caption(.submitted, try session("stopped", stateAt: delivered.addingTimeInterval(1))))
    }

    func testMacAwayKeepsSent() throws {
        // The Mac went away before the hook reported Working: the bubble keeps "Sent".
        let session = try session("running", stateAt: delivered.addingTimeInterval(-10))
        XCTAssertNil(caption(.submitted, session))
        XCTAssertEqual(SessionInputDelivery.submitted.caption(for: session), "Sent")
    }

    func testUnknownTimesNeverClaimTaken() throws {
        XCTAssertNil(caption(.submitted, try session("working", stateAt: nil)))
        XCTAssertNil(
            WorkchatLineProgress.caption(delivery: .submitted, deliveredAt: nil, session: try session("working", stateAt: delivered), stale: false)
        )
    }

    /// The sender stamps the first sighting of a line's `applied` echo from its injected clock; a repeated echo
    /// keeps it.
    @MainActor
    func testSenderStampsTheFirstAppliedSighting() {
        var clock = delivered
        let sender = SessionInputSender(enqueue: { _, _, _ in "" }, remove: { _ in }, now: { clock })
        let echo = ActionRequestPayload(id: "line-1", kind: .sessionInput, entityID: "31", params: [:], createdAt: delivered)
        sender.receiveApplied(echo)
        clock = delivered.addingTimeInterval(5)
        sender.receiveApplied(echo)
        XCTAssertEqual(sender.lineDeliveries["line-1"], .submitted)
        XCTAssertEqual(sender.lineDeliveredAt["line-1"], delivered)
    }

    /// The echo's arrival, taken before the main-actor hop, is the delivery time, not the later hop's clock.
    @MainActor
    func testDeliveredAtIsTheArrivalBeforeTheHop() {
        let sender = SessionInputSender(enqueue: { _, _, _ in "" }, remove: { _ in }, now: { self.delivered.addingTimeInterval(3) })
        let echo = ActionRequestPayload(id: "line-2", kind: .sessionInput, entityID: "31", params: [:], createdAt: delivered)
        sender.receiveApplied(echo, arrived: delivered)
        XCTAssertEqual(sender.lineDeliveredAt["line-2"], delivered)
    }

    // MARK: - When the caption re-reads reachability

    private func heartbeat(at updatedAt: Date) -> HeartbeatPayload {
        HeartbeatPayload(
            updatedAt: updatedAt, appVersion: "1.0", hubID: "hub", macName: "Acme Mac", flavor: .default,
            lastPublishAt: updatedAt, lastRelayAt: updatedAt, relayBacklog: 0, accounts: [], enabledAt: updatedAt,
            ownerUser: "owner", sharing: .none
        )
    }

    /// The heartbeat's time plus the stale window, matching `MacStatus.isOnline` on both sides of it.
    func testAwayAtIsTheHeartbeatExpiry() throws {
        let beat = heartbeat(at: delivered)
        let awayAt = try XCTUnwrap(MacReachability.awayAt(heartbeat: beat, linked: true, now: delivered))
        XCTAssertEqual(awayAt, delivered.addingTimeInterval(2100))
        XCTAssertTrue(MacReachability.of(heartbeat: beat, linked: true, now: awayAt.addingTimeInterval(-1)).isOnline)
        XCTAssertFalse(MacReachability.of(heartbeat: beat, linked: true, now: awayAt).isOnline)
    }

    func testAwayAtIsNilWhenNotOnline() {
        let beat = heartbeat(at: delivered)
        XCTAssertNil(MacReachability.awayAt(heartbeat: beat, linked: true, now: delivered.addingTimeInterval(2100)))
        XCTAssertNil(MacReachability.awayAt(heartbeat: beat, linked: false, now: delivered))
        XCTAssertNil(MacReachability.awayAt(heartbeat: nil, linked: true, now: delivered))
    }
}
