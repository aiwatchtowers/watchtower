import XCTest
import GRDB
import Observation
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

@MainActor
final class ReadinessCenterTests: XCTestCase {

    private var poolPaths: [String] = []

    override func tearDown() {
        poolPaths.forEach(TestDatabase.cleanup(path:))
        poolPaths = []
        super.tearDown()
    }

    private func makePool() throws -> DatabasePool {
        let (pool, path) = try TestDatabase.createPool()
        poolPaths.append(path)
        return pool
    }

    private func today(_ hour: Int) -> Date {
        Calendar.current.date(bySettingHour: hour, minute: 0, second: 0, of: Date()) ?? .distantPast
    }

    /// Waits until `condition` holds for the center's readiness, re-checking
    /// on every change of it — no deadline.
    private func waitUntil(
        _ center: ReadinessCenter, _ condition: @escaping ([ReadinessFeature: Readiness]) -> Bool
    ) async {
        await untilObserved { condition(center.readiness) }
    }

    private func insertDigest(_ pool: DatabasePool) throws {
        try pool.write { db in
            try db.execute(sql: """
                INSERT INTO digests (channel_id, period_from, period_to, type, summary)
                VALUES ('C1', 0, 1, 'channel', 'summary')
                """)
        }
    }

    func testFirstEvaluationAfterStart() async throws {
        let center = ReadinessCenter(environment: FakeReadinessEnvironment())
        XCTAssertTrue(center.readiness.isEmpty)
        center.start(pool: try makePool())
        defer { center.stop() }
        await waitUntil(center) { !$0.isEmpty }
        XCTAssertEqual(Set(center.readiness.keys), Set(ReadinessFeature.allCases))
    }

    func testInsertingContentFlipsToReady() async throws {
        let pool = try makePool()
        let center = ReadinessCenter(environment: FakeReadinessEnvironment())
        center.start(pool: pool)
        defer { center.stop() }
        await waitUntil(center) { !$0.isEmpty }
        XCTAssertNotEqual(center.readiness(for: .digests), .ready)

        try insertDigest(pool)
        await waitUntil(center) { $0[.digests] == .ready }
    }

    /// The daemon writes from another process, which the ValueObservation
    /// never sees: a second pool on the same file stands in for it, and the
    /// tick's re-read must pick its write up.
    func testTickPicksUpAnotherConnectionsWrite() async throws {
        let pool = try makePool()
        let ticks = HandOpenedSleeps()
        let center = ReadinessCenter(environment: FakeReadinessEnvironment())
        center.tickSleep = { _ in await ticks.sleep() }
        center.start(pool: pool)
        defer { center.stop() }
        await waitUntil(center) { !$0.isEmpty }
        XCTAssertNotEqual(center.readiness(for: .digests), .ready)

        let daemonPool = try DatabasePool(path: try XCTUnwrap(poolPaths.last))
        try insertDigest(daemonPool)
        try daemonPool.close()
        ticks.open()
        await waitUntil(center) { $0[.digests] == .ready }
    }

    /// The Live probe is a CLI child (another process) the observation never
    /// sees: `rereadDatabase()` — what a change of the Live center's
    /// statuses calls — re-evaluates Off ↔ Live at once (screens spec §6).
    func testLiveStatusChangeReevaluates() async throws {
        let pool = try makePool()
        let environment = FakeReadinessEnvironment()
        environment.connected = .none
        let ticks = HandOpenedSleeps()
        let center = ReadinessCenter(environment: environment)
        center.tickSleep = { _ in await ticks.sleep() }
        center.start(pool: pool)
        defer { center.stop() }
        await waitUntil(center) { !$0.isEmpty }
        XCTAssertEqual(center.readiness(for: .digests), .needsSource(.slack))
        XCTAssertEqual(center.readiness(for: .inbox), .needsSource(.anySource))

        let probe = try DatabasePool(path: try XCTUnwrap(poolPaths.last))
        try await probe.write { db in
            try db.execute(sql: """
                INSERT INTO slack_live_status (team_id, provider, status, error_class, connector_id, checked_at)
                VALUES ('T1', 'claude', 'ok', '', '', '2026-11-18T09:00:00.000000000Z')
                """)
        }
        await center.rereadDatabase()
        XCTAssertEqual(center.readiness(for: .digests), .needsFullSlack)
        XCTAssertEqual(center.readiness(for: .inbox), .needsFullSlack)

        try await probe.write { db in
            try db.execute(sql: """
                INSERT INTO slack_live_status (team_id, provider, status, error_class, connector_id, checked_at)
                VALUES ('', 'claude', 'not_connected', '', '', '2026-11-18T10:00:00.000000000Z')
                """)
        }
        try probe.close()
        await center.rereadDatabase()
        XCTAssertEqual(center.readiness(for: .digests), .needsSource(.slack), "Live → Off")

        environment.connected = ConnectedSources(slack: true)
        center.refresh()
        XCTAssertNotEqual(center.readiness(for: .digests), .needsFullSlack, "a synced account is Full")
    }

