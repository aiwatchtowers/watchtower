import AppKit
import XCTest
@testable import WatchtowerDesktop

/// What a panel that closes on losing the keyboard does when the mic's popover takes it.
@MainActor
final class KeyLossRuleTests: XCTestCase {
    private var key: NSWindow?
    private var turns: [@MainActor () -> Void] = []
    private var closedFor: [NSWindow?] = []
    private let panel = NSPanel()
    private let other = NSWindow()
    private let popover = NSWindow()
    private lazy var rule = KeyLossRule(keyWindow: { [weak self] in self?.key }, schedule: { [weak self] in self?.turns.append($0) })

    override func setUp() async throws {
        try await super.setUp()
        [panel, other, popover].forEach { $0.isReleasedWhenClosed = false }
        popover.markAsDictationPopover()
        _ = rule
    }

    func testAnotherWindowOrAppCloses() {
        lose(to: other)
        XCTAssertEqual(closedFor, [other])
        lose(to: nil)
        XCTAssertEqual(closedFor, [other, nil])
    }

    /// AppKit names the new key window only after the old one resigned.
    func testTheNextTurnDecides() {
        rule.panelLostKey(panel) { [weak self] in self?.closedFor.append($0) }
        XCTAssertEqual(closedFor, [])
        key = popover
        runTurns()
        XCTAssertEqual(closedFor, [])
    }

    func testAPanelThatIsKeyAgainStays() {
        lose(to: panel)
        XCTAssertEqual(closedFor, [])
    }

    func testTheKeyboardComesBackFromThePopoverAndTheNextLossCloses() {
        lose(to: popover)
        XCTAssertEqual(closedFor, [])
        popoverLoses(to: panel)
        XCTAssertEqual(closedFor, [])
        lose(to: other)
        XCTAssertEqual(closedFor, [other])
    }

    /// The panel itself is not key then, so it hears nothing of that click.
    func testAClickOutsideWhileThePopoverIsKeyCloses() {
        lose(to: popover)
        popoverLoses(to: other)
        XCTAssertEqual(closedFor, [other])
        popoverLoses(to: nil)
        XCTAssertEqual(closedFor, [other], "once")
    }

    /// The person goes to System Settings and comes back to the panel.
    func testThePanelStaysWhileSettingsAreOpenAndThenFollowsTheRuleAgain() {
        post(.dictationSettingsOpened)
        lose(to: nil)
        XCTAssertEqual(closedFor, [])
        post(NSApplication.didBecomeActiveNotification)
        becomesKey(panel)
        XCTAssertEqual(closedFor, [])
        lose(to: nil)
        XCTAssertEqual(closedFor, [nil], "another app, this time not through the mic")
    }

    /// The panel is not key then, so it hears nothing of the window that is.
    func testComingBackToAnotherWindowCloses() {
        post(.dictationSettingsOpened)
        lose(to: nil)
        XCTAssertEqual(closedFor, [])
        post(NSApplication.didBecomeActiveNotification)
        becomesKey(other)
        XCTAssertEqual(closedFor, [other])
        becomesKey(panel)
        XCTAssertEqual(closedFor, [other], "once")
    }

    /// A form a hotkey opened over another app: Watchtower never gets active.
    func testTheExceptionIsUsedOnceInAnAppThatIsNeverActive() {
        post(.dictationSettingsOpened)
        lose(to: nil)
        becomesKey(panel)
        XCTAssertEqual(closedFor, [])
        lose(to: nil)
        XCTAssertEqual(closedFor, [nil])
    }

    /// Settings opened from a field of an ordinary window.
    func testAnExceptionNoPanelUsedEndsWhenTheAppIsActiveAgain() {
        post(.dictationSettingsOpened)
        post(NSApplication.didBecomeActiveNotification)
        lose(to: nil)
        XCTAssertEqual(closedFor, [nil])
    }

    func testAnotherWindowClosesEvenAsSettingsOpen() {
        post(.dictationSettingsOpened)
        lose(to: other)
        XCTAssertEqual(closedFor, [other])
    }

    private func post(_ name: Notification.Name) {
        NotificationCenter.default.post(name: name, object: nil)
    }

    private func becomesKey(_ window: NSWindow) {
        key = window
        NotificationCenter.default.post(name: NSWindow.didBecomeKeyNotification, object: window)
        runTurns()
    }

    private func lose(to window: NSWindow?) {
        rule.panelLostKey(panel) { [weak self] in self?.closedFor.append($0) }
        key = window
        runTurns()
    }

    private func popoverLoses(to window: NSWindow?) {
        NotificationCenter.default.post(name: NSWindow.didResignKeyNotification, object: popover)
        key = window
        runTurns()
    }

    private func runTurns() {
        while !turns.isEmpty { turns.removeFirst()() }
    }
}
