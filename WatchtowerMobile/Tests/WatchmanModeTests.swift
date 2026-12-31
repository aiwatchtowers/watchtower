import ChatWire
import QuartzCore
import SwiftUI
import UIKit
import WatchtowerKit
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// One hub's Watchman mode over a real replica and outbox: the center's model sends through the outbox, and a row's
/// echo comes back to the session it was made for. Records are handed in as the observation would.
@MainActor
private final class WatchmanHub {
    static let sessionID: Int64 = 412
    static let targetID: Int64 = 318

    let store: ReplicaStore
    let outbox: ActionOutbox
    let center: WatchmanSessionCenter
    private var records: [Int64: WatchmanSession] = [:]
    static let agents: [Int64: TerminalSessionState.Agent] = [sessionID: .claudeCode]

    init() throws {
        store = try TestPhone.replica()
        outbox = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: DemoSeed.device.deviceID)
        center = WatchmanSessionCenter(store: store, outbox: outbox, now: { Date() }, sleep: { _ in await untilCancelled() })
    }

    var model: WatchmanSessionViewModel { center.model(sessionID: Self.sessionID) }

    func publish(_ record: WatchmanSession?) throws {
        records[Self.sessionID] = record
        try refresh()
    }

    /// What the observation hands the center after the store changed.
    func refresh() throws {
        center.receive(.init(records: records, agents: Self.agents, rows: try store.pendingActions()))
    }

    func row(_ kind: ActionKind) throws -> PendingAction? {
        try store.pendingActions().first { $0.action.kind == kind }
    }

    /// The tower's refusal of a row, with its own sentence.
    func refuse(_ row: PendingAction, reason: ActionReason?, message: String, code: String? = nil) async throws {
        var echo = row.action
        echo.status = .failed
        echo.reason = reason
        echo.errorMessage = message
        echo.result = code.map { ["code": .string($0)] }
        _ = try await outbox.applyEcho(echo)
        try refresh()
    }

    static func record(
        armed: Bool = false,
        goal: Bool = false,
        reachedAt: Date? = nil,
        merging: WatchmanSession.Merging = .stored(.umbrella),
        reviews: [WatchmanReviewer?]? = nil,
        items: [WatchmanProgress.Item] = [],
        decisions: [WatchmanSession.Decision] = []
    ) -> WatchmanSession {
        WatchmanSession(
            sessionID: sessionID, targetID: targetID, armed: armed, since: armed ? Date() : nil,
            goal: goal ? .init(targetID: targetID, text: "Export settings", revision: 1, reachedAt: reachedAt,
                               criteria: [.init(id: 7, text: "Tests pass", verdict: .open)], decisions: decisions) : nil,
            merging: merging, reviews: reviews.map(Self.reviews),
            progress: armed ? WatchmanProgress(met: 0, total: 1, merged: 0, tasks: items.count, items: items) : nil)
    }
}

extension WatchmanHub {
    /// Who approves on the project: a nil one is unset, shown pre-filled Me, Me, Watchman.
    static func reviews(_ stored: [WatchmanReviewer?]) -> WatchmanReviews {
        let preFill: [WatchmanReviewer] = [.me, .me, .watchman]
        func review(_ index: Int) -> WatchmanReview {
            WatchmanReview(value: stored[index] ?? .watchman, isProjectValue: stored[index] != nil, preFill: preFill[index])
        }
        return WatchmanReviews(design: review(0), spec: review(1), plan: review(2), hint: "As last saved")
    }
}

/// The hand-over sheet's button (watchman-mode mockup 6).
@MainActor
final class WatchmanSheetTests: XCTestCase {
    func testHandOverDisabledUntilGoalAndCriterion() throws {
        let hub = try WatchmanHub()
        try hub.publish(WatchmanHub.record())
        hub.model.openHandOver(targetText: "")
        let form = try XCTUnwrap(hub.model.form)
        XCTAssertEqual(form.purpose, .handOver)
        XCTAssertFalse(form.canSubmit, "an empty sheet")
        form.goal = "Export settings"
        XCTAssertFalse(form.canSubmit, "a goal without a criterion")
        form.criteria = [.init(text: "  ")]
        XCTAssertFalse(form.canSubmit, "a blank criterion is none")
        form.criteria = [.init(text: "Tests pass")]
        XCTAssertTrue(form.canSubmit)
        form.goal = " "
        XCTAssertFalse(form.canSubmit, "a criterion without a goal")
    }

    /// Unset: the picker shows, no pick means no Hand over, and the pick goes out with the hand-over.
    func testUnsetMergingAsksAndSendsThePick() async throws {
        let hub = try WatchmanHub()
        try hub.publish(WatchmanHub.record(merging: .notSet))
        let form = try filled(hub)
        XCTAssertTrue(form.asksMerging)
        XCTAssertFalse(form.canSubmit, "nobody chose who merges")
        form.mergePick = .umbrella
        XCTAssertTrue(form.canSubmit)
        hub.model.submit()
        try await pollBounded({ (try? hub.row(.watchmanHandOver)) != nil }, "the hand-over queued")
        let row = try XCTUnwrap(try hub.row(.watchmanHandOver))
        XCTAssertEqual(row.entityRecordName, "terminal_session-412")
        XCTAssertEqual(try WatchmanHandOverParams(wireParams: row.action.params).autoMerge, "umbrella")
    }

