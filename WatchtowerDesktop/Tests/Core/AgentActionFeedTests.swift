import ChatWire
import XCTest
import GRDB
import Observation
@testable import WatchtowerCore
import WatchtowerTestSupport

/// The feed's poll wait: records each interval and returns only when the test
/// wakes it or the poll task is cancelled. Several may wait at once (an old and
/// a new poll task): a wake lets all go, a cancel only its own. Observable, so
/// a test waits for a call with `untilObserved`. No clock.
@MainActor
@Observable
private final class PollSleeper {
    private(set) var intervals: [Duration] = []
    private(set) var cancelled = 0
    var calls: Int { intervals.count }
    @ObservationIgnored private var waiters: [Int: CheckedContinuation<Void, Never>] = [:]
    var waiting: Int { waiters.count }

    func sleep(_ interval: Duration) async {
        intervals.append(interval)
        let call = intervals.count
        await withTaskCancellationHandler {
            await withCheckedContinuation { continuation in
                if Task.isCancelled { continuation.resume() } else { waiters[call] = continuation }
            }
        } onCancel: {
            Task { @MainActor in self.cancel(call) }
        }
    }

    func wake() {
        let woken = waiters.values
        waiters = [:]
        woken.forEach { $0.resume() }
    }

    private func cancel(_ call: Int) {
        cancelled += 1
        waiters.removeValue(forKey: call)?.resume()
    }
}

@MainActor
final class AgentActionFeedTests: XCTestCase {
    private func makePool() throws -> (DatabasePool, String) { try TestDatabase.createPool() }

    /// A second wait does not drop the first: both return on a wake.
    func testPollSleeperHoldsSeveralWaiters() async {
        let sleeper = PollSleeper()
        let first = Task { await sleeper.sleep(.seconds(1)) }
        await untilObserved { sleeper.calls == 1 }
        let second = Task { await sleeper.sleep(.seconds(2)) }
        await untilObserved { sleeper.calls == 2 }
        guard sleeper.waiting == 2 else {
            first.cancel()
            second.cancel()
            return XCTFail("one wait is kept of two")
        }
        sleeper.wake()
        await first.value
        await second.value
        XCTAssertEqual(sleeper.waiting, 0)
    }

    /// sha256 of "{}", the args the approve tests say the card showed.
    private static let emptyDigest = "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a"

    /// Wait for the observation to deliver `count` rows (ValueObservation is
    /// asynchronous): re-checked on each change of the feed's rows, no clock.
    private func waitForRows(_ feed: AgentActionFeed, count: Int) async {
        await untilObserved { feed.rows.count == count }
    }

    func testStartObservesConversationRows() async throws {
        let (pool, path) = try makePool()
        defer { TestDatabase.cleanup(path: path) }
        try await pool.write { db in
            try TestDatabase.insertAgentAction(db, conversationID: 1, turnID: "a")
            try TestDatabase.insertAgentAction(db, conversationID: 2, turnID: "b")
        }
        let feed = AgentActionFeed(dbPool: pool, cliRunner: FakeCLIRunner())
        feed.start(conversationID: 1)
        await waitForRows(feed, count: 1)
        XCTAssertEqual(feed.rows.map(\.turnID), ["a"])
        XCTAssertEqual(feed.cards(forTurn: "a").count, 1)
        XCTAssertTrue(feed.cards(forTurn: "zzz").isEmpty)
        XCTAssertEqual(feed.pendingCount, 1)

        _ = try await pool.write { db in try TestDatabase.insertAgentAction(db, conversationID: 1, turnID: "a2") }
        await waitForRows(feed, count: 2)
        XCTAssertEqual(feed.rows.count, 2)
        feed.stop()
    }

