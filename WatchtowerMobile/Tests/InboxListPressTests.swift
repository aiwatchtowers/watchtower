import Foundation
import WatchtowerDesign
import WatchtowerInterface
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// A swipe press on a list row across a tower restart (Inbox redesign spec, failure table "Card or swipe press"):
/// the client re-sends the same idempotency key, and the row shows pressed until its own card says otherwise —
/// read, gone or redrawn, or two card publishes that still draw it unread; never on another card's change.
@MainActor
final class InboxListPressTests: XCTestCase {
    typealias Seed = DemoSeed.Inbox

    private let now: Date = {
        var parts = DateComponents(year: 2026, month: 11, day: 28, hour: 15)
        parts.timeZone = .current
        return Calendar.current.date(from: parts) ?? Date(timeIntervalSince1970: 1_795_000_000)
    }()

    /// The client's link to the hub: the first `inbox.act` drops the connection (the tower restarting mid-act),
    /// before it is sent or — with `afterSend` — once the hub has recorded it, its answer lost; every request_id
    /// the client sent is kept.
    final class DroppingLink: TowerTransport, @unchecked Sendable {
        private let inner: HubTransport
        private let afterSend: (@Sendable () -> Bool)?
        private let lock = NSLock()
        private var sent: [String] = []
        private var drops = 1

        init(_ inner: HubTransport, afterSend: (@Sendable () -> Bool)? = nil) {
            self.inner = inner
            self.afterSend = afterSend
        }

        var actRequestIDs: [String] { lock.withLock { sent } }

        func call(_ request: Request) async throws -> Response {
            if request.command == TowerCommand.inboxAct.rawValue {
                let id = request.params.flatMap { try? JSONDecoder().decode(ActRequest.self, from: $0.data) }?.requestID ?? ""
                let drop = lock.withLock { () -> Bool in
                    sent.append(id)
                    drops -= 1
                    return drops >= 0
                }
                if drop, let afterSend {
                    // The hub records the act; the connection drops before its answer (the call's task ends).
                    let inner = inner
                    let call = Task { try await inner.call(request) }
                    // The hub's recording runs off this task: wait for it with real time, not only yields. If it
                    // never comes, the test's own wait for the record fails; a failure from here could land in a
                    // later test.
                    _ = await awaitBounded(until: afterSend)
                    call.cancel()
                    throw TowerTransportError.down
                }
                if drop { throw TowerTransportError.down }
            }
            return try await inner.call(request)
        }

        func watch(_ request: Request) -> AsyncThrowingStream<ChangedEvent, Error> {
            inner.watch(request)
        }
    }

    private func isBusy(_ state: InboxRowState?) -> Bool {
        if case .busy? = state { return true }
        return false
    }

    /// The tower recorded the act, then dropped before answering: the re-send carries the same request_id, waits for
    /// that same action, and the hub holds one action.
    func testPressRetriesSameIdempotencyKeyAfterRestart() async throws {
        let feed = Seed.feed(now: now)
        let clock = ManualTestClock()
        let hub = FakeInboxHub(feed: feed)
        let link = DroppingLink(hub.transport) { hub.requests.count == 1 }
        let center = InboxCenter(transport: hub.transport, clock: clock, link: link)
        center.start()
        addTeardownBlock { @MainActor in center.stop() }
        try await pollBounded({ center.feed != nil }, "the first feed read")
        let (entry, model) = try roundup(feed)
        let rows = InboxSwipeActions.pressRows(entry, card: model)
        guard case let .send(build)? = InboxSwipeActions.press(.markRead, entry, card: model, now: now) else {
            return XCTFail("Mark as Read sends")
        }
        let press = Task { await center.press(build) }

        try await pollBounded({ link.actRequestIDs.count == 1 && hub.requests.count == 1 }, "the hub recorded it, its answer lost")
        XCTAssertTrue(isBusy(InboxSwipeActions.state(rows, center: center)), "pressed while the tower is away")
        try await pollBounded({ clock.hasSleeper(within: .seconds(1)) }, "the client waits to reconnect")
        clock.advance(by: .seconds(1))
        try await pollBounded({ link.actRequestIDs.count == 2 }, "the re-send")
        XCTAssertEqual(link.actRequestIDs[0], link.actRequestIDs[1], "the same idempotency key")
        XCTAssertEqual(hub.requests.count, 1, "the re-send waits for the recorded action: one action")
        XCTAssertTrue(isBusy(InboxSwipeActions.state(rows, center: center)))

        hub.transport.settle(actionID: "act-1", .applied(result: nil))
        await press.value
        XCTAssertTrue(isBusy(InboxSwipeActions.state(rows, center: center)), "pressed until its card says otherwise")
        XCTAssertEqual(hub.requests.count, 1, "never a second action")
    }

