import AppKit

/// Remembers where the main window was, how big, and whether it was full
/// screen, and puts all three back on the next launch (an update's relaunch
/// included) and on a reopen from the tray.
///
/// AppKit's frame autosave cannot be relied on here: SwiftUI's scene layer
/// owns the window's autosave name (an install's preferences held no frame at
/// all under `TrayAppDelegate.mainWindowAutosaveName`), and nothing in AppKit
/// stores the full-screen state outside system window restoration, which is
/// off when the owner quits. So the app keeps both itself, in its own keys.
///
/// Writers: only this class, one instance per main window. Frame and full
/// screen are one snapshot: a saved frame also clears the full-screen flag,
/// so with two main windows the last one changed wins both. A main window
/// opened beside another (New Window) is not restored: it would land on the
/// first one.
///
/// Full screen is entered only for a window on screen in a regular app: a
/// login launch runs as an accessory and closes its window at once.
///
/// What is never written:
/// - a frame while the window is full screen or between a `will…` and a
///   `did…` full-screen notification: that frame is the screen's;
/// - anything after the window began to close or the app began to terminate,
///   until the window is key again: closing a full-screen window leaves full
///   screen, and that exit is not the owner's choice.
///
/// A quit or a crash between two writes loses only the change after the last
/// write. A full-screen entry that fails posts no `did…` notification, so
/// frame writes stay paused until the next full-screen change or reopen.
@MainActor
final class MainWindowPlacement: NSObject {
    static let frameKey = "mainWindow.frame"
    static let fullScreenKey = "mainWindow.fullScreen"

    private(set) weak var window: NSWindow?
    private let defaults: UserDefaults
    private let center: NotificationCenter
    private let isShown: @MainActor (NSWindow) -> Bool
    private let hasSibling: @MainActor (NSWindow) -> Bool
    private let enterFullScreen: @MainActor (NSWindow) -> Void

    private(set) var started = false
    /// Closed, never shown yet, or the app is terminating: nothing is written.
    private var away = false
    private var inFullScreenTransition = false
    /// The windowed frame a full-screen entry started from.
    private var frameBeforeFullScreen: String?

    init(
        window: NSWindow,
        defaults: UserDefaults = .standard,
        center: NotificationCenter = .default,
        isShown: @escaping @MainActor (NSWindow) -> Bool = {
            MainWindowPlacement.isOnScreen(visible: $0.isVisible, policy: NSApp?.activationPolicy())
        },
        hasSibling: @escaping @MainActor (NSWindow) -> Bool = { window in
            MainWindowPlacement.hasSibling(window, among: NSApp?.windows ?? [])
        },
        enterFullScreen: @escaping @MainActor (NSWindow) -> Void = { $0.toggleFullScreen(nil) }
    ) {
        self.window = window
        self.defaults = defaults
        self.center = center
        self.isShown = isShown
        self.hasSibling = hasSibling
        self.enterFullScreen = enterFullScreen
    }

    /// On screen for the owner: visible, in an app that is not tray-only.
    nonisolated static func isOnScreen(visible: Bool, policy: NSApplication.ActivationPolicy?) -> Bool {
        visible && policy == .regular
    }

    /// Another main window the owner has open, minimised ones included.
    static func hasSibling(_ window: NSWindow, among windows: [NSWindow]) -> Bool {
        windows.contains {
            $0 !== window && ($0.isVisible || $0.isMiniaturized) && TrayAppDelegate.isMainWindow($0)
        }
    }

    /// Restores the saved placement, then starts saving. The observers are
    /// in place before the restore, so a full-screen entry it starts is seen
    /// from its first notification; `away` keeps the frame SwiftUI gave the
    /// new window, and the restore's own move, from being written.
    func start() {
        guard !started, let window else { return }
        started = true
        away = true

        let windowEvents: [(NSNotification.Name, Selector)] = [
            (NSWindow.didMoveNotification, #selector(frameChanged)),
            (NSWindow.didResizeNotification, #selector(frameChanged)),
            (NSWindow.willEnterFullScreenNotification, #selector(fullScreenWillEnter)),
            (NSWindow.willExitFullScreenNotification, #selector(fullScreenWillChange)),
            (NSWindow.didEnterFullScreenNotification, #selector(didEnterFullScreen)),
            (NSWindow.didExitFullScreenNotification, #selector(didExitFullScreen)),
            (NSWindow.willCloseNotification, #selector(wentAway)),
            (NSWindow.didBecomeKeyNotification, #selector(becameKey))
        ]
        for (name, selector) in windowEvents {
            center.addObserver(self, selector: selector, name: name, object: window)
        }
        center.addObserver(
            self, selector: #selector(wentAway), name: NSApplication.willTerminateNotification, object: nil
        )
        restore(window)
    }

    /// A window that is not on screen yet (a login launch closes it at once)
    /// gets its frame now and its full screen when it first becomes key.
    private func restore(_ window: NSWindow) {
        let restores = !hasSibling(window) && !window.styleMask.contains(.fullScreen)
        if restores, let saved = defaults.string(forKey: Self.frameKey) {
            window.setFrame(from: saved)
        }
        guard isShown(window) else {
            away = true
            return
        }
        away = false
        inFullScreenTransition = false
        if restores, defaults.bool(forKey: Self.fullScreenKey) {
            enterFullScreen(window)
        }
    }

    @objc private func frameChanged() {
        guard let window, !away, !inFullScreenTransition, !window.styleMask.contains(.fullScreen) else { return }
        defaults.set(window.frameDescriptor, forKey: Self.frameKey)
        defaults.set(false, forKey: Self.fullScreenKey)
    }

    @objc private func fullScreenWillChange() {
        inFullScreenTransition = true
    }

    @objc private func fullScreenWillEnter() {
        inFullScreenTransition = true
        frameBeforeFullScreen = window?.frameDescriptor
    }

    /// Writes this window's own windowed frame with the flag, so the flag
    /// never pairs with another window's frame.
    @objc private func didEnterFullScreen() {
        inFullScreenTransition = false
        guard !away else { return }
        if let frame = frameBeforeFullScreen {
            defaults.set(frame, forKey: Self.frameKey)
        }
        defaults.set(true, forKey: Self.fullScreenKey)
    }

    @objc private func didExitFullScreen() {
        inFullScreenTransition = false
        frameChanged()
    }

    /// The window is closing or the app is terminating.
    @objc private func wentAway() {
        away = true
    }

    @objc private func becameKey() {
        guard away, let window else { return }
        restore(window)
    }
}