    /// Stored: read-only, nothing sent for it.
    func testStoredMergingIsReadOnlyAndNotSent() async throws {
        let hub = try WatchmanHub()
        try hub.publish(WatchmanHub.record(merging: .stored(.all)))
        let form = try filled(hub)
        XCTAssertFalse(form.asksMerging)
        XCTAssertNotNil(form.mergingLine)
        hub.model.submit()
        try await pollBounded({ (try? hub.row(.watchmanHandOver)) != nil }, "the hand-over queued")
        XCTAssertNil(try WatchmanHandOverParams(wireParams: XCTUnwrap(try hub.row(.watchmanHandOver)).action.params).autoMerge)
    }

    /// No merging state (an older Mac, an unreadable setting): no Hand over, the reason in one line.
    func testUnknownMergingOffersNoHandOver() throws {
        let hub = try WatchmanHub()
        try hub.publish(WatchmanHub.record(merging: .unknown))
        let form = try filled(hub)
        XCTAssertFalse(form.offersSubmit)
        XCTAssertFalse(form.canSubmit)
        XCTAssertEqual(form.mergingLine, WatchmanText.mergingUnknown)
        hub.model.submit()
        XCTAssertNil(try hub.row(.watchmanHandOver), "nothing goes out")
    }

    /// Who approves (watchman-checkpoints mockup 5): only the unset ones are asked, pre-filled, and only they go out.
    func testUnsetReviewsAskAndSendThePicks() async throws {
        let hub = try WatchmanHub()
        try hub.publish(WatchmanHub.record(reviews: [nil, .me, nil]))
        let form = try filled(hub)
        XCTAssertEqual(form.reviewRows, [.design, .plan])
        XCTAssertNil(form.approvalsLine)
        XCTAssertTrue(form.canSubmit, "the pre-fill is a choice")
        form.pickReview(.design, .watchman)
        hub.model.submit()
        try await pollBounded({ (try? hub.row(.watchmanHandOver)) != nil }, "the hand-over queued")
        let params = try WatchmanHandOverParams(wireParams: XCTUnwrap(try hub.row(.watchmanHandOver)).action.params)
        XCTAssertEqual(params.reviews?.byDoc, [.design: .watchman, .plan: .watchman])
    }

    /// All three stored: one read-only line, nothing sent for them.
    func testStoredReviewsAreOneLineAndNotSent() async throws {
        let hub = try WatchmanHub()
        try hub.publish(WatchmanHub.record(reviews: [.me, .me, .watchman]))
        let form = try filled(hub)
        XCTAssertEqual(form.reviewRows, [])
        XCTAssertEqual(form.approvalsLine, "Approvals on this project: design and spec are yours; Watchman approves plans.")
        hub.model.submit()
        try await pollBounded({ (try? hub.row(.watchmanHandOver)) != nil }, "the hand-over queued")
        XCTAssertNil(try WatchmanHandOverParams(wireParams: XCTUnwrap(try hub.row(.watchmanHandOver)).action.params).reviews)
    }

    /// `reviews_unset` from the hub: its sentence in the sheet, the typed goal kept, Hand over back after Reload
    /// takes the record's choices.
    func testReviewsRefusalWaitsForReloadAndKeepsTheGoal() async throws {
        let hub = try WatchmanHub()
        try hub.publish(WatchmanHub.record())
        let form = try filled(hub)
        hub.model.submit()
        try await pollBounded({ (try? hub.row(.watchmanHandOver)) != nil }, "the hand-over queued")
        try await hub.refuse(XCTUnwrap(try hub.row(.watchmanHandOver)), reason: .conflict, message: "unset", code: "reviews_unset")
        XCTAssertEqual(form.problem, WatchmanText.reviewsToChoose)
        XCTAssertEqual(form.goal, "Export settings")
        XCTAssertFalse(form.canSubmit)
        try hub.publish(WatchmanHub.record(reviews: [nil, nil, nil]))
        XCTAssertEqual(form.reviewRows, [.design, .spec, .plan])
        XCTAssertFalse(form.canSubmit, "a record alone does not lift it")
        XCTAssertTrue(hub.model.canReload)
        hub.model.reload()
        XCTAssertTrue(form.canSubmit)
        XCTAssertEqual(form.goal, "Export settings")
    }

    private func filled(_ hub: WatchmanHub) throws -> WatchmanGoalForm {
        hub.model.openHandOver(targetText: "")
        let form = try XCTUnwrap(hub.model.form)
        form.goal = "Export settings"
        form.criteria = [.init(text: "Tests pass")]
        return form
    }
}

/// A refusal of the hand-over shows the hub's own sentence: in the sheet while it is open, over the screen after.
@MainActor
final class HandOverSheetTests: XCTestCase {
    private static let refusal = "This phone is not allowed to hand sessions to Watchman. Allow it in Settings on your Mac."

