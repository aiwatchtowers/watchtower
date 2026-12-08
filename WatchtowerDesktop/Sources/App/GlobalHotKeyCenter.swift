import Carbon.HIToolbox
import Foundation
import WatchtowerCore

/// A live global hotkey; `unregister()` releases it (idempotent).
@MainActor
protocol HotKeyRegistration: AnyObject {
    func unregister()
}

/// Registers global hotkeys; `GlobalHotKeyCenter` in the app, a fake in tests.
@MainActor
protocol HotKeyRegistering: AnyObject {
    /// nil when the combo cannot be registered (another app holds it).
    func register(_ combo: KeyCombo, handler: @escaping () -> Void) -> HotKeyRegistration?
}

/// The app's global hotkeys through Carbon `RegisterEventHotKey` —
/// deliberately NOT an NSEvent global monitor, which would require
/// Accessibility permission (TCC prompt, a P0 for this project); Carbon
/// hotkeys need no permission. One application event handler, one
/// signature (`'WTHK'`), a distinct `EventHotKeyID.id` per binding,
/// dispatched by id: Quick Capture's ⌃⌥D and the automation leader (spec §3.2).
@MainActor
final class GlobalHotKeyCenter: HotKeyRegistering {
    private static let signature: OSType = 0x5754_484B // 'WTHK'

    private final class Binding: HotKeyRegistration {
        let id: UInt32
        var ref: EventHotKeyRef?
        weak var center: GlobalHotKeyCenter?

        init(id: UInt32, ref: EventHotKeyRef, center: GlobalHotKeyCenter) {
            self.id = id
            self.ref = ref
            self.center = center
        }

        func unregister() {
            guard let ref else { return }
            UnregisterEventHotKey(ref)
            self.ref = nil
            center?.handlers[id] = nil
        }
    }

    private var handlerRef: EventHandlerRef?
    private var handlers: [UInt32: () -> Void] = [:]
    private var nextID: UInt32 = 1

    func register(_ combo: KeyCombo, handler: @escaping () -> Void) -> HotKeyRegistration? {
        guard installHandlerIfNeeded() else { return nil }
        let id = nextID
        nextID += 1
        var ref: EventHotKeyRef?
        let status = RegisterEventHotKey(
            combo.keyCode, combo.modifiers, EventHotKeyID(signature: Self.signature, id: id),
            GetApplicationEventTarget(), 0, &ref
        )
        guard status == noErr, let ref else {
            NSLog("GlobalHotKeyCenter: RegisterEventHotKey %@ failed (status %d) — combo may be taken",
                  combo.display, status)
            return nil
        }
        handlers[id] = handler
        return Binding(id: id, ref: ref, center: self)
    }

    fileprivate func dispatch(_ id: UInt32) -> Bool {
        guard let handler = handlers[id] else { return false }
        handler()
        return true
    }

    /// The one application event handler, installed on first use and kept
    /// for the life of the app (the center is never released).
    private func installHandlerIfNeeded() -> Bool {
        guard handlerRef == nil else { return true }
        var eventType = EventTypeSpec(eventClass: OSType(kEventClassKeyboard), eventKind: UInt32(kEventHotKeyPressed))
        let status = InstallEventHandler(
            GetApplicationEventTarget(),
            { _, eventRef, userData in
                guard let userData, let eventRef else { return OSStatus(eventNotHandledErr) }
                var hotKeyID = EventHotKeyID()
                let status = GetEventParameter(
                    eventRef, EventParamName(kEventParamDirectObject), EventParamType(typeEventHotKeyID),
                    nil, MemoryLayout<EventHotKeyID>.size, nil, &hotKeyID
                )
                // `Self` cannot be used here: a C function pointer cannot be
                // formed from a closure that captures dynamic Self type.
                // swiftlint:disable:next prefer_self_in_static_references
                guard status == noErr, hotKeyID.signature == GlobalHotKeyCenter.signature else {
                    return OSStatus(eventNotHandledErr)
                }
                let center = Unmanaged<GlobalHotKeyCenter>.fromOpaque(userData).takeUnretainedValue()
                let handled = MainActor.assumeIsolated { center.dispatch(hotKeyID.id) }
                return handled ? noErr : OSStatus(eventNotHandledErr)
            },
            1, &eventType, Unmanaged.passUnretained(self).toOpaque(), &handlerRef
        )
        guard status == noErr else {
            NSLog("GlobalHotKeyCenter: InstallEventHandler failed (status %d)", status)
            handlerRef = nil
            return false
        }
        return true
    }
}

/// Quick Capture's global ⌃⌥D ("dictate"), one binding of the center.
@MainActor
enum QuickCaptureHotKey {
    static func register(on registrar: HotKeyRegistering, open: @escaping () -> Void) -> HotKeyRegistration? {
        registrar.register(.quickCapture, handler: open)
    }
}
