import XCTest
import GRDB
import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport

/// The absence-recap ViewModel. Deliberately CLI-free: `build`/`regenerate`/
/// `submitFeedback` shell out to `watchtower catchup …`, which would run a real
/// binary (and a real AI call) here, so only the DB-backed half — observation,
/// acknowledge, the auto-window caption — and the pure window→argv mapping are
/// exercised.
@MainActor
final class CatchUpViewModelTests: XCTestCase {

    // MARK: - Seeding helpers

    @discardableResult
    nonisolated private static func insertRecap(
        _ db: Database,
        from: Double,
        to: Double,
        status: String = "ready"
    ) throws -> Int {
        try db.execute(
            sql: "INSERT INTO catchup_recaps (period_from, period_to, status) VALUES (?, ?, ?)",
            arguments: [from, to, status]
        )
        return Int(db.lastInsertedRowID)
    }

    @discardableResult
    nonisolated private static func insertDigest(_ db: Database, periodTo: Double) throws -> Int {
        try TestDatabase.insertDigest(db, periodFrom: periodTo - 100, periodTo: periodTo)
        return Int(db.lastInsertedRowID)
    }

    // MARK: - Window choice → CLI arguments

    func testWindowChoiceCLIArguments() {
        XCTAssertEqual(CatchUpWindowChoice.auto.cliArguments, [],
                       "auto passes no window flags — the CLI resolves it from the last ack")
        XCTAssertEqual(CatchUpWindowChoice.today.cliArguments, ["--preset", "today"])
        XCTAssertEqual(CatchUpWindowChoice.yesterday.cliArguments, ["--preset", "yesterday"])
        XCTAssertEqual(CatchUpWindowChoice.threeDays.cliArguments, ["--preset", "3d"])
        XCTAssertEqual(CatchUpWindowChoice.week.cliArguments, ["--preset", "week"])

        let from = Date(timeIntervalSince1970: 1_800_000_000)
        let to = Date(timeIntervalSince1970: 1_800_086_400)
        let args = CatchUpWindowChoice.custom(from: from, to: to).cliArguments
        XCTAssertEqual(args.count, 4)
        XCTAssertEqual(args[0], "--from")
        XCTAssertEqual(args[2], "--to")

        let iso = ISO8601DateFormatter()
        iso.formatOptions = [.withInternetDateTime]
        iso.timeZone = TimeZone(identifier: "UTC")
        XCTAssertEqual(args[1], iso.string(from: from), "RFC 3339 in UTC, the form `catchup run --from` parses")
        XCTAssertEqual(args[3], iso.string(from: to))
    }

    // MARK: - Observation

    func testStartObservingPopulatesRecapsAndSelectsNewest() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let pool = manager.dbPool

        let newest = try await pool.write { db -> Int in
            _ = try Self.insertRecap(db, from: 1000, to: 2000)
            return try Self.insertRecap(db, from: 2000, to: 3000)
        }

        let vm = CatchUpViewModel(dbPool: pool, tower: FakeScreenTower.applying(pool))
        vm.startObserving()

