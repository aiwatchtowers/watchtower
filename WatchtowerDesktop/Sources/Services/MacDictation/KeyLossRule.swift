import AppKit

/// For a panel that closes when it stops being the key window: it stays while
/// the mic's own popover has the keyboard, and closes when any other window
/// or app takes it, from the panel or from that popover. It also stays when
/// the app goes inactive because of the mic's own "Open Settings", and waits
/// for the person to come back.
@MainActor
final class KeyLossRule {
    private let keyWindow: () -> NSWindow?
    private let schedule: (@escaping @MainActor () -> Void) -> Void
    /// While the panel stays without the keyboard: hears when to ask again.
    private var observer: (any NSObjectProtocol)?
    /// "Open Settings" was used, and the app has not gone inactive for it yet.
    private var settingsAreOpening = false
    private var settingsObservers: [any NSObjectProtocol] = []

    /// `schedule` runs its work on the next main-loop turn.
    init(
        keyWindow: @escaping () -> NSWindow? = { NSApplication.shared.keyWindow },
        schedule: @escaping (@escaping @MainActor () -> Void) -> Void = { work in DispatchQueue.main.async { work() } }
    ) {
        self.keyWindow = keyWindow
        self.schedule = schedule
        settingsObservers = [(Notification.Name.dictationSettingsOpened, true), (NSApplication.didBecomeActiveNotification, false)]
            .map { name, areOpening in
                NotificationCenter.default.addObserver(forName: name, object: nil, queue: nil) { [weak self] _ in
                    MainActor.assumeIsolated { self?.settingsAreOpening = areOpening }
                }
            }
    }

    deinit {
        if let observer { NotificationCenter.default.removeObserver(observer) }
        settingsObservers.forEach(NotificationCenter.default.removeObserver)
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
            // The panel is not key now, so it hears nothing of a click elsewhere.
            if let key, key.isDictationPopover {
                askAgain(at: NSWindow.didResignKeyNotification, of: key, panel, close)
            } else if key == nil, settingsAreOpening {
                settingsAreOpening = false
                askAgain(at: NSWindow.didBecomeKeyNotification, of: nil, panel, close)
            } else {
                close(key)
            }
        }
    }

    private func askAgain(
        at name: Notification.Name, of window: NSWindow?, _ panel: NSWindow, _ close: @escaping @MainActor (NSWindow?) -> Void
    ) {
        observer = NotificationCenter.default.addObserver(forName: name, object: window, queue: nil) { [weak self, weak panel] _ in
            MainActor.assumeIsolated {
                guard let self, let panel else { return }
                self.panelLostKey(panel, close: close)
            }
        }
    }

    private func stopWatching() {
        if let observer { NotificationCenter.default.removeObserver(observer) }
        observer = nil
    }
}

extension Notification.Name {
    /// macOS accepted the mic's "Open Settings": System Settings is about to come forward.
    static let dictationSettingsOpened = Notification.Name("DictationSettingsOpened")
}

extension NSWindow {
    private static let dictationPopoverID = NSUserInterfaceItemIdentifier("DictationMicPopover")

    /// The mic's "Turn on Dictation" popover.
    var isDictationPopover: Bool { identifier == Self.dictationPopoverID }

    func markAsDictationPopover() {
        identifier = Self.dictationPopoverID
    }
}