    /// The connection dropped before the act left: the re-send after the reconnect carries the same request_id.
    func testPressDroppedBeforeTheHubRetriesSameIdempotencyKey() async throws {
        let feed = Seed.feed(now: now)
        let clock = ManualTestClock()
        let hub = FakeInboxHub(feed: feed)
        let link = DroppingLink(hub.transport)
        let center = InboxCenter(transport: hub.transport, clock: clock, link: link)
        center.start()
        addTeardownBlock { @MainActor in center.stop() }
        try await pollBounded({ center.feed != nil }, "the first feed read")

        let (entry, model) = try roundup(feed)
        let rows = InboxSwipeActions.pressRows(entry, card: model)
        guard case let .send(build)? = InboxSwipeActions.press(.markRead, entry, card: model, now: now) else {
            return XCTFail("Mark as Read sends")
        }
        let press = Task { await center.press(build) }

        // The tower went away with the act: the row shows pressed while the client reconnects.
        try await pollBounded({ link.actRequestIDs.count == 1 }, "the first send dropped")
        XCTAssertTrue(isBusy(InboxSwipeActions.state(rows, center: center)), "pressed while the tower is away")
        XCTAssertEqual(hub.requests.count, 0, "nothing reached the hub")
        try await pollBounded({ clock.hasSleeper(within: .seconds(1)) }, "the client waits to reconnect")
        clock.advance(by: .seconds(1))

        // Back: the same press goes again under the same request_id, and the hub gets one action.
        try await pollBounded({ hub.requests.count == 1 }, "the re-send reached the hub")
        XCTAssertEqual(link.actRequestIDs.count, 2)
        XCTAssertEqual(link.actRequestIDs[0], link.actRequestIDs[1], "the retry carries the same idempotency key")
        XCTAssertEqual(hub.requests[0].requestID, link.actRequestIDs[0])
        XCTAssertEqual(hub.requests[0].verb, .read)
        XCTAssertTrue(isBusy(InboxSwipeActions.state(rows, center: center)))

        // Applied: the row stays pressed; one card publish that still draws it unread changes nothing.
        hub.transport.settle(actionID: "act-1", .applied(result: nil))
        await press.value
        XCTAssertTrue(isBusy(InboxSwipeActions.state(rows, center: center)), "pressed until the feed says otherwise")
        var reads = center.reads
        center.cardsPublished()
        try await pollBounded({ center.reads > reads }, "the same feed read again")
        XCTAssertTrue(isBusy(InboxSwipeActions.state(rows, center: center)), "one publish still drawing it unread keeps it")

        var read = feed
        if let index = read.cards.firstIndex(where: { $0.id == Seed.roundup }) { read.cards[index].unread = false }
        hub.publish(read)
        center.cardsPublished()
        try await pollBounded({ center.feed?.cards.first { $0.id == Seed.roundup }?.unread == false }, "the changed feed read")
        XCTAssertNil(InboxSwipeActions.state(rows, center: center), "the feed says it is read")
        XCTAssertEqual(hub.requests.count, 1, "never a second action")
    }

    // MARK: - Settling a read on its own card

    private func roundup(_ feed: Feed) throws -> (InboxListEntry, InboxCardModel) {
        let entry = try XCTUnwrap(
            InboxListModel(feed: feed, filter: .all, platform: .phone, hidden: InboxHiddenRows(), now: now)
                .groups.flatMap(\.entries).first { $0.id == Seed.roundup }
        )
        let card = try XCTUnwrap(feed.cards.first { $0.id == Seed.roundup })
        return (entry, InboxCardModel(card: card, platform: .phone, grants: .all, blocksReadable: true, now: now))
    }

