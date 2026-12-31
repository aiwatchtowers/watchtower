import SwiftUI
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// Session speed metrics (#4099): one `session_start` sample from the tap to the sheet opening the started session by
/// itself, over the demo board and a real outbox. The clock is the test's: no test waits on time.
@MainActor
final class SessionStartConfirmTests: XCTestCase {
    private let targetID: Int64 = 400
    /// A demo session, so the sheet has a record to open.
    private let sessionID: Int64 = 11
    private var subject: StartSubject { .target(targetID) }
    private let tappedAt = Date(timeIntervalSince1970: 1_800_000_000)
    private var time = Date(timeIntervalSince1970: 1_800_000_000)

    private final class Samples {
        var kinds: [ActionKind] = []
        var ms: [Int] = []
    }

    private struct Fixture {
        let store: ReplicaStore
        let outbox: ActionOutbox
        let starter: SessionStarter
        let samples: Samples
    }

    private func makeFixture() async throws -> Fixture {
        let store = try TestPhone.replica()
        let outbox = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: DemoSeed.device.deviceID)
        let samples = Samples()
        let starter = makeStarter(store: store, outbox: outbox, samples: samples)
        return Fixture(store: store, outbox: outbox, starter: starter, samples: samples)
    }

    private func makeStarter(store: ReplicaStore, outbox: ActionOutbox, samples: Samples) -> SessionStarter {
        SessionStarter.sending(through: outbox, store: store, now: { self.time }, recordConfirm: { kind, ms in
            samples.kinds.append(kind)
            samples.ms.append(ms)
        })
    }

    private func params() throws -> SessionStartParams {
        let target = try XCTUnwrap(try demoSnapshot(now: tappedAt).targets.first { $0.id == targetID })
        return StartSessionDraft(target: target).params(workbenchID: DemoSeed.acmeID, mode: .new, grant: StartGrant(nil))
    }

    private func snapshot() throws -> WorkbenchReplicaSnapshot {
        try demoSnapshot(now: tappedAt)
    }

    /// The start is sent from a sheet, which follows it.
    private func send(_ fixture: Fixture) async throws -> SheetStarts {
        var sheet = SheetStarts()
        sheet.tapped(on: subject)
        try await fixture.starter.start(targetID: targetID, params: try params())
        sheet.sent(fixture.starter.attempt(subject)?.actionID, on: subject)
        return sheet
    }

    /// The tower's answer to the last row, as the starter gets it.
    private func answered(_ fixture: Fixture, _ status: ActionStatus) throws -> ActionRequestPayload {
        var echo = try XCTUnwrap(fixture.store.pendingActions().last).action
        echo.status = status
        if status == .applied { echo.result = ["session_id": .integer(sessionID)] }
        return echo
    }

    private func toOpen(_ sheet: SheetStarts, _ starter: SessionStarter) throws -> Int64? {
        sheet.sessionToOpen(on: subject, attempt: starter.attempt(subject), snapshot: try snapshot())
    }

    func testStartRecordsFromTapToOpen() async throws {
        let fixture = try await makeFixture()
        let sheet = try await send(fixture)
        fixture.starter.receiveApplied(try answered(fixture, .applied))
        XCTAssertEqual(try toOpen(sheet, fixture.starter), sessionID)
        // A record still starting keeps the attempt after the open, so the second call below has one to look at.
        var starting = try snapshot()
        starting.sessions = [try mirror(
            TerminalSessionState.self,
            DemoSeed.JSON.session(sessionID, workbench: DemoSeed.acmeID, ["live": false, "state_kind": "not_started", "starting": true]))]

        time = tappedAt.addingTimeInterval(4.2)
        try fixture.starter.openedEarly(subject, snapshot: starting, timed: true)
        XCTAssertNotNil(fixture.starter.attempt(subject))
        time = tappedAt.addingTimeInterval(5)
        try fixture.starter.openedEarly(subject, snapshot: starting, timed: true)

        XCTAssertEqual(fixture.samples.kinds, [.sessionStart])
        XCTAssertEqual(fixture.samples.ms, [4200])
    }

    /// The resend is a new action the sheet did not send, so it never opens it by itself.
    func testStartResentFromNotDeliveredRecordsNothing() async throws {
        let fixture = try await makeFixture()
        let sheet = try await send(fixture)
        let first = try XCTUnwrap(fixture.starter.attempt(subject)).actionID

        time = tappedAt.addingTimeInterval(3)
        try await fixture.outbox.applyEcho(try answered(fixture, .failed))
        try await fixture.starter.retryUndelivered(first) { [outbox = fixture.outbox] in try await outbox.retry(id: first) }
        time = tappedAt.addingTimeInterval(6)
        fixture.starter.receiveApplied(try answered(fixture, .applied))
        let resent = try XCTUnwrap(fixture.starter.attempt(subject))

        XCTAssertNotEqual(resent.actionID, first)
        XCTAssertNil(try toOpen(sheet, fixture.starter), "no auto-open")
        var followed = SheetStarts()
        followed.sent(resent.actionID, on: subject)
        XCTAssertEqual(try toOpen(followed, fixture.starter), sessionID, "nothing else holds it back")
        XCTAssertEqual(fixture.samples.ms, [])
    }

    func testBackgroundBeforeOpenRecordsNothing() async throws {
        let fixture = try await makeFixture()
        var sheet = try await send(fixture)
        sheet.enteredBackground()
        time = tappedAt.addingTimeInterval(1_200)
        fixture.starter.receiveApplied(try answered(fixture, .applied))
        XCTAssertEqual(try toOpen(sheet, fixture.starter), sessionID, "it still opens")

        try fixture.starter.openedEarly(subject, snapshot: try snapshot(), timed: sheet.timesOpen(on: subject))

        XCTAssertEqual(fixture.samples.ms, [])
    }

    func testStartTappedAfterTheReturnIsTimed() async throws {
        let fixture = try await makeFixture()
        var sheet = SheetStarts()
        sheet.enteredBackground()
        sheet.tapped(on: subject)
        try await fixture.starter.start(targetID: targetID, params: try params())
        sheet.sent(fixture.starter.attempt(subject)?.actionID, on: subject)
        fixture.starter.receiveApplied(try answered(fixture, .applied))
        XCTAssertTrue(sheet.timesOpen(on: subject))

        time = tappedAt.addingTimeInterval(2)
        try fixture.starter.openedEarly(subject, snapshot: try snapshot(), timed: sheet.timesOpen(on: subject))

        XCTAssertEqual(fixture.samples.ms, [2000])
    }

    /// The save ends after the app left: the tap is what the background is measured from.
    func testBackgroundWhileTheStartIsBeingQueuedRecordsNothing() async throws {
        let fixture = try await makeFixture()
        var sheet = SheetStarts()
        sheet.tapped(on: subject)
        try await fixture.starter.start(targetID: targetID, params: try params())
        sheet.enteredBackground()
        sheet.sent(fixture.starter.attempt(subject)?.actionID, on: subject)
        time = tappedAt.addingTimeInterval(600)
        fixture.starter.receiveApplied(try answered(fixture, .applied))
        XCTAssertEqual(try toOpen(sheet, fixture.starter), sessionID, "it still opens")

        try fixture.starter.openedEarly(subject, snapshot: try snapshot(), timed: sheet.timesOpen(on: subject))

        XCTAssertEqual(fixture.samples.ms, [])
    }

    func testAStartOnAnotherSubjectDoesNotTimeTheOneBeforeTheBackground() {
        let other = StartSubject.untargeted(workbenchID: DemoSeed.acmeID)
        var sheet = SheetStarts()
        sheet.tapped(on: subject)
        sheet.sent("a", on: subject)
        sheet.enteredBackground()
        sheet.tapped(on: other)
        sheet.sent("b", on: other)

        XCTAssertFalse(sheet.timesOpen(on: subject))
        XCTAssertTrue(sheet.timesOpen(on: other))
    }

    // MARK: - The sheet

    func testHostedStartIsTimed() async throws {
        let samples = try await samplesOfHostedStart(backgrounded: false)
        XCTAssertEqual(samples, [ActionKind.sessionStart.rawValue])
    }

    func testHostedStartAcrossABackgroundRecordsNothing() async throws {
        let samples = try await samplesOfHostedStart(backgrounded: true)
        XCTAssertEqual(samples, [])
    }

    @Observable fileprivate final class Scene {
        var phase = ScenePhase.active
    }

    private struct InScene<Screen: View>: View {
        let scene: Scene
        let screen: Screen

        var body: some View { screen.environment(\.scenePhase, scene.phase) }
    }

    /// A start tapped on the hosted sheet, answered by the tower, followed until the sheet opens its session: the kinds
    /// of the confirm samples written.
    private func samplesOfHostedStart(backgrounded: Bool) async throws -> [String] {
        let root = try await WorkbenchHostedDemo.root(self)
        let env = root.env
        let target = try XCTUnwrap(env.workbenchReplica.snapshot.targets.first { $0.id == targetID })
        HostedStack.setAccessibilityAutomation(true)
        addTeardownBlock { @MainActor in HostedStack.setAccessibilityAutomation(false) }
        var opened: Int64?
        let scene = Scene()
        let screen = StartSessionSheet(workbenchID: DemoSeed.acmeID, target: target, fixed: true) { opened = $0 }
        let host = HostedStack(InScene(scene: scene, screen: screen), env: env, linking: root.linking)
        defer { host.close() }
        try await host.settle { WorkbenchHostedDemo.labels().contains("Start session") }
        XCTAssertTrue(WorkbenchHostedDemo.activate("Start session"))
        if backgrounded {
            scene.phase = .background
            _ = host.pump { false }
            scene.phase = .active
            _ = host.pump { false }
        }
        let store = env.activeSession.store
        func start() -> PendingAction? { (try? store.pendingActions())?.last { $0.action.kind == .sessionStart } }
        // The starter keeps the attempt when the send is over; an answer before that would be written over.
        try await pollBounded({ env.sessionStarts.attempt(self.subject) != nil }, "the start was never queued")
        var echo = try XCTUnwrap(start()).action
        echo.status = .applied
        echo.result = ["session_id": .integer(sessionID)]
        env.sessionStarts.receiveApplied(echo)
        try await host.settle { opened == self.sessionID }
        return try store.confirmSamples(since: .distantPast).map(\.kind)
    }

    func testStartWhoseSessionAlreadyFailedRecordsNothing() async throws {
        let fixture = try await makeFixture()
        let sheet = try await send(fixture)
        fixture.starter.receiveApplied(try answered(fixture, .applied))
        var failed = try snapshot()
        failed.sessions = [try mirror(
            TerminalSessionState.self,
            DemoSeed.JSON.session(sessionID, workbench: DemoSeed.acmeID, ["live": false, "state_kind": "failed"]))]
        XCTAssertEqual(
            sheet.sessionToOpen(on: subject, attempt: fixture.starter.attempt(subject), snapshot: failed), sessionID,
            "it still opens")

        time = tappedAt.addingTimeInterval(2)
        try fixture.starter.openedEarly(subject, snapshot: failed, timed: sheet.timesOpen(on: subject))

        XCTAssertEqual(fixture.samples.ms, [])
    }

    func testFailedStartRecordsNothing() async throws {
        let fixture = try await makeFixture()
        let sheet = try await send(fixture)

        time = tappedAt.addingTimeInterval(2)
        fixture.starter.receiveApplied(try answered(fixture, .failed))
        try await fixture.outbox.applyEcho(try answered(fixture, .failed))

        XCTAssertNil(try toOpen(sheet, fixture.starter), "the sheet opens nothing")
        XCTAssertEqual(fixture.samples.ms, [])

        struct Offline: Error {}
        let unsent = SessionStarter(
            enqueue: { _, _, _ in throw Offline() }, remove: { _ in }, now: { self.time },
            recordConfirm: { _, ms in fixture.samples.ms.append(ms) })
        do {
            try await unsent.start(targetID: targetID, params: try params())
            XCTFail("the enqueue failed")
        } catch is Offline {}
        try unsent.openedEarly(subject, snapshot: try snapshot(), timed: true)
        XCTAssertEqual(fixture.samples.ms, [])
    }

    func testSheetClosedBeforeOpenRecordsNothing() async throws {
        let fixture = try await makeFixture()
        var sheet = try await send(fixture)

        time = tappedAt.addingTimeInterval(2)
        sheet.leave()
        try fixture.starter.clear(subject)
        time = tappedAt.addingTimeInterval(4)
        fixture.starter.receiveApplied(try answered(fixture, .applied))

        XCTAssertNotNil(try snapshot().session(sessionID))
        XCTAssertNil(try toOpen(sheet, fixture.starter))
        XCTAssertEqual(fixture.samples.ms, [])
    }

    /// The condition is the sheet's: a start rebuilt after a restart was not sent by it, so it is never opened by
    /// itself and `openedEarly` is not reached.
    func testRestoredAttemptRecordsNothing() async throws {
        let fixture = try await makeFixture()
        _ = try await send(fixture)
        let relaunched = makeStarter(store: fixture.store, outbox: fixture.outbox, samples: fixture.samples)
        time = tappedAt.addingTimeInterval(4)
        relaunched.receiveApplied(try answered(fixture, .applied))
        let restored = try XCTUnwrap(relaunched.attempt(subject))

        XCTAssertNil(try toOpen(SheetStarts(), relaunched), "not sent here")
        var followed = SheetStarts()
        followed.sent(restored.actionID, on: subject)
        XCTAssertEqual(try toOpen(followed, relaunched), sessionID, "nothing else holds it back")
        XCTAssertEqual(fixture.samples.ms, [])
    }

    func testClockSteppedBackRecordsNothing() async throws {
        let fixture = try await makeFixture()
        _ = try await send(fixture)
        fixture.starter.receiveApplied(try answered(fixture, .applied))

        time = tappedAt.addingTimeInterval(-1)
        try fixture.starter.openedEarly(subject, snapshot: try snapshot(), timed: true)

        XCTAssertEqual(fixture.samples.ms, [])
    }

    /// Over the app's own starter, so the session's writer is the one that is wired.
    func testStartWritesAConfirmRow() async throws {
        let clock = MutableClock()
        clock.advance(tappedAt.timeIntervalSince(clock.now))
        let session = try HubSession(
            transport: InMemoryCloudTransport(),
            replicaPath: try makeReplicaPath(),
            hubID: TestHub.acme,
            defaults: try makeDefaults(),
            recordingsDirectory: try makeRecordingsDirectory(),
            route: .hostedRelay(macDeviceID: "mac-acme"),
            now: { clock.now },
            remoteFetch: { _ in },
            sleep: { _ in try await sleepUntilCancelled() })
        addTeardownBlock { @MainActor in session.stop() }
        await session.waitForBoot()

        try await session.sessionStarts.start(targetID: targetID, params: try params())
        clock.advance(4.2)
        try session.sessionStarts.openedEarly(subject, snapshot: try snapshot(), timed: true)

        let written = try session.store.confirmSamples(since: .distantPast)
        XCTAssertEqual(written.map(\.kind), [ActionKind.sessionStart.rawValue])
        XCTAssertEqual(written.map(\.transport), [.relay])
        XCTAssertEqual(written.map(\.confirmMs), [4200])
    }
}
