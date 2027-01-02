import SwiftUI
import WatchtowerDesign
import WatchtowerKit
import XCTest
@testable import WatchtowerMobile

/// The Watchman setup section, merge cards on Sessions and Project setup for the by-eye comparison with
/// `docs/design/mockups/watchman-settings/` and `docs/design/mockups/watchman-one/`. Synthetic data only.
extension ScreenshotTourTests {
    func testTheWatchmanShots() async throws {
        guard let path = ProcessInfo.processInfo.environment["WATCHTOWER_SHOTS_DIR"],
              ProcessInfo.processInfo.environment["WATCHTOWER_SHOTS_ONLY"] == "watchman" else {
            throw XCTSkip("Only with make mobile-shots SHOTS_ONLY=watchman")
        }
        let dir = URL(fileURLWithPath: path, isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let suite = "watchman-shots-\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        addTeardownBlock { defaults.removePersistentDomain(forName: suite) }
        let root = try AppRoot.demo(AppEnvironment(backend: .inMemoryDemo, defaults: defaults), defaults: defaults)
        let host = ScreenshotHost(directory: dir, env: root.env, linking: root.linking)

        let refused = WatchmanSetupFixture().model(refusal: "Couldn't save the Watchman settings: this phone is not allowed to decide for Watchman.")
        refused.editGoal("Never touch billing without asking me.")
        refused.save()
        try await poll({ refused.problem != nil }, "the refusal shown")
        let section = WatchmanSetupFixture(
            value: "umbrella", source: "project", goal: "Never touch billing without asking me. Prefer small PRs.",
            learning: "Agrees with you on 86% · backtest 6 Dec", reviews: ["me", "me", "watchman"]).model()
        try await host.captureThree("watchman-section-refused", NavigationStack { WatchmanSettingsView(model: refused) })
        try await host.captureThree("watchman-section", NavigationStack { WatchmanSettingsView(model: section) })

        // The merge cards on top of Sessions (#3058), over the hydrated demo's acme workbench.
        let (sessionsRoot, demo) = try makeDemoRoot()
        try await poll({ Self.isHydrated(sessionsRoot.env) }, "the demo seed hydrated")
        let feed = WatchmanFeedFixture.record([
            WatchmanFeedFixture.merge(1, at: "2026-12-12T13:00:00Z", pr: 42, prURL: "https://github.com/acme/app/pull/42"),
            WatchmanFeedFixture.merge(2, at: "2026-12-12T13:01:00Z", pr: 0, base: "feature/umbrella"),
            WatchmanFeedFixture.merge(3, at: "2026-12-12T13:02:00Z", pr: 0, notLanded: "2026-12-12T13:30:00Z")
        ], workbenchID: DemoSeed.acmeID)
        try await ScreenshotHost(directory: dir, env: sessionsRoot.env, linking: sessionsRoot.linking).captureThree(
            "watchman-merge-cards", NavigationStack {
                WorkbenchView(
                    replica: sessionsRoot.env.workbenchReplica, writer: sessionsRoot.env.boardWriter, workbenchID: DemoSeed.acmeID,
                    feed: WatchmanFeedSource(record: feed))
            })
        // docs/design/mockups/watchman-sub-sessions 4b: merges the owner stopped with a line.
        let wrote = WatchmanFeedFixture.record([
            WatchmanFeedFixture.merge(
                1, at: "2026-12-12T13:00:00Z", pr: 12, prURL: "https://github.com/acme/app/pull/12", reason: "owner_wrote"),
            WatchmanFeedFixture.merge(
                2, at: "2026-12-12T13:01:00Z", pr: 0, base: "feature/quiet-start", branch: "task/inbox-cleanup",
                title: "Inbox cleanup", reason: "owner_wrote")
        ], workbenchID: DemoSeed.acmeID)
        try await ScreenshotHost(directory: dir, env: sessionsRoot.env, linking: sessionsRoot.linking).captureThree(
            "watchman-merge-cards-owner-wrote", NavigationStack {
                WorkbenchView(
                    replica: sessionsRoot.env.workbenchReplica, writer: sessionsRoot.env.boardWriter, workbenchID: DemoSeed.acmeID,
                    feed: WatchmanFeedSource(record: wrote))
            })
        try await captureUnreadAsks(
            ScreenshotHost(directory: dir, env: sessionsRoot.env, linking: sessionsRoot.linking), demo: demo)
        let setup = OrchestratorSetup(
            workbenchID: 7, instructions: "Run the tests before you hand back. Keep PRs small.",
            procedure: "Plan, build, review, merge into the umbrella.",
            columns: [.init(id: 1, title: "To Do", status: "todo"), .init(id: 2, title: "In review", status: "in_review")])
        try await host.captureThree(
            "watchman-project-setup", NavigationStack { ProjectSetupPage(setup: setup, settings: section) })
    }

    /// Mockup 3d: an ask Watchman left to the owner because their own words in the session could not be read. The phone has
    /// no journal card; the reason is the answer of the closed ask.
    private func captureUnreadAsks(_ host: ScreenshotHost, demo: DemoHub) async throws {
        let now = Date()
        let env = host.env
        let reasons: [Int64: String] = [
            414: "could not read what you wrote in this session",
            415: "the conversation of “Inbox cleanup of the old cards and their archive” is gone; check that you did not ask to wait"
        ]
        let sealing = DemoSeed.hubTransport(inner: demo.transport, seq: DemoSeed.hubSeq(defaults: demo.defaults, now: now))
        try await sealing.save(try reasons.map { id, reason in
            let stamp = DemoSeed.JSON.stamp(now.addingTimeInterval(-600))
            let question: [String: Any] = [
                "id": "cards", "question": "Archive or delete the old cards?", "options": [["label": "Archive"], ["label": "Delete"]]
            ]
            return try DemoSeed.record(kind: .ownerAsk, id: id, json: DemoSeed.JSON.ask(id, workbench: DemoSeed.acmeID, [
                "session_id": 11, "target_id": 415, "kind": "question", "title": "Archive or delete the old cards?",
                "status": "delivered", "created_at": stamp, "answered_at": stamp, "delivered_at": stamp,
                "payload": ["questions": [question]],
                "answer": ["verdict": "", "checklist": [Any](), "comments": [Any](), "note": "",
                           "answers": [["id": "cards", "labels": [Any](), "other": "Parked for the owner: " + reason]]]
            ]), modifiedAt: now)
        })
        _ = await env.refresh(.pull)
        try await poll({ Set(env.workbenchReplica.snapshot.asks.map(\.id)).isSuperset(of: reasons.keys) }, "the asks arrived")
        for (id, name) in [(Int64(414), "unread"), (415, "gone")] {
            try await host.captureThree("watchman-ask-\(name)", NavigationStack {
                AskView(replica: env.workbenchReplica, drafts: env.askDrafts, answerer: env.askAnswerer, askID: id)
            })
        }
    }
}
