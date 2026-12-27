import SwiftUI
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The start of Watchman from the phone (#3675) for the by-eye comparison with `docs/design/mockups/phone-watchman/`,
/// screens E–R. Synthetic data only.
extension ScreenshotTourTests {
    private typealias Seed = DemoSeed.WatchmanStart

    /// The demo app over what the tower publishes for one frame.
    private func startEnv(
        seenAt: Date? = nil, capable: Bool = true, permissions: Bool = true, chosen: Bool = true, extra: [CloudRecord] = []
    ) async throws -> AppRoot {
        let (root, demo) = try makeDemoRoot()
        try await poll({ Self.isHydrated(root.env) }, "the demo seed hydrated")
        let now = Date()
        let sealing = DemoSeed.hubTransport(inner: demo.transport, seq: DemoSeed.hubSeq(defaults: demo.defaults, now: now))
        try await sealing.save(
            try Seed.records(now: now, seenAt: seenAt, capable: capable, permissions: permissions, chosen: chosen) + extra)
        _ = await root.env.refresh(.pull)
        try await poll({
            let snapshot = root.env.workbenchReplica.snapshot
            return snapshot.heartbeat?.accounts.isEmpty == true
                && snapshot.grant(for: DemoSeed.device.deviceID)?.permissionsAllowed == permissions
        }, "the tower's state landed")
        return root
    }

    /// The tower answering every goal draft while a frame is taken.
    private func answeringDrafts(_ env: AppEnvironment, reached: Bool) -> Task<Void, Never> {
        let (store, outbox) = (env.store, env.activeSession.outbox)
        return Task { @MainActor in
            while !Task.isCancelled {
                for row in (try? store.pendingActions()) ?? [] where row.action.kind == .watchmanStartDraft {
                    var echo = row.action
                    echo.actionSeq = row.actionSeq
                    echo.status = .applied
                    echo.result = Seed.draft(reached: reached)
                    try? await outbox.applyEcho(echo)
                }
                try? await Task.sleep(for: .milliseconds(50))
            }
        }
    }

    func testTheWatchmanStartShots() async throws {
        guard let path = ProcessInfo.processInfo.environment["WATCHTOWER_SHOTS_DIR"],
              ProcessInfo.processInfo.environment["WATCHTOWER_SHOTS_ONLY"] == "watchman-start" else {
            throw XCTSkip("Only with make mobile-shots SHOTS_ONLY=watchman-start")
        }
        let dir = URL(fileURLWithPath: path, isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)

        func shoot(
            _ name: String,
            _ root: AppRoot,
            target: Int64? = Seed.targetID,
            _ runner: SessionRunner = .watchman,
            task: String = "",
            atEnd: Bool = false
        ) async throws {
            let target = root.env.workbenchReplica.snapshot.targets.first { $0.id == target }
            try await ScreenshotHost(directory: dir, env: root.env, linking: root.linking).capture(
                name, Color(.systemGroupedBackground).ignoresSafeArea().sheet(isPresented: .constant(true)) {
                    StartSessionSheet(workbenchID: DemoSeed.acmeID, target: target, fixed: target != nil, runner: runner, task: task) { _ in }
                }, settle: .milliseconds(1_800), startsAtEnd: atEnd)
        }
        func load(_ root: AppRoot, _ stage: Seed.Stage, target: Int64? = Seed.targetID) async throws {
            let env = root.env
            try await Seed.load(stage, target: target, outbox: env.activeSession.outbox, store: env.store)
            try await poll({ env.workbenchReplica.snapshot.pending.contains { $0.action.kind == .watchmanStart } }, "the start landed")
        }

        // The form.
        let ready = try await startEnv()
        try await ScreenshotHost(directory: dir, env: ready.env, linking: ready.linking).capture(
            "watchman-start-E-target", NavigationStack {
                BoardTargetDetailView(replica: ready.env.workbenchReplica, writer: ready.env.boardWriter, targetID: Seed.targetID)
            })
        // Watchman's session and an ordinary one on the same target.
        let shared = DemoSeed.JSON.target(440, workbench: DemoSeed.acmeID, [
            "text": "Settings export", "status": "in_progress", "progress": 0.25, "session_ids": [24, 10]
        ])
        let both = try await startEnv(
            extra: [try DemoSeed.record(kind: .workbenchTarget, id: 440, json: shared, modifiedAt: Date())])
        try await ScreenshotHost(directory: dir, env: both.env, linking: both.linking).capture(
            "watchman-start-sessions-on-it", NavigationStack {
                BoardTargetDetailView(replica: both.env.workbenchReplica, writer: both.env.boardWriter, targetID: 440)
            }, startsAtEnd: true)
        try await shoot("watchman-start-F-me", ready, .me)
        try await shoot("watchman-start-H-no-target", ready, target: nil, task: "Archive closed targets in one tap")
        try await shoot("watchman-start-O-working", ready, target: 440)
        var tower = answeringDrafts(ready.env, reached: false)
        try await shoot("watchman-start-G-goal", ready)
        tower.cancel()
        tower = answeringDrafts(ready.env, reached: true)
        try await shoot("watchman-start-P-reached", ready)
        tower.cancel()
        let unset = try await startEnv(chosen: false)
        tower = answeringDrafts(unset.env, reached: false)
        try await shoot("watchman-start-I-choices", unset, atEnd: true)
        tower.cancel()
        try await shoot("watchman-start-M-grant", try await startEnv(permissions: false))
        try await shoot("watchman-start-M-old-tower", try await startEnv(capable: false))

        // After it was sent.
        let stages: [(String, Seed.Stage)] = [
            ("J-handing", .handing), ("L-refused", .refused(code: "taken_back")), ("Q-not-confirmed", .restarted(session: true)),
            ("R-may-have-started", .restarted(session: false))
        ]
        for (name, stage) in stages {
            let root = try await startEnv()
            try await load(root, stage)
            try await shoot("watchman-start-\(name)", root)
        }
        let away = try await startEnv(seenAt: Date().addingTimeInterval(-3_600))
        try await load(away, .sent)
        try await shoot("watchman-start-K-waits", away)
        let kept = try await startEnv()
        try await load(kept, .restarted(session: false), target: nil)
        try await shoot("watchman-start-R-panel", kept, target: nil, .me)

        let written = try FileManager.default.contentsOfDirectory(atPath: path).filter { $0.hasPrefix("watchman-start-") }
        XCTAssertEqual(written.count, 2 * 16)
    }
}