    func testNotPermittedShowsReason() async throws {
        let hub = try WatchmanHub()
        try hub.publish(WatchmanHub.record())
        hub.model.openHandOver(targetText: "")
        let form = try XCTUnwrap(hub.model.form)
        form.goal = "Export settings"
        form.criteria = [.init(text: "Tests pass")]
        hub.model.submit()
        try await pollBounded({ (try? hub.row(.watchmanHandOver)) != nil }, "the hand-over queued")
        let row = try XCTUnwrap(try hub.row(.watchmanHandOver))
        // not_permitted is newer than this build's reasons: the sentence is what counts.
        try await hub.refuse(row, reason: nil, message: Self.refusal)
        try await pollBounded({ hub.model.form?.problem != nil }, "the refusal in the sheet")
        XCTAssertEqual(hub.model.form?.problem, Self.refusal)
        XCTAssertEqual(hub.model.form?.goal, "Export settings", "the typed goal is kept")
        XCTAssertNil(hub.model.problem, "said once, in the sheet")
    }

    /// Refused after the sheet closed: the reason shows over the session until Dismiss, which clears the row.
    func testRefusedAfterTheSheetClosedShowsOverTheScreen() async throws {
        let hub = try WatchmanHub()
        try hub.publish(WatchmanHub.record())
        hub.model.openHandOver(targetText: "")
        let form = try XCTUnwrap(hub.model.form)
        form.goal = "Export settings"
        form.criteria = [.init(text: "Tests pass")]
        hub.model.submit()
        try await pollBounded({ (try? hub.row(.watchmanHandOver)) != nil }, "the hand-over queued")
        try hub.refresh()
        XCTAssertEqual(hub.model.waitingText, WatchmanText.sentWaits, "the Mac is asleep: the change waits for it")
        hub.model.closeForm()
        let row = try XCTUnwrap(try hub.row(.watchmanHandOver))
        try await hub.refuse(row, reason: .deviceNotAllowed, message: Self.refusal)
        try await pollBounded({ hub.model.problem != nil }, "the refusal over the screen")
        XCTAssertEqual(hub.model.problem, Self.refusal)
        hub.model.dismissProblem()
        XCTAssertNil(hub.model.problem)
        try await pollBounded({ (try? hub.row(.watchmanHandOver)) == nil }, "the row dismissed")
    }

    /// The app restarted with a hand-over in flight: a new center over the same store shows it on its way.
    func testARestartKeepsTheHandOverOnItsWay() async throws {
        let hub = try WatchmanHub()
        try hub.publish(WatchmanHub.record())
        hub.model.openHandOver(targetText: "")
        let form = try XCTUnwrap(hub.model.form)
        form.goal = "Export settings"
        form.criteria = [.init(text: "Tests pass")]
        hub.model.submit()
        try await pollBounded({ (try? hub.row(.watchmanHandOver)) != nil }, "the hand-over queued")
        let restarted = WatchmanSessionCenter(store: hub.store, outbox: hub.outbox, now: { Date() }, sleep: { _ in await untilCancelled() })
        restarted.receive(.init(
            records: [WatchmanHub.sessionID: WatchmanHub.record()], agents: WatchmanHub.agents, rows: try hub.store.pendingActions()))
        let model = restarted.model(sessionID: WatchmanHub.sessionID)
        XCTAssertEqual(model.waitingText, WatchmanText.sentWaits)
        XCTAssertFalse(model.canHandOver, "no second hand-over while one is on its way")
    }
}

/// The session screen's choices: the workchat or the Watchman chat, the ⋯ entry, the drill-ins and the summaries.
@MainActor
final class WatchmanSessionScreenTests: XCTestCase {
    /// An older Mac publishes no record: the workchat, no shield button, no hand-over entry.
    func testAnOlderMacKeepsTheWorkchatWithoutAnEntry() throws {
        let hub = try WatchmanHub()
        try hub.publish(nil)
        XCTAssertEqual(hub.model.screen, .workchat)
        XCTAssertFalse(hub.model.showsWatchmanButton)
        XCTAssertFalse(hub.model.canHandOver, "the ⋯ menu gets no Hand to Watchman")
    }

    func testTheTowerOffersTheHandOverForAnUnarmedSession() throws {
        let hub = try WatchmanHub()
        try hub.publish(WatchmanHub.record())
        XCTAssertTrue(hub.model.canHandOver)
        XCTAssertFalse(hub.model.showsWatchmanButton)
    }

    /// The agent comes from the replica's `terminal_session` record; without one the hand-over is not offered.
    func testTheReplicasAgentDecidesTheOffer() async throws {
        let transport = InMemoryCloudTransport()
        let store = try makePoolStore(.demo)
        try await DemoSeed.load(into: TestPhone.hub(over: transport, .demo), now: Date())
        _ = try await ReplicaHydrator(transport: transport, store: store).hydrateOnce()
        let state = try await store.reader.read { db in try WatchmanSessionCenter.read(store: store, from: db) }
        XCTAssertEqual(state.agents[11], .claudeCode)

        let hub = try WatchmanHub()
        let records = [WatchmanHub.sessionID: WatchmanHub.record()]
        hub.center.receive(.init(records: records))
        XCTAssertFalse(hub.model.canHandOver, "no terminal_session record")
        hub.center.receive(.init(records: records, agents: [WatchmanHub.sessionID: .init(rawValue: "newer")]))
        XCTAssertFalse(hub.model.canHandOver, "a newer Mac's agent")
        hub.center.receive(.init(records: records, agents: WatchmanHub.agents))
        XCTAssertTrue(hub.model.canHandOver)
    }

