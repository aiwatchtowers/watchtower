import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

@MainActor
final class CalendarAccountsViewModelTests: XCTestCase {

    private func makePool() throws -> DatabasePool {
        let (manager, _) = try TestDatabase.createDatabaseManager()
        return manager.dbPool
    }

    private func fetchAccount(_ pool: DatabasePool, id: Int64) throws -> CalendarAccount {
        try pool.read { db in
            try XCTUnwrap(
                CalendarAccount.fetchOne(db, sql: "SELECT * FROM calendar_accounts WHERE id = ?", arguments: [id])
            )
        }
    }

    // MARK: - refresh

    func testRefreshPopulatesAccountsFromDB() async throws {
        let pool = try makePool()
        _ = try await pool.write { db in
            try TestDatabase.insertCalendarAccount(db, provider: "caldav", username: "me@icloud.com")
        }
        let vm = CalendarAccountsViewModel(dbPool: pool)
        XCTAssertTrue(vm.accounts.isEmpty)

        await vm.refreshAsync()

        XCTAssertEqual(vm.accounts.count, 1)
        XCTAssertEqual(vm.accounts[0].username, "me@icloud.com")
    }

    func testRefreshReplacesStaleAccounts() async throws {
        let pool = try makePool()
        let id = try await pool.write { db in
            try TestDatabase.insertCalendarAccount(db, provider: "caldav", username: "me@icloud.com")
        }
        let vm = CalendarAccountsViewModel(dbPool: pool)
        await vm.refreshAsync()
        XCTAssertEqual(vm.accounts.count, 1)

        try await pool.write { db in
            try db.execute(sql: "DELETE FROM calendar_accounts WHERE id = ?", arguments: [id])
        }
        await vm.refreshAsync()

        XCTAssertTrue(vm.accounts.isEmpty)
    }

    /// The Meetings tab reads the accounts every 15 s, and the hook reads every
    /// connected source: it runs for the first good read and for a change only.
    func testTheHookRunsOnTheFirstGoodReadAndOnAChange() async throws {
        let pool = try makePool()
        let vm = CalendarAccountsViewModel(dbPool: pool)
        var calls = 0
        vm.onAccountsChanged = { calls += 1 }
        let hide = "ALTER TABLE calendar_accounts RENAME TO moved"
        let show = "ALTER TABLE moved RENAME TO calendar_accounts"

        try await pool.write { try $0.execute(sql: hide) }
        await vm.refreshAsync()
        XCTAssertEqual(calls, 0, "a failed read")
        try await pool.write { try $0.execute(sql: show) }
        await vm.refreshAsync()
        XCTAssertEqual(calls, 1, "the first good read, though it found none")
        await vm.refreshAsync()
        XCTAssertEqual(calls, 1, "nothing changed")

        _ = try await pool.write { try TestDatabase.insertCalendarAccount($0) }
        await vm.refreshAsync()
        XCTAssertEqual(calls, 2, "an account came")
        try await pool.write { try $0.execute(sql: "UPDATE calendar_accounts SET status = 'error'") }
        await vm.refreshAsync()
        XCTAssertEqual(calls, 3, "an account broke")
        await vm.refreshAsync()
        XCTAssertEqual(calls, 3)
    }

    /// A change is told until the hook has run to its end: it reads too, and
    /// that read can fail, or stop because the tab was left.
    func testAHookThatDidNotFinishRunsAgain() async throws {
        let pool = try makePool()
        let vm = CalendarAccountsViewModel(dbPool: pool)
        var calls = 0
        vm.onAccountsChanged = {
            calls += 1
            if calls == 1 { throw CocoaError(.fileReadUnknown) }
        }
        await vm.refreshAsync()
        XCTAssertEqual(calls, 1)
        XCTAssertNil(vm.error, "the accounts were read")
        await vm.refreshAsync()
        XCTAssertEqual(calls, 2, "nothing changed, but the first call failed")
        await vm.refreshAsync()
        XCTAssertEqual(calls, 2, "told")

        var pass: Task<Void, Never>?
        var isLeft = false
        var told = 0
        vm.onAccountsChanged = {
            if !isLeft {
                isLeft = true
                pass?.cancel()
            }
            _ = try await pool.read { try CalendarAccountQueries.fetchAll($0) }
            told += 1
        }
        _ = try await pool.write { try TestDatabase.insertCalendarAccount($0) }
        pass = Task { await vm.refreshAsync() }
        await pass?.value
        XCTAssertTrue(isLeft)
        XCTAssertEqual(told, 0, "the tab was left between the two reads")
        await vm.refreshAsync()
        XCTAssertEqual(told, 1)
    }

