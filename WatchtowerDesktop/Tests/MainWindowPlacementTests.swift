import XCTest
import AppKit
@testable import WatchtowerDesktop

/// No window here is ever ordered in: `isShown` stands in for visibility and
/// the notifications AppKit would post are posted by hand.
@MainActor
final class MainWindowPlacementTests: XCTestCase {
    private var suiteName = ""
    private var defaults: UserDefaults!
    private var shown = true
    private var fullScreenEntries = 0

    override func setUp() async throws {
        suiteName = "MainWindowPlacementTests-\(UUID().uuidString)"
        defaults = try XCTUnwrap(UserDefaults(suiteName: suiteName))
        shown = true
        fullScreenEntries = 0
    }

    override func tearDown() async throws {
        defaults.removePersistentDomain(forName: suiteName)
        defaults = nil
    }

    private func makeWindow(_ rect: NSRect = NSRect(x: 60, y: 80, width: 900, height: 700)) -> NSWindow {
        let window = NSWindow(
            contentRect: rect, styleMask: [.titled, .resizable], backing: .buffered, defer: true
        )
        window.isReleasedWhenClosed = false
        return window
    }

    private func makePlacement(_ window: NSWindow) -> MainWindowPlacement {
        MainWindowPlacement(
            window: window,
            defaults: defaults,
            isShown: { [unowned self] _ in self.shown },
            enterFullScreen: { [unowned self] _ in self.fullScreenEntries += 1 }
        )
    }

    private func post(_ name: NSNotification.Name, _ window: NSWindow) {
        NotificationCenter.default.post(name: name, object: window)
    }

    private func move(_ window: NSWindow, to rect: NSRect) {
        window.setFrame(rect, display: false)
        post(NSWindow.didMoveNotification, window)
    }

    func testAMovedWindowComesBackWhereItWas() {
        let first = makeWindow()
        let placement = makePlacement(first)
        placement.start()
        let rect = NSRect(x: 120, y: 140, width: 820, height: 640)
        move(first, to: rect)

        let second = makeWindow()
        let restored = makePlacement(second)
        restored.start()

        XCTAssertEqual(second.frame, first.frame)
        XCTAssertEqual(second.frame.size, rect.size)
        XCTAssertEqual(fullScreenEntries, 0, "it was not full screen")
    }

    func testANewWindowsOwnFrameIsNotWrittenOverTheSavedOne() {
        let first = makeWindow()
        let placement = makePlacement(first)
        placement.start()
        move(first, to: NSRect(x: 120, y: 140, width: 820, height: 640))
        let saved = defaults.string(forKey: MainWindowPlacement.frameKey)

        // SwiftUI moves the new window before the placement starts.
        let second = makeWindow()
        move(second, to: NSRect(x: 10, y: 10, width: 1200, height: 800))
        let restored = makePlacement(second)
        restored.start()

        XCTAssertEqual(defaults.string(forKey: MainWindowPlacement.frameKey), saved)
        XCTAssertEqual(second.frame, first.frame)
    }

    func testFullScreenComesBack() {
        let first = makeWindow()
        let placement = makePlacement(first)
        placement.start()
        post(NSWindow.willEnterFullScreenNotification, first)
        post(NSWindow.didEnterFullScreenNotification, first)
        XCTAssertTrue(defaults.bool(forKey: MainWindowPlacement.fullScreenKey))

        let second = makeWindow()
        let restored = makePlacement(second)
        restored.start()

        XCTAssertEqual(fullScreenEntries, 1)
    }

    func testLeavingFullScreenIsRemembered() {
        let window = makeWindow()
        let placement = makePlacement(window)
        placement.start()
        post(NSWindow.willEnterFullScreenNotification, window)
        post(NSWindow.didEnterFullScreenNotification, window)
        post(NSWindow.willExitFullScreenNotification, window)
        post(NSWindow.didExitFullScreenNotification, window)

        XCTAssertFalse(defaults.bool(forKey: MainWindowPlacement.fullScreenKey))
        XCTAssertEqual(defaults.string(forKey: MainWindowPlacement.frameKey), window.frameDescriptor)
    }

    func testAFrameDuringAFullScreenChangeIsNotSaved() {
        let window = makeWindow()
        let placement = makePlacement(window)
        placement.start()
        move(window, to: NSRect(x: 120, y: 140, width: 820, height: 640))
        let saved = defaults.string(forKey: MainWindowPlacement.frameKey)

        post(NSWindow.willEnterFullScreenNotification, window)
        window.setFrame(NSRect(x: 0, y: 0, width: 1400, height: 900), display: false)
        post(NSWindow.didResizeNotification, window)

        XCTAssertEqual(defaults.string(forKey: MainWindowPlacement.frameKey), saved)
    }

    func testClosingAFullScreenWindowKeepsFullScreenAndAReopenRestoresIt() {
        let window = makeWindow()
        let placement = makePlacement(window)
        placement.start()
        post(NSWindow.willEnterFullScreenNotification, window)
        post(NSWindow.didEnterFullScreenNotification, window)

        // Closing leaves full screen, and moves the window on the way out.
        post(NSWindow.willCloseNotification, window)
        post(NSWindow.willExitFullScreenNotification, window)
        post(NSWindow.didExitFullScreenNotification, window)
        move(window, to: NSRect(x: 5, y: 5, width: 800, height: 600))
        XCTAssertTrue(defaults.bool(forKey: MainWindowPlacement.fullScreenKey))
        XCTAssertNil(defaults.string(forKey: MainWindowPlacement.frameKey))

        post(NSWindow.didBecomeKeyNotification, window)
        XCTAssertEqual(fullScreenEntries, 1)
        post(NSWindow.didBecomeKeyNotification, window)
        XCTAssertEqual(fullScreenEntries, 1, "only the first key after a close restores")
    }

    func testNothingIsSavedOnceTheAppTerminates() {
        let window = makeWindow()
        let placement = makePlacement(window)
        placement.start()
        post(NSWindow.willEnterFullScreenNotification, window)
        post(NSWindow.didEnterFullScreenNotification, window)

        placement.wentAway()
        post(NSWindow.didExitFullScreenNotification, window)

        XCTAssertTrue(defaults.bool(forKey: MainWindowPlacement.fullScreenKey))
    }

    func testAWindowNotShownYetGoesFullScreenWhenItFirstBecomesKey() {
        defaults.set(true, forKey: MainWindowPlacement.fullScreenKey)
        shown = false
        let window = makeWindow()
        let placement = makePlacement(window)
        placement.start()
        XCTAssertEqual(fullScreenEntries, 0)

        // Still hidden: a move is SwiftUI's, not the owner's.
        move(window, to: NSRect(x: 5, y: 5, width: 800, height: 600))
        XCTAssertNil(defaults.string(forKey: MainWindowPlacement.frameKey))

        shown = true
        post(NSWindow.didBecomeKeyNotification, window)
        XCTAssertEqual(fullScreenEntries, 1)
    }

    func testStartTwiceRestoresOnce() {
        defaults.set(true, forKey: MainWindowPlacement.fullScreenKey)
        let window = makeWindow()
        let placement = makePlacement(window)
        placement.start()
        placement.start()

        XCTAssertEqual(fullScreenEntries, 1)
    }
}
