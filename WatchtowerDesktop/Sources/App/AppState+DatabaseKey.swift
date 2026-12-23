import Foundation
import WatchtowerCore

/// Which open met a key failure; Try Again and Check Again re-run the same one.
enum DatabaseKeyFailureSource: Equatable {
    /// The launch's `migrateCompactOpen` (`openDatabaseAndStartDaemon`).
    case launch
    /// Onboarding's `openDatabaseForOnboarding` (Goals' Continue, the finish,
    /// the Connect step's retry).
    case onboarding
}

/// Why `openDatabaseForOnboarding` did not open the database.
enum OnboardingDatabaseOpenFailure: Equatable {
    /// Any other error, as text (`localizedDescription`).
    case message(String)
    /// The key did not open it: the key screen shows (`databaseKeyFailure`).
    case key(DatabaseKeyFailure)

    /// The text a step shows under its buttons; nil for a key failure.
    var message: String? {
        if case .message(let text) = self { return text }
        return nil
    }

    /// Onboarding's step error line; nil for a key failure.
    var stepError: String? {
        message.map { "Could not open the database: \($0)" }
    }
}

/// The key screen's recovery file and the Enter recovery phrase sheet (spec
/// §5.8, §8). The sheet's model lives here, in AppState, so an unlock that
/// is running survives the view. It also holds Settings → System →
/// Database's center (`AppState.databaseRecoveryCenter`), one for the app's
/// life.
@MainActor
struct DatabaseKeyRecovery {
    /// The workspace's `dbkey.recovery`, read each time the key screen shows
    /// (a key failure, Check Again) and when the sheet closes for a re-read;
    /// after a re-read, the CLI's verdict when the header alone reads ready.
    var file = RecoveryFileState.absent
    /// The open sheet's model; nil when no sheet shows.
    var unlock: RecoveryUnlockModel?
    /// Continue's reopen (`retryDatabaseKeyOpen`), kept so tests can await it.
    var reopen: Task<Void, Never>?
    /// Seams: the file read and the CLI.
    var readFile: @MainActor () -> RecoveryFileState = { AppState.readRecoveryFileState() }
    var cli: @MainActor () -> (any RecoveryCLI)? = { RecoveryCLIRunner.makeDefault() }
    /// Choose recovery file…: the open panel, the copy into the workspace,
    /// and why the last pick was refused.
    var pickFile: @MainActor () -> URL? = { RecoveryFilePanels.choose() }
    var installFile: @MainActor (URL) throws -> Void = { try AppState.installRecoveryFile(from: $0) }
    var chooseFileError: String?
    /// Deletes the files a pick replaced; never the live workspace's under
    /// XCTest.
    var discardReplacedFiles: @MainActor () -> Void = {
        if !AppState.runsUnderXCTest { AppState.discardReplacedRecoveryFiles() }
    }
    /// Prepare to move and Forget (Settings → System → Database).
    let settingsCenter = DatabaseRecoveryCenter(cli: InstalledRecoveryCLI(), pasteboard: GeneralConcealedPasteboard())
    /// Home's recovery phrase card (AppState+RecoveryPhraseCard.swift): the
    /// card as last read, its per-install memory, and the sidecar read.
    var homeCard: RecoveryPhraseHomeCard?
    /// Tests' store; nil reads Home's defaults (`AppState.recoveryCardStore`).
    var cardStore: RecoveryPhraseCardStore?
    /// Never the live workspace's under XCTest: a test that finishes
    /// onboarding on a plain AppState reads nothing of this Mac's.
    var readSidecar: @MainActor () -> DatabaseKeySidecar? = {
        AppState.runsUnderXCTest ? nil : AppState.readLiveSidecar()
    }
}

/// The key screen's actions (spec §8). Nothing here writes the Keychain or a
/// key file: Start fresh and the recovery unlock run the CLI.
extension AppState {
    /// Settings → System → Database's center: owned here, so a phrase on
    /// screen survives closing Settings.
    var databaseRecoveryCenter: DatabaseRecoveryCenter { databaseKeyRecovery.settingsCenter }

    /// Shows the key screen for `failure`, met by the `source` open, and
    /// reads the recovery file that picks its variant. An unfinished
    /// encryption (R9) offers Restore Unencrypted Copy… only in the swapped
    /// state and only when the launch's `--check` reported `restore_offered`
    /// (spec §6.5); the key screen, not the encryption's failed notice,
    /// answers that state (spec §6.6), so the notice goes.
    func showDatabaseKeyScreen(_ failure: DatabaseKeyFailure, source: DatabaseKeyFailureSource) {
        var failure = failure
        if case .encryptionUnfinished(let swapped, _) = failure {
            let offered = swapped && databaseEncryption.lastCheck?.restoreOffered == true
            failure = .encryptionUnfinished(swapped: swapped, restoreOffered: offered)
            databaseEncryption.dismissNotice()
        }
        NSLog("[Watchtower] the database's key did not open it (%@): %@", "\(source)", "\(failure)")
        databaseKeyFailure = failure
        databaseKeyFailureSource = source
        refreshDatabaseRecoveryFile()
    }

