import AppKit

/// For a panel that closes when it stops being the key window: it stays while
/// the mic's own popover has the keyboard, and closes when any other window
/// or app takes it, from the panel or from that popover. It also stays when
/// the app goes inactive because of the mic (its "Open Settings", or macOS's
/// own window about dictation that is off), and asks for the keyboard back
/// when the person returns.
@MainActor
final class KeyLossRule {
    private typealias Step = @MainActor (KeyLossRule) -> Void

    private let keyWindow: () -> NSWindow?
    private let modalWindow: () -> NSWindow?
    private let isAppActive: () -> Bool
    /// Makes the panel the key window again.
    private let takeKey: (NSWindow) -> Void
    private let schedule: (@escaping @MainActor () -> Void) -> Void
    private let afterModal: (@escaping @MainActor () -> Void) -> Void
    /// While the panel stays without the keyboard: hears when to ask again.
    private var observer: (any NSObjectProtocol)?
    /// The mic did something that sends the app inactive, and that has not
    /// happened yet. It ends with the loss it stands for, a panel that opens
    /// or closes, the app active again, or text from the dictation.
    private var isMicTakingFocus = false
    private var focusObservers: [any NSObjectProtocol] = []
    /// Only the latest scheduled turn counts.
    private var generation = 0

    /// `schedule` runs its work on the next main-loop turn, `afterModal` once no modal window runs the main loop.
    init(
        keyWindow: @escaping () -> NSWindow? = { NSApplication.shared.keyWindow },
        modalWindow: @escaping () -> NSWindow? = { NSApplication.shared.modalWindow },
        isAppActive: @escaping () -> Bool = { NSApplication.shared.isActive },
        takeKey: @escaping (NSWindow) -> Void = { $0.makeKeyAndOrderFront(nil) },
        schedule: @escaping (@escaping @MainActor () -> Void) -> Void = { work in DispatchQueue.main.async { work() } },
        afterModal: @escaping (@escaping @MainActor () -> Void) -> Void = KeyLossRule.inDefaultMode
    ) {
        self.keyWindow = keyWindow
        self.modalWindow = modalWindow
        self.isAppActive = isAppActive
        self.takeKey = takeKey
        self.schedule = schedule
        self.afterModal = afterModal
        let changes: [(Notification.Name, Bool)] = [
            (.dictationMayTakeFocus, true), (.dictationLeavesFocus, false), (NSApplication.didBecomeActiveNotification, false)
        ]
        focusObservers = changes.map { name, isTaking in
            NotificationCenter.default.addObserver(forName: name, object: nil, queue: nil) { [weak self] _ in
                MainActor.assumeIsolated { self?.isMicTakingFocus = isTaking }
            }
        }
    }

    deinit {
        if let observer { NotificationCenter.default.removeObserver(observer) }
        focusObservers.forEach(NotificationCenter.default.removeObserver)
    }

    /// A modal window runs the main loop in a mode of its own.
    nonisolated static func inDefaultMode(_ work: @escaping @MainActor () -> Void) {
        RunLoop.main.perform(inModes: [.default]) { MainActor.assumeIsolated { work() } }
    }

    /// The panel resigned key. AppKit may not have named the new key window
    /// yet, so the next turn decides; `close` gets that window, and checks
    /// that the panel is still open.
    func panelLostKey(_ panel: NSWindow, close: @escaping @MainActor (NSWindow?) -> Void) {
        run(on: schedule) { [weak panel] rule in
            guard let panel else { return }
            let key = rule.keyWindow()
            if key === panel { return }
            if let key, key.isDictationPopover {
                // The panel is not key now, so it hears nothing of a click elsewhere.
                rule.wait(for: NSWindow.didResignKeyNotification, of: key) { $0.panelLostKey(panel, close: close) }
            } else if key == nil, rule.isMicTakingFocus {
                rule.isMicTakingFocus = false
                rule.wait(for: NSApplication.didBecomeActiveNotification, of: nil) { $0.askForKey(panel, close: close) }
            } else {
                close(key)
            }
        }
    }

    /// The person is back. macOS picked the key window, not they, so the
    /// panel takes the keyboard from an ordinary window; a window that asks
    /// for an answer keeps it for as long as it is there.
    private func askForKey(_ panel: NSWindow, close: @escaping @MainActor (NSWindow?) -> Void) {
        run(on: schedule) { [weak panel] rule in
            guard let panel else { return }
            let key = rule.keyWindow()
            if key === panel { return }
            let askAgain: Step = { $0.askForKey(panel, close: close) }
            if !rule.isAppActive() {
                // Gone again: the keyboard is another app's.
                rule.wait(for: NSApplication.didBecomeActiveNotification, of: nil, then: askAgain)
            } else if rule.modalWindow() != nil {
                rule.run(on: rule.afterModal, askAgain)
            } else if let key, key.isDictationPopover {
                rule.panelLostKey(panel, close: close)
            } else if let key, key.isSheet {
                rule.wait(for: NSWindow.didResignKeyNotification, of: key, then: askAgain)
            } else if let key = key as? NSPanel, key.isFloatingPanel {
                close(key)
            } else {
                rule.takeKey(panel)
            }
        }
    }

    /// A panel opens or closes: nothing from before counts for the next one.
    func reset() {
        generation += 1
        isMicTakingFocus = false
        stopWatching()
    }

    private func run(on schedule: (@escaping @MainActor () -> Void) -> Void, _ work: @escaping Step) {
        stopWatching()
        generation += 1
        let scheduled = generation
        schedule { [weak self] in
            guard let self, scheduled == generation else { return }
            work(self)
        }
    }

    private func wait(for name: Notification.Name, of window: NSWindow?, then work: @escaping Step) {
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
    /// The mic is about to send the app inactive: "Open Settings", or a start
    /// while dictation is not known to be on, which macOS answers with a window of its own.
    static let dictationMayTakeFocus = Notification.Name("DictationMayTakeFocus")
    /// It will not: macOS refused the start, or dictation brought text.
    static let dictationLeavesFocus = Notification.Name("DictationLeavesFocus")
}

extension NSWindow {
    private static let dictationPopoverID = NSUserInterfaceItemIdentifier("DictationMicPopover")

    /// The mic's "Turn on Dictation" popover.
    var isDictationPopover: Bool { identifier == Self.dictationPopoverID }

    func markAsDictationPopover() {
        identifier = Self.dictationPopoverID
    }
}