    func testAnArmedSessionWithAGoalOpensTheWatchmanChat() throws {
        let hub = try WatchmanHub()
        try hub.publish(WatchmanHub.record(armed: true, goal: true))
        XCTAssertEqual(hub.model.screen, .watchman)
        XCTAssertTrue(hub.model.showsWatchmanButton)
        XCTAssertTrue(hub.model.canTakeBack)
    }

    /// Armed without a goal: the workchat with the shield menu's "Goal and criteria…", which never hands over again.
    func testAnArmedSessionWithoutAGoalStaysInTheWorkchat() throws {
        let hub = try WatchmanHub()
        try hub.publish(WatchmanHub.record(armed: true))
        XCTAssertEqual(hub.model.screen, .workchat)
        XCTAssertTrue(hub.model.showsWatchmanButton)
        XCTAssertTrue(hub.model.canEditGoal)
        hub.model.openGoal(targetText: "")
        XCTAssertEqual(hub.model.form?.purpose, .goalOfArmed)
    }

    /// Taken back elsewhere while a task's drill-in is open: the item is gone, so the drill-in says so.
    func testTakenBackElsewhereEmptiesAnOpenDrillIn() throws {
        let hub = try WatchmanHub()
        let item = WatchmanProgress.Item(targetID: 501, title: "Atomic apply", stage: .review, sessionID: 415)
        try hub.publish(WatchmanHub.record(armed: true, goal: true, items: [item]))
        XCTAssertEqual(hub.model.item(501)?.title, "Atomic apply")
        XCTAssertEqual(hub.model.criterion(7)?.number, 1)
        try hub.publish(WatchmanHub.record(goal: true))
        XCTAssertEqual(hub.model.screen, .workchat, "back to the workchat")
        XCTAssertNil(hub.model.item(501), "the task drill-in shows its gone state")
    }

    /// Goal reached: the card over the workchat, Watchman's chat gone.
    func testAReachedGoalShowsItsCardOverTheWorkchat() throws {
        let hub = try WatchmanHub()
        try hub.publish(WatchmanHub.record(goal: true, reachedAt: Date()))
        XCTAssertEqual(hub.model.screen, .workchat)
        XCTAssertNotNil(hub.model.reachedGoal)
        XCTAssertTrue(WatchmanPhoneText.reached(try XCTUnwrap(hub.model.reachedGoal), progress: nil).hasPrefix("0 of 1 criteria"))
    }

    func testEmptyNowSaysNothingRuns() {
        let item = WatchmanProgress.Item(targetID: 501, title: "Atomic apply", stage: .code, now: "")
        XCTAssertTrue(item.now.isEmpty)
        XCTAssertEqual(WatchmanPhoneText.stage(item), "coding")
        XCTAssertEqual(WatchmanPhoneText.stage(.init(targetID: 502, title: "Menu", stage: .merged, blocked: true)), "merged")
        XCTAssertEqual(WatchmanPhoneText.nothingNow, "Nothing running")
    }

    /// A journal the tower did not send (an older tower, or a failed read) says so; an empty one is "nothing yet today"
    /// (the rows' own line), and neither falls back to the goal's shared timeline.
    func testAJournalTheTowerDidNotSendSaysUnavailable() throws {
        let hub = try WatchmanHub()
        try hub.publish(WatchmanHub.record(armed: true, goal: true))
        let record = try XCTUnwrap(hub.model.record)
        XCTAssertNil(record.journal)
        XCTAssertEqual(WatchmanJournalView.unavailableLine(record.journal), "Journal unavailable")
        XCTAssertNil(WatchmanJournalView.unavailableLine([]), "read and empty: the rows say \(WatchmanPhoneText.noEvents)")
    }

    func testEventRefsOpenTheirDetail() {
        XCTAssertEqual(WatchmanEventRows.route("criterion:7"), .criterion(7))
        XCTAssertEqual(WatchmanEventRows.route("target:501"), .item(501), "a task's line opens the task")
        XCTAssertNil(WatchmanEventRows.route("item:501"), "a decision the record does not list opens nothing")
        XCTAssertEqual(WatchmanEventRows.route("item:501", decisions: [501]), .decision(501), "a listed decision opens its detail")
        XCTAssertNil(WatchmanEventRows.route("item:502", decisions: [501]))
        XCTAssertNil(WatchmanEventRows.route("target:x"))
        XCTAssertNil(WatchmanEventRows.route(""))
    }

