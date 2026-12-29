import Foundation
import IOKit
import XCTest

/// Skips a test that needs the system to start audio while the Mac sleeps or is in a dark wake: powerd then keeps
/// the audio capability off and an audio queue cannot start. The answer comes from the system before the test
/// starts, never from the test's own failure. CI always runs the test, whatever its Mac says, so it cannot start to
/// skip there unnoticed.
enum SystemSleepTestGate {
    /// `kIOPMSystemCapabilityAudio` (xnu's IOPM.h): set in a full wake, clear in sleep and in a dark wake. A
    /// sleeping display alone leaves it set.
    static let audioCapability = 0x04

    /// The skip message, or nil when the test runs. An unknown state (nil) runs the test.
    static func skipReason(environment: [String: String], capabilities: Int?) -> String? {
        guard environment["CI"] == nil, let capabilities, capabilities & audioCapability == 0 else { return nil }
        return "the Mac is asleep or in a dark wake (system capabilities \(capabilities)): it does not start audio"
    }

    /// The bits `pmset -g systemstate` names (CPU, Graphics, Audio, Network); nil when the system does not tell.
    static var capabilities: Int? {
        let root = IOServiceGetMatchingService(kIOMainPortDefault, IOServiceMatching("IOPMrootDomain"))
        guard root != IO_OBJECT_NULL else { return nil }
        defer { IOObjectRelease(root) }
        let value = IORegistryEntryCreateCFProperty(root, "System Capabilities" as CFString, kCFAllocatorDefault, 0)
        return value?.takeRetainedValue() as? Int
    }

    static func skipIfAsleep() throws {
        if let reason = skipReason(environment: ProcessInfo.processInfo.environment, capabilities: capabilities) {
            throw XCTSkip(reason)
        }
    }
}

final class SystemSleepTestGateTests: XCTestCase {
    func testSkipsOnlyWithoutTheAudioCapability() {
        let fullWake = 0b1111, darkWake = 0b1001
        XCTAssertNil(SystemSleepTestGate.skipReason(environment: [:], capabilities: fullWake))
        XCTAssertNotNil(SystemSleepTestGate.skipReason(environment: [:], capabilities: darkWake))
        XCTAssertNotNil(SystemSleepTestGate.skipReason(environment: [:], capabilities: 0))
        XCTAssertNil(SystemSleepTestGate.skipReason(environment: [:], capabilities: nil),
                     "an unknown state runs the test")
    }

    func testCINeverSkips() {
        XCTAssertNil(SystemSleepTestGate.skipReason(environment: ["CI": "true"], capabilities: 0))
    }

    /// A renamed registry key would turn the gate off for good; this notices.
    func testTheSystemTellsItsCapabilities() throws {
        XCTAssertNotNil(SystemSleepTestGate.capabilities)
    }
}
