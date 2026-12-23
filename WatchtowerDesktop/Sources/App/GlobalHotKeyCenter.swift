import Carbon.HIToolbox
import Foundation
import WatchtowerCore

/// A global hotkey; `unregister()` releases it (idempotent).
@MainActor
protocol HotKeyRegistration: AnyObject {
    /// Registered with the system now: false while suspended, or when `resume()` found it taken.
    var isLive: Bool { get }
    func unregister()
}

/// Registers global hotkeys; `GlobalHotKeyCenter` in the app, a fake in tests.
@MainActor
protocol HotKeyRegistering: AnyObject {
    /// nil when the combo cannot be registered (another app holds it). An
    /// `exclusive` one fails when any other app has registered the combo.
    func register(_ combo: KeyCombo, exclusive: Bool, handler: @escaping () -> Void) -> HotKeyRegistration?
    /// While suspended (a key recorder is live) no hotkey reaches Carbon, so
    /// its key press goes to the recorder; nested suspensions count.
    func suspend()
    func resume()
    var isSuspended: Bool { get }
}

/// The Carbon calls `GlobalHotKeyCenter` makes; `live` in the app, a fake in tests.
struct HotKeyCarbon {
    /// Installs the one application handler, which calls `dispatch` with a hotkey's id; false on failure.
    var install: @MainActor (_ dispatch: @escaping @MainActor (UInt32) -> Bool) -> Bool
    /// Registers `combo` under `id`; the reference, nil when it fails.
    var register: @MainActor (_ combo: KeyCombo, _ id: UInt32, _ exclusive: Bool) -> EventHotKeyRef?
    var unregister: @MainActor (EventHotKeyRef) -> Void
}

/// The app's global hotkeys through Carbon `RegisterEventHotKey` —
/// deliberately NOT an NSEvent global monitor, which would require
/// Accessibility permission (TCC prompt, a P0 for this project); Carbon
/// hotkeys need no permission. One application event handler, one
/// signature (`'WTHK'`), a distinct `EventHotKeyID.id` per registration
/// (never reused), dispatched by id: Quick Capture's ⌃⌥D and the automation
/// leader (spec §3.2).
@MainActor
final class GlobalHotKeyCenter: HotKeyRegistering {
    fileprivate static let signature: OSType = 0x5754_484B // 'WTHK'

    private final class Binding: HotKeyRegistration {
        let id: UInt32
        weak var center: GlobalHotKeyCenter?

        init(id: UInt32, center: GlobalHotKeyCenter) {
            self.id = id
            self.center = center
        }

        var isLive: Bool { center?.entries[id]?.ref != nil }

        func unregister() {
            center?.remove(id)
        }
    }

    private struct Entry {
        let combo: KeyCombo
        let exclusive: Bool
        let handler: () -> Void
        var ref: EventHotKeyRef?
    }

    private let carbon: HotKeyCarbon
    private var installed = false
    private var entries: [UInt32: Entry] = [:]
    private var nextID: UInt32 = 1
    private var suspensions = 0

    init(carbon: HotKeyCarbon = .live) {
        self.carbon = carbon
    }

    var isSuspended: Bool { suspensions > 0 }

    func register(_ combo: KeyCombo, exclusive: Bool, handler: @escaping () -> Void) -> HotKeyRegistration? {
        if !installed {
            installed = carbon.install { [weak self] id in self?.dispatch(id) ?? false }
            guard installed else { return nil }
        }
        let id = nextID
        nextID += 1
        var entry = Entry(combo: combo, exclusive: exclusive, handler: handler)
        // Suspended: registered with Carbon on `resume()`.
        if !isSuspended {
            guard let ref = carbon.register(combo, id, exclusive) else { return nil }
            entry.ref = ref
        }
        entries[id] = entry
        return Binding(id: id, center: self)
    }

    /// Runs the handler of hotkey `id`; false for an id that is not registered
    /// with Carbon now (unknown, suspended, or not re-registered on resume) —
    /// so a press queued before a recorder started opens nothing.
    func dispatch(_ id: UInt32) -> Bool {
        guard let entry = entries[id], entry.ref != nil else { return false }
        entry.handler()
        return true
    }

    func suspend() {
        suspensions += 1
        guard suspensions == 1 else { return }
        for (id, entry) in entries {
            if let ref = entry.ref { carbon.unregister(ref) }
            entries[id]?.ref = nil
        }
    }

    func resume() {
        guard suspensions > 0 else { return }
        suspensions -= 1
        guard suspensions == 0 else { return }
        for (id, entry) in entries {
            entries[id]?.ref = carbon.register(entry.combo, id, entry.exclusive)
        }
    }

    private func remove(_ id: UInt32) {
        guard let entry = entries.removeValue(forKey: id) else { return }
        if let ref = entry.ref { carbon.unregister(ref) }
    }
}

extension HotKeyCarbon {
    static let live = HotKeyCarbon(
        install: { dispatch in
            // Kept for the life of the app (the center is never released).
            let box = Unmanaged.passRetained(DispatchBox(dispatch))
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
                    guard status == noErr, hotKeyID.signature == GlobalHotKeyCenter.signature else {
                        return OSStatus(eventNotHandledErr)
                    }
                    let box = Unmanaged<DispatchBox>.fromOpaque(userData).takeUnretainedValue()
                    let handled = MainActor.assumeIsolated { box.dispatch(hotKeyID.id) }
                    return handled ? noErr : OSStatus(eventNotHandledErr)
                },
                1, &eventType, box.toOpaque(), nil
            )
            guard status == noErr else {
                box.release()
                NSLog("GlobalHotKeyCenter: InstallEventHandler failed (status %d)", status)
                return false
            }
            return true
        },
        register: { combo, id, exclusive in
            var ref: EventHotKeyRef?
            let status = RegisterEventHotKey(
                combo.keyCode, combo.modifiers, EventHotKeyID(signature: GlobalHotKeyCenter.signature, id: id),
                GetApplicationEventTarget(), exclusive ? OptionBits(kEventHotKeyExclusive) : 0, &ref
            )
            guard status == noErr, let ref else {
                NSLog("GlobalHotKeyCenter: RegisterEventHotKey %@ failed (status %d) — combo may be taken",
                      combo.display, status)
                return nil
            }
            return ref
        },
        unregister: { ref in UnregisterEventHotKey(ref) }
    )
}

/// The center's dispatch, handed to the Carbon handler as its user data.
private final class DispatchBox {
    let dispatch: @MainActor (UInt32) -> Bool

    init(_ dispatch: @escaping @MainActor (UInt32) -> Bool) {
        self.dispatch = dispatch
    }
}

/// Quick Capture's global ⌃⌥D ("dictate"), one binding of the center (not exclusive, as before).
@MainActor
enum QuickCaptureHotKey {
    static func register(on registrar: HotKeyRegistering, open: @escaping () -> Void) -> HotKeyRegistration? {
        registrar.register(.quickCapture, exclusive: false, handler: open)
    }
}
