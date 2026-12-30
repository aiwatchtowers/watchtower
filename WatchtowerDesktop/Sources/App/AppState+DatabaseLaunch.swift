import Foundation
import WatchtowerCore

extension DatabaseCompactionStep {
    /// The step over the real CLI and daemon.
    static func production() -> DatabaseCompactionStep {
        DatabaseCompactionStep(
            cli: ProcessCompactionCLI(),
            stopDaemon: { await DaemonManager.stopDaemonBounded() },
            sleep: { try? await Task.sleep(for: $0) },
            log: { NSLog("[Watchtower] %@", $0) }
        )
    }
}

extension DatabaseEncryptionStep {
    /// The step over the real CLI and daemon. The sleep suspends: a sleep
    /// that returns at once would spin the ticker on the main actor.
    static func production() -> DatabaseEncryptionStep {
        DatabaseEncryptionStep(
            cli: ProcessEncryptionCLI(),
            stopDaemon: { await DaemonManager.stopDaemonBounded() },
            sleep: { try? await Task.sleep(for: $0) },
            log: { NSLog("[Watchtower] %@", $0) }
        )
    }
}

extension AppState {
    /// The launch's database steps (#850, spec D5; db encryption spec §6.1):
    /// migrate, then the one-time encryption step, then the compaction step
    /// (both need the schema current and the pool not yet open; neither
    /// fails the launch), then open. Off the concurrency pool: the migrate
    /// child may run for up to 30 s (see ProcessPipes). Daemon starts are
    /// gated from before the migration to the open. Try Again runs it
    /// again: the encryption step is a fresh one (`renewDatabaseEncryption`),
    /// compaction runs once per launch.
    func migrateCompactOpen() async -> Result<DatabaseManager, any Error> {
        launchDatabaseStepsRunning = true
        defer { launchDatabaseStepsRunning = false }
        renewDatabaseEncryption()
        await ProcessPipes.offPool { [migrateDatabase] in migrateDatabase() }
        let resolveDBPath = launchStepsDBPathOverride ?? Self.resolveLaunchStepsDBPath
        if !quitDuringLaunchDatabaseSteps {
            await databaseEncryption.run(resolveDBPath: resolveDBPath)
            // Now, before a Try Again replaces the step: only its notice
            // carries over to the new one.
            if let done = databaseEncryption.done { encryptionDone.record(done) }
        }
        if !quitDuringLaunchDatabaseSteps {
            await databaseCompaction.run(resolveDBPath: resolveDBPath)
        }
        return await ProcessPipes.offPool { [openDatabase] in Result { try openDatabase() } }
    }

    /// A finished encryption step is replaced by a fresh one, so a re-run of
    /// the launch's steps runs `db encrypt` again; the notice it still shows
    /// carries over, and whether it stopped the daemon is remembered.
    func renewDatabaseEncryption() {
        guard databaseEncryption.phase == .finished else { return }
        let next = makeDatabaseEncryption()
        next.carryOverNotice(from: databaseEncryption)
        earlierEncryptionStoppedDaemon = earlierEncryptionStoppedDaemon || databaseEncryption.stoppedDaemon
        next.serializeDaemonStop = queuedDaemonStop
        databaseEncryption = next
    }

    /// Opens the database for onboarding's Connect step, whose account
    /// sheets need the account view models — on a fresh install launch could
    /// not open it (no workspace until Goals' Continue). Only what the steps
    /// need (`wireOnboardingDatabase`); completion wires the rest. A no-op
    /// when the database is open; concurrent calls share one open. Returns
    /// the failure, nil on success. A key failure (the database `workspace
    /// init` created cannot be unlocked: a locked Keychain, a build without
    /// the entitlement, a copied-in `dbkey.json`) sets `databaseKeyFailure`,
    /// so the key screen shows in place of onboarding, and never wires the
    /// database or starts the daemon.
    func openDatabaseForOnboarding() async -> OnboardingDatabaseOpenFailure? {
        if databaseManager != nil { return nil }
        if let onboardingDatabaseOpen { return await onboardingDatabaseOpen.value }
        let open = Task<OnboardingDatabaseOpenFailure?, Never> { [migrateDatabase, openDatabase] in
            let opened = await ProcessPipes.offPool {
                migrateDatabase()
                return Result { try openDatabase() }
            }
            switch opened {
            case .failure(let keyFailure as DatabaseKeyFailure):
                showDatabaseKeyScreen(keyFailure, source: .onboarding)
                return .key(keyFailure)
            case .failure(let error):
                return .message(error.localizedDescription)
            case .success(let manager):
                databaseKeyFailure = nil
                await wireOnboardingDatabase(manager)
                startAgentBrowser(dbPool: manager.dbPool)
                // A fresh install now has the workspace its launch lacked:
                // the daemon starts, without sync until onboarding finishes.
                // An open inside the finish leaves it to the finish's start.
                if !isFinishingOnboarding { startDaemonIfDown(caller: "openDatabaseForOnboarding") }
                return nil
            }
        }
        onboardingDatabaseOpen = open
        let failure = await open.value
        onboardingDatabaseOpen = nil
        return failure
    }

