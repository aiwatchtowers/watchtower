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

    var isRunning: Bool { teardown.isRunning }
    private var windowNumber = 0
    private let teardown = Teardown()

    /// What ending a recording undoes, held in its own object so the
    /// nonisolated `deinit` can hand it to the main thread without `self`.
    private final class Teardown: @unchecked Sendable {
        var monitor: Any?
        var resignObserver: NSObjectProtocol?
        weak var keys: LeaderHotKeyController?
        var isRunning = false

        /// Removes the monitor and observer and resumes the hotkeys, once.
        @MainActor
        func run() {
            if let monitor { NSEvent.removeMonitor(monitor) }
            monitor = nil
            if let resignObserver { NotificationCenter.default.removeObserver(resignObserver) }
            resignObserver = nil
            guard isRunning else { return }
            isRunning = false
            keys?.endRecording()
        }
    }

    /// Released while recording (its view went away): the monitor is removed
    /// and the hotkeys resume, as `stop()` would — on the main thread, at once
    /// when released there, else queued to it (never asserted off it).
    deinit {
        let teardown = teardown
        if Thread.isMainThread {
            MainActor.assumeIsolated { teardown.run() }
        } else {
            DispatchQueue.main.async { teardown.run() }
        }
    }

    /// Starts on `window` (the key window when the recorder's button was pressed).
    /// Set `onKey` and `onInterrupt` first; a recording still running is ended (its callbacks kept).
    func start(window: NSWindow?, keys: LeaderHotKeyController?) {
        release()
        begin(windowNumber: window?.windowNumber ?? 0, keys: keys)
        teardown.monitor = NSEvent.addLocalMonitorForEvents(matching: .keyDown) { [weak self] event in
            guard let self else { return event }
            return handle(event) ? nil : event
        }
        if let window {
            teardown.resignObserver = NotificationCenter.default.addObserver(
                forName: NSWindow.didResignKeyNotification, object: window, queue: .main
            ) { [weak self] _ in
                MainActor.assumeIsolated { self?.interrupt() }
            }
        }
    }

    /// The bookkeeping of `start`, without the AppKit monitor (tests drive `handle`).
    func begin(windowNumber: Int, keys: LeaderHotKeyController?) {
        self.windowNumber = windowNumber
        teardown.keys = keys
        teardown.isRunning = true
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

    /// Ends the recording; the callbacks are dropped (they capture the recorder's view state).
    func stop() {
        onKey = { _ in }
        onInterrupt = {}
        release()
    }

    private func release() {
        teardown.run()
    }

    /// Ended from outside: the interrupt callback is taken before `stop()` drops it, then called.
    private func interrupt() {
        guard isRunning else { return }
        let notify = onInterrupt
        stop()
        notify()
    }

    /// An event's ⌘ ⌥ ⌃ ⇧ as a Carbon mask.
    static func modifiers(_ event: NSEvent) -> UInt32 {
        let flags = event.modifierFlags.intersection(.deviceIndependentFlagsMask)
        return KeyCombo.modifiers(command: flags.contains(.command), option: flags.contains(.option),
                                  control: flags.contains(.control), shift: flags.contains(.shift))
    }
}