    /// A change of the Live verdicts after the first read (a chat or an
    /// automation wrote the row) calls `onSlackLiveChange`, so the sidebar
    /// re-reads; the first read and an unrelated change do not.
    func testSlackLiveChangeCallsTheHook() async throws {
        let pool = try makePool()
        let ticks = HandOpenedSleeps()
        let center = ReadinessCenter(environment: FakeReadinessEnvironment())
        let calls = HookCalls()
        center.onSlackLiveChange = { calls.count += 1 }
        center.tickSleep = { _ in await ticks.sleep() }
        center.start(pool: pool)
        defer { center.stop() }
        await waitUntil(center) { !$0.isEmpty }
        await center.rereadDatabase()
        try insertDigest(pool)
        await waitUntil(center) { $0[.digests] == .ready }
        XCTAssertEqual(calls.count, 0, "the first read and a content change are not a Live change")

        let chat = try DatabasePool(path: try XCTUnwrap(poolPaths.last))
        try await chat.write { db in
            try db.execute(sql: """
                INSERT INTO slack_live_status (team_id, provider, status, error_class, connector_id, checked_at)
                VALUES ('T1', 'claude', 'ok', '', '', '2026-11-18T09:00:00.000000000Z')
                """)
        }
        try chat.close()
        await center.rereadDatabase()
        await untilObserved { calls.count == 1 }
    }

    func testObservationStartsWithMissingTable() async throws {
        let pool = try makePool()
        try await pool.write { db in try db.execute(sql: "DROP TABLE stream_digests") }
        let center = ReadinessCenter(environment: FakeReadinessEnvironment())
        center.start(pool: pool)
        defer { center.stop() }
        await waitUntil(center) { !$0.isEmpty }
        XCTAssertEqual(center.readiness.count, ReadinessFeature.allCases.count)

        try insertDigest(pool)
        await waitUntil(center) { $0[.digests] == .ready }
    }

    func testTickReevaluatesWithNewNow() async throws {
        let environment = FakeReadinessEnvironment()
        environment.now = today(6)
        environment.briefingHour = 8
        environment.stamps["last_briefing.txt"] = Calendar.current.date(byAdding: .day, value: -1, to: today(8))
        let center = ReadinessCenter(environment: environment)
        center.start(pool: try makePool())
        defer { center.stop() }
        await waitUntil(center) { !$0.isEmpty }
        XCTAssertEqual(center.readiness(for: .briefing), .scheduled(.at(hour: 8, tomorrow: false)))

        environment.now = today(9)
        center.refresh()
        XCTAssertEqual(center.readiness(for: .briefing), .scheduled(.nextCycle(minutes: 15)))
    }

    /// The clearing's memory of today's brief reaches Home's line, with no
    /// `last_briefing.txt` on this Mac.
    func testClearedInboxWiring() async throws {
        let environment = FakeReadinessEnvironment()
        environment.now = today(10)
        let center = ReadinessCenter(environment: environment)
        let pool = try makePool()
        let day = HomeFeedBuilder.dayString(environment.now, calendar: .current)
        center.start(pool: pool)
        defer { center.stop() }
        await waitUntil(center) { !$0.isEmpty }
        XCTAssertEqual(center.readiness(for: .briefing), .scheduled(.nextCycle(minutes: 15)))
        XCTAssertFalse(center.briefMadeToday)

        try await pool.write { db in
            try db.execute(sql: """
                INSERT INTO inbox_fresh_seen (source, account_id, kind, ref) VALUES ('google', 0, 'brief', ?)
                """, arguments: [day])
            try db.execute(sql: """
                INSERT OR REPLACE INTO inbox_setup (id, fresh_start, fresh_start_at) VALUES (1, 'done', 1767200000)
                """)
        }
        let told = await settles { center.readiness(for: .briefing) == .scheduled(.at(hour: 8, tomorrow: true)) }
        XCTAssertTrue(told, "the clearing and its brief never reached the readiness")
        XCTAssertTrue(center.briefMadeToday)
    }

