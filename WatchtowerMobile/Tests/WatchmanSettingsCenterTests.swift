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

    private func makeSession() throws -> HubSession {
        let sleeper = TickSleeper()
        let clock = MutableClock()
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
