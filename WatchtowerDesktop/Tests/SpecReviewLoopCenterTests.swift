import XCTest
import GRDB
import WatchtowerTestSupport
import WatchtowerCore
@testable import WatchtowerDesktop

@MainActor
private final class FakeLineDelivery: SpecReviewLineDelivering {
    var answers: [SessionLineDelivery.Delivery] = []
    private(set) var lines: [(line: String, askID: Int64, sessionID: Int64)] = []

    func deliverSpecReviewLine(
        _ line: String,
        askID: Int64,
        sessionID: Int64,
        onHeldEvent: @escaping (SessionLineDelivery.HeldEvent) -> Void
    ) async -> SessionLineDelivery.Delivery {
        lines.append((line, askID, sessionID))
        onHeld = onHeldEvent
        return answers.isEmpty ? .submitted : answers.removeFirst()
    }

    /// How the last line's held Return ended is told here.
    private(set) var onHeld: ((SessionLineDelivery.HeldEvent) -> Void)?

    private(set) var forgotten: [Int64] = []
    func forgetSpecReviewLine(askID: Int64) { forgotten.append(askID) }

    var gone = false
    func specReviewSessionGone(sessionID: Int64) -> Bool { gone }
}

@MainActor
private final class FakeReveal: SpecReviewRevealing {
    private(set) var asks: [Int64] = []
    private(set) var reasons: [String] = []
    func specReviewReveal(askID: Int64, reason: String) async throws {
        asks.append(askID)
        reasons.append(reason)
    }
}

