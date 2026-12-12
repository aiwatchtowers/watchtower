import SwiftUI
import UIKit
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// "Session closed" sits over the whole app (phone session close review round 1): a session opened from Now, a
/// board target or another session pops back to a screen that is not the workbench list, and the toast shows there
/// too. `RootTabView` hosted live over the demo; no wall-clock wait, only bounded run-loop turns.
@MainActor
final class SessionCloseHostedTests: XCTestCase {
    private func demo() async throws -> AppRoot {
        let defaults = try makeDefaults()
        let env = AppEnvironment(backend: .inMemoryDemo, defaults: defaults)
        let hub = DemoSeed.primary
        let session = try HubSession(
            transport: InMemoryCloudTransport(),
            replicaPath: try makeReplicaPath(),
            backend: .inMemoryDemo,
            hubID: hub.hubID,
            defaults: defaults,
            recordingsDirectory: try makeRecordingsDirectory()
        )
        addTeardownBlock { @MainActor in session.stop() }
        env.add(session)
        env.activate(hub.hubID)
        let root = try AppRoot.demo(env, defaults: defaults)
        try await poll({ env.activeSession.isBootstrapped && env.workbenchReplica.snapshot.heartbeat != nil }, "the demo hydrated")
        return root
    }

    func testClosedToastShowsOverTheTabs() async throws {
        let root = try await demo()
        root.env.navigation.tab = .apps
        HostedStack.setAccessibilityAutomation(true)
        defer { HostedStack.setAccessibilityAutomation(false) }
        let host = HostedStack(RootTabView(), env: root.env, linking: root.linking)
        defer { host.close() }
        func toastShown() -> Bool {
            HostedStack.accessibilityLabels(in: host.window).contains { $0.contains("Session closed") }
        }
        XCTAssertFalse(host.pump(until: toastShown), "no close yet")
        for echo in DemoSeed.closeEchoes(now: Date()) where echo.entityID == "17" {
            root.env.sessionStarts.receiveApplied(echo)
        }
        XCTAssertTrue(host.pump(until: toastShown), "the toast over the tabs")
    }

    /// Review round 2: the session screen reports itself on screen in both modes, so the workbench list's
    /// refused-close open does not push a second one over a Watchman chat either. Round 3: that report does not
    /// quiet a Watchman session's permission alerts.
    func testSessionScreenReportsItselfInBothModes() async throws {
        let root = try await demo()
        let hubID = try XCTUnwrap(root.env.activeHubID)
        let armed = Self.watchmanModel(sessionID: 10, armed: true)
        XCTAssertEqual(armed.screen, .watchman)
        let plain = Self.watchmanModel(sessionID: 12, armed: false)
        XCTAssertEqual(plain.screen, .workchat)
        for model in [armed, plain] {
            let screen = AlertDestination.session(hubID: hubID, sessionID: model.sessionID)
            let host = HostedStack(NavigationStack {
                SessionScreenContent(
                    model: model, replica: root.env.workbenchReplica, store: root.env.store, requester: root.env.chatRequests)
            }, env: root.env, linking: root.linking)
            let navigation = root.env.navigation
            XCTAssertTrue(host.pump { navigation.sessionScreenOnTop == screen }, "\(model.screen) reports itself")
            XCTAssertFalse(WorkbenchView.opensForClose(model.sessionID, open: nil, onScreen: navigation.sessionScreenOnTop))
            // Review round 3: only the workchat, whose permission card asks the same thing, quiets the session's
            // alerts; the Watchman chat has no card, so a permission request still shows its banner.
            let options = AlertDestination.foregroundOptions(for: screen, onScreen: navigation.alertOnScreen)
            if model.screen == .watchman {
                XCTAssertEqual(options, [.banner, .sound], "the Watchman chat keeps the alert")
            } else {
                XCTAssertTrue(host.pump { navigation.alertOnScreen == screen }, "the workchat quiets it")
                XCTAssertEqual(AlertDestination.foregroundOptions(for: screen, onScreen: navigation.alertOnScreen), [])
            }
            host.close()
        }
    }

    /// Review round 2: the close dialog on screen carries the confirmation's wording and buttons. (A tap's race
    /// with the dialog's dismissal is `SessionCloseWiringTests.testReaskSurvivesEitherOrder`: UIKit's present and
    /// dismiss transitions run on the clock, which a test does not wait on.)
    func testCloseDialogPresentsTheConfirmation() async throws {
        let root = try await demo()
        let probe = CloseDialogProbe()
        let host = HostedStack(CloseDialogHost(probe: probe), env: root.env, linking: root.linking)
        defer { host.close() }
        XCTAssertTrue(host.pump { Self.alert(in: host)?.title == SessionStartText.closeConfirm }, "the idle confirmation")
        let alert = try XCTUnwrap(Self.alert(in: host))
        XCTAssertEqual(alert.message, SessionStartText.closeDetail)
        XCTAssertEqual(alert.actions.map(\.title), [SessionStartText.closeButton, "Cancel"])
        XCTAssertEqual(alert.actions.first?.style, .destructive)
        XCTAssertEqual(probe.sent, 0)
    }

    private static func watchmanModel(sessionID: Int64, armed: Bool) -> WatchmanSessionViewModel {
        let model = WatchmanSessionViewModel(
            sessionID: sessionID,
            link: .init(send: { _, _, _, _ in }, dismiss: { _ in }, withdraw: { _ in }, sendError: { _ in "" }, undelivered: { "" }),
            now: { Date() },
            wait: { _ in try await sleepUntilCancelled() })
        if armed {
            model.receive(record: WatchmanSession(
                sessionID: sessionID, targetID: 430, armed: true, since: Date(),
                goal: .init(targetID: 430, text: "Ship the export", revision: 1, criteria: [])))
        }
        return model
    }

    /// The alert controller presented over the hosted window, if one is (a confirmation dialog on the phone).
    private static func alert(in host: HostedStack) -> UIAlertController? {
        var top = host.window.rootViewController
        while let next = top?.presentedViewController {
            if let alert = next as? UIAlertController { return alert }
            top = next
        }
        return nil
    }
}

/// What the dialog under test reads and sends.
@MainActor
private final class CloseDialogProbe {
    var current: SessionActionsModel.CloseConfirmation?
    var sent = 0
}

/// The close confirmation alone, opened on the idle wording.
private struct CloseDialogHost: View {
    let probe: CloseDialogProbe
    @State private var shown: SessionActionsModel.CloseConfirmation?

    var body: some View {
        Color.clear
            .closeConfirmation($shown, current: { probe.current }, onConfirm: { _ in probe.sent += 1 })
            .onAppear {
                shown = SessionActionsModel.CloseConfirmation(
                    title: SessionStartText.closeConfirm, button: SessionStartText.closeButton,
                    detail: SessionStartText.closeDetail, stopsAgent: false)
            }
    }
}
