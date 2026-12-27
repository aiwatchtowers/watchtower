import GRDB
import os
import XCTest
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport
@testable import WatchtowerDesktop

/// The journal's OK, Correct… and Open session (spec §10, D26): the
/// feedback row is written first, then the correction goes to the live
/// session as a typed line, or a new session starts with it; a failed
/// delivery keeps the correction and offers Retry.
@MainActor
final class WatchmanCorrectTests: XCTestCase {
    /// Every call the journal's actions received, in order.
    private final class Recorder: @unchecked Sendable {
        var calls: [String] = []
        /// Written from the journal's write closure, which may run off the
        /// main actor (a held correction's `correctionSent`).
        private let writeLog = OSAllocatedUnfairLock<[WatchmanFeedbackWrite]>(initialState: [])
        var writes: [WatchmanFeedbackWrite] { writeLog.withLock { $0 } }
        func record(_ write: WatchmanFeedbackWrite) { writeLog.withLock { $0.append(write) } }
        var lines: [(line: String, itemID: Int64, sessionID: Int64)] = []
        var starts: [(item: Int64, line: String)] = []
        var routes: [WorkbenchRoute] = []
        var heldCallback: ((SessionLineDelivery.HeldEvent) -> Void)?
        /// Why a line left typed says to look first (`Actions.lookFirst`).
        var look: String?
        /// The courier's lines (`Actions.courierDeliver`).
        var courierLines: [(line: String, itemID: Int64, sessionID: Int64)] = []
        /// The phones that may type into sessions, read before each courier sweep.
        var typing: Set<String> = ["phone-a"]
        var typingReads = 0
        var typingFails = false
        /// The launch's reattach of the session host's runs is done.
        var settled = true
        var courierDelivery: SessionLineDelivery.Delivery = .submitted
        /// How the last courier line's held Return ended is told here.
        var courierHeld: ((SessionLineDelivery.HeldEvent) -> Void)?
        /// The courier's line was cut off mid-way (the session host lost): it may be in the prompt.
        var courierCutOff = false
        /// The session's run now (`Actions.sessionRun`).
        var run: Int? = 1
        /// Runs after each courier line (a grant revoked, a run restarted between two tries).
        var afterCourier: (() -> Void)?
        /// Runs inside the courier's delivery, before its grant is read again (the session-state await).
        var duringDelivery: (() -> Void)?
        /// Runs while the courier reads the grants (an owner's Retry, the clock moving on, during that await).
        var duringGrantRead: (@MainActor () async -> Void)?
        /// The journal's clock; nil = the fixed morning.
        var now: Date?
        /// How many writes fail next (a locked database), before they succeed again.
        var writeFails = 0
    }

    private struct GrantsUnread: Error {}
    private struct WriteLocked: Error {}

    private let calendar: Calendar = {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = .gmt
        return calendar
    }()

    private func date(_ text: String) -> Date { AutomationDates.parse(text) ?? .distantPast }

    private func item(
        _ id: Int64 = 1826,
        session: Int64 = 3,
        target: Int64 = 1801,
        outcome: String = "answered",
        feedback: String = "",
        feedbackText: String = "",
        feedbackAt: Date? = nil,
        sentAt: Date? = nil,
        device: String = "",
        problem: String = ""
    ) -> WatchmanItem {
        WatchmanItem(id: id, workbenchID: 1, workbenchName: "acme-api", sessionID: session, targetID: target,
                     outcome: outcome, question: "Store the window per workbench or global?", choice: "Per workbench",
                     rationale: "You split settings per workbench.", confidence: "low", category: "design",
                     createdAt: date("2026-11-17T02:14:00Z"), decidedAt: date("2026-11-17T02:15:00Z"),
                     feedback: feedback, feedbackText: feedbackText, feedbackAt: feedbackAt, correctionSentAt: sentAt,
                     feedbackDevice: device, correctionProblem: problem)
    }

    private func model(
        _ items: [WatchmanItem],
        recorder: Recorder,
        live: Bool = true,
        writes: Bool = true,
        delivery: SessionLineDelivery.Delivery = .submitted,
        start: Result<Int64, Error> = .success(42),
        unsent: Unsent? = nil,
        tick: (@Sendable (Duration) async -> Void)? = nil
    ) -> WatchmanJournalViewModel {
        let night = WatchmanNight(date: date("2026-11-16T12:00:00Z"), decided: items)
        let actions = WatchmanJournalViewModel.Actions(
            write: { change in
                recorder.calls.append("write")
                if recorder.writeFails > 0 {
                    recorder.writeFails -= 1
                    throw WriteLocked()
                }
                recorder.record(change)
                return writes
            },
            undo: { _ in
                recorder.calls.append("undo")
                return writes
            },
            isLive: { _ in live },
            deliver: { line, itemID, sessionID, onHeld in
                recorder.calls.append("deliver")
                recorder.lines.append((line, itemID, sessionID))
                recorder.heldCallback = onHeld
                return live ? delivery : .noSession
            },
            startSession: { item, line in
                recorder.calls.append("start")
                recorder.starts.append((item.id, line))
                return try start.get()
            },
            open: { recorder.routes.append($0) },
            settled: { recorder.settled },
            typingDevices: {
                recorder.typingReads += 1
                if let during = recorder.duringGrantRead { await during() }
                if recorder.typingFails { throw GrantsUnread() }
                return recorder.typing
            },
            courierDeliver: { line, itemID, sessionID, mayType, onHeld in
                recorder.calls.append("courier")
                recorder.courierLines.append((line, itemID, sessionID))
                recorder.courierHeld = onHeld
                defer { recorder.afterCourier?() }
                guard live else { return .delivered(.noSession) }
                // As `SessionLineDelivery` does: the grant is read again after the session-state await, right
                // before the paste; refused, the line leaves the queue untyped.
                recorder.duringDelivery?()
                guard await mayType() else { return .delivered(.noSession) }
                return recorder.courierCutOff ? .cutOff : .delivered(recorder.courierDelivery)
            },
            sessionRun: { _ in recorder.run },
            lookFirst: { _ in recorder.look }
        )
        let morning = date("2026-11-17T09:00:00Z")
        let vm = WatchmanJournalViewModel(read: { .init(nights: [night], deciding: []) }, now: { recorder.now ?? morning },
                                          calendar: calendar, actions: actions, readUnsent: unsent ?? { _, _, _ in .init() },
                                          tick: tick ?? Self.ticks(1))
        vm.apply(.success(.init(nights: [night], deciding: [])))
        return vm
    }

    private func correct(_ vm: WatchmanJournalViewModel, _ text: String = "Global, one window for all.") async {
        vm.beginCorrect(1826)
        vm.correcting?.text = text
        await vm.sendCorrection()
    }

    func testCardActionsCopy() {
        let vm = model([item()], recorder: Recorder())
        XCTAssertEqual([vm.okTitle, vm.correctTitle, vm.openSessionTitle, vm.markDoneTitle],
                       ["OK", "Correct…", "Open session", "Mark done"])
        XCTAssertEqual([vm.sheetTitle, vm.sheetQuestion, vm.cancelTitle, vm.sendTitle],
                       ["Correct this decision", "What would you have decided?", "Cancel", "Send Correction"])
        let card = vm.page?.decided.first
        XCTAssertEqual(card?.canJudge, true)
        XCTAssertEqual(card?.canOpen, true)
        XCTAssertNil(card?.feedbackLine)
    }

    /// OK writes once through the feedback queries; a judged card offers
    /// neither OK nor Correct… again and says what the owner said.
    func testOKWritesOnce() async {
        let recorder = Recorder()
        let vm = model([item()], recorder: recorder)
        await vm.ok(1826)
        XCTAssertEqual(recorder.writes, [.ok(1826)])
        let judged = model([item(feedback: "ok")], recorder: Recorder())
        XCTAssertEqual(judged.page?.decided.first?.canJudge, false)
        XCTAssertEqual(judged.page?.decided.first?.feedbackLine, "You marked this OK — Watchman learns from it")
        var corrected = item(feedback: "corrected")
        corrected.feedbackText = "Global.\nOne window."
        let shown = model([corrected], recorder: Recorder())
        XCTAssertEqual(shown.page?.decided.first?.feedbackLine, "You corrected: Global.")
    }

    /// The card reads OK'd from the press, before any reread shows it; a second press writes nothing, and a failed
    /// save brings the buttons back.
    func testOKShowsBeforeTheReread() async {
        let recorder = Recorder()
        let vm = model([item()], recorder: recorder)
        recorder.writeFails = 1
        await vm.ok(1826)
        XCTAssertEqual(vm.page?.decided.first?.canJudge, true, "not saved: OK is offered again")
        XCTAssertNil(vm.page?.decided.first?.feedbackLine)
        XCTAssertNotNil(vm.actionError)
        await vm.ok(1826)
        await vm.ok(1826)
        XCTAssertEqual(recorder.writes, [.ok(1826)])
        XCTAssertEqual(vm.page?.decided.first?.canJudge, false, "the read still has no feedback")
        XCTAssertEqual(vm.page?.decided.first?.feedbackLine, "You marked this OK — Watchman learns from it")
    }

    /// While the save is under way the card already reads OK'd, and a second press writes nothing.
    func testOKShowsWhileSaving() async throws {
        let recorder = Recorder()
        let (vm, open) = gated(recorder, items: [item()])
        let first = Task { await vm.ok(1826) }
        try await waitForWrite(recorder)
        XCTAssertEqual(vm.page?.decided.first?.canJudge, false)
        XCTAssertEqual(vm.page?.decided.first?.feedbackLine, "You marked this OK — Watchman learns from it")
        await vm.ok(1826)
        XCTAssertEqual(recorder.writes, [.ok(1826)])
        open()
        _ = await first.value
    }

    /// Judged elsewhere: nothing was stored, so the card never claims an OK and the journal says why.
    func testOKRefusedClaimsNothing() async {
        let vm = model([item()], recorder: Recorder(), writes: false)
        await vm.ok(1826)
        XCTAssertEqual(vm.page?.decided.first?.canJudge, true)
        XCTAssertNil(vm.page?.decided.first?.feedbackLine)
        XCTAssertEqual(vm.actionError, WatchmanJournalCopy.judgedElsewhere)
    }

    /// The correction is stored before anything is sent.
    func testCorrectStoresTextBeforeDelivery() async {
        let recorder = Recorder()
        let vm = model([item()], recorder: recorder)
        vm.beginCorrect(1826)
        XCTAssertEqual(vm.correcting?.canSend, false, "a blank correction cannot be sent")
        vm.correcting?.text = "  Global, one window for all.  "
        await vm.sendCorrection()
        XCTAssertEqual(recorder.calls, ["write", "deliver", "write"])
        XCTAssertEqual(recorder.writes, [.correct(1826, "Global, one window for all."), .correctionSent(1826)])
        XCTAssertNil(vm.correcting, "the sheet closes once the correction is stored")
    }

