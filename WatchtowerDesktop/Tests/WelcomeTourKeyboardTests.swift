import AppKit
import SwiftUI
import WatchtowerCore
import WatchtowerTestSupport
import WebKit
import XCTest
@testable import WatchtowerDesktop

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

    private func tab(_ window: NSWindow, shift: Bool = false) throws -> NSEvent {
        try XCTUnwrap(NSEvent.keyEvent(with: .keyDown, location: .zero, modifierFlags: shift ? .shift : [],
                                       timestamp: ProcessInfo.processInfo.systemUptime, windowNumber: window.windowNumber,
                                       context: nil, characters: shift ? "\u{19}" : "\t", charactersIgnoringModifiers: "\t",
                                       isARepeat: false, keyCode: 48))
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

    /// Records the keys that reach it: what the holder lets go on up the
    /// responder chain, to the window's key-view loop.
    private final class KeyRecorder: NSResponder {
        var keys: [UInt16] = []
        override func keyDown(with event: NSEvent) { keys.append(event.keyCode) }
    }

    /// Tab and Shift-Tab go on up the chain to the window's key-view loop,
    /// so with Full Keyboard Access the fallback's Start stays reachable.
    /// (The loop itself does not move in a window that is never ordered in,
    /// so the inert page's refusal is pinned in `testAnInertPageTakesNoKeyboard`.)
    func testTabPassesThroughTheHolder() throws {
        let (window, _, holder, _) = makeWindow()
        let recorder = KeyRecorder()
        holder.nextResponder = recorder
        holder.keyDown(with: try tab(window))
        holder.keyDown(with: try tab(window, shift: true))
        XCTAssertEqual(recorder.keys, [48, 48])
    }

    // MARK: - The screen over a slow page

    /// A page that missed its deadline stays mounted under the fallback while
    /// the holder keeps the keyboard; once it posts `ready` the map takes over
    /// and the page has the keyboard. The page is the real bundled one, in a
    /// window that is never ordered in.
    func testASlowPageStaysMountedAndTakesTheKeyboardWhenReady() async throws {
        let clock = TowerTestClock()
        let model = WelcomeTourModel(clock: clock, readyTimeout: .seconds(3))
        model.start()
        await clock.waitForSleepers(1)
        clock.advance(by: .seconds(3))
        await model.timeout?.value
        XCTAssertEqual(model.phase, .slow)

        // The page's ready is held until the slow screen has been checked.
        var release: CheckedContinuation<Void, Never>?
        let held = expectation(description: "the page posted ready")
        WelcomeTourWebView.Coordinator.readyHold = {
            await withCheckedContinuation { continuation in
                release = continuation
                held.fulfill()
            }
        }
        defer { WelcomeTourWebView.Coordinator.readyHold = nil }

        let host = NSHostingView(rootView: WelcomeTourScreen(model: model).environment(AppState.isolated()))
        host.frame = NSRect(x: 0, y: 0, width: 1000, height: 700)
        let window = NSWindow(contentRect: host.frame, styleMask: [.titled], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = host
        addTeardownBlock { window.contentView = nil; window.close() }
        host.layoutSubtreeIfNeeded()
        await fulfillment(of: [held], timeout: 20) // a cold WebKit start under load

        let webView = try XCTUnwrap(Self.first(WKWebView.self, in: host), "the slow page is still in the hierarchy")
        let holder = try XCTUnwrap(Self.first(WelcomeTourKeyboardHolder.HolderView.self, in: host))
        XCTAssertEqual(model.phase, .slow)
        XCTAssertTrue(window.firstResponder === holder, "the fallback's holder has the keyboard, not the hidden page")
        XCTAssertEqual((webView as? WelcomeTourPageWebView)?.inert, true, "the hidden page takes no mouse or keyboard")

        release?.resume()
        let deadline = Date().addingTimeInterval(5)
        while model.phase != .ready, Date() < deadline {
            await Task.yield()
        }
        XCTAssertEqual(model.phase, .ready, "a late ready brings the map")
        XCTAssertTrue(Self.first(WKWebView.self, in: host) === webView, "the same page, not a reload")
        XCTAssertEqual((webView as? WelcomeTourPageWebView)?.inert, false)
        let responder = window.firstResponder as? NSView
        XCTAssertTrue(responder?.isDescendant(of: webView) == true,
                      "the ready page has the keyboard, not \(String(describing: window.firstResponder))")
    }

    /// The page hidden under the fallback takes no click or scroll; once
    /// ready it does.
    func testAnInertPageTakesNoClick() {
        let webView = WelcomeTourPageWebView(frame: NSRect(x: 0, y: 0, width: 100, height: 100),
                                             configuration: WKWebViewConfiguration())
        webView.inert = true
        XCTAssertNil(webView.hitTest(NSPoint(x: 50, y: 50)))
        webView.inert = false
        XCTAssertNotNil(webView.hitTest(NSPoint(x: 50, y: 50)), "control: a ready page takes the click")
    }

    /// The page hidden under a slow fallback cannot take the keyboard, by a
    /// click, by Tab or by anyone's `makeFirstResponder`; once ready it can.
    func testAnInertPageTakesNoKeyboard() {
        let (window, _, _, _) = makeWindow()
        let webView = WelcomeTourPageWebView(frame: NSRect(x: 200, y: 0, width: 100, height: 100),
                                             configuration: WKWebViewConfiguration())
        window.contentView?.addSubview(webView)
        webView.inert = true
        XCTAssertFalse(webView.acceptsFirstResponder)
        XCTAssertFalse(webView.canBecomeKeyView, "out of the key-view loop")
        // AppKit answers true even when the view refuses: the window takes
        // the keyboard instead, so check where it landed.
        window.makeFirstResponder(webView)
        XCTAssertFalse(window.firstResponder === webView)

        webView.inert = false
        XCTAssertTrue(webView.acceptsFirstResponder, "control: a ready page takes the keyboard")
        window.makeFirstResponder(webView)
        XCTAssertTrue(window.firstResponder === webView)
    }

    private static func first<V: NSView>(_ type: V.Type, in view: NSView) -> V? {
        if let match = view as? V { return match }
        for sub in view.subviews {
            if let match = first(type, in: sub) { return match }
        }
        return nil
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
