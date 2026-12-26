import Foundation
import WatchtowerInterface
import WatchtowerKit
import XCTest
@testable import WatchtowerMobile
@testable import WatchtowerSync

/// One press id per tap (shared press key spec §4.1), on one hub: every send of a tap carries it, a Retry reuses it
/// while the press may still apply somewhere (refused `not_holder`, Not delivered, a reroute), and it is dropped
/// after any other refusal or `unknown`, so the owner's next press is a new one. The row reads busy while a queued
/// reroute waits.
@MainActor
final class InboxPressIDTests: XCTestCase {
    private let request = ActRequest(
        requestID: "", target: DemoSeed.Inbox.waitingForMe, verb: .ref,
        params: ActParams(refKind: .inboxItem, refID: 301, refVerb: .resolve)
    )
    private let notHolder = InboxActSettlement.refused(code: .notHolder, sentence: "Another host holds the workspace.")

    private var row: String { InboxPress.row(of: request) }

    /// A tap of `request` (its press id, when it names one, kept).
    private func pressing(_ center: InboxCenter, _ request: ActRequest) -> Task<Bool, Never> {
        Task {
            await center.press {
                ActRequest(requestID: $0, pressID: request.pressID, target: request.target, verb: request.verb, params: request.params)
            }
        }
    }

    /// The row's Retry while it shows a refusal.
    private func retry(_ center: InboxCenter, _ row: String) throws -> InboxRetry {
        guard case let .refused(_, retry)? = center.rowState(row) else {
            XCTFail("the row shows no refusal: \(String(describing: center.rowState(row)))")
            throw CancellationError()
        }
        return retry
    }

    private func refused(_ center: InboxCenter, _ row: String) -> Bool {
        if case .refused(_, .resend)? = center.rowState(row) { return true }
        return false
    }

