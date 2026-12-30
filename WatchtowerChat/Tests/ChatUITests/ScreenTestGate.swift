#if os(macOS)
import CoreGraphics
import Foundation
import XCTest

/// Skips a test that scrolls the feed with trackpad gestures while the Mac's display sleeps or its screen is locked:
/// AppKit then never moves the feed. The answer comes from the system before the test starts, never from the test's
/// own failure. This gate never skips in CI, whatever the screen says there.
enum ScreenTestGate {
    /// The skip message, or nil when the test runs.
    static func skipReason(environment: [String: String], displayAsleep: Bool, screenLocked: Bool) -> String? {
        guard environment["CI"] == nil else { return nil }
        if displayAsleep { return "the Mac's display is asleep: a scroll gesture moves nothing then" }
        if screenLocked { return "the Mac's screen is locked: a scroll gesture moves nothing then" }
        return nil
    }

    /// The key is there only while the screen is locked.
    static var screenLocked: Bool {
        let session = CGSessionCopyCurrentDictionary() as? [String: Any]
        return session?["CGSSessionScreenIsLocked"] as? Bool == true
    }

    static func skipIfAsleepOrLocked() throws {
        if let reason = skipReason(environment: ProcessInfo.processInfo.environment,
                                   displayAsleep: CGDisplayIsAsleep(CGMainDisplayID()) == 1,
                                   screenLocked: screenLocked) {
            throw XCTSkip(reason)
        }
    }
}

final class ScreenTestGateTests: XCTestCase {
    func testSkipsOnlyWhileTheDisplaySleepsOrTheScreenIsLocked() {
        XCTAssertNotNil(ScreenTestGate.skipReason(environment: [:], displayAsleep: true, screenLocked: false))
        XCTAssertNotNil(ScreenTestGate.skipReason(environment: [:], displayAsleep: false, screenLocked: true))
        XCTAssertNil(ScreenTestGate.skipReason(environment: [:], displayAsleep: false, screenLocked: false))
    }

    func testCINeverSkips() {
        XCTAssertNil(ScreenTestGate.skipReason(environment: ["CI": "true"], displayAsleep: true, screenLocked: true))
    }
}
#endif