    /// What onboarding's steps need once the database is open: the database
    /// itself, the owner, the connected sources and the account view models
    /// behind the Connect sheets. Nothing here asks macOS for anything.
    func wireOnboardingDatabase(_ manager: DatabaseManager) async {
        // Before any view model: an id of another database is gone before one is chosen.
        streamDeckWorkbench?.databaseOpened(path: manager.dbPool.path)
        databaseManager = manager
        errorMessage = nil
        await refreshOwner()
        await refreshConnectedSources()
        guard slackAccountsViewModel == nil else { return }
        initEmailAccounts(dbPool: manager.dbPool)
        initCalendarAccounts(dbPool: manager.dbPool)
        initGoogleAccounts(dbPool: manager.dbPool)
        initSlackAccountsAndConnectFlow(dbPool: manager.dbPool)
        initJiraAccounts(dbPool: manager.dbPool)
        linearAccountsViewModel = .started { [weak self] in await self?.accountsChanged() }
    }

    /// The live database path for the encryption and compaction steps. No
    /// database yet (a fresh install) is silent; any other resolve error is
    /// logged before the step skips.
    nonisolated static func resolveLaunchStepsDBPath() throws -> String {
        do {
            return try DatabaseManager.resolveDBPath()
        } catch WatchtowerDatabaseError.databaseNotFound {
            throw WatchtowerDatabaseError.databaseNotFound
        } catch {
            NSLog("[Watchtower] the launch's database step skipped: %@", error.localizedDescription)
            throw error
        }
    }

    /// The launch steps' daemon stops run on the start queue, after any
    /// start already running (#850); the restore's reopen is Try Again's.
    func wireDatabaseCompaction() {
        databaseCompaction.serializeDaemonStop = queuedDaemonStop
        databaseEncryption.serializeDaemonStop = queuedDaemonStop
        databaseRestore.reopen = { [weak self] in await self?.retryDatabaseKeyOpen() }
        encryptionDone.readSidecar = { [weak self] in self?.databaseKeyRecovery.readSidecar() }
        encryptionDone.openPrepare = { [weak self] in self?.openDatabaseSettings(prepare: true) }
    }

    /// A launch step's daemon stop, queued behind any start already running.
    var queuedDaemonStop: @MainActor (_ stop: @escaping @Sendable () async -> Void) async -> Void {
        { [weak self] stop in
            guard let self else { return await stop() }
            await self.enqueueDaemonStart { await stop() }.value
        }
    }

    /// `initialize()` when the database could not be opened: on a fresh
    /// install (no workspace yet) that is onboarding's starting point. A key
    /// failure shows the key screen instead and stops there: onboarding is
    /// never reconciled (it would run `workspace init` over the workspace
    /// whose key is lost) and no daemon is brought back.
    func handleLaunchDatabaseFailure(_ error: Error) async {
        print("[AppState] database open failed: \(error.localizedDescription)")
        errorMessage = error.localizedDescription
        databaseManager = nil
        if let keyFailure = error as? DatabaseKeyFailure {
            ambiguousWorkspaces = []
            showDatabaseKeyScreen(keyFailure, source: .launch)
            isLoading = false
            return
        }
        databaseKeyFailure = nil
        if case WatchtowerDatabaseError.ambiguousWorkspace(let names) = error {
            ambiguousWorkspaces = names
        } else {
            ambiguousWorkspaces = []
        }
        // No DB available — if state machine not complete, onboarding needed
        await reconcileOnboarding(dbPool: nil)
        if needsOnboarding {
            // Nothing is connected without a database; only the sidebar of
            // a finished install keeps failing open.
            featureVisibility.connectedSources = .none
        }
        isLoading = false
        restoreDaemonStoppedForCompaction()
    }

    /// A launch that does not reach `ensureDaemonRunning` (the database did
    /// not open) brings the daemon back when onboarding was already complete
    /// and either the encryption or the compaction step stopped it (this
    /// launch's or one Try Again replaced) or a restart was refused
    /// during the steps. A refused restart restarts here, so the daemon reads
    /// the config saved meanwhile; a stop alone only starts. Not after a quit.
    /// A launch that lands in onboarding with a database never had onboarding
    /// complete (`reconcileOnboarding` keeps a complete step), so it needs no
    /// restore.
    func restoreDaemonStoppedForCompaction() {
        let deferredRestart = deferredRestartDuringLaunch
        deferredRestartDuringLaunch = false
        let stepStoppedDaemon = databaseCompaction.stoppedDaemon || databaseEncryption.stoppedDaemon
            || earlierEncryptionStoppedDaemon
        guard stepStoppedDaemon || deferredRestart,
              !needsOnboarding, !quitDuringLaunchDatabaseSteps else { return }
        NSLog("[Watchtower] bringing back the daemon the launch's database steps held off")
        bringUpDaemonInBackground(startOnly: !deferredRestart)
    }