    func testARetryOfARefusedRowReusesItsPressID() async throws {
        let hub = FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date()))
        let center = try await startedInboxCenter(hub)
        // The resend was not sent (no holder took it): the refusal stays here, with Retry.
        center.resendNotHolder = { _, _ in false }
        let first = pressing(center, request)
        try await pollBounded({ hub.requests.count == 1 }, "pressed")
        hub.transport.settle(actionID: "act-1", notHolder)
        _ = await first.value
        let pressID = try XCTUnwrap(hub.requests[0].pressID, "the tap's press id")

        let rowRetry = try retry(center, row)
        let again = Task { await center.retry(rowRetry) }
        try await pollBounded({ hub.requests.count == 2 }, "the Retry sent")
        XCTAssertEqual(hub.requests[1].pressID, pressID, "the same press")
        XCTAssertNotEqual(hub.requests[1].requestID, hub.requests[0].requestID, "another delivery")
        hub.transport.settle(actionID: "act-2", .applied(result: nil))
        _ = await again.value
    }

    func testAnOutboxRetryKeepsThePressID() async throws {
        let hub = FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date()))
        let center = try await startedInboxCenter(hub)
        var retried: [String] = []
        center.use(dismiss: { _ in }, retryUndelivered: { retried.append($0) })
        let first = pressing(center, request)
        try await pollBounded({ hub.requests.count == 1 }, "pressed")
        let sent = hub.requests[0]
        let pressID = try XCTUnwrap(sent.pressID)
        hub.transport.settle(actionID: "act-1", .notDelivered(sentence: ""))
        _ = await first.value

        let stored = try FakeInboxHub.failedRow(sent, id: "act-1", reason: nil, message: nil, undelivered: true)
        XCTAssertEqual(stored.action.params["press_id"], .string(pressID), "the outbox stores the press id with the action")
        center.receive(InboxReplicaSnapshot(actions: [stored]))
        guard case let .refused(_, .outbox(actionID, request))? = center.rowState(row) else {
            return XCTFail("Not delivered, with its Retry")
        }
        XCTAssertEqual(request.pressID, pressID)
        await center.retry(.outbox(actionID: actionID, request))
        XCTAssertEqual(retried, ["act-1"], "the stored action, press id and all, goes again")
    }

    func testAQueuedRerouteReadsThePressIDFromTheOutboxRow() async throws {
        let run = try await rerouted(ActRequest(
            requestID: "req-row", pressID: "press-row", target: request.target, verb: request.verb, params: request.params
        ))
        XCTAssertEqual(run.holder.requests.map(\.pressID), ["press-row"])
        XCTAssertEqual(run.holder.requests.map(\.requestID), ["req-row:resend"])
    }

    /// A press queued before the update carries no press id: its request id stands for it (stable across relaunches).
    func testARowWithoutPressIDUsesItsRequestID() async throws {
        let run = try await rerouted(ActRequest(requestID: "req-row", target: request.target, verb: request.verb, params: request.params))
        XCTAssertEqual(run.holder.requests.map(\.pressID), ["req-row"])
    }

    private struct Rerouted {
        let holder: FakeInboxHub
    }

    /// A queued press refused `not_holder` (its row read back from the replica), rerouted to a holder that queues it.
    private func rerouted(_ pressed: ActRequest) async throws -> Rerouted {
        let center = try await startedInboxCenter(FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date())))
        let holder = FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date()))
        let holderCenter = try await startedInboxCenter(holder)
        center.use(dismiss: { _ in }, retryUndelivered: { _ in })
        var resends: [Task<Bool, Never>] = []
        center.resendNotHolder = { build, _ in
            let task = Task { await holderCenter.press(build, isResend: true) }
            resends.append(task)
            return true
        }
        center.receive(InboxReplicaSnapshot(actions: [try FakeInboxHub.notHolderRow(pressed, id: "act-row")]))
        try await pollBounded({ holder.requests.count == 1 }, "rerouted to the holder")
        holder.transport.settle(actionID: "act-1", .applied(result: nil))
        for task in resends { _ = await task.value }
        return Rerouted(holder: holder)
    }

    /// A resend reaching a hub already sending the same press (the same `press_id`) counts as sent and sends nothing
    /// more; another press on the busy row is not sent.
    func testAResendOfThePressAlreadyOnItsWayCountsAsSent() async throws {
        let hub = FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date()))
        let center = try await startedInboxCenter(hub)
        let pressed = ActRequest(requestID: "", pressID: "press-1", target: request.target, verb: request.verb, params: request.params)
        let first = pressing(center, pressed)
        try await pollBounded({ hub.requests.count == 1 }, "pressed")
        XCTAssertEqual(hub.requests[0].pressID, "press-1", "a press id the request names is kept")

        let resent = await center.press(InboxPress.resent(pressed, requestID: "req-other-hub"), isResend: true)
        XCTAssertTrue(resent, "the same press is on its way here")
        let other = ActRequest(requestID: "", pressID: "press-2", target: request.target, verb: request.verb, params: request.params)
        let otherResent = await center.press(InboxPress.resent(other, requestID: "req-2"), isResend: true)
        XCTAssertFalse(otherResent, "another press on a busy row is not sent")
        XCTAssertEqual(hub.requests.count, 1)
        hub.transport.settle(actionID: "act-1", .applied(result: nil))
        _ = await first.value
    }

    /// While the reroute waits on the lease the row reads busy, so no Retry sends the press a second time meanwhile;
    /// a wait that ends unsent gives the refusal and its Retry back.
    func testTheRowIsBusyWhileTheRerouteWaits() async throws {
        let center = try await startedInboxCenter(FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date())))
        center.use(dismiss: { _ in }, retryUndelivered: { _ in })
        var waiting: CheckedContinuation<Bool, Never>?
        center.resendNotHolder = { _, _ in await withCheckedContinuation { waiting = $0 } }
        let pressed = ActRequest(requestID: "req-row", pressID: "press-row", target: request.target, verb: request.verb, params: request.params)
        center.receive(InboxReplicaSnapshot(actions: [try FakeInboxHub.notHolderRow(pressed, id: "act-row")]))
        try await pollBounded({ waiting != nil }, "the reroute waits")
        guard case let .busy(busy)? = center.rowState(row) else {
            waiting?.resume(returning: false)
            return XCTFail("busy while the reroute waits, got \(String(describing: center.rowState(row)))")
        }
        XCTAssertEqual(busy.pressID, "press-row")
        waiting?.resume(returning: false)
        try await pollBounded({ self.refused(center, self.row) }, "the refusal is back with its Retry")
        guard case let .resend(retry, _) = try retry(center, row) else { return XCTFail("a resend Retry") }
        XCTAssertEqual(retry.pressID, "press-row", "a not_holder refusal keeps its press")
    }

    /// An applied echo of another row's press while the reroute waits leaves this row's refusal alone: it stays
    /// until the reroute ends.
    func testAReroutedRefusalIsNotDismissedByAnotherEcho() async throws {
        let center = try await startedInboxCenter(FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date())))
        var dismissed: [String] = []
        center.use(dismiss: { dismissed.append($0) }, retryUndelivered: { _ in })
        var waiting: CheckedContinuation<Bool, Never>?
        center.resendNotHolder = { _, _ in await withCheckedContinuation { waiting = $0 } }
        let pressed = ActRequest(requestID: "req-row", pressID: "press-row", target: request.target, verb: request.verb, params: request.params)
        center.receive(InboxReplicaSnapshot(actions: [try FakeInboxHub.notHolderRow(pressed, id: "act-row")]))
        try await pollBounded({ waiting != nil }, "the reroute waits")

        let other = ActRequest(
            requestID: "req-other", pressID: "press-other", target: request.target, verb: .ref,
            params: ActParams(refKind: .inboxItem, refID: 302, refVerb: .resolve)
        )
        var echo = try FakeInboxHub.notHolderRow(other, id: "act-other").action
        echo.status = .applied
        echo.result = nil
        center.receiveApplied(echo)
        XCTAssertEqual(dismissed, [], "another row's echo dismisses nothing here")
        guard case .busy? = center.rowState(row) else {
            waiting?.resume(returning: false)
            return XCTFail("still busy while the reroute waits")
        }
        waiting?.resume(returning: false)
        try await pollBounded({ self.refused(center, self.row) }, "the refusal stays on its row")
        XCTAssertEqual(center.actions.map(\.id), ["act-row"])
    }

    /// `unknown` drops the press id: once the row offers a press again (Refresh), that press is a new gesture.
    func testAnUnknownAnswerDropsThePressID() async throws {
        let hub = FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date()))
        let center = try await startedInboxCenter(hub)
        let first = pressing(center, request)
        try await pollBounded({ hub.requests.count == 1 }, "pressed")
        hub.transport.settle(actionID: "act-1", .unknown)
        _ = await first.value
        XCTAssertEqual(center.rowState(row), .unknown)
        XCTAssertEqual(center.answered.values.map(\.request.pressID), [nil], "the unknown answer keeps no press id")
        await center.refresh(rows: [row])
        XCTAssertNil(center.rowState(row))

        let second = pressing(center, request)
        try await pollBounded({ hub.requests.count == 2 }, "pressed again")
        let ids = hub.requests.map(\.pressID)
        XCTAssertNotNil(ids[0])
        XCTAssertNotNil(ids[1])
        XCTAssertNotEqual(ids[0], ids[1], "a new press id")
        hub.transport.settle(actionID: "act-2", .applied(result: nil))
        _ = await second.value
    }

    /// A refusal other than `not_holder` recorded nothing (or `void`): its Retry is a new press.
    func testAnUnsupportedRefusalMintsANewPressIDOnRetry() async throws {
        let hub = FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date()))
        let center = try await startedInboxCenter(hub)
        let first = pressing(center, request)
        try await pollBounded({ hub.requests.count == 1 }, "pressed")
        hub.transport.settle(actionID: "act-1", .refused(code: .unsupported, sentence: "The press id belongs to another action."))
        _ = await first.value

        let rowRetry = try retry(center, row)
        let again = Task { await center.retry(rowRetry) }
        try await pollBounded({ hub.requests.count == 2 }, "the Retry sent")
        let ids = hub.requests.map(\.pressID)
        XCTAssertNotNil(ids[0])
        XCTAssertNotNil(ids[1])
        XCTAssertNotEqual(ids[0], ids[1], "the Retry is a new press")
        hub.transport.settle(actionID: "act-2", .applied(result: nil))
        _ = await again.value
    }

    /// Another Reply text is another press (`InboxPress.key`), never sent under the first one's id.
    func testAnEditedDraftIsANewPress() async throws {
        let hub = FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date()))
        let center = try await startedInboxCenter(hub)
        for (index, text) in ["Thanks, on it.", "Thanks, on it today."].enumerated() {
            let reply = ActRequest(
                requestID: "", target: request.target, verb: .replyPropose, params: ActParams(text: text, refKind: .inboxItem, refID: 301)
            )
            let press = pressing(center, reply)
            try await pollBounded({ hub.requests.count == index + 1 }, "proposed")
            hub.transport.settle(actionID: "act-\(index + 1)", .applied(result: nil))
            _ = await press.value
        }
        let ids = hub.requests.map(\.pressID)
        XCTAssertEqual(InboxPress.row(of: hub.requests[0]), InboxPress.row(of: hub.requests[1]), "one row")
        XCTAssertNotNil(ids[0])
        XCTAssertNotNil(ids[1])
        XCTAssertNotEqual(ids[0], ids[1])
    }

    // MARK: - Fix round 1 (#3277)

    /// A press refused `not_holder` here may still apply on the other hub: a direct press of the same thing (Run Now,
    /// a card verb) on the refused row is the same press, so it carries the kept press id.
    func testADirectPressOnANotHolderRefusalReusesItsPressID() async throws {
        let hub = FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date()))
        let center = try await startedInboxCenter(hub)
        center.resendNotHolder = { _, _ in false }
        let first = pressing(center, request)
        try await pollBounded({ hub.requests.count == 1 }, "pressed")
        hub.transport.settle(actionID: "act-1", notHolder)
        _ = await first.value
        let pressID = try XCTUnwrap(hub.requests[0].pressID)
        XCTAssertTrue(refused(center, row))

        let second = pressing(center, request)
        try await pollBounded({ hub.requests.count == 2 }, "pressed again")
        XCTAssertEqual(hub.requests[1].pressID, pressID, "the same press, sent again")
        hub.transport.settle(actionID: "act-2", .applied(result: nil))
        _ = await second.value
    }

    /// Edited input on a row holding a `not_holder` refusal is another press: a new press id.
    func testAnEditedPressOnANotHolderRefusalIsANewPress() async throws {
        let hub = FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date()))
        let center = try await startedInboxCenter(hub)
        center.resendNotHolder = { _, _ in false }
        func reply(_ text: String) -> ActRequest {
            ActRequest(requestID: "", target: request.target, verb: .replyPropose, params: ActParams(text: text, refKind: .inboxItem, refID: 301))
        }
        let first = pressing(center, reply("Thanks, on it."))
        try await pollBounded({ hub.requests.count == 1 }, "proposed")
        hub.transport.settle(actionID: "act-1", notHolder)
        _ = await first.value
        XCTAssertTrue(refused(center, InboxPress.row(of: reply(""))))

        let second = pressing(center, reply("Thanks, on it today."))
        try await pollBounded({ hub.requests.count == 2 }, "proposed again")
        let ids = hub.requests.map(\.pressID)
        XCTAssertNotNil(ids[0])
        XCTAssertNotNil(ids[1])
        XCTAssertNotEqual(ids[0], ids[1])
        hub.transport.settle(actionID: "act-2", .applied(result: nil))
        _ = await second.value
    }

    /// The row here reads busy only because its own reroute of the same press waits on the lease: nothing is on its
    /// way to this hub, so another hub's resend of that press is not counted as sent here.
    func testAResendOnARowOnlyReroutingThatPressIsNotSent() async throws {
        let hub = FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date()))
        let center = try await startedInboxCenter(hub)
        center.use(dismiss: { _ in }, retryUndelivered: { _ in })
        var waiting: CheckedContinuation<Bool, Never>?
        center.resendNotHolder = { _, _ in await withCheckedContinuation { waiting = $0 } }
        let pressed = ActRequest(requestID: "req-row", pressID: "press-row", target: request.target, verb: request.verb, params: request.params)
        center.receive(InboxReplicaSnapshot(actions: [try FakeInboxHub.notHolderRow(pressed, id: "act-row")]))
        try await pollBounded({ waiting != nil }, "the reroute waits")
        guard case .busy? = center.rowState(row) else {
            waiting?.resume(returning: false)
            return XCTFail("busy while the reroute waits")
        }
        let resent = await center.press(InboxPress.resent(pressed, requestID: "req-other-hub"), isResend: true)
        waiting?.resume(returning: false)
        XCTAssertFalse(resent, "a reroute wait delivers nothing here")
        XCTAssertEqual(hub.requests.count, 0)
    }

    /// The press applied on the other hub while this hub's queued reroute of it waits: the row is free at once, and
    /// the wait's end, unsent, says nothing (the press did apply).
    func testAPressAppliedElsewhereEndsTheRerouteWaitQuietly() async throws {
        let center = try await startedInboxCenter(FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date())))
        center.use(dismiss: { _ in }, retryUndelivered: { _ in })
        var dropped = 0
        center.queuedPressDropped = {
            dropped += 1
            return true
        }
        var waiting: CheckedContinuation<Bool, Never>?
        var ended = false
        center.resendNotHolder = { _, _ in
            let sent = await withCheckedContinuation { waiting = $0 }
            ended = true
            return sent
        }
        let pressed = ActRequest(requestID: "req-row", pressID: "press-row", target: request.target, verb: request.verb, params: request.params)
        center.receive(InboxReplicaSnapshot(actions: [try FakeInboxHub.notHolderRow(pressed, id: "act-row")]))
        try await pollBounded({ waiting != nil }, "the reroute waits")

        center.forgetPress("press-row")
        XCTAssertTrue(center.rerouting.isEmpty, "the reroute wait is let go")
        XCTAssertNil(center.rowState(row), "the row is free")
        waiting?.resume(returning: false)
        try await pollBounded({ ended }, "the wait ended")
        await Task.yield()
        XCTAssertEqual(dropped, 0, "no \"not applied\" line for a press that applied")
    }

    /// A press queued before press ids (its row names none) refused `not_holder`, its reroute ended unsent and the
    /// refusal kept with Retry: the press applied on the other hub under its request id (the reroute's press id)
    /// clears the row here too, so no Retry is left to send it again.
    func testForgetPressClearsAKeptRefusalOfARowWithoutPressID() async throws {
        let center = try await startedInboxCenter(FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date())))
        center.use(dismiss: { _ in }, retryUndelivered: { _ in })
        center.resendNotHolder = { _, _ in false }
        center.queuedPressDropped = { false }
        let legacy = ActRequest(requestID: "req-row", target: request.target, verb: request.verb, params: request.params)
        center.receive(InboxReplicaSnapshot(actions: [try FakeInboxHub.notHolderRow(legacy, id: "act-row")]))
        XCTAssertFalse(center.rerouting.isEmpty, "the reroute started")
        try await pollBounded({ center.rerouting.isEmpty }, "the reroute ended")
        XCTAssertTrue(refused(center, row), "the refusal kept with its Retry")

        center.forgetPress("req-row")
        XCTAssertNil(center.rowState(row), "the refusal of the applied press goes")
    }

    /// Spec §5 "App killed, relaunch": the first launch's reroute applied the press on the holder, the app died
    /// before the row here was dismissed; the relaunched center reroutes the old row again and the owner retries the
    /// newer Not delivered row of the same press. Both carry `p`: the press runs once.
    func testARelaunchRerouteAndAnOutboxRetryApplyOnce() async throws {
        let ledger = FakePressLedger()
        let pressed = ActRequest(requestID: "req-old", pressID: "press-p", target: request.target, verb: request.verb, params: request.params)
        let oldRow = try FakeInboxHub.notHolderRow(pressed, id: "act-old", at: Date(timeIntervalSinceNow: -60))
        let newer = ActRequest(requestID: "req-new", pressID: "press-p", target: request.target, verb: request.verb, params: request.params)
        let outboxRow = try FakeInboxHub.failedRow(newer, id: "act-new", reason: nil, message: nil, undelivered: true)

        for launch in 1 ... 2 {
            let center = try await startedInboxCenter(FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date())))
            let holder = FakeInboxHub(feed: DemoSeed.Inbox.feed(now: Date()))
            let holderCenter = try await startedInboxCenter(holder)
            var retried: [ActRequest] = []
            center.use(dismiss: { _ in }, retryUndelivered: { actionID in
                // The outbox sends the stored action again; the lease is on a hub that holds it now.
                if actionID == outboxRow.id, let stored = InboxPress.request(of: outboxRow) {
                    retried.append(stored)
                    _ = ledger.answer(stored, holder: true)
                }
            })
            center.resendNotHolder = { build, _ in await holderCenter.press(build, isResend: true) }
            center.receive(InboxReplicaSnapshot(actions: launch == 1 ? [oldRow] : [oldRow, outboxRow]))
            try await pollBounded({ holder.requests.count == 1 }, "launch \(launch): rerouted to the holder")
            XCTAssertEqual(holder.requests[0].pressID, "press-p")
            ledger.settle(holder, actionID: "act-1", holder.requests[0], holder: true)
            try await pollBounded({ center.rerouting.isEmpty }, "launch \(launch): the reroute ended")
            guard launch == 2 else { continue }
            guard case let .refused(_, .outbox(actionID, stored))? = center.rowState(row) else {
                return XCTFail("the newer Not delivered row, with its Retry: \(String(describing: center.rowState(row)))")
            }
            XCTAssertEqual(stored.pressID, "press-p")
            await center.retry(.outbox(actionID: actionID, stored))
            XCTAssertEqual(retried.map(\.pressID), ["press-p"])
        }
        XCTAssertEqual(ledger.applies("press-p"), 1, "two reroutes and an outbox Retry, one apply")
    }
}
