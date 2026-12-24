#if os(macOS)
import AppKit

/// Whether macOS dictation listens in this app, and the way to stop it. macOS says when it starts and ends whoever
/// started it: the app's mic, the person's own shortcut, the Edit menu.
///
/// AppKit declares neither the notifications nor the command, and its public `stopDictation:` only starts dictation
/// again. If a macOS drops them, dictation runs on until macOS ends it, and nothing else changes.
@MainActor
public final class DictationSession {
    /// The one session of the app. It follows dictation from its first use, so the app touches it at launch.
    public static let shared = DictationSession()

    static let didStart = Notification.Name("_NSTextInputContextDictationDidStartNotification")
    static let didEnd = Notification.Name("_NSTextInputContextDictationDidEndNotification")

    public private(set) var isListening = false

    /// Tells macOS to stop listening. A test replaces it.
    var sendStop: @MainActor () -> Void

    private let center: NotificationCenter
    private var observers: [any NSObjectProtocol] = []

    init(center: NotificationCenter = .default, sendStop: @escaping @MainActor () -> Void = { DictationSession.stopSystemDictation() }) {
        self.center = center
        self.sendStop = sendStop
        observe(Self.didStart) { session, _ in session.isListening = true }
        observe(Self.didEnd) { session, _ in session.isListening = false }
        // Return in a one-line field is its submit, and the field keeps the keyboard.
        observe(NSControl.textDidEndEditingNotification) { session, movement in
            if movement == NSTextMovement.return.rawValue { session.stop() }
        }
    }

    deinit {
        observers.forEach(center.removeObserver)
    }

    /// Stops dictation if it listens; the caret stays in the field. The phrase being spoken stays as ordinary text.
    /// Dictation counts as over at once: if macOS never says so, the next click on the mic still starts it.
    public func stop() {
        guard isListening else { return }
        isListening = false
        (Self.focusedView as? NSTextView)?.endComposition()
        sendStop()
    }

    private func observe(_ name: Notification.Name, _ handle: @escaping @MainActor (DictationSession, Int?) -> Void) {
        observers.append(center.addObserver(forName: name, object: nil, queue: nil) { [weak self] notification in
            let movement = notification.userInfo?[NSText.movementUserInfoKey] as? Int
            // AppKit posts all three on the main thread.
            MainActor.assumeIsolated {
                guard let self else { return }
                handle(self, movement)
            }
        })
    }

    private static var focusedView: NSView? {
        NSApplication.shared.keyWindow?.firstResponder as? NSView
    }

    private static let stopCommand = Selector(("_stopDictation:"))

    private static func stopSystemDictation() {
        stopDictation(in: focusedView?.inputContext ?? NSTextInputContext.current)
    }

    /// Whether the command was sent: not without a context, nor on a macOS that does not know it.
    @discardableResult
    static func stopDictation(in context: NSObject?, command: Selector = stopCommand) -> Bool {
        guard let context, context.responds(to: command) else { return false }
        _ = context.perform(command, with: nil)
        return true
    }
}
#endif
