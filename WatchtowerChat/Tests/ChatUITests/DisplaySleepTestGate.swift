#if os(macOS)
import CoreGraphics
import Foundation
import XCTest

/// Skips a test whose scrolling is driven by the screen's refresh while the display sleeps: AppKit then never moves
/// the feed. The answer comes from the system before the test starts, never from the test's own failure. This gate
/// never skips in CI, whatever the display says there.
enum DisplaySleepTestGate {
    /// The skip message, or nil when the test runs.
    static func skipReason(environment: [String: String], displayAsleep: Bool) -> String? {
        guard environment["CI"] == nil, displayAsleep else { return nil }
        return "the Mac's display is asleep: AppKit moves a scroll view only while the screen refreshes"
    }

    static func skipIfAsleep() throws {
        if let reason = skipReason(environment: ProcessInfo.processInfo.environment,
                                   displayAsleep: CGDisplayIsAsleep(CGMainDisplayID()) == 1) {
            throw XCTSkip(reason)
        }
    }
}

final class DisplaySleepTestGateTests: XCTestCase {
    func testSkipsOnlyWhileTheDisplaySleeps() {
        XCTAssertNotNil(DisplaySleepTestGate.skipReason(environment: [:], displayAsleep: true))
        XCTAssertNil(DisplaySleepTestGate.skipReason(environment: [:], displayAsleep: false))
    }

    func testCINeverSkips() {
        XCTAssertNil(DisplaySleepTestGate.skipReason(environment: ["CI": "true"], displayAsleep: true))
    }
}
#endif
