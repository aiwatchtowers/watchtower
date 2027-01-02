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

/// One goal shows one Watchman view (#1509): a session under an umbrella opens as its workchat with a line to the
/// umbrella, and an open Watchman view goes on showing its goal when another session becomes the umbrella.
@MainActor
final class WatchmanModeTests: XCTestCase {
    private typealias Place = (navigation: AppNavigation, key: LocalPushKey)

    private static let goal = "Settings as one file"
    private static let goalTarget: Int64 = 440
    private static let line = "With Watchman · “Settings export”"
    private static let routeKey = LocalPushKey(tab: .workbench, slot: "session-24-watchman", scope: "d0")
    private static let goalKey = GoalOnScreen.key(opened: 24, tab: .workbench, scope: "d0")

    override func setUp() {
        super.setUp()
        HostedStack.setAccessibilityAutomation(true)
    }

    override func tearDown() {
        HostedStack.setAccessibilityAutomation(false)
        super.tearDown()
    }

    // MARK: - Fixtures

    private static func record(
        _ id: Int64, umbrella: Int64 = 0, armed: Bool = true, goal: Int64? = goalTarget
    ) -> WatchmanSession {
        WatchmanSession(
            sessionID: id, targetID: goalTarget, armed: armed, umbrellaSessionID: umbrella,
            goal: goal.map { .init(targetID: $0, text: Self.goal, revision: 1, criteria: []) })
    }

    /// `umbrella` nil: a tower from before umbrellas, which has no such key.
    private static func json(_ id: Int64, umbrella: Int64?) -> [String: Any] {
        var json: [String: Any] = [
            "session_id": id, "target_id": goalTarget, "armed": true,
            "goal": ["target_id": goalTarget, "text": goal, "revision": 1, "criteria": [[String: Any]]()],
            "progress": ["met": 0, "total": 0, "merged": 1, "tasks": 3, "items": [[String: Any]](), "timeline": [[String: Any]]()]
        ]
        json["umbrella_session_id"] = umbrella
        return json
    }

    /// Sessions 24 and 10 of the demo on one goal, shown by `umbrella`.
    private static func goalRecords(umbrella: Int64) throws -> [CloudRecord] {
        try [Int64(24), 10].map { id in
            try DemoSeed.record(
                kind: .watchmanSession, id: id, json: json(id, umbrella: id == umbrella ? 0 : umbrella), modifiedAt: Date())
        }
    }

    private struct Demo {
        let root: AppRoot
        let host: HostedStack
        /// Makes another session the goal's umbrella, as the tower publishes it.
        let move: (Int64) async throws -> Void
        let publish: ([CloudRecord]) async throws -> Void

        @MainActor var navigation: AppNavigation { root.env.navigation }
        @MainActor var labels: [String] { HostedStack.accessibilityLabels(in: host.window) }
        /// The header of the Watchman screens names the session the goal is shown through.
        @MainActor func showsOverview(of id: Int64) -> Bool {
            labels.contains(WatchmanPhoneText.latestInJournal) && labels.contains { $0.contains("#\(id) ") }
        }
        @MainActor var field: UITextView? { WatchmanModeTests.field(in: host.window) }
    }

    /// The demo on the Workbench tab with session `opened` on screen.
    private func demo(opened: Int64, umbrella: Int64, size: CGSize = DuoLayoutTests.phone) async throws -> Demo {
        let (root, publish) = try await WorkbenchHostedDemo.publishing(self)
        let env = root.env
        let move: (Int64) async throws -> Void = { umbrella in
            try await publish(try Self.goalRecords(umbrella: umbrella))
            try await self.pollBounded({
                env.workbenchReplica.snapshot.watchmanSessions.contains { $0.sessionID == umbrella && $0.umbrellaSessionID == 0 }
                    && env.workbenchReplica.snapshot.watchmanSessions.filter { $0.umbrellaSessionID == umbrella }.count == 1
                    && env.watchmanSessions.model(sessionID: umbrella).screen == .watchman
            }, "the umbrella \(umbrella) published")
        }
        try await move(umbrella)
        // The workchats take a line.
        await env.deviceSettings.setTypingRequested(true)
        env.navigation.tab = .workbench
        env.navigation.workbenchPath = [DuoLayoutTests.acme, DuoLayoutTests.session(opened)]
        let host = HostedStack(RootTabView(), env: env, linking: root.linking, size: size)
        addTeardownBlock { @MainActor in host.close() }
        return Demo(root: root, host: host, move: move, publish: publish)
    }

    /// Sessions 24 and 10 on one goal at a linked hub whose chat the test answers, `opened` on screen.
    private struct LinkedGoal {
        let hub: LinkedChatHub
        let host: HostedStack
        let move: (Int64) async throws -> Void

        @MainActor var labels: [String] { HostedStack.accessibilityLabels(in: host.window) }
        @MainActor var field: UITextView? { WatchmanModeTests.field(in: host.window) }
        @MainActor var depth: Int { host.navigationController?.viewControllers.count ?? 0 }

