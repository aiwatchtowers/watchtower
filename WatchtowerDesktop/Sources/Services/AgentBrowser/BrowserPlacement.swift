import AppKit
import WebKit

/// The window of the pages nobody looks at. It is on the screen, for WebKit stops a
/// page without such a window, but transparent, behind all others and out of reach of
/// the mouse and the keyboard.
///
/// To macOS it is covered, so its pages run only with WebKit's switch for that off
/// (`BrowserWebView.stopsWhenCovered`). Where macOS puts it does not matter, and nobody
/// puts it back: a window far off every screen is not possible, macOS keeps a strip of
/// it on one.
class BrowserHelperWindow: NSWindow {
    init() {
        super.init(
            contentRect: NSRect(origin: NSScreen.main?.visibleFrame.origin ?? .zero, size: BrowserPlacement.hiddenSize),
            styleMask: [.titled], backing: .buffered, defer: false
        )
        isReleasedWhenClosed = false
        canHide = false
        hasShadow = false
        ignoresMouseEvents = true
        isExcludedFromWindowsMenu = true
        isRestorable = false
        animationBehavior = .none
        collectionBehavior = [.transient, .ignoresCycle]
        title = ""
        alphaValue = 0
    }

    override var canBecomeKey: Bool { false }
    override var canBecomeMain: Bool { false }

    // Whoever closes or minimises every window of the app does not mean this one: its
    // pages would sleep from then on. It goes with the last browser.
    override func close() {}
    override func miniaturize(_: Any?) {}
}

/// Where the page of a browser is: in its panel while that can be seen, otherwise in
/// the helper window, one for all. It is always the same view, so nothing is loaded
/// again.
///
/// A panel that went out of sight without being told to let go (its window is closed,
/// minimised, wholly covered or in another Space, the app is hidden, the display
/// sleeps) lends its page to the helper window and gets it back, with the keyboard if
/// the page had it. An app that is only inactive keeps the page: the owner may look at
/// it on another screen.
@MainActor
final class BrowserPlacement {
    static let shared = BrowserPlacement()

    static let hiddenSize = NSSize(width: 1280, height: 800)

    private struct Place {
        weak var view: WKWebView?
        weak var container: NSView?
        /// The page had the keyboard of the panel's window when it left.
        var hadKeyboard = false
    }

    /// What tells whether the owner can see a window.
    struct Sight: Equatable {
        var isVisible = true
        var isMiniaturized = false
        var isAppHidden = false
        /// Some of it is on a screen, under no other window.
        var isUncovered = true

        var isSeen: Bool { isVisible && !isMiniaturized && !isAppHidden && isUncovered }
    }

    /// The pages that have a panel.
    private var places: [Place] = []
    private(set) var helper: BrowserHelperWindow?
    private var isHelperShown = false
    private let sight: @MainActor (NSWindow) -> Sight
    private let hasWindowServer: () -> Bool
    private let order: @MainActor (BrowserHelperWindow, Bool) -> Void
    private let clock: any Clock<Duration>
    private var observers: [NSObjectProtocol] = []
    /// The look to come, if any.
    private(set) var looking: Task<Void, Never>?

    /// How soon the windows are looked at after macOS told of a change, however many
    /// it tells of.
    static let pause: Duration = .milliseconds(250)

    init(
        sight: @escaping @MainActor (NSWindow) -> Sight = { BrowserPlacement.sight(of: $0) },
        order: @escaping @MainActor (BrowserHelperWindow, Bool) -> Void = { $1 ? $0.orderBack(nil) : $0.orderOut(nil) },
        clock: any Clock<Duration> = ContinuousClock(),
        hasWindowServer: @escaping () -> Bool = { CGSessionCopyCurrentDictionary() != nil }
    ) {
        (self.sight, self.order, self.clock) = (sight, order, clock)
        self.hasWindowServer = hasWindowServer
    }

    nonisolated deinit { observers.forEach(NotificationCenter.default.removeObserver) }

