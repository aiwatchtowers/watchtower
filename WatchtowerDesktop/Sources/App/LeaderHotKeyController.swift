import Foundation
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
/// registers the stored leader through the app's hotkey center at launch
/// and on every change (Settings, another window, hand-edited defaults),
/// says whether it is live (`leaderStatus`), and toggles the launcher on a
/// press. `revision` moves when the stored leader or sequences change, so
/// the card Keys rows and open launchers re-read.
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
    @ObservationIgnored private var observer: NSObjectProtocol?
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
        guard observer == nil else { return }
        stored = readStored()
        registerLeader()
        observer = NotificationCenter.default.addObserver(
            forName: UserDefaults.didChangeNotification, object: defaults, queue: .main
        ) { [weak self] _ in
            MainActor.assumeIsolated { self?.defaultsChanged() }
        }
    }

    func stop() {
        if let observer { NotificationCenter.default.removeObserver(observer) }
        observer = nil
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

    /// Writes the leader with the defaults' observer muted: `setLeader` registers once itself.
    private func save(_ combo: KeyCombo?) throws(KeySequenceError) {
        isSaving = true
        defer { isSaving = false }
        try sequences.setLeader(combo)
    }

    /// The leader was pressed: the launcher opens, or closes when it is up.
    func leaderPressed() {
        guard let launcher, let leader = leaderStatus.combo else { return }
        if launcher.isShown {
            launcher.close()
        } else {
            launcher.show(KeyLauncherModel(rows: launcherRows()), leader: leader)
        }
    }

    /// A change of the defaults: when the leader or the sequences moved, the
    /// leader is registered again and the views re-read.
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
        registration = registrar.register(combo) { [weak self] in self?.leaderPressed() }
        leaderStatus = registration == nil ? .taken(combo) : .active(combo)
    }

    private func readStored() -> Stored {
        Stored(leader: defaults.string(forKey: AutomationKeySequences.leaderKey),
               sequences: (defaults.dictionary(forKey: AutomationKeySequences.sequencesKey) ?? [:])
                   .compactMapValues { $0 as? String })
    }
}