    func testApproveRunsCLIWithJSONAndTracksInFlight() async throws {
        let (pool, path) = try makePool()
        defer { TestDatabase.cleanup(path: path) }
        _ = try await pool.write { db in try TestDatabase.insertAgentAction(db) }
        let runner = FakeCLIRunner(stdout: Data(#"{"ok":true,"applied_ok":true,"error":"","action":{"id":1,"status":"applied"}}"#.utf8))
        let feed = AgentActionFeed(dbPool: pool, cliRunner: runner)
        feed.start(conversationID: 1)
        await waitForRows(feed, count: 1)

        await feed.approve(1, shownArgs: "{}")
        XCTAssertEqual(runner.invocations, [["actions", "approve", "1", "--args-sha256", Self.emptyDigest, "--json"]])
        XCTAssertTrue(feed.inFlight.isEmpty)
        XCTAssertNil(feed.lastError)

        await feed.reject(1)
        await feed.retry(1)
        XCTAssertEqual(runner.invocations.count, 3)
        XCTAssertEqual(runner.invocations[1], ["actions", "reject", "1", "--json"])
        XCTAssertEqual(runner.invocations[2], ["actions", "apply", "1", "--json"])
    }

    /// #166: card edits ride `--patch` before `--json`; no patch, no flag.
    func testApproveWithPatchPassesTheEdits() async throws {
        let (pool, path) = try makePool()
        defer { TestDatabase.cleanup(path: path) }
        _ = try await pool.write { db in try TestDatabase.insertAgentAction(db) }
        let runner = FakeCLIRunner(stdout: Data(#"{"ok":true,"applied_ok":true,"error":""}"#.utf8))
        let feed = AgentActionFeed(dbPool: pool, cliRunner: runner)
        feed.start(conversationID: 1)
        await waitForRows(feed, count: 1)

        await feed.approve(1, shownArgs: "{}", patch: #"{"text":"-edited"}"#)
        XCTAssertEqual(runner.invocations, [
            ["actions", "approve", "1", "--args-sha256", Self.emptyDigest, "--patch", #"{"text":"-edited"}"#, "--json"]
        ])
        feed.stop()
    }

    func testApproveSurfacesExecutionErrorFromEnvelope() async throws {
        let (pool, path) = try makePool()
        defer { TestDatabase.cleanup(path: path) }
        _ = try await pool.write { db in try TestDatabase.insertAgentAction(db) }
        let json = #"{"ok":true,"applied_ok":false,"error":"issuetype: invalid","action":{"id":1,"status":"failed"}}"#
        let runner = FakeCLIRunner(stdout: Data(json.utf8))
        let feed = AgentActionFeed(dbPool: pool, cliRunner: runner)
        await feed.approve(1, shownArgs: "{}")
        XCTAssertEqual(feed.rowErrors[1]?.message, "issuetype: invalid", "the failure belongs on the row's card")
        XCTAssertNil(feed.lastError, "a row's failure is not a feed-wide banner")
    }

    func testApproveSurfacesProcessFailure() async throws {
        let (pool, path) = try makePool()
        defer { TestDatabase.cleanup(path: path) }
        struct Boom: Error {}
        let feed = AgentActionFeed(dbPool: pool, cliRunner: FakeCLIRunner(error: Boom()))
        await feed.approve(1, shownArgs: "{}")
        XCTAssertNotNil(feed.rowErrors[1])
        XCTAssertTrue(feed.inFlight.isEmpty)
    }

    /// Backlog 2026-09-30 (SQLITE_BUSY on Approve): the failed approve leaves
    /// the row `pending`, so its card's Retry re-runs `approve` through the
    /// same CLI path — which clears the row's error when it succeeds, and
    /// never touches another row's error.
    func testRetriedApproveClearsOnlyItsOwnRowError() async throws {
        let (pool, path) = try makePool()
        defer { TestDatabase.cleanup(path: path) }
        struct Busy: LocalizedError { var errorDescription: String? { "database is locked (5) (SQLITE_BUSY)" } }
        let runner = FakeCLIRunner(error: Busy())
        let feed = AgentActionFeed(dbPool: pool, cliRunner: runner)
        await feed.approve(1, shownArgs: "{}")
        await feed.approve(2, shownArgs: "{}")
        XCTAssertEqual(feed.rowErrors[1], AgentActionFeed.RowError(verb: "approve", message: "database is locked (5) (SQLITE_BUSY)"))
        XCTAssertNotNil(feed.rowErrors[2])

        runner.shouldThrow = nil
        await feed.approve(1, shownArgs: "{}")
        XCTAssertEqual(runner.invocations.last, ["actions", "approve", "1", "--args-sha256", Self.emptyDigest, "--json"])
        XCTAssertNil(feed.rowErrors[1], "a successful retry clears the card's error")
        XCTAssertNotNil(feed.rowErrors[2], "another card's failure stays until that card is retried")

        feed.stop()
        XCTAssertTrue(feed.rowErrors.isEmpty, "stop() drops the previous conversation's errors")
    }

    /// The card keys its Retry on the failed verb: a failed Reject must be
    /// recorded as a reject, never as something a Retry would approve.
    func testFailedRejectIsRecordedAsReject() async throws {
        let (pool, path) = try makePool()
        defer { TestDatabase.cleanup(path: path) }
        struct Boom: Error {}
        let feed = AgentActionFeed(dbPool: pool, cliRunner: FakeCLIRunner(error: Boom()))
        await feed.reject(1)
        XCTAssertEqual(feed.rowErrors[1]?.verb, "reject")
        XCTAssertEqual(feed.rowErrors[1]?.isApprove, false)
    }

    /// The approve carries the digest of the exact args text the card
    /// rendered (UTF-8 bytes, as Go's `tools.ArgsSHA256` hashes the stored
    /// `args_json`), so Go refuses it if the row changed underneath.
    func testApprovePinsTheShownArgsDigest() async throws {
        let (pool, path) = try makePool()
        defer { TestDatabase.cleanup(path: path) }
        let runner = FakeCLIRunner(stdout: Data(#"{"ok":true,"applied_ok":true,"error":""}"#.utf8))
        let feed = AgentActionFeed(dbPool: pool, cliRunner: runner)
        let shown = #"{"text":"Привет — café","reason":"r"}"#
        // `printf '%s' '<shown>' | shasum -a 256`, and Go's ArgsSHA256 alike.
        let digest = "7ff923b64f06b45831333de401fd4ab47effe47fd0781d3ba3cc9b5a313aa98e"
        XCTAssertEqual(AgentActionFeed.argsSHA256(shown), digest)
        await feed.approve(5, shownArgs: shown)
        XCTAssertEqual(runner.invocations, [["actions", "approve", "5", "--args-sha256", digest, "--json"]])
    }

    /// Allow always on a built-in call (#2595): `actions approve --always`, pinned to the digest the card showed; through
    /// the tower (the Inbox's feed) it is `approveAlways`, never a plain approve.
    func testApproveAlwaysRunsApproveWithAlways() async throws {
        let (pool, path) = try makePool()
        defer { TestDatabase.cleanup(path: path) }
        let runner = FakeCLIRunner(stdout: Data(#"{"ok":true,"applied_ok":true,"error":""}"#.utf8))
        let feed = AgentActionFeed(dbPool: pool, cliRunner: runner)
        await feed.approveAlways(5, digest: Self.emptyDigest)
        XCTAssertEqual(runner.invocations, [["actions", "approve", "5", "--args-sha256", Self.emptyDigest, "--always", "--json"]])
        var sent: [AgentActionFeed.TowerDecision] = []
        feed.towerDecide = { decision, _ in sent.append(decision); return nil }
        await feed.approveAlways(6, digest: Self.emptyDigest)
        XCTAssertEqual(sent, [.approveAlways(argsSHA256: Self.emptyDigest)])
        XCTAssertEqual(runner.invocations.count, 1, "the tower path runs no CLI")
    }

    /// A refused Allow always (the CLI's failure) stays on its card as an approve's error, so the card's Allow becomes
    /// Retry and the row keeps its pending state.
    func testApproveAlwaysFailureIsAnApproveError() async throws {
        let (pool, path) = try makePool()
        defer { TestDatabase.cleanup(path: path) }
        let feed = AgentActionFeed(dbPool: pool, cliRunner: FakeCLIRunner(error: CLIRunnerError.nonZeroExit(code: 1, stderr: "no")))
        await feed.approveAlways(5, digest: Self.emptyDigest)
        XCTAssertEqual(feed.rowErrors[5]?.isApprove, true)
        XCTAssertEqual(feed.rowErrors[5]?.isApproveAlways, true, "its Retry presses Allow always again")
        XCTAssertFalse(feed.inFlight.contains(5))
        await feed.approve(5, shownArgs: "{}")
        XCTAssertEqual(feed.rowErrors[5]?.isApproveAlways, false, "a failed plain Allow retries as Allow")
    }

    func testApproveAllPendingForTurn() async throws {
        let (pool, path) = try makePool()
        defer { TestDatabase.cleanup(path: path) }
        try await pool.write { db in
            try TestDatabase.insertAgentAction(db, turnID: "t")
            try TestDatabase.insertAgentAction(db, turnID: "t", status: "applied")
            try TestDatabase.insertAgentAction(db, turnID: "t")
            try TestDatabase.insertAgentAction(db, turnID: "other")
        }
        let runner = FakeCLIRunner(stdout: Data(#"{"ok":true,"applied_ok":true,"error":"","action":{"id":1,"status":"applied"}}"#.utf8))
        let feed = AgentActionFeed(dbPool: pool, cliRunner: runner)
        feed.start(conversationID: 1)
        await waitForRows(feed, count: 4)
        await feed.approveAllPending(forTurn: "t")
        XCTAssertEqual(runner.invocations.map { $0[2] }.sorted(), ["1", "3"])
        // Each approve pins its own row's args (the helper's default args_json).
        let rowDigest = "ae3502b2c65f899b87e330edd820df7aa85833a72544f9208cc8ffee35fe7e91"
        XCTAssertEqual(runner.invocations.map { Array($0[3...4]) }, [["--args-sha256", rowDigest], ["--args-sha256", rowDigest]])
    }

    /// A Slack send is approved on its own card (its text edits and workspace pick ride that Approve's `--patch`):
    /// Approve all leaves it pending instead of approving the stored draft.
    func testApproveAllLeavesSlackSendsToTheirOwnCard() async throws {
        let (pool, path) = try makePool()
        defer { TestDatabase.cleanup(path: path) }
        try await pool.write { db in
            try TestDatabase.insertAgentAction(db, turnID: "t")
            try TestDatabase.insertAgentAction(db, tool: "send_slack_message", external: true,
                                               argsJSON: #"{"text":"draft"}"#, turnID: "t")
            try TestDatabase.insertAgentAction(db, tool: "create_jira_issue", external: true, turnID: "t")
        }
        let runner = FakeCLIRunner(stdout: Data(#"{"ok":true,"applied_ok":true,"error":""}"#.utf8))
        let feed = AgentActionFeed(dbPool: pool, cliRunner: runner)
        feed.start(conversationID: 1)
        await waitForRows(feed, count: 3)
        XCTAssertEqual(feed.bulkApprovable(forTurn: "t").map(\.id).sorted(), [1, 3])
        await feed.approveAllPending(forTurn: "t")
        XCTAssertEqual(runner.invocations.map { $0[2] }.sorted(), ["1", "3"], "the Slack send waits for its own Approve")
        feed.stop()
    }

    /// A whole-text tool's card may offer no Approve (its text did not reach it whole), so Approve all leaves every
    /// such row to its own card.
    func testApproveAllLeavesWholeTextToolsToTheirOwnCard() async throws {
        let (pool, path) = try makePool()
        defer { TestDatabase.cleanup(path: path) }
        let tools = ChatAgentAction.wholeTextTools.sorted()
        XCTAssertTrue(tools.contains("artifact_edit"))
        try await pool.write { db in
            try TestDatabase.insertAgentAction(db, turnID: "t")
            try TestDatabase.insertAgentAction(db, tool: "create_jira_issue", external: true, turnID: "t")
            for tool in tools { try TestDatabase.insertAgentAction(db, tool: tool, turnID: "t") }
        }
        let runner = FakeCLIRunner(stdout: Data(#"{"ok":true,"applied_ok":true,"error":""}"#.utf8))
        let feed = AgentActionFeed(dbPool: pool, cliRunner: runner)
        feed.start(conversationID: 1)
        await waitForRows(feed, count: 2 + tools.count)
        XCTAssertEqual(feed.bulkApprovable(forTurn: "t").map(\.id).sorted(), [1, 2])
        await feed.approveAllPending(forTurn: "t")
        XCTAssertEqual(runner.invocations.map { $0[2] }.sorted(), ["1", "2"])
        feed.stop()
    }

    // MARK: - Cross-process writes

    /// Every `agent_actions` row is written by a `watchtower` SUBPROCESS — the
    /// chat-mode MCP server inserts proposals, `watchtower actions …` transitions
    /// them. GRDB `ValueObservation` only fires on writes made through the app's
    /// own writer connection, so the observation alone leaves the feed blind to
    /// exactly the writes that matter. A second `DatabasePool` on the same file
    /// stands in for that subprocess.
    func testObservationIsBlindToAnotherConnectionUntilRefresh() async throws {
        let (pool, path) = try makePool()
        defer { TestDatabase.cleanup(path: path) }
        // Seed through the app's own pool and wait for it: the observation is
        // then provably live, so what follows measures the observation, not a
        // race with its first fetch.
        _ = try await pool.write { db in try TestDatabase.insertAgentAction(db, conversationID: 1, turnID: "seed") }
        let feed = AgentActionFeed(dbPool: pool, cliRunner: FakeCLIRunner())
        feed.start(conversationID: 1)
        await waitForRows(feed, count: 1)

        let otherPool = try DatabasePool(path: path)
        _ = try await otherPool.write { db in try TestDatabase.insertAgentAction(db, conversationID: 1, turnID: "cli") }
        // Nothing is scheduled by another connection's commit: let whatever
        // the main actor and the app's pool already hold run, then look.
        _ = try await pool.read { _ in }
        await Task { @MainActor in }.value
        XCTAssertEqual(feed.rows.map(\.turnID), ["seed"], "ValueObservation cannot see another connection's write")

        feed.refresh()
        XCTAssertEqual(feed.rows.map(\.turnID), ["seed", "cli"])
        feed.stop()
    }

    /// The `TargetWatchesViewModel.refreshEvents` precedent: the CLI just wrote
    /// on another connection, so refetch when it returns instead of waiting for
    /// an observation that will never fire.
    func testApproveRefreshesRowsAfterCLI() async throws {
        let (pool, path) = try makePool()
        defer { TestDatabase.cleanup(path: path) }
        let id = try await pool.write { db in try TestDatabase.insertAgentAction(db, conversationID: 1) }
        let runner = FakeCLIRunner(stdout: Data(#"{"ok":true,"applied_ok":true,"error":""}"#.utf8))
        let feed = AgentActionFeed(dbPool: pool, cliRunner: runner)
        feed.start(conversationID: 1)
        await waitForRows(feed, count: 1)
        XCTAssertEqual(feed.rows.first?.status, "pending")

        // What `watchtower actions approve` does, from its own connection.
        let otherPool = try DatabasePool(path: path)
        try await otherPool.write { db in
            try db.execute(sql: "UPDATE agent_actions SET status = 'applied' WHERE id = ?", arguments: [id])
        }
        await feed.approve(id, shownArgs: "{}")
        XCTAssertEqual(feed.rows.first?.status, "applied", "the card must reflect what the CLI wrote")
        XCTAssertNil(feed.lastError)
        feed.stop()
    }

    /// A proposal is inserted mid-turn by the chat-mode MCP subprocess, with no
    /// CLI call of ours to hang a refetch on — the poll is what surfaces it
    /// (`IdeasViewModel.startPolling`'s safety-net poll).
    func testPollSurfacesRowsWrittenByAnotherConnection() async throws {
        let (pool, path) = try makePool()
        defer { TestDatabase.cleanup(path: path) }
        _ = try await pool.write { db in try TestDatabase.insertAgentAction(db, conversationID: 1, turnID: "seed") }
        let sleeper = PollSleeper()
        let feed = AgentActionFeed(dbPool: pool, cliRunner: FakeCLIRunner(), pollInterval: .milliseconds(50)) {
            await sleeper.sleep($0)
        }
        feed.start(conversationID: 1)
        await waitForRows(feed, count: 1)
        await untilObserved { sleeper.calls == 1 }
        XCTAssertEqual(sleeper.intervals, [.milliseconds(50)])

        let otherPool = try DatabasePool(path: path)
        _ = try await otherPool.write { db in try TestDatabase.insertAgentAction(db, conversationID: 1, turnID: "mcp") }
        sleeper.wake() // the poll's interval is up
        await untilObserved { feed.rows.count >= 2 }
        XCTAssertEqual(feed.rows.map(\.turnID), ["seed", "mcp"], "the poll must surface the subprocess's insert")
        await untilObserved { sleeper.calls == 2 } // the next interval started

        feed.stop()
        XCTAssertTrue(feed.rows.isEmpty)
        await untilObserved { sleeper.cancelled == 1 } // stop() cancelled the waiting poll
        _ = try await otherPool.write { db in try TestDatabase.insertAgentAction(db, conversationID: 1, turnID: "after-stop") }
        await Task { @MainActor in }.value
        XCTAssertTrue(feed.rows.isEmpty, "stop() must cancel the poll")
        XCTAssertEqual(sleeper.calls, 2, "no poll interval after stop()")
    }

    /// Seeds goal chat 1 with a line queued as message 1, held while the agent is busy.
    private func seedLine(_ pool: DatabasePool) async throws {
        try await pool.write { db in
            let project = try TestDatabase.insertWorkbench(db)
            try db.execute(sql: """
                INSERT INTO session_messages (id, workbench_id, kind, text, created_at, state, hold_reason)
                VALUES (1, ?, 'message', 'run the tests', '2026-05-04T12:00:00Z', 'queued', 'agent_busy')
                """, arguments: [project])
            try TestDatabase.insertAgentAction(
                db, tool: "watchman_agent_line", surface: "watchman", conversationID: 1, contextType: "watchman_goal",
                status: "applied", resultJSON: #"{"message_id":1,"line":"Line to #12"}"#
            )
        }
    }

    /// The goal chat's card of a line to an agent says what became of the line. The daemon writes the message row, so
    /// only the poll sees it: it runs faster while a line waits, and slows down once none does (#3950).
    func testLineToAnAgentFollowsItsMessageRow() async throws {
        let (pool, path) = try makePool()
        defer { TestDatabase.cleanup(path: path) }
        try await seedLine(pool)
        let sleeper = PollSleeper()
        let feed = AgentActionFeed(dbPool: pool, cliRunner: FakeCLIRunner(), pollInterval: .seconds(30),
                                   linePollInterval: .seconds(5)) { await sleeper.sleep($0) }
        feed.start(conversationID: 1)
        await waitForRows(feed, count: 1)
        XCTAssertEqual(feed.rows.first?.lineState, "waiting: the agent is busy")
        XCTAssertEqual(feed.rows.first?.lineKind, .waiting)
        await untilObserved { sleeper.intervals.last == .seconds(5) }

        let daemon = try DatabasePool(path: path)
        try await daemon.write { db in
            try db.execute(sql: "UPDATE session_messages SET state = 'failed', reason = 'unknown_after_restart', hold_reason = ''")
        }
        sleeper.wake()
        await untilObserved { sleeper.intervals.last == .seconds(30) }
        XCTAssertEqual(feed.rows.first?.lineKind, .failed)
        XCTAssertEqual(feed.rows.first?.lineState, "delivery not confirmed")
        feed.stop()
    }

    /// The message row is gone (its workbench was cleaned up): the card keeps its status word, and nothing waits.
    func testLineWhoseRowIsGoneKeepsTheStatusWord() async throws {
        let (pool, path) = try makePool()
        defer { TestDatabase.cleanup(path: path) }
        try await seedLine(pool)
        try await pool.write { db in try db.execute(sql: "DELETE FROM session_messages") }
        let sleeper = PollSleeper()
        let feed = AgentActionFeed(dbPool: pool, cliRunner: FakeCLIRunner()) { await sleeper.sleep($0) }
        feed.start(conversationID: 1)
        await waitForRows(feed, count: 1)
        XCTAssertNil(feed.rows.first?.lineState)
        await untilObserved { sleeper.calls >= 1 }
        XCTAssertEqual(sleeper.intervals, [.seconds(30)])
        XCTAssertNil(feed.lastError)
        feed.stop()
    }

    /// Minor 22: a per-row failure inside `approveAllPending` must survive the
    /// next row's run — the batch clears the error once, up front.
    func testApproveAllPendingKeepsTheFirstFailuresError() async throws {
        let (pool, path) = try makePool()
        defer { TestDatabase.cleanup(path: path) }
        try await pool.write { db in
            try TestDatabase.insertAgentAction(db, turnID: "t")
            try TestDatabase.insertAgentAction(db, turnID: "t")
        }
        let runner = FailingOnceCLIRunner()
        let feed = AgentActionFeed(dbPool: pool, cliRunner: runner)
        feed.start(conversationID: 1)
        await waitForRows(feed, count: 2)

        await feed.approveAllPending(forTurn: "t")
        XCTAssertEqual(runner.invocations.count, 2)
        XCTAssertEqual(feed.rowErrors[1]?.message, "boom", "the failure must not be cleared by the next row's run")
        XCTAssertNil(feed.rowErrors[2])
    }

    /// I6: a stream that dies before any assistant text persists leaves its
    /// proposals with no message to hang a card under. Those rows are still
    /// actionable, so the list needs them; a decided one does not.
    func testUnattachedFiltersByTurnAndTerminalStatus() async throws {
        let (pool, path) = try makePool()
        defer { TestDatabase.cleanup(path: path) }
        try await pool.write { db in
            try TestDatabase.insertAgentAction(db, turnID: "attached")
            try TestDatabase.insertAgentAction(db, turnID: "orphan")
            try TestDatabase.insertAgentAction(db, turnID: "orphan-applied", status: "applied")
            try TestDatabase.insertAgentAction(db, turnID: "orphan-rejected", status: "rejected")
            try TestDatabase.insertAgentAction(db, turnID: "orphan-failed", status: "failed")
        }
        let feed = AgentActionFeed(dbPool: pool, cliRunner: FakeCLIRunner())
        feed.start(conversationID: 1)
        await waitForRows(feed, count: 5)

        XCTAssertEqual(
            AgentActionFeed.unattached(rows: feed.rows, messageTurnIDs: ["attached"]).map(\.turnID),
            ["orphan", "orphan-failed"]
        )
        XCTAssertEqual(AgentActionFeed.unattached(rows: feed.rows, messageTurnIDs: []).count, 3)
        XCTAssertTrue(AgentActionFeed.unattached(
            rows: feed.rows,
            messageTurnIDs: ["attached", "orphan", "orphan-applied", "orphan-rejected", "orphan-failed"]
        ).isEmpty)
        feed.stop()
    }

    /// A read that FAILS is not a read that found nothing. `refresh` keeps the
    /// cards it has and reports; `outcomesBlock` reports and returns nil rather
    /// than telling the model nothing was decided on a proposal that was.
    func testReadFailureIsReportedInsteadOfLookingLikeNothingHappened() async throws {
        let (pool, path) = try makePool()
        defer { TestDatabase.cleanup(path: path) }
        _ = try await pool.write { db in
            try TestDatabase.insertAgentAction(db, conversationID: 1, turnID: "a",
                                               status: "applied", appliedAt: "2026-09-04T10:05:00Z")
        }
        let feed = AgentActionFeed(dbPool: pool, cliRunner: FakeCLIRunner())
        feed.start(conversationID: 1)
        await waitForRows(feed, count: 1)

        // A failure no retry can fix: the table the feed reads is gone.
        let otherPool = try DatabasePool(path: path)
        try await otherPool.write { db in try db.execute(sql: "DROP TABLE agent_actions") }

        feed.lastError = nil
        feed.refresh()
        XCTAssertEqual(feed.rows.count, 1, "a failed read must not empty the card list")
        XCTAssertNotNil(feed.lastError, "a failed refresh must not pass for an up-to-date one")

        feed.lastError = nil
        let after = try XCTUnwrap(ISO8601DateFormatter().date(from: "2026-09-04T10:00:00Z"))
        XCTAssertNil(feed.outcomesBlock(after: after))
        XCTAssertNotNil(feed.lastError, "an unreadable outcome list must not read as 'nothing was decided'")
        feed.stop()
    }

    func testOutcomesBlockUsesTimestampFloor() async throws {
        let (pool, path) = try makePool()
        defer { TestDatabase.cleanup(path: path) }
        try await pool.write { db in
            try TestDatabase.insertAgentAction(db, status: "applied", resultJSON: #"{"target_id":9}"#, appliedAt: "2026-09-04T10:05:00Z")
            try TestDatabase.insertAgentAction(db, status: "rejected", decidedAt: "2026-09-04T09:00:00Z")
        }
        let feed = AgentActionFeed(dbPool: pool, cliRunner: FakeCLIRunner())
        feed.start(conversationID: 1)
        let after = try XCTUnwrap(ISO8601DateFormatter().date(from: "2026-09-04T10:00:00Z"))
        let block = try XCTUnwrap(feed.outcomesBlock(after: after))
        XCTAssertTrue(block.contains("#1 create_target: applied"))
        XCTAssertFalse(block.contains("#2"))
        XCTAssertNil(feed.outcomesBlock(after: nil), "no previous owner message → nothing to report")
        XCTAssertEqual(AgentActionFeed.timestampString(after), "2026-09-04T10:00:00Z")
    }
}

/// Fails only its first invocation — models one row of a batch approve failing
/// while the rest succeed.
private final class FailingOnceCLIRunner: CLIRunnerProtocol, @unchecked Sendable {
    private struct Boom: LocalizedError {
        var errorDescription: String? { "boom" }
    }

    private let lock = NSLock()
    private var _invocations: [[String]] = []
    var invocations: [[String]] { lock.withLock { _invocations } }

    func run(args: [String]) async throws -> Data {
        let call = lock.withLock { () -> Int in
            _invocations.append(args)
            return _invocations.count
        }
        if call == 1 { throw Boom() }
        return Data(#"{"ok":true,"applied_ok":true,"error":""}"#.utf8)
    }
}
