import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Covers `GoogleConnectFlow.connectArgs` — the pure dispatch (I2/I3) that
/// decides `google add` (no accounts yet) vs `google login --account <id>`
/// (widen the oldest existing account) without shelling out to a real
/// process or touching a DB, mirroring `GoogleAccountsViewModel.addArgs`/
/// `loginArgs`'s existing test style.
@MainActor
final class GoogleConnectFlowTests: XCTestCase {

    private func makeAccount(id: Int64, email: String) throws -> GoogleAccount {
        let (manager, _) = try TestDatabase.createDatabaseManager()
        let pool = manager.dbPool
        try pool.write { db in
            try db.execute(
                sql: "INSERT INTO google_accounts (id, email) VALUES (?, ?)",
                arguments: [id, email]
            )
        }
        let accounts = try pool.read { db in try GoogleAccountQueries.fetchAll(db) }
        return try XCTUnwrap(accounts.first { $0.id == Int(id) })
    }

    func testConnectArgsAddsWhenNoAccountsExist() {
        let args = GoogleConnectFlow.connectArgs(accounts: [], wantCalendar: true, wantGmail: true)
        XCTAssertEqual(args, ["google", "add", "--app-return", "--calendar", "--gmail"])
    }

    func testConnectArgsLogsInToOldestAccountWhenAccountsExist() throws {
        // Removing account #1 and reconnecting must widen account #2 (the
        // oldest SURVIVING row), never spawn a third account — this is the
        // bug I3 fixes: the old file-stat heuristic couldn't tell "account #1
        // gone, account #2 still connected" from "nothing connected at all".
        let second = try makeAccount(id: 2, email: "second@gmail.com")

        let args = GoogleConnectFlow.connectArgs(accounts: [second], wantCalendar: true, wantGmail: false)

        XCTAssertEqual(args, ["google", "login", "--account", "2", "--app-return", "--calendar"])
    }

    func testConnectArgsOmitsFlagsForServicesNotWanted() throws {
        let account = try makeAccount(id: 1, email: "me@gmail.com")

        let args = GoogleConnectFlow.connectArgs(accounts: [account], wantCalendar: false, wantGmail: false)

        XCTAssertEqual(args, ["google", "login", "--account", "1", "--app-return"])
    }

    func testConnectArgsUsesFirstAccountWhenMultipleExist() throws {
        // accounts[0] must win — fetchAll orders by id ASC, so this is the
        // oldest surviving account, matching the Go-side alias semantics.
        let (manager, _) = try TestDatabase.createDatabaseManager()
        let pool = manager.dbPool
        try pool.write { db in
            try db.execute(sql: "INSERT INTO google_accounts (id, email) VALUES (5, 'oldest@gmail.com')")
            try db.execute(sql: "INSERT INTO google_accounts (id, email) VALUES (9, 'newest@gmail.com')")
        }
        let accounts = try pool.read { db in try GoogleAccountQueries.fetchAll(db) }

        let args = GoogleConnectFlow.connectArgs(accounts: accounts, wantCalendar: true, wantGmail: true)

        XCTAssertEqual(args, ["google", "login", "--account", "5", "--app-return", "--calendar", "--gmail"])
    }

    // MARK: - Calendar status

    func testFailedStatusReadKeepsIsConnected() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        addTeardownBlock { TestDatabase.cleanup(path: path) }
        let pool = manager.dbPool
        _ = try await pool.write { try TestDatabase.insertGoogleAccount($0, calendarEnabled: true) }
        let hide = "ALTER TABLE google_accounts RENAME TO moved_accounts"
        let show = "ALTER TABLE moved_accounts RENAME TO google_accounts"

        let status = GoogleAuthService()
        try await pool.write { try $0.execute(sql: hide) }
        status.configure(dbPool: pool)
        await status.checkStatusAsync()
        XCTAssertFalse(status.hasRead, "a failed first read says nothing")
        XCTAssertTrue(status.readFailed)

        try await pool.write { try $0.execute(sql: show) }
        await status.checkStatusAsync()
        XCTAssertTrue(status.hasRead)
        XCTAssertFalse(status.readFailed)
        XCTAssertTrue(status.isConnected)

        try await pool.write { try $0.execute(sql: hide) }
        await status.checkStatusAsync()
        XCTAssertTrue(status.isConnected, "the last good read stands")
        XCTAssertTrue(status.hasRead)
        XCTAssertTrue(status.readFailed)

