import SwiftUI
import UIKit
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

/// The "Who merges?" segments on a screen.
@MainActor
final class WatchmanMergePickerTests: XCTestCase {
    /// The card's inner width on the narrowest iPhone (375 pt), rounded down.
    private static let narrowWidth: CGFloat = 310

    func testEverySegmentShowsItsWholeTextOnTheNarrowestPhone() throws {
        for selection in WatchmanAutoMerge.allCases {
            let (window, control) = try host(WatchmanMergePicker(selection: selection, isEnabled: true) { _ in })
            defer { window.isHidden = true }
            XCTAssertEqual(control.bounds.width, Self.narrowWidth, accuracy: 1)
            let labels = Self.views(UILabel.self, in: control).filter { $0.text?.isEmpty == false }
            XCTAssertEqual(Set(labels.compactMap(\.text)), ["Me", "Tasks: Watchman", "All: Watchman"])
            for label in labels {
                XCTAssertGreaterThanOrEqual(
                    label.bounds.width + 0.5, label.intrinsicContentSize.width, "\(label.text ?? "") is cut, \(selection) picked")
            }
        }
    }

    func testATapPicksTheSegmentsValue() throws {
        var picked: [WatchmanAutoMerge] = []
        let (window, control) = try host(WatchmanMergePicker(selection: .umbrella, isEnabled: true) { picked.append($0) })
        defer { window.isHidden = true }
        XCTAssertEqual(control.selectedSegmentIndex, 1)
        for index in [0, 2, 1] {
            control.selectedSegmentIndex = index
            control.sendActions(for: .valueChanged)
        }
        XCTAssertEqual(picked, [.off, .all, .umbrella])
    }

    /// A save can fail before the next render: the value never changes for SwiftUI, and the segment still goes back.
    func testAPickThatDoesNotStandGoesBack() throws {
        let (window, control) = try host(WatchmanMergePicker(selection: .off, isEnabled: true) { _ in })
        defer { window.isHidden = true }
        for _ in 0..<2 {
            control.selectedSegmentIndex = 2
            control.sendActions(for: .valueChanged)
            for _ in 0..<HostedStack.maxTurns where control.selectedSegmentIndex != 0 {
                CATransaction.flush()
                RunLoop.main.run(mode: .default, before: .distantPast)
            }
            XCTAssertEqual(control.selectedSegmentIndex, 0)
        }
    }

    func testALockedPickerIsDisabledAndNoValuePicksNoSegment() throws {
        let (window, control) = try host(WatchmanMergePicker(selection: nil, isEnabled: false) { _ in })
        defer { window.isHidden = true }
        XCTAssertFalse(control.isEnabled)
        XCTAssertEqual(control.selectedSegmentIndex, UISegmentedControl.noSegment)
    }

    private func host(_ picker: WatchmanMergePicker) throws -> (UIWindow, UISegmentedControl) {
        let scene = try XCTUnwrap(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.rootViewController = UIHostingController(rootView: VStack { picker }.frame(width: Self.narrowWidth))
        window.makeKeyAndVisible()
        window.layoutIfNeeded()
        let control = try XCTUnwrap(Self.views(UISegmentedControl.self, in: window).first)
        control.layoutIfNeeded()
        return (window, control)
    }

    private static func views<V: UIView>(_ type: V.Type, in root: UIView) -> [V] {
        root.subviews.flatMap { ($0 as? V).map { [$0] } ?? views(type, in: $0) }
    }
}

/// Who approves: a row per document, Me | Watchman, on the narrowest iPhone.
@MainActor
final class WatchmanReviewRowsTests: XCTestCase {
    private static let narrowWidth: CGFloat = 310

