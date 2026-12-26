import AppKit
import ChatUI

/// macOS dictation as the app reaches it: one action sent to the first
/// responder starts it, and `DictationSession` knows whether it listens and
/// stops it. The closures are the only contact with the system, so a test
/// never turns the microphone on (docs/superpowers/specs/2026-12-22-macos-dictation-design.md).
@MainActor
struct MacDictation {
    /// Whether this macOS answers the action.
    var isAvailable: () -> Bool
    /// Sends the action; whether it was accepted, not whether macOS listens.
    var send: () -> Bool
    /// The "Dictation Enabled" preference, read anew at each call: 1 is on;
    /// 0 or nil is not known to be on.
    var preference: () -> Int?
    /// Opens the Keyboard pane of System Settings, where dictation is set up;
    /// whether macOS accepted that.
    var openSettings: () -> Bool
    /// Whether macOS listens now, whoever started it.
    var isListening: () -> Bool = { false }
    /// Stops it, if it listens.
    var stop: () -> Void = {}

    /// Starts dictation in the first responder; false, with nothing sent,
    /// when this macOS does not know the action.
    func start() -> Bool {
        guard isAvailable() else { return false }
        return send()
    }

    /// The action of the system's own Edit → Start Dictation item. AppKit's
    /// headers do not declare it, so `isAvailable` asks for it first.
    private static let startAction = Selector(("startDictation:"))

    static let live = Self(
        isAvailable: { NSApplication.shared.responds(to: startAction) },
        send: { NSApplication.shared.sendAction(startAction, to: nil, from: nil) },
        preference: {
            let domain = "com.apple.assistant.support" as CFString
            CFPreferencesAppSynchronize(domain)
            return CFPreferencesCopyAppValue("Dictation Enabled" as CFString, domain) as? Int
        },
        openSettings: {
            guard let url = URL(string: "x-apple.systempreferences:com.apple.Keyboard-Settings.extension") else { return false }
            return NSWorkspace.shared.open(url)
        },
        isListening: { DictationSession.shared.isListening },
        stop: { DictationSession.shared.stop() }
    )
}
