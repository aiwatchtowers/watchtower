import SwiftUI
import UIKit
import WatchtowerInterface
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// Duo stage A2: buttons that would stretch across the inner display stop at a cap, and the Mac chip keeps its spacing.
extension DuoLayoutTests {

    /// On the inner display in landscape the buttons that would stretch across it stop at `gateButton`, centred:
    /// the Inbox card's Done and Dismiss, its Retry after a press that was not delivered, Welcome's scan and the
    /// saved recording's "See recordings".
    func testGateButtonsCappedAt951() async throws {
        let size = CGSize(width: 951, height: 669)
        let (root, card) = try await hosted(try Self.inboxCard(), size: size)
        defer { card.close() }
        try await assertCapped([InboxText.done, InboxText.dismiss], in: card)

        let request = ActRequest(requestID: "r", target: DemoSeed.Inbox.roundup, verb: .done, params: ActParams())
        let undelivered = [DemoSeed.Inbox.roundup: InboxRowState.refused("Not delivered", .outbox(actionID: "a1", request))]
        let retry = HostedStack(try Self.inboxCard(rows: undelivered), env: root.env, linking: root.linking, size: size)
        defer { retry.close() }
        try await assertCapped(["Retry Done"], in: retry)

        let welcome = HostedStack(WelcomeView(), env: root.env, linking: root.linking, size: size)
        defer { welcome.close() }
        try await assertCapped([PairingText.scanButton], in: welcome)

        let recording = HostedStack(RecordingView(), env: try await savedRecordingEnv(), linking: root.linking, size: size)
        defer { recording.close() }
        try await assertCapped(["See recordings"], in: recording)
    }

    /// A compact iPhone keeps the full-width scan button: capped, its title and icon wrap to two lines.
    func testScanButtonFullWidthOnCompactPhone() async throws {
        let root = try await WorkbenchHostedDemo.root(self)
        let welcome = HostedStack(WelcomeView(), env: root.env, linking: root.linking, size: CGSize(width: 402, height: 874))
        defer { welcome.close() }
        var frame: CGRect?
        try await Self.turn(welcome, "the scan button is drawn") {
            frame = HostedStack.accessibilityFrame(labelled: PairingText.scanButton, in: welcome.window)
            return frame != nil
        }
        // Every turn, so a cap applied after the first layout would be seen.
        _ = welcome.pump { false }
        frame = HostedStack.accessibilityFrame(labelled: PairingText.scanButton, in: welcome.window)
        XCTAssertGreaterThan(try XCTUnwrap(frame).width, PhoneMetrics.gateButton)
    }

    /// On the outer display the hub chip of a tab root keeps the header row's top spacing under the safe area:
    /// Workbench, Apps, the Inbox and the Chats tab's centred message.
    func testHeaderChipBelowSafeAreaAt466() async throws {
        let root = try await WorkbenchHostedDemo.root(self)
        let roots: [(String, AnyView)] = [
            ("Workbench", AnyView(WorkbenchListView())),
            ("Apps", AnyView(AppsView())),
            ("Inbox", AnyView(InboxTabView())),
            // No heartbeat: the gate's message, not the list.
            ("Chats", AnyView(ChatsTabView(shot: ChatsShot(center: root.env.chats))))
        ]
        for (name, view) in roots {
            let host = HostedStack(view, env: root.env, linking: root.linking, size: CGSize(width: 466, height: 678))
            defer { host.close() }
            var chip: CGRect?
            try await Self.turn(host, "\(name): the chip is drawn") {
                chip = HostedStack.accessibilityLabels(in: host.window)
                    .first { $0.contains(" · online") }
                    .flatMap { HostedStack.accessibilityFrame(labelled: $0, in: host.window) }
                return chip != nil
            }
            XCTAssertGreaterThanOrEqual(
                try XCTUnwrap(chip).minY, host.window.safeAreaInsets.top + RowInsets.flat.top, name
            )
        }
    }

    /// Each button no wider than `gateButton`, and the buttons together centred in the window.
    private func assertCapped(_ labels: [String], in host: HostedStack, line: UInt = #line) async throws {
        let frames = { labels.compactMap { HostedStack.accessibilityFrame(labelled: $0, in: host.window) } }
        try await Self.turn(host, "\(labels) are drawn", line: line) { frames().count == labels.count }
        // The cap follows the measured width, a layout pass after the first.
        _ = host.pump { frames().allSatisfy { $0.width <= PhoneMetrics.gateButton } }
        let drawn = frames()
        for (label, frame) in zip(labels, drawn) {
            XCTAssertLessThanOrEqual(frame.width, PhoneMetrics.gateButton, label, line: line)
        }
        let union = drawn.dropFirst().reduce(try XCTUnwrap(drawn.first)) { $0.union($1) }
        XCTAssertEqual(union.midX, host.window.bounds.midX, accuracy: 1, "\(labels) centred", line: line)
    }

    /// The demo's roundup card, which carries the Done and Dismiss bar; `rows` sets its press states.
    private static func inboxCard(rows: [String: InboxRowState] = [:]) throws -> some View {
        let center = InboxCenter.detached()
        center.showForTour(feed: DemoSeed.Inbox.feed(now: Date()), rows: rows)
        let inputs = InboxInputs(capability: "on", hubName: "Acme", grants: .all, now: Date(), host: .mac, startSessions: true)
        return NavigationStack {
            InboxCardDetailView(center: center, cardID: DemoSeed.Inbox.roundup, inputs: inputs, shot: nil)
        }
    }

    /// An environment whose recorder, over a fake engine and clock, has just saved a voice note.
    private func savedRecordingEnv() async throws -> AppEnvironment {
        let engine = FakeAudioEngine()
        let clock = FakeClock()
        let defaults = try makeDefaults()
        let session = try HubSession(
            transport: InMemoryCloudTransport(),
            replicaPath: try makeReplicaPath(),
            backend: .inMemoryDemo,
            defaults: defaults,
            recordingsDirectory: try makeRecordingsDirectory()
        ) { uploader in
            PhoneRecorderController(
                uploader: uploader, engine: engine, notificationCenter: NotificationCenter(),
                now: { clock.now }, tickInterval: nil
            )
        }
        addTeardownBlock { @MainActor in session.stop() }
        try await poll({ session.isBootstrapped }, "the recorder environment booted")
        let env = AppEnvironment.single(session, defaults: defaults)
        await env.recorder.recordVoiceNote()
        clock.advance(60)
        await env.recorder.tick()
        await env.recorder.stop()
        guard case .saved = env.recorder.phase else {
            XCTFail("the recording is not saved: \(env.recorder.phase)")
            throw CancellationError()
        }
        return env
    }
}
