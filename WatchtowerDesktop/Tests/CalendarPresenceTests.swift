import XCTest
@testable import WatchtowerDesktop

/// The rules of what the Meetings tab shows, and of a link to an event.
final class CalendarPresenceTests: XCTestCase {
    private struct Case {
        let previous: CalendarPresence
        let google: Bool? // swiftlint:disable:this discouraged_optional_boolean
        let other: Bool? // swiftlint:disable:this discouraged_optional_boolean
        var readFailed = false
        var signInRunning = false
        let next: CalendarPresence
    }

    private let cases = [
        // A source was never read.
        Case(previous: .checking, google: nil, other: nil, next: .checking),
        Case(previous: .checking, google: false, other: nil, next: .checking),
        Case(previous: .checking, google: nil, other: false, next: .checking),
        Case(previous: .checking, google: nil, other: nil, readFailed: true, next: .checkFailed),
        Case(previous: .checking, google: false, other: nil, readFailed: true, next: .checkFailed),
        Case(previous: .checkFailed, google: nil, other: false, readFailed: true, next: .checkFailed),
        Case(previous: .checkFailed, google: nil, other: nil, next: .checking),
        // A connected source needs no word of the other.
        Case(previous: .checking, google: true, other: nil, next: .connected),
        Case(previous: .checking, google: nil, other: true, next: .connected),
        Case(previous: .checkFailed, google: nil, other: true, readFailed: true, next: .connected),
        // Both were read.
        Case(previous: .checking, google: false, other: false, next: .none),
        Case(previous: .checkFailed, google: false, other: false, next: .none),
        Case(previous: .connected, google: false, other: false, next: .none),
        Case(previous: .checking, google: true, other: false, next: .connected),
        Case(previous: .none, google: false, other: true, next: .connected),
        // A failed read changes nothing that is known.
        Case(previous: .connected, google: true, other: false, readFailed: true, next: .connected),
        Case(previous: .none, google: false, other: false, readFailed: true, next: .none),
        // A sign-in: only the first calendar waits for its end.
        Case(previous: .connected, google: true, other: false, signInRunning: true, next: .connected),
        Case(previous: .connected, google: false, other: true, signInRunning: true, next: .connected),
        Case(previous: .checking, google: true, other: false, signInRunning: true, next: .connected),
        Case(previous: .checkFailed, google: true, other: false, signInRunning: true, next: .connected),
        Case(previous: .none, google: false, other: false, signInRunning: true, next: .none),
        Case(previous: .none, google: true, other: false, signInRunning: true, next: .none),
        Case(previous: .none, google: true, other: false, next: .connected)
    ]

    func testNextTable() {
        for item in cases {
            let next = CalendarPresence.next(
                after: item.previous, google: item.google, other: item.other,
                readFailed: item.readFailed, signInRunning: item.signInRunning)
            XCTAssertEqual(next, item.next, "\(item)")
        }
    }

    func testLinkActionTable() {
        let table: [(CalendarPresence, signInRunning: Bool, CalendarPresence.LinkAction)] = [
            (.checking, false, .wait), (.checking, true, .wait),
            (.checkFailed, false, .wait), (.checkFailed, true, .wait),
            (.none, false, .drop), (.none, true, .wait),
            (.connected, false, .open), (.connected, true, .open)
        ]
        for (presence, signInRunning, action) in table {
            XCTAssertEqual(
                presence.linkAction(signInRunning: signInRunning), action, "\(presence), sign-in: \(signInRunning)")
        }
    }

    func testAnOlderReadThatEndsLaterIsDropped() {
        var order = ReadOrder()
        let old = order.begin()
        let new = order.begin()
        XCTAssertTrue(order.end(new))
        XCTAssertFalse(order.end(old))
        let next = order.begin()
        XCTAssertTrue(order.end(next))
    }
}
