import AppKit
import SwiftUI
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore

/// No key reaches the main screen under the welcome tour (final review I1):
/// the tour takes the keyboard while it is up and hands it back when it
/// closes, and the AppKit key catchers under it take nothing while their
/// screen is disabled.
@MainActor
final class WelcomeTourKeyboardTests: XCTestCase {
    override func setUp() async throws {
        try WindowServerTestGate.skipIfAbsent()
    }

    /// A view that takes the keyboard, as the tour's web view does.
    private final class PageLike: NSView {
        override var acceptsFirstResponder: Bool { true }
    }

    /// A window with an editable text view (a terminal or field on the main
    /// screen) holding the keyboard, and the tour's holder beside it.
    private func makeWindow() -> (NSWindow, NSTextView, WelcomeTourKeyboardHolder.HolderView, WelcomeTourKeyboard) {
        let content = NSView(frame: NSRect(x: 0, y: 0, width: 300, height: 100))
        let lender = NSTextView(frame: NSRect(x: 0, y: 0, width: 100, height: 100))
        let holder = WelcomeTourKeyboardHolder.HolderView(frame: NSRect(x: 100, y: 0, width: 100, height: 100))
        let keyboard = WelcomeTourKeyboard()
        holder.keyboard = keyboard
        content.addSubview(lender)
        content.addSubview(holder)
        let window = NSWindow(contentRect: content.frame, styleMask: [.titled], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = content
        addTeardownBlock { window.close() }
        XCTAssertTrue(window.makeFirstResponder(lender))
        return (window, lender, holder, keyboard)
    }

    private func escape(_ window: NSWindow) throws -> NSEvent {
        try XCTUnwrap(NSEvent.keyEvent(with: .keyDown, location: .zero, modifierFlags: [],
                                       timestamp: ProcessInfo.processInfo.systemUptime, windowNumber: window.windowNumber,
                                       context: nil, characters: "\u{1b}", charactersIgnoringModifiers: "\u{1b}",
                                       isARepeat: false, keyCode: 53))
    }

    private func commandReturn(_ window: NSWindow) throws -> NSEvent {
        try XCTUnwrap(NSEvent.keyEvent(with: .keyDown, location: .zero, modifierFlags: .command,
                                       timestamp: ProcessInfo.processInfo.systemUptime, windowNumber: window.windowNumber,
                                       context: nil, characters: "\r", charactersIgnoringModifiers: "\r",
                                       isARepeat: false, keyCode: CommentEditorKeys.returnKeyCode))
    }

    // MARK: - The tour's keyboard

    func testTheTourTakesTheKeyboardAndEscClosesIt() throws {
        let (window, _, holder, _) = makeWindow()
        var closed = 0
        holder.onClose = { closed += 1 }
        holder.takeKeyboard()
        XCTAssertTrue(window.firstResponder === holder, "the terminal no longer gets the keys")
        window.sendEvent(try escape(window))
        XCTAssertEqual(closed, 1, "Esc closes the tour whatever had the keyboard before")
    }

    func testTheReadyPageTakesItAndTheLenderGetsItBack() throws {
        let (window, lender, holder, keyboard) = makeWindow()
        holder.takeKeyboard()
        let page = PageLike(frame: NSRect(x: 200, y: 0, width: 100, height: 100))
        window.contentView?.addSubview(page)
        XCTAssertTrue(keyboard.take(in: window, for: page))
        XCTAssertTrue(window.firstResponder === page, "the page's arrow keys work without a click")

        page.removeFromSuperview()
        holder.removeFromSuperview()
        keyboard.handBack()
        XCTAssertTrue(window.firstResponder === lender)
    }

    func testAKeyboardTakenSinceStaysWhereItIs() throws {
        let (window, lender, holder, keyboard) = makeWindow()
        holder.takeKeyboard()
        holder.removeFromSuperview()
        let other = PageLike(frame: NSRect(x: 200, y: 0, width: 100, height: 100))
        window.contentView?.addSubview(other)
        XCTAssertTrue(window.makeFirstResponder(other)) // a module's screen opened from the tour
        keyboard.handBack()
        XCTAssertTrue(window.firstResponder === other)
        XCTAssertFalse(window.firstResponder === lender)
    }

    func testAHiddenLenderGetsNothingBack() throws {
        let (window, lender, holder, keyboard) = makeWindow()
        holder.takeKeyboard()
        holder.removeFromSuperview()
        lender.isHidden = true // its screen was left from the tour
        keyboard.handBack()
        XCTAssertFalse(window.firstResponder === lender)
    }

    func testTheHolderLeavesTheKeyboardToTheReadyPage() throws {
        let (window, _, holder, keyboard) = makeWindow()
        let page = PageLike(frame: NSRect(x: 200, y: 0, width: 100, height: 100))
        window.contentView?.addSubview(page)
        keyboard.take(in: window, for: page)
        holder.holds = false
        holder.takeKeyboard()
        XCTAssertTrue(window.firstResponder === page)
    }

    // MARK: - Key catchers under the tour

    func testTheAskKeyCatcherTakesNoKeyWhileDisabled() throws {
        let catcher = OwnerAskKeyCatcher.CatcherView(frame: NSRect(x: 0, y: 0, width: 100, height: 100))
        let window = NSWindow(contentRect: catcher.frame, styleMask: [.titled], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = catcher
        defer { window.close() }
        catcher.isKey = { _ in true }
        window.makeFirstResponder(nil)
        XCTAssertTrue(catcher.takesKeys(in: window))
        catcher.isEnabled = false
        XCTAssertFalse(catcher.takesKeys(in: window), "the tour covers its screen")
    }

    /// The catcher reads its screen's SwiftUI enabled state: `.disabled`, as
    /// the main screen is under the tour, and ⌘↩ answers nothing.
    func testADisabledScreensCatcherAnswersNothing() async throws {
        var keys: [Bool] = []
        let root = OwnerAskKeyCatcher { keys.append($0) }
            .frame(width: 200, height: 100)
            .disabled(true)
        let host = NSHostingView(rootView: root)
        host.frame = NSRect(x: 0, y: 0, width: 200, height: 100)
        let window = NSWindow(contentRect: host.frame, styleMask: [.titled], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = host
        defer { window.close() }
        host.layoutSubtreeIfNeeded()
        window.makeFirstResponder(nil)
        XCTAssertFalse(window.performKeyEquivalent(with: try commandReturn(window)))
        XCTAssertEqual(keys, [])
    }

    func testTheSessionsPanelTakesNoKeyboardWhileDisabled() throws {
        let keys = SessionsPanelKeyView.KeyView(frame: NSRect(x: 0, y: 0, width: 100, height: 100))
        let window = NSWindow(contentRect: keys.frame, styleMask: [.titled], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = keys
        defer { window.close() }
        keys.isKey = { _ in true }
        keys.isEnabled = false
        keys.takePanelKeyboard()
        XCTAssertFalse(window.firstResponder === keys, "a click on the tour over the panel takes nothing")
        XCTAssertTrue(window.makeFirstResponder(keys))
        XCTAssertFalse(keys.holdsPanelKeyboard())
        keys.isEnabled = true
        XCTAssertTrue(keys.holdsPanelKeyboard())
    }
}