    /// A save that fails keeps the sheet open with the text and sends nothing.
    func testCorrectSaveFailureKeepsTheSheet() async {
        struct Broken: LocalizedError { var errorDescription: String? { "database is locked" } }
        let recorder = Recorder()
        let night = WatchmanNight(date: date("2026-11-16T12:00:00Z"), decided: [item()])
        var actions = WatchmanJournalViewModel.Actions.none
        actions.write = { _ in throw Broken() }
        actions.deliver = { _, _, _, _ in recorder.calls.append("deliver"); return .submitted }
        let vm = WatchmanJournalViewModel(read: { .init(nights: [night], deciding: []) }, actions: actions)
        vm.apply(.success(.init(nights: [night], deciding: [])))
        await correct(vm)
        XCTAssertEqual(vm.correcting?.text, "Global, one window for all.")
        XCTAssertEqual(vm.correcting?.error, "Couldn't save: database is locked")
        XCTAssertEqual(recorder.calls, [])
    }

    /// A live session gets the correction as a typed line (PROJ-12 gates in
    /// `SessionLineDelivery`), with what was decided before the owner's words.
    func testCorrectAliveSessionTypesLine() async {
        let recorder = Recorder()
        let vm = model([item()], recorder: recorder, delivery: .typed)
        vm.beginCorrect(1826)
        XCTAssertEqual(vm.correcting?.note,
                       "Your correction goes to session 3 as a typed line. Your answer also teaches Watchman.")
        vm.correcting?.text = "Global.\nOne window for all."
        await vm.sendCorrection()
        XCTAssertEqual(recorder.lines.map(\.sessionID), [3])
        XCTAssertEqual(recorder.lines.first?.itemID, 1826)
        XCTAssertEqual(recorder.lines.first?.line,
                       "Watchman decided \"Store the window per workbench or global?\" as \"Per workbench\" while I was "
                           + "away. My correction: Global. One window for all.")
        XCTAssertTrue(recorder.starts.isEmpty)
        XCTAssertEqual(vm.page?.decided.first?.sendLine, "Typed into session 3 — press Return there to send it")
        XCTAssertEqual(vm.page?.decided.first?.sendFailed, false)
    }

    /// An ended session: a new session starts on the item's target with the
    /// correction as its first instruction (D26). The journal has no arming
    /// path, so it stays unarmed unless the owner arms it.
    func testCorrectEndedSessionStartsUnarmedSession() async {
        let recorder = Recorder()
        let vm = model([item()], recorder: recorder, live: false, start: .success(42))
        vm.beginCorrect(1826)
        XCTAssertEqual(vm.correcting?.note, "Session 3 has ended, so a new session starts on #1801 with your "
            + "correction. Your answer also teaches Watchman.")
        vm.correcting?.text = "Global."
        await vm.sendCorrection()
        XCTAssertEqual(recorder.calls, ["write", "deliver", "start", "write"])
        XCTAssertEqual(recorder.writes.last, .correctionSent(1826))
        XCTAssertEqual(recorder.starts.map(\.item), [1826])
        XCTAssertTrue(recorder.starts.first?.line.hasSuffix("My correction: Global.") == true)
        XCTAssertEqual(vm.page?.decided.first?.sendLine, "Started session 42 with your correction")
        // Open session now opens the new session.
        vm.openSession(1826)
        XCTAssertEqual(recorder.routes, [WorkbenchRoute(projectID: 1, pane: .terminal, subjectID: 42)])
        // An item with no session and no target starts in its workbench.
        let none = model([item(session: 0, target: 0)], recorder: Recorder(), live: false)
        none.beginCorrect(1826)
        XCTAssertEqual(none.correcting?.note, "No session is running, so a new session starts on acme-api with your "
            + "correction. Your answer also teaches Watchman.")
    }

    /// A delivery that fails keeps the stored correction, says why, and
    /// Retry sends it again.
    func testCorrectDeliveryFailureKeepsTextAndOffersRetry() async {
        let recorder = Recorder()
        let failure = WatchmanCorrectionError(
            reason: WatchmanJournalViewModel.startFailure(.notOnBoard, targetID: 1801))
        let vm = model([item()], recorder: recorder, live: false, start: .failure(failure))
        await correct(vm)
        XCTAssertEqual(recorder.writes, [.correct(1826, "Global, one window for all.")])
        let card = vm.page?.decided.first
        XCTAssertEqual(card?.sendLine, "Not sent — target #1801 is not on a workbench board")
        XCTAssertEqual(card?.sendFailed, true)
        await vm.retrySend(1826)
        XCTAssertEqual(recorder.starts.count, 2)
        XCTAssertEqual(recorder.writes.count, 1, "Retry sends again; it never writes again")
        XCTAssertEqual(recorder.starts.last?.line, recorder.starts.first?.line)
    }