    /// The Meetings tab reads the accounts again and again: a good read takes
    /// back what a failed one said, and neither touches the error of an action.
    func testGoodReadClearsTheReadErrorButNotAnActionError() async throws {
        let pool = try makePool()
        let vm = CalendarAccountsViewModel(dbPool: pool)
        let hide = "ALTER TABLE calendar_accounts RENAME TO moved_accounts"
        let show = "ALTER TABLE moved_accounts RENAME TO calendar_accounts"
        XCTAssertFalse(vm.hasRead)

        try await pool.write { try $0.execute(sql: hide) }
        await vm.refreshAsync()
        XCTAssertFalse(vm.hasRead)
        XCTAssertNotNil(vm.readError)
        XCTAssertEqual(vm.error, vm.readError)

        try await pool.write { try $0.execute(sql: show) }
        await vm.refreshAsync()
        XCTAssertTrue(vm.hasRead)
        XCTAssertNil(vm.readError)
        XCTAssertNil(vm.error)

        vm.error = "Remove failed (exit 1)"
        await vm.refreshAsync()
        XCTAssertEqual(vm.error, "Remove failed (exit 1)")
        try await pool.write { try $0.execute(sql: hide) }
        await vm.refreshAsync()
        XCTAssertEqual(vm.error, "Remove failed (exit 1)")
        XCTAssertNotNil(vm.readError)
        XCTAssertTrue(vm.hasRead, "what was read before still stands")
    }

    // MARK: - remove(_:) args

    /// Unlike email (imap remove vs outlook logout), BOTH calendar providers
    /// remove via the same `caldav remove <id>` CLI command.
    func testRemoveArgsSameCommandForCalDAVAndICS() throws {
        let pool = try makePool()
        let caldavID = try pool.write { db in
            try TestDatabase.insertCalendarAccount(db, provider: "caldav", username: "me@icloud.com")
        }
        let icsID = try pool.write { db in
            try TestDatabase.insertCalendarAccount(db, provider: "ics", username: "", url: "")
        }
        let caldav = try fetchAccount(pool, id: caldavID)
        let ics = try fetchAccount(pool, id: icsID)

        XCTAssertEqual(CalendarAccountsViewModel.removeArgs(for: caldav), ["caldav", "remove", String(caldavID)])
        XCTAssertEqual(CalendarAccountsViewModel.removeArgs(for: ics), ["caldav", "remove", String(icsID)])
    }

    // MARK: - isRunning guard

    func testRemoveGuardsAgainstReentry() async throws {
        let pool = try makePool()
        let id = try await pool.write { db in
            try TestDatabase.insertCalendarAccount(db, provider: "caldav", username: "me@icloud.com")
        }
        let account = try fetchAccount(pool, id: id)

        let vm = CalendarAccountsViewModel(dbPool: pool)
        vm.isRunning = true

        await vm.remove(account)

        XCTAssertEqual(vm.error, "Another connection is already in progress.")
        XCTAssertTrue(vm.isRunning, "the guard must not clear an in-flight flag it didn't set")

        // remove() must have returned before ever reaching the CLI dispatch —
        // the row is untouched.
        let stillThere = try await pool.read { db in
            try Int.fetchOne(db, sql: "SELECT COUNT(*) FROM calendar_accounts WHERE id = ?", arguments: [id])
        }
        XCTAssertEqual(stillThere, 1)
    }

    func testAddCalDAVGuardsAgainstReentry() async throws {
        let pool = try makePool()
        let vm = CalendarAccountsViewModel(dbPool: pool)
        vm.isRunning = true

        let success = await vm.addCalDAV(
            url: "https://caldav.icloud.com", username: "me@icloud.com",
            password: "secret"
        )

        XCTAssertFalse(success)
        XCTAssertEqual(vm.error, "Another connection is already in progress.")
        XCTAssertTrue(vm.isRunning, "the guard must not clear an in-flight flag it didn't set")

        let count = try await pool.read { db in try Int.fetchOne(db, sql: "SELECT COUNT(*) FROM calendar_accounts") }
        XCTAssertEqual(count, 0, "no account should be created when the guard rejects the call")
    }

    func testAddICSGuardsAgainstReentry() async throws {
        let pool = try makePool()
        let vm = CalendarAccountsViewModel(dbPool: pool)
        vm.isRunning = true

        let success = await vm.addICS(feedURL: "https://calendar.google.com/calendar/ical/secret.ics")

        XCTAssertFalse(success)
        XCTAssertEqual(vm.error, "Another connection is already in progress.")
        XCTAssertTrue(vm.isRunning, "the guard must not clear an in-flight flag it didn't set")

        let count = try await pool.read { db in try Int.fetchOne(db, sql: "SELECT COUNT(*) FROM calendar_accounts") }
        XCTAssertEqual(count, 0, "no account should be created when the guard rejects the call")
    }
}