    /// While the launch's database steps run — from before the migration to
    /// the open, the encryption and compaction steps included (#850, spec
    /// D5; db encryption spec §6.1) — every daemon start, restart and
    /// stop-then-start is a no-op: a step may stop the daemon for
    /// `db encrypt` or `VACUUM`, and the launch's own `ensureDaemonRunning` starts
    /// it once the steps end. A refused restart (`restartOnChain`,
    /// `bringUpDaemonInBackground`) is remembered for the restore after a
    /// failed open. A quit that landed before or during the step keeps them
    /// off too, and so does the key screen (`databaseKeyFailure`): no daemon
    /// runs against a database its key did not open. Logs the refused
    /// `caller`. The account view models'
    /// `restartLoggingQueued` is exempt: they are built after the database
    /// opens.
    func daemonStartBlocked(_ caller: String) -> Bool {
        if stoppingForGood {
            NSLog("[Watchtower] %@ skipped: the app is quitting or wiping its data", caller)
            return true
        }
        if databaseKeyFailure != nil {
            NSLog("[Watchtower] %@ skipped: the database's key did not open it", caller)
            return true
        }
        guard launchDatabaseStepsRunning || databaseEncryptionInProgress || databaseCompactionInProgress
            || quitDuringLaunchDatabaseSteps else { return false }
        NSLog("[Watchtower] %@ skipped: the launch's database steps are running", caller)
        if caller == "restartOnChain" || caller == "bringUpDaemonInBackground" {
            deferredRestartDuringLaunch = true
        }
        return true
    }

    /// The quit sequence's launch-steps hook, before it stops the daemon: a
    /// running `--check`, `db encrypt`, `db compact` or the key screen's
    /// `db encrypt --restore-plaintext` child gets SIGTERM (SIGKILL if it
    /// has not exited after its grace) so it does not outlive the app, and
    /// the launch neither runs the rest of the steps nor starts the daemon
    /// afterwards. A cut-short restore resumes from its marker at the next
    /// launch. The steps' part is a no-op once both have finished.
    func terminateLaunchDatabaseStepsForQuit() async {
        await databaseRestore.terminateForQuit()
        guard databaseEncryption.phase != .finished || databaseCompaction.phase != .finished else { return }
        quitDuringLaunchDatabaseSteps = true
        await databaseEncryption.terminateForQuit()
        await databaseCompaction.terminateForQuit()
    }
}

extension AppState {
    /// The launch's database steps, then the daemon (after the encryption
    /// and compaction steps; `--no-sync` until onboarding finishes). A fresh install has no
    /// workspace yet: `openDatabaseForOnboarding` starts it.
    func openDatabaseAndStartDaemon() async {
        do {
            let manager = try await migrateCompactOpen().get()
            ambiguousWorkspaces = []
            databaseKeyFailure = nil
            // Before the splash hides, so Day Plan / Briefings never flash
            // the no-owner state on an install that has one.
            await wireOnboardingDatabase(manager)
            await reconcileOnboarding(dbPool: manager.dbPool)
            profileComplete = !needsOnboarding
            // Pre-load sidebar badge counts so they're already visible when the splash hides.
            // Skipped when onboarding is needed — the onboarding view replaces the sidebar entirely.
            if !needsOnboarding {
                initAutomations(dbPool: manager.dbPool)
                await loadSidebarCounts(manager.dbPool)
            }
            isLoading = false
            // The done notice of an earlier launch's encryption lists the
            // plaintext backups again (nothing runs without one).
            Task { await encryptionDone.refreshCopies() }
            // During onboarding only the account view models run (above):
            // the rest (watchers that ask for notification permission,
            // meeting reminders, polling) waits for completeOnboarding().
            if !needsOnboarding {
                wireAppDatabase(manager)
                autoDownloadTranscriptionModel()
            } else {
                // An onboarding the last launch did not finish: its connect
                // assistant needs the browser as well.
                startAgentBrowser(dbPool: manager.dbPool)
            }
            // The daemon's cycle generates everything itself: a launch needs
            // nothing more than a fresh daemon of the current binary.
            ensureDaemonRunning(noSync: daemonRunsWithoutSync)
        } catch {
            await handleLaunchDatabaseFailure(error)
        }
    }
}