    /// The chat is started for the session's target: once the session moves to another, a new chat starts there;
    /// the same target, or a record gone for a moment, keeps the chat there is.
    func testTheWatchmanChatFollowsTheSessionsTarget() {
        typealias Key = WatchmanChatView.ChatKey
        let record = WatchmanHub.record(armed: true, goal: true)
        let first = WatchmanChatView.newChatKey(current: nil, record: record)
        XCTAssertEqual(first, Key(sessionID: record.sessionID, targetID: record.targetID))
        XCTAssertNil(WatchmanChatView.newChatKey(current: first, record: record))
        XCTAssertNil(WatchmanChatView.newChatKey(current: first, record: nil))
        let moved = WatchmanSession(
            sessionID: record.sessionID, targetID: 900, armed: true, since: record.since, goal: nil,
            merging: record.merging, progress: record.progress)
        XCTAssertEqual(WatchmanChatView.newChatKey(current: first, record: moved), Key(sessionID: record.sessionID, targetID: 900))
        // Covered by an armed ancestor, the screen shows that goal: the chat is the ancestor's, as the hub takes it.
        let inherited = WatchmanSession(
            sessionID: record.sessionID, targetID: 900, armed: true, since: record.since,
            goal: .init(targetID: 77, text: "Ship the release", revision: 1, criteria: []),
            merging: record.merging, progress: record.progress)
        XCTAssertEqual(WatchmanChatView.newChatKey(current: first, record: inherited), Key(sessionID: record.sessionID, targetID: 77))
    }

    /// A new key swaps the pane: the old chat leaves the screen and the new one is on it, so it follows the gate and
    /// starts (`watchman_chat_start` for the new target).
    func testANewChatKeySwapsThePane() async throws {
        let recorder = RecordingChatSender()
        let sleeper = TickSleeper()
        defer { sleeper.cancelAll() }
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let device = "phone-1"
        let first = center.watchmanChat(sessionID: 412, targetID: 318, deviceID: device)
        let second = center.watchmanChat(sessionID: 412, targetID: 77, deviceID: device)
        let shown = PaneSwap(chat: first, key: .init(sessionID: 412, targetID: 318))
        let inbox = InboxCenter(transport: FakeInboxHub().transport)
        let shot = InboxTuneShot(
            gate: ChatFixture.inputs(grant: ChatFixture.grant(chat: true, device: device)),
            inbox: InboxInputs(capability: "on", hubName: "Acme Mac", grants: .all, now: Date()))
        let scene = try XCTUnwrap(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        defer { window.isHidden = true }
        // The pane reads the app's environment; the shot inputs keep it off the live hub.
        let env = AppEnvironment(backend: .inMemoryDemo, defaults: try XCTUnwrap(UserDefaults(suiteName: "pane-swap-\(UUID())")))
        window.rootViewController = UIHostingController(
            rootView: PaneSwapView(swap: shown, chats: center, inbox: inbox, shot: shot).environment(env))
        window.makeKeyAndVisible()
        func turn(until: () -> Bool) -> Bool {
            for _ in 0..<20 where !until() {
                CATransaction.flush()
                RunLoop.main.run(mode: .default, before: .distantPast)
            }
            return until()
        }
        XCTAssertTrue(turn { first.visible }, "the first chat is on screen")
        shown.chat = second
        shown.key = .init(sessionID: 412, targetID: 77)
        XCTAssertTrue(turn { second.visible && !first.visible }, "first \(first.visible), second \(second.visible)")
        try await pollBounded({
            recorder.sent.contains {
                $0.kind == .watchmanChatStart && (try? WatchmanChatStartParams(wireParams: $0.params).targetID) == 77
            }
        }, "watchman_chat_start for the new target")
    }

    func testTheWatchmanChatOpensForTheSession() async throws {
        let recorder = RecordingChatSender()
        let sleeper = TickSleeper()
        defer { sleeper.cancelAll() }
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let session = center.watchmanChat(sessionID: 412, targetID: 318, deviceID: "PHONE-0000-4000-8000-000000000001")
        session.setVisible(true)
        defer { session.setVisible(false) }
        let grant = ChatFixture.grant(chat: true, device: "PHONE-0000-4000-8000-000000000001")
        session.follow(ChatFixture.inputs(heartbeat: nil, grant: grant, mac: .online))
        XCTAssertEqual(session.fieldConfig.placeholder, WatchmanPhoneText.placeholder)
        try await pollBounded({ recorder.sent.contains { $0.kind == .watchmanChatStart } }, "watchman_chat_start sent")
        let start = try XCTUnwrap(recorder.sent.first { $0.kind == .watchmanChatStart })
        XCTAssertEqual(start.entity, "terminal_session-412")
        XCTAssertEqual(try WatchmanChatStartParams(wireParams: start.params).targetID, 318)
        XCTAssertTrue(try recorder.params(TuneStartParams.self).isEmpty, "never Tune's own start")
    }
}

/// The chat the pane swap test shows, changed by the test.
@MainActor @Observable
private final class PaneSwap {
    var chat: InboxTuneSession
    var key: WatchmanChatView.ChatKey

    init(chat: InboxTuneSession, key: WatchmanChatView.ChatKey) {
        self.chat = chat
        self.key = key
    }
}

private struct PaneSwapView: View {
    let swap: PaneSwap
    let chats: ChatsCenter
    let inbox: InboxCenter
    let shot: InboxTuneShot

    var body: some View {
        WatchmanChatView.pane(swap.chat, key: swap.key, chats: chats, inbox: inbox, shot: shot) { EmptyView() }
    }
}

/// OK / Correct… on Watchman's decisions from the phone (task 10b): the center's feedback model sends through the real
/// outbox, the tower's answer comes back on the row, and a restart keeps a judgement on its way.
@MainActor
final class WatchmanFeedbackPhoneTests: XCTestCase {
    private static let decision = WatchmanSession.Decision(
        itemID: 12, messageID: 9001, sessionID: WatchmanHub.sessionID, question: "Keep the v1 reader?", choice: "Keep it")