        /// The hub answers the chat's start with chat 9 and publishes it.
        @MainActor
        func answerStart() async throws {
            try await host.settle { hub.chatStart() != nil }
            try await hub.answer(try XCTUnwrap(hub.chatStart()), chat: 9)
            try await publishChat()
            try await host.settle { hub.session.chats.snapshot.tuneFeeds[9] != nil && field != nil }
        }

        @MainActor
        func type(_ text: String) async throws {
            DuoFoldStateTests.type(text, into: try XCTUnwrap(field))
            try await host.settle { field?.text == text }
        }

        @MainActor
        func backToTheOverview() async throws {
            host.navigationController?.popViewController(animated: false)
            try await host.settle { labels.contains(WatchmanPhoneText.latestInJournal) && !hub.session.chats.isTuneChatShown(9) }
        }

        /// A message of this phone that could not start.
        @MainActor
        func returnAMessage() async throws {
            let phone = try XCTUnwrap(hub.session.chats.taken.deviceID)
            try await publishChat(taken: [[
                "turn_id": "hub-key-1", "text": "And the footer", "created_at": 1_764_496_900, "started_by": phone, "error": "goal reached"
            ]])
        }

        @MainActor
        private func publishChat(taken: [[String: Any]]? = nil) async throws {
            var feed: [String: Any] = [
                "feed": [
                    "conversation": [
                        "id": 9, "title": "Goal", "routing": ["mode": "auto"], "actual_provider": "", "actual_model": "", "routing_reason": ""
                    ],
                    "messages": [[String: Any]](), "has_more": false, "artifacts": [[String: Any]](), "actions": [[String: Any]]()
                ],
                "running": false, "stoppable": false, "proposals": [[String: Any]](), "notice": "", "more": false, "branches": true
            ]
            feed["taken"] = taken
            try await hub.publish([CloudRecordFactory.record(for: SliceRecord(
                kind: .tuneFeed, id: "9", modifiedAt: Date().addingTimeInterval(taken == nil ? 0 : 1),
                payload: try JSONSerialization.data(withJSONObject: feed)))])
        }
    }

    private func linkedGoal(opened: Int64, umbrella: Int64) async throws -> LinkedGoal {
        let hub = try await linkedChatHub()
        let env = hub.env
        let move: (Int64) async throws -> Void = { umbrella in
            try await hub.publish(try Self.goalRecords(umbrella: umbrella))
            try await self.pollBounded({
                env.watchmanSessions.model(sessionID: umbrella).screen == .watchman
                    && env.workbenchReplica.snapshot.watchmanSessions.contains { $0.umbrellaSessionID == umbrella }
            }, "the umbrella \(umbrella) published")
        }
        try await hub.publish(try [Int64(24), 10].map { id in
            let title = id == 24 ? "Settings export" : "Session report"
            return try DemoSeed.record(
                kind: .terminalSession, id: id, json: DemoSeed.JSON.session(id, workbench: DemoSeed.acmeID, ["title": title]),
                modifiedAt: Date())
        })
        try await move(umbrella)
        try await pollBounded({ env.workbenchReplica.snapshot.session(opened) != nil }, "the sessions read")
        let linking = try AppRoot.demo(
            try AppEnvironment(backend: .inMemoryDemo, defaults: makeDefaults()), defaults: makeDefaults()).linking
        let host = HostedStack(NavigationStack {
            SessionScreen(replica: env.workbenchReplica, sessionID: opened, store: env.store, requester: env.chatRequests)
        }, env: env, linking: linking, size: DuoLayoutTests.phone)
        addTeardownBlock { @MainActor in host.close() }
        return LinkedGoal(hub: hub, host: host, move: move)
    }

    private static func field(in view: UIView) -> UITextView? {
        if let field = view as? UITextView, field.isEditable { return field }
        return view.subviews.lazy.compactMap { field(in: $0) }.first
    }

    // MARK: - The line

    func testTheWorkchatNamesItsUmbrellaAndOpensIt() async throws {
        let demo = try await demo(opened: 10, umbrella: 24)
        try await DuoLayoutTests.turn(demo.host, "the line") { demo.labels.contains(Self.line) }
        XCTAssertNotNil(demo.field, "the session's own workchat, to write in")
        let frame = try XCTUnwrap(HostedStack.accessibilityFrame(labelled: Self.line, in: demo.host.window))
        XCTAssertGreaterThanOrEqual(frame.height, PhoneMetrics.minTouch)

        XCTAssertTrue(WorkbenchHostedDemo.activate(Self.line))
        try await DuoLayoutTests.turn(demo.host, "the umbrella's Watchman view") { demo.showsOverview(of: 24) }
        let push = LocalPushKey(tab: .workbench, slot: "workchat-10-session", scope: "d0")
        XCTAssertEqual(demo.navigation.localPush(push, as: SessionRoute.self).wrappedValue, SessionRoute(id: 24))
    }

