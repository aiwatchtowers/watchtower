import AppKit
import WatchtowerTestSupport
import WebKit
import XCTest
@testable import WatchtowerDesktop

/// Where the page is while nobody looks (spec §8). Only
/// `testHiddenViewStillRunsAndTakesInput` has a window of macOS in order, the helper,
/// which is transparent; the others only note what would be asked for. A window that
/// was never in order is to WebKit what a covered one is: the page sleeps.
@MainActor
final class BrowserPlacementTests: XCTestCase {
    private var browser: BoundaryFixture!
    private var sight = BrowserPlacement.Sight()
    private let clock = TowerTestClock()
    /// What was asked for of the helper window.
    private var orders: [Bool] = []
    private lazy var placement = BrowserPlacement(
        sight: { [weak self] _ in self?.sight ?? .init() }, order: { [weak self] _, isShown in self?.orders.append(isShown) }, clock: clock
    )
    private var window: NSWindow!
    private var panel: NSView!

    override func setUp() async throws {
        try WindowServerTestGate.skipIfAbsent()
        browser = try await BoundaryFixture(placement: placement)
        window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 700, height: 500), styleMask: [.titled], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        panel = window.contentView
    }

    override func tearDown() async throws {
        browser?.end()
        browser?.instance.placement?.helper?.orderOut(nil)
        (browser, window, panel) = (nil, nil, nil)
    }

    /// Tells of a change as macOS does and lets the placement look.
    private func post(_ name: Notification.Name, times: Int = 1) async {
        for _ in 0..<times { NotificationCenter.default.post(name: name, object: window) }
        await eventually("it is going to look") { clock.hasSleeper(at: clock.now.offset + BrowserPlacement.pause) }
        XCTAssertEqual(clock.sleeperCount, 1, "once, however often it was told")
        clock.advance(by: BrowserPlacement.pause)
        await placement.looked()
    }

    private static let button = "<button onclick=\"document.body.dataset.hit = 1\">Order</button>"

    func testMoveKeepsSameViewNoReload() async throws {
        let view = browser.view
        XCTAssertTrue(view.window === placement.helper)
        try await browser.open(html: Self.button)
        try await browser.run("document.body.dataset.mark = 'kept'")
        let loads = try browser.boundary.loads
        for container in [panel, nil, panel] {
            placement.attach(view, to: container)
            XCTAssertTrue(browser.view === view)
            XCTAssertTrue(view.window === (container == nil ? placement.helper : window))
            if let container { XCTAssertEqual(view.frame, container.bounds) }
        }
        try await browser.settle()
        XCTAssertEqual(try browser.boundary.loads.begun, loads.begun)
        let mark = try await browser.text("document.body.dataset.mark")
        XCTAssertEqual(mark, "kept")
    }

    /// On the screen, but nothing of it is seen and nothing reaches it.
    func testHelperWindowIsNobodysWindow() throws {
        let helper = try XCTUnwrap(placement.helper)
        XCTAssertEqual(orders, [true])
        XCTAssertEqual(helper.alphaValue, 0)
        XCTAssertTrue(helper.ignoresMouseEvents && helper.isExcludedFromWindowsMenu)
        XCTAssertFalse(helper.canHide || helper.hasShadow || helper.canBecomeMain || helper.canBecomeKey || helper.isRestorable)
        XCTAssertEqual(helper.collectionBehavior, [.transient, .ignoresCycle], "only what was measured")
        XCTAssertFalse(ActivationPolicyDecision.hasVisibleAppWindow([SeenHelper()]), "it keeps no Dock icon")
        let other = WKWebView()
        placement.attach(other, to: nil)
        XCTAssertTrue(other.window === helper, "one for all")
        placement.release(other)
        XCTAssertEqual(orders, [true])
    }

    /// With the panel's window minimised or the app hidden the page lives on.
    func testHiddenViewStillRunsAndTakesInput() async throws {
        placement = BrowserPlacement(sight: { [weak self] _ in self?.sight ?? .init() }, clock: clock)
        browser.instance.placement = placement
        let view = browser.view
        try await browser.open(html: Self.button)
        placement.attach(view, to: panel)
        sight.isMiniaturized = true
        await post(NSWindow.didMiniaturizeNotification)
        let helper = try XCTUnwrap(placement.helper)
        XCTAssertTrue(view.window === helper)
        XCTAssertTrue(helper.isVisible)
        XCTAssertEqual(helper.alphaValue, 0)
        helper.close()
        helper.miniaturize(nil)
        XCTAssertTrue(helper.isVisible && !helper.isMiniaturized, "nothing but the last browser's end takes it away")
        // It ends, so that the page is quiet when the agent acts. A page that WebKit
        // slows down gets a frame in 10 s, so 3 in this time.
        try await browser.run("let n = 0; const step = () => { document.body.dataset.ticks = ++n; if (n < 30) requestAnimationFrame(step) }; step()")
        var ticks = 0
        let end = ContinuousClock.now + .seconds(30)
        while ticks < 30, ContinuousClock.now < end {
            try await Task.sleep(for: .milliseconds(50))
            ticks = Int(try await browser.text("document.body.dataset.ticks")) ?? 0
        }
        XCTAssertEqual(ticks, 30, "frames within 30 s")
        _ = try await browser.read()
        let answer = try await browser.act("o1")
        XCTAssertNil(answer.error, answer.line)
        let hit = try await browser.text("document.body.dataset.hit")
        XCTAssertEqual(hit, "1")
        XCTAssertEqual(helper.alphaValue, 0)

        sight.isMiniaturized = false
        await post(NSWindow.didDeminiaturizeNotification)
        XCTAssertTrue(view.superview === panel)
        browser.host.stop()
        XCTAssertFalse(helper.isVisible)
    }

    /// The panel closed while its window was away: nothing brings the page back there.
    func testPanelThatLetGoDoesNotGetThePageBack() throws {
        let helper = try XCTUnwrap(placement.helper)
        placement.attach(browser.view, to: panel)
        placement.attach(browser.view, to: nil)
        NotificationCenter.default.post(name: NSWindow.didDeminiaturizeNotification, object: window)
        XCTAssertNil(placement.looking)
        placement.update()
        XCTAssertTrue(browser.view.window === helper)
    }

    // MARK: - Failures

    /// WebKit without its switch: nothing breaks, the page sleeps while out of sight.
    /// With it every view has it off, also that of the next grant. Fails on a macOS
    /// whose WebKit has dropped the switch.
    func testEveryPageRunsOnWhenCovered() async throws {
        let plain = BrowserWebView(frame: .zero, configuration: .init())
        XCTAssertFalse(plain.stopsWhenCovered(false, by: NSSelectorFromString("_wtNoSuchSwitch:")))
        let first = browser.view
        try await browser.install([BoundaryFixture.other])
        XCTAssertFalse(browser.view === first)
        for view in [first, browser.view] {
            guard view.responds(to: NSSelectorFromString("_windowOcclusionDetectionEnabled")) else { return XCTFail("the switch is gone") }
            XCTAssertEqual(view.value(forKey: "_windowOcclusionDetectionEnabled") as? Bool, false)
        }
    }

    /// Without the switch, and in every other case a page sleeps: timers and input go
    /// on, frames stop, and each command ends, a screenshot with a picture or a plain
    /// failure. After it the browser goes on.
    func testSleepingPageAnswersEveryCommand() async throws {
        (browser.view as? BrowserWebView)?.stopsWhenCovered(true)
        try await browser.open(html: Self.button)
        let state = try await browser.text("document.visibilityState")
        XCTAssertEqual(state, "hidden")
        try await browser.run("requestAnimationFrame(() => { document.body.dataset.frame = 1 })")
        _ = try await browser.read()
        let answer = try await browser.act("o1")
        XCTAssertNil(answer.error, answer.line)
        let frame = try await browser.text("document.body.dataset.frame")
        XCTAssertEqual(frame, "undefined", "it sleeps")

        let start = ContinuousClock.now
        let shot = try await browser.command("screenshot")
        // Its 15 s, then at most one for the look whether the page still answers. The rest is
        // for a busy machine; without an answer the client gives up after 20 s.
        XCTAssertLessThan(ContinuousClock.now - start, .seconds(19))
        if let error = shot.error {
            XCTAssertFalse(error.message.isEmpty, shot.line)
        } else {
            let image = try XCTUnwrap(NSImage(contentsOfFile: shot.text("path")), shot.line)
            XCTAssertGreaterThan(image.size.width, 1)
        }
        // Says in the log which of the two it was: the report needs it.
        print("screenshot of a sleeping page:", shot.error?.message ?? "a picture", ContinuousClock.now - start)
        let hit = try await browser.text("document.body.dataset.hit")
        XCTAssertEqual(hit, "1")
    }

    /// Whoever closes every window of the app does not close this one, or the pages
    /// would sleep from then on.
    func testHelperCannotBeClosedFromOutside() throws {
        let helper = try XCTUnwrap(placement.helper)
        var closings = 0
        let center = NotificationCenter.default
        let observer = center.addObserver(forName: NSWindow.willCloseNotification, object: helper, queue: nil) { _ in closings += 1 }
        defer { center.removeObserver(observer) }
        helper.close()
        XCTAssertEqual(closings, 0)
        XCTAssertTrue(browser.view.window === helper)
        XCTAssertEqual(orders, [true])
    }

    /// macOS may put the helper window anywhere: it is as transparent there, so we do
    /// nothing about it. Two who move a window in turn would never end.
    func testHelperStaysWhereMacOSPutsIt() throws {
        let helper = try XCTUnwrap(placement.helper)
        let place = NSPoint(x: 160, y: 200)
        helper.setFrameOrigin(place)
        let center = NotificationCenter.default, workspace = NSWorkspace.shared.notificationCenter
        center.post(name: NSWindow.didMoveNotification, object: helper)
        center.post(name: NSApplication.didChangeScreenParametersNotification, object: nil)
        for name in [NSWorkspace.screensDidSleepNotification, NSWorkspace.didWakeNotification, NSWorkspace.activeSpaceDidChangeNotification] {
            workspace.post(name: name, object: nil)
        }
        XCTAssertNil(placement.looking)
        XCTAssertEqual(clock.sleeperCount, 0)
        XCTAssertEqual(helper.frame.origin, place)
        XCTAssertEqual(helper.alphaValue, 0)
        XCTAssertEqual(orders, [true])
        XCTAssertTrue(browser.view.window === helper)
    }

    /// The display sleeps, then wakes: to macOS the panel's window is covered meanwhile.
    func testDisplayAsleepLendsThePageToTheHelper() async {
        placement.attach(browser.view, to: panel)
        for isAwake in [false, true] {
            sight.isUncovered = isAwake
            await post(NSWindow.didChangeOcclusionStateNotification)
            XCTAssertTrue(browser.view.window === (isAwake ? window : placement.helper))
        }
        XCTAssertEqual(orders, [true])
    }

    /// The command goes on in the helper window, on the same page, and so does the next.
    func testPanelsWindowClosedDuringACommand() async throws {
        try await browser.open(html: Self.button)
        placement.attach(browser.view, to: panel)
        let loads = try browser.boundary.loads.begun
        let call = await browser.waitingScript()
        sight.isVisible = false
        await post(NSWindow.willCloseNotification)
        XCTAssertTrue(browser.view.window === placement.helper)
        try await browser.endScript()
        let answer = try await call.value
        XCTAssertNil(answer.error, answer.line)
        _ = try await browser.read()
        let click = try await browser.act("o1")
        XCTAssertNil(click.error, click.line)
        XCTAssertEqual(try browser.boundary.loads.begun, loads)
    }

    /// The panel went without letting go: the next look finds none.
    func testPanelThatIsGoneLeavesThePageToTheHelper() {
        autoreleasepool {
            let gone = NSView(frame: NSRect(x: 0, y: 0, width: 300, height: 200))
            panel.addSubview(gone)
            placement.attach(browser.view, to: gone)
            gone.removeFromSuperview()
        }
        placement.update()
        XCTAssertTrue(browser.view.window === placement.helper)
    }

    /// Quit: the command gets its answer, the helper window goes, and the look that was
    /// to come brings nothing back.
    func testQuitDuringACommandLeavesNoWindow() async throws {
        try await browser.open(html: Self.button)
        placement.attach(browser.view, to: panel)
        let view = browser.view
        let script = try BoundaryFixture.json(["js": "document.title = 'started'; await new Promise(() => {})"])
        try browser.client.send(#"{"args":\#(script),"cmd":"eval","id":7}"#)
        await eventually("the script runs") { view.title == "started" }
        NotificationCenter.default.post(name: NSWindow.willCloseNotification, object: window)
        await eventually("it is going to look") { clock.sleeperCount == 1 }
        browser.host.stop()
        XCTAssertNil(view.superview)
        XCTAssertEqual(orders, [true, false])
        clock.advance(by: BrowserPlacement.pause)
        await placement.looked()
        XCTAssertNil(view.superview)
        XCTAssertEqual(orders, [true, false])
        // The answer may be lost with the connection, but the wait for it ends.
        let client = browser.client
        try await ending("the command") {
            if let line = await client.line(within: 5) { XCTAssertTrue(line.contains("error"), line) }
        }
    }

    /// The page's process dies in the helper window: the same view loads the page again
    /// there. The second time within a minute the browser is over, and the window with it.
    func testCrashInTheHelperWindow() async throws {
        try await browser.open(html: Self.button)
        let view = browser.view
        let call = await browser.waitingScript()
        view.perform(BrowserBoundary.endPage)
        let answer = try await call.value
        XCTAssertEqual(answer.error?.code, .crashed)
        XCTAssertTrue(browser.view === view && view.window === placement.helper)
        _ = try await browser.read()
        let click = try await browser.act("o1")
        XCTAssertNil(click.error, click.line)
        XCTAssertEqual(orders, [true])

        view.perform(BrowserBoundary.endPage)
        await eventually("the browser is given up") { browser.instance.closed?.code == .crashed }
        XCTAssertNil(view.superview)
        XCTAssertEqual(orders, [true, false])
    }

    /// The next browser gets the window again.
    func testHelperComesBackForTheNextBrowser() {
        browser.host.stop()
        let next = WKWebView()
        placement.attach(next, to: nil)
        XCTAssertEqual(orders, [true, false, true])
        XCTAssertTrue(next.window === placement.helper)
        placement.release(next)
        XCTAssertEqual(orders, [true, false, true, false])
    }

    // MARK: - The rule

    /// The helper's changes are our own doing: a look at them could bring the next.
    func testOnlyAPanelsWindowStartsALook() async throws {
        let helper = try XCTUnwrap(placement.helper)
        placement.attach(browser.view, to: panel)
        let other = NSWindow(contentRect: .zero, styleMask: [.titled], backing: .buffered, defer: true)
        other.isReleasedWhenClosed = false
        for window in [helper, other] {
            NotificationCenter.default.post(name: NSWindow.didChangeOcclusionStateNotification, object: window)
            XCTAssertNil(placement.looking)
        }
        await post(NSWindow.didChangeOcclusionStateNotification)
        XCTAssertNil(placement.looking, "a look starts no other")
        XCTAssertEqual(orders, [true])
    }

    /// A new grant has a new view: it goes where the old one was.
    func testNewGrantsViewTakesTheOldOnesPlace() async throws {
        let old = browser.view
        placement.attach(old, to: panel)
        try await browser.install([BoundaryFixture.other])
        XCTAssertFalse(browser.view === old)
        XCTAssertTrue(browser.view.superview === panel)
        XCTAssertNil(old.superview)
    }

    func testClosedBrowserLeavesNoViewAndNoWindow() {
        let view = browser.view
        placement.attach(view, to: panel)
        browser.host.stop()
        placement.update()
        XCTAssertNil(view.superview)
        XCTAssertEqual(orders, [true, false])
    }

    func testOnlyAWindowTheOwnerCanSeeHasThePage() {
        typealias Sight = BrowserPlacement.Sight
        XCTAssertTrue(Sight().isSeen)
        for hide in [\Sight.isMiniaturized, \.isAppHidden] {
            var sight = Sight()
            sight[keyPath: hide] = true
            XCTAssertFalse(sight.isSeen, "\(hide)")
        }
        for show in [\Sight.isVisible, \.isUncovered] {
            var sight = Sight()
            sight[keyPath: show] = false
            XCTAssertFalse(sight.isSeen, "\(show)")
        }
        // A window that was never shown.
        XCTAssertFalse(BrowserPlacement.sight(of: window).isSeen)
    }

    /// Covered and uncovered again: the owner's text field goes on having the keyboard.
    func testCoveredWindowKeepsTheOwnersFirstResponder() async {
        let field = NSTextView(frame: NSRect(x: 0, y: 0, width: 50, height: 20))
        panel.addSubview(field)
        placement.attach(browser.view, to: panel)
        XCTAssertTrue(window.makeFirstResponder(field))
        for isUncovered in [false, true, false, true] {
            sight.isUncovered = isUncovered
            await post(NSWindow.didChangeOcclusionStateNotification, times: 50)
            XCTAssertTrue(browser.view.window === (isUncovered ? window : placement.helper))
            XCTAssertTrue(window.firstResponder === field)
        }
        XCTAssertEqual(orders, [true], "the helper is ordered in once, not with each move")
    }

    /// The page had the keyboard: it has none out of sight, and gets it back, unless
    /// the owner writes elsewhere by then.
    func testPageGetsTheKeyboardBackWithItsPlace() {
        let field = NSTextView(frame: NSRect(x: 0, y: 0, width: 50, height: 20))
        panel.addSubview(field)
        placement.attach(browser.view, to: panel)
        for isElsewhere in [false, true] {
            XCTAssertTrue(window.makeFirstResponder(browser.view))
            sight.isUncovered = false
            placement.update()
            XCTAssertTrue(window.firstResponder === window)
            if isElsewhere { window.makeFirstResponder(field) }
            sight.isUncovered = true
            placement.update()
            XCTAssertTrue(window.firstResponder === (isElsewhere ? field : browser.view))
        }
    }

    /// A page that made itself the target in the helper window had not the keyboard.
    func testPageTakesNoKeyboardAlongFromTheHelper() {
        placement.attach(browser.view, to: panel)
        sight.isUncovered = false
        placement.update()
        XCTAssertEqual(placement.helper?.makeFirstResponder(browser.view), true)
        sight.isUncovered = true
        placement.update()
        XCTAssertTrue(window.firstResponder === window)
    }

    /// Only the helper is there: a click on the Dock icon opens the main window.
    func testHelperDoesNotCountAsAWindowOnReopen() {
        let helper = SeenHelper()
        XCTAssertEqual(TrayAppDelegate.reopening(hasVisibleWindows: true, windows: [helper]), .openMain)
        XCTAssertEqual(TrayAppDelegate.reopening(hasVisibleWindows: false, windows: [helper]), .activate)
        XCTAssertEqual(TrayAppDelegate.reopening(hasVisibleWindows: true, windows: [window]), .nothing)
        let seen = SeenWindow(contentRect: .zero, styleMask: [.titled], backing: .buffered, defer: true)
        seen.isReleasedWhenClosed = false
        XCTAssertEqual(TrayAppDelegate.reopening(hasVisibleWindows: true, windows: [helper, seen]), .nothing)
    }
}

private final class SeenHelper: BrowserHelperWindow {
    override var isVisible: Bool { true }
}

/// Says it is on the screen and is not.
private final class SeenWindow: NSWindow {
    override var isVisible: Bool { true }
    override var canBecomeMain: Bool { true }
}
