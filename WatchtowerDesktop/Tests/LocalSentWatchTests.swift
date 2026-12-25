import GRDB
import os
import UserNotifications
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// The one notice per outage when ticked data starts going to Claude or
/// Codex. Every row is written through a second pool on the same file, as Go
/// writes from another process: a watch that sees only its own pool's writes
/// fails here.
@MainActor
final class LocalSentWatchTests: XCTestCase {
    private var pool: DatabasePool!
    private var writer: DatabasePool!
    private var path = ""
    private var defaults: UserDefaults!
    private var center: RecordingNotificationCenter!
    private let suiteName = "LocalSentWatchTests.\(UUID().uuidString)"
    /// The watch's clock; a test moves it.
    private var now = Date(timeIntervalSince1970: 1_790_000_000)

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        writer = try DatabasePool(path: path)
        defaults = try XCTUnwrap(UserDefaults(suiteName: suiteName))
        center = RecordingNotificationCenter()
    }

    override func tearDownWithError() throws {
        defaults.removePersistentDomain(forName: suiteName)
        try writer.close()
        TestDatabase.cleanup(path: path)
    }

    // MARK: - One per outage

    func testOnePerOutage() async throws {
        let first = stamp(-3600)
        let watch = makeWatch()
        try await poll(watch)
        XCTAssertEqual(center.requests.count, 0, "nothing was sent yet")

        try startOutage(first)
        for _ in 0..<3 {
            try addSent(outage: first)
            try await poll(watch)
        }
        XCTAssertEqual(center.requests.count, 1, "three entries of one outage")

        // The app restarts in the middle of it.
        let restarted = makeWatch()
        try await poll(restarted)
        try addSent(outage: first)
        try await poll(restarted)
        XCTAssertEqual(center.requests.count, 1, "a restart does not repeat it")

        let second = stamp(-60)
        try startOutage(second)
        try addSent(outage: second)
        try await poll(restarted)
        try await poll(restarted)
        XCTAssertEqual(center.requests.count, 2, "a second outage is told too")
    }

    func testToldAtStartOnlyWhileItGoesOn() async throws {
        let ended = stamp(-7200)
        try addSent(outage: ended)
        let watch = makeWatch()
        try await poll(watch)
        try await poll(watch)
        XCTAssertEqual(center.requests.count, 0, "the outage is over, also for the next look")

        try startOutage(stamp(-60))
        try addSent(outage: stamp(-3600))
        try await poll(makeWatch())
        XCTAssertEqual(center.requests.count, 0, "another outage is open, nothing was sent in it")

        let unseen = stamp(-3000)
        try startOutage(unseen, seen: stamp(-121))
        try addSent(outage: unseen)
        try await poll(makeWatch())
        XCTAssertEqual(center.requests.count, 0, "no look for over two minutes: the count starts anew")

        let future = stamp(-2700)
        try startOutage(future, seen: stamp(1))
        try addSent(outage: future)
        try await poll(makeWatch())
        XCTAssertEqual(center.requests.count, 0, "a look in the future proves nothing")

        let open = stamp(-2400)
        try startOutage(open)
        try addSent(outage: open)
        try await poll(makeWatch())
        XCTAssertEqual(center.requests.count, 1, "it still goes on")
    }

    /// While the app runs, an outage that ended before the next look is told.
    func testShortOutageWhileRunningIsTold() async throws {
        let watch = makeWatch()
        try await poll(watch)
        try addSent(outage: stamp(-1900))
        try await poll(watch)
        XCTAssertEqual(center.requests.count, 1)
    }

    /// The Mac slept between two looks: what was sent meanwhile is told only
    /// while it goes on, as at the app's start.
    func testLookAfterALongGapIsAStartAgain() async throws {
        let watch = makeWatch()
        try await poll(watch)

        now += 121
        try addSent(outage: stamp(-1900))
        try await poll(watch)
        XCTAssertEqual(center.requests.count, 0, "it ended during the gap")

        now += 121
        let open = stamp(-1900)
        try startOutage(open)
        try addSent(outage: open)
        try await poll(watch)
        XCTAssertEqual(center.requests.count, 1, "it still goes on after the gap")

        now += 30
        try addSent(outage: stamp(-1800))
        try await poll(watch)
        XCTAssertEqual(center.requests.count, 2, "a usual look tells an ended one too")
    }

    // MARK: - Held back

    func testHeldBackIsNotSentLater() async throws {
        let routes = TestNotificationRoutes()
        routes.pauseMac(true)
        let first = stamp(-3600)
        try startOutage(first)
        try addSent(outage: first)
        let watch = makeWatch(routes: routes.store)
        try await poll(watch)
        XCTAssertEqual(center.requests.count, 0, "paused")

        routes.pauseMac(false)
        try addSent(outage: first)
        try await poll(watch)
        try await poll(makeWatch(routes: routes.store))
        XCTAssertEqual(center.requests.count, 0, "never later, also not after a restart")

        routes.route(.accountLocalSent, mac: false, phone: false)
        let second = stamp(-1800)
        try startOutage(second)
        try addSent(outage: second)
        try await poll(watch)
        routes.route(.accountLocalSent, mac: true, phone: false)
        try await poll(watch)
        XCTAssertEqual(center.requests.count, 0, "turned off, then on")
    }

    /// Without permission macOS drops what is added; the outage still counts
    /// as told. `NotificationPosting` has no way to ask for permission.
    func testNotAllowedIsNotRepeated() async throws {
        let denied = DeniedCenter()
        let outage = stamp(-3600)
        try startOutage(outage)
        try addSent(outage: outage)
        let watch = makeWatch(center: denied)
        try await poll(watch)
        try addSent(outage: outage)
        try await poll(watch)
        XCTAssertEqual(denied.calls.withLock { $0 }, ["add"])
    }

    /// The watch decides once, so it waits for the rules: a paused Mac is not
    /// told at launch.
    func testWaitsForTheRulesFirstRead() async throws {
        struct NotYet: Error {}
        let tables = OSAllocatedUnfairLock(initialState: NotificationSettingsSnapshot?.none)
        let store = NotificationRoutesStore(read: {
            guard let settings = tables.withLock({ $0 }) else { throw NotYet() }
            return (settings, [:])
        }, log: { _ in })
        let outage = stamp(-3600)
        try startOutage(outage)
        try addSent(outage: outage)
        let watch = makeWatch(routes: store)
        let polling = Task { try await self.poll(watch) }
        try await Task.sleep(for: .milliseconds(100))
        XCTAssertEqual(center.requests.count, 0, "nothing is decided before the rules are read")

        var paused = NotificationSettingsSnapshot.defaults
        paused.pausedMac = true
        let rules = paused
        tables.withLock { $0 = rules }
        store.refresh()
        try await polling.value
        XCTAssertEqual(center.requests.count, 0)
    }

    // MARK: - Texts

    func testTexts() {
        let service = service(TestNotificationRoutes().store)
        service.sendLocalSentNotice(sources: [.slack], reason: "server_down")
        service.sendLocalSentNotice(sources: [.slack, .email], reason: "model_missing")
        service.sendLocalSentNotice(sources: [.slack, .email, .meetings], reason: "server_down")
        XCTAssertEqual(center.requests.map(\.content.title), [
            "Slack text is going to Claude or Codex",
            "Slack and Email text is going to Claude or Codex",
            "Slack, Email and Meetings text is going to Claude or Codex"
        ])
        let server = "The local server isn't running. Open Ollama to keep the data on this Mac."
        let model = "The local model isn't installed. Set it up again to keep the data on this Mac."
        XCTAssertEqual(center.requests.map(\.content.body), [server, model, server])
    }

    /// The entry holds Slack alone; Email is ticked too, so both are named.
    func testNamesEveryTickedSourceAndTheEntrysReason() async throws {
        let outage = stamp(-3600)
        try startOutage(outage)
        try addSent(outage: outage, reason: "model_missing")
        try await poll(makeWatch())
        XCTAssertEqual(center.requests.map(\.content.title), ["Slack and Email text is going to Claude or Codex"])
        XCTAssertEqual(center.requests.map(\.content.body),
                       ["The local model isn't installed. Set it up again to keep the data on this Mac."])
    }

    func testNothingTickedAnyMoreTellsNothing() async throws {
        let outage = stamp(-3600)
        try startOutage(outage)
        try addSent(outage: outage)
        await makeWatch().poll() // without the test's config file nothing is ticked
        XCTAssertEqual(center.requests.count, 0)
    }

    // MARK: - Database

    /// The app can start before the daemon has made the tables; its loop goes
    /// on, and the first entry after that is told.
    func testOldDatabase() async throws {
        let outageTable = try drop("ai_local_outage")
        let sentTable = try drop("ai_local_sent")
        let watch = makeWatch(pollInterval: .milliseconds(10))
        try startTicked(watch)
        defer { watch.stop() }
        try await Task.sleep(for: .milliseconds(100))
        try create(sentTable)
        try await Task.sleep(for: .milliseconds(100))
        XCTAssertEqual(center.requests.count, 0, "one of the two is not enough")

        try create(outageTable)
        let open = stamp(-3600)
        try startOutage(open)
        try addSent(outage: open)
        for _ in 0..<500 where center.requests.isEmpty { try await Task.sleep(for: .milliseconds(10)) }
        try await Task.sleep(for: .milliseconds(100))
        XCTAssertEqual(center.requests.count, 1)
    }

    /// A failed read is no new outage and marks none as told; the first good
    /// read after it is still the start's.
    func testReadErrorTellsAndMarksNothing() async throws {
        let open = stamp(-3600)
        try startOutage(open)
        try addSent(outage: open)
        let watch = makeWatch()
        try breakList(true)
        try await poll(watch)
        XCTAssertEqual(center.requests.count, 0)
        try breakList(false)
        try await poll(watch)
        XCTAssertEqual(center.requests.count, 1, "told once the list can be read")

        try addSent(outage: stamp(-7200)) // not the open one
        let restarted = makeWatch()
        try breakList(true)
        try await poll(restarted)
        try breakList(false)
        try await poll(restarted)
        XCTAssertEqual(center.requests.count, 1, "an ended outage is not told at the start")
    }

    // MARK: - The loop

    func testStartSeesAnotherConnectionsWritesUntilStopped() async throws {
        let watch = makeWatch(pollInterval: .milliseconds(10))
        try startTicked(watch)
        let first = stamp(-3600)
        try startOutage(first)
        try addSent(outage: first)
        for _ in 0..<500 where center.requests.isEmpty { try await Task.sleep(for: .milliseconds(10)) }
        XCTAssertEqual(center.requests.count, 1)

        watch.stop()
        let second = stamp(-60)
        try startOutage(second)
        try addSent(outage: second)
        try await Task.sleep(for: .milliseconds(150))
        XCTAssertEqual(center.requests.count, 1, "stopped")
    }

    /// `wireAppDatabase`, which every path to the main window takes, calls
    /// `initLocalSentWatch`; a second call replaces the first watch.
    func testAppStateRunsOneWatch() throws {
        let appState = AppState.isolated()
        appState.initLocalSentWatch(dbPool: pool)
        let first = try XCTUnwrap(appState.localSentWatch)
        XCTAssertNotNil(first.pollTask)
        appState.initLocalSentWatch(dbPool: pool)
        let second = try XCTUnwrap(appState.localSentWatch)
        XCTAssertNil(first.pollTask, "the replaced watch is stopped")
        XCTAssertNotNil(second.pollTask)
        second.stop()
    }

    // MARK: - Helpers

    private func service(_ routes: NotificationRouting, center: NotificationPosting? = nil) -> NotificationService {
        let at = now
        return NotificationService(routes: routes, center: center ?? self.center, defaults: defaults) { at }
    }

    private func makeWatch(
        routes: NotificationRouting = TestNotificationRoutes().store,
        center: NotificationPosting? = nil,
        pollInterval: Duration = LocalSentWatch.pollInterval
    ) -> LocalSentWatch {
        LocalSentWatch(
            dbPool: pool, routes: routes, notifier: service(routes, center: center), defaults: defaults,
            pollInterval: pollInterval
        ) { self.now }
    }

    /// One look with Slack and Email ticked.
    private func poll(_ watch: LocalSentWatch) async throws {
        try await LocalOnlySettings.$testConfigPath.withValue(try tickedConfig()) { await watch.poll() }
    }

    /// Starts the loop with Slack and Email ticked; its task inherits the file.
    private func startTicked(_ watch: LocalSentWatch) throws {
        LocalOnlySettings.$testConfigPath.withValue(try tickedConfig()) { watch.start() }
    }

    private func tickedConfig() throws -> String {
        let file = (path as NSString).deletingLastPathComponent + "/config.yaml"
        let yaml = "ai:\n  local_only:\n    enabled: true\n    model: test-model\n    sources: [slack, email]\n"
        try yaml.write(toFile: file, atomically: true, encoding: .utf8)
        return file
    }

    private func stamp(_ offset: TimeInterval) -> String {
        ISO8601DateFormatter().string(from: now.addingTimeInterval(offset))
    }

    private func startOutage(_ since: String, seen: String? = nil) throws {
        let seen = seen ?? stamp(0)
        try writer.write {
            try $0.execute(sql: """
                INSERT OR REPLACE INTO ai_local_outage (id, since, seen, server, model)
                VALUES (1, ?, ?, 'http://localhost:11434', 'test-model')
                """, arguments: [since, seen])
        }
    }

    private func addSent(outage: String, reason: String = "server_down") throws {
        let at = stamp(0)
        try writer.write {
            try $0.execute(sql: """
                INSERT INTO ai_local_sent (at, tag, sources, provider, outage, reason)
                VALUES (?, 'digest.channel', '["slack"]', 'claude', ?, ?)
                """, arguments: [at, outage, reason])
        }
    }

    /// Drops the table and returns the statement that makes it again.
    private func drop(_ table: String) throws -> String {
        try writer.write { db in
            let sql = try String.fetchOne(db, sql: "SELECT sql FROM sqlite_master WHERE name = ?", arguments: [table])
            try db.execute(sql: "DROP TABLE \(table)")
            return try XCTUnwrap(sql)
        }
    }

    private func create(_ sql: String) throws {
        try writer.write { try $0.execute(sql: sql) }
    }

    /// Makes the read of the list fail while its table stays.
    private func breakList(_ broken: Bool) throws {
        let (from, to) = broken ? ("reason", "why") : ("why", "reason")
        try writer.write { try $0.execute(sql: "ALTER TABLE ai_local_sent RENAME COLUMN \(from) TO \(to)") }
    }
}

/// macOS without permission: `add` is dropped, the confirmed way throws.
private final class DeniedCenter: NotificationPosting {
    let calls = OSAllocatedUnfairLock(initialState: [String]())

    func add(_ request: UNNotificationRequest) { calls.withLock { $0.append("add") } }
    func addConfirmed(_ request: UNNotificationRequest) async throws {
        calls.withLock { $0.append("addConfirmed") }
        throw UNError(.notificationsNotAllowed)
    }
}
