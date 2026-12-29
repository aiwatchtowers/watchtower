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
/// Writers: only this class, one instance per main window. With two main
/// windows open the last one moved wins.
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
    private let isShown: @MainActor (NSWindow) -> Bool
    private let enterFullScreen: @MainActor (NSWindow) -> Void

    private var started = false
    /// Closed, never shown yet, or the app is terminating: nothing is written.
    private var away = false
    private var inFullScreenTransition = false

    init(
        window: NSWindow,
        defaults: UserDefaults = .standard,
        isShown: @escaping @MainActor (NSWindow) -> Bool = { $0.isVisible },
        enterFullScreen: @escaping @MainActor (NSWindow) -> Void = { $0.toggleFullScreen(nil) }
    ) {
        self.window = window
        self.defaults = defaults
        self.isShown = isShown
        self.enterFullScreen = enterFullScreen
    }

    /// Restores the saved placement, then starts saving. Restore comes first
    /// so the frame SwiftUI gave the new window is never written over the
    /// owner's.
    func start() {
        guard !started, let window else { return }
        started = true
        restore(window)

        let center = NotificationCenter.default
        let windowEvents: [(NSNotification.Name, Selector)] = [
            (NSWindow.didMoveNotification, #selector(frameChanged)),
            (NSWindow.didResizeNotification, #selector(frameChanged)),
            (NSWindow.willEnterFullScreenNotification, #selector(fullScreenWillChange)),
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
    }

    /// A window that is not on screen yet (a login launch closes it at once)
    /// gets its frame now and its full screen when it first becomes key.
    private func restore(_ window: NSWindow) {
        if let saved = defaults.string(forKey: Self.frameKey), !window.styleMask.contains(.fullScreen) {
            window.setFrame(from: saved)
        }
        guard isShown(window) else {
            away = true
            return
        }
        away = false
        inFullScreenTransition = false
        if defaults.bool(forKey: Self.fullScreenKey), !window.styleMask.contains(.fullScreen) {
            enterFullScreen(window)
        }
    }

    @objc private func frameChanged() {
        guard let window, !away, !inFullScreenTransition, !window.styleMask.contains(.fullScreen) else { return }
        defaults.set(window.frameDescriptor, forKey: Self.frameKey)
    }

    @objc private func fullScreenWillChange() {
        inFullScreenTransition = true
    }

    @objc private func didEnterFullScreen() {
        inFullScreenTransition = false
        guard !away else { return }
        defaults.set(true, forKey: Self.fullScreenKey)
    }

    @objc private func didExitFullScreen() {
        inFullScreenTransition = false
        guard !away else { return }
        defaults.set(false, forKey: Self.fullScreenKey)
        frameChanged()
    }

    /// The window is closing or the app is terminating.
    @objc func wentAway() {
        away = true
    }

    @objc private func becameKey() {
        guard away, let window else { return }
        restore(window)
    }
}