    /// No line that leads nowhere: without an umbrella (an older tower's record too), taken back, and while the umbrella
    /// is not here or is under another one itself.
    func testTheLineNeedsAnUmbrellaThisPhoneCanOpen() throws {
        var snapshot = try demoSnapshot(now: Date())
        let here = { (own: WatchmanSession?, others: [WatchmanSession]) -> WatchmanUmbrella? in
            snapshot.watchmanSessions = [own].compactMap { $0 } + others
            return WatchmanUmbrella(of: own, in: snapshot)
        }
        let under = Self.record(10, umbrella: 24)
        XCTAssertEqual(here(under, [Self.record(24)])?.sessionID, 24)
        XCTAssertNil(here(nil, [Self.record(24)]), "no record")
        XCTAssertNil(here(Self.record(10), [Self.record(24)]), "no umbrella")
        XCTAssertNil(here(Self.record(10, umbrella: 24, armed: false), [Self.record(24)]), "taken back")
        XCTAssertNil(here(under, []), "the umbrella's record is not here")
        XCTAssertNil(here(under, [Self.record(24, umbrella: 10)]), "both under each other, mid-move")
        XCTAssertNil(here(Self.record(10, umbrella: 999), [Self.record(999)]), "the umbrella's session is not here")
    }

    func testTheLinesTitle() throws {
        XCTAssertEqual(WatchmanPhoneText.withWatchman(title: "Quiet start"), "With Watchman · “Quiet start”")
        for (title, shown) in [("Quiet start", "Quiet start"), ("", "#24"), ("  ", "#24")] {
            var snapshot = WorkbenchReplicaSnapshot()
            snapshot.sessions = [try mirror(
                TerminalSessionState.self, DemoSeed.JSON.session(24, workbench: DemoSeed.acmeID, ["title": title]))]
            snapshot.watchmanSessions = [Self.record(24)]
            XCTAssertEqual(WatchmanUmbrella(of: Self.record(10, umbrella: 24), in: snapshot)?.title, shown, "'\(title)'")
        }
    }

    // MARK: - The goal an open overview follows

    private struct FollowCase {
        let name: String
        /// The opened session's record.
        let own: WatchmanSession?
        /// What the screen showed.
        let seen: GoalOnScreen?
        /// The other sessions' records.
        let records: [WatchmanSession]
        let follows: Int64?

        init(_ name: String, _ own: WatchmanSession?, _ seen: GoalOnScreen?, _ records: [WatchmanSession], _ follows: Int64?) {
            (self.name, self.own, self.seen) = (name, own, seen)
            (self.records, self.follows) = (records, follows)
        }
    }

    func testWhichSessionAnOpenOverviewFollows() {
        let first = GoalOnScreen(opened: 24, goal: Self.goalTarget, session: 24)
        let moved = GoalOnScreen(opened: 24, goal: Self.goalTarget, session: 10)
        let under = Self.record(24, umbrella: 10)
        let cases = [
            FollowCase("an older tower, or still the umbrella", Self.record(24), first, [Self.record(10, umbrella: 24)], nil),
            FollowCase("opened while already under an umbrella", under, nil, [Self.record(10)], nil),
            FollowCase("replaced while live", under, first, [Self.record(10)], 10),
            FollowCase("replaced, the next umbrella not here yet", under, first, [], 24),
            FollowCase("replaced, the next umbrella still under this one", under, first, [Self.record(10, umbrella: 24)], 24),
            FollowCase("replaced again", Self.record(24, umbrella: 12), moved, [Self.record(10, umbrella: 12), Self.record(12)], 12),
            FollowCase("the umbrella again", Self.record(24), moved, [Self.record(10, umbrella: 24)], nil),
            FollowCase(
                "now on another goal under its umbrella", Self.record(24, umbrella: 30, goal: 77), first,
                [Self.record(30, goal: 77), Self.record(10)], 10),
            FollowCase("now on another goal, this one over", Self.record(24, umbrella: 30, goal: 77), first, [Self.record(30, goal: 77)], nil),
            FollowCase("finished or deleted", nil, first, [Self.record(10)], nil),
            FollowCase("taken back", Self.record(24, armed: false), first, [Self.record(10)], nil),
            FollowCase("finished after the goal moved on", nil, moved, [Self.record(10)], 10),
            FollowCase(
                "over, and the goal moves on: the shown session's record came first", nil, moved,
                [Self.record(10, umbrella: 12), Self.record(12, umbrella: 10)], 10),
            FollowCase(
                "over, the shown session's record went before the next umbrella's came", nil, moved,
                [Self.record(12, umbrella: 10)], 12),
            FollowCase(
                "no longer with Watchman, the shown session's record came first", Self.record(24, armed: false), moved,
                [Self.record(10, umbrella: 12), Self.record(12, umbrella: 10)], 10),
            FollowCase(
                "the shown session taken back before the next umbrella's record", Self.record(24, umbrella: 10), moved,
                [Self.record(10, armed: false)], 24),
            FollowCase("the goal is over", Self.record(24, armed: false), moved, [Self.record(10, armed: false)], nil)
        ]
        for it in cases {
            let found = SessionScreenContent.followedSession(own: it.own, opened: 24, seen: it.seen, records: it.records)
            XCTAssertEqual(found, it.follows, it.name)
        }
    }

