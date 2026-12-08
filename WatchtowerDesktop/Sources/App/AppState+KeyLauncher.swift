import Foundation
import GRDB
import WatchtowerCore

/// The automation key launcher (spec §3.2): the leader hotkey opens a
/// `KeyLauncherPanel` over any app with quick run's bound rows; a completed
/// sequence goes through quick run like a tray click, with the launcher's origin.
extension AppState {
    /// The app's hotkey center: `TrayAppDelegate` sets it for the survivor
    /// instance only, before `initialize()`, so tests and a duplicate
    /// instance register no global hotkey.
    static var hotKeyRegistrar: HotKeyRegistering?

    /// The leader's controller over this database's sequences, registered
    /// and following the defaults; `vm` prunes the sequences of deleted
    /// automations (attach it before `vm.start()`). nil without a hotkey registrar.
    func makeAutomationKeys(_ vm: AutomationsViewModel, dbPool: DatabasePool) -> LeaderHotKeyController? {
        guard let registrar = Self.hotKeyRegistrar else {
            NSLog("AppState: no hotkey registrar (a test or a duplicate instance) — the automation leader is not registered")
            return nil
        }
        let sequences = AutomationKeySequences(defaults: .standard, databasePath: dbPool.path) {
            // Read when a leader is checked: the Settings row and the leader read, both on the main thread.
            MainActor.assumeIsolated { MenuKeyEquivalents.combos() }
        }
        sequences.isLive = { id in try dbPool.read { db in try AutomationQueries.isLive(db, id: id) } }
        vm.keySequences = sequences
        let keys = LeaderHotKeyController(registrar: registrar, sequences: sequences, defaults: .standard)
        let panel = KeyLauncherPanelController()
        panel.onActivate = { [weak self] row in
            Task { await self?.runAutomationFromTray(row.id, origin: .keys) }
        }
        panel.onOpenAutomations = { [weak self] in self?.openAutomationsFromTray() }
        keys.launcher = panel
        keys.startFormGate = { [weak self] in self?.bringStartFormForward() ?? false }
        keys.launcherRows = { [weak self] in self?.keyLauncherRows(sequences) ?? [] }
        keys.reloadLauncherRows = { [weak self] in self?.reloadKeyLauncherRows() }
        keys.start()
        return keys
    }

    /// Quick run's rows as last read (no database read), the bound ones with their active sequences.
    private func keyLauncherRows(_ sequences: AutomationKeySequences) -> [KeyLauncherRow] {
        guard let center = quickRunCenter else { return [] }
        return KeyLauncherRow.rows(center.rows, sequences: sequences.all())
    }

    /// Quick run's rows read again (after the launcher is up); the list read's failure, if any.
    private func reloadKeyLauncherRows() -> String? {
        guard let center = quickRunCenter else { return nil }
        center.reload()
        return automationsViewModel?.readError
    }
}