@MainActor
final class SpecReviewLoopCenterTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var delivery: FakeLineDelivery!
    private var cli: FakeReveal!
    private var center: SpecReviewLoopCenter!
    private var defaults: UserDefaults!
    private var project: Int64 = 0
    private var session: Int64 = 0

    override func setUp() async throws {
        (pool, path) = try TestDatabase.createPool()
        delivery = FakeLineDelivery()
        cli = FakeReveal()
        defaults = try XCTUnwrap(UserDefaults(suiteName: "SpecReviewLoopCenterTests-\(UUID().uuidString)"))
        center = SpecReviewLoopCenter(dbPool: pool, delivery: delivery, cli: cli, defaults: defaults)
        (project, session) = try await pool.write { d in
            let p = try TestDatabase.insertWorkbench(d)
            let s = try TerminalSessionQueries.create(d, .init(projectID: p, kind: .shell, title: "s", folderPath: "/tmp/acme"))
            return (p, s.id)
        }
    }

    override func tearDown() async throws {
        center.stop()
        TestDatabase.cleanup(path: path)
    }

    private func insertRound(round: Int = 1, finishedAt: String = "2026-10-26T10:00:00Z") async throws -> Int64 {
        try await pool.write { [project, session] d in
            let id = try TestDatabase.insertOwnerAsk(d, projectID: project, sessionID: session, kind: "review",
                                                     docPath: "docs/spec.md")
            try d.execute(sql: """
                INSERT INTO spec_reviews (ask_id, status, queued_at, finished_at, loop, round, open_items)
                VALUES (?, 'done', '2026-10-26T09:59:00Z', ?, 'author', ?, '[{"key":"ag:1","kind":"agreement","text":"a","note":"","round":1}]')
                """, arguments: [id, finishedAt, round])
            return id
        }
    }

    private func finishNextRound(askID: Int64, round: Int, finishedAt: String) async throws {
        try await pool.write { d in
            try d.execute(sql: "UPDATE spec_reviews SET round = ?, finished_at = ? WHERE ask_id = ?",
                          arguments: [round, finishedAt, askID])
        }
    }

    func testDeliversOncePerFinishedAt() async throws {
        let ask = try await insertRound()
        await center.poll()
        await center.poll()
        XCTAssertEqual(delivery.lines.map(\.line), [OwnerAskPrompt.specReviewLine(askID: ask, round: 1, items: 1)])
        XCTAssertEqual(delivery.lines.first?.sessionID, session)

        try await finishNextRound(askID: ask, round: 2, finishedAt: "2026-10-26T10:05:00Z")
        await center.poll()
        await center.poll()
        XCTAssertEqual(delivery.lines.map(\.line), [
            OwnerAskPrompt.specReviewLine(askID: ask, round: 1, items: 1),
            OwnerAskPrompt.specReviewLine(askID: ask, round: 2, items: 1)
        ])
        XCTAssertEqual(cli.asks, [])
    }

    func testNoSessionRevealsOnce() async throws {
        let ask = try await insertRound()
        delivery.answers = [.noSession, .noSession, .noSession]
        await center.poll()
        await center.poll()
        XCTAssertEqual(cli.asks, [ask])
        XCTAssertEqual(cli.reasons, ["session_gone"])
        XCTAssertEqual(delivery.lines.count, 1, "a revealed ask is not tried again")
    }

    /// Show Now ends the loop with reason owner, and the round's line never
    /// goes to the author after it.
    func testShowNowRevealsForTheOwner() async throws {
        let ask = try await insertRound()
        delivery.answers = [.held]
        await center.poll()
        XCTAssertEqual(center.hidden.map(\.askID), [ask])
        XCTAssertEqual(center.hidden.first?.round, 1)
        let shown = await center.showNow(askID: ask)
        XCTAssertTrue(shown)
        XCTAssertEqual(cli.asks, [ask])
        XCTAssertEqual(cli.reasons, ["owner"])
        XCTAssertEqual(delivery.forgotten, [ask], "its line leaves the session's order")
        XCTAssertEqual(delivery.lines.count, 1, "no line after Show Now")
    }

    func testHeldRetriesNextPoll() async throws {
        _ = try await insertRound()
        delivery.answers = [.held, .queued, .typed]
        await center.poll()
        await center.poll()
        await center.poll()
        await center.poll()
        XCTAssertEqual(delivery.lines.count, 3, "held and queued are tried again; typed counts as delivered")
        XCTAssertEqual(cli.asks, [])
    }

    /// P25 / spec §6.6 (#3436 fix round 1): a round whose line went
    /// `unknown` is never sent again, after a relaunch neither (a new center
    /// on the same defaults), and its row says so until the round changes.
    func testUnknownRoundIsNeverSentAgainAndShown() async throws {
        let ask = try await insertRound()
        delivery.answers = [.unknown]
        await center.poll()
        XCTAssertEqual(delivery.lines.count, 1)
        XCTAssertEqual(center.unknownAsks, [ask])
        await center.poll()
        XCTAssertEqual(delivery.lines.count, 1, "never sent again")

        center.stop()
        center = SpecReviewLoopCenter(dbPool: pool, delivery: delivery, cli: cli, defaults: defaults)
        await center.poll()
        XCTAssertEqual(delivery.lines.count, 1, "nor after a relaunch")
        XCTAssertEqual(center.unknownAsks, [ask], "the relaunched row still says so")

        try await finishNextRound(askID: ask, round: 2, finishedAt: "2026-10-26T10:05:00Z")
        await center.poll()
        XCTAssertEqual(delivery.lines.count, 2, "the next round goes")
        XCTAssertTrue(center.unknownAsks.isEmpty)
        XCTAssertNil(defaults.dictionary(forKey: SpecReviewLoopCenter.unknownKey), "the old round's mark is gone")
    }

    private func relaunch() {
        center.stop()
        center = SpecReviewLoopCenter(dbPool: pool, delivery: delivery, cli: cli, defaults: defaults)
    }

    /// PROJ-12 (#3033): the host held the round's Return and nobody saw how it ended: the round's row says so, and
    /// it is never sent again, after a relaunch neither.
    func testAHeldRoundWithAnUnknownEndIsShownAndNeverSentAgain() async throws {
        let ask = try await insertRound()
        delivery.answers = [.returnHeld]
        await center.poll()
        await center.poll()
        XCTAssertTrue(center.unknownAsks.isEmpty, "the host still holds it: nothing to say yet")

        delivery.onHeld?(.tried(.unknown))
        XCTAssertEqual(center.unknownAsks, [ask])
        await center.poll()
        XCTAssertEqual(center.unknownAsks, [ask])

        relaunch()
        await center.poll()
        XCTAssertEqual(center.unknownAsks, [ask], "the relaunched row still says so")
        XCTAssertEqual(delivery.lines.count, 1, "never sent again")
    }

    /// The app quits while the host holds the round's Return: the host may press it later, so the relaunched app
    /// says the round may have gone and does not send it again.
    func testARoundHeldAtTheQuitIsNotSentAgain() async throws {
        let ask = try await insertRound()
        delivery.answers = [.returnHeld]
        await center.poll()

        relaunch()
        await center.poll()
        XCTAssertEqual(delivery.lines.count, 1)
        XCTAssertEqual(center.unknownAsks, [ask])
    }

    /// A held Return that went, or that the owner sent or was left, leaves no mark.
    func testAHeldRoundThatWentLeavesNoMark() async throws {
        _ = try await insertRound()
        for end in [SessionLineDelivery.Delivery.submitted, .ownerReturned, .typed] {
            relaunch()
            delivery.answers = [.returnHeld]
            await center.poll()
            XCTAssertNotNil(defaults.dictionary(forKey: SpecReviewLoopCenter.unknownKey), "marked while held")
            delivery.onHeld?(.tried(end))
            XCTAssertNil(defaults.dictionary(forKey: SpecReviewLoopCenter.unknownKey), "\(end)")
            let sent = delivery.lines.count
            await center.poll()
            XCTAssertEqual(delivery.lines.count, sent, "\(end): not sent again this run")
            XCTAssertTrue(center.unknownAsks.isEmpty)
        }
    }

    /// The run ended with the Return held and the pane saw all of it: the round was not sent, so the next pass tries
    /// it again, and a session that is gone ends the loop.
    func testAHeldRoundThatNeverWentIsTriedAgain() async throws {
        let ask = try await insertRound()
        delivery.answers = [.returnHeld, .noSession]
        await center.poll()
        delivery.onHeld?(.tried(.noSession))
        XCTAssertTrue(center.unknownAsks.isEmpty)
        await center.poll()
        XCTAssertEqual(delivery.lines.count, 2)
        XCTAssertEqual(cli.asks, [ask])
    }

    /// Codex r1 #2: the marks are per database — another workspace's
    /// center pruning its own pending rounds leaves this one's alone.
    func testUnknownMarksBelongToTheirOwnDatabase() async throws {
        _ = try await insertRound()
        delivery.answers = [.unknown]
        await center.poll()
        XCTAssertEqual(delivery.lines.count, 1)

        let (otherPool, otherPath) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: otherPath) }
        let other = SpecReviewLoopCenter(dbPool: otherPool, delivery: FakeLineDelivery(), cli: FakeReveal(), defaults: defaults)
        await other.poll()

        center.stop()
        center = SpecReviewLoopCenter(dbPool: pool, delivery: delivery, cli: cli, defaults: defaults)
        await center.poll()
        XCTAssertEqual(delivery.lines.count, 1, "workspace A's unconfirmed line is not sent again")
    }

    /// Codex r1 #3: an unconfirmed round is never sent again, yet its loop
    /// still ends when its session is gone (SPECREVIEW-04).
    func testUnknownRoundStillRevealsAGoneSession() async throws {
        let ask = try await insertRound()
        delivery.answers = [.unknown]
        await center.poll()
        center.stop()
        center = SpecReviewLoopCenter(dbPool: pool, delivery: delivery, cli: cli, defaults: defaults)
        await center.poll()
        XCTAssertEqual(cli.asks, [], "a live session keeps its loop")

        delivery.gone = true
        await center.poll()
        await center.poll()
        XCTAssertEqual(cli.asks, [ask])
        XCTAssertEqual(cli.reasons, ["session_gone"])
        XCTAssertEqual(delivery.lines.count, 1, "never sent again")
    }

    /// Codex r2 #1: the same launch that marked a round `unknown` also ends
    /// its loop when the session goes (no new center, never a new send).
    func testUnknownRoundRevealsAGoneSessionInTheSameLaunch() async throws {
        let ask = try await insertRound()
        delivery.answers = [.unknown]
        await center.poll()
        await center.poll()
        XCTAssertEqual(cli.asks, [], "a live session keeps its loop")

        delivery.gone = true
        await center.poll()
        XCTAssertEqual(cli.asks, [ask])
        XCTAssertEqual(cli.reasons, ["session_gone"])
        XCTAssertEqual(delivery.lines.count, 1, "never sent again")
    }

    /// Rereview 2 minor: round 1's defaults value was a string array. It is
    /// unreadable now and ignored cleanly (round 1 never shipped: no line
    /// can have been marked by it), never a crash.
    func testAnOldFormatMarkIsIgnoredAndOverwritten() async throws {
        defaults.set(["1|2026-10-26T10:00:00Z"], forKey: SpecReviewLoopCenter.unknownKey)
        let ask = try await insertRound()
        delivery.answers = [.unknown]
        await center.poll()
        XCTAssertEqual(center.unknownAsks, [ask])
        XCTAssertNotNil(defaults.dictionary(forKey: SpecReviewLoopCenter.unknownKey))
    }
}