    /// A tower from before umbrellas: every covered session of a goal shows the goal itself, so none of them is the one
    /// to follow. The opened session, now on another goal, keeps its own screen and its own actions.
    func testAnOlderTowersSessionIsNeverFollowed() async throws {
        let old = { (id: Int64, goal: Int64) in
            try mirror(WatchmanSession.self, Self.json(id, umbrella: nil).merging([
                "target_id": goal, "merging": ["value": "all", "source": "project"],
                "goal": ["target_id": goal, "text": "Goal \(goal)", "revision": 1, "criteria": [[String: Any]]()]
            ]) { $1 })
        }
        let seen = GoalOnScreen(opened: 24, goal: Self.goalTarget, session: 24)
        let follows = { own, records in
            SessionScreenContent.followedSession(own: own, opened: 24, seen: seen, records: records)
        }
        XCTAssertNil(follows(try old(24, 77), [try old(10, Self.goalTarget)]), "an older tower")
        XCTAssertNil(follows(Self.record(24, umbrella: 30, goal: 77), [try old(10, Self.goalTarget)]), "half republished: the other one is old")
        XCTAssertNil(follows(try old(24, 77), [Self.record(10)]), "half republished: its own is old")
        XCTAssertEqual(follows(Self.record(24, umbrella: 30, goal: 77), [Self.record(10)]), 10, "a tower that knows umbrellas")

        let demo = try await demo(opened: 24, umbrella: 24)
        try await DuoLayoutTests.turn(demo.host, "the overview of 24") { demo.showsOverview(of: 24) }
        let env = demo.root.env
        try await demo.publish(try [(Int64(24), Int64(77)), (10, Self.goalTarget)].map { id, goal in
            let json = Self.json(id, umbrella: nil).merging([
                "goal": ["target_id": goal, "text": "Goal \(goal)", "revision": 1, "criteria": [[String: Any]]()]
            ]) { $1 }
            return try DemoSeed.record(kind: .watchmanSession, id: id, json: json, modifiedAt: Date())
        })
        try await pollBounded({ env.watchmanSessions.model(sessionID: 24).record?.goal?.targetID == 77 }, "24 on another goal")
        try await DuoLayoutTests.turn(demo.host, "24's own goal") { demo.labels.contains { $0.contains("Goal 77") } }
        let follow = GoalFollow(
            env: env, opened: env.watchmanSessions.model(sessionID: 24), replica: env.workbenchReplica, key: Self.goalKey)
        XCTAssertEqual(follow.shown.sessionID, 24, "Take back and the sheets are the opened session's")
        XCTAssertTrue(demo.showsOverview(of: 24), "\(demo.labels)")
    }

    /// The umbrella replaced while its overview is open, with Progress over it: the same goal through the new umbrella,
    /// Progress still open.
    func testAnOpenOverviewFollowsItsGoalAndKeepsItsRoute() async throws {
        let demo = try await demo(opened: 24, umbrella: 24)
        try await DuoLayoutTests.turn(demo.host, "the overview of 24") { demo.showsOverview(of: 24) }
        demo.navigation.setLocalPush(WatchmanRoute.progress, for: Self.routeKey)
        try await DuoLayoutTests.turn(demo.host, "Progress") { DuoLayoutTests.leadingStack(demo.host)?.viewControllers.count == 4 }

        try await demo.move(10)
        try await DuoLayoutTests.turn(demo.host, "the goal through 10") {
            demo.navigation.goalOnScreen(Self.goalKey)?.session == 10
        }
        XCTAssertEqual(demo.navigation.localPush(Self.routeKey, as: WatchmanRoute.self).wrappedValue, .progress)
        XCTAssertEqual(DuoLayoutTests.leadingStack(demo.host)?.viewControllers.count, 4, "Progress is still on screen")
        XCTAssertFalse(demo.labels.contains(WatchmanPhoneText.goneDetail), "\(demo.labels)")

        DuoLayoutTests.leadingStack(demo.host)?.popViewController(animated: false)
        try await DuoLayoutTests.turn(demo.host, "the overview through 10") { demo.showsOverview(of: 10) }
        XCTAssertTrue(demo.labels.contains { $0.contains(Self.goal) }, "the same goal: \(demo.labels)")
        XCTAssertEqual(demo.navigation.workbenchPath.last, DuoLayoutTests.session(24))
        XCTAssertEqual(
            demo.navigation.sessionScreenOnTop,
            demo.root.env.activeHubID.map { .session(hubID: $0, sessionID: 10) }, "the session on screen is the umbrella")
    }

