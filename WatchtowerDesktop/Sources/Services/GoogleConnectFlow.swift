import Foundation
import GRDB
import WatchtowerCore

/// Drives the combined Google connect: the user picks services via pre-checked
/// checkboxes (Google's own consent screen cannot pre-select scopes), then ONE
/// OAuth flow requests exactly the selected scopes — a single consent screen
/// listing precisely the access being granted. The CLI turns on the matching
/// global sync switches itself (`enableGoogleSyncSwitches`), so the daemon
/// actually syncs whatever was granted. A partial grant
/// (one checkbox left unticked on Google's screen) connects only the approved
/// service. Shared by the Calendar tab's connect screen and the Inbox banner.
@MainActor
@Observable
final class GoogleConnectFlow {
    /// One instance for the whole app: the Calendar tab and the Inbox banner
    /// must share the same `isRunning` latch, otherwise each surface can
    /// spawn its own login (and its own browser window) in parallel.
    static let shared = GoogleConnectFlow()

    let calendar = GoogleAuthService()
    let gmail = GmailAuthService()

    /// Scope selection shown as pre-checked checkboxes in the connect UI.
    var includeCalendar = true
    var includeGmail = true

    private(set) var isRunning = false
    var error: String?

    private var loginProcess: Process?
    /// Handle to the in-flight `connect()` Task — `cancel()` cancels this
    /// directly, closing the window between `connect()` starting and
    /// `loginProcess` actually being assigned (the account lookup below
    /// awaits a DB read before any process exists to terminate). Without
    /// this, a cancel() during that window found nothing to terminate, reset
    /// `isRunning` anyway, and let the in-flight Task launch the OAuth
    /// subprocess completely uncancellably — worse, the reset `isRunning`
    /// let a second `connect()` start a second, PARALLEL OAuth flow (N1).
    private(set) var connectTask: Task<Void, Never>?
    /// What a sign-in asks for: the selected services not connected when it starts.
    private struct Wanted {
        let calendar: Bool
        let gmail: Bool
    }

    /// Of the run in `connectTask`.
    @ObservationIgnored private var wanted: Wanted?
    /// The last daemon restart a sign-in asked for.
    @ObservationIgnored private(set) var restartTask: Task<Void, Never>?
    private var dbPool: DatabasePool?
    /// Called after each sign-in, however it ended: a cancelled one may have
    /// saved its account first. Injected by AppState, which outlives the tab.
    @ObservationIgnored var onSignInEnded: (() async -> Void)?

    /// A test gives a stand-in CLI and a daemon that is not restarted.
    @ObservationIgnored private let cliPath: () -> String?
    @ObservationIgnored private let restartDaemon: @Sendable () async -> Void
    @ObservationIgnored private let loginEnvironment: @Sendable () async -> [String: String]

    init(
        cliPath: @escaping () -> String? = Constants.findCLIPath,
        restartDaemon: @escaping @Sendable () async -> Void = { await DaemonManager.restartLoggingQueued() },
        loginEnvironment: @escaping @Sendable () async -> [String: String] = { await Constants.resolvedEnvironmentAsync() }
    ) {
        self.cliPath = cliPath
        self.restartDaemon = restartDaemon
        self.loginEnvironment = loginEnvironment
    }

    var fullyConnected: Bool { calendar.isConnected && gmail.isConnected }

    /// At least one still-disconnected service is selected.
    var hasSelection: Bool {
        (includeCalendar && !calendar.isConnected) || (includeGmail && !gmail.isConnected)
    }

    /// Wires DB access once AppState's pool is available. `shared` is
    /// constructed eagerly (`static let`), before any dbPool exists, so
    /// `calendar`/`gmail`'s DB-derived `isConnected` and `connect()`'s
    /// account lookup stay unavailable until this runs — called once from
    /// `AppState.initGoogleAccounts`, the same point its sibling
    /// `GoogleAccountsViewModel` gets its pool.
    func configure(dbPool: DatabasePool) {
        self.dbPool = dbPool
        calendar.configure(dbPool: dbPool)
        gmail.configure(dbPool: dbPool)
    }

    /// Re-read connection state (cheap DB read) so views can refresh on appear.
    func refresh() {
        calendar.checkStatus()
        gmail.checkStatus()
    }

    /// Builds the `google add`/`google login` args for `connect()` — pure and
    /// side-effect-free so the dispatch is directly testable without shelling
    /// out to a real process or a DB. An empty `accounts` list means this
    /// workspace has no Google account yet, so `google add` creates the first
    /// one outright. Otherwise a tap here widens the oldest surviving
    /// account's scopes via `google login --account <id>` — `accounts[0]`
    /// (ordered by id ASC, see `GoogleAccountQueries.fetchAll`) is that
    /// oldest account, matching the Go-side alias semantics in cmd/google.go's
    /// `resolveAccountOneForLogin`/`disconnectGoogleService`, which also
    /// always operate on the oldest surviving row. Connecting a second,
    /// independent account is a Connections → Google Accounts action
    /// (AddGoogleAccountView / GoogleAccountsViewModel.addAccount), not this flow.
    static func connectArgs(accounts: [GoogleAccount], wantCalendar: Bool, wantGmail: Bool) -> [String] {
        // --app-return: the CLI opens watchtower-auth:// once the browser step
        // is done, so macOS brings the app back to the foreground.
        var args = accounts.first.map { ["google", "login", "--account", String($0.id), "--app-return"] }
            ?? ["google", "add", "--app-return"]
        if wantCalendar { args.append("--calendar") }
        if wantGmail { args.append("--gmail") }
        return args
    }