    private func hubWithADecision(_ decision: WatchmanSession.Decision = decision) throws -> WatchmanHub {
        let hub = try WatchmanHub()
        try hub.publish(WatchmanHub.record(armed: true, goal: true, decisions: [decision]))
        return hub
    }

    /// OK queues one watchman_feedback row for the decision's Watchman item and shows it waiting for the Mac.
    func testOKQueuesTheJudgementAndWaits() async throws {
        let hub = try hubWithADecision()
        let feedback = hub.center.feedback
        XCTAssertTrue(feedback.canJudge(Self.decision))
        feedback.approve(Self.decision)
        try await pollBounded({ (try? hub.row(.watchmanFeedback)) != nil }, "the judgement queued")
        let row = try XCTUnwrap(try hub.row(.watchmanFeedback))
        XCTAssertEqual(row.action.entityID, "12")
        XCTAssertEqual(row.action.params["verdict"], .string("ok"))
        try hub.refresh()
        XCTAssertEqual(feedback.state(of: 12), .waits(.ok, ""))
        XCTAssertFalse(feedback.canJudge(Self.decision), "no second judgement while one is on its way")
    }

    /// Judged on the Mac first: the tower refuses with its sentence, shown under the decision until Dismiss.
    func testJudgedElsewhereShowsTheTowersSentenceUntilDismiss() async throws {
        let hub = try hubWithADecision()
        let feedback = hub.center.feedback
        feedback.correct(Self.decision, text: "  Drop the v1 reader  ")
        try await pollBounded({ (try? hub.row(.watchmanFeedback)) != nil }, "the correction queued")
        let row = try XCTUnwrap(try hub.row(.watchmanFeedback))
        XCTAssertEqual(row.action.params["text"], .string("Drop the v1 reader"))
        try await hub.refuse(row, reason: nil, message: "You already judged this decision", code: "judged")
        try await pollBounded({ if case .failed? = feedback.state(of: 12) { true } else { false } }, "the refusal arrived")
        XCTAssertEqual(feedback.state(of: 12), .failed("You already judged this decision"))
        feedback.dismissProblem(12)
        XCTAssertNil(feedback.state(of: 12))
        try await pollBounded({ (try? hub.row(.watchmanFeedback)) == nil }, "the row dismissed")
    }

    /// The app restarted with a judgement in flight: a new center over the same store shows it waiting.
    func testARestartKeepsTheJudgementOnItsWay() async throws {
        let hub = try hubWithADecision()
        hub.center.feedback.approve(Self.decision)
        try await pollBounded({ (try? hub.row(.watchmanFeedback)) != nil }, "the judgement queued")
        let restarted = WatchmanSessionCenter(store: hub.store, outbox: hub.outbox, now: { Date() }, sleep: { _ in await untilCancelled() })
        let record = WatchmanHub.record(armed: true, goal: true, decisions: [Self.decision])
        restarted.receive(.init(records: [WatchmanHub.sessionID: record], rows: try hub.store.pendingActions()))
        XCTAssertEqual(restarted.feedback.state(of: 12), .waits(.ok, ""))
        XCTAssertFalse(restarted.feedback.canJudge(Self.decision))
    }

    /// A judged decision shows the judgement the record has and no buttons; a hand-over row is not the model's.
    func testAJudgedDecisionShowsItsJudgement() throws {
        let judged = WatchmanSession.Decision(
            itemID: 12, messageID: 9001, feedback: "corrected", feedbackText: "Drop it")
        let hub = try hubWithADecision(judged)
        let feedback = hub.center.feedback
        XCTAssertFalse(feedback.canJudge(judged))
        let shown = try XCTUnwrap(feedback.judgement(of: judged))
        XCTAssertEqual(WatchmanPhoneText.judgement(verdict: shown.verdict, text: shown.text), "You corrected: Drop it")
        XCTAssertEqual(WatchmanPhoneText.judgement(verdict: "ok", text: ""), "You said OK")
    }

    /// A correction the tower stored says whether it reached the session; nothing calls it lost while the Mac has
    /// yet to send it (F1 of #2732). An OK has no such line.
    func testACorrectionSaysWhetherItReachedTheSession() {
        let unsent = WatchmanSession.Decision(itemID: 12, messageID: 9001, feedback: "corrected", feedbackText: "Drop it")
        let sent = WatchmanSession.Decision(itemID: 12, messageID: 9001, feedback: "corrected", feedbackText: "Drop it",
                                            correctionSentAt: Date(timeIntervalSince1970: 1_765_000_300))
        XCTAssertEqual(WatchmanPhoneText.correctionDelivery(unsent, verdict: "corrected"),
                       "Saved. Your tower sends it to the session when it can.", "neutral: an older Mac never reports")
        let refused = WatchmanSession.Decision(itemID: 12, messageID: 9001, feedback: "corrected", feedbackText: "Drop it",
                                               correctionProblem: "this iPhone may not type into sessions")
        XCTAssertEqual(WatchmanPhoneText.correctionDelivery(refused, verdict: "corrected"),
                       "Not sent — this iPhone may not type into sessions. Retry it in the journal on your tower.")
        XCTAssertEqual(WatchmanPhoneText.correctionDelivery(sent, verdict: "corrected"), "Sent to the session")
        let unconfirmed = WatchmanSession.Decision(itemID: 12, messageID: 9001, feedback: "corrected",
                                                   feedbackText: "Drop it", correctionUnconfirmed: true)
        XCTAssertEqual(WatchmanPhoneText.correctionDelivery(unconfirmed, verdict: "corrected"),
                       "The session did not confirm it: it may have been sent. Look at its terminal on your tower.",
                       "no second send is offered (#3033)")
        XCTAssertNil(WatchmanPhoneText.correctionDelivery(unsent, verdict: "ok"))
    }