    /// The folded row of a session whose screen went on with its goal opens the session itself, and until then the list
    /// marks the umbrella's row.
    func testTheFormerUmbrellasRowOpensItsWorkchat() async throws {
        let demo = try await demo(opened: 24, umbrella: 24, size: DuoLayoutTests.landscape)
        try await DuoLayoutTests.turn(demo.host, "the overview of 24") { demo.showsOverview(of: 24) }
        try await demo.move(10)
        try await DuoLayoutTests.turn(demo.host, "the overview through 10") { demo.showsOverview(of: 10) }
        XCTAssertTrue(demo.navigation.isOpen(SessionRoute(id: 10), in: .workbench))
        XCTAssertFalse(demo.navigation.isOpen(SessionRoute(id: 24), in: .workbench))

        demo.navigation.open(SessionRoute(id: 24), in: .workbench)
        try await DuoLayoutTests.turn(demo.host, "the workchat of 24") {
            demo.field != nil && !demo.labels.contains(WatchmanPhoneText.latestInJournal)
        }
        XCTAssertTrue(demo.navigation.isOpen(SessionRoute(id: 24), in: .workbench))
    }

    /// A fold builds the screen again: it still shows the goal, not the workchat of the session it was opened for.
    func testAFoldKeepsTheFollowedGoal() async throws {
        let demo = try await demo(opened: 24, umbrella: 24)
        try await DuoLayoutTests.turn(demo.host, "the overview of 24") { demo.showsOverview(of: 24) }
        try await demo.move(10)
        try await DuoLayoutTests.turn(demo.host, "the overview through 10") { demo.showsOverview(of: 10) }
        demo.host.resize(to: DuoLayoutTests.landscape)
        try await DuoLayoutTests.turn(demo.host, "two columns") {
            demo.navigation.columnMode == .columns && demo.showsOverview(of: 10)
        }
    }

    /// The new umbrella's open workchat becomes the overview; what was typed is there when the workchat is back.
    func testTheNewUmbrellasWorkchatBecomesTheOverviewAndKeepsItsDraft() async throws {
        let demo = try await demo(opened: 10, umbrella: 24)
        try await DuoLayoutTests.turn(demo.host, "the workchat of 10") { demo.labels.contains(Self.line) && demo.field != nil }
        DuoFoldStateTests.type("half a thought", into: try XCTUnwrap(demo.field))
        try await DuoLayoutTests.turn(demo.host, "the typed text") { demo.field?.text == "half a thought" }

        try await demo.move(10)
        try await DuoLayoutTests.turn(demo.host, "the overview of 10") { demo.showsOverview(of: 10) }
        XCTAssertNil(demo.field)

        // Opened again once 24 is the umbrella: the workchat with its draft, not the goal's view.
        demo.navigation.workbenchPath = [DuoLayoutTests.acme]
        try await demo.move(24)
        demo.navigation.workbenchPath = [DuoLayoutTests.acme, DuoLayoutTests.session(10)]
        try await DuoLayoutTests.turn(demo.host, "the workchat of 10 again") { demo.labels.contains(Self.line) }
        try await DuoLayoutTests.turn(demo.host, "its draft") { demo.field?.text == "half a thought" }
    }

    /// The umbrella's session is over while its overview is open: today's screen of a session that is gone.
    func testTheOverviewOfASessionThatIsOverCloses() async throws {
        let demo = try await demo(opened: 24, umbrella: 24)
        try await DuoLayoutTests.turn(demo.host, "the overview of 24") { demo.showsOverview(of: 24) }
        demo.root.env.watchmanSessions.receive(.init(records: [10: Self.record(10)], rows: []))
        try await DuoLayoutTests.turn(demo.host, "the overview closed") {
            !demo.labels.contains(WatchmanPhoneText.latestInJournal)
        }
        XCTAssertFalse(demo.labels.contains { $0.contains("#10 ") }, "not the next umbrella's: \(demo.labels)")
    }

    // MARK: - The open chat

    /// The chat is the goal's: when another session becomes the umbrella it stays open, with what is typed in it and no
    /// second start, and a return of its messages is told on the goal's screen.
    func testTheOpenChatFollowsItsGoal() async throws {
        let linked = try await linkedGoal(opened: 24, umbrella: 24)
        let (hub, host) = (linked.hub, linked.host)
        try await host.settle { WorkbenchHostedDemo.activate(WatchmanPhoneText.chatWithWatchman) }
        try await linked.answerStart()
        try await linked.type("half a thought")

        try await linked.move(10)
        try await host.settle { linked.labels.contains { $0.contains("#10") } }
        XCTAssertFalse(host.pump { linked.depth != 2 }, "the chat stays open")
        XCTAssertEqual(linked.field?.text, "half a thought")
        XCTAssertNil(hub.chatStart(), "the same chat, not a second start")

        // A message of this chat comes back after the move: the goal's screen tells it, through 10 too.
        try await linked.backToTheOverview()
        try await linked.returnAMessage()
        try await host.settle { linked.labels.contains(WatchmanPhoneText.messageReturned) }
    }