    /// #1886: the consent state reaches the AI features' readiness.
    func testBackgroundAIConsentWiring() async throws {
        let environment = FakeReadinessEnvironment()
        let center = ReadinessCenter(environment: environment)
        center.start(pool: try makePool())
        defer { center.stop() }
        await waitUntil(center) { !$0.isEmpty }
        XCTAssertNotEqual(center.readiness(for: .digests), .backgroundAIPaused(managed: false))

        environment.consent = BackgroundAIConsent.resolve(answer: "paused", policy: nil)
        center.refresh()
        XCTAssertEqual(center.readiness(for: .digests), .backgroundAIPaused(managed: false))
        XCTAssertNotEqual(center.readiness(for: .slackSync), .backgroundAIPaused(managed: false))
    }

    /// An answer or a profile change (observable, as `AppState.backgroundAI`
    /// is) re-evaluates on its own, without a refresh.
    func testObservedConsentChangeReevaluates() async throws {
        let box = ConsentBox()
        let environment = FakeReadinessEnvironment()
        environment.consentRead = { box.state }
        let center = ReadinessCenter(environment: environment)
        // The 30 s poll is held shut: only the observation can re-evaluate.
        let ticks = HandOpenedSleeps()
        center.tickSleep = { _ in await ticks.sleep() }
        center.start(pool: try makePool())
        defer { center.stop() }
        await waitUntil(center) { !$0.isEmpty }
        XCTAssertNotEqual(center.readiness(for: .digests), .backgroundAIPaused(managed: true))

        box.state = BackgroundAIConsent.resolve(answer: nil, policy: false)
        await waitUntil(center) { $0[.digests] == .backgroundAIPaused(managed: true) }
    }

    /// F5 (#578): the backfill rows, memory's first run and the kill switch
    /// reach Memory's readiness through the snapshot and the environment.
    func testMemoryWaitsForHistoryWiring() async throws {
        let pool = try makePool()
        let started = ISO8601DateFormatter().string(from: Date().addingTimeInterval(-3600))
        try await pool.write { db in
            try db.execute(
                sql: """
                    INSERT INTO history_backfill (source_kind, account_id, floor_ts, upper_ts, reached_ts,
                        status, started_at, updated_at)
                    VALUES ('slack', 1, 0, 100, 100, 'running', ?, ?)
                    """,
                arguments: [started, started])
        }
        let environment = FakeReadinessEnvironment()
        let center = ReadinessCenter(environment: environment)
        center.start(pool: pool)
        defer { center.stop() }
        await waitUntil(center) { $0[.memory] == .scheduled(.afterHistoryLoads) }

        environment.backfillDays = 0
        center.refresh()
        XCTAssertEqual(center.readiness(for: .memory), .scheduled(.nextCycle(minutes: 15)))

        environment.backfillDays = 30
        center.refresh()
        XCTAssertEqual(center.readiness(for: .memory), .scheduled(.afterHistoryLoads))
        try await pool.write { db in
            try db.execute(
                sql: "INSERT INTO pipeline_runs (pipeline, status, started_at) VALUES ('memory', 'done', ?)",
                arguments: [started])
        }
        await waitUntil(center) { $0[.memory] == .scheduled(.nextCycle(minutes: 15)) }
    }

    /// Hermetic: the workspace directory and config.yaml are temp files.
    func testGarbageStampReadsNil() throws {
        let dir = NSTemporaryDirectory() + "watchtower_test_\(UUID().uuidString)"
        try FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(atPath: dir) }
        try "abc".write(toFile: dir + "/last_people.txt", atomically: true, encoding: .utf8)
        try "1700000000\n".write(toFile: dir + "/last_ideas.txt", atomically: true, encoding: .utf8)
        let configPath = dir + "/config.yaml"
        try "briefing:\n  hour: 7\nsync:\n  poll_interval: 30m\n  backfill_days: 0\n".write(toFile: configPath, atomically: true, encoding: .utf8)

