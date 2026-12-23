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
    private var taken = 0
    private lazy var rule = KeyLossRule(
        keyWindow: { [weak self] in self?.key },
        takeKey: { [weak self] in
            self?.taken += 1
            self?.key = $0
        },
        schedule: { [weak self] in self?.turns.append($0) }
    )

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

    /// macOS, not the person, picked the main window as they came back.
    func testComingBackFromSettingsGivesThePanelTheKeyboard() {
        openSettings()
        XCTAssertEqual(closedFor, [])
        key = other
        post(NSApplication.didBecomeActiveNotification)
        XCTAssertEqual(taken, 0, "AppKit may still be naming its key window")
        runTurns()
        XCTAssertEqual(taken, 1)
        XCTAssertTrue(key === panel)
        XCTAssertEqual(closedFor, [])

        lose(to: other)
        XCTAssertEqual(closedFor, [other], "now the person chose it")
        post(NSApplication.didBecomeActiveNotification)
        runTurns()
        XCTAssertEqual(taken, 1, "once")
    }

    /// A form a hotkey opened over another app: Watchtower never gets active.
    func testTheExceptionIsUsedOnceInAnAppThatIsNeverActive() {
        openSettings()
        XCTAssertEqual(closedFor, [])
        lose(to: nil)
        XCTAssertEqual(closedFor, [nil])
    }

    func testAPanelThatClosedMeanwhileDoesNotComeBack() {
        openSettings()
        rule.reset()
        post(NSApplication.didBecomeActiveNotification)
        runTurns()
        XCTAssertEqual(taken, 0)

        openSettings()
        post(NSApplication.didBecomeActiveNotification)
        rule.reset()
        runTurns()
        XCTAssertEqual(taken, 0, "closed between the return and its turn")
    }

    func testSettingsOpenedBeforeThePanelDoNotCount() {
        post(.dictationSettingsOpened)
        rule.reset()
        lose(to: nil)
        XCTAssertEqual(closedFor, [nil])
    }

    func testTwoLossesInOneTurnCountOnce() {
        post(.dictationSettingsOpened)
        rule.panelLostKey(panel) { [weak self] in self?.closedFor.append($0) }
        lose(to: nil)
        XCTAssertEqual(closedFor, [])

        rule.reset()
        rule.panelLostKey(panel) { [weak self] in self?.closedFor.append($0) }
        lose(to: popover)
        popoverLoses(to: other)
        XCTAssertEqual(closedFor, [other])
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

    /// "Open Settings" in the panel, and System Settings has come forward.
    private func openSettings() {
        post(.dictationSettingsOpened)
        lose(to: nil)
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