        // The selection lands a tick after the recaps.
        await untilObserved { vm.recaps.count == 2 && vm.selected != nil }
        XCTAssertEqual(vm.recaps.count, 2)
        XCTAssertEqual(vm.selected?.id, newest, "the newest recap is selected by default")
    }

    /// A run that dies while the app is open leaves a `building` row nobody
    /// writes again; the VM must re-read it once it passes the threshold. The
    /// clock and the recheck's sleep are the test's, so a slow runner cannot
    /// carry the first load past the threshold.
    func testBuildingRowFlipsToFailedOnceItGoesStaleWithoutAWrite() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let pool = manager.dbPool

        let created = ISO8601DateFormatter().string(from: Date().addingTimeInterval(-600))
        let due = try XCTUnwrap(ISO8601DateFormatter().date(from: created))
            .addingTimeInterval(CatchUpRecap.staleBuildingAfter)
        try await pool.write { db in
            try db.execute(
                sql: """
                    INSERT INTO catchup_recaps (period_from, period_to, status, created_at)
                    VALUES (1000, 2000, 'building', ?)
                    """,
                arguments: [created]
            )
        }

        let clock = ManualClock(due.addingTimeInterval(-1))
        let held = HeldSleep()
        defer { held.releaseAll() }
        let vm = CatchUpViewModel(dbPool: pool, tower: FakeScreenTower.applying(pool), now: { clock.now }, sleep: { await held.sleep($0) })
        vm.startObserving()
        // The selection lands a tick after the recaps (and the recheck's request).
        await untilObserved { vm.recaps.count == 1 && vm.selected != nil }
        await held.untilAsked(1)
        XCTAssertEqual(vm.selected?.isBuilding, true, "still inside the threshold on first load")
        XCTAssertEqual(held.requests.last, .seconds(2), "the recheck waits until one second past the threshold")

        clock.now = due.addingTimeInterval(1)
        held.releaseAll()
        await untilObserved { vm.selected?.isFailed == true }
        XCTAssertEqual(vm.selected?.isFailed, true, "re-read past the threshold, no DB write needed")
        XCTAssertEqual(vm.selected?.error, CatchUpRecap.staleBuildingError)
    }

    /// A `building` row already past the threshold reads as failed on the
    /// first observed value, from the injected clock, and asks for no recheck.
    func testBuildingRowPastTheThresholdReadsFailedOnTheFirstLoad() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let pool = manager.dbPool

        let created = ISO8601DateFormatter().string(from: Date().addingTimeInterval(-600))
        let due = try XCTUnwrap(ISO8601DateFormatter().date(from: created))
            .addingTimeInterval(CatchUpRecap.staleBuildingAfter)
        try await pool.write { db in
            try db.execute(
                sql: """
                    INSERT INTO catchup_recaps (period_from, period_to, status, created_at)
                    VALUES (1000, 2000, 'building', ?)
                    """,
                arguments: [created]
            )
        }

        let clock = ManualClock(due.addingTimeInterval(1))
        let held = HeldSleep()
        defer { held.releaseAll() }
        let vm = CatchUpViewModel(dbPool: pool, tower: FakeScreenTower.applying(pool), now: { clock.now }, sleep: { await held.sleep($0) })
        vm.startObserving()
        await untilObserved { vm.selected != nil }
        XCTAssertEqual(vm.selected?.isFailed, true, "the observation reads the injected clock")
        XCTAssertEqual(vm.selected?.error, CatchUpRecap.staleBuildingError)
        XCTAssertTrue(held.requests.isEmpty, "a failed row needs no recheck")
    }

    // MARK: - CLI failure classification

    /// `catchup run` exits 0 for a recap that composed and FAILED, reporting it
    /// in the envelope instead — so exit code alone is not the verdict.
    func testFailureMessageParsesExitZeroFailedEnvelope() {
        let failed = CatchUpViewModel.failureMessage(
            (exitCode: 0, stdout: #"{"status":"failed","error":"boom"}"#, stderr: ""),
            label: "Catch-up failed"
        )
        XCTAssertEqual(failed, "boom", "a failed envelope surfaces its own error")

        let ready = CatchUpViewModel.failureMessage(
            (exitCode: 0, stdout: #"{"status":"ready"}"#, stderr: ""),
            label: "Catch-up failed"
        )
        XCTAssertNil(ready, "a ready envelope is a clean run")

        let crashed = CatchUpViewModel.failureMessage(
            (exitCode: 1, stdout: "", stderr: "invalid --from"),
            label: "Catch-up failed"
        )
        XCTAssertEqual(crashed, "invalid --from", "a Go-level error comes from stderr")

        let localModelDown = CatchUpViewModel.failureMessage(
            (exitCode: 1, stdout: "", stderr: "2026/01/02 03:04:05 catchup: a log line\nLocal server isn't running\n"),
            label: "Feedback failed",
            parseEnvelope: false
        )
        XCTAssertEqual(localModelDown, "Local server isn't running", "the reason alone, without log lines")

        let plainText = CatchUpViewModel.failureMessage(
            (exitCode: 0, stdout: "Recorded feedback on recap 3, topic 0.", stderr: ""),
            label: "Catch-up failed"
        )
        XCTAssertNil(plainText, "non-JSON stdout on a clean exit is not an error")

        // `catchup feedback` prints plain text, so its caller parses nothing —
        // a stdout that happens to look like a failed envelope is still ignored.
        let unparsed = CatchUpViewModel.failureMessage(
            (exitCode: 0, stdout: #"{"status":"failed","error":"boom"}"#, stderr: ""),
            label: "Feedback failed",
            parseEnvelope: false
        )
        XCTAssertNil(unparsed)
    }

    // MARK: - Selection across reload

    func testApplyKeepsSelectedRecapAcrossReload() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let pool = manager.dbPool

        let older = try await pool.write { db -> Int in
            let older = try Self.insertRecap(db, from: 1000, to: 2000)
            _ = try Self.insertRecap(db, from: 2000, to: 3000)
            return older
        }

        let vm = CatchUpViewModel(dbPool: pool, tower: FakeScreenTower.applying(pool))
        await vm.reload()
        vm.selected = vm.recaps.first { $0.id == older }
        XCTAssertEqual(vm.selected?.isAcknowledged, false)

        // Another writer (the CLI, or the ack path) moves the selected row.
        try await pool.write { db in
            try db.execute(
                sql: "UPDATE catchup_recaps SET acknowledged_at = ? WHERE id = ?",
                arguments: ["2026-09-04T10:00:00Z", older]
            )
        }
        await vm.reload()

        XCTAssertEqual(vm.selected?.id, older, "reload keeps the deliberate selection, not the newest")
        XCTAssertEqual(vm.selected?.isAcknowledged, true, "and re-points it at the refreshed row")
    }

    /// A build/regen arms a one-shot "select the newest row" so the pane follows
    /// the recap the run is producing instead of staying on the previous one.
    func testBuildSelectsTheNewestRecapOnNextApply() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let pool = manager.dbPool

        let older = try await pool.write { db -> Int in
            let older = try Self.insertRecap(db, from: 1000, to: 2000)
            _ = try Self.insertRecap(db, from: 2000, to: 3000)
            return older
        }

        let vm = CatchUpViewModel(dbPool: pool, tower: FakeScreenTower.applying(pool))
        await vm.reload()
        vm.selected = vm.recaps.first { $0.id == older }
        XCTAssertEqual(vm.selected?.id, older)

        // `run` arms the flag and the CLI inserts its `building` row; the first
        // poll after that is what this reload stands in for.
        vm.markSelectNewestForTesting()
        let newest = try await pool.write { db in
            try Self.insertRecap(db, from: 3000, to: 4000, status: "building")
        }
        await vm.reload()
        XCTAssertEqual(vm.selected?.id, newest, "the run's own row is selected")

        // One-shot: an ordinary poll afterwards must not keep jumping.
        vm.selected = vm.recaps.first { $0.id == older }
        await vm.reload()
        XCTAssertEqual(vm.selected?.id, older, "the flag is consumed — later reloads keep the selection")
    }

    /// Feedback can end in a regeneration, but the pane must stay on the recap
    /// being rated: only build and regenerate follow the row they produce.
    /// The per-command rules are asserted on the `CLIRun` values the production
    /// methods hand to `run`, because running them would spawn the CLI.
    func testFeedbackKeepsSelectionOnOlderRecap() async throws {
        XCTAssertTrue(CatchUpViewModel.buildRun(window: .auto).selectNewest)
        XCTAssertTrue(CatchUpViewModel.regenerateRun(recapID: 3, comment: "").selectNewest)

        let feedback = CatchUpViewModel.feedbackRun(recapID: 3, topicIndex: 1, rating: -1, comment: "too long")
        XCTAssertFalse(feedback.selectNewest, "feedback never yanks the pane off the rated recap")
        XCTAssertEqual(
            feedback.arguments,
            ["catchup", "feedback", "3", "--topic", "1", "--rating", "down", "--comment", "too long"]
        )
        XCTAssertFalse(feedback.parseEnvelope, "`catchup feedback` prints plain text, not the run envelope")

        // …and with the flag unarmed, a row landing mid-run leaves the selection.
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let pool = manager.dbPool

        let older = try await pool.write { db -> Int in
            let older = try Self.insertRecap(db, from: 1000, to: 2000)
            _ = try Self.insertRecap(db, from: 2000, to: 3000)
            return older
        }
        let vm = CatchUpViewModel(dbPool: pool, tower: FakeScreenTower.applying(pool))
        await vm.reload()
        vm.selected = vm.recaps.first { $0.id == older }

        _ = try await pool.write { db in
            try Self.insertRecap(db, from: 3000, to: 4000, status: "building")
        }
        await vm.reload()
        XCTAssertEqual(vm.selected?.id, older, "the recap a feedback regen produced does not steal the selection")
    }

    // MARK: - Slack deep links

    nonisolated private static func inboxItem(
        channelID: String = "1:C0A9", messageTS: String = "1700000000.000100", permalink: String = ""
    ) -> InboxItem {
        let row: Row = [
            "id": 1,
            "channel_id": channelID,
            "message_ts": messageTS,
            "sender_user_id": "1:U1",
            "trigger_type": "mention",
            "permalink": permalink,
            "status": "pending",
            "priority": "medium"
        ]
        return InboxItem(row: row)
    }

    func testSlackMessageURLPrefersStoredPermalinkThenArchives() {
        let stored = Self.inboxItem(permalink: "https://acme.slack.com/archives/C0A9/p1700000000000100")
        XCTAssertEqual(
            CatchUpViewModel.slackMessageURL(for: stored)?.absoluteString,
            "https://acme.slack.com/archives/C0A9/p1700000000000100",
            "the permalink Slack itself issued wins"
        )

        XCTAssertEqual(
            CatchUpViewModel.slackMessageURL(for: Self.inboxItem())?.absoluteString,
            "https://slack.com/archives/C0A9/p1700000000000100",
            "without one: the account prefix is stripped and the ts dot removed"
        )

        XCTAssertNil(
            CatchUpViewModel.slackMessageURL(for: Self.inboxItem(channelID: "", messageTS: "")),
            "nothing to link to is nil, not a broken URL"
        )
    }

    // MARK: - Acknowledge

    func testAcknowledgeMarksWindowAndFlipsSelected() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let pool = manager.dbPool

        let digestID = try await pool.write { db -> Int in
            _ = try Self.insertRecap(db, from: 1000, to: 2000)
            return try Self.insertDigest(db, periodTo: 1500)
        }

        let vm = CatchUpViewModel(dbPool: pool, tower: FakeScreenTower.applying(pool))
        vm.startObserving()
        await untilObserved { vm.selected != nil }

        await vm.acknowledge()

        let readAt = try await pool.read { db in
            try String.fetchOne(db, sql: "SELECT read_at FROM digests WHERE id = ?", arguments: [digestID])
        }
        XCTAssertFalse((readAt ?? "").isEmpty, "the in-window digest is marked read")
        XCTAssertEqual(vm.selected?.isAcknowledged, true, "the selected row is re-read after the write")
        XCTAssertNil(vm.error)
    }

    /// The sidebar badge cannot observe the writes Catch-Up makes (the CLI child
    /// process') nor react in time to an acknowledge, so the VM tells it. The CLI
    /// path shares this exact hook.
    func testAcknowledgeNotifiesRecapsChanged() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let pool = manager.dbPool

        try await pool.write { db in
            _ = try Self.insertRecap(db, from: 1000, to: 2000)
        }

        let vm = CatchUpViewModel(dbPool: pool, tower: FakeScreenTower.applying(pool))
        let notified = NotificationCounter()
        vm.onRecapsChanged = { await notified.record() }
        vm.startObserving()
        await untilObserved { vm.selected != nil }

        await vm.acknowledge()

        let count = await notified.count
        XCTAssertEqual(count, 1, "acknowledging refreshes whatever the app hangs off the hook")
    }

    /// Counts hook invocations across the async boundary the hook is called over.
    private actor NotificationCounter {
        private(set) var count = 0
        func record() { count += 1 }
    }

    func testReloadRefreshesAutoWindowStart() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let pool = manager.dbPool

        try await pool.write { db in
            _ = try Self.insertRecap(db, from: 1000, to: 2000)
        }

        let vm = CatchUpViewModel(dbPool: pool, tower: FakeScreenTower.applying(pool))
        vm.startObserving()
        await untilObserved { vm.selected != nil }
        XCTAssertNil(vm.autoWindowStart, "nothing acknowledged yet — the caption has no start")

        await vm.acknowledge()

        XCTAssertEqual(vm.autoWindowStart, Date(timeIntervalSince1970: 2000),
                       "the next auto window starts where the acknowledged one ended")
    }
}