    /// A center whose Mark as Read on the unread roundup the hub applied with `result`; the row's press rows.
    private func appliedRead(result: String = "{}") async throws -> (InboxCenter, FakeInboxHub, [String]) {
        let feed = Seed.feed(now: now)
        let hub = FakeInboxHub(feed: feed)
        // The center's transport holds the hub weakly: it lives as long as the test.
        addTeardownBlock { withExtendedLifetime(hub) {} }
        let center = try await startedInboxCenter(hub)
        let (entry, model) = try roundup(feed)
        guard case let .send(build)? = InboxSwipeActions.press(.markRead, entry, card: model, now: now) else {
            XCTFail("Mark as Read sends")
            throw CancellationError()
        }
        let press = Task { await center.press(build) }
        try await pollBounded({ hub.requests.count == 1 }, "the read queued")
        hub.transport.settle(actionID: "act-1", .applied(result: Data(result.utf8)))
        await press.value
        return (center, hub, InboxSwipeActions.pressRows(entry, card: model))
    }

    private func feed(_ change: (inout InboxCard) -> Void, card id: String = Seed.roundup) -> Feed {
        var feed = Seed.feed(now: now)
        if let index = feed.cards.firstIndex(where: { $0.id == id }) { change(&feed.cards[index]) }
        return feed
    }

