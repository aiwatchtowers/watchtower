#if os(macOS)
import CoreGraphics
import Foundation
import XCTest

/// Skips a test whose scrolling is driven by the screen's refresh while the display sleeps: AppKit then never moves
/// the feed. The answer comes from the system before the test starts, never from the test's own failure. CI always
/// runs the test, whatever its display says, so it cannot start to skip there unnoticed.
enum DisplaySleepTestGate {
    /// The skip message, or nil when the test runs. No display at all is no sleeping display: the test runs.
    static func skipReason(environment: [String: String], displaysAsleep: [Bool]) -> String? {
        guard environment["CI"] == nil, !displaysAsleep.isEmpty, displaysAsleep.allSatisfy({ $0 }) else { return nil }
        return "the Mac's display is asleep: AppKit moves a scroll view only while the screen refreshes"
    }

    /// One entry per online display; empty when the system lists none.
    static var displaysAsleep: [Bool] {
        var ids = [CGDirectDisplayID](repeating: 0, count: 32)
        var count: UInt32 = 0
        guard CGGetOnlineDisplayList(UInt32(ids.count), &ids, &count) == .success else { return [] }
        return ids.prefix(Int(count)).map { CGDisplayIsAsleep($0) == 1 }
    }

    static func skipIfAsleep() throws {
        if let reason = skipReason(environment: ProcessInfo.processInfo.environment, displaysAsleep: displaysAsleep) {
            throw XCTSkip(reason)
        }
    }
}

final class DisplaySleepTestGateTests: XCTestCase {
    func testSkipsOnlyWhileEveryDisplaySleeps() {
        XCTAssertNotNil(DisplaySleepTestGate.skipReason(environment: [:], displaysAsleep: [true]))
        XCTAssertNotNil(DisplaySleepTestGate.skipReason(environment: [:], displaysAsleep: [true, true]))
        XCTAssertNil(DisplaySleepTestGate.skipReason(environment: [:], displaysAsleep: [false]))
        XCTAssertNil(DisplaySleepTestGate.skipReason(environment: [:], displaysAsleep: [true, false]))
        XCTAssertNil(DisplaySleepTestGate.skipReason(environment: [:], displaysAsleep: []),
                     "no display listed is not a sleeping one: the test runs and fails loudly")
    }

    func testCINeverSkips() {
        XCTAssertNil(DisplaySleepTestGate.skipReason(environment: ["CI": "true"], displaysAsleep: [true]))
    }
}
#endif
