import Foundation
import WatchtowerE2ETesting
import WatchtowerKit
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The Watchman setup wired to a session: a save goes through the outbox and its outcome comes back to its workbench.
@MainActor
final class WatchmanSettingsCenterTests: XCTestCase {
    func testASaveGoesOutAndItsEchoSettlesIt() async throws {
        let session = try makeSession()
        await session.waitForBoot()
        session.watchmanSettings.reading = WatchmanSetupFixture()
        let model = session.watchmanSettings.model(workbenchID: 1)
        XCTAssertTrue(model === session.watchmanSettings.model(workbenchID: 1), "one model per workbench")
        model.pick(.off)
        model.save()
        try await poll({ self.queued(session) != nil }, "the save queued")
        let row = try XCTUnwrap(queued(session))
        XCTAssertEqual(row.action.params["command"], .string("watchman.settings_set"))

        var echo = row.action
        echo.status = .applied
        try await session.outbox.applyEcho(echo)
        try await poll({ !model.isSaving }, "the save settled")
        XCTAssertFalse(model.needsSetup)
        XCTAssertNil(model.problem)
    }

    /// Two workbenches, one refused save: the reason shows in its own only, and leaving the screen clears the row.
    func testARefusalReachesOnlyItsWorkbench() async throws {
        let session = try makeSession()
        await session.waitForBoot()
        session.watchmanSettings.reading = WatchmanSetupFixture(value: "off", source: "project")
        let first = session.watchmanSettings.model(workbenchID: 1)
        let second = session.watchmanSettings.model(workbenchID: 2)
        first.setAutoMerge(.all)
        try await poll({ self.queued(session) != nil }, "the save queued")
        var echo = try XCTUnwrap(queued(session)).action
        echo.status = .failed
        echo.reason = .deviceNotAllowed
        echo.errorMessage = "This phone is not allowed to decide for Watchman."
        try await session.outbox.applyEcho(echo)
        try await poll({ first.problem != nil }, "the refusal shown")
        XCTAssertEqual(first.problem, "This phone is not allowed to decide for Watchman.")
        XCTAssertEqual(first.autoMerge, .off)
        XCTAssertNil(second.problem)
        first.forgetSeenFailure()
        XCTAssertNil(queued(session))
    }

    /// The tower is off: the save leaves the outbox after ten minutes, so it cannot land later.
    func testAnUnansweredSaveIsWithdrawn() async throws {
        let sleeper = TickSleeper()
        let clock = MutableClock()
        let session = try makeSession(sleeper: sleeper, clock: clock)
        await session.waitForBoot()
        // Only an ordered action can be withdrawn.
        try await session.outbox.enableOrderedActions()
        session.watchmanSettings.reading = WatchmanSetupFixture(value: "off", source: "project")
        let model = session.watchmanSettings.model(workbenchID: 1)
        model.setAutoMerge(.all)
        try await pollBounded({ self.queued(session) != nil }, "the save queued")
        try await pollBounded({ sleeper.requested.contains { $0 > .seconds(590) && $0 <= .seconds(600) } }, "the window timed")
        clock.advance(601)
        // The outbox's rows re-arm the timer, so it may not be waiting yet at the first tick.
        try await pollBounded({
            sleeper.tick()
            return !model.isSaving
        }, "the save given up")
        XCTAssertEqual(model.autoMerge, .off)
        XCTAssertEqual(model.problem, WatchmanSettingsModel.noAnswer)
        try await pollBounded({ self.queued(session) == nil }, "the save withdrawn")
        XCTAssertEqual(model.problem, WatchmanSettingsModel.noAnswer)
    }

    /// The caption follows the clock: a heartbeat gone stale reads as a tower that is away.
    func testTheCaptionFollowsTheClock() {
        let at = Date(timeIntervalSince1970: 1_765_000_000)
        let heartbeat = HeartbeatPayload(
            updatedAt: at, appVersion: "1.0", hubID: "hub", macName: "Acme Mac", flavor: .default,
            lastPublishAt: at, lastRelayAt: at, relayBacklog: 0, accounts: [],
            enabledAt: at, ownerUser: "_user", sharing: .none)
        XCTAssertEqual(WatchmanSaveStatus.caption(heartbeat: heartbeat, now: at), BoardWriteText.sending)
        XCTAssertEqual(WatchmanSaveStatus.caption(heartbeat: heartbeat, now: at + 3600), BoardWriteText.waitingForMac)
    }

    /// A source set after the screen asked for its model still reaches it (the slice mounts later than the session).
    func testALateSourceReachesAnOpenModel() async throws {
        let session = try makeSession()
        let model = session.watchmanSettings.model(workbenchID: 1)
        XCTAssertNil(model.choice)
        session.watchmanSettings.reading = WatchmanSetupFixture(armed: true)
        XCTAssertEqual(model.choice, .all)
        await session.waitForBoot()
    }

    func testReturnEndsTheGoalEdit() {
        XCTAssertTrue(WatchmanGoalField.isReturn(from: "Small PRs", to: "Small PRs\n"))
        XCTAssertFalse(WatchmanGoalField.isReturn(from: "Small PRs", to: "Small PRs."))
        XCTAssertFalse(WatchmanGoalField.isReturn(from: "", to: "Pasted\ntext"))
    }

    private func queued(_ session: HubSession) -> PendingAction? {
        (try? session.store.pendingActions())?.first { $0.action.kind == .watchmanAct }
    }

    private func makeSession(sleeper: TickSleeper? = nil, clock: MutableClock = MutableClock()) throws -> HubSession {
        let sleeper = sleeper ?? TickSleeper()
        let session = try HubSession(
            transport: InMemoryCloudTransport(),
            replicaPath: try makeReplicaPath(),
            backend: .live,
            hubID: TestE2E.hubID.uuidString,
            linkedDevice: LinkedDevice(
                deviceID: TestE2E.deviceID.uuidString, name: "Colleague A's iPhone", model: "iPhone", appVersion: "1.0",
                scope: .private, userRecordName: "_owner-acme"),
            keys: try TestPhone.keys(),
            defaults: try makeDefaults(),
            recordingsDirectory: try makeRecordingsDirectory(),
            now: { clock.now },
            sleep: { try await sleeper.sleep($0) }
        )
        closeAtTeardown(session)
        return session
    }
}
