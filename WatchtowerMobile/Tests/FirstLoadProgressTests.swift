import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The first load's pure rules (#3549): the numbers, the percent, the rows and the end.
final class FirstLoadProgressTests: XCTestCase {
    private func hint(ready: Bool = false, kinds: [String: Int]? = nil, missing: [String]? = nil) -> FirstLoadHint {
        FirstLoadHint(link: "nonce", epoch: 3, ready: ready, kinds: kinds, missing: missing)
    }

    private func states(
        _ counts: [String: Int], _ hint: FirstLoadHint?, settled: Set<FirstLoadSection> = [], ended: Bool = false
    ) -> [FirstLoadRowState] {
        FirstLoadRules.rows(counts: counts, hint: hint, settled: settled, ended: ended, inboxOff: false).map(\.state)
    }

    // MARK: - The end

    func testEndRules() {
        // The load of a relay hub with the capability, all of it here.
        let relay = FirstLoadEndInput(
            onRelay: true, fetchedSinceMark: true, loadComplete: true, heartbeatHere: true, capabilityOn: true,
            fetchedSinceReady: true, hint: hint(ready: true, kinds: ["workbench": 3]))
        func check(
            _ name: String, _ expected: Bool, line: UInt = #line, _ change: (inout FirstLoadEndInput) -> Void
        ) {
            var input = relay
            change(&input)
            XCTAssertEqual(FirstLoadRules.hasEnded(input), expected, name, line: line)
        }

        check("relay: ready and a fetch after it", true) { _ in }
        check("relay, an older hub: nothing more", true) { ($0.capabilityOn, $0.hint, $0.fetchedSinceReady) = (false, nil, false) }
        check("iCloud: the heartbeat only", true) { ($0.onRelay, $0.capabilityOn, $0.hint, $0.fetchedSinceReady) = (false, false, nil, false) }
        check("iCloud: the capability is not looked at", true) { ($0.onRelay, $0.hint, $0.fetchedSinceReady) = (false, nil, false) }
        check("ready with missing kinds ends too", true) { $0.hint = self.hint(ready: true, missing: ["inbox_card"]) }

        check("no heartbeat", false) { $0.heartbeatHere = false }
        check("no fetch since the mark, or the last one failed", false) { $0.fetchedSinceMark = false }
        check("pages left", false) { $0.loadComplete = false }
        check("the hint is not ready", false) { $0.hint = self.hint(ready: false, kinds: ["workbench": 3]) }
        check("no hint yet", false) { $0.hint = nil }
        check("ready with no fetch since it", false) { $0.fetchedSinceReady = false }
        check("iCloud, no heartbeat", false) { ($0.onRelay, $0.heartbeatHere) = (false, false) }
        check("iCloud, no fetch since the mark", false) { ($0.onRelay, $0.fetchedSinceMark) = (false, false) }
        check("an older hub, pages left", false) { ($0.capabilityOn, $0.loadComplete) = (false, false) }
    }

    // MARK: - The numbers

    func testPercent() {
        XCTAssertEqual(FirstLoadRules.percent(received: 1_240, total: 2_000, highest: 0), 62)
        XCTAssertEqual(FirstLoadRules.percent(received: 2_000, total: 2_000, highest: 0), 99, "100 is the end only")
        XCTAssertEqual(FirstLoadRules.percent(received: 1_240, total: 4_000, highest: 62), 62, "never back")
        XCTAssertNil(FirstLoadRules.percent(received: 5, total: nil, highest: 40))
        XCTAssertNil(FirstLoadRules.percent(received: 0, total: 0, highest: 40))
    }

    func testOldRowsNeverExceedTheTotal() {
        let numbers = FirstLoadRules.received(
            counts: ["workbench": 10, "usage": 1], hint: hint(kinds: ["workbench": 3, "inbox_card": 7]))
        XCTAssertEqual(numbers.received, 3)
        XCTAssertEqual(numbers.total, 10)
    }

    func testNoCountGivesTheRowsHereAndNoTotal() {
        for hint in [nil, hint(), hint(kinds: [:]), hint(kinds: ["workbench": 0])] {
            let numbers = FirstLoadRules.received(counts: ["workbench": 4, "usage": 1], hint: hint)
            XCTAssertEqual(numbers.received, 5)
            XCTAssertNil(numbers.total)
        }
    }

    // MARK: - The rows

    func testSections() {
        XCTAssertEqual(
            FirstLoadSection.allCases.map(\.title), ["Workbenches and sessions", "Inbox", "Calendar and recordings"])
        XCTAssertEqual(FirstLoadSection.workbenches.kinds.count, 13)
        XCTAssertEqual(FirstLoadSection.inbox.kinds, [.inboxFolder, .inboxCard, .inboxBriefDay])
        XCTAssertEqual(FirstLoadSection.calendar.kinds, [.calendarEvent, .meetingTranscript, .recordingJob])
    }

    func testRowsWithACount() {
        let hint = hint(kinds: ["workbench": 2, "terminal_session": 3, "inbox_card": 4, "calendar_event": 0])
        XCTAssertEqual(states(["workbench": 2, "terminal_session": 2, "inbox_card": 4], hint), [.loading, .done, .loading])
        XCTAssertEqual(
            states(["workbench": 9, "terminal_session": 2, "inbox_card": 4], hint), [.loading, .done, .loading],
            "a kind with more rows than expected does not cover another one")
        XCTAssertEqual(
            states(["workbench": 2, "terminal_session": 3, "inbox_card": 5], hint), [.done, .done, .loading],
            "nothing expected in the calendar: it may still come")
    }

    func testRowsWithoutACount() {
        let counts = ["workbench": 2, "inbox_card": 1]
        XCTAssertEqual(states(counts, nil), [.loading, .loading, .loading])
        XCTAssertEqual(states(counts, nil, settled: [.workbenches]), [.done, .loading, .loading])
        XCTAssertEqual(states(counts, hint(), settled: []), [.loading, .loading, .loading], "it got more rows")
    }

    func testRowsAtTheEnd() {
        let counts = ["workbench": 1, "calendar_event": 2]
        XCTAssertEqual(states(counts, hint(ready: true), ended: true), [.done, .empty, .done])
        XCTAssertEqual(
            states(counts, hint(ready: true, missing: ["terminal_session", "inbox_card"]), ended: true),
            [.missing, .missing, .done], "with or without data")
        XCTAssertEqual(
            states(counts, hint(ready: true, missing: ["briefing"]), ended: true), [.done, .empty, .done],
            "a kind outside the three rows marks none")
    }

    func testNoInboxRowUnderThePolicy() {
        let rows = FirstLoadRules.rows(counts: [:], hint: nil, settled: [], ended: false, inboxOff: true)
        XCTAssertEqual(rows.map(\.section), [.workbenches, .calendar])
    }
}