    /// The goal moves while the chat's start is on its way: the answer is the goal's chat, known on its screen through
    /// the new umbrella too.
    func testAChatStartedBeforeTheMoveTellsItsReturnsAfterIt() async throws {
        let linked = try await linkedGoal(opened: 24, umbrella: 24)
        let host = linked.host
        try await host.settle { WorkbenchHostedDemo.activate(WatchmanPhoneText.chatWithWatchman) }
        try await host.settle { linked.hub.chatStart() != nil }
        try await linked.move(10)
        try await host.settle { linked.labels.contains { $0.contains("#10") } }
        try await linked.answerStart()
        try await linked.type("half a thought")

        try await linked.backToTheOverview()
        try await linked.returnAMessage()
        try await host.settle { linked.labels.contains(WatchmanPhoneText.messageReturned) }
    }

    /// The main way of the line: the workchat of 10, its umbrella 24, the chat. Then 10 becomes the umbrella, so the
    /// workchat under them goes: the chat stays with its text.
    func testTheChatOpenedThroughTheLineOutlivesTheWorkchatUnderIt() async throws {
        let linked = try await linkedGoal(opened: 10, umbrella: 24)
        let host = linked.host
        try await host.settle { WorkbenchHostedDemo.activate(Self.line) }
        try await host.settle { linked.depth == 2 && linked.labels.contains(WatchmanPhoneText.latestInJournal) }
        try await host.settle { WorkbenchHostedDemo.activate(WatchmanPhoneText.chatWithWatchman) }
        try await linked.answerStart()
        try await linked.type("half a thought")
        let field = try XCTUnwrap(linked.field)

        try await linked.move(10)
        try await host.settle { linked.labels.contains { $0.contains("#10") } }
        XCTAssertFalse(host.pump { linked.depth != 3 }, "the chat stays open")
        XCTAssertTrue(linked.field === field, "the same field")
        XCTAssertEqual(field.text, "half a thought")

        try await linked.backToTheOverview()
        XCTAssertEqual(linked.depth, 2)
        host.navigationController?.popViewController(animated: false)
        try await host.settle { linked.depth == 1 && linked.labels.contains(WatchmanPhoneText.latestInJournal) }
        try await host.settle { linked.hub.env.navigation.localPushes.isEmpty }
    }

    /// The same, and a fold builds the screens again over the overview that took the workchat's place.
    func testAFoldKeepsTheChatOpenedThroughTheLine() async throws {
        let demo = try await demo(opened: 10, umbrella: 24)
        try await DuoLayoutTests.turn(demo.host, "the line") { WorkbenchHostedDemo.activate(Self.line) }
        try await DuoLayoutTests.turn(demo.host, "the overview of 24") { demo.showsOverview(of: 24) }
        try await DuoLayoutTests.turn(demo.host, "the row to the chat") { WorkbenchHostedDemo.activate(WatchmanPhoneText.chatWithWatchman) }
        let showsChat = { HostedStack.accessibilityIdentifiers(in: demo.host.window).contains("watchman.goalLine") }
        try await DuoLayoutTests.turn(demo.host, "the chat") { showsChat() }
        try await demo.move(10)
        try await DuoLayoutTests.turn(demo.host, "the chat through 10") { demo.labels.contains { $0.contains("#10") } }
        demo.host.resize(to: DuoLayoutTests.landscape)
        try await DuoLayoutTests.turn(demo.host, "the chat in two columns") {
            demo.navigation.columnMode == .columns && showsChat()
        }
    }

    // MARK: - A judgement refused after a move

    /// Corrects a decision of session 10 on the screen opened for 24, which shows the goal through 10.
    /// `isKnown`: a record said whose decision it is.
    private func correctedDecision(isKnown: Bool) async throws -> (demo: Demo, refuse: () async throws -> Void) {
        let demo = try await demo(opened: 24, umbrella: 24)
        try await DuoLayoutTests.turn(demo.host, "the overview of 24") { demo.showsOverview(of: 24) }
        try await demo.move(10)
        try await DuoLayoutTests.turn(demo.host, "the overview through 10") { demo.showsOverview(of: 10) }
        let env = demo.root.env
        let decision = WatchmanSession.Decision(
            itemID: 901, messageID: 9001, sessionID: 10, question: "Keep the v1 reader?", choice: "Keep it")
        if isKnown {
            env.watchmanSessions.feedback.receive(records: [WatchmanSession(
                sessionID: 10, targetID: Self.goalTarget, armed: true,
                goal: .init(targetID: Self.goalTarget, text: Self.goal, revision: 1, criteria: [], decisions: [decision]))])
        }
        env.watchmanSessions.feedback.correct(decision, text: "Drop the v1 reader")
        func row() -> PendingAction? { (try? env.store.pendingActions())?.first { $0.action.kind == .watchmanFeedback } }
        try await pollBounded({ row() != nil }, "the correction queued")
        return (demo, {
            var echo = try XCTUnwrap(row()).action
            echo.status = .failed
            echo.errorMessage = Self.refusal
            _ = try await env.activeSession.outbox.applyEcho(echo)
        })
    }

