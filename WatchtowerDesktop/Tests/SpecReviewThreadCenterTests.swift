import XCTest
import GRDB
import WatchtowerTestSupport
import WatchtowerCore
@testable import WatchtowerDesktop

/// What the question's line met in the session, one answer per try.
@MainActor
private final class FakeQuestionDelivery: SpecReviewQuestionDelivering {
    var answers: [SessionLineDelivery.Delivery] = []
    private(set) var lines: [(line: String, questionID: Int64, sessionID: Int64)] = []

    func deliverSpecReviewQuestion(
        _ line: String,
        questionID: Int64,
        sessionID: Int64,
        onHeldEvent: @escaping (SessionLineDelivery.HeldEvent) -> Void
    ) async -> SessionLineDelivery.Delivery {
        lines.append((line, questionID, sessionID))
        onHeld = onHeldEvent
        return answers.isEmpty ? .submitted : answers.removeFirst()
    }

    /// How the last line's held Return ended is told here.
    private(set) var onHeld: ((SessionLineDelivery.HeldEvent) -> Void)?
    var look: String?
    func lookFirst(_ sessionID: Int64) -> String? { look }

    private(set) var forgotten: [Int64] = []
    func forgetSpecReviewQuestion(questionID: Int64) { forgotten.append(questionID) }
}

/// Go's `spec-review question`: files a row (or refuses), closes one.
@MainActor
private final class FakeQuestionCLI: SpecReviewQuestionFiling {
    let pool: DatabasePool
    var refusal: String?
    private(set) var filed: [(askID: Int64, itemKey: String, question: String)] = []
    private(set) var closed: [(id: Int64, reason: String)] = []
    /// The thread key Go computes for a question.
    var thread: (Int64, String) -> String = { _, _ in "" }

    init(pool: DatabasePool) { self.pool = pool }

    func specReviewQuestion(askID: Int64, itemKey: String, question: String) async throws -> Int64 {
        filed.append((askID, itemKey, question))
        if let refusal { throw WorkbenchCLIError.refused(refusal) }
        let thread = thread(askID, itemKey)
        return try await pool.write { d in
            try d.execute(sql: """
                INSERT INTO spec_review_questions (ask_id, thread, item_key, question, created_at)
                VALUES (?, ?, ?, ?, '2026-11-08T10:00:00Z')
                """, arguments: [askID, thread, itemKey, question])
            return d.lastInsertedRowID
        }
    }

    func specReviewCloseQuestion(id: Int64, reason: String) async throws {
        closed.append((id, reason))
        try await pool.write { d in
            try d.execute(sql: "UPDATE spec_review_questions SET state = ? WHERE id = ? AND state = 'open'",
                          arguments: [reason, id])
        }
    }
}

/// Both spec review lines through one `SpecReviewLineOrder`, over a
/// session where the owner is typing for the first tries.
@MainActor
private final class OrderedDelivery: SpecReviewLineDelivering, SpecReviewQuestionDelivering {
    var answers: [SessionLineDelivery.Delivery] = []
    private(set) var tried: [String] = []
    private(set) var pasted: [String] = []
    lazy var order = SpecReviewLineOrder { [weak self] line, _, _, _ in
        guard let self else { return .noSession }
        self.tried.append(line)
        let answer = self.answers.isEmpty ? .submitted : self.answers.removeFirst()
        if answer == .submitted { self.pasted.append(line) }
        return answer
    }

    func deliverSpecReviewLine(
        _ line: String,
        askID: Int64,
        sessionID: Int64,
        onHeldEvent: @escaping (SessionLineDelivery.HeldEvent) -> Void
    ) async -> SessionLineDelivery.Delivery {
        await order.send(line, key: .specReview(askID), sessionID: sessionID, onHeldEvent: onHeldEvent)
    }

    func deliverSpecReviewQuestion(
        _ line: String,
        questionID: Int64,
        sessionID: Int64,
        onHeldEvent: @escaping (SessionLineDelivery.HeldEvent) -> Void
    ) async -> SessionLineDelivery.Delivery {
        await order.send(line, key: .specReviewQuestion(questionID), sessionID: sessionID, onHeldEvent: onHeldEvent)
    }

    func forgetSpecReviewLine(askID: Int64) { order.forget(.specReview(askID)) }
    func specReviewSessionGone(sessionID: Int64) -> Bool { false }
    func forgetSpecReviewQuestion(questionID: Int64) { order.forget(.specReviewQuestion(questionID)) }
}

/// The reveal half of a loop, recorded.
@MainActor
private final class RecordingReveal: SpecReviewRevealing {
    private(set) var asks: [Int64] = []
    func specReviewReveal(askID: Int64, reason: String) async throws { asks.append(askID) }
}

@MainActor
private final class NoReveal: SpecReviewRevealing {
    func specReviewReveal(askID: Int64, reason: String) async throws {}
}

