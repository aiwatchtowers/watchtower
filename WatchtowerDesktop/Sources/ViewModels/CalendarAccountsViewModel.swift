import Foundation
import GRDB
import WatchtowerCore

/// Drives the multi-account CalDAV/ICS calendar connections shown in
/// Connections → Calendar Accounts and the AddCalendarAccountView sheet. Unlike
/// Google Calendar (a single OAuth token file owned by `GoogleAuthService`),
/// each row here is a DB-backed `calendar_accounts` record — any number of
/// CalDAV servers plus secret ICS feeds side by side. Owned by AppState so the
/// accounts list and any in-flight connect survive navigating away from
/// Settings. Deliberate structural copy of `EmailAccountsViewModel` (house
/// pattern).
@MainActor
@Observable
final class CalendarAccountsViewModel {
    private(set) var accounts: [CalendarAccount] = []
    var isRunning = false
    var error: String?
    /// The last account read failed; nil once one succeeds. Only the read:
    /// an action's failure stays in `error` (the Connections tab's
    /// "Couldn't read accounts" reads this).
    private(set) var readError: String?
    /// `accounts` was read at least once; until then it says nothing.
    private(set) var hasRead = false
    @ObservationIgnored private var reads = ReadOrder()
    /// The rows `onAccountsChanged` last ran to its end for; nil = never.
    @ObservationIgnored private var toldRows: [CalendarAccount]?
    /// The last `refresh()` — held so tests can await it.
    @ObservationIgnored private(set) var refreshTask: Task<Void, Never>?

    private let dbPool: DatabasePool
    /// Resolves the CLI binary for `rename`; injectable so tests can run a stand-in.
    private let cliPath: () -> String?

    init(dbPool: DatabasePool, cliPath: @escaping () -> String? = Constants.findCLIPath) {
        self.dbPool = dbPool
        self.cliPath = cliPath
    }

    // MARK: - Refresh

    /// Called after the first good read and after one that changed `accounts`,
    /// not after every pass of the Meetings tab. Injected by AppState, which
    /// re-reads the connected sources the sidebar gates on.
    var onAccountsChanged: (() async throws -> Void)?

    /// Cross-process writes (the CLI subprocess, or the daemon's CalDAV/ICS
    /// syncers) don't fire GRDB's ValueObservation, so callers reload on
    /// appear / after a CLI call completes rather than observing live.
    func refresh() {
        refreshTask = Task { await refreshAsync() }
    }

    /// The awaitable body of `refresh()`, split out so tests can call it
    /// directly and observe `accounts` deterministically instead of racing a
    /// detached `Task`. The Meetings tab calls it every 15 s, so in `error` a
    /// read replaces and clears only what a failed read put there. One whose
    /// task was cancelled did not fail.
    func refreshAsync() async {
        let number = reads.begin()
        do {
            let rows = try await dbPool.read { db in try CalendarAccountQueries.fetchAll(db) }
            guard reads.end(number) else { return }
            if accounts != rows { accounts = rows }
            if !hasRead { hasRead = true }
            if readError != nil {
                if error == readError { error = nil }
                readError = nil
            }
            await tell(of: rows)
        } catch {
            guard !Task.isCancelled, reads.end(number) else { return }
            let text = "Failed to load accounts: \(error.localizedDescription)"
            if self.error == nil || self.error == readError { self.error = text }
            readError = text
        }
    }

    /// Rows count as told once the hook has run to its end, so one that failed,
    /// or stopped with a cancelled task, runs again after the next read.
    private func tell(of rows: [CalendarAccount]) async {
        guard toldRows != rows else { return }
        do {
            try await onAccountsChanged?()
            toldRows = rows
        } catch {
            guard !Task.isCancelled else { return }
            NSLog("CalendarAccountsViewModel: the change of accounts was not taken in: %@", "\(error)")
        }
    }

    // MARK: - Add CalDAV

    /// Adds a CalDAV calendar via `watchtower caldav add`. The app password is
    /// NEVER passed as a flag/argv — it's written to the subprocess's stdin
    /// pipe (plus a trailing newline), then the pipe is closed. Returns true
    /// on success so the caller can dismiss the connect sheet.
    @discardableResult
    func addCalDAV(url: String, username: String, password: String) async -> Bool {
        guard !isRunning else {
            error = "Another connection is already in progress."
            return false
        }
        guard let cliPath = Constants.findCLIPath() else {
            error = "Watchtower CLI not found"
            return false
        }

        isRunning = true
        error = nil

        let args = ["caldav", "add", "--url", url, "--username", username]

        let result = await Self.runCLI(path: cliPath, arguments: args, stdin: password + "\n")
        isRunning = false

        if result.exitCode == 0 {
            error = nil
            refresh()
            // Re-wire the daemon so the new calendar's first sync runs now.
            Task { await DaemonManager.restartLoggingQueued() }
            return true
        } else {
            error = result.stderr.isEmpty
                ? "Connect failed (exit \(result.exitCode))"
                : String(result.stderr.prefix(200))
            return false
        }
    }

