import Foundation
import WatchtowerCore

/// Home's one-time recovery phrase card (spec §8.1 "Home card", O7 (b)) and
/// the route to Settings → System → Database with the Prepare sheet open.
extension AppState {
    /// Home's Create Recovery Phrase… asked for the Prepare sheet, and the
    /// Database section has not answered yet.
    var databaseSettingsPrepareRequested: Bool { databaseRecoveryCenter.prepareRequested }

    /// The card's memory, in Home's defaults (`homeDefaultsOverride` in
    /// tests, as Getting ready's), unless a test passes its own store.
    var recoveryCardStore: RecoveryPhraseCardStore {
        databaseKeyRecovery.cardStore ?? RecoveryPhraseCardStore(defaults: homeDefaultsOverride ?? .standard)
    }

    /// Settings on its System tab; with `prepare`, the Database section
    /// opens the Prepare sheet once it has read its lines.
    func openDatabaseSettings(prepare: Bool) {
        settingsTab = .system
        databaseRecoveryCenter.requestPrepare(prepare)
        openSettingsWindow?()
    }

    /// A re-run of onboarding starts: the key it starts on (nil with no
    /// sidecar), so its finish on the same key records nothing (spec §8.1
    /// "Home card", Stage 3 note). A first run and the onboarding after
    /// Start fresh start with no key.
    func rememberOnboardingStartKey() {
        onboardingStartKeyID = databaseKeyRecovery.readSidecar()?.keyID
    }

    /// Onboarding finished: a `mac` key it minted (not the one it started
    /// with) becomes the card's key (a new key also clears an earlier Not
    /// Now; the same key changes nothing), then the card is read again.
    func recordRecoveryPhraseCardKey() {
        let startKeyID = onboardingStartKeyID
        onboardingStartKeyID = nil
        let store = recoveryCardStore
        var memory = store.memory
        memory.record(databaseKeyRecovery.readSidecar(), startedWith: startKeyID)
        // Written only when it changed: most finishes record nothing.
        if memory != store.memory { store.memory = memory }
        refreshRecoveryPhraseCard()
    }

    /// Reads the sidecar and the recovery file again (Home appears, a
    /// create or forget finished).
    func refreshRecoveryPhraseCard() {
        let sidecar = databaseKeyRecovery.readSidecar()
        let recovery: RecoveryFileState = sidecar == nil ? .absent : databaseKeyRecovery.readFile()
        databaseKeyRecovery.homeCard = RecoveryPhraseHomeCard.make(
            sidecar: sidecar, recovery: recovery, onboardingDone: !needsOnboarding,
            memory: recoveryCardStore.memory)
    }

    /// Create Recovery Phrase…: the card shows once, then Settings opens on
    /// the Prepare sheet.
    func createRecoveryPhraseFromHome() {
        dismissRecoveryPhraseCard()
        openDatabaseSettings(prepare: true)
    }

    /// Not Now: never again for this key.
    func dismissRecoveryPhraseCard() {
        recoveryCardStore.memory.dismissed = true
        databaseKeyRecovery.homeCard = nil
    }

    /// The live workspace's `dbkey.json`: nil with no sidecar, or when the
    /// path cannot be resolved or the file read (logged; the card then
    /// stays away).
    static func readLiveSidecar() -> DatabaseKeySidecar? {
        do {
            return readSidecar(databasePath: try DatabaseManager.resolveDBPath())
        } catch {
            NSLog("[Watchtower] recovery phrase card: database path not resolved: %@", error.localizedDescription)
            return nil
        }
    }

    /// The `dbkey.json` beside the database at `databasePath`: nil when there
    /// is none, or when it cannot be read or trusted (logged).
    static func readSidecar(databasePath: String) -> DatabaseKeySidecar? {
        do {
            return try DatabaseKeySidecar.read(directory: URL(fileURLWithPath: databasePath).deletingLastPathComponent())
        } catch {
            NSLog("[Watchtower] recovery phrase card: sidecar not read: %@", error.localizedDescription)
            return nil
        }
    }
}