/// `SpecReviewThreadCenter` (spec 2026-11-08 §3): a thread's question to
/// the author is filed, typed once through the session's spec review order,
/// closed when there is no session, and its answer (or none) starts the
/// thread agent's next turn exactly once.
@MainActor
final class SpecReviewThreadCenterTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var delivery: FakeQuestionDelivery!
    private var cli: FakeQuestionCLI!
    private var center: SpecReviewThreadCenter!
    private var ai: ScriptedAIService!
    /// The AI services' call counts on Observation, for `waitUntil`.
    private var aiCounters: [CallCountingAI] = []
    private var chats: EmbeddedChatCenter!
    private var project: Int64 = 0
    private var session: Int64 = 0
    private var askID: Int64 = 0
    private let item = "ag:2"

    override func setUp() async throws {
        (pool, path) = try TestDatabase.createPool()
        delivery = FakeQuestionDelivery()
        cli = FakeQuestionCLI(pool: pool)
        (project, session, askID) = try await pool.write { d in
            let p = try TestDatabase.insertWorkbench(d)
            let s = try TerminalSessionQueries.create(d, .init(projectID: p, kind: .shell, title: "s", folderPath: "/tmp/acme"))
            let a = try TestDatabase.insertOwnerAsk(d, projectID: p, sessionID: s.id, kind: "review", docPath: "docs/spec.md")
            return (p, s.id, a)
        }
        cli.thread = { [project] ask, key in
            SpecReviewThreadKey.contextID(workbenchID: project, rootAskID: ask, itemKey: key)
        }
        center = makeCenter()
        ai = ScriptedAIService()
        chats = makeChats(ai)
    }

    override func tearDown() async throws {
        center.stop()
        for index in ai.calls.indices { ai.finish(call: index) }
        TestDatabase.cleanup(path: path)
    }

    private func makeCenter(delivery: (any SpecReviewQuestionDelivering)? = nil) -> SpecReviewThreadCenter {
        // The poll's clock never fires: the tests drive `poll()` themselves.
        SpecReviewThreadCenter(dbPool: pool, cli: cli, delivery: delivery ?? self.delivery) { _ in
            try await parkUntilTaskCancelled()
        }
    }

    private func makeChats(_ ai: ScriptedAIService) -> EmbeddedChatCenter {
        let pool: DatabasePool = pool
        let counter = CallCountingAI(ai)
        aiCounters.append(counter)
        return EmbeddedChatCenter { spec, gate in
            guard case .database(let conversationID) = spec.persistence else { preconditionFailure("database chat") }
            return EmbeddedChatEngine(spec: spec, store: DatabaseEmbeddedChatStore(dbPool: pool, conversationID: conversationID),
                                      aiService: counter, gate: gate)
        }
    }

    private var thread: String {
        SpecReviewThreadKey.contextID(workbenchID: project, rootAskID: askID, itemKey: item)
    }

    /// The thread's chat in `chats`, as a findings screen makes it.
    private func engineMaker(
        _ chats: EmbeddedChatCenter, item: String? = nil
    ) async throws -> @MainActor () -> EmbeddedChatEngine? {
        let item = item ?? self.item
        let conversation = try await SpecReviewThreadSurface.conversationID(
            workbenchID: project, rootAskID: askID, itemKey: item, title: "Mute is per channel", dbPool: pool)
        let context = SpecReviewThreadContext(workbenchID: project, rootAskID: askID, askID: askID, itemKey: item,
                                              data: "data", provider: .claude)
        let spec = SpecReviewThreadSurface.spec(context: context, conversationID: conversation, dbPool: pool)
        return { chats.engine(for: spec) }
    }

    private func setState(_ id: Int64, _ state: String, answer: String = "") async throws {
        try await pool.write { d in
            try d.execute(sql: "UPDATE spec_review_questions SET state = ?, answer = ? WHERE id = ?",
                          arguments: [state, answer, id])
        }
    }

    /// Waits until `condition` holds, re-checking on every change of the
    /// observable state it reads and on every AI call — no deadline.
    private func waitUntil(_ condition: @escaping @MainActor () -> Bool) async {
        let counters = aiCounters
        await untilObserved {
            counters.forEach { _ = $0.count }
            return condition()
        }
    }

    private func systemRows(_ engine: EmbeddedChatEngine) -> [String] {
        engine.messages.map(\.message).filter { $0.role == "system" }.map(\.text)
    }

    private func askAuthor(_ question: String = "Per user?") async {
        await center.askAuthor(askID: askID, sessionID: session, itemKey: item, thread: thread, question: question)
    }

    // MARK: - Delivery

    func testDeliversOnceThroughLineDelivery() async throws {
        await askAuthor()
        let id = try XCTUnwrap(center.questions[thread]?.first?.id)
        XCTAssertEqual(cli.filed.map(\.question), ["Per user?"])
        XCTAssertEqual(delivery.lines.map(\.line), [OwnerAskPrompt.specReviewQuestionLine(askID: askID, questionID: id,
                                                                                          question: "Per user?")])
        XCTAssertEqual(delivery.lines.first?.sessionID, session)
        await center.poll()
        await center.poll()
        XCTAssertEqual(delivery.lines.count, 1, "typed once")
        XCTAssertEqual(center.questions[thread]?.first?.state, .open)
    }

    /// The owner is typing in the session: the line is held, tried again on
    /// the next poll, and goes once.
    func testHeldWhileOwnerTyping() async throws {
        delivery.answers = [.held, .queued, .held, .submitted]
        await askAuthor()
        XCTAssertEqual(delivery.lines.count, 1)
        await center.poll()
        await center.poll()
        await center.poll()
        XCTAssertEqual(delivery.lines.count, 4)
        await center.poll()
        await center.poll()
        XCTAssertEqual(delivery.lines.count, 4, "never typed again once it went")
        XCTAssertEqual(Set(delivery.lines.map(\.line)).count, 1)
    }

    func testNoSessionClosesGone() async throws {
        let make = try await engineMaker(chats)
        await center.register(thread: thread, engine: make)
        delivery.answers = [.noSession]
        await askAuthor()
        let id = try XCTUnwrap(center.questions[thread]?.first?.id)
        XCTAssertEqual(cli.closed.map(\.id), [id])
        XCTAssertEqual(cli.closed.map(\.reason), ["gone"])
        XCTAssertEqual(center.questions[thread]?.first?.state, .gone, "the thread's row says the session has ended")
        let engine = try XCTUnwrap(make())
        await waitUntil { self.ai.calls.count == 1 }
        XCTAssertTrue(ai.calls[0].prompt.contains(SpecReviewThreadCenter.notAnsweredPrompt(questionID: id)))
        await waitUntil { self.systemRows(engine).contains(SpecReviewThreadCenter.notReachedNotice) }
        XCTAssertFalse(systemRows(engine).contains(SpecReviewThreadCenter.notAnsweredNotice),
                       "never typed this run: it may not have reached the author")
        await center.poll()
        XCTAssertEqual(delivery.lines.count, 1, "a closed question is never typed")
    }

    /// A question filed before a restart and never typed this run expires:
    /// the thread says it may not have reached the author, once.
    func testExpiredWithoutDeliveryThisRunMayNotHaveReachedTheAuthor() async throws {
        let id = try await pool.write { [askID, item, thread] d in
            try d.execute(sql: """
                INSERT INTO spec_review_questions (ask_id, thread, item_key, question, state, created_at)
                VALUES (?, ?, ?, 'Per user?', 'expired', '2026-11-08T10:00:00Z')
                """, arguments: [askID, thread, item])
            return d.lastInsertedRowID
        }
        let make = try await engineMaker(chats)
        await center.register(thread: thread, engine: make)
        let engine = try XCTUnwrap(make())
        await waitUntil { self.ai.calls.count == 1 }
        XCTAssertTrue(ai.calls[0].prompt.contains(SpecReviewThreadCenter.notAnsweredPrompt(questionID: id)))
        await waitUntil { self.systemRows(engine).contains(SpecReviewThreadCenter.notReachedNotice) }
        ai.emit(.text("Done."), .turnComplete("Done."), .done)
        ai.finish()
        await engine.finished()
        await center.poll()
        XCTAssertEqual(ai.calls.count, 1, "the follow-up goes once")
    }

    /// Typed without Return, or only copied: the thread tells the owner
    /// what to do in the author's session.
    func testTypedAndCopiedTellTheOwner() async throws {
        let make = try await engineMaker(chats)
        await center.register(thread: thread, engine: make)
        delivery.answers = [.typed]
        await askAuthor()
        let engine = try XCTUnwrap(make())
        await waitUntil { self.systemRows(engine).contains(SpecReviewThreadCenter.typedNotice) }

        let id = try XCTUnwrap(center.questions[thread]?.first?.id)
        try await setState(id, "answered", answer: "Per channel")
        await center.poll()
        await waitUntil { self.ai.calls.count == 1 }
        ai.emit(.text("Done."), .turnComplete("Done."), .done)
        ai.finish()
        await engine.finished()
        delivery.answers = [.copied]
        await askAuthor("Calendar day?")
        await waitUntil { self.systemRows(engine).contains(SpecReviewThreadCenter.copiedNotice) }
    }

    /// PROJ-12 (#3033): left typed while a tool call may still be open, the
    /// thread says to look at the terminal first; the owner's own Return
    /// leaves nothing to say.
    func testTypedWithACallOpenSaysToLookFirst() async throws {
        let make = try await engineMaker(chats)
        await center.register(thread: thread, engine: make)
        delivery.answers = [.typed]
        delivery.look = WorkchatOutgoing.lookFirstToolOpen
        await askAuthor()
        let engine = try XCTUnwrap(make())
        // The rows asked for by now are written, whatever they say: a notice that never came fails below.
        await engine.finished()
        let rows = systemRows(engine)
        XCTAssertTrue(rows.contains { $0.contains(WorkchatOutgoing.lookFirstToolOpen) }, "\(rows)")
        XCTAssertFalse(rows.contains(SpecReviewThreadCenter.typedNotice))
    }

    /// PROJ-12 (#3033): a question whose Return the host holds says nothing until that Return ends; then the thread
    /// hears of an end nobody confirmed and of a line left typed, and of no other.
    func testAHeldQuestionsReturnEndIsToldInTheThread() async throws {
        let make = try await engineMaker(chats)
        await center.register(thread: thread, engine: make)
        delivery.answers = [.returnHeld]
        await askAuthor()
        let engine = try XCTUnwrap(make())
        await engine.finished()
        XCTAssertEqual(systemRows(engine), [], "it goes by itself: nothing to say yet")

        delivery.onHeld?(.tried(.unknown))
        await engine.finished()
        XCTAssertEqual(systemRows(engine), [SessionLineDelivery.reviewUnknownNote])
        await center.poll()
        XCTAssertEqual(delivery.lines.count, 1, "it may have gone: never sent again")

        delivery.look = WorkchatOutgoing.lookFirstToolOpen
        delivery.onHeld?(.tried(.typed))
        await engine.finished()
        XCTAssertEqual(systemRows(engine).last, SpecReviewThreadCenter.typedNotice(lookFirst: delivery.look))
        delivery.onHeld?(.tried(.submitted))
        delivery.onHeld?(.tried(.ownerReturned))
        await engine.finished()
        XCTAssertEqual(systemRows(engine).count, 2, "sent: nothing to say")
    }

    /// PROJ-12 (#3033): a question closed while the host held its Return. How that Return ended is not said under the
    /// question asked since, which hears of its own only.
    func testAClosedQuestionsLateReturnEndIsNotToldUnderTheNextOne() async throws {
        let make = try await engineMaker(chats)
        await center.register(thread: thread, engine: make)
        delivery.answers = [.returnHeld, .returnHeld]
        await askAuthor()
        let first = try XCTUnwrap(center.questions[thread]?.first?.id)
        let firstEnded = try XCTUnwrap(delivery.onHeld)
        try await setState(first, "expired")
        await askAuthor("Per channel?")
        XCTAssertEqual(delivery.lines.count, 2)
        let engine = try XCTUnwrap(make())
        let notices = [SpecReviewThreadCenter.typedNotice, SpecReviewThreadCenter.copiedNotice, SessionLineDelivery.reviewUnknownNote]
        for end in [SessionLineDelivery.Delivery.typed, .copied, .unknown] { firstEnded(.tried(end)) }
        // The thread's rows are written in order: the second question's own notice comes after any of the first one's.
        delivery.onHeld?(.tried(.unknown))
        await waitUntil { self.systemRows(engine).contains(SessionLineDelivery.reviewUnknownNote) }
        XCTAssertEqual(systemRows(engine).filter(notices.contains), [SessionLineDelivery.reviewUnknownNote],
                       "the first question's ends are not told under the second")
        await center.poll()
        XCTAssertEqual(delivery.lines.count, 2, "neither is sent again")
    }

    /// The run ended with the question's Return held and the pane saw all of it: it was not sent, so the next pass
    /// tries it again, and a session that is gone closes it.
    func testAHeldQuestionThatNeverWentIsTriedAgain() async throws {
        delivery.answers = [.returnHeld, .noSession]
        await askAuthor()
        await center.poll()
        XCTAssertEqual(delivery.lines.count, 1, "held by the host: not tried again")

        delivery.onHeld?(.tried(.noSession))
        await center.poll()
        XCTAssertEqual(delivery.lines.count, 2)
        XCTAssertEqual(cli.closed.map(\.reason), ["gone"])
    }

    /// A refusal for a thread whose chat is not loaded is not lost: it
    /// shows when the thread registers.
    func testRefusalWithoutAChatShowsWhenTheThreadOpens() async throws {
        cli.refusal = "a question is already open in this thread"
        await askAuthor()
        let make = try await engineMaker(chats)
        await center.register(thread: thread, engine: make)
        let engine = try XCTUnwrap(make())
        await waitUntil { self.systemRows(engine).contains("a question is already open in this thread") }
    }

    /// A failed read of the questions is said in the thread, once per
    /// streak of failures.
    func testReadFailureIsSaidInTheThread() async throws {
        let make = try await engineMaker(chats)
        await center.register(thread: thread, engine: make)
        await askAuthor()
        try await pool.write { d in try d.execute(sql: "DROP TABLE spec_review_questions") }
        await center.poll()
        await center.poll()
        let engine = try XCTUnwrap(make())
        await waitUntil { self.systemRows(engine).contains { $0.hasPrefix("Couldn't read the questions to the author:") } }
        XCTAssertEqual(systemRows(engine).filter { $0.hasPrefix("Couldn't read the questions") }.count, 1)
    }

    /// Go refuses a second open question in the thread: its words go to the
    /// thread and nothing is typed.
    func testRefusalGoesToTheThread() async throws {
        let make = try await engineMaker(chats)
        await center.register(thread: thread, engine: make)
        cli.refusal = "a question is already open in this thread"
        await askAuthor()
        XCTAssertTrue(delivery.lines.isEmpty)
        let engine = try XCTUnwrap(make())
        await waitUntil { self.systemRows(engine).contains("a question is already open in this thread") }
    }

    /// A hidden loop's findings line and a thread's question for the same
    /// session go one at a time, in filing order: the question waits while
    /// the findings line is held, and is never tried before it.
    func testQuestionAndFindingsLineQueueInOrder() async throws {
        let ordered = OrderedDelivery()
        ordered.answers = [.held, .held]
        center = makeCenter(delivery: ordered)
        let loopAsk = try await pool.write { [project, session] d in
            let id = try TestDatabase.insertOwnerAsk(d, projectID: project, sessionID: session, kind: "review",
                                                     docPath: "docs/plan.md")
            try d.execute(sql: """
                INSERT INTO spec_reviews (ask_id, status, queued_at, finished_at, loop, round, open_items)
                VALUES (?, 'done', '2026-11-08T09:59:00Z', '2026-11-08T10:00:00Z', 'author', 2,
                        '[{"key":"ag:1","kind":"agreement","text":"a","note":"","round":1}]')
                """, arguments: [id])
            return id
        }
        let loop = SpecReviewLoopCenter(dbPool: pool, delivery: ordered, cli: NoReveal())
        let findings = OwnerAskPrompt.specReviewLine(askID: loopAsk, round: 2, items: 1)

        await loop.poll()                     // filed first: held (owner typing)
        await askAuthor()                     // filed second: waits, not tried
        let id = try XCTUnwrap(center.questions[thread]?.first?.id)
        let question = OwnerAskPrompt.specReviewQuestionLine(askID: askID, questionID: id, question: "Per user?")
        XCTAssertEqual(ordered.tried, [findings])
        await center.poll()                   // still behind the findings line
        XCTAssertEqual(ordered.tried, [findings])
        await loop.poll()                     // held again
        await center.poll()
        await loop.poll()                     // goes
        await center.poll()                   // then the question
        await loop.poll()
        await center.poll()
        XCTAssertEqual(ordered.tried, [findings, findings, findings, question])
        XCTAssertEqual(ordered.pasted, [findings, question])
    }

    /// A held loop round, inserted for the order tests.
    private func insertLoopRound() async throws -> Int64 {
        try await pool.write { [project, session] d in
            let id = try TestDatabase.insertOwnerAsk(d, projectID: project, sessionID: session, kind: "review",
                                                     docPath: "docs/plan.md")
            try d.execute(sql: """
                INSERT INTO spec_reviews (ask_id, status, queued_at, finished_at, loop, round, open_items)
                VALUES (?, 'done', '2026-11-08T09:59:00Z', '2026-11-08T10:00:00Z', 'author', 2,
                        '[{"key":"ag:1","kind":"agreement","text":"a","note":"","round":1}]')
                """, arguments: [id])
            return id
        }
    }

    /// A question held at the head of the order closes (expired): it is
    /// forgotten at once, and the findings line filed after it goes on the
    /// loop's next poll, with no 30 s wait.
    func testClosedQuestionLetsTheNextLineGo() async throws {
        let ordered = OrderedDelivery()
        ordered.answers = [.held]
        center = makeCenter(delivery: ordered)
        await askAuthor()
        let id = try XCTUnwrap(center.questions[thread]?.first?.id)
        let loopAsk = try await insertLoopRound()
        let loop = SpecReviewLoopCenter(dbPool: pool, delivery: ordered, cli: NoReveal())
        let findings = OwnerAskPrompt.specReviewLine(askID: loopAsk, round: 2, items: 1)
        await loop.poll()
        XCTAssertFalse(ordered.tried.contains(findings), "behind the held question")
        try await setState(id, "expired")
        await center.poll()
        await loop.poll()
        XCTAssertEqual(ordered.pasted, [findings])
    }

    /// Show Now on a loop whose line is held at the head: the question
    /// filed after it goes on the thread's next poll.
    func testShowNowLetsTheQuestionGo() async throws {
        let ordered = OrderedDelivery()
        ordered.answers = [.held]
        center = makeCenter(delivery: ordered)
        let loopAsk = try await insertLoopRound()
        let loop = SpecReviewLoopCenter(dbPool: pool, delivery: ordered, cli: RecordingReveal())
        await loop.poll()
        await askAuthor()
        XCTAssertTrue(ordered.pasted.isEmpty)
        _ = await loop.showNow(askID: loopAsk)
        await center.poll()
        let id = try XCTUnwrap(center.questions[thread]?.first?.id)
        XCTAssertEqual(ordered.pasted, [OwnerAskPrompt.specReviewQuestionLine(askID: askID, questionID: id,
                                                                              question: "Per user?")])
    }

    // MARK: - Follow-ups

    func testAnswerStartsFollowUpOnce() async throws {
        let make = try await engineMaker(chats)
        await center.register(thread: thread, engine: make)
        await askAuthor()
        let id = try XCTUnwrap(center.questions[thread]?.first?.id)
        try await setState(id, "answered", answer: "Per channel, as agreed")
        await center.poll()
        let engine = try XCTUnwrap(make())
        await waitUntil { self.ai.calls.count == 1 }
        XCTAssertTrue(ai.calls[0].prompt.contains(
            SpecReviewThreadCenter.answeredPrompt(questionID: id, answer: "Per channel, as agreed")))
        let notice = SpecReviewThreadCenter.answeredNotice(questionID: id, answer: "Per channel, as agreed")
        XCTAssertEqual(notice, "The author answered (question #\(id)): Per channel, as agreed")
        await waitUntil { self.systemRows(engine).contains(notice) }
        ai.emit(.text("It holds."), .turnComplete("It holds."), .done)
        ai.finish()
        await engine.finished()
        await center.poll()
        await center.poll()
        await engine.finished()
        XCTAssertEqual(ai.calls.count, 1, "one follow-up turn")
        XCTAssertEqual(systemRows(engine).filter { $0 == notice }.count, 1)
    }

    func testExpiredSaysAuthorDidNotAnswer() async throws {
        let make = try await engineMaker(chats)
        await center.register(thread: thread, engine: make)
        await askAuthor()
        let id = try XCTUnwrap(center.questions[thread]?.first?.id)
        try await setState(id, "expired")
        await center.poll()
        let engine = try XCTUnwrap(make())
        await waitUntil { self.ai.calls.count == 1 }
        XCTAssertTrue(ai.calls[0].prompt.contains("Continue without the answer"))
        await waitUntil { self.systemRows(engine).contains("The author did not answer") }
        XCTAssertEqual(center.questions[thread]?.first?.state, .expired)
    }

    /// The author answered while the Desktop was closed: the thread, opened
    /// in the next run, gets the follow-up; a run after that, which finds
    /// the notice row in the thread, sends nothing.
    func testAnswerLandedWhileClosedPickedUpOnOpen() async throws {
        let id = try await pool.write { [askID, item, thread] d in
            try d.execute(sql: """
                INSERT INTO spec_review_questions (ask_id, thread, item_key, question, answer, state, created_at)
                VALUES (?, ?, ?, 'Per user?', 'Per channel', 'answered', '2026-11-08T10:00:00Z')
                """, arguments: [askID, thread, item])
            return d.lastInsertedRowID
        }
        let make = try await engineMaker(chats)
        await center.register(thread: thread, engine: make)
        let engine = try XCTUnwrap(make())
        await waitUntil { self.ai.calls.count == 1 }
        XCTAssertTrue(ai.calls[0].prompt.contains("Per channel"))
        let notice = SpecReviewThreadCenter.answeredNotice(questionID: id, answer: "Per channel")
        await waitUntil { self.systemRows(engine).contains(notice) }
        ai.emit(.text("Done."), .turnComplete("Done."), .done)
        ai.finish()
        await engine.finished()

        // The next run: a new center and new chats over the same database.
        let laterAI = ScriptedAIService()
        let laterChats = makeChats(laterAI)
        let later = makeCenter()
        let laterMake = try await engineMaker(laterChats)
        await later.register(thread: thread, engine: laterMake)
        let laterEngine = try XCTUnwrap(laterMake())
        await laterEngine.finished()
        XCTAssertTrue(laterAI.calls.isEmpty, "the follow-up is already in the thread")
        XCTAssertEqual(systemRows(laterEngine).filter { $0 == notice }.count, 1)
        later.stop()
    }

    /// A poll read the question open, then parked typing a line into a
    /// session; meanwhile the author answered and `followUpNow` read and
    /// published it. The parked poll, done at last, does not put its older
    /// "open" row back.
    func testAnOlderPollDoesNotOverwriteANewerFollowUpRead() async throws {
        let parked = ParkedDelivery() // holds the first try, parks the second
        center = makeCenter(delivery: parked)
        let make = try await engineMaker(chats)
        await center.register(thread: thread, engine: make)
        await askAuthor() // its pass holds the line
        let id = try XCTUnwrap(center.questions[thread]?.first?.id)
        let polling = Task { await center.poll() }
        await waitUntil { parked.park.parked } // read "open", parked in the delivery

        try await setState(id, "answered", answer: "Per channel")
        await center.followUpNow(thread: thread)
        XCTAssertEqual(center.questions[thread]?.first?.state, .answered)
        await waitUntil { self.ai.calls.count == 1 } // the follow-up turn
        parked.park.open()
        await polling.value
        XCTAssertEqual(center.questions[thread]?.first?.state, .answered, "the older read does not win")
        XCTAssertEqual(ai.calls.count, 1)
        ai.emit(.text("Done."), .turnComplete("Done."), .done)
        ai.finish()
        await make()?.finished()
    }

    /// A thread's registration reads that thread only: it is done while
    /// another thread's line still waits to be typed into a session.
    func testRegisterDoesNotWaitForAnotherThreadsDelivery() async throws {
        let gated = GatedDelivery()
        center = makeCenter(delivery: gated)
        let other = SpecReviewThreadKey.contextID(workbenchID: project, rootAskID: askID, itemKey: "bs:1")
        let (center, ask, session) = (try XCTUnwrap(center), askID, session)
        let asking = Task {
            await center.askAuthor(askID: ask, sessionID: session, itemKey: "bs:1", thread: other, question: "Per user?")
        }
        await waitUntil { gated.waiting == 1 } // the other thread's line is parked

        let make = try await engineMaker(chats)
        let registered = TaskDone()
        let thread = thread
        let registering = Task {
            await center.register(thread: thread, engine: make)
            registered.isSet = true
        }
        // Done — or, the defect, parked typing the other thread's line too.
        await waitUntil { registered.isSet || gated.waiting > 1 }
        XCTAssertEqual(gated.waiting, 1, "the registration typed nothing")
        XCTAssertTrue(registered.isSet)
        gated.open()
        await registering.value
        await asking.value
    }

    /// A poll read some threads, then parked typing a line; meanwhile
    /// another thread registered and its read published an open question.
    /// The poll, done at last, keeps that thread watched — it did not read
    /// it — so the author's answer still gets its follow-up.
    func testAPollKeepsAThreadRegisteredMeanwhileWatched() async throws {
        let parked = ParkedDelivery() // holds the first try, parks the second
        center = makeCenter(delivery: parked)
        let other = SpecReviewThreadKey.contextID(workbenchID: project, rootAskID: askID, itemKey: "bs:1")
        await center.askAuthor(askID: askID, sessionID: session, itemKey: "bs:1", thread: other, question: "Per user?")
        let polling = Task { await center.poll() }
        await waitUntil { parked.park.parked } // read `other` only, parked in the delivery

        let id = try await pool.write { [askID, item, thread] d in
            try d.execute(sql: """
                INSERT INTO spec_review_questions (ask_id, thread, item_key, question, state, created_at)
                VALUES (?, ?, ?, 'Per day?', 'open', '2026-11-08T10:00:00Z')
                """, arguments: [askID, thread, item])
            return d.lastInsertedRowID
        }
        let make = try await engineMaker(chats)
        await center.register(thread: thread, engine: make)
        XCTAssertEqual(center.questions[thread]?.first?.state, .open)
        parked.park.open()
        await polling.value
        XCTAssertTrue(center.awaitsAnswer(thread), "the older poll did not drop it")
        guard center.awaitsAnswer(thread) else { return } // unwatched, the poll below would never read it

        try await setState(id, "answered", answer: "Per channel")
        await center.poll()
        await waitUntil { self.ai.calls.count == 1 }
        XCTAssertTrue(ai.calls[0].prompt.contains("Per channel"))
        ai.emit(.text("Done."), .turnComplete("Done."), .done)
        ai.finish()
        await make()?.finished()
    }

    /// Two screens installed their contexts in the thread's chat; the older
    /// one's registration runs last. It changes nothing: the installed
    /// screen's resolver stays, and the author's answer gets its follow-up.
    func testALateRegistrationKeepsTheInstalledScreensResolver() async throws {
        let make = try await engineMaker(chats)
        let engine = try XCTUnwrap(make())
        let (older, newer) = (SpecReviewThreadTurns(), SpecReviewThreadTurns())
        center.noteInstalled(thread: thread, turns: older, chat: engine, in: chats)
        center.noteInstalled(thread: thread, turns: newer, chat: engine, in: chats)
        await center.register(thread: thread, turns: newer, engine: make)
        await center.register(thread: thread, turns: older) { nil } // late; its context is not installed

        try await pool.write { [askID, item, thread] d in
            try d.execute(sql: """
                INSERT INTO spec_review_questions (ask_id, thread, item_key, question, answer, state, created_at)
                VALUES (?, ?, ?, 'Per user?', 'Per channel', 'answered', '2026-11-08T10:00:00Z')
                """, arguments: [askID, thread, item])
        }
        await center.followUpNow(thread: thread)
        XCTAssertTrue(engine.isBusy, "the follow-up runs in the installed screen's chat")
        guard engine.isBusy else { return }
        await waitUntil { self.ai.calls.count == 1 }
        ai.emit(.text("Done."), .turnComplete("Done."), .done)
        ai.finish()
        await engine.finished()
    }

    /// A read-only screen (its finding dropped by a re-run) installed its
    /// context and registers no resolver; the earlier screen's resolver
    /// hands out no chat. A line typed meanwhile still tells the owner, in
    /// the chat on screen.
    func testANoticeReachesTheInstalledChatOfAReadOnlyThread() async throws {
        let make = try await engineMaker(chats)
        let engine = try XCTUnwrap(make())
        let (earlier, readOnly) = (SpecReviewThreadTurns(), SpecReviewThreadTurns())
        center.noteInstalled(thread: thread, turns: earlier, chat: engine, in: chats)
        await center.register(thread: thread, turns: earlier) { nil } // its context is no longer installed below
        center.noteInstalled(thread: thread, turns: readOnly, chat: engine, in: chats)
        delivery.answers = [.typed]
        await askAuthor()
        await engine.finished()
        XCTAssertTrue(systemRows(engine).contains(SpecReviewThreadCenter.typedNotice))
        XCTAssertTrue(ai.calls.isEmpty, "a line, not a turn")
    }

    /// The thread's chat was installed, then let go by the center: a line
    /// for the read-only thread waits and shows in the chat a reopen
    /// installs, not in the released engine.
    func testANoticeSkipsAnInstalledChatTheCenterLetGo() async throws {
        let make = try await engineMaker(chats)
        let released = try XCTUnwrap(make())
        center.noteInstalled(thread: thread, turns: SpecReviewThreadTurns(), chat: released, in: chats)
        chats.release(released.spec.key)
        delivery.answers = [.typed]
        await askAuthor()
        await released.finished()
        XCTAssertFalse(systemRows(released).contains(SpecReviewThreadCenter.typedNotice), "never shown again")

        let reopened = try XCTUnwrap(make())
        XCTAssertFalse(reopened === released)
        center.noteInstalled(thread: thread, turns: SpecReviewThreadTurns(), chat: reopened, in: chats)
        await reopened.finished()
        XCTAssertTrue(systemRows(reopened).contains(SpecReviewThreadCenter.typedNotice))
    }

    /// A read failure is told once per thread per streak: `followUpNow`
    /// failing for A does not silence a failing poll for B, A hears of it
    /// once, and each thread's own good read ends its streak.
    func testAReadFailureIsToldOncePerThread() async throws {
        let (makeA, makeB) = (try await engineMaker(chats), try await engineMaker(chats, item: "bs:1"))
        let other = SpecReviewThreadKey.contextID(workbenchID: project, rootAskID: askID, itemKey: "bs:1")
        let (engineA, engineB) = (try XCTUnwrap(makeA()), try XCTUnwrap(makeB()))
        await center.register(thread: thread, engine: makeA)
        await center.register(thread: other, engine: makeB)
        func failures(_ engine: EmbeddedChatEngine) async -> Int {
            await engine.finished() // a line lands once its row is queued
            return systemRows(engine).filter { $0.hasPrefix("Couldn't read the questions") }.count
        }

        try await renameQuestions(from: "spec_review_questions", to: "srq_away") // every read fails
        await center.followUpNow(thread: thread)
        await center.poll()
        var (a, b) = (await failures(engineA), await failures(engineB))
        XCTAssertEqual(a, 1, "A: once, from followUpNow")
        XCTAssertEqual(b, 1, "B: its own notice, from the poll")

        try await renameQuestions(from: "srq_away", to: "spec_review_questions")
        await center.followUpNow(thread: thread) // A's streak ends; B's does not
        try await renameQuestions(from: "spec_review_questions", to: "srq_away")
        await center.poll()
        (a, b) = (await failures(engineA), await failures(engineB))
        XCTAssertEqual(a, 2, "a new streak for A")
        XCTAssertEqual(b, 1, "B is still in its streak")
        try await renameQuestions(from: "srq_away", to: "spec_review_questions")
    }

    private func renameQuestions(from: String, to: String) async throws {
        try await pool.write { d in try d.execute(sql: "ALTER TABLE \(from) RENAME TO \(to)") }
    }

    // MARK: - Open threads

    func testOpenThreadsOutliveTheScreen() {
        XCTAssertFalse(center.isOpen(thread))
        center.setOpen(thread, true)
        XCTAssertTrue(center.isOpen(thread))
        center.setOpen(thread, false)
        XCTAssertFalse(center.isOpen(thread))
    }
}
