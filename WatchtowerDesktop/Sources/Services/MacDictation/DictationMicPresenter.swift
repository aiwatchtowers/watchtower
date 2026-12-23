import AppKit
import ChatUI

/// Puts the app's one mic at the field `DictationMicController` follows, and
/// keeps it there while the field, its ancestors or its window move, and out
/// of the way of the text. In a window the mic is a child panel, so it can
/// stand outside the field; in a popover it is a view above the content,
/// because a click on a panel is a click outside the popover and closes it.
@MainActor
final class DictationMicPresenter {
    enum Host {
        case panel(NSPanel)
        case subview(NSView)
    }

    let controller: DictationMicController
    /// What holds the mic now; nil while it is hidden.
    private(set) var host: Host?

    private let displays: @MainActor () -> DictationMicDisplays
    private let schedule: (@escaping @MainActor () -> Void) -> Void
    private lazy var mic = DictationMicView { [weak self] in self?.micClicked() }
    private var panel: DictationMicPanel?
    private var wasOutside = false
    private var updateIsScheduled = false
    /// The views from the text up to the window's root, and what is observed on them.
    private var followed: [NSView] = []
    private var observers: [any NSObjectProtocol] = []

    /// `schedule` runs its work on the next main-loop turn.
    init(
        controller: DictationMicController,
        displays: @escaping @MainActor () -> DictationMicDisplays = { .live },
        schedule: @escaping (@escaping @MainActor () -> Void) -> Void = { work in DispatchQueue.main.async { work() } }
    ) {
        self.controller = controller
        self.displays = displays
        self.schedule = schedule
    }

    deinit {
        observers.forEach(NotificationCenter.default.removeObserver)
        // The window keeps its child panel, so the panel would stay without this.
        let left = panel
        guard let left else { return }
        MainActor.assumeIsolated { left.detach() }
    }

    func start() {
        controller.onTargetChange = { [weak self] in self?.targetChanged() }
        controller.start()
    }

    /// Every click on the mic comes here.
    private func micClicked() {
        controller.startInTarget()
    }

    // MARK: - Following the field

    private func targetChanged() {
        wasOutside = false
        update()
    }

    /// The notifications come in the middle of AppKit's layout, often many
    /// for one change, so the mic moves once, on the next turn.
    private func scheduleUpdate() {
        guard !updateIsScheduled else { return }
        updateIsScheduled = true
        schedule { [weak self] in
            self?.updateIsScheduled = false
            self?.update()
        }
    }

    private func update() {
        guard let target = controller.target, let text = target.view as? NSTextView, let window = target.anchor.window else {
            stopFollowing()
            return hide()
        }
        follow(text, anchor: target.anchor, in: window)
        let place = DictationMicPlacement.place(
            field(text: text, anchor: target.anchor, in: window), wasOutside: wasOutside
        )
        // No room at all is outside too: the mic returns only once the text is clear of it.
        wasOutside = place?.isOutside ?? true
        guard let place else { return hide() }
        show(at: place.frame, in: window)
    }

    private func field(text: NSTextView, anchor: NSView, in window: NSWindow) -> DictationMicPlacement.Field {
        func onScreen(_ rect: CGRect, of view: NSView) -> CGRect { window.convertToScreen(view.convert(rect, to: nil)) }
        let search = (anchor as? NSSearchField)?.cancelButtonBounds
        let room = (text as? any DictationMicRoom)?.dictationMicRoom ?? 0
        let content = Self.isPopover(window) ? window.contentView : nil
        return .init(
            anchor: onScreen(anchor.bounds, of: anchor),
            // Overlay scrollers lie on the clip view and hide again; the others stand beside it.
            content: (anchor as? NSScrollView).map { onScreen($0.contentView.frame, of: $0) } ?? onScreen(anchor.bounds, of: anchor),
            visible: anchor.isHiddenOrHasHiddenAncestor ? .null : onScreen(anchor.visibleRect, of: anchor),
            // A popover's own frame also holds its arrow.
            window: content.map { onScreen($0.bounds, of: $0) } ?? window.frame,
            displays: displays().rects(for: window.frame, isFullScreen: Self.isInFullScreen(window)),
            room: room,
            clearButton: search.map { onScreen($0, of: anchor) },
            // Text never reaches reserved room, so it is not measured on every key.
            text: room > 0 ? [] : DictationTextRects.rects(of: text)
        )
    }

