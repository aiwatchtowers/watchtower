import SwiftUI
import XCTest
@testable import WatchtowerMobile

/// Settings → Diagnostics' frames of the screenshot tour.
extension ScreenshotTourTests {
    /// S37–S40, S37b, S37c, S48: Settings → Diagnostics, each state through a fixed reader, light, dark and narrow.
    func captureDiagnostics(host: ScreenshotHost) async throws -> [ScreenshotHost.IndexRow] {
        var rows: [ScreenshotHost.IndexRow] = []
        let settings = SettingsViewModel()
        settings.refreshBattery()
        let diagnostics: [(String, String, LatencyDiagnosticsModel.State)] = [
            ("S37", "diagnostics-rows", .rows([
                .init(title: "Relay", count: "214 actions", result: "p50 0.31 s · p90 0.7 s", answer: "Tower's answer: p50 0.12 s · p90 0.3 s")
            ], confirm: [], wake: [])),
            ("S37b", "diagnostics-rows-icloud", .rows([
                .init(title: "iCloud", count: "214 actions", result: "p50 0.31 s · p90 0.7 s", answer: "Tower's answer: p50 0.12 s · p90 0.3 s")
            ], confirm: [], wake: [])),
            // Every number is invented (docs/design/mockups/session-speed-metrics).
            ("S37c", "diagnostics-rows-confirm-wake", .rows([
                .init(title: "Relay", count: "214 actions", result: "p50 0.31 s · p90 0.7 s", answer: "Tower's answer: p50 0.12 s · p90 0.3 s"),
                .init(title: "iCloud", count: "40 actions", result: "p50 2.4 s · p90 6.8 s", answer: "Tower's answer: p50 1.9 s · p90 5.2 s")
            ], confirm: [
                .init(title: "Start a session", count: "12 actions", lines: ["Relay: p50 1.4 s · p90 3.2 s", "iCloud: p50 9.5 s · p90 22 s"]),
                .init(title: "Send to a session", count: "87 actions", lines: ["Relay: p50 0.9 s · p90 2.1 s"]),
                .init(
                    title: "Open a session chat", count: "140 actions",
                    lines: ["Relay: p50 0.45 s · p90 1.3 s", "iCloud: p50 3.1 s · p90 8.4 s"]),
                .init(title: "Board change", count: "31 actions", lines: ["Relay: p50 0.28 s · p90 0.6 s"]),
                .init(title: "Answer an ask", count: "18 actions", lines: ["Relay: p50 0.33 s · p90 0.8 s"]),
                .init(title: "Run an automation", count: "1 action", lines: ["iCloud: p50 2.7 s · p90 2.7 s"])
            ], wake: [
                .init(title: "Relay", count: "96 returns", line: "p50 0.6 s · p90 1.8 s"),
                .init(title: "iCloud", count: "11 returns", line: "p50 2.2 s · p90 5.9 s")
            ])),
            ("S38", "diagnostics-empty", .empty),
            ("S48", "diagnostics-needs-mac-update", .needsMacUpdate),
            ("S39", "diagnostics-loading", .loading),
            ("S40", "diagnostics-error", .failed)
        ]
        for (number, slug, state) in diagnostics {
            // S37c has no battery report: the page ends at the timing footer, under the wake card. It is taller than
            // the screen, so only the narrow frame, scrolled to the end, shows the footer.
            let isS37c = number == "S37c"
            let view = NavigationStack {
                DiagnosticsView(settings: isS37c ? SettingsViewModel() : settings, reader: LatencyDiagnosticsReader(fixed: state))
            }
            try await host.captureThree("\(number)-\(slug)", view, narrowScroll: isS37c ? Self.toTheEnd : nil)
            rows.append(ScreenshotHost.IndexRow(
                number: number, view: "DiagnosticsView", source: "Features/Settings/DiagnosticsView.swift",
                reached: "bare stack, a fixed reader, light/dark/narrow"))
        }
        return rows
    }
}
