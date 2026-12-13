import Foundation
import WatchtowerCore

/// Home's one-time recovery phrase card (spec §8.1 "Home card", O7 (b)) and
/// the route to Settings → System → Database with the Prepare sheet open.
extension AppState {
    /// Home's Create Recovery Phrase… asked for the Prepare sheet, and the
    /// Database section has not answered yet.
    var databaseSettingsPrepareRequested: Bool { databaseRecoveryCenter.prepareRequested }

    /// Settings on its System tab; with `prepare`, the Database section
    /// opens the Prepare sheet once it has read its lines.
    func openDatabaseSettings(prepare: Bool) {
        settingsTab = .system
        databaseRecoveryCenter.requestPrepare(prepare)
        openSettingsWindow?()
    }

    /// Onboarding finished: a `mac` key it minted becomes the card's key (a
    /// new key also clears an earlier Not Now; the same key changes
    /// nothing), then the card is read again.
    func recordRecoveryPhraseCardKey() {
        var memory = databaseKeyRecovery.cardStore.memory
        memory.record(databaseKeyRecovery.readSidecar())
        databaseKeyRecovery.cardStore.memory = memory
        refreshRecoveryPhraseCard()
    }

    /// Reads the sidecar and the recovery file again (Home appears, a
    /// create or forget finished).
    func refreshRecoveryPhraseCard() {
        let sidecar = databaseKeyRecovery.readSidecar()
        let recovery: RecoveryFileState = sidecar == nil ? .absent : databaseKeyRecovery.readFile()
        databaseKeyRecovery.homeCard = RecoveryPhraseHomeCard.make(
            sidecar: sidecar, recovery: recovery, onboardingDone: !needsOnboarding,
            memory: databaseKeyRecovery.cardStore.memory)
    }

    /// Create Recovery Phrase…: the card shows once, then Settings opens on
    /// the Prepare sheet.
    func createRecoveryPhraseFromHome() {
        dismissRecoveryPhraseCard()
        openDatabaseSettings(prepare: true)
    }

    /// Not Now: never again for this key.
    func dismissRecoveryPhraseCard() {
        databaseKeyRecovery.cardStore.memory.dismissed = true
        databaseKeyRecovery.homeCard = nil
    }

    /// The live workspace's `dbkey.json`: nil with no sidecar, or when the
    /// path or the file cannot be read (logged; the card then stays away).
    static func readLiveSidecar() -> DatabaseKeySidecar? {
        do {
            let path = try DatabaseManager.resolveDBPath()
            return try DatabaseKeySidecar.read(directory: URL(fileURLWithPath: path).deletingLastPathComponent())
        } catch {
            NSLog("[Watchtower] recovery phrase card: sidecar not read: %@", error.localizedDescription)
            return nil
        }
    }
}