    /// The key screen's text and buttons.
    var databaseKeyScreenModel: DatabaseKeyScreenModel? {
        databaseKeyFailure.map { DatabaseKeyScreenModel(failure: $0, recovery: databaseKeyRecovery.file) }
    }

    func refreshDatabaseRecoveryFile() {
        databaseKeyRecovery.file = databaseKeyRecovery.readFile()
    }

    /// The live workspace's recovery file, checked against its sidecar. The
    /// key screen shows after this database failed to open, so its path
    /// resolves; if it does not, the screen shows the no-file variant.
    static func readRecoveryFileState() -> RecoveryFileState {
        do {
            let (directory, keyID) = try recoveryFileLocation()
            return DatabaseRecoveryFile.inspect(directory: directory, sidecarKeyID: keyID)
        } catch {
            NSLog("[Watchtower] recovery file not read: %@", error.localizedDescription)
            return .absent
        }
    }

    /// The live workspace's folder and its sidecar's key id. A damaged
    /// sidecar has no key id to compare: the header rules still apply.
    private static func recoveryFileLocation() throws -> (directory: URL, keyID: String?) {
        let directory = URL(fileURLWithPath: try DatabaseManager.resolveDBPath()).deletingLastPathComponent()
        return (directory, (try? DatabaseKeySidecar.read(directory: directory))??.keyID)
    }

    /// Save Recovery File…: the live workspace's file to the picked place.
    static func saveRecoveryFile(to destination: URL) throws {
        let (directory, keyID) = try recoveryFileLocation()
        try DatabaseRecoveryFile.save(from: directory, sidecarKeyID: keyID, to: destination)
    }

    static func installRecoveryFile(from source: URL) throws {
        let (directory, keyID) = try recoveryFileLocation()
        try DatabaseRecoveryFile.install(from: source, into: directory, sidecarKeyID: keyID)
    }

    static func discardReplacedRecoveryFiles() {
        do {
            DatabaseRecoveryFile.discardReplaced(in: try recoveryFileLocation().directory)
        } catch {
            NSLog("[Watchtower] replaced recovery files not removed: %@", error.localizedDescription)
        }
    }

    /// Choose recovery file…: checks the picked file, puts it in the
    /// workspace and asks for its phrase right away. A refused file changes
    /// nothing; its sentence shows under the buttons.
    func chooseRecoveryFile() {
        guard databaseKeyFailure == .keyMissing, !isDatabaseKeyActionRunning,
              databaseKeyRecovery.unlock == nil, let source = databaseKeyRecovery.pickFile() else { return }
        startFreshError = nil
        databaseKeyRecovery.chooseFileError = nil
        do {
            try databaseKeyRecovery.installFile(source)
        } catch {
            databaseKeyRecovery.chooseFileError = DatabaseRecoveryFile.message(for: error)
            return
        }
        refreshDatabaseRecoveryFile()
        openRecoveryUnlock()
    }

    /// Enter recovery phrase…: only for a missing key with a ready file.
    func openRecoveryUnlock() {
        guard databaseKeyFailure == .keyMissing, case .ready = databaseKeyRecovery.file,
              databaseKeyRecovery.unlock == nil else { return }
        let cli = databaseKeyRecovery.cli() ?? MissingRecoveryCLI()
        databaseKeyRecovery.unlock = RecoveryUnlockModel(cli: cli) { [weak self] close in
            self?.closeRecoveryUnlock(close)
        }
    }

    /// The sheet asked to close: a re-read code reads the file again (the
    /// screen's variant follows, the CLI's verdict over a file that still
    /// reads as ready), Continue reopens the database (its success
    /// clears the failure).
    func closeRecoveryUnlock(_ close: RecoveryUnlockModel.Close) {
        databaseKeyRecovery.unlock = nil
        switch close {
        case .cancelled:
            break
        case .reread(let verdict):
            // The file is read again; if it still reads as ready, the CLI's
            // verdict wins (a key id that matches but a key that opens
            // nothing is `other_key`), so the screen never offers the same
            // phrase entry again with no word of why.
            let read = databaseKeyRecovery.readFile()
            if case .ready = read {
                databaseKeyRecovery.file = verdict
            } else {
                databaseKeyRecovery.file = read
            }
        case .wrongKey:
            // The key loads but does not open the file: the wrong-key
            // variant (Start fresh, Report a Problem…), never the sheet again.
            databaseKeyFailure = .wrongKey
        case .reopen:
            databaseKeyRecovery.discardReplacedFiles()
            databaseKeyRecovery.reopen = Task { [weak self] in await self?.retryDatabaseKeyOpen() }
        }
    }

