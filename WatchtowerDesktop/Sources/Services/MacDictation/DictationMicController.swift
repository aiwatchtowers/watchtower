import AppKit
import Observation
import WatchtowerCore

/// Knows which text field macOS dictation would type into: it follows the key
/// window and that window's first responder, whatever the window is (main,
/// sheet, popover, panel, Settings). The one mic of the app is drawn at
/// `target`, and every start goes through `startInTarget()`.
@MainActor
@Observable
final class DictationMicController {
    private(set) var target: DictationTarget?

    let dictation: MacDictation

    /// Whether a window is the mic's own (its popover): while such a window
    /// is key the field keeps the mic.
    @ObservationIgnored var ownsWindow: (NSWindow) -> Bool = { _ in false }
    /// Runs right after `target` changed, so the mic leaves a closing window at once.
    @ObservationIgnored var onTargetChange: () -> Void = {}

    @ObservationIgnored private let defaults: UserDefaults
    @ObservationIgnored private let schedule: (@escaping @MainActor () -> Void) -> Void
    @ObservationIgnored private var windowObservers: [any NSObjectProtocol] = []
    /// The window with the keyboard, the mic's own popover included.
    @ObservationIgnored private weak var keyWindow: NSWindow?
    /// The window whose first responder is followed; never the mic's own.
    @ObservationIgnored private weak var fieldWindow: NSWindow?
    @ObservationIgnored private var responderObservation: NSKeyValueObservation?
    /// Follows `isEditable` of the first responder: an editor is locked and
    /// unlocked in place, with no focus change.
    @ObservationIgnored private var editableObservation: NSKeyValueObservation?
    @ObservationIgnored private var generation = 0
    @ObservationIgnored private var startedField: StartedField?

    /// A field dictation was started in, until its text grows or it loses focus.
    private struct StartedField {
        let target: DictationTarget
        let length: Int
        let observer: any NSObjectProtocol
    }

    /// `schedule` runs its work on the next main-loop turn.
    init(
        dictation: MacDictation,
        defaults: UserDefaults = .standard,
        schedule: @escaping (@escaping @MainActor () -> Void) -> Void = { work in DispatchQueue.main.async { work() } }
    ) {
        self.dictation = dictation
        self.defaults = defaults
        self.schedule = schedule
    }

    deinit {
        windowObservers.forEach(NotificationCenter.default.removeObserver)
        if let startedField { NotificationCenter.default.removeObserver(startedField.observer) }
    }

    /// Starts to follow the focus. Without the system's action there is
    /// nothing to offer, so nothing is observed and no mic ever appears.
    func start() {
        guard windowObservers.isEmpty, dictation.isAvailable() else { return }
        windowObservers = [
            observe(NSWindow.didBecomeKeyNotification) { $0.windowBecameKey($1) },
            observe(NSWindow.didResignKeyNotification) { $0.windowResignedKey($1) },
            observe(NSWindow.willCloseNotification) { $0.windowWillClose($1) },
            observe(DictationWebView.focusChanged) { (controller, _: DictationWebView) in controller.refresh() }
        ]
        if let window = NSApplication.shared.keyWindow { windowBecameKey(window) }
    }

    func stop() {
        windowObservers.forEach(NotificationCenter.default.removeObserver)
        windowObservers = []
        keyWindow = nil
        generation += 1 // a turn still scheduled does nothing
        forgetField()
    }

    /// Resolves the target again on the next turn. Only the latest call
    /// counts: a turn scheduled for an older focus does nothing.
    func refresh() {
        generation += 1
        let scheduled = generation
        schedule { [weak self] in
            guard let self, scheduled == generation else { return }
            resolve()
        }
    }

    /// Starts dictation in the target; whether macOS accepted it. The action
    /// goes to the key window's first responder, so nothing is sent while the
    /// mic's popover is key or when the focus has already left the target.
    @discardableResult
    func startInTarget() -> Bool {
        guard let target, let keyWindow, target.view.window === keyWindow, isFocused(target) else { return false }
        let length = target.length()
        // Before the action: macOS may take the focus while it runs.
        if dictation.preference() != 1 { NotificationCenter.default.post(name: .dictationMayTakeFocus, object: nil) }
        guard dictation.start() else {
            NotificationCenter.default.post(name: .dictationLeavesFocus, object: nil)
            return false
        }
        watchGrowth(of: target, from: length)
        return true
    }

