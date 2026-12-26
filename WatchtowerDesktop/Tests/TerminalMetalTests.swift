import AppKit
import SwiftTerm
import XCTest
@testable import WatchtowerDesktop

/// The embedded terminal draws with SwiftTerm's Metal renderer from its first
/// window on, and keeps drawing with Core Graphics where Metal cannot start
/// (board #2102). The assertions hold on a machine without Metal too (a CI
/// VM): there the fallback is what runs.
@MainActor
final class TerminalMetalTests: XCTestCase {
    private var dark: NSAppearance { get throws { try XCTUnwrap(NSAppearance(named: .darkAqua)) } }
    private var light: NSAppearance { get throws { try XCTUnwrap(NSAppearance(named: .aqua)) } }

    override func setUp() async throws {
        PalettedTerminalView.metalUnavailable = false
    }

    override func tearDown() async throws {
        PalettedTerminalView.metalUnavailable = false
        PalettedTerminalView.startMetal = { try $0.setUseMetal(true) }
        PalettedTerminalView.redrawMetal = PalettedTerminalView.redrawMetalSurface
        PalettedTerminalView.isInLiveResize = { $0.inLiveResize }
    }

    private func window() -> NSWindow {
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 400, height: 300),
                              styleMask: [.titled], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        addTeardownBlock { window.close() }
        return window
    }

    /// Runs what is already queued on the main queue (FIFO), no waiting on time.
    private func drainMainQueue() {
        let drained = expectation(description: "main queue drained")
        DispatchQueue.main.async { drained.fulfill() }
        wait(for: [drained], timeout: 5)
    }

    private func terminal() -> PalettedTerminalView {
        PalettedTerminalView(frame: NSRect(x: 0, y: 0, width: 400, height: 300))
    }

    /// In a window the terminal is on Metal, or — Metal failed to start —
    /// on Core Graphics with the failure remembered; never both, never neither.
    func testInAWindowTheTerminalIsOnMetalOrRemembersWhyNot() {
        let view = terminal()
        XCTAssertFalse(view.isUsingMetalRenderer, "no layer to bind before a window")
        window().contentView?.addSubview(view)
        XCTAssertNotEqual(view.isUsingMetalRenderer, PalettedTerminalView.metalUnavailable)
    }

    /// A failure to start leaves Core Graphics drawing, and no later terminal
    /// tries Metal again this run.
    func testAFailedStartFallsBackAndIsNotRetried() {
        var attempts = 0
        PalettedTerminalView.startMetal = { _ in
            attempts += 1
            throw MetalError.deviceUnavailable
        }
        let first = terminal()
        window().contentView?.addSubview(first)
        XCTAssertFalse(first.isUsingMetalRenderer)
        XCTAssertTrue(PalettedTerminalView.metalUnavailable)

        let second = terminal()
        window().contentView?.addSubview(second)
        XCTAssertFalse(second.isUsingMetalRenderer)
        XCTAssertEqual(attempts, 1)
    }

    /// A session switched away (its view leaves the window) keeps its
    /// renderer — starting one again would cost every switch — and output
    /// fed while away is in the grid when it returns.
    func testLeavingTheWindowKeepsTheRendererAndTheText() throws {
        let view = terminal()
        let host = window()
        host.contentView?.addSubview(view)
        try XCTSkipUnless(view.isUsingMetalRenderer, "Metal does not start on this machine")
        let metal = try XCTUnwrap(view.subviews.first(where: PalettedTerminalView.isMetalSurface))
        view.removeFromSuperview()
        XCTAssertTrue(view.isUsingMetalRenderer)

        view.feed(byteArray: Array("moved".utf8)[...])
        host.contentView?.addSubview(view)
        XCTAssertTrue(view.isUsingMetalRenderer)
        XCTAssertEqual(view.subviews.filter(PalettedTerminalView.isMetalSurface).count, 1)
        XCTAssertTrue(view.subviews.first(where: PalettedTerminalView.isMetalSurface) === metal, "the same renderer, not a rebuilt one")
        XCTAssertEqual(view.rowText(0), "moved")
    }

    /// The Metal view sits under every other subview (SwiftTerm's progress
    /// bar included), so an opaque Metal layer hides none of them.
    func testTheMetalViewIsUnderEveryOverlay() throws {
        let view = terminal()
        view.appearance = try light
        window().contentView?.addSubview(view)
        try XCTSkipUnless(view.isUsingMetalRenderer, "Metal does not start on this machine")
        XCTAssertTrue(view.subviews.first.map(PalettedTerminalView.isMetalSurface) == true, "\(view.subviews.map { type(of: $0) })")
        XCTAssertEqual(view.subviews.filter(PalettedTerminalView.isMetalSurface).count, 1)
    }

    func testClickOnMetalCellsAfterSelectingTextFocusesTerminal() throws {
        let host = window()
        let content = try XCTUnwrap(host.contentView)
        let view = terminal()
        content.addSubview(view)
        // Exercise the same hit target on runners without a GPU.
        if !view.isUsingMetalRenderer {
            view.addSubview(FakeMetalSurface(frame: view.bounds))
        }
        let text = NSTextView(frame: NSRect(x: 300, y: 0, width: 100, height: 100))
        text.isEditable = false
        text.string = "Passage"
        content.addSubview(text)
        XCTAssertTrue(host.makeFirstResponder(text))
        text.selectAll(nil)
        XCTAssertEqual(text.selectedRange(), NSRange(location: 0, length: 7))

        let point = NSPoint(x: 120, y: 100)
        let hit = try XCTUnwrap(content.hitTest(point))
        XCTAssertTrue(hit === view)
        let click = try XCTUnwrap(NSEvent.mouseEvent(with: .leftMouseDown, location: point, modifierFlags: [],
                                                     timestamp: 0, windowNumber: host.windowNumber, context: nil,
                                                     eventNumber: 1, clickCount: 1, pressure: 1))
        // A window that has never been ordered in does not dispatch mouse
        // events via sendEvent. Deliver the press to its actual hit target.
        hit.mouseDown(with: click)
        XCTAssertTrue(host.firstResponder === view)
    }

    /// Any Metal view SwiftTerm adds later (a window rebind, GPU recovery)
    /// goes under the overlays too, whatever position it was added at.
    func testALaterMetalViewIsPutUnderTheOverlays() {
        let view = terminal()
        let overlay = NSView()
        view.addSubview(overlay)
        let metal = FakeMetalSurface(frame: view.bounds)
        view.addSubview(metal, positioned: .above, relativeTo: overlay)
        drainMainQueue()
        XCTAssertTrue(view.subviews.first.map(PalettedTerminalView.isMetalSurface) == true, "\(view.subviews.map { type(of: $0) })")
        XCTAssertGreaterThan(view.subviews.firstIndex(of: overlay) ?? -1, view.subviews.firstIndex(of: metal) ?? Int.max)
    }

    /// Metal clears the terminal's layer; the host's margin still shows the
    /// terminal background — opaque under light, see-through under dark.
    func testTheHostMarginKeepsTheTerminalBackgroundUnderMetal() throws {
        let session = HostedTerminalSession(client: SessionHostClient(
            socketPath: "/tmp/wt-test.sock", cliPath: { nil }, makeTransport: { _ in FakeSessionHostTransport() }
        ))
        let container = TerminalContainerView(frame: NSRect(x: 0, y: 0, width: 400, height: 300))
        window().contentView?.addSubview(container)
        TerminalHostAttachment.attach(session.view, to: container)
        defer { session.detach() }

        session.view.appearance = try light
        XCTAssertEqual(container.layer?.backgroundColor, TerminalPalette.background.cgColor)
        session.view.appearance = try dark
        XCTAssertEqual(container.layer?.backgroundColor?.alpha, 0)
    }

    /// A window a test can make key without activating the app.
    private final class KeyWindow: NSWindow {
        override var isKeyWindow: Bool { true }
    }

    private func keyWindow() -> NSWindow {
        let window = KeyWindow(contentRect: NSRect(x: 0, y: 0, width: 400, height: 300),
                               styleMask: [.titled], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        addTeardownBlock { window.close() }
        return window
    }

    /// A terminal that comes back into a window where the keyboard is
    /// elsewhere does not keep the focus it had when it left: under Metal
    /// the cursor is drawn from that flag (board #2126).
    func testATerminalBackInItsWindowTakesItsFocusFromTheWindow() throws {
        let host = keyWindow()
        let view = terminal()
        host.contentView?.addSubview(view)
        XCTAssertTrue(host.makeFirstResponder(view))
        XCTAssertTrue(view.hasFocus)

        view.removeFromSuperview()
        host.contentView?.addSubview(view)
        XCTAssertFalse(host.firstResponder === view)
        XCTAssertFalse(view.hasFocus, "focus kept from before it left the window")
    }

    /// A key or visibility change of its own window redraws the Metal view
    /// at once (the cursor is drawn in the frame); another window's change
    /// does not, nor its window's after the view left it.
    func testItsWindowsKeyChangeRedrawsTheMetalFrame() throws {
        let host = keyWindow()
        let view = terminal()
        host.contentView?.addSubview(view)
        try XCTSkipUnless(view.isUsingMetalRenderer, "Metal does not start on this machine")
        let metal = try XCTUnwrap(view.subviews.first(where: PalettedTerminalView.isMetalSurface))
        var redrawn: [NSView] = []
        PalettedTerminalView.redrawMetal = { redrawn.append($0) }
        let center = NotificationCenter.default

        for name in [NSWindow.didBecomeKeyNotification, NSWindow.didResignKeyNotification,
                     NSWindow.didChangeOcclusionStateNotification] {
            redrawn = []
            center.post(name: name, object: window())
            XCTAssertTrue(redrawn.isEmpty, "\(name.rawValue) of another window")
            center.post(name: name, object: host)
            XCTAssertEqual(redrawn.count, 1, name.rawValue)
            XCTAssertTrue(redrawn.first === metal, name.rawValue)
        }

        view.removeFromSuperview()
        redrawn = []
        center.post(name: NSWindow.didBecomeKeyNotification, object: host)
        XCTAssertTrue(redrawn.isEmpty, "still observing the window it left")
    }

    /// The holder removes its observers when it goes: a terminal freed
    /// while still in a window leaves none behind.
    func testNotificationObserversAreRemovedWithTheirHolder() {
        let name = Notification.Name("TerminalMetalTests.probe")
        var fired = 0
        var holder: NotificationObservers? = NotificationObservers([
            NotificationCenter.default.addObserver(forName: name, object: nil, queue: nil) { _ in fired += 1 }
        ])
        NotificationCenter.default.post(name: name, object: nil)
        XCTAssertEqual(fired, 1)
        XCTAssertNotNil(holder)
        holder = nil
        NotificationCenter.default.post(name: name, object: nil)
        XCTAssertEqual(fired, 1)
    }

    // MARK: Owed Metal frame (#2554)

    /// Every redraw of `view`'s own Metal views through the seam (the seam
    /// is process-wide), with the Metal view's bounds at that moment.
    private func recordRedraws(of view: NSView) -> () -> [NSRect] {
        var bounds: [NSRect] = []
        PalettedTerminalView.redrawMetal = { [weak view] metal in
            if let view, metal.superview === view { bounds.append(metal.bounds) }
        }
        return { bounds }
    }

    private func metalTerminalInAWindow() throws -> PalettedTerminalView {
        let view = terminal()
        window().contentView?.addSubview(view)
        try XCTSkipUnless(view.isUsingMetalRenderer, "Metal does not start on this machine")
        return view
    }

    /// A terminal shrunk to nothing and laid out again asks for a frame at
    /// its new size: SwiftTerm's own request alone leaves it blank.
    func testRedrawAfterEmptyToSizedFrame() throws {
        let view = try metalTerminalInAWindow()
        view.setFrameSize(.zero)
        drainMainQueue()
        let redraws = recordRedraws(of: view)
        view.setFrameSize(NSSize(width: 400, height: 300))
        drainMainQueue()
        XCTAssertTrue(redraws().contains { !$0.isEmpty }, "\(redraws())")
    }

    /// A stopped session's text is replayed before any window; its host's
    /// container is still 0×0 when the terminal goes in. Once the container
    /// is laid out, a frame with the text is drawn at a real size.
    func testReplayedTextDrawsOnceLaidOut() throws {
        let view = terminal()
        view.feed(byteArray: Array("replayed".utf8)[...])
        let container = TerminalContainerView(frame: .zero)
        let host = window()
        host.contentView?.addSubview(container)
        TerminalHostAttachment.attach(view, to: container)
        try XCTSkipUnless(view.isUsingMetalRenderer, "Metal does not start on this machine")
        let metal = try XCTUnwrap(view.subviews.first(where: PalettedTerminalView.isMetalSurface))
        drainMainQueue()
        let before = metal.bounds
        let redraws = recordRedraws(of: view)
        container.setFrameSize(NSSize(width: 600, height: 450))
        drainMainQueue()
        let inset = TerminalHostAttachment.contentFrame(in: container.bounds)
        XCTAssertEqual(view.frame, inset)
        XCTAssertFalse(inset.isEmpty)
        XCTAssertEqual(metal.bounds.size, inset.size, "the Metal view follows the laid-out terminal")
        XCTAssertNotEqual(metal.bounds, before, "laid out at a new size")
        XCTAssertTrue(redraws().contains(metal.bounds), "a frame at the laid-out size: \(redraws())")
        XCTAssertEqual(view.rowText(0), "replayed")
    }

    /// The same replay where the terminal already has exactly the size its
    /// host later gives it: its attach-time frame was drawn while the host
    /// was 0×0, and laying the host out changes no size — a frame is still
    /// asked for, at the final bounds.
    func testReplayedTextAtTheHostsSizeDrawsOnceLaidOut() throws {
        let hostSize = NSSize(width: 600, height: 450)
        let inset = TerminalHostAttachment.contentFrame(in: NSRect(origin: .zero, size: hostSize))
        let view = PalettedTerminalView(frame: inset)
        view.feed(byteArray: Array("replayed".utf8)[...])
        let container = TerminalContainerView(frame: .zero)
        window().contentView?.addSubview(container)
        TerminalHostAttachment.attach(view, to: container)
        try XCTSkipUnless(view.isUsingMetalRenderer, "Metal does not start on this machine")
        let metal = try XCTUnwrap(view.subviews.first(where: PalettedTerminalView.isMetalSurface))
        drainMainQueue()
        XCTAssertFalse(view.metalFrameOwed, "the attach-time frame was paid")
        let redraws = recordRedraws(of: view)
        container.setFrameSize(hostSize)
        drainMainQueue()
        XCTAssertEqual(view.frame, inset, "laid out at the size it had")
        XCTAssertFalse(metal.bounds.isEmpty)
        XCTAssertTrue(redraws().contains(metal.bounds), "a frame at the final bounds: \(redraws())")
    }

    /// A redraw asked for while the view has no size is kept, not dropped,
    /// and paid on its first size.
    func testRedrawWhileEmptyIsOwedNotDropped() throws {
        let view = try metalTerminalInAWindow()
        view.setFrameSize(.zero)
        drainMainQueue()
        let redraws = recordRedraws(of: view)
        view.syncFocusWithWindow()
        XCTAssertTrue(view.metalFrameOwed)
        XCTAssertTrue(redraws().isEmpty, "an empty view draws nothing")
        view.setFrameSize(NSSize(width: 400, height: 300))
        XCTAssertFalse(view.metalFrameOwed)
        drainMainQueue()
        XCTAssertFalse(redraws().isEmpty)
        XCTAssertTrue(redraws().allSatisfy { !$0.isEmpty }, "\(redraws())")
    }

    /// One owed frame is paid once: now and on the next main-queue turn,
    /// and a later resize between real sizes pays nothing more through us.
    func testOwedFrameClearedAfterPaying() throws {
        let view = try metalTerminalInAWindow()
        view.setFrameSize(.zero)
        drainMainQueue()
        let redraws = recordRedraws(of: view)
        view.requestMetalFrame()
        XCTAssertTrue(view.metalFrameOwed)
        view.setFrameSize(NSSize(width: 400, height: 300))
        drainMainQueue()
        XCTAssertFalse(view.metalFrameOwed)
        XCTAssertEqual(redraws().count, 2, "now and on the next turn")
        view.setFrameSize(NSSize(width: 400, height: 300))
        drainMainQueue()
        XCTAssertEqual(redraws().count, 2, "paid already")
    }

    /// The next-turn half of a frame finds the view emptied meanwhile: it
    /// owes the frame again rather than drawing into nothing.
    func testNextTurnRedrawOfAnEmptiedViewIsOwedAgain() throws {
        let view = try metalTerminalInAWindow()
        drainMainQueue()
        let redraws = recordRedraws(of: view)
        view.requestMetalFrame()
        XCTAssertEqual(redraws().count, 1)
        view.setFrameSize(.zero)
        drainMainQueue()
        XCTAssertEqual(redraws().count, 1, "nothing drawn at zero size")
        XCTAssertTrue(view.metalFrameOwed)
    }

    /// A live window resize is left to SwiftTerm's own coalesced redraws:
    /// its steps ask for no frame of ours, its end asks for one.
    func testLiveResizeAsksForOneFrameAtItsEnd() throws {
        let view = try metalTerminalInAWindow()
        drainMainQueue()
        let redraws = recordRedraws(of: view)
        PalettedTerminalView.isInLiveResize = { _ in true }
        for width in stride(from: 410, through: 450, by: 10) {
            view.setFrameSize(NSSize(width: CGFloat(width), height: 300))
        }
        XCTAssertTrue(redraws().isEmpty, "\(redraws())")
        PalettedTerminalView.isInLiveResize = { _ in false }
        view.viewDidEndLiveResize()
        let metal = try XCTUnwrap(view.subviews.first(where: PalettedTerminalView.isMetalSurface))
        XCTAssertEqual(metal.bounds.size, NSSize(width: 450, height: 300))
        XCTAssertEqual(redraws(), [metal.bounds], "one frame now, at the final size")
    }

    /// An app unhide (a terminal opened while the app was hidden) and a
    /// backing scale change each ask for a frame.
    func testUnhideAndBackingChangeRedraw() throws {
        let view = try metalTerminalInAWindow()
        drainMainQueue()
        let redraws = recordRedraws(of: view)
        NotificationCenter.default.post(name: NSApplication.didUnhideNotification, object: NSApp)
        XCTAssertEqual(redraws().count, 1, "app unhide")
        view.viewDidChangeBackingProperties()
        XCTAssertEqual(redraws().count, 2, "backing change")
        XCTAssertTrue(redraws().allSatisfy { !$0.isEmpty }, "\(redraws())")

        view.removeFromSuperview()
        drainMainQueue()
        let afterLeaving = redraws().count
        NotificationCenter.default.post(name: NSApplication.didUnhideNotification, object: NSApp)
        XCTAssertEqual(redraws().count, afterLeaving, "still observing after leaving the window")
    }

    /// Switching sessions quickly: SwiftUI empties a laid-out container for
    /// a moment and sizes it again; the terminal is never set to zero.
    func testQuickSwitchNeverZeroesFrame() throws {
        let view = terminal()
        let container = TerminalContainerView(frame: NSRect(x: 0, y: 0, width: 400, height: 300))
        window().contentView?.addSubview(container)
        TerminalHostAttachment.attach(view, to: container)
        try XCTSkipUnless(view.isUsingMetalRenderer, "Metal does not start on this machine")
        let laidOut = view.frame
        XCTAssertFalse(laidOut.isEmpty)
        let redraws = recordRedraws(of: view)

        container.setFrameSize(.zero)
        XCTAssertEqual(view.frame, laidOut, "an empty container leaves the frame as it was")
        container.setFrameSize(NSSize(width: 500, height: 350))
        XCTAssertEqual(view.frame, TerminalHostAttachment.contentFrame(in: container.bounds))
        drainMainQueue()
        XCTAssertTrue(redraws().allSatisfy { !$0.isEmpty }, "\(redraws())")
        XCTAssertFalse(view.metalFrameOwed)
    }

    /// Outside Metal the margin is the layer's colour as before; a clear
    /// layer of a terminal gives the terminal's own background.
    func testMarginColorReadsTheLayerUnlessItIsClear() throws {
        let view = terminal()
        view.appearance = try light
        let red = NSColor.red.cgColor
        XCTAssertEqual(PalettedTerminalView.marginColor(layerColor: red, of: view), red)
        XCTAssertEqual(PalettedTerminalView.marginColor(layerColor: NSColor.clear.cgColor, of: view),
                       TerminalPalette.background.cgColor)
        let plain = NSView()
        XCTAssertEqual(PalettedTerminalView.marginColor(layerColor: NSColor.clear.cgColor, of: plain),
                       NSColor.clear.cgColor)
    }
}