    /// The record as the tower writes it feeds the card (unset ones, pre-filled) and the section (stored ones only);
    /// an older tower's record shows neither.
    func testTheSetupRecordFeedsTheCardAndTheSection() {
        let model = WatchmanSetupFixture(reviews: [nil, "me", nil]).model()
        XCTAssertEqual(model.cardReviewDocs, [.design, .plan])
        XCTAssertEqual(model.reviewChoice(.plan), .watchman, "the pre-fill")
        XCTAssertEqual(model.reviewHint, "As on your other projects")
        XCTAssertEqual(model.review(.spec), .me)
        XCTAssertNil(model.review(.design), "unset: no segment in the section")
        let older = WatchmanSetupFixture().model()
        XCTAssertFalse(older.showsReviews)
        XCTAssertEqual(older.cardReviewDocs, [])
    }

    func testEveryRowIsNamedAndItsSegmentsAreWhole() throws {
        let (window, controls) = try host(WatchmanReviewRows(docs: WatchmanReviewDoc.allCases, selection: { _ in .me }, select: { _, _ in }))
        defer { window.isHidden = true }
        XCTAssertEqual(controls.map(\.accessibilityLabel), ["Design", "Spec", "Plan"])
        for control in controls {
            XCTAssertEqual(control.bounds.width, WatchmanReviewRows.segmentsWidth, accuracy: 1)
            let labels = Self.views(UILabel.self, in: control).filter { $0.text?.isEmpty == false }
            XCTAssertEqual(Set(labels.compactMap(\.text)), ["Me", "Watchman"])
            for label in labels {
                XCTAssertGreaterThanOrEqual(label.bounds.width + 0.5, label.intrinsicContentSize.width, "\(label.text ?? "") is cut")
            }
        }
    }

    func testATapPicksItsDocumentsValue() throws {
        var picked: [String] = []
        let (window, controls) = try host(WatchmanReviewRows(docs: [.spec, .plan], selection: { _ in .me }, select: {
            picked.append("\($0.rawValue)=\($1.rawValue)")
        }))
        defer { window.isHidden = true }
        controls[1].selectedSegmentIndex = 1
        controls[1].sendActions(for: .valueChanged)
        controls[0].selectedSegmentIndex = 0
        controls[0].sendActions(for: .valueChanged)
        XCTAssertEqual(picked, ["plan=watchman", "spec=me"])
    }

    /// A save refused before the next render: the stored value never changed for SwiftUI, and the segment goes back.
    func testAPickThatDoesNotStandGoesBack() throws {
        let (window, controls) = try host(WatchmanReviewRows(docs: [.design], selection: { _ in .me }, select: { _, _ in }))
        defer { window.isHidden = true }
        let control = try XCTUnwrap(controls.first)
        control.selectedSegmentIndex = 1
        control.sendActions(for: .valueChanged)
        for _ in 0..<HostedStack.maxTurns where control.selectedSegmentIndex != 0 {
            CATransaction.flush()
            RunLoop.main.run(mode: .default, before: .distantPast)
        }
        XCTAssertEqual(control.selectedSegmentIndex, 0)
    }

    /// An unset one in the section picks no segment; a locked row takes no tap.
    func testUnsetPicksNoSegmentAndLockedRowsAreDisabled() throws {
        let unset: (WatchmanReviewDoc) -> WatchmanReviewer? = { _ in nil }
        let (window, controls) = try host(WatchmanReviewRows(docs: [.plan], selection: unset, isEnabled: false) { _, _ in })
        defer { window.isHidden = true }
        let control = try XCTUnwrap(controls.first)
        XCTAssertEqual(control.selectedSegmentIndex, UISegmentedControl.noSegment)
        XCTAssertFalse(control.isEnabled)
    }

    private func host(_ rows: WatchmanReviewRows) throws -> (UIWindow, [UISegmentedControl]) {
        let scene = try XCTUnwrap(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.rootViewController = UIHostingController(rootView: rows.frame(width: Self.narrowWidth))
        window.makeKeyAndVisible()
        window.layoutIfNeeded()
        let controls = Self.views(UISegmentedControl.self, in: window)
        controls.forEach { $0.layoutIfNeeded() }
        return (window, controls)
    }

    private static func views<V: UIView>(_ type: V.Type, in root: UIView) -> [V] {
        root.subviews.flatMap { ($0 as? V).map { [$0] } ?? views(type, in: $0) }
    }
}
