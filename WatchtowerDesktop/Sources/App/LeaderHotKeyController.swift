import AppKit
import Observation
import WatchtowerCore

/// Shows the key launcher; `KeyLauncherPanelController` in the app, a fake in tests.
@MainActor
protocol KeyLauncherPresenting: AnyObject {
    var isShown: Bool { get }
    func show(_ model: KeyLauncherModel, leader: KeyCombo)
    func close()
}

/// The automation leader hotkey and the key launcher it opens (spec §3.2):
/// registers the stored leader (exclusive, so a chord another app holds
/// reads as taken) through the app's hotkey center at launch and on every
/// change, says whether it is live (`leaderStatus`), and toggles the
/// launcher on a press. Changes are picked up from the defaults' change
/// notification (this process: Settings, a card, another window) and, for
/// a `defaults write` from another process (which posts nothing here), on
/// each app activation. `revision` moves when the stored leader or
/// sequences change, so the card Keys rows and an open launcher re-read.
/// While a key recorder is live (`beginRecording`) every hotkey is
/// suspended, so its keys reach the recorder and the launcher cannot open.
@MainActor
@Observable
final class LeaderHotKeyController {
    private(set) var leaderStatus: LeaderStatus = .off
    private(set) var revision = 0
    let sequences: AutomationKeySequences

    /// The bound rows when the launcher opens (`AppState` reads quick run's rows).
    @ObservationIgnored var launcherRows: () -> [KeyLauncherRow] = { [] }
    @ObservationIgnored var launcher: KeyLauncherPresenting?

    @ObservationIgnored private let registrar: HotKeyRegistering
    @ObservationIgnored private let defaults: UserDefaults
    @ObservationIgnored private var registration: HotKeyRegistration?
    @ObservationIgnored private var observers: [NSObjectProtocol] = []
    @ObservationIgnored private var stored: Stored?
    @ObservationIgnored private var isSaving = false

    private struct Stored: Equatable {
        let leader: String?
        let sequences: [String: String]
    }

    init(registrar: HotKeyRegistering, sequences: AutomationKeySequences, defaults: UserDefaults) {
        self.registrar = registrar
        self.sequences = sequences
        self.defaults = defaults
    }

    /// Registers the leader and follows the defaults' changes. Idempotent.
    func start() {
        guard observers.isEmpty else { return }
        stored = readStored()
        registerLeader()
        let center = NotificationCenter.default
        observers = [
            center.addObserver(forName: UserDefaults.didChangeNotification, object: defaults, queue: .main) { [weak self] _ in
                MainActor.assumeIsolated { self?.defaultsChanged() }
            },
            center.addObserver(forName: NSApplication.didBecomeActiveNotification, object: nil, queue: .main) { [weak self] _ in
                MainActor.assumeIsolated { self?.defaultsChanged() }
            }
        ]
    }

    func stop() {
        observers.forEach(NotificationCenter.default.removeObserver)
        observers = []
        registration?.unregister()
        registration = nil
    }

    /// The Settings row: saves the leader (nil = **Turn off**) and registers
    /// it again — the same combo too, so a leader another app let go of is retried.
    func setLeader(_ combo: KeyCombo?) throws(KeySequenceError) {
        try save(combo)
        stored = readStored()
        revision += 1
        registerLeader()
    }

    /// A key recorder (a card's Keys row, the Settings leader row) starts:
    /// every global hotkey is suspended until `endRecording()`.
    func beginRecording() {
        launcher?.close()
        registrar.suspend()
    }

    /// The recorder ended: the hotkeys are registered again, and the leader's status read anew.
    func endRecording() {
        registrar.resume()
        if !registrar.isSuspended { registerLeader() }
    }

    /// Writes the leader with the defaults' observer muted: `setLeader` registers once itself.
    private func save(_ combo: KeyCombo?) throws(KeySequenceError) {
        isSaving = true
        defer { isSaving = false }
        try sequences.setLeader(combo)
    }

    /// The leader was pressed: the launcher opens, or closes when it is up.
    func leaderPressed() {
        guard !registrar.isSuspended, let launcher, let leader = leaderStatus.combo else { return }
        if launcher.isShown {
            launcher.close()
        } else {
            launcher.show(KeyLauncherModel(rows: launcherRows()), leader: leader)
        }
    }

    /// The defaults may have changed: when the leader or the sequences
    /// moved, the leader is registered again and the views re-read.
    func defaultsChanged() {
        guard !isSaving else { return }
        let now = readStored()
        guard now != stored else { return }
        let leaderMoved = now.leader != stored?.leader
        let sequencesMoved = now.sequences != stored?.sequences
        stored = now
        revision += 1
        if leaderMoved { registerLeader() }
        // An open launcher shows the rows as they are now.
        if sequencesMoved, let launcher, launcher.isShown, let leader = leaderStatus.combo {
            launcher.show(KeyLauncherModel(rows: launcherRows()), leader: leader)
        }
    }

    private func registerLeader() {
        registration?.unregister()
        registration = nil
        guard let combo = sequences.leader else {
            launcher?.close()
            leaderStatus = .off
            return
        }
        registration = registrar.register(combo, exclusive: true) { [weak self] in self?.leaderPressed() }
        leaderStatus = registration == nil ? .taken(combo) : .active(combo)
    }

    private func readStored() -> Stored {
        Stored(leader: defaults.string(forKey: AutomationKeySequences.leaderKey),
               sequences: (defaults.dictionary(forKey: AutomationKeySequences.sequencesKey) ?? [:])
                   .compactMapValues { $0 as? String })
    }
}

/// The app's menu key equivalents as combos, refused as a leader ("Used by Watchtower").
@MainActor
enum MenuKeyEquivalents {
    static func combos(_ menu: NSMenu? = NSApp?.mainMenu) -> Set<KeyCombo> {
        guard let menu else { return [] }
        var combos: Set<KeyCombo> = []
        for item in menu.items {
            if let combo = combo(item) { combos.insert(combo) }
            combos.formUnion(Self.combos(item.submenu))
        }
        return combos
    }

    /// An item's key equivalent; an upper-case letter implies ⇧ (AppKit's rule).
    static func combo(_ item: NSMenuItem) -> KeyCombo? {
        let key = item.keyEquivalent
        guard !key.isEmpty else { return nil }
        let flags = item.keyEquivalentModifierMask
        let shifted = key.count == 1 && key.uppercased() == key && key.lowercased() != key
        let name: String = switch key {
        case " ": "Space"
        case "\r": "Return"
        case "\t": "Tab"
        case "\u{1b}": "Esc"
        default: key
        }
        guard let code = KeyCombo.keyCode(name: name) else { return nil }
        return KeyCombo(keyCode: UInt32(code), modifiers: KeyCombo.modifiers(
            command: flags.contains(.command), option: flags.contains(.option),
            control: flags.contains(.control), shift: flags.contains(.shift) || shifted))
    }
}
