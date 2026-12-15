import SwiftUI
import WatchtowerDesign
import WatchtowerKit
import XCTest
@testable import WatchtowerMobile

/// The Watchman setup card, section, merge cards on Sessions and Project setup for the by-eye comparison with `docs/design/mockups/watchman-settings/` screen
/// 4 and `docs/design/mockups/watchman-checkpoints/` section 5. Synthetic data only.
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
        try await host.captureThree("watchman-card", Self.card(WatchmanSetupFixture().model()))
        try await host.captureThree("watchman-card-reviews", Self.card(WatchmanSetupFixture(reviews: [nil, nil, nil]).model()))
        try await host.captureThree("watchman-card-armed", Self.card(WatchmanSetupFixture(armed: true).model()))
        try await host.captureThree("watchman-card-refused", Self.card(refused))
        try await host.captureThree("watchman-section", NavigationStack { WatchmanSettingsView(model: section) })

        // The merge cards on top of Sessions (#3058), over the hydrated demo's acme workbench.
        let (sessionsRoot, _) = try makeDemoRoot()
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
        let setup = OrchestratorSetup(
            workbenchID: 7, instructions: "Run the tests before you hand back. Keep PRs small.",
            procedure: "Plan, build, review, merge into the umbrella.",
            columns: [.init(id: 1, title: "To Do", status: "todo"), .init(id: 2, title: "In review", status: "in_review")])
        try await host.captureThree(
            "watchman-project-setup", NavigationStack { ProjectSetupPage(setup: setup, settings: section, policyOff: false) })
    }

    private static func card(_ model: WatchmanSettingsModel) -> some View {
        NavigationStack {
            ScrollView {
                WatchmanSetupCardView(model: model, workbenchName: "acme-web").padding(Spacing.large)
            }
            .navigationTitle("acme-web")
            .navigationBarTitleDisplayMode(.inline)
        }
    }
}