    private static let refusal = "Your tower could not save your judgement"

    /// The goal moves on before the tower refuses: the screen it was made on says so, as it says a notice.
    func testAJudgementRefusedAfterAMoveIsToldOnItsScreen() async throws {
        let (demo, refuse) = try await correctedDecision(isKnown: true)
        try await demo.move(24)
        try await DuoLayoutTests.turn(demo.host, "the overview of 24 again") { demo.showsOverview(of: 24) }
        try await refuse()
        try await pollBounded({ !demo.root.env.watchmanSessions.feedback.strayProblems(in: 10).isEmpty }, "the refusal arrived")
        try await DuoLayoutTests.turn(demo.host, "the refusal") { demo.labels.contains { $0.contains(Self.refusal) } }
    }

    /// A refusal no record gives a session is every session's: a screen that draws several sessions' lines tells it once.
    func testARefusalOfNoKnownSessionIsToldOnce() async throws {
        let (demo, refuse) = try await correctedDecision(isKnown: false)
        try await refuse()
        let count = { demo.labels.filter { $0.contains(Self.refusal) }.count }
        try await DuoLayoutTests.turn(demo.host, "the refusal") { count() > 0 }
        XCTAssertEqual(count(), 1, "24 and 10")
        try await demo.move(24)
        try await DuoLayoutTests.turn(demo.host, "the overview of 24 again") { demo.showsOverview(of: 24) }
        XCTAssertEqual(count(), 1, "24, and 10 before it")
    }

    // MARK: - Take back after a move

    /// The echo of `session`'s Take back, as the tower applied it.
    private func takeBack(_ session: Int64, in demo: Demo) async throws {
        let env = demo.root.env
        env.watchmanSessions.model(sessionID: session).takeBack()
        func row() throws -> PendingAction? {
            try env.store.pendingActions().first { $0.action.kind == .watchmanTakeBack && $0.action.entityID == String(session) }
        }
        try await pollBounded({ (try? row()) != nil }, "the Take back queued")
        var echo = try XCTUnwrap(row()).action
        echo.status = .applied
        echo.result = ["taken_at": .string("2026-12-10T09:30:00Z")]
        env.watchmanSessions.receiveApplied(echo)
    }

    /// The session the goal is shown through now is taken back on the screen opened for another one: that screen says so,
    /// and its Undo is that session's.
    func testTakeBackAfterAMoveOffersItsUndo() async throws {
        let demo = try await demo(opened: 24, umbrella: 24)
        try await DuoLayoutTests.turn(demo.host, "the overview of 24") { demo.showsOverview(of: 24) }
        try await demo.move(10)
        try await DuoLayoutTests.turn(demo.host, "the overview through 10") { demo.showsOverview(of: 10) }

        try await takeBack(10, in: demo)
        // 24 was Watchman's through 10 only: both are the owner's now.
        try await demo.publish(try [Int64(10), 24].map { id in
            try DemoSeed.record(
                kind: .watchmanSession, id: id, json: Self.json(id, umbrella: 0).merging(["armed": false]) { $1 }, modifiedAt: Date())
        })
        try await pollBounded({
            demo.root.env.watchmanSessions.model(sessionID: 10).toast != nil
                && demo.root.env.workbenchReplica.snapshot.watchmanSessions.allSatisfy { ![10, 24].contains($0.sessionID) || !$0.armed }
        }, "the Take back on the phone")
        try await DuoLayoutTests.turn(demo.host, "the toast") { demo.labels.contains(WatchmanPhoneText.sessionYours) }
        XCTAssertTrue(WorkbenchHostedDemo.activate(WatchmanPhoneText.undo))
        try await pollBounded({
            (try? demo.root.env.store.pendingActions())?.contains {
                $0.action.kind == .watchmanUndoTakeBack && $0.action.entityID == "10"
            } == true
        }, "the Undo of session 10")
    }

    /// Taken back, yet another session still holds it: its notice stays on the screen the Take back was pressed on.
    func testTakeBackAfterAMoveSaysWhatStillHoldsTheSession() async throws {
        let demo = try await demo(opened: 24, umbrella: 24)
        try await DuoLayoutTests.turn(demo.host, "the overview of 24") { demo.showsOverview(of: 24) }
        try await demo.move(10)
        try await DuoLayoutTests.turn(demo.host, "the overview through 10") { demo.showsOverview(of: 10) }

        try await takeBack(10, in: demo)
        try await demo.publish([
            try DemoSeed.record(kind: .watchmanSession, id: 12, json: Self.json(12, umbrella: 0), modifiedAt: Date()),
            try DemoSeed.record(
                kind: .watchmanSession, id: 10, json: Self.json(10, umbrella: 12).merging(["armed_session_id": 12]) { $1 },
                modifiedAt: Date()),
            try DemoSeed.record(kind: .watchmanSession, id: 24, json: Self.json(24, umbrella: 12), modifiedAt: Date())
        ])
        try await DuoLayoutTests.turn(demo.host, "the overview through 12") { demo.showsOverview(of: 12) }
        let notice = WatchmanText.stillHandedOver(session: 12)
        XCTAssertEqual(demo.root.env.watchmanSessions.model(sessionID: 10).notice, notice)
        try await DuoLayoutTests.turn(demo.host, "the notice") { demo.labels.contains(notice) }
        XCTAssertTrue(WorkbenchHostedDemo.activate(WatchmanPhoneText.dismiss))
        try await DuoLayoutTests.turn(demo.host, "the notice read") { !demo.labels.contains(notice) }
    }

