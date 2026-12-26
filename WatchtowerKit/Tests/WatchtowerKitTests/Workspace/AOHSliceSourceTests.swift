import Foundation
import WatchtowerKit
import WatchtowerSync
import XCTest

/// The briefing, Inbox and day plan come from the hub writing them now; everything workbench-related from the
/// primary (spec §6.4).
final class AOHSliceSourceTests: XCTestCase {
    private let holderKinds: [SliceKind] = [.briefing, .inboxItem, .inboxFolder, .inboxCard, .dayPlan, .dayPlanItem]
    private let primaryKinds: [SliceKind] = [
        .workbench, .workbenchTarget, .workbenchComment, .terminalSession, .ownerAsk, .askAlert, .sessionReport,
        .sessionTimeline, .sessionChat, .permissionRequest, .target, .track, .chatList, .chatFeed, .calendarEvent,
        .digest, .featureState
    ]

    func testAOHHoldsTheLease() {
        let workspace = AOHTest.held(by: AOHTest.aoh)
        for kind in holderKinds {
            XCTAssertEqual(AOHSliceSource.hubID(for: kind, in: workspace), AOHTest.aoh, kind.rawValue)
        }
        for kind in primaryKinds {
            XCTAssertEqual(AOHSliceSource.hubID(for: kind, in: workspace), AOHTest.primary, kind.rawValue)
        }
    }

    func testFreeLeaseTakesTheLastWriter() {
        for kind in holderKinds {
            XCTAssertEqual(AOHSliceSource.hubID(for: kind, in: AOHTest.free(lastWriter: AOHTest.aoh)), AOHTest.aoh)
            XCTAssertEqual(AOHSliceSource.hubID(for: kind, in: AOHTest.free(lastWriter: AOHTest.primary)), AOHTest.primary)
            XCTAssertEqual(AOHSliceSource.hubID(for: kind, in: AOHTest.free(lastWriter: nil)), AOHTest.primary)
        }
        XCTAssertEqual(AOHSliceSource.hubID(for: .workbenchTarget, in: AOHTest.free(lastWriter: AOHTest.aoh)), AOHTest.primary)
    }

    func testPrimaryHoldingServesEverything() {
        for kind in SliceKind.allCases where !AOHSliceSource.perHubKinds.contains(kind) {
            XCTAssertEqual(AOHSliceSource.hubID(for: kind, in: AOHTest.held(by: AOHTest.primary)), AOHTest.primary)
            XCTAssertEqual(AOHSliceSource.hubID(for: kind, in: AOHTest.held(by: "other-hub")), AOHTest.primary)
            let bad = AOHTest.unreadable(.tampered)
            XCTAssertEqual(AOHSliceSource.hubID(for: kind, in: bad), AOHTest.primary)
        }
    }

    /// A hub's own records are not workspace slices: the switcher reads the AOH's heartbeat and accounts from the
    /// AOH, the primary's from the primary, whoever holds the lease.
    func testPerHubKindsAreNotRouted() {
        for kind in [SliceKind.heartbeat, .deviceGrant, .recordingJob, .slackAccount, .googleAccount, .jiraAccount] {
            for workspace in [AOHTest.held(by: AOHTest.aoh), AOHTest.held(by: AOHTest.primary), AOHTest.workspace(.gone)] {
                XCTAssertNil(AOHSliceSource.hubID(for: kind, in: workspace), kind.rawValue)
            }
        }
    }
}