        let environment = LiveReadinessEnvironment(
            daemon: DaemonManager(), visibility: FeatureVisibilityStore(), configPath: configPath,
            backgroundAI: { .allowedByOwner }, workspaceDir: { dir }
        )
        XCTAssertNil(environment.stamp("last_people.txt"))
        XCTAssertNil(environment.stamp("last_briefing.txt"))
        XCTAssertEqual(environment.stamp("last_ideas.txt"), Date(timeIntervalSince1970: 1_700_000_000))
        XCTAssertEqual(environment.briefingHour, 7)
        XCTAssertEqual(environment.pollInterval, "30m")
        XCTAssertEqual(environment.backfillDays, 0)

        let noWorkspace = LiveReadinessEnvironment(
            daemon: DaemonManager(), visibility: FeatureVisibilityStore(), configPath: configPath,
            backgroundAI: { .allowedByOwner }, workspaceDir: { nil }
        )
        XCTAssertNil(noWorkspace.stamp("last_ideas.txt"))
        // The names read are the daemon's stamp files (Reset LLM data clears the same list).
        XCTAssertTrue(Set(ReadinessCenter.stampFiles).isSubset(of: DaemonStampFiles.names))
    }

    func testStopCancelsObservationAndTick() async throws {
        let pool = try makePool()
        let ticks = HandOpenedSleeps()
        let center = ReadinessCenter(environment: FakeReadinessEnvironment())
        center.tickSleep = { _ in await ticks.sleep() }
        center.start(pool: pool)
        await waitUntil(center) { !$0.isEmpty }
        center.stop()
        await ticks.untilCancelled()
        let before = center.readiness
        var changed = false
        withObservationTracking { _ = center.readiness } onChange: { changed = true }

        // A witness observing before the write: the same commit notifies it and
        // any observation the stop left behind.
        let witness = ReadinessCenter(environment: FakeReadinessEnvironment())
        witness.start(pool: pool)
        defer { witness.stop() }
        await waitUntil(witness) { !$0.isEmpty }
        try insertDigest(pool)
        center.refresh()
        await waitUntil(witness) { $0[.digests] == .ready }
        // The stop dropped the snapshot: a refresh after the write evaluates nothing.
        center.refresh()
        XCTAssertFalse(changed, "no readiness change after stop")
        XCTAssertEqual(center.readiness, before)
    }

    /// OWNER-02: with no owner identity the daemon makes no briefing, day plan
    /// or inbox, so the tabs' context promises none.
    func testUnknownOwnerContextPromisesNoBriefing() async throws {
        let appState = AppState.isolated()
        XCTAssertFalse(appState.owner.isKnown)
        appState.readinessCenter.start(pool: try makePool())
        defer { appState.readinessCenter.stop() }
        await waitUntil(appState.readinessCenter) { !$0.isEmpty }
        XCTAssertNotNil(appState.readinessCenter.readiness(for: .briefing))
        XCTAssertNil(appState.emptyStateContext.readiness(.briefing))
        XCTAssertNotNil(appState.emptyStateContext.readiness(.digests))
    }

    func testStateSurvivesNavigation() async throws {
        let appState = AppState.isolated()
        XCTAssertTrue(appState.readinessEnvironmentOverride is FakeReadinessEnvironment, "no live config/stamps in tests")
        appState.readinessCenter.start(pool: try makePool())
        defer { appState.readinessCenter.stop() }
        appState.selectedDestination = .digests
        appState.selectedDestination = .people
        await waitUntil(appState.readinessCenter) { !$0.isEmpty }
        XCTAssertEqual(appState.readinessCenter.readiness.count, ReadinessFeature.allCases.count)
    }
}

/// Counts hook calls; observable, so a test can wait on it.
@MainActor
@Observable
private final class HookCalls {
    var count = 0
}

@MainActor
@Observable
private final class ConsentBox {
    var state = BackgroundAIConsent.State.allowedByOwner
}
