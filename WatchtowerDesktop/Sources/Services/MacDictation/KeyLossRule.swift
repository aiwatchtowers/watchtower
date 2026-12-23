import AppKit

/// For a panel that closes when it stops being the key window: it stays while
/// the mic's own popover has the keyboard, and closes when any other window
/// or app takes it, from the panel or from that popover. It also stays when
/// the app goes inactive because of the mic's own "Open Settings", and takes
/// the keyboard back when the person returns.
@MainActor
final class KeyLossRule {
    private let keyWindow: () -> NSWindow?
    /// Makes the panel the key window again.
    private let takeKey: (NSWindow) -> Void
    private let schedule: (@escaping @MainActor () -> Void) -> Void
    /// While the panel stays without the keyboard: hears when to ask again.
    private var observer: (any NSObjectProtocol)?
    /// "Open Settings" was used, and the app has not gone inactive for it yet.
    private var settingsAreOpening = false
    private var settingsObservers: [any NSObjectProtocol] = []
    /// Only the latest scheduled turn counts.
    private var generation = 0

    /// `schedule` runs its work on the next main-loop turn.
    init(
        keyWindow: @escaping () -> NSWindow? = { NSApplication.shared.keyWindow },
        takeKey: @escaping (NSWindow) -> Void = { $0.makeKeyAndOrderFront(nil) },
        schedule: @escaping (@escaping @MainActor () -> Void) -> Void = { work in DispatchQueue.main.async { work() } }
    ) {
        self.keyWindow = keyWindow
        self.takeKey = takeKey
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
        onNextTurn { [weak panel] rule in
            guard let panel else { return }
            let key = rule.keyWindow()
            if key === panel { return }
            if let key, key.isDictationPopover {
                // The panel is not key now, so it hears nothing of a click elsewhere.
                rule.wait(for: NSWindow.didResignKeyNotification, of: key) { $0.panelLostKey(panel, close: close) }
            } else if key == nil, rule.settingsAreOpening {
                rule.settingsAreOpening = false
                // macOS picks the key window at the return, not the person.
                rule.wait(for: NSApplication.didBecomeActiveNotification, of: nil) { $0.onNextTurn { $0.takeKey(panel) } }
            } else {
                close(key)
            }
        }
    }

    /// A panel opens or closes: nothing from before counts for the next one.
    func reset() {
        generation += 1
        settingsAreOpening = false
        stopWatching()
    }

    private func onNextTurn(_ work: @escaping @MainActor (KeyLossRule) -> Void) {
        stopWatching()
        generation += 1
        let scheduled = generation
        schedule { [weak self] in
            guard let self, scheduled == generation else { return }
            work(self)
        }
    }

    private func wait(for name: Notification.Name, of window: NSWindow?, then work: @escaping @MainActor (KeyLossRule) -> Void) {
        stopWatching()
        observer = NotificationCenter.default.addObserver(forName: name, object: window, queue: nil) { [weak self] _ in
            MainActor.assumeIsolated {
                if let self { work(self) }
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
