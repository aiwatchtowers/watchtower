import AppKit
import Carbon.HIToolbox
import Observation
import WatchtowerCore

/// Shows the key launcher; `KeyLauncherPanelController` in the app, a fake in tests.
@MainActor
protocol KeyLauncherPresenting: AnyObject {
    var isShown: Bool { get }
    func show(_ model: KeyLauncherModel)
    /// The shown model's rows were read again: the panel fits them.
    func rowsChanged()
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

    /// The bound rows as last read (quick run's rows, no database read).
    @ObservationIgnored var launcherRows: () -> [KeyLauncherRow] = { [] }
    /// Reads the rows again (the automations list); the error when the read failed.
    @ObservationIgnored var reloadLauncherRows: () -> String? = { nil }
    @ObservationIgnored var launcher: KeyLauncherPresenting?
    /// The model the open launcher shows (the panel owns it): a re-read or a
    /// new leader updates it in place (what was typed kept).
    @ObservationIgnored private weak var shownModel: KeyLauncherModel?
    /// D15: true when a start form is up — it comes forward with "Finish this
    /// form first" and the leader opens nothing (`AppState.bringStartFormForward`).
    @ObservationIgnored var startFormGate: () -> Bool = { false }

    @ObservationIgnored private let registrar: HotKeyRegistering
    @ObservationIgnored private let defaults: UserDefaults
    @ObservationIgnored private var registration: HotKeyRegistration?
    @ObservationIgnored private var observers: [NSObjectProtocol] = []
    @ObservationIgnored private var stored: Stored?
    @ObservationIgnored private var isSaving = false
    /// Posts `inputSourceNotification` (the distributed center in the app).
    @ObservationIgnored private let inputSources: NotificationCenter
    @ObservationIgnored private var inputSourceObserver: NSObjectProtocol?

    static let inputSourceNotification = Notification.Name(kTISNotifySelectedKeyboardInputSourceChanged as String)

    private struct Stored: Equatable {
        let leader: String?
        let sequences: [String: String]
    }

    init(
        registrar: HotKeyRegistering,
        sequences: AutomationKeySequences,
        defaults: UserDefaults,
        inputSources: NotificationCenter = DistributedNotificationCenter.default()
    ) {
        self.registrar = registrar
        self.sequences = sequences
        self.defaults = defaults
        self.inputSources = inputSources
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
        inputSourceObserver = inputSources.addObserver(
            forName: Self.inputSourceNotification, object: nil, queue: .main
        ) { [weak self] _ in
            MainActor.assumeIsolated { self?.inputSourceChanged() }
        }
        sequences.onActiveChange = { [weak self] in self?.activeSequencesChanged() }
    }

    func stop() {
        observers.forEach(NotificationCenter.default.removeObserver)
        observers = []
        if let inputSourceObserver { inputSources.removeObserver(inputSourceObserver) }
        inputSourceObserver = nil
        sequences.onActiveChange = nil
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

    /// The recorder ended: `resume()` registers the hotkeys again, and the
    /// leader's status is read from that (a leader with no registration is retried).
    func endRecording() {
        registrar.resume()
        guard !registrar.isSuspended else { return }
        guard let registration, let combo = leaderStatus.combo else {
            registerLeader()
            return
        }
        leaderStatus = registration.isLive ? .active(combo) : .taken(combo)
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
        } else if !startFormGate() { // D15: an open start form keeps the keys and comes forward
            // The panel is up (and key) with the last read first, so keys typed
            // right after the leader reach it; then the rows are read again.
            let model = KeyLauncherModel(rows: launcherRows(), leader: leader)
            shownModel = model
            launcher.show(model)
            // The read may prune, which re-reads into this same model (`reshowLauncher`).
            let error = reloadLauncherRows()
            guard launcher.isShown, shownModel === model else { return }
            model.update(rows: launcherRows(), loadError: error)
            launcher.rowsChanged()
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
        if leaderMoved {
            registerLeader()
            // A live new leader shows on the open launcher; a taken one closes it (as off or refused do).
            if case let .active(combo) = leaderStatus { shownModel?.leader = combo } else { launcher?.close() }
        }
        if sequencesMoved { reshowLauncher() }
    }

    /// A prune changed which sequences are active (a recipe removed or
    /// restored, no defaults write): the views re-read.
    func activeSequencesChanged() {
        revision += 1
        reshowLauncher()
    }

    /// The keyboard input source changed: the menu shortcuts resolve to other
    /// keys now, so the leader is checked and registered again.
    func inputSourceChanged() {
        registerLeader()
    }

    /// An open launcher shows the rows as they are now.
    private func reshowLauncher() {
        guard let launcher, launcher.isShown, let model = shownModel else { return }
        model.update(rows: launcherRows(), loadError: model.loadError)
        launcher.rowsChanged()
    }

    private func registerLeader() {
        registration?.unregister()
        registration = nil
        guard let combo = sequences.leader else {
            launcher?.close()
            leaderStatus = .off
            return
        }
        do throws(KeySequenceError) {
            try sequences.validateLeader(combo) // the default too: a menu item may use ⌥Space
        } catch {
            launcher?.close()
            leaderStatus = .refused(combo, error)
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