    func testAlreadyReadDoesNotWait() async throws {
        let (center, _, rows) = try await appliedRead(result: #"{"already": true}"#)
        XCTAssertNil(InboxSwipeActions.state(rows, center: center), "read already: nothing will change, nothing to wait for")
    }

    func testAnotherCardsChangeKeepsTheWait() async throws {
        let (center, _, rows) = try await appliedRead()
        XCTAssertTrue(isBusy(InboxSwipeActions.state(rows, center: center)))
        center.apply(feed({ $0.unread = false }, card: Seed.brief))
        XCTAssertTrue(isBusy(InboxSwipeActions.state(rows, center: center)), "the brief changed, not this card")
    }

    func testItsCardReadGoneOrRedrawnClearsTheWait() async throws {
        let (read, _, rows) = try await appliedRead()
        read.apply(feed { $0.unread = false })
        XCTAssertNil(InboxSwipeActions.state(rows, center: read), "the card reads as read")

        let (gone, _, _) = try await appliedRead()
        var without = Seed.feed(now: now)
        without.cards.removeAll { $0.id == Seed.roundup }
        gone.apply(without)
        XCTAssertNil(InboxSwipeActions.state(rows, center: gone), "the card is gone")

        let (redrawn, _, _) = try await appliedRead()
        redrawn.apply(feed { $0.contentHash = "hash-o205-v2" })
        XCTAssertNil(InboxSwipeActions.state(rows, center: redrawn), "a new version: the hub drew it again")
    }

    func testTwoPublishesStillUnreadClearTheWait() async throws {
        let (center, _, rows) = try await appliedRead()
        var reads = center.reads
        center.cardsPublished()
        try await pollBounded({ center.reads > reads }, "the first publish read")
        XCTAssertTrue(isBusy(InboxSwipeActions.state(rows, center: center)), "one publish still drawing it unread keeps it")
        reads = center.reads
        center.cardsPublished()
        try await pollBounded({ center.reads > reads }, "the second publish read")
        XCTAssertNil(InboxSwipeActions.state(rows, center: center), "two publishes still draw it unread: the hub wins")
    }

    /// A row's Refresh clears that row alone: its read wait goes, another row's Didn't confirm stays.
    func testRowRefreshLeavesAnotherRowsDidntConfirm() async throws {
        let (center, hub, rows) = try await appliedRead()
        let feed = Seed.feed(now: now)
        let card = try XCTUnwrap(feed.cards.first { $0.id == Seed.waitingForMe })
        let model = InboxCardModel(card: card, platform: .phone, grants: .all, blocksReadable: true, now: now)
        let ping = try XCTUnwrap(model.refRows.first { $0.facts.id == 301 })
        let reply = Task { await InboxReplySheet.send("On it", center: center, cardID: card.id, row: ping) }
        try await pollBounded({ hub.requests.count == 2 }, "the reply queued")
        hub.transport.settle(actionID: "act-2", .unknown)
        await reply.value
        XCTAssertEqual(center.rowState(ping.key), .unknown, "the reply's Didn't confirm")

        await center.refresh(rows: rows)
        XCTAssertNil(InboxSwipeActions.state(rows, center: center), "the read's own Refresh drops its wait")
        XCTAssertEqual(center.rowState(ping.key), .unknown, "another row's Didn't confirm is never forgotten by it")
    }

    /// The card was redrawn (a new hash, still unread) before the read's answer came: the wait would hang on a version
    /// the press never marked, so none is kept and the new row is not busy.
    func testARedrawnCardBeforeTheAnswerIsNotBusy() async throws {
        let feed = Seed.feed(now: now)
        let hub = FakeInboxHub(feed: feed)
        addTeardownBlock { withExtendedLifetime(hub) {} }
        let center = try await startedInboxCenter(hub)
        let (entry, model) = try roundup(feed)
        guard case let .send(build)? = InboxSwipeActions.press(.markRead, entry, card: model, now: now) else {
            return XCTFail("Mark as Read sends")
        }
        let press = Task { await center.press(build) }
        try await pollBounded({ hub.requests.count == 1 }, "the read queued")
        center.apply(self.feed { $0.contentHash = "hash-o205-v2" })
        hub.transport.settle(actionID: "act-1", .applied(result: nil))
        await press.value
        XCTAssertNil(InboxSwipeActions.state(InboxSwipeActions.pressRows(entry, card: model), center: center))
    }

    // MARK: - Didn't confirm: each Refresh forgets its own press

    /// A press the hub answered `unknown`, on a center over `hub`.
    private func unknownPress(_ center: InboxCenter, _ hub: FakeInboxHub, _ request: @escaping @Sendable (String) -> ActRequest) async throws {
        let sent = hub.requests.count
        let press = Task { await center.press(request) }
        try await pollBounded({ hub.requests.count == sent + 1 }, "the press queued")
        hub.transport.settle(actionID: "act-\(sent + 1)", .unknown)
        await press.value
    }

    /// Run now, a decision and a reply could not be confirmed: the Run now banner's and the decision card's Refresh
    /// each forget their own press only, so the reply is never sent again unchecked.
    func testABannersRefreshKeepsAnotherDidntConfirm() async throws {
        let feed = Seed.feed(now: now)
        let hub = FakeInboxHub(feed: feed)
        let center = try await startedInboxCenter(hub)
        let roundup = try XCTUnwrap(feed.cards.first { $0.id == Seed.roundup })
        let roundupModel = InboxCardModel(card: roundup, platform: .phone, grants: .all, blocksReadable: true, now: now)
        let slack = try XCTUnwrap(feed.cards.first { $0.id == Seed.slackProposal })
        let waiting = try XCTUnwrap(feed.cards.first { $0.id == Seed.waitingForMe })
        let ping = try XCTUnwrap(
            InboxCardModel(card: waiting, platform: .phone, grants: .all, blocksReadable: true, now: now).refRows.first { $0.facts.id == 301 }
        )
        try await unknownPress(center, hub) { roundupModel.request(.runNow, requestID: $0) }
        try await unknownPress(center, hub) {
            ActRequest(requestID: $0, target: Seed.slackProposal, verb: .approval, params: ActParams(approvalVerb: .approve, argsSHA256: "args-101"))
        }
        try await unknownPress(center, hub) { ping.replyRequest(text: "On it", cardID: waiting.id, requestID: $0) }
        XCTAssertEqual([center.rowState(roundup.id), center.rowState(Seed.slackProposal), center.rowState(ping.key)], [.unknown, .unknown, .unknown])

        XCTAssertEqual(InboxUnconfirmedCard.refreshRows(roundup), [roundup.id])
        await center.refresh(rows: InboxUnconfirmedCard.refreshRows(roundup))
        XCTAssertNil(center.rowState(roundup.id), "Run now's banner forgets Run now")
        XCTAssertEqual(center.rowState(Seed.slackProposal), .unknown)
        XCTAssertEqual(center.rowState(ping.key), .unknown)

        XCTAssertEqual(InboxApprovalCard.refreshRows(slack), [Seed.slackProposal])
        await center.refresh(rows: InboxApprovalCard.refreshRows(slack))
        XCTAssertNil(center.rowState(Seed.slackProposal), "the decision's Refresh forgets the decision")
        XCTAssertEqual(center.rowState(ping.key), .unknown, "the reply's Didn't confirm stays: it is never re-sent unchecked")
    }

    /// A brief's plan item whose Check could not be confirmed offers its own Refresh, on its row and in its row
    /// screen's bar; it forgets that item's press alone.
    func testAPlanItemsUnknownCheckOffersItsRefresh() async throws {
        let feed = Seed.feed(now: now)
        let hub = FakeInboxHub(feed: feed)
        let center = try await startedInboxCenter(hub)
        let waiting = try XCTUnwrap(feed.cards.first { $0.id == Seed.waitingForMe })
        let ping = try XCTUnwrap(
            InboxCardModel(card: waiting, platform: .phone, grants: .all, blocksReadable: true, now: now).refRows.first { $0.facts.id == 301 }
        )
        try await unknownPress(center, hub) { ping.replyRequest(text: "On it", cardID: waiting.id, requestID: $0) }

        let brief = try XCTUnwrap(feed.cards.first { $0.id == Seed.brief })
        let model = InboxCardModel(card: brief, platform: .phone, grants: .all, blocksReadable: true, now: now)
        let item = try XCTUnwrap(model.refRows.first { $0.facts.id == 403 })
        try await unknownPress(center, hub) { item.request(.check, cardID: brief.id, requestID: $0) }
        let actions = InboxRefRowActions(center: center, card: model, now: now, onReply: { _ in }, openURL: { _ in })
        let state = actions(ArtifactRef(kind: .planItem, id: 403))
        XCTAssertEqual(state.error, InboxText.didntConfirmPhone)
        XCTAssertEqual(state.retry?.title, InboxText.refresh, "on the brief's row")
        XCTAssertEqual(InboxRowDetailView.retryTitle(state), InboxText.refresh, "and in its row screen's bar")

        state.retry?.action()
        try await pollBounded({ center.rowState(item.key) == nil }, "the item's Refresh forgets its press")
        XCTAssertEqual(center.rowState(ping.key), .unknown, "another row's Didn't confirm stays")
    }

    /// A due reminder whose Done could not be confirmed: its card offers the row's Refresh as its one button, never
    /// Done and Snooze that would send nothing; Refresh forgets that press alone.
    func testAnUnconfirmedReminderOffersItsRefresh() async throws {
        let feed = Seed.feed(now: now)
        let hub = FakeInboxHub(feed: feed)
        let center = try await startedInboxCenter(hub)
        let card = try XCTUnwrap(feed.cards.first { $0.id == "r104" })
        let model = InboxCardModel(card: card, platform: .phone, grants: .all, blocksReadable: true, now: now)
        let row = try XCTUnwrap(model.refRows.first)
        XCTAssertFalse(InboxReminderCard.offersOnlyItsRecovery(center.rowState(row.key)), "Done and Snooze while nothing is pending")
        try await unknownPress(center, hub) { row.request(.done, cardID: card.id, requestID: $0) }

        XCTAssertTrue(InboxReminderCard.offersOnlyItsRecovery(center.rowState(row.key)))
        let drawn = InboxRefRowActions(center: center, card: model, now: now, onReply: { _ in }, openURL: { _ in })(
            ArtifactRef(kind: .reminder, id: row.facts.id)
        )
        XCTAssertEqual(drawn.retry?.title, InboxText.refresh)
        drawn.retry?.action()
        try await pollBounded({ center.rowState(row.key) == nil }, "Refresh forgets the reminder's press")
        XCTAssertFalse(InboxReminderCard.offersOnlyItsRecovery(nil))
        let done = row.request(.done, cardID: card.id, requestID: "r")
        XCTAssertTrue(InboxReminderCard.offersOnlyItsRecovery(.refused("Not delivered", .outbox(actionID: "a1", done))))
        XCTAssertFalse(InboxReminderCard.offersOnlyItsRecovery(.refused("Refused", .resend(done, dismiss: nil))))
    }
}
