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
    private var modal: NSWindow?
    private var active = true
    private var modalEndings: [@MainActor () -> Void] = []
    private var taken = 0
    private lazy var rule = KeyLossRule(
        keyWindow: { [weak self] in self?.key },
        modalWindow: { [weak self] in self?.modal },
        isAppActive: { [weak self] in self?.active ?? false },
        takeKey: { [weak self] in
            self?.taken += 1
            self?.key = $0
        },
        schedule: { [weak self] in self?.turns.append($0) },
        afterModal: { [weak self] in self?.modalEndings.append($0) }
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
        post(.dictationMayTakeFocus)
        rule.reset()
        lose(to: nil)
        XCTAssertEqual(closedFor, [nil])
    }

    func testTwoLossesInOneTurnCountOnce() {
        post(.dictationMayTakeFocus)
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
        post(.dictationMayTakeFocus)
        post(NSApplication.didBecomeActiveNotification)
        lose(to: nil)
        XCTAssertEqual(closedFor, [nil])
    }

    func testAnotherWindowClosesEvenAsSettingsOpen() {
        post(.dictationMayTakeFocus)
        lose(to: other)
        XCTAssertEqual(closedFor, [other])
    }

    // MARK: - Who has the keyboard at the return

    /// An alert keeps it, and the panel gets it once the alert is gone.
    func testAModalWindowKeepsTheKeyboardUntilItEnds() {
        openSettings()
        modal = other
        comeBack(to: other)
        XCTAssertEqual(taken, 0)
        XCTAssertEqual(closedFor, [])

        // A second alert right after the first.
        endModal(next: other)
        XCTAssertEqual(taken, 0)
        endModal(next: nil)
        XCTAssertEqual(taken, 1)
        lose(to: other)
        XCTAssertEqual(closedFor, [other], "the panel still closes")
    }

    func testAPanelThatClosedUnderAModalWindowDoesNotComeBack() {
        openSettings()
        modal = other
        comeBack(to: other)
        rule.reset()
        endModal(next: nil)
        XCTAssertEqual(taken, 0)
    }

    /// AppKit's own fact the default stands on: a modal window runs the main loop in another mode.
    func testTheDefaultWaitsForTheMainLoopsDefaultMode() {
        var ran = 0
        KeyLossRule.inDefaultMode { ran += 1 }
        RunLoop.main.run(mode: .modalPanel, before: Date())
        XCTAssertEqual(ran, 0)
        RunLoop.main.run(mode: .default, before: Date())
        XCTAssertEqual(ran, 1)
    }

    func testAnotherFloatingPanelKeepsTheKeyboardAndThisOneCloses() {
        let floating = NSPanel()
        floating.isReleasedWhenClosed = false
        floating.isFloatingPanel = true
        openSettings()
        comeBack(to: floating)
        XCTAssertEqual(taken, 0)
        XCTAssertEqual(closedFor, [floating])
    }

    /// The form and the owner's confirmation float too, and only the flag says so.
    func testTheAppsFloatingPanelsSayThatTheyFloat() {
        XCTAssertTrue(AutomationStartFormPanel.FormPanel().isFloatingPanel)
        XCTAssertTrue(OpenQuicklyNSPanel(quickLook: OpenQuicklyQuickLookSource()).isFloatingPanel)
        XCTAssertTrue(KeyLauncherPanel().isFloatingPanel)
    }

    func testASheetKeepsTheKeyboardUntilItResignsIt() {
        final class Sheet: NSPanel {
            override var isSheet: Bool { true }
        }
        let sheet = Sheet()
        sheet.isReleasedWhenClosed = false
        sheet.isFloatingPanel = true
        openSettings()
        comeBack(to: sheet)
        XCTAssertEqual(taken, 0)
        XCTAssertEqual(closedFor, [], "a sheet is no floating panel")

        // Off to another app with the sheet up: the keyboard is not the panel's to take.
        active = false
        resigns(sheet, next: nil)
        XCTAssertEqual(taken, 0)
        active = true
        comeBack(to: sheet)
        XCTAssertEqual(taken, 0)
        resigns(sheet, next: other)
        XCTAssertEqual(taken, 1)
        XCTAssertEqual(closedFor, [])
    }

    /// "Turn on Dictation" may still be up from the click that sent the app inactive.
    func testTheMicsPopoverKeepsTheKeyboardAtTheReturn() {
        openSettings()
        comeBack(to: popover)
        XCTAssertEqual(taken, 0)
        popoverLoses(to: other)
        XCTAssertEqual(closedFor, [other])
    }

    private func comeBack(to window: NSWindow?) {
        key = window
        post(NSApplication.didBecomeActiveNotification)
        runTurns()
    }

    private func endModal(next: NSWindow?) {
        modal = next
        key = next ?? other
        let waiting = modalEndings
        modalEndings = []
        waiting.forEach { $0() }
        runTurns()
    }

    private func post(_ name: Notification.Name) {
        NotificationCenter.default.post(name: name, object: nil)
    }

    /// "Open Settings" in the panel, and System Settings has come forward.
    private func openSettings() {
        post(.dictationMayTakeFocus)
        lose(to: nil)
    }

    private func lose(to window: NSWindow?) {
        rule.panelLostKey(panel) { [weak self] in self?.closedFor.append($0) }
        key = window
        runTurns()
    }

    private func popoverLoses(to window: NSWindow?) {
        resigns(popover, next: window)
    }

    private func resigns(_ window: NSWindow, next: NSWindow?) {
        NotificationCenter.default.post(name: NSWindow.didResignKeyNotification, object: window)
        key = next
        runTurns()
    }

    private func runTurns() {
        while !turns.isEmpty { turns.removeFirst()() }
    }
}