    // MARK: - Add ICS feed

    /// Adds a secret ICS feed via `watchtower caldav add-ics`. The feed URL is
    /// a CREDENTIAL (Google's "Secret address in iCal format" grants read
    /// access to the whole calendar) — it goes to the subprocess's stdin,
    /// never argv, and is never stored in the DB row.
    @discardableResult
    func addICS(feedURL: String) async -> Bool {
        guard !isRunning else {
            error = "Another connection is already in progress."
            return false
        }
        guard let cliPath = Constants.findCLIPath() else {
            error = "Watchtower CLI not found"
            return false
        }

        isRunning = true
        error = nil

        let result = await Self.runCLI(path: cliPath, arguments: ["caldav", "add-ics"], stdin: feedURL + "\n")
        isRunning = false

        if result.exitCode == 0 {
            error = nil
            refresh()
            // Re-wire the daemon so the new feed's first sync runs now.
            Task { await DaemonManager.restartLoggingQueued() }
            return true
        } else {
            error = result.stderr.isEmpty
                ? "Connect failed (exit \(result.exitCode))"
                : String(result.stderr.prefix(200))
            return false
        }
    }

    // MARK: - Rename

    /// Renames account `accountID` via `watchtower caldav rename` — CalDAV or ICS
    /// (`AccountRename`). No daemon restart: the syncer re-reads the label
    /// on its next cycle.
    func rename(accountID: Int, to name: String) async {
        guard !isRunning else {
            error = "Another connection is already in progress."
            return
        }
        error = await AccountRename.run(source: "caldav", id: accountID, name: name, cliPath: cliPath())
        if error == nil { await refreshAsync() }
    }

    // MARK: - Remove

    /// Builds the CLI args to disconnect `account` — `caldav remove <id>` for
    /// both providers (the CLI keys off the DB row, not a subcommand split).
    /// Pure and side-effect-free so the dispatch is directly testable without
    /// shelling out to a real process.
    static func removeArgs(for account: CalendarAccount) -> [String] {
        ["caldav", "remove", String(account.id)]
    }

    func remove(_ account: CalendarAccount) async {
        guard !isRunning else {
            error = "Another connection is already in progress."
            return
        }
        guard let cliPath = Constants.findCLIPath() else {
            error = "Watchtower CLI not found"
            return
        }
        let args = Self.removeArgs(for: account)

        isRunning = true
        error = nil

        let result = await Self.runCLI(path: cliPath, arguments: args)
        isRunning = false

        if result.exitCode == 0 {
            error = nil
            refresh()
            // Restart so the daemon drops the removed account's syncer.
            Task { await DaemonManager.restartLoggingQueued() }
        } else {
            error = result.stderr.isEmpty
                ? "Remove failed (exit \(result.exitCode))"
                : String(result.stderr.prefix(200))
        }
    }

    // MARK: - CLI Helpers

    nonisolated private static func runCLI(
        path: String,
        arguments: [String],
        stdin: String? = nil
    ) async -> (exitCode: Int32, stdout: String, stderr: String) {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: path)
        process.arguments = arguments
        process.environment = await Constants.resolvedEnvironmentAsync()
        process.currentDirectoryURL = Constants.processWorkingDirectory()
        if stdin != nil {
            process.standardInput = Pipe()
        }
        return await runProcess(process, stdin: stdin)
    }

    /// Runs a pre-configured Process, draining stdout and stderr concurrently
    /// (`ProcessPipes`, SB3). If `stdin` is provided, `process.standardInput` must
    /// already be a `Pipe` (see `runCLI` above) — the string is written to its
    /// `fileHandleForWriting` and the pipe is closed before draining output,
    /// which is how the CalDAV password / secret ICS URL reaches the
    /// subprocess without ever touching argv.
    nonisolated private static func runProcess(
        _ process: Process,
        stdin: String? = nil
    ) async -> (exitCode: Int32, stdout: String, stderr: String) {
        await ProcessPipes.run(process, stdin: stdin).trimmed
    }
}