    /// The sheet went away without its own button (Escape): the phrase goes.
    func dismissRecoveryUnlock() {
        databaseKeyRecovery.unlock?.dismissed()
        databaseKeyRecovery.unlock = nil
    }

    /// Try Again and Check Again: re-runs the open that failed. Its success
    /// clears the failure (and the launch's starts the daemon, onboarding's
    /// starts it as before); another key failure shows its own variant; any
    /// other error takes that open's usual path.
    func retryDatabaseKeyOpen() async {
        guard databaseKeyFailure != nil, !isDatabaseKeyActionRunning else { return }
        isDatabaseKeyActionRunning = true
        defer { isDatabaseKeyActionRunning = false }
        startFreshError = nil
        databaseKeyRecovery.chooseFileError = nil
        databaseRestore.clearError()
        switch databaseKeyFailureSource {
        case .launch:
            await openDatabaseAndStartDaemon()
        case .onboarding:
            if let failure = await openDatabaseForOnboarding(), case .message = failure {
                databaseKeyFailure = nil
                showOnboardingOpenFailure(failure)
            }
        }
    }

    /// Start fresh, after its confirm: `watchtower db start-fresh --json`
    /// sets the database and its key files aside (never deletes them), then
    /// onboarding runs from its first step, whichever open failed — a
    /// finished install's `.complete` included — and Goals' Continue mints
    /// the new key through `workspace init`. On a refusal or failure the key
    /// screen stays with the CLI's sentence and nothing else changes. Only a
    /// lost key offers it.
    func startFreshFromKeyScreen() async {
        guard let failure = databaseKeyFailure, failure.offersStartFresh, !isDatabaseKeyActionRunning else { return }
        isDatabaseKeyActionRunning = true
        defer { isDatabaseKeyActionRunning = false }
        startFreshError = nil
        databaseKeyRecovery.chooseFileError = nil
        switch await runStartFresh() {
        case let .failed(code, message):
            NSLog("[Watchtower] start fresh did not go through (%@): %@", code, message)
            startFreshError = message
        case .setAside(let names):
            NSLog("[Watchtower] start fresh set aside: %@", names.joined(separator: ", "))
            databaseManager = nil
            databaseKeyFailure = nil
            ambiguousWorkspaces = []
            clearOnboardingStepError()
            onboarding.goTo(.purpose)
            await reconcileOnboarding(dbPool: nil)
            // Nothing is connected without a database.
            featureVisibility.connectedSources = .none
        }
    }

    private func runStartFresh() async -> DatabaseStartFreshResult {
        guard let runner = startFreshRunner() else {
            return .failed(code: "failed", message: "Watchtower couldn't start fresh: the watchtower command was not found.")
        }
        do {
            let result = try await runner.capture(args: ["db", "start-fresh", "--json"], timeout: 60)
            return DatabaseStartFreshResult(stdout: result.stdout, exitCode: result.exitCode, stderr: result.stderr)
        } catch {
            return .failed(code: "failed", message: "Watchtower couldn't start fresh: \(error.localizedDescription)")
        }
    }

    /// The tray's Sync Now: a no-op while the key screen shows, and while
    /// the launch's encryption step runs (the CLI would open the database
    /// the step is swapping).
    func syncNowFromTray() async {
        guard databaseKeyFailure == nil else {
            NSLog("[Watchtower] Sync Now skipped: the database's key did not open it")
            return
        }
        guard !databaseEncryptionInProgress else {
            NSLog("[Watchtower] Sync Now skipped: the launch's database encryption is running")
            return
        }
        await traySyncNow()
    }
}

/// The sheet's CLI when no `watchtower` binary is found: every verb answers
/// with a sentence, so the sheet says why instead of doing nothing.
private struct MissingRecoveryCLI: RecoveryCLI {
    private static let failure = RecoveryCLIError.launch("Watchtower couldn't unlock: the watchtower command was not found.")

    func create() async throws -> RecoveryCreateAnswer { throw Self.failure }
    func forget() async throws -> RecoveryForgetAnswer { throw Self.failure }
    func unlock(phrase: String) async throws -> RecoveryUnlockAnswer { throw Self.failure }
}
