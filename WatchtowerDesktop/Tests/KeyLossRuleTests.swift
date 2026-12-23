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