        try await pool.write { db in
            try db.execute(sql: show)
            try db.execute(sql: "DELETE FROM google_accounts")
        }
        await status.checkStatusAsync()
        XCTAssertFalse(status.isConnected)
        XCTAssertFalse(status.readFailed)
    }

    /// The tab was left while its status was read: that is no failure.
    func testACancelledStatusReadIsNotAFailure() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        addTeardownBlock { TestDatabase.cleanup(path: path) }
        _ = try await manager.dbPool.write { try TestDatabase.insertGoogleAccount($0, calendarEnabled: true) }
        let status = GoogleAuthService()
        status.configure(dbPool: manager.dbPool)
        await status.checkStatusAsync()
        XCTAssertTrue(status.isConnected)

        let read = Task { await status.checkStatusAsync() }
        read.cancel()
        await read.value
        XCTAssertFalse(status.readFailed)
        XCTAssertTrue(status.isConnected, "the last good read stands")
        XCTAssertTrue(status.hasRead)
    }

    /// No database yet: nothing was read, so nothing is known and nothing failed.
    func testCheckWithoutADatabaseIsNotARead() async {
        let status = GoogleAuthService()
        await status.checkStatusAsync()
        XCTAssertFalse(status.hasRead)
        XCTAssertFalse(status.readFailed)
        XCTAssertFalse(status.isConnected)

        let presence = CalendarPresence.next(
            after: .checking, google: status.hasRead ? status.isConnected : nil, other: false,
            readFailed: status.readFailed, signInRunning: false)
        XCTAssertEqual(presence, .checking)
        XCTAssertEqual(presence.linkAction(signInRunning: false), .wait)
    }

    // MARK: - cancel() state machine (N1)

    func testCancelWithNoActiveConnectIsSafeNoop() {
        let flow = GoogleConnectFlow()
        flow.cancel()
        XCTAssertFalse(flow.isRunning)
        // Calling it twice must also be safe (connectTask already nil).
        flow.cancel()
        XCTAssertFalse(flow.isRunning)
    }

    /// Cancel, Connect again, and only then the first CLI exits: the second
    /// sign-in still runs and can still be cancelled.
    func testACancelledRunThatEndsLateLeavesTheNewerOneAlone() async throws {
        let stubborn = try GatedLoginStub(ignoreTerm: true)
        let second = try GatedLoginStub()
        addTeardownBlock { stubborn.reap(); second.reap() }
        var paths = [stubborn.path, second.path]
        let flow = GoogleConnectFlow(
            cliPath: { paths.removeFirst() }, restartDaemon: {}, loginEnvironment: { [:] })
        addTeardownBlock { @MainActor in flow.cancel() }

        flow.connect()
        let old = try XCTUnwrap(flow.connectTask)
        let oldPID = try await stubborn.nextRun(or: old)
        flow.cancel()
        flow.connect()
        let new = try XCTUnwrap(flow.connectTask)
        _ = try await second.nextRun(or: new)

        await stubborn.release(oldPID, exitCode: 1, or: old)
        await old.value
        XCTAssertTrue(flow.isRunning)
        XCTAssertNil(flow.error)
        XCTAssertEqual(flow.connectTask, new, "the newer run's handle")
        guard flow.connectTask == new else { return }

        flow.cancel()
        // Nobody opens its gate, so it ends only because Cancel terminated it.
        await new.value
        XCTAssertFalse(flow.isRunning)
    }

    /// The CLI saved the account, and then came Cancel: the daemon wires its
    /// syncers only when it starts, so it restarts as after a sign-in.
    func testCancelAfterTheAccountWasSavedRestartsTheDaemonOnce() async throws {
        let restarts = try await restartsOfACancelledSignIn { db in
            _ = try TestDatabase.insertGoogleAccount(db, email: "anna@example.com", calendarEnabled: true)
        }
        XCTAssertEqual(restarts, 1)
    }

    func testCancelWithNothingNewDoesNotRestartTheDaemon() async throws {
        let nothing = try await restartsOfACancelledSignIn { _ in }
        XCTAssertEqual(nothing, 0)
        // The mail was connected before, and the sign-in asked for the calendar only.
        let before = try await restartsOfACancelledSignIn(before: { db in
            _ = try TestDatabase.insertGoogleAccount(db, email: "anna@example.com", gmailEnabled: true)
        }, saves: { _ in })
        XCTAssertEqual(before, 0)
    }

    /// Signs in for the calendar, runs `saves` as the CLI would, and cancels.
    private func restartsOfACancelledSignIn(
        before: @escaping @Sendable (Database) throws -> Void = { _ in },
        saves: @escaping @Sendable (Database) throws -> Void
    ) async throws -> Int {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        addTeardownBlock { TestDatabase.cleanup(path: path) }
        try await manager.dbPool.write(before)
        let stub = try GatedLoginStub()
        addTeardownBlock { stub.reap() }
        let daemon = FakeDaemonRestarter()
        let flow = GoogleConnectFlow(
            cliPath: { stub.path }, restartDaemon: { await daemon.restartLogging() }, loginEnvironment: { [:] })
        flow.configure(dbPool: manager.dbPool)
        await flow.calendar.checkStatusAsync()
        await flow.gmail.checkStatusAsync()
        flow.includeGmail = false
        let (ended, end) = AsyncStream<Void>.makeStream()
        flow.onSignInEnded = { end.yield() }

        flow.connect()
        let run = try XCTUnwrap(flow.connectTask)
        _ = try await stub.nextRun(or: run)
        try await manager.dbPool.write(saves)
        flow.cancel()
        for await _ in ended { break }
        await flow.restartTask?.value
        XCTAssertNil(flow.error)
        XCTAssertFalse(flow.isRunning)
        return daemon.restartCount
    }
}