    /// Runs `watchtower google add`/`google login` with flags for the
    /// selected services that are still missing — one browser consent for
    /// the whole selection.
    func connect() {
        guard !isRunning, hasSelection else { return }
        guard let cliPath = self.cliPath() else {
            error = "Watchtower CLI not found"
            return
        }

        let wanted = Wanted(
            calendar: includeCalendar && !calendar.isConnected, gmail: includeGmail && !gmail.isConnected)
        self.wanted = wanted

        isRunning = true
        error = nil

        connectTask = Task {
            // cancel() may already have fired before this task body even
            // started running (Task{} only schedules, it doesn't execute
            // inline) — bail before touching the DB or the CLI.
            guard !Task.isCancelled else { return }

            let accounts: [GoogleAccount]
            if let dbPool = self.dbPool {
                accounts = (try? await dbPool.read { db in try GoogleAccountQueries.fetchAll(db) }) ?? []
            } else {
                accounts = []
            }

            let environment = await loginEnvironment()

            // cancel() may also have fired during the DB read or the
            // environment await above — the only await points before the
            // process launches. Re-check here,
            // before constructing/launching the subprocess: MainActor's
            // serial executor can't interleave a cancel() call between this
            // check and `self.loginProcess = process` right below (no
            // further await in between), so either this sees the
            // cancellation and bails, or cancel() runs strictly after
            // loginProcess is set and terminates the live process instead.
            guard !Task.isCancelled else { return }

            let args = Self.connectArgs(accounts: accounts, wantCalendar: wanted.calendar, wantGmail: wanted.gmail)

            let process = Process()
            process.executableURL = URL(fileURLWithPath: cliPath)
            process.arguments = args
            process.environment = environment
            process.currentDirectoryURL = Constants.processWorkingDirectory()
            self.loginProcess = process

            let result = await Self.runProcess(process)
            await self.finishConnect(exitCode: result.exitCode, stderr: result.stderr, wanted: wanted)
        }
    }

    func cancel() {
        // Marks the in-flight Task cancelled FIRST — this is what stops it
        // from ever launching the subprocess if cancel() lands during the
        // pre-launch DB-read window (see connectTask's doc comment above),
        // not the process-termination below, which only covers the case
        // where a process already exists.
        if let run = connectTask, let wanted {
            run.cancel()
            // Once the CLI is gone, from a task that is not cancelled. The CLI
            // may have saved the account first: that is a finished connect.
            // `isRunning` and `error` may be a newer run's by then.
            Task {
                await run.value
                await readStatus()
                restartDaemonIfConnected(wanted)
                await onSignInEnded?()
            }
        }
        connectTask = nil
        if let process = loginProcess, process.isRunning {
            process.terminate()
        }
        loginProcess = nil
        isRunning = false
    }

    /// The end of a run nobody cancelled. A cancelled one writes nothing: its
    /// handles, `isRunning` and `error` were reset by `cancel()`, and may belong
    /// to a newer run. The handles stay until the reads are over, so that a
    /// Cancel meanwhile still finds this run.
    private func finishConnect(exitCode: Int32, stderr: String, wanted: Wanted) async {
        guard !Task.isCancelled else { return }
        await readStatus()
        guard !Task.isCancelled else { return }
        loginProcess = nil
        connectTask = nil

        if exitCode == 15 || exitCode == 9 {
            // SIGTERM/SIGKILL — user cancelled
        } else if exitCode != 0 {
            error = stderr.isEmpty ? "Login failed (exit \(exitCode))" : String(stderr.prefix(200))
        } else if (wanted.calendar && !calendar.isConnected) || (wanted.gmail && !gmail.isConnected) {
            // CLI exits 0 on a partial grant — surface what's still missing.
            error = "Some access wasn't granted — approve it on Google's consent screen and retry."
        }
        restartDaemonIfConnected(wanted)
        isRunning = false
        await onSignInEnded?()
    }

    /// Awaits the DB-derived status (not the fire-and-forget `refresh()`), so
    /// what follows sees exactly what the CLI just wrote — trust the DB, no
    /// Swift-side flag inference.
    private func readStatus() async {
        await calendar.checkStatusAsync()
        await gmail.checkStatusAsync()
    }

    /// On any granted service (even a partial grant), restarts the daemon:
    /// syncers are wired only at daemon startup, and a restart runs an
    /// immediate sync + AI pipeline cycle so data shows up right away.
    private func restartDaemonIfConnected(_ wanted: Wanted) {
        guard (wanted.calendar && calendar.isConnected) || (wanted.gmail && gmail.isConnected) else { return }
        restartTask = Task { await restartDaemon() }
    }

    /// Runs a pre-configured Process, draining stdout and stderr concurrently (`ProcessPipes`, SB3).
    nonisolated private static func runProcess(
        _ process: Process
    ) async -> (exitCode: Int32, stdout: String, stderr: String) {
        await ProcessPipes.run(process).trimmed
    }
}