/// A clock a test moves by hand.
private final class ManualClock: @unchecked Sendable {
    private let lock = NSLock()
    private var value: Date

    init(_ value: Date) { self.value = value }

    var now: Date {
        get { lock.withLock { value } }
        set { lock.withLock { value = newValue } }
    }
}

/// A sleep that records what it was asked for and returns only when the test
/// releases it.
private final class HeldSleep: @unchecked Sendable {
    private let lock = NSLock()
    private var asked: [Duration] = []
    private var waiters: [CheckedContinuation<Void, Never>] = []
    private var askWaiters: [(count: Int, continuation: CheckedContinuation<Void, Never>)] = []

    var requests: [Duration] { lock.withLock { asked } }

    func sleep(_ duration: Duration) async {
        await withCheckedContinuation { continuation in
            let ready = lock.withLock { () -> [CheckedContinuation<Void, Never>] in
                asked.append(duration)
                waiters.append(continuation)
                let ready = askWaiters.filter { $0.count <= asked.count }.map(\.continuation)
                askWaiters.removeAll { $0.count <= asked.count }
                return ready
            }
            ready.forEach { $0.resume() }
        }
    }

    /// Returns once `count` sleeps were asked for.
    func untilAsked(_ count: Int) async {
        await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
            let now = lock.withLock { () -> Bool in
                if asked.count >= count { return true }
                askWaiters.append((count, continuation))
                return false
            }
            if now { continuation.resume() }
        }
    }

    func releaseAll() {
        let released = lock.withLock {
            defer { waiters = [] }
            return waiters
        }
        released.forEach { $0.resume() }
    }
}