    /// A decision the session's Watchman view opens shows its correction's delivery from the journal: a
    /// correction stored but never sent says so, and Retry there sends it. The view's other items are not
    /// kept once the journal no longer acts on them.
    func testSessionViewShowsTheJournalsDeliveryAndRetry() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let (unsent, plain, session) = try await pool.write { db -> (Int64, Int64, Int64) in
            let project = try TestDatabase.insertWorkbench(db, folder: "/tmp/acme")
            let session = try TerminalSessionQueries.create(db, .init(
                projectID: project, kind: .claude, title: "one", folderPath: "/tmp/acme",
                agentSessionID: UUID().uuidString.lowercased())).id
            var ids: [Int64] = []
            for (feedback, text) in [("corrected", "Global."), ("", "")] {
                try db.execute(sql: """
                    INSERT INTO watchman_items (workbench_id, target_id, session_id, kind, ref_kind, ref_id, state,
                        outcome, question, choice, created_at, decided_at, feedback, feedback_text)
                    VALUES (?, 0, ?, 'ask', 'ask', ?, 'done', 'answered', 'Per workbench?', 'Per workbench',
                        '2026-11-17T02:14:00Z', '2026-11-17T02:15:00Z', ?, ?)
                    """, arguments: [project, session, ids.count + 1, feedback, text])
                ids.append(db.lastInsertedRowID)
            }
            return (ids[0], ids[1], session)
        }
        let items = try await pool.read { try WatchmanJournalQueries.items($0, ids: [unsent, plain]) }
        let item = try XCTUnwrap(items.first { $0.id == unsent })
        let other = try XCTUnwrap(items.first { $0.id == plain })
        let recorder = Recorder()
        let vm = model([], recorder: recorder)
        let delivery = vm.delivery(item)
        XCTAssertEqual(delivery?.line, "Not sent — the app quit before it went")
        XCTAssertEqual(delivery?.failed, true)
        XCTAssertNil(vm.delivery(other))
        await vm.retrySend(item)
        XCTAssertEqual(recorder.lines.map(\.itemID), [unsent], "Retry from the session view sends the stored text")
        XCTAssertTrue(recorder.lines.first?.line.hasSuffix("My correction: Global.") == true)
        XCTAssertEqual(vm.delivery(item)?.failed, false)
        // A decision the view only showed is dropped at the journal's next read; the one it sent is kept.
        vm.know([other])
        await vm.load()
        vm.openSession(other.id)
        XCTAssertEqual(recorder.routes, [], "no longer known")
        vm.openSession(unsent)
        XCTAssertEqual(recorder.routes, [WorkbenchRoute(projectID: item.workbenchID, pane: .terminal, subjectID: session)])
    }

    /// A held line whose session stopped before it went fails with Retry.
    func testHeldCorrectionThatNeverWentOffersRetry() async {
        let recorder = Recorder()
        let vm = model([item()], recorder: recorder, delivery: .held)
        await correct(vm)
        XCTAssertEqual(vm.page?.decided.first?.sendLine,
                       "Waiting to go into session 3 — it is on a permission prompt")
        recorder.heldCallback?(.tried(.submitted))
        XCTAssertEqual(vm.page?.decided.first?.sendLine, "Sent to session 3")
        // Its session ended before it went: not sent, Retry offered.
        let stoppedRecorder = Recorder()
        let stopped = model([item()], recorder: stoppedRecorder, delivery: .held)
        await correct(stopped)
        stoppedRecorder.heldCallback?(.tried(.noSession))
        XCTAssertEqual(stopped.page?.decided.first?.sendLine, "Not sent — the session stopped before it went")
        XCTAssertEqual(stopped.page?.decided.first?.sendFailed, true)
    }

    /// PROJ-12 (#3033): a correction left typed while a call may be open says
    /// to look first; one the owner sent himself asks for nothing.
    func testACorrectionWhoseHeldReturnEnded() async {
        let recorder = Recorder()
        recorder.look = WorkchatOutgoing.lookFirstToolOpen
        let vm = model([item()], recorder: recorder, delivery: .returnHeld)
        await correct(vm)
        recorder.heldCallback?(.tried(.typed))
        XCTAssertEqual(vm.page?.decided.first?.sendLine,
                       "Typed into session 3, not sent. \(WorkchatOutgoing.lookFirstToolOpen)")
        recorder.heldCallback?(.tried(.ownerReturned))
        XCTAssertEqual(vm.page?.decided.first?.sendLine, WatchmanJournalCopy.ownerReturnedInSession(3))
        XCTAssertEqual(vm.page?.decided.first?.sendFailed, false)
    }

    /// The session ended and nobody saw whether the correction went: never
    /// "Not sent" with Retry, never a new session with the same line.
    func testACorrectionThatMayHaveGoneIsNeverSentAgain() async {
        let recorder = Recorder()
        let held = model([item()], recorder: recorder, delivery: .returnHeld)
        await correct(held)
        recorder.heldCallback?(.tried(.unknown))
        XCTAssertEqual(held.page?.decided.first?.sendLine, WatchmanJournalCopy.mayHaveReached(3))
        XCTAssertEqual(held.page?.decided.first?.sendFailed, false)

        let first = Recorder()
        let vm = model([item()], recorder: first, delivery: .unknown)
        await correct(vm)
        XCTAssertTrue(first.starts.isEmpty, "no second copy in a new session")
        XCTAssertEqual(vm.page?.decided.first?.sendLine, WatchmanJournalCopy.mayHaveReached(3))
        XCTAssertEqual(first.writes.last, .correctionProblem(1826, WatchmanItem.unconfirmedCorrection),
                       "stored as unconfirmed, never as sent")
        await vm.retrySend(1826)
        XCTAssertEqual(first.lines.count, 1, "a Retry sends nothing")
    }

    /// The Return of a Correct… line held by the host: the stored state is unconfirmed until its end is known, so a
    /// quit meanwhile never offers a second send; a known end replaces it, and only a line surely not sent has Retry.
    func testAHeldReturnIsStoredAsUnconfirmedUntilItsEnd() async {
        let unconfirmed = WatchmanFeedbackWrite.correctionProblem(1826, WatchmanItem.unconfirmedCorrection)
        for (end, stored, failed) in [
            (SessionLineDelivery.Delivery.submitted, WatchmanFeedbackWrite.correctionSent(1826), false),
            (.ownerReturned, .correctionSent(1826), false),
            (.typed, .correctionSent(1826), false),
            (.noSession, .correctionProblem(1826, WatchmanJournalCopy.sessionStopped), true),
            (.unknown, unconfirmed, false)
        ] {
            let recorder = Recorder()
            let vm = model([item()], recorder: recorder, delivery: .returnHeld)
            await correct(vm)
            XCTAssertEqual(recorder.writes.last, unconfirmed, "\(end)")
            XCTAssertEqual(vm.page?.decided.first?.sendLine, WatchmanJournalCopy.returnHeldInSession(3))
            recorder.heldCallback?(.tried(end))
            _ = await settles { recorder.writes.count == 3 }
            XCTAssertEqual(recorder.writes.last, stored, "\(end)")
            XCTAssertEqual(vm.page?.decided.first?.sendFailed, failed, "\(end)")
        }
    }

    /// Open session puts the item's session on its workbench page.
    func testOpenSessionSelectsSession() {
        let recorder = Recorder()
        let vm = model([item(), item(1827, session: 0, target: 0)], recorder: recorder)
        vm.openSession(1826)
        XCTAssertEqual(recorder.routes, [WorkbenchRoute(projectID: 1, pane: .terminal, subjectID: 3)])
        XCTAssertEqual(vm.page?.decided.last?.canOpen, false, "no session, no Open session")
        vm.openSession(1827)
        XCTAssertEqual(recorder.routes.count, 1)
    }

    /// Mark done writes check done; a failed save says so.
    func testMarkDoneWritesCheckDone() async {
        let recorder = Recorder()
        let vm = model([item()], recorder: recorder)
        await vm.markDone(1831)
        XCTAssertEqual(recorder.writes, [.checkDone(1831)])
        XCTAssertNil(vm.actionError)
        let failing = WatchmanJournalViewModel { .init(nights: [], deciding: []) }
        await failing.ok(1)
        XCTAssertEqual(failing.actionError, "Couldn't save: the journal is read-only here")
    }

    /// A journal whose first write waits for `gate`; later ones answer at once, so a broken guard fails, not hangs.
    private func gated(_ recorder: Recorder, items: [WatchmanItem] = []) -> (WatchmanJournalViewModel, open: () -> Void) {
        let gate = AsyncStream<Void>.makeStream()
        var actions = WatchmanJournalViewModel.Actions.none
        actions.write = {
            recorder.record($0)
            if recorder.writes.count == 1 { for await _ in gate.stream { break } }
            return true
        }
        let snapshot = WatchmanJournalViewModel.Snapshot(
            nights: [WatchmanNight(date: date("2026-11-16T12:00:00Z"), decided: items)], deciding: [])
        let vm = WatchmanJournalViewModel(read: { snapshot }, actions: actions)
        vm.apply(.success(snapshot))
        return (vm, { gate.continuation.yield() })
    }

    private func waitForWrite(_ recorder: Recorder) async throws {
        for _ in 0..<500 where recorder.writes.isEmpty { try await Task.sleep(for: .milliseconds(10)) }
        XCTAssertFalse(recorder.writes.isEmpty, "the press writes")
    }

    /// A second Mark done while the first is being saved writes nothing; the button is back afterwards.
    func testMarkDoneIsPressedOnceWhileSaving() async throws {
        let recorder = Recorder()
        let (vm, open) = gated(recorder)
        let first = Task { await vm.markDone(1831) }
        try await waitForWrite(recorder)
        XCTAssertEqual(vm.markingDone, [1831])
        await vm.markDone(1831)
        XCTAssertEqual(recorder.writes, [.checkDone(1831)])
        open()
        _ = await first.value
        XCTAssertTrue(vm.markingDone.isEmpty)
    }

    func testMarkDoneNotSavedComesBack() async {
        let recorder = Recorder()
        let vm = model([item()], recorder: recorder)
        recorder.writeFails = 1
        await vm.markDone(1831)
        XCTAssertNotNil(vm.actionError)
        XCTAssertTrue(vm.markingDone.isEmpty)
        await vm.markDone(1831)
        XCTAssertEqual(recorder.writes, [.checkDone(1831)])
    }

    /// Fix 1: Mark done on a waiting card clears it (owner_done_at), not feedback.
    func testMarkDoneClearsAWaitingItem() async {
        let recorder = Recorder()
        let parked = item(1830, outcome: "parked")
        let night = WatchmanNight(date: date("2026-11-16T12:00:00Z"), waiting: [parked])
        var actions = WatchmanJournalViewModel.Actions.none
        actions.write = { recorder.record($0); return true }
        let vm = WatchmanJournalViewModel(read: { .init(nights: [night], deciding: []) }, actions: actions)
        vm.apply(.success(.init(nights: [night], deciding: [])))
        XCTAssertEqual(vm.page?.waiting.first?.canMarkDone, true)
        XCTAssertEqual(vm.page?.waiting.first?.canJudge, false)
        await vm.markDone(1830)
        XCTAssertEqual(recorder.writes, [.ownerDone(1830)])
    }

    /// A stalled session waits (tuning spec §4b): titled by the session,
    /// the stored reason, Open session and Mark done, never OK/Correct…;
    /// Mark done clears it with owner_done_at.
    func testStallCardOffersOpenAndMarkDoneOnly() async {
        let recorder = Recorder()
        var stall = item(1833, outcome: "parked")
        stall.kind = "stall"
        stall.sessionID = 41
        stall.sessionTitle = "Ship task 3 of the billing plan"
        stall.question = ""
        stall.parkReason = "The agent stopped and did not go on after 3 pings"
        let night = WatchmanNight(date: date("2026-11-16T12:00:00Z"), waiting: [stall])
        var actions = WatchmanJournalViewModel.Actions.none
        actions.write = { recorder.record($0); return true }
        actions.open = { recorder.routes.append($0) }
        let vm = WatchmanJournalViewModel(read: { .init(nights: [night], deciding: []) }, calendar: calendar,
                                          actions: actions)
        vm.apply(.success(.init(nights: [night], deciding: [])))
        let card = vm.page?.waiting.first
        XCTAssertEqual(card?.stall, true)
        XCTAssertEqual(card?.question, "#41 Ship task 3 of the billing plan")
        XCTAssertEqual(card?.reason, "The agent stopped and did not go on after 3 pings")
        XCTAssertEqual(card?.place, "acme-api · 02:15 · stopped", "the time it was parked")
        XCTAssertEqual(card?.canOpen, true)
        XCTAssertEqual(card?.canMarkDone, true)
        XCTAssertEqual(card?.canJudge, false, "not a decision: no OK, no Correct…")
        XCTAssertEqual(vm.page?.decided, [])
        vm.openSession(1833)
        XCTAssertEqual(recorder.routes, [WorkbenchRoute(projectID: 1, pane: .terminal, subjectID: 41)])
        await vm.markDone(1833)
        XCTAssertEqual(recorder.writes, [.ownerDone(1833)])
    }

    /// A stall whose session was deleted: no Open session (it would land on
    /// another session), Mark done still offered, titled by the id.
    func testStallWithSessionGoneOffersMarkDoneOnly() async {
        let recorder = Recorder()
        var stall = item(1834, outcome: "parked")
        stall.kind = "stall"
        stall.sessionID = 41
        stall.sessionExists = false
        stall.parkReason = "The agent stopped and did not go on after 3 pings"
        let night = WatchmanNight(date: date("2026-11-16T12:00:00Z"), waiting: [stall])
        var actions = WatchmanJournalViewModel.Actions.none
        actions.write = { recorder.record($0); return true }
        actions.open = { recorder.routes.append($0) }
        let vm = WatchmanJournalViewModel(read: { .init(nights: [night], deciding: []) }, calendar: calendar,
                                          actions: actions)
        vm.apply(.success(.init(nights: [night], deciding: [])))
        let card = vm.page?.waiting.first
        XCTAssertEqual(card?.question, "Session 41")
        XCTAssertEqual(card?.canOpen, false)
        XCTAssertEqual(card?.canMarkDone, true)
        vm.openSession(1834)
        XCTAssertEqual(recorder.routes, [], "nothing opens")
        await vm.markDone(1834)
        XCTAssertEqual(recorder.writes, [.ownerDone(1834)])
    }

    /// A parked or handed waiting card whose session was deleted: no Open
    /// session either (the id would land on another session), Mark done
    /// still offered.
    func testWaitingCardWithSessionGoneOffersMarkDoneOnly() async {
        let recorder = Recorder()
        var parked = item(1835, outcome: "parked")
        parked.sessionID = 41
        parked.sessionExists = false
        var handed = item(1836, outcome: "handed")
        handed.sessionID = 42
        handed.sessionExists = false
        var live = item(1837, outcome: "parked")
        live.sessionID = 43
        let night = WatchmanNight(date: date("2026-11-16T12:00:00Z"), waiting: [parked, handed, live])
        var actions = WatchmanJournalViewModel.Actions.none
        actions.open = { recorder.routes.append($0) }
        let vm = WatchmanJournalViewModel(read: { .init(nights: [night], deciding: []) }, calendar: calendar,
                                          actions: actions)
        vm.apply(.success(.init(nights: [night], deciding: [])))
        let cards = Dictionary(uniqueKeysWithValues: (vm.page?.waiting ?? []).map { ($0.id, $0) })
        XCTAssertEqual(cards[1835]?.canOpen, false)
        XCTAssertEqual(cards[1836]?.canOpen, false)
        XCTAssertEqual(cards[1837]?.canOpen, true)
        XCTAssertEqual(cards[1835]?.canMarkDone, true)
        XCTAssertEqual(cards[1836]?.canMarkDone, true)
        vm.openSession(1835)
        vm.openSession(1836)
        XCTAssertEqual(recorder.routes, [], "nothing opens")
        vm.openSession(1837)
        XCTAssertEqual(recorder.routes, [WorkbenchRoute(projectID: 1, pane: .terminal, subjectID: 43)])
    }

    /// A decided card whose session was deleted offers no Open session (the
    /// button would do nothing); one with a live session does.
    func testDecidedCardWithSessionGoneHasNoOpen() {
        let recorder = Recorder()
        var gone = item(1838)
        gone.sessionID = 44
        gone.sessionExists = false
        var live = item(1839)
        live.sessionID = 45
        let night = WatchmanNight(date: date("2026-11-16T12:00:00Z"), decided: [gone, live])
        var actions = WatchmanJournalViewModel.Actions.none
        actions.open = { recorder.routes.append($0) }
        let vm = WatchmanJournalViewModel(read: { .init(nights: [night], deciding: []) }, calendar: calendar,
                                          actions: actions)
        vm.apply(.success(.init(nights: [night], deciding: [])))
        let cards = Dictionary(uniqueKeysWithValues: (vm.page?.decided ?? []).map { ($0.id, $0) })
        XCTAssertEqual(cards[1838]?.canOpen, false)
        XCTAssertEqual(cards[1839]?.canOpen, true)
        vm.openSession(1838)
        XCTAssertEqual(recorder.routes, [])
        vm.openSession(1839)
        XCTAssertEqual(recorder.routes, [WorkbenchRoute(projectID: 1, pane: .terminal, subjectID: 45)])
    }

    /// A handover whose next session did not start waits too: Mark done
    /// clears it with owner_done_at, never check_done_at.
    func testMarkDoneClearsAFailedHandoverStart() async {
        let recorder = Recorder()
        var failed = item(1832, outcome: "answered")
        failed.kind = "handover"
        failed.errorText = "starting the next session: host busy"
        let night = WatchmanNight(date: date("2026-11-16T12:00:00Z"), waiting: [failed])
        var actions = WatchmanJournalViewModel.Actions.none
        actions.write = { recorder.record($0); return true }
        let vm = WatchmanJournalViewModel(read: { .init(nights: [night], deciding: []) }, actions: actions)
        vm.apply(.success(.init(nights: [night], deciding: [])))
        XCTAssertEqual(vm.page?.waiting.first?.reason, "starting the next session: host busy")
        await vm.markDone(1832)
        XCTAssertEqual(recorder.writes, [.ownerDone(1832)])
    }

    /// Undo on a relevance close goes to Go's command with the item's id,
    /// then the journal rereads, so the card loses its Undo.
    func testUndoSendsTheCommandAndRereads() async {
        let recorder = Recorder()
        var closed = item(1840)
        closed.kind = "relevance"
        closed.undoable = true
        let undone = { var copy = closed; copy.undoable = false; return copy }()
        let reads = Recorder()
        let nightDate = date("2026-11-16T12:00:00Z")
        var actions = WatchmanJournalViewModel.Actions.none
        actions.undo = { recorder.calls.append("undo \($0.id)"); return true }
        let vm = WatchmanJournalViewModel(read: {
            reads.calls.append("read")
            let night = WatchmanNight(date: nightDate, decided: [reads.calls.count > 1 ? undone : closed])
            return .init(nights: [night], deciding: [])
        }, actions: actions)
        await vm.load()
        XCTAssertEqual(vm.page?.decided.first?.canUndo, true)
        await vm.undo(1840)
        XCTAssertEqual(recorder.calls, ["undo 1840"])
        XCTAssertEqual(reads.calls.count, 2)
        XCTAssertEqual(vm.page?.decided.first?.canUndo, false)
        XCTAssertNil(vm.actionError)
    }

    /// Undo that did not land (the daemon down, a refusal) says so on the
    /// action line and does not reread.
    func testUndoFailureShowsTheActionLine() async {
        let reads = Recorder()
        var actions = WatchmanJournalViewModel.Actions.none
        actions.undo = { _ in throw TowerWriteError("Watchtower isn't running.") }
        let night = WatchmanNight(date: date("2026-11-16T12:00:00Z"), decided: [item(1840)])
        let vm = WatchmanJournalViewModel(read: { reads.calls.append("read"); return .init(nights: [night], deciding: []) },
                                          actions: actions)
        await vm.load()
        await vm.undo(1840)
        XCTAssertEqual(reads.calls.count, 1)
        XCTAssertEqual(vm.actionError?.contains("Watchtower isn't running."), true)
    }

    /// Undo on a close that no longer stands (Go answered applied=false):
    /// the action line says there was nothing to undo, and the journal rereads.
    func testUndoNotAppliedShowsNothingToUndo() async {
        let reads = Recorder()
        var actions = WatchmanJournalViewModel.Actions.none
        actions.undo = { _ in false }
        let night = WatchmanNight(date: date("2026-11-16T12:00:00Z"), decided: [item(1840)])
        let vm = WatchmanJournalViewModel(read: { reads.calls.append("read"); return .init(nights: [night], deciding: []) },
                                          actions: actions)
        await vm.load()
        await vm.undo(1840)
        XCTAssertEqual(reads.calls.count, 2)
        XCTAssertEqual(vm.actionError, WatchmanJournalCopy.undoNothing)
    }

    /// An applied Undo (the app's `AppState.watchmanUndo` over the tower)
    /// reports the task and the parent the rollup moved as the owner's
    /// writes, and that workbench's Board reloads at once.
    func testUndoAppliedReportsOwnerWrites() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        let suite = "WatchmanCorrectTests-\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let workbenches = WorkbenchesViewModel(dbPool: pool, cli: nil, defaults: defaults)
        var reported: [(Int64, WorkbenchSubject)] = []
        workbenches.onOwnerWrite = { reported.append(($0, $1)) }
        let tower = FakeScreenTower()
        tower.next(.watchmanUndoRelevance, .ok(#"{"applied": true, "rolled_up": [1700]}"#))
        var actions = WatchmanJournalViewModel.Actions.none
        actions.undo = AppState.watchmanUndo(tower: tower) { workbenchID, targetIDs in
            workbenches.reportOwnerWrites(workbenchID: workbenchID, targetIDs: targetIDs)
        }
        let night = WatchmanNight(date: date("2026-11-16T12:00:00Z"), decided: [item(1840, target: 1801)])
        let vm = WatchmanJournalViewModel(read: { .init(nights: [night], deciding: []) }, actions: actions)
        await vm.load()

        await vm.undo(1840)

        XCTAssertEqual(reported.map(\.0), [1, 1])
        XCTAssertEqual(reported.map(\.1), [.target(1801), .target(1700)])
        XCTAssertEqual(workbenches.boardReloads[1], 1)
        XCTAssertNil(vm.actionError)
        XCTAssertEqual(tower.calls(.watchmanUndoRelevance).first?.params["id"] as? Int, 1840)
    }

    /// A second Undo on the same item while the first is under way (sent,
    /// not yet reread) sends nothing and never says "nothing to undo"; the
    /// card's Undo is off meanwhile.
    func testDoubleUndoSendsOnce() async throws {
        let tower = FakeScreenTower()
        tower.always(.watchmanUndoRelevance, .ok(#"{"applied": true, "rolled_up": []}"#))
        let held = FirstCallGate()
        tower.onOK = { _, _ in await held.pass() }
        var actions = WatchmanJournalViewModel.Actions.none
        actions.undo = AppState.watchmanUndo(tower: tower) { _, _ in }
        let night = WatchmanNight(date: date("2026-11-16T12:00:00Z"), decided: [relevanceItem(undoable: true)])
        let vm = WatchmanJournalViewModel(read: { .init(nights: [night], deciding: []) }, actions: actions)
        await vm.load()

        let first = Task { await vm.undo(1840) }
        for _ in 0..<10_000 where !held.entered { await Task.yield() }
        guard held.entered else {
            XCTFail("the first Undo never reached the tower")
            first.cancel()
            held.release()
            return
        }
        XCTAssertEqual(vm.page?.decided.first?.undoing, true)
        await vm.undo(1840) // a regressed guard sends it: the gate lets it through, the count fails
        held.release()
        await first.value

        XCTAssertEqual(tower.calls(.watchmanUndoRelevance).count, 1)
        XCTAssertNil(vm.actionError)
        XCTAssertEqual(vm.page?.decided.first?.undoing, false)
    }

    /// A load that started during Undo's reread wins the read token, so
    /// Undo's own reread is dropped: Undo stays off on the stale card until
    /// a snapshot read after the write applies, then follows that snapshot.
    func testUndoStaysOffUntilAPostWriteSnapshotApplies() async throws {
        let reads = HeldReads()
        var actions = WatchmanJournalViewModel.Actions.none
        actions.undo = { _ in true }
        let nightDate = date("2026-11-16T12:00:00Z")
        let vm = WatchmanJournalViewModel(read: { await reads.next() }, actions: actions)
        vm.apply(.success(.init(nights: [WatchmanNight(date: nightDate, decided: [relevanceItem(undoable: true)])],
                                deciding: [])))
        let stale = WatchmanJournalViewModel.Snapshot(
            nights: [WatchmanNight(date: nightDate, decided: [relevanceItem(undoable: true)])], deciding: [])
        let after = WatchmanJournalViewModel.Snapshot(
            nights: [WatchmanNight(date: nightDate, decided: [relevanceItem(undoable: false)])], deciding: [])

        // Each read is known by the task that issued it, so an order flip
        // cannot answer the wrong one.
        let undo = Task { await HeldReads.$reader.withValue("undo") { await vm.undo(1840) } }
        guard await reads.issued("undo") else {
            XCTFail("Undo's reread never started")
            undo.cancel()
            reads.answerAll(stale)
            return
        }
        let tick = Task { await HeldReads.$reader.withValue("tick") { await vm.load() } }
        guard await reads.issued("tick") else {
            XCTFail("the tick's read never started")
            undo.cancel()
            tick.cancel()
            reads.answerAll(stale)
            return
        }

        reads.answer("undo", stale)
        await undo.value
        XCTAssertEqual(vm.page?.decided.first?.canUndo, true, "Undo's own reread lost the token: the card is stale")
        XCTAssertEqual(vm.page?.decided.first?.undoing, true, "so its Undo stays off")

        reads.answer("tick", after)
        await tick.value
        XCTAssertEqual(vm.page?.decided.first?.canUndo, false)
        XCTAssertEqual(vm.page?.decided.first?.undoing, false)
    }

    private func relevanceItem(undoable: Bool) -> WatchmanItem {
        var closed = item(1840)
        closed.kind = "relevance"
        closed.undoable = undoable
        return closed
    }

    /// Holds the first call until `release`; every later call passes at once.
    private final class FirstCallGate: @unchecked Sendable {
        private let lock = NSLock()
        private var calls = 0
        private var held: CheckedContinuation<Void, Never>?
        private var released = false
        var entered: Bool { lock.withLock { calls > 0 } }

        func pass() async {
            await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
                let hold = lock.withLock { () -> Bool in
                    calls += 1
                    guard calls == 1, !released else { return false }
                    held = continuation
                    return true
                }
                if !hold { continuation.resume() }
            }
        }

        func release() {
            let continuation = lock.withLock { () -> CheckedContinuation<Void, Never>? in
                released = true
                defer { held = nil }
                return held
            }
            continuation?.resume()
        }
    }

    /// Journal reads held until the test answers them, each known by the
    /// task that issued it (`reader`, a task-local name).
    private final class HeldReads: @unchecked Sendable {
        @TaskLocal static var reader = ""
        private let lock = NSLock()
        private var pending: [(reader: String, read: CheckedContinuation<WatchmanJournalViewModel.Snapshot, Never>)] = []

        func next() async -> WatchmanJournalViewModel.Snapshot {
            let reader = Self.reader
            return await withCheckedContinuation { continuation in
                lock.withLock { pending.append((reader, continuation)) }
            }
        }

        /// Whether `reader` has a read waiting, turning the executor a
        /// bounded number of times (no clock) for it to start.
        func issued(_ reader: String) async -> Bool {
            for _ in 0..<10_000 {
                if lock.withLock({ pending.contains { $0.reader == reader } }) { return true }
                await Task.yield()
            }
            return lock.withLock { pending.contains { $0.reader == reader } }
        }

        /// Answers `reader`'s waiting read; nothing when it has none.
        func answer(_ reader: String, _ snapshot: WatchmanJournalViewModel.Snapshot) {
            let read = lock.withLock { () -> CheckedContinuation<WatchmanJournalViewModel.Snapshot, Never>? in
                guard let index = pending.firstIndex(where: { $0.reader == reader }) else { return nil }
                return pending.remove(at: index).read
            }
            read?.resume(returning: snapshot)
        }

        /// Answers every waiting read (a failed test's cleanup).
        func answerAll(_ snapshot: WatchmanJournalViewModel.Snapshot) {
            let reads = lock.withLock { () -> [CheckedContinuation<WatchmanJournalViewModel.Snapshot, Never>] in
                defer { pending = [] }
                return pending.map(\.read)
            }
            reads.forEach { $0.resume(returning: snapshot) }
        }
    }

    /// Undo is one press per item: every send for an item goes under
    /// `watchman.undo_relevance:<id>`, so a press re-sent after a lost answer
    /// keeps its request_id; a not-applied Undo reports nothing.
    func testUndoUsesStablePressKey() async throws {
        let tower = KeyRecordingTower()
        var reports = 0
        let undo = AppState.watchmanUndo(tower: tower) { _, _ in reports += 1 }
        let closed = item(1840)

        let first = try await undo(closed)
        let second = try await undo(closed)

        XCTAssertFalse(first)
        XCTAssertFalse(second)
        XCTAssertEqual(tower.keys, ["watchman.undo_relevance:1840", "watchman.undo_relevance:1840"])
        XCTAssertEqual(reports, 0)
    }

    /// A tower that records each press's key and answers Undo not applied.
    private final class KeyRecordingTower: TowerSending, @unchecked Sendable {
        private let lock = NSLock()
        private var recorded: [String] = []
        var keys: [String] { lock.withLock { recorded } }

        func act<Resp: Decodable & Sendable, Params: Encodable & Sendable>(
            _ command: TowerCommand, key: String, params: (String) -> Params
        ) async -> TowerActOutcome<Resp> {
            lock.withLock { recorded.append(key) }
            guard let value = try? JSONDecoder().decode(Resp.self, from: Data(#"{"applied": false, "rolled_up": []}"#.utf8))
            else { return .unknown }
            return .ok(value)
        }
    }

    /// Fix 2 (F1 of #2732): a correction stored but never delivered and older
    /// than the window this Mac sends in on its own is Not sent on a fresh
    /// journal, with Retry; once delivered it is stored as sent.
    func testUnsentCorrectionAfterRelaunchOffersRetry() async {
        let recorder = Recorder()
        let unsent = item(feedback: "corrected", feedbackText: "Global.", feedbackAt: date("2026-11-16T08:59:00Z"),
                          device: "phone-a")
        let vm = model([unsent], recorder: recorder)
        let card = vm.page?.decided.first
        XCTAssertEqual(card?.sendLine, "Not sent — it waited over a day for this Mac")
        XCTAssertEqual(card?.sendFailed, true)
        XCTAssertEqual(card?.feedbackLine, "You corrected: Global.")
        await vm.retrySend(1826)
        XCTAssertEqual(recorder.lines.first?.line.hasSuffix("My correction: Global."), true)
        XCTAssertEqual(recorder.writes, [.correctionSent(1826)])
        XCTAssertEqual(vm.page?.decided.first?.sendLine, "Sent to session 3")
        let sent = model([item(feedback: "corrected", feedbackText: "Global.", sentAt: date("2026-11-17T08:00:00Z"))],
                         recorder: Recorder())
        XCTAssertNil(sent.page?.decided.first?.sendLine)
        XCTAssertEqual(sent.page?.decided.first?.sendFailed, false)
    }

    /// Round 2: a line only copied to the clipboard is not stamped sent, so
    /// a relaunch still offers Retry; a typed one is.
    func testCopiedCorrectionIsNotStampedSent() async {
        let copied = Recorder()
        let vm = model([item()], recorder: copied, delivery: .copied)
        await correct(vm)
        XCTAssertEqual(copied.writes, [.correct(1826, "Global, one window for all.")])
        XCTAssertEqual(vm.page?.decided.first?.sendLine, "On the clipboard — paste it into session 3")
        let typed = Recorder()
        await correct(model([item()], recorder: typed, delivery: .typed))
        XCTAssertEqual(typed.writes.last, .correctionSent(1826))
    }

    /// Fix 4: Retry only from Not sent; a second tap while it sends starts nothing.
    func testRetryWhileSendingStartsOneSession() async {
        let gate = HeldGate()
        let night = WatchmanNight(date: date("2026-11-16T12:00:00Z"),
                                  decided: [item(feedback: "corrected", feedbackText: "Global.")])
        var actions = WatchmanJournalViewModel.Actions.none
        actions.write = { _ in true }
        actions.startSession = { _, _ in
            // Only the first call waits: a regression that starts twice fails
            // the count below instead of hanging.
            await gate.pass()
            return 42
        }
        let vm = WatchmanJournalViewModel(read: { .init(nights: [night], deciding: []) }, actions: actions)
        vm.apply(.success(.init(nights: [night], deciding: [])))
        let first = Task { await vm.retrySend(1826) }
        let held = await settles { gate.isHolding }
        XCTAssertTrue(held, "the first send is on its way")
        XCTAssertEqual(vm.page?.decided.first?.sendLine, "Sending your correction…")
        await vm.retrySend(1826)
        XCTAssertEqual(gate.passes, 1, "a second Retry while sending does nothing")
        gate.release()
        await first.value
        XCTAssertEqual(vm.page?.decided.first?.sendLine, "Started session 42 with your correction")
        await vm.retrySend(1826)
        XCTAssertEqual(gate.passes, 1, "nothing to retry once it went")
    }

    /// #2731: a console closed and reopened while its correction is on the
    /// way gets a new journal; through the app's store it reads Sending, and
    /// its Retry starts no second session.
    func testReopenedJournalSeesTheSendInFlight() async {
        let gate = HeldGate()
        let night = WatchmanNight(date: date("2026-11-16T12:00:00Z"),
                                  decided: [item(feedback: "corrected", feedbackText: "Global.")])
        var actions = WatchmanJournalViewModel.Actions.none
        actions.write = { _ in true }
        actions.startSession = { _, _ in
            await gate.pass()
            return 42
        }
        let store = WatchmanCorrectionSends()
        let first = WatchmanJournalViewModel(read: { .init(nights: [night], deciding: []) }, actions: actions,
                                             correctionSends: store)
        first.apply(.success(.init(nights: [night], deciding: [])))
        let sending = Task { await first.retrySend(1826) }
        let held = await settles { gate.isHolding }
        XCTAssertTrue(held, "the first send is on its way")

        let reopened = WatchmanJournalViewModel(read: { .init(nights: [night], deciding: []) }, actions: actions,
                                                correctionSends: store)
        reopened.apply(.success(.init(nights: [night], deciding: [])))
        XCTAssertEqual(reopened.page?.decided.first?.sendLine, "Sending your correction…")
        XCTAssertEqual(reopened.page?.decided.first?.sendFailed, false)
        await reopened.retrySend(1826)
        XCTAssertEqual(gate.passes, 1, "the reopened console's Retry sends nothing")
        gate.release()
        await sending.value
        XCTAssertEqual(reopened.page?.decided.first?.sendLine, "Started session 42 with your correction")
    }

    /// #2731: a held correction that goes after its console closed lands in
    /// the app's store — the journal opened next reads Sent (or Not sent
    /// with Retry), never a Held left behind — and its send is stored.
    func testHeldCorrectionFinishesAfterTheConsoleCloses() async {
        for (event, line) in [(SessionLineDelivery.Delivery.submitted, "Sent to session 3"),
                              (.noSession, "Not sent — the session stopped before it went")] {
            let recorder = Recorder()
            let store = WatchmanCorrectionSends()
            let night = WatchmanNight(date: date("2026-11-16T12:00:00Z"), decided: [item()])
            var first: WatchmanJournalViewModel? = journal(night, recorder: recorder, store: store)
            if let first { await correct(first) }
            XCTAssertEqual(first?.page?.decided.first?.sendLine,
                           "Waiting to go into session 3 — it is on a permission prompt")
            weak var gone = first
            first = nil
            XCTAssertNil(gone, "the console's journal is gone")
            recorder.heldCallback?(.tried(event))
            if event == .submitted {
                let stored = await settles { recorder.writes.count == 2 }
                XCTAssertTrue(stored, "the send is written")
            }

            let reopened = journal(night, recorder: recorder, store: store)
            XCTAssertEqual(reopened.page?.decided.first?.sendLine, line)
            if event == .submitted {
                XCTAssertEqual(recorder.writes.last, .correctionSent(1826), "the send is stored")
            } else {
                XCTAssertEqual(reopened.page?.decided.first?.sendFailed, true, "Retry is offered")
            }
        }
    }

    private func journal(
        _ night: WatchmanNight,
        recorder: Recorder,
        store: WatchmanCorrectionSends
    ) -> WatchmanJournalViewModel {
        var actions = WatchmanJournalViewModel.Actions.none
        actions.write = { change in
            recorder.record(change)
            return true
        }
        actions.isLive = { _ in true }
        actions.deliver = { _, _, _, onHeld in
            recorder.heldCallback = onHeld
            return .held
        }
        let vm = WatchmanJournalViewModel(read: { .init(nights: [night], deciding: []) }, actions: actions,
                                          correctionSends: store)
        vm.apply(.success(.init(nights: [night], deciding: [])))
        return vm
    }

    /// Fix 5: Cancel does nothing while the correction is being saved.
    func testCancelIsOffWhileSaving() {
        let vm = model([item()], recorder: Recorder())
        vm.beginCorrect(1826)
        XCTAssertEqual(vm.correcting?.canCancel, true)
        vm.correcting?.saving = true
        XCTAssertEqual(vm.correcting?.canCancel, false)
        vm.cancelCorrect()
        XCTAssertNotNil(vm.correcting)
        vm.correcting?.saving = false
        vm.cancelCorrect()
        XCTAssertNil(vm.correcting)
    }

    /// Fix 6: a decision judged elsewhere keeps the sheet and the text, says so, sends nothing.
    func testCorrectAlreadyJudgedKeepsTheSheet() async {
        let recorder = Recorder()
        let vm = model([item()], recorder: recorder, writes: false)
        await correct(vm)
        XCTAssertEqual(vm.correcting?.text, "Global, one window for all.")
        XCTAssertEqual(vm.correcting?.error, "This decision was already judged; your text is kept here.")
        XCTAssertEqual(vm.correcting?.saving, false)
        XCTAssertEqual(recorder.calls, ["write"])
    }

    func testStartFailureReasons() {
        XCTAssertEqual(WatchmanJournalViewModel.startFailure(.inProgress, targetID: 7),
                       "a session on target #7 is starting right now")
        XCTAssertEqual(WatchmanJournalViewModel.startFailure(.failed("Could not read the target: x"), targetID: 7),
                       "Could not read the target: x")
        XCTAssertEqual(WatchmanJournalViewModel.startFailure(.agentNotFound(.codex), targetID: 7),
                       "Codex was not found on this Mac")
        XCTAssertEqual(WatchmanJournalViewModel.startFailure(.cleaningUp, targetID: 7), "the session is being deleted")
        XCTAssertEqual(WatchmanJournalViewModel.startFailure(.unsupportedAgent("gemini"), targetID: 7),
                       "this version cannot start a gemini session")
    }

    // MARK: - Corrections this Mac sends on its own (F1 of #2732)

    /// What the unsent read returns: the stored rows, less the ones marked sent through `recorder` (as the
    /// database would), unless `keepsSent` (a mark that did not land).
    private typealias Unsent = @Sendable (Date, Set<Int64>, Set<Int64>) async throws -> WatchmanJournalQueries.UnsentSweep

    /// What a sweep's read returns, as `WatchmanJournalQueries.unsentSweep` would: the stored phone rows less the
    /// ones marked sent through `recorder` (unless `keepsSent`, a mark that did not land) — those in the window and
    /// not tried, at most `limit`; the held ones by id; and those past the window with no reason stored yet.
    private func unsentRows(
        _ items: [WatchmanItem], recorder: Recorder, keepsSent: Bool = false, since: SinceBox? = nil, limit: Int = 20
    ) -> Unsent {
        { cutoff, tried, held in
            since?.value = cutoff
            since?.ids = tried
            let marked = Set(recorder.writes.compactMap { if case let .correctionSent(id) = $0 { id } else { nil } })
            let reasoned = Set(recorder.writes.compactMap { if case let .correctionProblem(id, _) = $0 { id } else { nil } })
            let unsent = items.filter { keepsSent || !marked.contains($0.id) }
            let inWindow = { (row: WatchmanItem) in (row.feedbackAt ?? .distantPast) >= cutoff }
            return .init(
                fresh: Array(unsent.filter { inWindow($0) && !tried.contains($0.id) }.prefix(limit)),
                held: unsent.filter { held.contains($0.id) },
                expired: unsent.filter { !inWindow($0) && !tried.contains($0.id) && !reasoned.contains($0.id) }.map(\.id)
            )
        }
    }

    private final class SinceBox: @unchecked Sendable {
        var value: Date?
        var ids: Set<Int64>?
    }

    /// A tick that returns `count` times, then ends the calling task (no wall clock).
    private static func ticks(_ count: Int) -> @Sendable (Duration) async -> Void {
        let left = TickCount(count)
        return { _ in
            if left.take() { return }
            withUnsafeCurrentTask { $0?.cancel() }
        }
    }

    private final class TickCount: @unchecked Sendable {
        private let lock = NSLock()
        private var left: Int
        init(_ left: Int) { self.left = left }
        func take() -> Bool {
            lock.withLock {
                guard left > 0 else { return false }
                left -= 1
                return true
            }
        }

        /// Counts up instead (a counter from 0): the new count.
        @discardableResult func bump() -> Int {
            lock.withLock {
                left += 1
                return left
            }
        }

        var count: Int { lock.withLock { left } }
    }

    private var phoneCorrection: WatchmanItem {
        item(feedback: "corrected", feedbackText: "Global.", feedbackAt: date("2026-11-17T08:30:00Z"), device: "phone-a")
    }

    /// A phone's correction, stored by the tower: until the courier takes it, the card says it is on its way, never
    /// "Not sent"; a sweep types it into its live session once (the courier's own path, never Correct…'s) and marks
    /// it sent, and a second sweep sends nothing.
    func testPhoneCorrectionIsDeliveredOnce() async {
        let recorder = Recorder()
        let since = SinceBox()
        let vm = model([phoneCorrection], recorder: recorder,
                       unsent: unsentRows([phoneCorrection], recorder: recorder, since: since))
        XCTAssertEqual(vm.page?.decided.first?.sendLine, "Sending your correction…")
        XCTAssertEqual(vm.page?.decided.first?.sendFailed, false)
        await vm.deliverUnsent()
        await vm.deliverUnsent()
        XCTAssertEqual(since.value, date("2026-11-16T09:00:00Z"), "the window is a day")
        XCTAssertEqual(recorder.calls, ["courier", "write"])
        XCTAssertEqual(recorder.courierLines.map(\.sessionID), [3])
        XCTAssertEqual(recorder.courierLines.first?.line.hasSuffix("My correction: Global."), true)
        XCTAssertEqual(recorder.writes, [.correctionSent(1826)])
        XCTAssertEqual(vm.page?.decided.first?.sendLine, "Sent to session 3")
    }

    /// A read that still shows it unsent (the mark did not land, or a replayed phone action left the row as it
    /// was) sends nothing more this run: the item is this run's already.
    func testStillUnsentAfterItsSendIsNotSentAgain() async {
        let recorder = Recorder()
        let vm = model([phoneCorrection], recorder: recorder,
                       unsent: unsentRows([phoneCorrection], recorder: recorder, keepsSent: true))
        await vm.deliverUnsent()
        await vm.deliverUnsent()
        XCTAssertEqual(recorder.courierLines.count, 1)
    }

    /// H1: the first sweep waits for the launch's reattach (`TerminalCenter.hostRunsSettled`), however long it takes
    /// — two ticks here, longer than the old fixed wait of one — then the line goes into the session that was
    /// reattached, once, and no session starts.
    func testTheFirstSweepWaitsForTheReattach() async {
        let recorder = Recorder()
        recorder.settled = false
        let reads = TickCount(0)
        let ticks = TickCount(0)
        let rows = unsentRows([phoneCorrection], recorder: recorder)
        let vm = model([phoneCorrection], recorder: recorder, unsent: { cutoff, tried, held in
            XCTAssertTrue(recorder.settled, "no sweep before the reattach settles")
            reads.bump()
            return try await rows(cutoff, tried, held)
        }, tick: { _ in
            let n = ticks.bump()
            if n == 2 { recorder.settled = true }
            if n == 4 { withUnsafeCurrentTask { $0?.cancel() } }
        })
        await vm.deliverUnsentCorrections()
        XCTAssertEqual(reads.count, 2, "two sweeps after the settle, none before")
        XCTAssertEqual(recorder.calls, ["courier", "write"])
        XCTAssertEqual(recorder.courierLines.map(\.sessionID), [3])
        XCTAssertEqual(recorder.starts.count, 0)
    }

    /// H2: no live session (finished, deleted, never reattached): Not sent with Retry, nothing typed, no session
    /// started, the clipboard untouched; Retry is the owner's, on Correct…'s path.
    func testNoLiveSessionIsNotSentAndStartsNothing() async {
        let recorder = Recorder()
        let vm = model([phoneCorrection], recorder: recorder, live: false,
                       unsent: unsentRows([phoneCorrection], recorder: recorder))
        await vm.deliverUnsent()
        await vm.deliverUnsent()
        XCTAssertEqual(recorder.calls, ["courier", "write"], "tried once, no session started")
        XCTAssertEqual(recorder.writes, [.correctionProblem(1826, "its session is not running on this Mac")],
                       "the phone is told why (H7)")
        XCTAssertEqual(vm.page?.decided.first?.sendLine, "Not sent — its session is not running on this Mac")
        XCTAssertEqual(vm.page?.decided.first?.sendFailed, true)
        await vm.retrySend(1826)
        XCTAssertEqual(recorder.starts.count, 1, "the owner's Retry may start one")
    }

    /// #2732 S2, #3033: a line cut off mid-way (the session host lost during the paste), or one whose end nobody
    /// saw, may or may not have gone: never stamped sent and never offered for a second send — stored as
    /// unconfirmed, which the phone says too.
    func testACutOffCourierLineIsNotStampedSent() async {
        for cutOff in [true, false] { await assertUnconfirmedCourierLine(cutOff: cutOff) }
    }

    private func assertUnconfirmedCourierLine(cutOff: Bool) async {
        let recorder = Recorder()
        recorder.courierCutOff = cutOff
        recorder.courierDelivery = .unknown
        let vm = model([phoneCorrection], recorder: recorder,
                       unsent: unsentRows([phoneCorrection], recorder: recorder))
        await vm.deliverUnsent()
        XCTAssertEqual(recorder.calls, ["courier", "write"])
        XCTAssertEqual(recorder.writes, [.correctionProblem(1826, WatchmanItem.unconfirmedCorrection)])
        XCTAssertEqual(vm.page?.decided.first?.sendLine, WatchmanJournalCopy.mayHaveReached(3))
        XCTAssertEqual(vm.page?.decided.first?.sendFailed, false, "no Retry")
        await vm.retrySend(1826)
        await vm.deliverUnsent()
        XCTAssertEqual(recorder.calls, ["courier", "write"], "never sent again")
    }

    /// #3033: the courier's line whose Return the host holds is not stamped sent: stored as unconfirmed until its
    /// end is known. A run that ended with the pane watching: not sent, Retry; unseen: may have been sent, no Retry.
    func testACourierLineWhoseHeldReturnEnded() async {
        let unconfirmed = WatchmanFeedbackWrite.correctionProblem(1826, WatchmanItem.unconfirmedCorrection)
        for (end, stored, line, failed) in [
            (SessionLineDelivery.Delivery.submitted, WatchmanFeedbackWrite.correctionSent(1826), "Sent to session 3", false),
            (.noSession, .correctionProblem(1826, WatchmanJournalCopy.sessionStopped),
             "Not sent — the session stopped before it went", true),
            (.unknown, unconfirmed, WatchmanJournalCopy.mayHaveReached(3), false)
        ] {
            let recorder = Recorder()
            recorder.courierDelivery = .returnHeld
            let vm = model([phoneCorrection], recorder: recorder,
                           unsent: unsentRows([phoneCorrection], recorder: recorder))
            await vm.deliverUnsent()
            XCTAssertEqual(recorder.writes, [unconfirmed], "\(end): not stamped sent while held")
            XCTAssertEqual(vm.page?.decided.first?.sendLine, WatchmanJournalCopy.returnHeldInSession(3))
            recorder.courierHeld?(.tried(end))
            _ = await settles { recorder.writes.count == 2 }
            XCTAssertEqual(recorder.writes.last, stored, "\(end)")
            XCTAssertEqual(vm.page?.decided.first?.sendLine, line)
            XCTAssertEqual(vm.page?.decided.first?.sendFailed, failed)
            await vm.deliverUnsent()
            XCTAssertEqual(recorder.courierLines.count, 1, "the courier never sends it again")
        }
    }

    /// The held Return ended before the delivery's answer reached the journal: the end stands.
    func testAHeldReturnEndedBeforeTheCouriersAnswer() async {
        let recorder = Recorder()
        recorder.courierDelivery = .returnHeld
        recorder.afterCourier = { recorder.courierHeld?(.tried(.submitted)) }
        let vm = model([phoneCorrection], recorder: recorder, unsent: unsentRows([phoneCorrection], recorder: recorder))
        await vm.deliverUnsent()
        _ = await settles { !recorder.writes.isEmpty }
        XCTAssertEqual(recorder.writes, [.correctionSent(1826)])
        XCTAssertEqual(vm.page?.decided.first?.sendLine, "Sent to session 3")
    }

    /// The unconfirmed state's write failed (a locked database): written again on the next sweep, the line never
    /// sent again.
    func testAnUnconfirmedStateWhoseWriteFailedIsStoredLater() async {
        let recorder = Recorder()
        recorder.courierDelivery = .unknown
        recorder.writeFails = 1
        let vm = model([phoneCorrection], recorder: recorder, unsent: unsentRows([phoneCorrection], recorder: recorder))
        await vm.deliverUnsent()
        XCTAssertEqual(recorder.writes, [])
        await vm.deliverUnsent()
        XCTAssertEqual(recorder.writes, [.correctionProblem(1826, WatchmanItem.unconfirmedCorrection)])
        XCTAssertEqual(recorder.courierLines.count, 1)
        XCTAssertEqual(vm.page?.decided.first?.sendLine, WatchmanJournalCopy.mayHaveReached(3))
    }

    /// The unconfirmed state's write failed, then the sent one's too (a locked database): the sweep stores that it was
    /// sent, once, so neither this run nor a relaunch sends it again.
    func testASentStateWhoseWriteFailedIsStoredLater() async {
        for held in [true, false] {
            let recorder = Recorder()
            recorder.courierDelivery = held ? .returnHeld : .submitted
            recorder.writeFails = held ? 2 : 1
            let rows = unsentRows([phoneCorrection], recorder: recorder)
            let vm = model([phoneCorrection], recorder: recorder, unsent: rows)
            await vm.deliverUnsent()
            if held { recorder.courierHeld?(.tried(.submitted)) }
            _ = await settles { recorder.writeFails == 0 }
            XCTAssertEqual(recorder.writes, [], "every write failed so far")

            recorder.writeFails = 1
            await vm.deliverUnsent()
            XCTAssertEqual(recorder.writes, [], "the sweep's failed too: kept for the next one")
            await vm.deliverUnsent()
            await vm.deliverUnsent()
            XCTAssertEqual(recorder.writes, [.correctionSent(1826)], "stored once")
            XCTAssertEqual(vm.page?.decided.first?.sendLine, "Sent to session 3")

            await model([phoneCorrection], recorder: recorder, unsent: rows).deliverUnsent()
            XCTAssertEqual(recorder.courierLines.count, 1, "never sent again, after a relaunch neither")
        }
    }

    /// After a relaunch an unconfirmed correction still says it may have been sent, the phone's and this Mac's, with
    /// the stored reason of an earlier version too: no Retry, and the courier leaves it alone.
    func testAnUnconfirmedCorrectionAfterARelaunchHasNoRetry() async {
        let earlier = "the line to session 3 was cut off and may be in its prompt"
        for (device, problem) in [("phone-a", WatchmanItem.unconfirmedCorrection), ("phone-a", earlier),
                                  ("", WatchmanItem.unconfirmedCorrection)] {
            let recorder = Recorder()
            let row = item(feedback: "corrected", feedbackText: "Global.", feedbackAt: date("2026-11-17T08:30:00Z"),
                           device: device, problem: problem)
            let vm = model([row], recorder: recorder, unsent: unsentRows([row], recorder: recorder))
            XCTAssertEqual(vm.page?.decided.first?.sendLine, WatchmanJournalCopy.mayHaveReached(3))
            XCTAssertEqual(vm.page?.decided.first?.sendFailed, false)
            await vm.deliverUnsent()
            await vm.retrySend(1826)
            XCTAssertEqual(recorder.calls, [], "nothing sent, nothing written")
        }
        XCTAssertTrue(WatchmanJournalCopy.mayHaveReached(3).contains("terminal"), "it says where to look")
    }

    /// H2: a session without bracketed paste gets nothing from the courier: Not sent with Retry, never "On the
    /// clipboard" (the courier asks for no copy, `copyingWithoutPaste: false`).
    func testWithoutPasteItIsNotSent() async {
        let recorder = Recorder()
        recorder.courierDelivery = .copied
        let vm = model([phoneCorrection], recorder: recorder,
                       unsent: unsentRows([phoneCorrection], recorder: recorder))
        await vm.deliverUnsent()
        XCTAssertEqual(recorder.calls, ["courier", "write"])
        XCTAssertEqual(recorder.writes, [.correctionProblem(1826, "its session cannot take a pasted line")])
        XCTAssertEqual(vm.page?.decided.first?.sendLine, "Not sent — its session cannot take a pasted line")
        XCTAssertEqual(vm.page?.decided.first?.sendFailed, true)
    }

    /// #2732 fix round 2 Q1: a phone's correction whose stored reason keeps the sweep off it (R2) shows that reason
    /// with Retry after a relaunch, inside the courier's window too — never Sending.
    func testAStoredReasonAfterARelaunchIsNotSentWithRetry() async {
        let recorder = Recorder()
        let cut = item(feedback: "corrected", feedbackText: "Global.", feedbackAt: date("2026-11-17T08:30:00Z"),
                       device: "phone-a", problem: "its session cannot take a pasted line")
        let vm = model([cut], recorder: recorder)
        XCTAssertEqual(vm.page?.decided.first?.sendLine,
                       "Not sent — its session cannot take a pasted line")
        XCTAssertEqual(vm.page?.decided.first?.sendFailed, true)
        await vm.retrySend(1826)
        XCTAssertEqual(recorder.lines.first?.line.hasSuffix("My correction: Global."), true)
    }

    /// H2: a correction written on this Mac and left unsent (the app quit first) is never the courier's: the card
    /// offers Retry, and a sweep that is handed one anyway sends nothing.
    func testAMacCorrectionAfterARelaunchWaitsForRetry() async {
        let recorder = Recorder()
        let mine = item(feedback: "corrected", feedbackText: "Global.", feedbackAt: date("2026-11-17T08:30:00Z"))
        let handed: Unsent = { _, _, _ in .init(fresh: [mine]) }
        let vm = model([mine], recorder: recorder, unsent: handed)
        XCTAssertEqual(vm.page?.decided.first?.sendLine, "Not sent — the app quit before it went")
        XCTAssertEqual(vm.page?.decided.first?.sendFailed, true)
        await vm.deliverUnsent()
        XCTAssertEqual(recorder.calls, [])
        await vm.retrySend(1826)
        XCTAssertEqual(recorder.calls, ["deliver", "write"])
    }

    /// H3: the phone that sent it may not type into sessions: not typed, Not sent with Retry for the owner.
    func testWithoutTheTypingGrantItIsNotTyped() async {
        let recorder = Recorder()
        recorder.typing = ["phone-b"]
        let vm = model([phoneCorrection], recorder: recorder,
                       unsent: unsentRows([phoneCorrection], recorder: recorder))
        await vm.deliverUnsent()
        XCTAssertEqual(recorder.calls, ["write"], "nothing typed")
        XCTAssertEqual(recorder.writes, [.correctionProblem(1826, "this iPhone may not type into sessions")])
        XCTAssertEqual(vm.page?.decided.first?.sendLine, "Not sent — this iPhone may not type into sessions")
        XCTAssertEqual(vm.page?.decided.first?.sendFailed, true)
    }

    /// H3: the grant is read right before each try: one revoked after the save (and one revoked while the line was
    /// held on a permission prompt) types nothing.
    func testAGrantRevokedBeforeTheTryTypesNothing() async {
        let recorder = Recorder()
        recorder.courierDelivery = .held
        let vm = model([phoneCorrection], recorder: recorder,
                       unsent: unsentRows([phoneCorrection], recorder: recorder))
        await vm.deliverUnsent()
        XCTAssertEqual(recorder.courierLines.count, 1)
        XCTAssertEqual(vm.page?.decided.first?.sendLine, "Waiting to go into session 3")
        recorder.typing = []
        recorder.courierDelivery = .submitted
        await vm.deliverUnsent()
        XCTAssertEqual(recorder.courierLines.count, 1, "not tried again without the grant")
        XCTAssertEqual(recorder.typingReads, 3, "read before and inside the first try, and again before the second")
        XCTAssertEqual(vm.page?.decided.first?.sendLine, "Not sent — this iPhone may not type into sessions")

        let fresh = Recorder()
        fresh.typing = []
        let saved = model([phoneCorrection], recorder: fresh, unsent: unsentRows([phoneCorrection], recorder: fresh))
        await saved.deliverUnsent()
        XCTAssertEqual(fresh.courierLines.count, 0)
    }

    /// A held line (a permission prompt, the owner's draft) is the courier's to try again on its next sweep, not
    /// the session's queue: it goes once the session takes it.
    func testAHeldLineGoesOnALaterSweep() async {
        let recorder = Recorder()
        recorder.courierDelivery = .held
        let vm = model([phoneCorrection], recorder: recorder,
                       unsent: unsentRows([phoneCorrection], recorder: recorder))
        await vm.deliverUnsent()
        recorder.courierDelivery = .typed
        await vm.deliverUnsent()
        XCTAssertEqual(recorder.courierLines.count, 2)
        XCTAssertEqual(recorder.writes, [.correctionSent(1826)])
        XCTAssertEqual(vm.page?.decided.first?.sendLine, "Typed into session 3 — press Return there to send it")
    }

    /// The phones' grants could not be read: nothing typed, Not sent with Retry.
    func testUnreadGrantsTypeNothing() async {
        let recorder = Recorder()
        recorder.typingFails = true
        let vm = model([phoneCorrection], recorder: recorder,
                       unsent: unsentRows([phoneCorrection], recorder: recorder))
        await vm.deliverUnsent()
        XCTAssertEqual(recorder.calls, ["write"], "nothing typed")
        XCTAssertEqual(vm.page?.decided.first?.sendLine, "Not sent — this Mac could not read the iPhone's permissions")
    }

    /// H4: 21 held corrections never hide a newer one — the read leaves out the ones this run tried — and a failed
    /// one says Not sent with Retry, never an endless Sending.
    func testManyTriedCorrectionsDoNotHideANewerOne() async {
        let recorder = Recorder()
        let items = (0..<22).map {
            item(1000 + Int64($0), feedback: "corrected", feedbackText: "Fix \($0)",
                 feedbackAt: date("2026-11-17T08:30:00Z").addingTimeInterval(Double($0)), device: "phone-a")
        }
        let excluded = SinceBox()
        recorder.courierDelivery = .copied
        let vm = model(items, recorder: recorder, unsent: unsentRows(items, recorder: recorder, since: excluded))
        await vm.deliverUnsent()
        XCTAssertEqual(recorder.courierLines.count, 20)
        recorder.courierDelivery = .submitted
        await vm.deliverUnsent()
        XCTAssertEqual(recorder.courierLines.map(\.itemID).suffix(2), [1020, 1021], "the newer ones go")
        XCTAssertEqual(excluded.ids?.count, 20)
        XCTAssertEqual(vm.page?.decided.first?.sendLine, "Not sent — its session cannot take a pasted line")
        XCTAssertEqual(vm.page?.decided.first?.sendFailed, true)
    }

    /// A failed read sends nothing and leaves the cards as they were; the next sweep reads again.
    func testFailedReadSendsNothing() async {
        struct Broken: Error {}
        let recorder = Recorder()
        let vm = model([phoneCorrection], recorder: recorder) { _, _, _ in throw Broken() }
        await vm.deliverUnsent()
        XCTAssertEqual(recorder.calls, [])
        XCTAssertEqual(vm.page?.decided.first?.sendLine, "Sending your correction…")
    }

    /// J1 (fix round 3): 21 corrections their session holds never starve a newer one — the limited read leaves
    /// out every one this run tried, held ones too, and reads the held ones by id — and none of them is told it
    /// "waited over a day".
    func testManyHeldCorrectionsDoNotStarveANewOne() async {
        let recorder = Recorder()
        recorder.courierDelivery = .held
        let items = (0..<22).map {
            item(1000 + Int64($0), feedback: "corrected", feedbackText: "Fix \($0)",
                 feedbackAt: date("2026-11-17T08:30:00Z").addingTimeInterval(Double($0)), device: "phone-a")
        }
        let vm = model(items, recorder: recorder, unsent: unsentRows(items, recorder: recorder))
        await vm.deliverUnsent()
        XCTAssertEqual(recorder.courierLines.count, 20)
        await vm.deliverUnsent()
        XCTAssertEqual(Set(recorder.courierLines.map(\.itemID)), Set(items.map(\.id)), "the two newer ones are tried")
        XCTAssertEqual(recorder.courierLines.count, 42, "the 20 held ones again, and the two new ones")
        XCTAssertEqual(recorder.writes, [], "no held one is told it waited too long")
    }

    /// J2 (fix round 3): the typing grant is read again right before each line, so one revoked after the first
    /// correction went stops the next one from the same phone: Not sent, nothing typed.
    func testAGrantRevokedBetweenTwoLinesStopsTheSecond() async {
        let recorder = Recorder()
        let first = phoneCorrection
        let second = item(1827, feedback: "corrected", feedbackText: "Later.", feedbackAt: date("2026-11-17T08:40:00Z"),
                          device: "phone-a")
        recorder.afterCourier = { recorder.typing = [] }
        let vm = model([first, second], recorder: recorder, unsent: unsentRows([first, second], recorder: recorder))
        await vm.deliverUnsent()
        XCTAssertEqual(recorder.courierLines.map(\.itemID), [1826])
        XCTAssertEqual(recorder.writes, [.correctionSent(1826),
                                         .correctionProblem(1827, "this iPhone may not type into sessions")])
    }

    /// #2811 (P2): after a relaunch, a phone's correction whose failure was stored shows that reason with Retry and
    /// is never the courier's again; the owner's Retry still sends it.
    func testAStoredProblemIsNotSentAgainAfterARelaunch() async {
        let recorder = Recorder()
        let failed = item(feedback: "corrected", feedbackText: "Global.", feedbackAt: date("2026-11-17T08:30:00Z"),
                          device: "phone-a", problem: "this iPhone may not type into sessions")
        let vm = model([failed], recorder: recorder, unsent: unsentRows([failed], recorder: recorder))
        XCTAssertEqual(vm.page?.decided.first?.sendLine, "Not sent — this iPhone may not type into sessions")
        XCTAssertEqual(vm.page?.decided.first?.sendFailed, true)
        await vm.deliverUnsent()
        XCTAssertEqual(recorder.courierLines.count, 0, "not printed again")
        XCTAssertEqual(recorder.writes, [])
        await vm.retrySend(1826)
        XCTAssertEqual(recorder.calls, ["deliver", "write"], "the owner's Retry sends it")
        XCTAssertEqual(recorder.writes, [.correctionSent(1826)])
    }

    /// #2811 (P1): the grant is revoked while the delivery awaits the session's state: it is read again after that
    /// await, so the line is Not sent with the grant's reason, never typed.
    func testAGrantRevokedDuringTheDeliveryTypesNothing() async {
        let recorder = Recorder()
        recorder.duringDelivery = { recorder.typing = [] }
        let vm = model([phoneCorrection], recorder: recorder, unsent: unsentRows([phoneCorrection], recorder: recorder))
        await vm.deliverUnsent()
        XCTAssertEqual(recorder.writes, [.correctionProblem(1826, "this iPhone may not type into sessions")])
        XCTAssertEqual(vm.page?.decided.first?.sendLine, "Not sent — this iPhone may not type into sessions")
    }

    /// #2811 (P1): the grants cannot be read inside the delivery: Not sent, grants unread.
    func testUnreadGrantsDuringTheDeliveryTypeNothing() async {
        let recorder = Recorder()
        recorder.duringDelivery = { recorder.typingFails = true }
        let vm = model([phoneCorrection], recorder: recorder, unsent: unsentRows([phoneCorrection], recorder: recorder))
        await vm.deliverUnsent()
        XCTAssertEqual(recorder.writes, [.correctionProblem(1826, "this Mac could not read the iPhone's permissions")])
        XCTAssertEqual(vm.page?.decided.first?.sendFailed, true)
    }

    /// J3 (fix round 3, PROJ-16's held-line rule): a line held in one run of its session is never typed into the
    /// next run: once the run ended or changed, it is Not sent.
    func testAHeldLineIsNotTypedIntoANewRun() async {
        let recorder = Recorder()
        recorder.courierDelivery = .held
        let vm = model([phoneCorrection], recorder: recorder, unsent: unsentRows([phoneCorrection], recorder: recorder))
        await vm.deliverUnsent()
        XCTAssertEqual(vm.page?.decided.first?.sendLine, "Waiting to go into session 3")
        recorder.run = 2
        recorder.courierDelivery = .submitted
        await vm.deliverUnsent()
        XCTAssertEqual(recorder.courierLines.count, 1, "not typed into the new run")
        XCTAssertEqual(recorder.writes, [.correctionProblem(1826, "its session is not running on this Mac")])
        XCTAssertEqual(vm.page?.decided.first?.sendLine, "Not sent — its session is not running on this Mac")
    }

    /// J5 (fix round 3): a phone's correction this Mac first sees past the window (it was away for a day) is never
    /// typed, and the phone is told why, so it shows Not sent with Retry — once.
    func testACorrectionFirstSeenPastTheWindowGetsItsReason() async {
        let recorder = Recorder()
        let late = item(feedback: "corrected", feedbackText: "Global.", feedbackAt: date("2026-11-15T08:30:00Z"),
                        device: "phone-a")
        let vm = model([late], recorder: recorder, unsent: unsentRows([late], recorder: recorder))
        await vm.deliverUnsent()
        await vm.deliverUnsent()
        XCTAssertEqual(recorder.courierLines.count, 0)
        XCTAssertEqual(recorder.writes, [.correctionProblem(1826, "it waited over a day for this Mac")])
        XCTAssertEqual(vm.page?.decided.first?.sendLine, "Not sent — it waited over a day for this Mac")
    }

    /// P2 (fix round 4): the owner's Retry claims the correction while the courier reads the grants (the window
    /// passed meanwhile, so the card offered Retry): the courier backs off — typed once, by Retry, and Retry's state
    /// is kept.
    func testARetryDuringTheGrantReadIsTypedOnce() async {
        let recorder = Recorder()
        let edge = item(feedback: "corrected", feedbackText: "Global.", feedbackAt: date("2026-11-16T09:00:30Z"),
                        device: "phone-a")
        let vm = model([edge], recorder: recorder, unsent: unsentRows([edge], recorder: recorder))
        recorder.duringGrantRead = { [recorder] in
            recorder.duringGrantRead = nil
            recorder.now = self.date("2026-11-17T09:01:00Z")
            XCTAssertEqual(vm.page?.decided.first?.sendFailed, true, "past the window: Retry is offered")
            await vm.retrySend(1826)
        }
        await vm.deliverUnsent()
        XCTAssertEqual(recorder.calls, ["deliver", "write"], "Retry's line only, the courier typed nothing")
        XCTAssertEqual(recorder.writes, [.correctionSent(1826)], "no reason written over Retry's send")
        XCTAssertEqual(vm.page?.decided.first?.sendLine, "Sent to session 3")
    }

    /// P2 (fix round 4): the window passes while the courier reads the grants: it is not typed, and gets its reason.
    func testTheWindowPassingDuringTheGrantReadTypesNothing() async {
        let recorder = Recorder()
        let edge = item(feedback: "corrected", feedbackText: "Global.", feedbackAt: date("2026-11-16T09:00:30Z"),
                        device: "phone-a")
        let vm = model([edge], recorder: recorder, unsent: unsentRows([edge], recorder: recorder))
        recorder.duringGrantRead = { [recorder] in recorder.now = self.date("2026-11-17T09:01:00Z") }
        await vm.deliverUnsent()
        XCTAssertEqual(recorder.courierLines.count, 0)
        XCTAssertEqual(recorder.writes, [.correctionProblem(1826, "it waited over a day for this Mac")])
    }

    /// P3 (fix round 4): a reason whose write failed is written again on the next sweep, and the correction is
    /// still never typed.
    func testAFailedReasonWriteIsRetriedWithoutDelivering() async {
        let recorder = Recorder()
        recorder.typing = []
        recorder.writeFails = 1
        let vm = model([phoneCorrection], recorder: recorder,
                       unsent: unsentRows([phoneCorrection], recorder: recorder))
        await vm.deliverUnsent()
        XCTAssertEqual(recorder.writes, [], "the first write failed")
        XCTAssertEqual(vm.page?.decided.first?.sendLine, "Not sent — this iPhone may not type into sessions")
        recorder.typing = ["phone-a"]
        await vm.deliverUnsent()
        await vm.deliverUnsent()
        XCTAssertEqual(recorder.writes, [.correctionProblem(1826, "this iPhone may not type into sessions")],
                       "written once more, then not again")
        XCTAssertEqual(recorder.courierLines.count, 0, "the retried reason does not make it deliverable")
        XCTAssertEqual(vm.page?.decided.first?.sendLine, "Not sent — this iPhone may not type into sessions")
    }

    /// Q2 (fix round 5): a reason whose write failed is never written over a correction the owner's Retry then
    /// delivered (the reason's CAS sees only `correction_sent_at`, which a failed mark leaves empty).
    func testARetryThatDeliversDropsTheUnstoredReason() async {
        let recorder = Recorder()
        recorder.typing = []
        recorder.writeFails = 1
        let vm = model([phoneCorrection], recorder: recorder,
                       unsent: unsentRows([phoneCorrection], recorder: recorder))
        await vm.deliverUnsent()
        XCTAssertEqual(recorder.writes, [], "the reason's write failed")
        await vm.retrySend(1826)
        await vm.deliverUnsent()
        XCTAssertEqual(recorder.writes, [.correctionSent(1826)], "no reason written after Retry delivered it")
        XCTAssertEqual(vm.page?.decided.first?.sendLine, "Sent to session 3")
    }
}