    /// A refusal whose decision left the record (pushed out by newer lines) stays on the session screen until
    /// Dismiss, which dismisses its row (F7 of #2732).
    func testARefusalWhoseDecisionLeftTheRecordStaysUntilDismiss() async throws {
        let hub = try hubWithADecision()
        let feedback = hub.center.feedback
        feedback.correct(Self.decision, text: "Drop the v1 reader")
        try await pollBounded({ (try? hub.row(.watchmanFeedback)) != nil }, "the correction queued")
        let row = try XCTUnwrap(try hub.row(.watchmanFeedback))
        try hub.publish(WatchmanHub.record(armed: true, goal: true, decisions: []))
        try await hub.refuse(row, reason: nil, message: "Your tower could not save your judgement — try again", code: nil)
        try await pollBounded({ !feedback.strayProblems(in: WatchmanHub.sessionID).isEmpty }, "the refusal arrived")
        XCTAssertEqual(
            feedback.strayProblems(in: WatchmanHub.sessionID), [.init(itemID: 12, text: "Your tower could not save your judgement — try again")])
        feedback.dismissProblem(12)
        XCTAssertEqual(feedback.strayProblems(in: WatchmanHub.sessionID), [])
        try await pollBounded({ (try? hub.row(.watchmanFeedback)) == nil }, "the row dismissed")
    }

    /// A judgement refused after a Take back (the record drops the goal, so the screen is the workchat again) still
    /// shows over the session's screen, read from the feedback model's stored refusal, until Dismiss (#2811).
    func testARefusalStaysOverTheWorkchatAfterATakeBack() async throws {
        let hub = try hubWithADecision()
        let feedback = hub.center.feedback
        feedback.correct(Self.decision, text: "Drop the v1 reader")
        try await pollBounded({ (try? hub.row(.watchmanFeedback)) != nil }, "the correction queued")
        let row = try XCTUnwrap(try hub.row(.watchmanFeedback))
        try hub.publish(WatchmanHub.record(armed: false))
        XCTAssertEqual(hub.model.screen, .workchat)
        try await hub.refuse(row, reason: nil, message: "Your tower could not save your judgement — try again", code: nil)
        try await pollBounded({ !feedback.strayProblems(in: WatchmanHub.sessionID).isEmpty }, "the refusal arrived")
        let refusal = WatchmanFeedbackModel.StrayProblem(itemID: 12, text: "Your tower could not save your judgement — try again")
        XCTAssertEqual(WatchmanLines.lines(model: hub.model, feedback: feedback), [.refusal(refusal)])
        // Handed over again: the Watchman chat's lines carry it too, once.
        try hub.publish(WatchmanHub.record(armed: true, goal: true, decisions: []))
        XCTAssertEqual(hub.model.screen, .watchman)
        XCTAssertEqual(WatchmanLines.lines(model: hub.model, feedback: feedback), [.refusal(refusal)])
        feedback.dismissProblem(12)
        XCTAssertEqual(WatchmanLines.lines(model: hub.model, feedback: feedback), [])
    }

    /// A stray refusal is drawn over its own session only: another session's screen stays clear (#2811).
    func testARefusalStaysOffAnotherSessionsScreen() async throws {
        let hub = try hubWithADecision()
        let feedback = hub.center.feedback
        feedback.correct(Self.decision, text: "Drop the v1 reader")
        try await pollBounded({ (try? hub.row(.watchmanFeedback)) != nil }, "the correction queued")
        let row = try XCTUnwrap(try hub.row(.watchmanFeedback))
        try hub.publish(WatchmanHub.record(armed: false))
        try await hub.refuse(row, reason: nil, message: "Your tower could not save your judgement — try again", code: nil)
        try await pollBounded({ !feedback.strayProblems(in: WatchmanHub.sessionID).isEmpty }, "the refusal arrived")
        let other = hub.center.model(sessionID: WatchmanHub.sessionID + 1)
        XCTAssertEqual(WatchmanLines.lines(model: other, feedback: feedback), [])
    }

