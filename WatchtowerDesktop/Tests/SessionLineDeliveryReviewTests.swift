import os
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// A review round's line (board #328) goes through the same PROJ-12 gates as
/// an answered ask: pasted without Return unless the session's hooks vouch
/// for this run.
@MainActor
final class SessionLineDeliveryReviewTests: XCTestCase {
    private var sessions: [FakeTerminalSession] = []
    private var folder: URL!
    private var center: TerminalCenter!
    private var delivery: SessionLineDelivery!
    private var sessionID: Int64 = 0

    override func setUp() async throws {
        try await super.setUp()
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt review \(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        sessions = []
        center = TerminalCenter(
            makeProcess: { [weak self] in
                let session = FakeTerminalSession()
                self?.sessions.append(session)
                return session
            },
            signaller: ProcessGroupSignaller(signal: { _, _ in }, isAlive: { _ in false }, sleep: { _ in })
        )
        center.shell = { "/bin/zsh" }
        center.transcriptExists = { _ in true }
        delivery = SessionLineDelivery(terminalCenter: center)
        delivery.refreshStates = { true }
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let acme = folder.path
        let session = try await pool.write { db -> TerminalSession in
            let project = try TestDatabase.insertWorkbench(db, folder: acme)
            return try TerminalSessionQueries.create(db, .init(
                projectID: project, kind: .claude, title: "s", folderPath: acme,
                agentSessionID: UUID().uuidString.lowercased()
            ))
        }
        center.start(session, fresh: true)
        sessionID = session.id
    }

    override func tearDown() async throws {
        try? FileManager.default.removeItem(at: folder)
        try await super.tearDown()
    }

    func testReviewLineWithoutHookStateIsTypedNotSubmitted() async {
        delivery.hasHookState = { _ in false }
        let line = ReviewDeliveryLine.line(roundID: 7, comments: 2)
        let result = await delivery.deliverLine(line, key: .review(7), sessionID: sessionID) { _ in }
        XCTAssertEqual(result, .typed)
        XCTAssertEqual(sessions[0].host.lines.map(\.submitIf), [false], "the host is asked for no Return")
        XCTAssertFalse(sessions[0].inputs.contains([0x0D]), "no Return without hook state")
    }

    func testReviewLineWithHooksIsSubmitted() async {
        delivery.hasHookState = { _ in true }
        let line = ReviewDeliveryLine.line(roundID: 7, comments: 2)
        let result = await delivery.deliverLine(line, key: .review(7), sessionID: sessionID) { _ in }
        XCTAssertEqual(result, .submitted)
        XCTAssertEqual(sessions[0].inputs.last, [0x0D])
    }

    func testReviewLineIsHeldWhileAPermissionPromptShows() async {
        delivery.needsApproval = { _ in true }
        let result = await delivery.deliverLine("x", key: .review(7), sessionID: sessionID) { _ in }
        XCTAssertEqual(result, .held)
        XCTAssertTrue(sessions[0].inputs.isEmpty)
        XCTAssertEqual(delivery.heldKeys(sessionID: sessionID), [.review(7)])
    }

    /// PROJ-12 (#3033): the host gave the held Return up after the owner's
    /// own, which may have answered the open call's prompt: nobody knows
    /// whether the round's line went, so never `.typed`, never `.submitted`.
    func testAReviewLineTheOwnerReturnedHimself() async {
        delivery.hasHookState = { _ in true }
        center.toolCallOpen = { _ in true }
        var tried: [SessionLineDelivery.HeldEvent] = []
        let result = await delivery.deliverLine("review 7", key: .review(7), sessionID: sessionID) { tried.append($0) }
        XCTAssertEqual(result, .returnHeld)
        XCTAssertEqual(delivery.lookFirst(sessionID), WorkchatOutgoing.lookFirstToolOpen)
        center.ownerInput(sessionID, [0x0D])
        sessions[0].host.giveUpHeldReturn()
        XCTAssertEqual(tried, [.tried(.unknown)])
        center.toolCallOpen = { _ in false }
        XCTAssertNil(delivery.lookFirst(sessionID))
    }

    /// PROJ-12 (#3033): a spec review round's and a question's held Return is told to its center, whatever its end.
    func testASpecReviewLinesHeldReturnEndReachesItsCenter() async {
        delivery.hasHookState = { _ in true }
        center.toolCallOpen = { _ in true }
        var round: [SessionLineDelivery.HeldEvent] = []
        let sent = await delivery.deliverSpecReviewLine("round 1", askID: 7, sessionID: sessionID) { round.append($0) }
        XCTAssertEqual(sent, .returnHeld)
        sessions[0].host.giveUpHeldReturn()
        XCTAssertEqual(round, [.tried(.typed)])

        sessions[0].onOwnerInput?([0x0D]) // through the pane: the host sees its prompt empty too
        var question: [SessionLineDelivery.HeldEvent] = []
        let asked = await delivery.deliverSpecReviewQuestion("Per user?", questionID: 5, sessionID: sessionID) {
            question.append($0)
        }
        XCTAssertEqual(asked, .returnHeld)
        center.hostLinkMoved(sessionID, connected: false)
        sessions[0].onExit?(0)
        XCTAssertEqual(question, [.tried(.unknown)])
    }

    /// PROJ-12 (#3033): the app quits with the lines' Returns held and their run not seen to end: no line's center
    /// hears "not sent", and a Watchman correction stays stored as unconfirmed, so a relaunch offers no Retry.
    func testAHeldReturnLetGoIsNeverToldAsNotSent() async {
        delivery.hasHookState = { _ in true }
        center.toolCallOpen = { _ in true }
        let sends = WatchmanCorrectionSends()
        let written = OSAllocatedUnfairLock<[WatchmanFeedbackWrite]>(initialState: [])
        let bothWrites = expectation(description: "the held Return's write, then its end's")
        bothWrites.expectedFulfillmentCount = 2
        let write: WatchmanCorrectionSends.Write = { change in
            written.withLock { $0.append(change) }
            bothWrites.fulfill()
            return true
        }
        let item = WatchmanItem(id: 9, workbenchID: 1, workbenchName: "acme", sessionID: sessionID, targetID: 1,
                                outcome: "answered", question: "Which?", choice: "A", rationale: "", confidence: "low",
                                category: "design", createdAt: Date(), decidedAt: Date())
        sends.states[9] = .sending
        let sent = await delivery.deliverLine("use B", key: .watchmanCorrection(9), sessionID: sessionID) {
            sends.heldLineTried($0, item: item, lookFirst: nil, write: write)
        }
        XCTAssertEqual(sent, .returnHeld)
        await sends.settle(sent, item: item, lookFirst: nil, write: write)
        await center.detachAll()
        await fulfillment(of: [bothWrites], timeout: 10)
        XCTAssertEqual(Set(written.withLock { $0 }.map { "\($0)" }).count, 1, "\(written.withLock { $0 })")
        XCTAssertEqual(written.withLock { $0 }.last, .correctionProblem(9, WatchmanItem.unconfirmedCorrection))
        XCTAssertEqual(sends.states[9], .done(WatchmanJournalCopy.mayHaveReached(sessionID)))
    }

    /// The owner closes the session while its Return is held: the pane follows the run no more, but the host may still
    /// press the Return before the stop takes it down. Its exit is no proof that the line was not sent.
    func testAHeldReturnOfASessionBeingClosedIsNeverToldAsNotSent() async {
        delivery.hasHookState = { _ in true }
        center.toolCallOpen = { _ in true }
        sessions[0].hosted = true
        sessions[0].stopAnswer = true
        sessions[0].exitsAfterStop = true
        var round: [SessionLineDelivery.HeldEvent] = []
        let sent = await delivery.deliverSpecReviewLine("round 1", askID: 7, sessionID: sessionID) { round.append($0) }
        XCTAssertEqual(sent, .returnHeld)
        await center.close(sessionID: sessionID)
        XCTAssertEqual(sessions[0].exitWaits.count, 1, "the run's exit came during the close")
        XCTAssertEqual(round, [.tried(.unknown)])
    }

    /// The same quit for a spec review round and a question to the author.
    func testASpecReviewReturnLetGoIsNeverToldAsNotSent() async {
        delivery.hasHookState = { _ in true }
        center.toolCallOpen = { _ in true }
        var round: [SessionLineDelivery.HeldEvent] = []
        let sent = await delivery.deliverSpecReviewLine("round 1", askID: 7, sessionID: sessionID) { round.append($0) }
        XCTAssertEqual(sent, .returnHeld)
        await center.detachAll()
        XCTAssertEqual(round, [.tried(.unknown)])
    }

    func testASpecReviewQuestionLetGoIsNeverToldAsNotSent() async {
        delivery.hasHookState = { _ in true }
        center.toolCallOpen = { _ in true }
        var question: [SessionLineDelivery.HeldEvent] = []
        let sent = await delivery.deliverSpecReviewQuestion("Per user?", questionID: 5, sessionID: sessionID) {
            question.append($0)
        }
        XCTAssertEqual(sent, .returnHeld)
        await center.detachAll()
        XCTAssertEqual(question, [.tried(.unknown)])
    }

    func testOnlyPhoneInputKeepsFormatCharacters() {
        XCTAssertTrue(SessionLineDelivery.LineKey.input("a").keepsFormatCharacters)
        XCTAssertFalse(SessionLineDelivery.LineKey.ask(1).keepsFormatCharacters)
        XCTAssertFalse(SessionLineDelivery.LineKey.review(1).keepsFormatCharacters)
    }

    /// Only the phone's lines are held by the host over text in the prompt
    /// (PROJ-16); a review's, an answer's and the Workchat's are typed
    /// beside it without their Return (PROJ-12).
    func testOnlyPhoneInputHoldsOverPromptText() {
        XCTAssertTrue(SessionLineDelivery.LineKey.input("a").holdsOverPromptText)
        XCTAssertFalse(SessionLineDelivery.LineKey.ask(1).holdsOverPromptText)
        XCTAssertFalse(SessionLineDelivery.LineKey.review(1).holdsOverPromptText)
        XCTAssertFalse(SessionLineDelivery.LineKey.workchat(UUID()).holdsOverPromptText)
        XCTAssertFalse(SessionLineDelivery.LineKey.specReview(1).holdsOverPromptText)
    }
}
