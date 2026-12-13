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

/// The key screen's actions (spec §8). Nothing here writes the Keychain: the
/// only write, Start fresh, runs the CLI.
extension AppState {
    /// Shows the key screen for `failure`, met by the `source` open.
    func showDatabaseKeyScreen(_ failure: DatabaseKeyFailure, source: DatabaseKeyFailureSource) {
        NSLog("[Watchtower] the database's key did not open it (%@): %@", "\(source)", "\(failure)")
        databaseKeyFailure = failure
        databaseKeyFailureSource = source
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

    /// The tray's Sync Now: a no-op while the key screen shows.
    func syncNowFromTray() async {
        guard databaseKeyFailure == nil else {
            NSLog("[Watchtower] Sync Now skipped: the database's key did not open it")
            return
        }
        await traySyncNow()
    }
}
