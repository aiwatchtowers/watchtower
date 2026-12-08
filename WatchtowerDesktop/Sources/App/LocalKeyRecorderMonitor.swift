import AppKit
import WatchtowerCore

/// The local key monitor behind a key recorder (a card's Keys row, the
/// Settings leader row) — local, so no Accessibility permission. It takes
/// only the key presses of the recorder's own window; a key press in any
/// other window, or that window resigning key, ends the recording and the
/// event goes on. While it runs the global hotkeys are suspended
/// (`LeaderHotKeyController.beginRecording`), so the leader or ⌃⌥D reach
/// the recorder (and can be refused) instead of opening anything.
@MainActor
final class LocalKeyRecorderMonitor {
    /// A key press in the recorder's window.
    var onKey: (NSEvent) -> Void = { _ in }
    /// The recording was ended from outside (another window, the window resigned key).
    var onInterrupt: () -> Void = {}

    private(set) var isRunning = false
    private var windowNumber = 0
    private var monitor: Any?
    private var resignObserver: NSObjectProtocol?
    private weak var keys: LeaderHotKeyController?

    /// Starts on `window` (the key window when the recorder's button was pressed).
    func start(window: NSWindow?, keys: LeaderHotKeyController?) {
        stop()
        begin(windowNumber: window?.windowNumber ?? 0, keys: keys)
        monitor = NSEvent.addLocalMonitorForEvents(matching: .keyDown) { [weak self] event in
            guard let self else { return event }
            return handle(event) ? nil : event
        }
        if let window {
            resignObserver = NotificationCenter.default.addObserver(
                forName: NSWindow.didResignKeyNotification, object: window, queue: .main
            ) { [weak self] _ in
                MainActor.assumeIsolated { self?.interrupt() }
            }
        }
    }

    /// The bookkeeping of `start`, without the AppKit monitor (tests drive `handle`).
    func begin(windowNumber: Int, keys: LeaderHotKeyController?) {
        self.windowNumber = windowNumber
        self.keys = keys
        isRunning = true
        keys?.beginRecording()
    }

    /// True when the event was the recorder's (consumed); a key press in
    /// another window ends the recording and is left to that window.
    func handle(_ event: NSEvent) -> Bool {
        guard isRunning else { return false }
        guard event.windowNumber == windowNumber else {
            interrupt()
            return false
        }
        onKey(event)
        return true
    }

    func stop() {
        if let monitor { NSEvent.removeMonitor(monitor) }
        monitor = nil
        if let resignObserver { NotificationCenter.default.removeObserver(resignObserver) }
        resignObserver = nil
        guard isRunning else { return }
        isRunning = false
        keys?.endRecording()
    }

    private func interrupt() {
        guard isRunning else { return }
        stop()
        onInterrupt()
    }

    /// An event's ⌘ ⌥ ⌃ ⇧ as a Carbon mask.
    static func modifiers(_ event: NSEvent) -> UInt32 {
        let flags = event.modifierFlags.intersection(.deviceIndependentFlagsMask)
        return KeyCombo.modifiers(command: flags.contains(.command), option: flags.contains(.option),
                                  control: flags.contains(.control), shift: flags.contains(.shift))
    }
}