    /// Goal G went from 24 to 10 with its chat, then 10 got goal H with its own. G's chat opened again through 24 is not
    /// 10's: 10 does not tell its returns.
    func testAChatOfAnEarlierGoalIsNotWrittenOverALaterOne() async throws {
        let chats = try await linkedChatHub().session.chats
        let (goalG, goalH, chatG, chatH) = (Int64(440), Int64(77), Int64(9), Int64(20))
        chats.taken.started(chatG, session: 24, goal: goalG)
        chats.taken.carryChat(of: goalG, from: 24, to: 10)
        chats.taken.started(chatH, session: 10, goal: goalH)
        chats.taken.started(chatG, session: 24, goal: goalG)

        let phone = try XCTUnwrap(chats.taken.deviceID)
        let feed: [String: Any] = [
            "feed": [
                "conversation": [
                    "id": chatG, "title": "Goal", "routing": ["mode": "auto"], "actual_provider": "", "actual_model": "",
                    "routing_reason": ""
                ],
                "messages": [[String: Any]](), "has_more": false, "artifacts": [[String: Any]](), "actions": [[String: Any]]()
            ],
            "running": false, "stoppable": false, "proposals": [[String: Any]](), "notice": "", "more": false, "branches": true,
            "taken": [[
                "turn_id": "hub-key-1", "text": "And the footer", "created_at": 1_764_496_900, "started_by": phone, "error": "goal reached"
            ]]
        ]
        var next = chats.snapshot
        next.tuneFeeds[chatG] = try TuneFeed.decode(payload: JSONSerialization.data(withJSONObject: feed))
        chats.apply(next)
        XCTAssertEqual(chats.taken.returnedLine(session: 24), WatchmanPhoneText.messageReturned)
        XCTAssertNil(chats.taken.returnedLine(session: 10), "goal H's chat has no return")
    }

    func testTheChatOfAGoalIsKeptForItsNextSession() {
        let current = WatchmanChatView.ChatKey(Self.record(24))
        XCTAssertNil(WatchmanChatView.newChatKey(current: current, record: Self.record(10)))
        XCTAssertNotNil(WatchmanChatView.newChatKey(current: current, record: Self.record(10, goal: 77)))
    }

    // MARK: - What is kept of the goal on screen

    /// It goes with the path or the push under it, and a tap on the session's row or its alert asks for the session.
    func testTheKeptGoalGoesWithItsScreen() {
        func place(scope: String = "d0") -> Place {
            let navigation = AppNavigation()
            navigation.workbenchPath = [DuoLayoutTests.acme, DuoLayoutTests.session(24)]
            return (navigation, GoalOnScreen.key(opened: 24, tab: .workbench, scope: scope))
        }
        let following = GoalOnScreen(opened: 24, goal: Self.goalTarget, session: 10)

        var (navigation, key) = place()
        navigation.setGoalOnScreen(following, for: key)
        XCTAssertEqual(navigation.goalOnScreen(key), following)
        navigation.workbenchPath.append(DuoLayoutTests.target(440))
        XCTAssertEqual(navigation.goalOnScreen(key), following, "a screen over it")
        navigation.workbenchPath = [DuoLayoutTests.acme]
        XCTAssertNil(navigation.goalOnScreen(key), "Back")

        (navigation, key) = place()
        navigation.setGoalOnScreen(following, for: key)
        navigation.show(.session(hubID: "hub", sessionID: 24))
        XCTAssertNil(navigation.goalOnScreen(key), "an alert of the session")

        (navigation, key) = place()
        let own = GoalOnScreen(opened: 24, goal: Self.goalTarget, session: 24)
        navigation.setGoalOnScreen(own, for: key)
        navigation.open(SessionRoute(id: 24), in: .workbench)
        XCTAssertEqual(navigation.goalOnScreen(key), own, "its own overview is what the row opens")

        let push = LocalPushKey(tab: .workbench, slot: "workchat-10-session", scope: "d0")
        (navigation, key) = place(scope: push.slot)
        navigation.setLocalPush(SessionRoute(id: 24), for: push)
        navigation.setGoalOnScreen(following, for: key)
        navigation.clearLocalPush(push)
        XCTAssertNil(navigation.goalOnScreen(key), "the push it sat in")
    }
}
