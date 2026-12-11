import SwiftUI
import WatchtowerDesign
import WatchtowerKit
import XCTest
@testable import WatchtowerMobile

/// The Watchman setup card and section for the by-eye comparison with `docs/design/mockups/watchman-settings/` screen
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