    /// The chat draws OK / Correct… under the decision's line only.
    func testTheChatAccessoryFollowsTheDecisionsLine() throws {
        let hub = try hubWithADecision()
        let accessory = WatchmanJudgeRow.accessory(record: hub.model.record, feedback: hub.center.feedback)
        XCTAssertNotNil(accessory(9001))
        XCTAssertNil(accessory(9002), "another line of the chat")
        XCTAssertNil(WatchmanJudgeRow.accessory(record: nil, feedback: hub.center.feedback)(9001), "no record: nothing")
    }

    /// The mockup's screen B: OK / Correct… come right after a decision's text, with no Copy or "Ask about this" line
    /// between (they are on a long press), and the composer keeps one button named Send.
    func testADecisionHasOnlyItsButtonsUnderIt() async throws {
        let root = try await WorkbenchHostedDemo.root(self)
        let hub = try hubWithADecision()
        let sleeper = TickSleeper()
        defer { sleeper.cancelAll() }
        let chats = ChatFixture.center(RecordingChatSender(), sleeper: sleeper)
        var snapshot = ChatsSnapshot()
        let line = "Kept the old reader."
        snapshot.tuneFeeds[4] = TuneFeed(
            feed: ChatFeed(conversation: .init(id: 4, title: "Watchman"), messages: [
                .init(id: 9001, role: "assistant", text: line, createdAt: Date())
            ]), running: false, stoppable: false, turnID: nil, startedBy: nil, proposals: [], notice: nil, more: false)
        chats.apply(snapshot)
        let chat = chats.watchmanChat(sessionID: WatchmanHub.sessionID, targetID: 318, deviceID: "phone")
        chat.conversation.adopt(4)
        let shot = InboxTuneShot(
            gate: ChatFixture.inputs(grant: ChatFixture.grant(chat: true, device: "phone")),
            inbox: InboxInputs(capability: "on", hubName: "Acme Mac", grants: .all, now: Date()))
        HostedStack.setAccessibilityAutomation(true)
        defer { HostedStack.setAccessibilityAutomation(false) }
        let host = HostedStack(WatchmanChatView.pane(
            chat, key: .init(sessionID: WatchmanHub.sessionID, targetID: 318), chats: chats,
            inbox: InboxCenter(transport: FakeInboxHub().transport), shot: shot,
            messageFrame: WatchmanMessage.frame(record: hub.model.record, feedback: hub.center.feedback)
        ) { EmptyView() }, env: root.env, linking: root.linking)
        defer { host.close() }
        var labels: [String] = []
        try await host.settle {
            labels = HostedStack.accessibilityLabels(in: host.window)
            return labels.contains(line) && labels.contains("Correct…") && labels.contains("Send")
        }
        let text = try XCTUnwrap(labels.firstIndex(of: line))
        XCTAssertEqual(labels[(text + 1)...].prefix(2), ["OK", "Correct…"])
        XCTAssertFalse(labels.contains("Copy"), "\(labels)")
        XCTAssertFalse(labels.contains("Ask about this"), "\(labels)")
        XCTAssertEqual(labels.filter { $0 == "Send" }.count, 1)
        XCTAssertEqual(HostedStack.accessibilityActions(in: host.window, labelled: line), [["Ask about this", "Copy"]])
        XCTAssertFalse(labels.contains(WatchmanPhoneText.watchmanAccessibility), "the shield is not read beside the name: \(labels)")
    }

    /// Serves lists the goal's criteria the task's ids name, in the goal's order; an id the goal lost is left out.
    func testServesFollowsTheGoalsCriteria() {
        let criteria: [WatchmanSession.Criterion] = [
            .init(id: 1, text: "One", verdict: .met), .init(id: 2, text: "Two", verdict: .notMet), .init(id: 3, text: "Three", verdict: .open)
        ]
        let item = WatchmanProgress.Item(targetID: 5, title: "Task", stage: .review, serves: [3, 1, 99])
        XCTAssertEqual(WatchmanTaskView.serves(item, criteria: criteria).map(\.id), [1, 3])
    }

    /// Changes says what is stored: the PR or the branch, the diff size, the commits.
    func testChangesLine() {
        XCTAssertEqual(
            WatchmanPhoneText.changes(.init(pr: 42, prState: "OPEN", branch: "feature/x", additions: 212, deletions: 38,
                                            commits: ["a", "b"])),
            "PR #42 · open · +212 −38 · 2 commits")
        XCTAssertEqual(WatchmanPhoneText.changes(.init(branch: "feature/x", commits: ["a"])), "feature/x · 1 commit")
        XCTAssertTrue(WatchmanProgress.Changes().isEmpty)
    }

    /// History: the draft's target, the owner's own edit, the judge's verdicts with their why.
    func testHistoryLines() {
        let at = Date(timeIntervalSince1970: 0)
        XCTAssertEqual(WatchmanPhoneText.history(.init(at: at, verdict: .open, by: "owner_edit", draftedFrom: 318)),
                       "Drafted from target #318")
        XCTAssertEqual(WatchmanPhoneText.history(.init(at: at, verdict: .open, by: "owner_edit")), "Written by you")
        XCTAssertEqual(WatchmanPhoneText.history(.init(at: at, verdict: .notMet, why: "Fails", by: "judge")),
                       "\(WatchmanPhoneText.verdict(.notMet)) — Fails")
        XCTAssertEqual(WatchmanPhoneText.draftedFrom(318), "drafted from #318")
    }
}
