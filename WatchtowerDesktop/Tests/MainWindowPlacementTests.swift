import XCTest
import AppKit
@testable import WatchtowerDesktop

/// No window here is ever ordered in: `isShown` stands in for visibility and
/// the notifications AppKit would post are posted by hand, on the test's own
/// center. A frame descriptor is restored only with a screen, so the class
/// runs in CI's Swift UI Tests job.
@MainActor
final class MainWindowPlacementTests: XCTestCase {
    private var suiteName = ""
    private var defaults: UserDefaults!
    private let center = NotificationCenter()
    private var shown = true
    private var sibling = false
    private var fullScreenEntries = 0

    override func setUp() async throws {
        try WindowServerTestGate.skipIfAbsent()
        suiteName = "MainWindowPlacementTests-\(UUID().uuidString)"
        defaults = try XCTUnwrap(UserDefaults(suiteName: suiteName))
        shown = true
        sibling = false
        fullScreenEntries = 0
    }

    override func tearDown() async throws {
        defaults?.removePersistentDomain(forName: suiteName)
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
            center: center,
            isShown: { [weak self] _ in self?.shown ?? false },
            hasSibling: { [weak self] _ in self?.sibling ?? false },
            enterFullScreen: { [weak self] _ in self?.fullScreenEntries += 1 }
        )
    }

    private func post(_ name: NSNotification.Name, _ window: NSWindow) {
        center.post(name: name, object: window)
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
        let windowed = window.frameDescriptor
        post(NSWindow.willEnterFullScreenNotification, window)
        post(NSWindow.didEnterFullScreenNotification, window)

        // Closing leaves full screen, and moves the window on the way out.
        post(NSWindow.willCloseNotification, window)
        post(NSWindow.willExitFullScreenNotification, window)
        post(NSWindow.didExitFullScreenNotification, window)
        move(window, to: NSRect(x: 5, y: 5, width: 800, height: 600))
        XCTAssertTrue(defaults.bool(forKey: MainWindowPlacement.fullScreenKey))
        XCTAssertEqual(defaults.string(forKey: MainWindowPlacement.frameKey), windowed)

        post(NSWindow.didBecomeKeyNotification, window)
        XCTAssertEqual(fullScreenEntries, 1)
        XCTAssertTrue(defaults.bool(forKey: MainWindowPlacement.fullScreenKey), "the restore wrote nothing")
        post(NSWindow.didBecomeKeyNotification, window)
        XCTAssertEqual(fullScreenEntries, 1, "only the first key after a close restores")
    }

    func testNothingIsSavedOnceTheAppTerminates() {
        let window = makeWindow()
        let placement = makePlacement(window)
        placement.start()
        let windowed = window.frameDescriptor
        post(NSWindow.willEnterFullScreenNotification, window)
        post(NSWindow.didEnterFullScreenNotification, window)

        center.post(name: NSApplication.willTerminateNotification, object: nil)
        post(NSWindow.didExitFullScreenNotification, window)
        move(window, to: NSRect(x: 5, y: 5, width: 800, height: 600))

        XCTAssertTrue(defaults.bool(forKey: MainWindowPlacement.fullScreenKey))
        XCTAssertEqual(defaults.string(forKey: MainWindowPlacement.frameKey), windowed)
    }

    /// One snapshot the other way: full screen is saved with the frame of
    /// the window that entered it, not the frame of the one moved last.
    func testFullScreenIsSavedWithItsOwnWindowsFrame() {
        let first = makeWindow(NSRect(x: 60, y: 80, width: 900, height: 700))
        let entering = makePlacement(first)
        entering.start()
        sibling = true
        let second = makeWindow()
        let other = makePlacement(second)
        other.start()
        move(second, to: NSRect(x: 300, y: 200, width: 820, height: 640))

        post(NSWindow.willEnterFullScreenNotification, first)
        post(NSWindow.didEnterFullScreenNotification, first)

        XCTAssertTrue(defaults.bool(forKey: MainWindowPlacement.fullScreenKey))
        XCTAssertEqual(defaults.string(forKey: MainWindowPlacement.frameKey), first.frameDescriptor)
    }

    func testAReopenedWindowGetsItsSavedFrameBack() {
        let window = makeWindow()
        let placement = makePlacement(window)
        placement.start()
        move(window, to: NSRect(x: 120, y: 140, width: 820, height: 640))
        let saved = window.frame

        post(NSWindow.willCloseNotification, window)
        move(window, to: NSRect(x: 5, y: 5, width: 1000, height: 700))
        post(NSWindow.didBecomeKeyNotification, window)

        XCTAssertEqual(window.frame, saved)
        XCTAssertEqual(fullScreenEntries, 0)
    }

    /// One snapshot: the frame of a windowed window never pairs with another
    /// window's full screen.
    func testAWindowedMoveClearsFullScreen() {
        let fullScreen = makeWindow()
        let first = makePlacement(fullScreen)
        first.start()
        sibling = true
        let windowed = makeWindow()
        let second = makePlacement(windowed)
        second.start()

        post(NSWindow.willEnterFullScreenNotification, fullScreen)
        post(NSWindow.didEnterFullScreenNotification, fullScreen)
        move(windowed, to: NSRect(x: 120, y: 140, width: 820, height: 640))

        XCTAssertFalse(defaults.bool(forKey: MainWindowPlacement.fullScreenKey))
        XCTAssertEqual(defaults.string(forKey: MainWindowPlacement.frameKey), windowed.frameDescriptor)
    }

    func testAWindowOpenedBesideAnotherIsNotRestored() {
        defaults.set(true, forKey: MainWindowPlacement.fullScreenKey)
        defaults.set(makeWindow(NSRect(x: 120, y: 140, width: 820, height: 640)).frameDescriptor,
                     forKey: MainWindowPlacement.frameKey)
        sibling = true
        let window = makeWindow()
        let own = window.frame
        let placement = makePlacement(window)
        placement.start()

        XCTAssertEqual(window.frame, own)
        XCTAssertEqual(fullScreenEntries, 0)
    }

    func testFullScreenWaitsForAWindowOnScreenInARegularApp() {
        XCTAssertTrue(MainWindowPlacement.isOnScreen(visible: true, policy: .regular))
        XCTAssertFalse(MainWindowPlacement.isOnScreen(visible: true, policy: .accessory), "a login launch")
        XCTAssertFalse(MainWindowPlacement.isOnScreen(visible: false, policy: .regular))
        XCTAssertFalse(MainWindowPlacement.isOnScreen(visible: true, policy: nil))
    }

    func testOnlyAnotherOpenMainWindowIsASibling() {
        let window = makeWindow()
        window.identifier = NSUserInterfaceItemIdentifier(TrayAppDelegate.mainWindowSceneID)
        let closedMain = makeWindow()
        closedMain.identifier = window.identifier
        let openMain = ShownWindow(contentRect: .zero, styleMask: [.titled], backing: .buffered, defer: true)
        openMain.identifier = window.identifier
        let openOther = ShownWindow(contentRect: .zero, styleMask: [.titled], backing: .buffered, defer: true)

        XCTAssertFalse(MainWindowPlacement.hasSibling(window, among: [window, closedMain, openOther]))
        XCTAssertTrue(MainWindowPlacement.hasSibling(window, among: [window, closedMain, openMain]))
        let minimised = MinimisedWindow(contentRect: .zero, styleMask: [.titled], backing: .buffered, defer: true)
        minimised.identifier = window.identifier
        XCTAssertTrue(MainWindowPlacement.hasSibling(window, among: [window, minimised]))
    }

    /// The observers are live before the restore asks for full screen, and
    /// the restore itself writes nothing.
    func testAFullScreenEntryStartedByTheRestoreIsSeenFromItsFirstNotification() {
        defaults.set(true, forKey: MainWindowPlacement.fullScreenKey)
        let window = makeWindow()
        let placement = MainWindowPlacement(
            window: window, defaults: defaults, center: center,
            isShown: { _ in true }, hasSibling: { _ in false },
            enterFullScreen: { [center] in
                center.post(name: NSWindow.willEnterFullScreenNotification, object: $0)
            }
        )
        placement.start()
        move(window, to: NSRect(x: 5, y: 5, width: 800, height: 600))

        XCTAssertTrue(defaults.bool(forKey: MainWindowPlacement.fullScreenKey))
        XCTAssertNil(defaults.string(forKey: MainWindowPlacement.frameKey))
    }

    /// The wiring: the main window's background view starts a placement for
    /// its window one main-queue turn after it mounts.
    func testTheBackgroundViewStartsAPlacementForItsWindow() async {
        let window = makeWindow()
        let view = OpaqueBackgroundView()
        window.contentView?.addSubview(view)
        XCTAssertTrue(view.placement?.window === window)
        XCTAssertEqual(view.placement?.started, false)

        await withCheckedContinuation { continuation in
            DispatchQueue.main.async { continuation.resume() }
        }

        XCTAssertEqual(view.placement?.started, true)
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

/// A window that reports itself on screen without being ordered in.
private final class ShownWindow: NSWindow {
    override var isVisible: Bool { true }
}

private final class MinimisedWindow: NSWindow {
    override var isMiniaturized: Bool { true }
}