    static func sight(of window: NSWindow) -> Sight {
        Sight(
            isVisible: window.isVisible,
            isMiniaturized: window.isMiniaturized,
            isAppHidden: NSApp?.isHidden ?? false,
            isUncovered: window.occlusionState.contains(.visible)
        )
    }

    /// Puts `view` into `container`, or out of sight with nil. A container that is in
    /// no window yet gets it with the next call.
    func attach(_ view: WKWebView, to container: NSView?) {
        places.removeAll { $0.view == nil || $0.view === view }
        if let container {
            places.append(Place(view: view, container: container))
            watch()
        }
        put(view, in: container)
    }

    /// The panel `view` belongs to, also while it is out of sight.
    func container(of view: WKWebView) -> NSView? { places.first { $0.view === view }?.container }

    /// The view is over.
    func release(_ view: WKWebView) {
        places.removeAll { $0.view == nil || $0.view === view }
        view.removeFromSuperview()
        tidy()
    }

    /// Looks again at which panels can be seen.
    func update() {
        for place in places { if let view = place.view { put(view, in: place.container) } }
    }

    private func put(_ view: WKWebView, in container: NSView?) {
        var target: NSView?
        if let container, let window = container.window, sight(window).isSeen { target = container }
        let isShown = target != nil
        if target == nil, hasWindowServer() { target = openHelper() }
        guard view.superview !== target else { return }
        // The window the page leaves must not go on sending it what is typed.
        let index = places.firstIndex { $0.view === view }
        if let window = view.window, let focused = window.firstResponder as? NSView, focused.isDescendant(of: view) {
            window.makeFirstResponder(nil)
            if let index, window !== helper { places[index].hadKeyboard = true }
        }
        guard let target else { return view.removeFromSuperview() }
        let size = view.frame.size
        target.addSubview(view)
        view.autoresizingMask = isShown ? [.width, .height] : []
        let hidden = size.width > 1 && size.height > 1 ? size : Self.hiddenSize
        view.frame = isShown ? target.bounds : NSRect(origin: .zero, size: hidden)
        if isShown, let index, places[index].hadKeyboard {
            places[index].hadKeyboard = false
            // Unless the owner writes elsewhere by now.
            if let window = target.window, window.firstResponder === window { window.makeFirstResponder(view) }
        }
    }

    private func openHelper() -> NSView? {
        let window = helper ?? BrowserHelperWindow()
        helper = window
        if !isHelperShown {
            isHelperShown = true
            order(window, true)
        }
        return window.contentView
    }

    /// The helper window goes with the last browser, not each time a page is back in
    /// its panel.
    private func tidy() {
        guard let helper, isHelperShown, places.isEmpty, helper.contentView?.subviews.isEmpty ?? true else { return }
        isHelperShown = false
        order(helper, false)
    }

    /// Ends once the windows were looked at after the last change, for tests.
    func looked() async { await looking?.value }

    /// Only a panel's window, or the app (nil), counts. The helper's own changes do not:
    /// we make them, so one could bring the next.
    private func changed(_ window: ObjectIdentifier?) {
        guard looking == nil else { return }
        if let window, !places.contains(where: { $0.container?.window.map(ObjectIdentifier.init) == window }) { return }
        looking = Task { [weak self, clock] in
            try? await clock.sleep(for: Self.pause)
            self?.looking = nil
            self?.update()
        }
    }

    private func watch() {
        guard observers.isEmpty else { return }
        observers = [
            NSWindow.didMiniaturizeNotification, NSWindow.didDeminiaturizeNotification, NSWindow.willCloseNotification,
            // Also another Space, a display that sleeps or is gone, a closed lid.
            NSWindow.didChangeOcclusionStateNotification,
            NSApplication.didHideNotification, NSApplication.didUnhideNotification
        ].map { name in
            NotificationCenter.default.addObserver(forName: name, object: nil, queue: .main) { [weak self] note in
                let window = (note.object as? NSWindow).map(ObjectIdentifier.init)
                MainActor.assumeIsolated { self?.changed(window) }
            }
        }
    }
}
