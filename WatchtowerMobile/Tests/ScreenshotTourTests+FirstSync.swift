import SwiftUI
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The first sync's frames (#3549, phone-first-sync mockup): the link screen in every state and the Inbox strip, then the
/// states the mockup has no frame for.
extension ScreenshotTourTests {
    /// `SHOTS_ONLY=first-sync` runs `testTheFirstSyncShots` alone.
    static let onlyFirstSync = ProcessInfo.processInfo.environment["WATCHTOWER_SHOTS_ONLY"] == "first-sync"

    /// The screen's states by slug; `narrow` also draws the largest accessibility text size.
    private static let firstSyncStates: [(slug: String, progress: FirstLoadProgress, narrow: Bool)] = [
        ("loading", .sample(.loading), true),
        ("no-count", .sample(.loading, received: 240, total: nil, percent: nil, rows: [.done, .loading, .loading]), false),
        ("slow", .sample(.slow), false),
        ("stopped", .sample(.stopped(offline: true)), true),
        ("gap", .sample(.gap, rows: [.done, .done, .missing]), true),
        // No mockup frame.
        ("stopped-other", .sample(.stopped(offline: false)), false),
        ("stopped-no-count", .sample(
            .stopped(offline: true), received: 0, total: nil, percent: nil, rows: [.loading, .loading, .loading]
        ), false),
        ("row-empty", .sample(.gap, rows: [.done, .missing, .empty]), false),
        ("gap-other", .sample(.gap, rows: [.done, .done, .done]), false)
    ]

    /// The first sync's frames alone (`make mobile-shots SHOTS_ONLY=first-sync`).
    func testTheFirstSyncShots() async throws {
        guard let path = ProcessInfo.processInfo.environment["WATCHTOWER_SHOTS_DIR"], Self.onlyFirstSync else {
            throw XCTSkip("Only with make mobile-shots SHOTS_ONLY=first-sync")
        }
        let dir = URL(fileURLWithPath: path, isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let (root, _) = try makeDemoRoot()
        try await pollBounded({ Self.isHydrated(root.env) }, "the demo seed hydrated")
        let host = ScreenshotHost(directory: dir, env: root.env, linking: root.linking)
        for state in Self.firstSyncStates {
            let name = "first-sync-\(state.slug)"
            let screen = FirstLoadContent.sample("Acme Mac", state.progress)
            if state.narrow {
                try await host.captureThree(name, screen)
            } else {
                try await host.capture(name, screen)
            }
        }
        // The demo session holds no mark, so its own look at the store keeps what is set here.
        let session = root.env.activeSession
        defer { session.firstLoad = nil }
        session.firstLoad = .sample(.loading, received: 1_480, percent: 74)
        try await host.captureThree("first-sync-strip", Self.app(.inbox)(root.env))
        session.firstLoad = .sample(.gap, rows: [.done, .done, .missing])
        try await host.capture("first-sync-strip-gap", Self.app(.inbox)(root.env))

        let written = try FileManager.default.contentsOfDirectory(atPath: path)
            .filter { $0.hasPrefix("first-sync-") && $0.hasSuffix(".png") }
        let states = Self.firstSyncStates.map { ($0.slug, $0.narrow) } + [("strip", true), ("strip-gap", false)]
        let expected = states.flatMap { slug, narrow in
            (["light", "dark"] + (narrow ? ["narrow"] : [])).map { "first-sync-\(slug)-\($0).png" }
        }
        XCTAssertEqual(written.sorted(), expected.sorted())
    }
}
