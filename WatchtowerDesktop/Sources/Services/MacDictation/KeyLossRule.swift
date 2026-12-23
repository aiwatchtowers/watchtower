import AppKit

/// For a panel that closes when it stops being the key window: it stays while
/// the mic's own popover has the keyboard, and closes when any other window
/// or app takes it, from the panel or from that popover.
@MainActor
final class KeyLossRule {
    private let keyWindow: () -> NSWindow?
    private let schedule: (@escaping @MainActor () -> Void) -> Void
    /// On the mic's popover, while it has the panel's keyboard.
    private var observer: (any NSObjectProtocol)?

    /// `schedule` runs its work on the next main-loop turn.
    init(
        keyWindow: @escaping () -> NSWindow? = { NSApplication.shared.keyWindow },
        schedule: @escaping (@escaping @MainActor () -> Void) -> Void = { work in DispatchQueue.main.async { work() } }
    ) {
        self.keyWindow = keyWindow
        self.schedule = schedule
    }

    deinit {
        if let observer { NotificationCenter.default.removeObserver(observer) }
    }

    /// The panel resigned key. AppKit may not have named the new key window
    /// yet, so the next turn decides; `close` gets that window, and checks
    /// that the panel is still open.
    func panelLostKey(_ panel: NSWindow, close: @escaping @MainActor (NSWindow?) -> Void) {
        stopWatching()
        schedule { [weak self, weak panel] in
            guard let self, let panel else { return }
            let key = keyWindow()
            if key === panel { return }
            guard let key, key.isDictationPopover else { return close(key) }
            // The panel hears nothing of a click elsewhere while the popover is key.
            observer = NotificationCenter.default.addObserver(
                forName: NSWindow.didResignKeyNotification, object: key, queue: nil
            ) { [weak self, weak panel] _ in
                MainActor.assumeIsolated {
                    guard let self, let panel else { return }
                    self.panelLostKey(panel, close: close)
                }
            }
        }
    }

    private func stopWatching() {
        if let observer { NotificationCenter.default.removeObserver(observer) }
        observer = nil
    }
}

extension NSWindow {
    private static let dictationPopoverID = NSUserInterfaceItemIdentifier("DictationMicPopover")

    /// The mic's "Turn on Dictation" popover.
    var isDictationPopover: Bool { identifier == Self.dictationPopoverID }

    func markAsDictationPopover() {
        identifier = Self.dictationPopoverID
    }
}