    /// Observes the text, the window and every view between them that can
    /// move the field or scroll it. SwiftUI may move a field under other
    /// ancestors, so each update compares them.
    private func follow(_ text: NSTextView, anchor: NSView, in window: NSWindow) {
        let first = anchor === text ? text : text.superview
        let views = Array(sequence(first: first ?? anchor, next: \.superview))
        guard !views.elementsEqual(followed, by: ===) else { return }
        stopFollowing()
        followed = views
        for view in views {
            view.postsFrameChangedNotifications = true
            view.postsBoundsChangedNotifications = true
            observe(NSView.frameDidChangeNotification, view)
            observe(NSView.boundsDidChangeNotification, view)
        }
        observe(NSText.didChangeNotification, text)
        // Also posted when the app itself sets the text.
        observe(NSTextView.didChangeSelectionNotification, text)
        observe(NSWindow.didMoveNotification, window)
        observe(NSWindow.didResizeNotification, window)
        observe(NSApplication.didChangeScreenParametersNotification, NSApplication.shared)
        // Any window: a sheet or a popover is over another one.
        observe(NSWindow.didEnterFullScreenNotification, nil)
        observe(NSWindow.didExitFullScreenNotification, nil)
    }

    private func observe(_ name: Notification.Name, _ object: AnyObject?) {
        observers.append(NotificationCenter.default.addObserver(forName: name, object: object, queue: nil) { [weak self] _ in
            // AppKit posts view and window notifications on the main thread.
            MainActor.assumeIsolated { self?.scheduleUpdate() }
        })
    }

    private func stopFollowing() {
        observers.forEach(NotificationCenter.default.removeObserver)
        observers = []
        followed = []
    }

    // MARK: - Showing the mic

    /// By name: AppKit's popover window class is private.
    private static func isPopover(_ window: NSWindow) -> Bool {
        window.className.contains("Popover")
    }

    /// A sheet or a popover over a full-screen window shares its Space, but not its style.
    private static func isInFullScreen(_ window: NSWindow) -> Bool {
        sequence(first: window) { $0.sheetParent ?? $0.parent }.contains { $0.styleMask.contains(.fullScreen) }
    }

    private func show(at frame: CGRect, in window: NSWindow) {
        if Self.isPopover(window), let content = window.contentView, let root = content.superview {
            panel?.detach()
            // Above SwiftUI's hosting view, never in it: it does not support other views inside.
            if mic.superview !== root { root.addSubview(mic, positioned: .above, relativeTo: content) }
            mic.frame = root.convert(window.convertFromScreen(frame), from: nil)
            host = .subview(mic)
        } else {
            let panel = panel ?? DictationMicPanel()
            self.panel = panel
            if mic.superview !== panel.contentView { panel.contentView?.addSubview(mic) }
            panel.setFrame(frame, display: true)
            mic.frame = CGRect(origin: .zero, size: frame.size)
            panel.attach(to: window)
            host = .panel(panel)
        }
    }

    private func hide() {
        guard host != nil else { return }
        host = nil
        mic.removeFromSuperview()
        panel?.detach()
    }
}

extension DictationMicDisplays {
    @MainActor static var live: Self {
        .init(
            all: NSScreen.screens.map { .init(frame: $0.frame, usable: $0.visibleFrame) },
            haveSeparateSpaces: NSScreen.screensHaveSeparateSpaces
        )
    }
}

/// The mic's window beside a field. It never becomes key: a click on it
/// leaves the keyboard, and so the dictation, in the field.
private final class DictationMicPanel: NSPanel {
    init() {
        super.init(contentRect: .zero, styleMask: [.borderless, .nonactivatingPanel], backing: .buffered, defer: false)
        isOpaque = false
        backgroundColor = .clear
        hasShadow = false
        isReleasedWhenClosed = false
        hidesOnDeactivate = false
        animationBehavior = .none
    }

    override var canBecomeKey: Bool { false }
    override var canBecomeMain: Bool { false }

    /// AppKit shows a child with its parent, moves it along and hides it with it.
    func attach(to window: NSWindow) {
        guard parent !== window else { return }
        detach()
        appearanceSource = window
        level = window.level
        window.addChildWindow(self, ordered: .above)
    }

    func detach() {
        guard let parent else { return }
        parent.removeChildWindow(self)
        orderOut(nil)
    }
}