    /// Gives the keyboard back to the field's window, if the mic's own window
    /// has it. A closing window is forgotten first, so it never gets it.
    func returnKeyFromOwnWindow() {
        guard let keyWindow, ownsWindow(keyWindow) else { return }
        fieldWindow?.makeKey()
    }

    // MARK: - Focus

    private func observe<Object: AnyObject>(
        _ name: Notification.Name, _ handle: @escaping @MainActor (DictationMicController, Object) -> Void
    ) -> any NSObjectProtocol {
        NotificationCenter.default.addObserver(forName: name, object: nil, queue: nil) { [weak self] notification in
            // AppKit posts window notifications on the main thread, and so does the web view.
            MainActor.assumeIsolated {
                guard let self, let object = notification.object as? Object else { return }
                handle(self, object)
            }
        }
    }

    private func windowBecameKey(_ window: NSWindow) {
        keyWindow = window
        if ownsWindow(window) { return }
        if window !== fieldWindow {
            fieldWindow = window
            responderObservation = window.observe(\.firstResponder) { [weak self] _, _ in
                MainActor.assumeIsolated { self?.refresh() }
            }
        }
        refresh()
    }

    /// AppKit resigns the old key window before it names the new one, so the
    /// next turn decides: the mic's own popover may be taking the keyboard.
    private func windowResignedKey(_ window: NSWindow) {
        guard window === keyWindow else { return }
        keyWindow = nil
        refresh()
    }

    /// At once: nothing may keep a closing window alive.
    private func windowWillClose(_ window: NSWindow) {
        if window === keyWindow {
            keyWindow = nil
            refresh() // the mic's own popover may have closed with no other window taking the keyboard
        }
        if window === fieldWindow {
            forgetField()
        } else if window === target?.view.window {
            setTarget(nil)
        }
    }

    private func resolve() {
        guard keyWindow != nil else { return forgetField() }
        let responder = fieldWindow?.firstResponder
        followEditable(of: responder as? NSTextView)
        setTarget(DictationTarget.resolve(responder))
    }

    /// Also while the text is locked and so no target: it may be unlocked.
    private func followEditable(of text: NSTextView?) {
        editableObservation = text?.observe(\.isEditable, options: [.old, .new]) { [weak self] _, change in
            guard change.oldValue != change.newValue else { return }
            MainActor.assumeIsolated { self?.refresh() }
        }
    }

    private func forgetField() {
        responderObservation = nil
        editableObservation = nil
        fieldWindow = nil
        setTarget(nil)
    }

    private func setTarget(_ new: DictationTarget?) {
        if let startedField, !startedField.target.isSame(as: new) { endWatch() }
        if let target, target.isSame(as: new) { return }
        if target == nil, new == nil { return }
        target = new
        onTargetChange()
    }

    private func isFocused(_ target: DictationTarget) -> Bool {
        target.isSame(as: DictationTarget.resolve(target.view.window?.firstResponder))
    }

    // MARK: - Learn

    /// Learn counts dictation as used once the text of the field it was
    /// started in has grown. That is noted at the growth itself: a chat field
    /// is emptied by Send before it loses focus.
    private func watchGrowth(of target: DictationTarget, from length: Int) {
        endWatch()
        let observer = NotificationCenter.default.addObserver(
            forName: NSText.didChangeNotification, object: target.view, queue: nil
        ) { [weak self] _ in
            MainActor.assumeIsolated { self?.startedFieldChanged() }
        }
        startedField = StartedField(target: target, length: length, observer: observer)
    }

    /// The window's field editor may already be typing in another field.
    private func startedFieldChanged() {
        guard let startedField, isFocused(startedField.target),
              startedField.target.length() > startedField.length else { return }
        NotificationCenter.default.post(name: .dictationLeavesFocus, object: nil)
        defaults.set(true, forKey: LearnInputs.dictationUsedKey)
        endWatch()
    }

    private func endWatch() {
        guard let startedField else { return }
        NotificationCenter.default.removeObserver(startedField.observer)
        self.startedField = nil
    }
}
