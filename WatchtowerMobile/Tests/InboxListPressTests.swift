import Foundation
import WatchtowerInterface
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// A swipe press on a list row across a tower restart (Inbox redesign spec, failure table "Card or swipe press"):
/// the client re-sends the same idempotency key, and the row shows pressed until the feed says otherwise.
@MainActor
final class InboxListPressTests: XCTestCase {
    typealias Seed = DemoSeed.Inbox

    private let now: Date = {
        var parts = DateComponents(year: 2026, month: 11, day: 28, hour: 15)
        parts.timeZone = .current
        return Calendar.current.date(from: parts) ?? Date(timeIntervalSince1970: 1_795_000_000)
    }()

    /// The client's link to the hub: the first `inbox.act` drops the connection before it is sent (the tower
    /// restarting mid-act); every request_id the client sent is kept.
    final class DroppingLink: TowerTransport, @unchecked Sendable {
        private let inner: HubTransport
        private let lock = NSLock()
        private var sent: [String] = []
        private var drops = 1

        init(_ inner: HubTransport) {
            self.inner = inner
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

    func testPressRetriesSameIdempotencyKeyAfterRestart() async throws {
        let feed = Seed.feed(now: now)
        let clock = ManualTestClock()
        let hub = FakeInboxHub(feed: feed)
        let link = DroppingLink(hub.transport)
        let center = InboxCenter(transport: hub.transport, clock: clock, link: link)
        center.start()
        addTeardownBlock { @MainActor in center.stop() }
        try await pollBounded({ center.feed != nil }, "the first feed read")

        let entry = try XCTUnwrap(
            InboxListModel(feed: feed, filter: .all, platform: .phone, hidden: InboxHiddenRows(), now: now)
                .groups.flatMap(\.entries).first { $0.id == Seed.roundup }
        )
        let card = try XCTUnwrap(feed.cards.first { $0.id == Seed.roundup })
        let model = InboxCardModel(card: card, platform: .phone, grants: .all, blocksReadable: true, now: now)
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

        // Applied: the row stays pressed until the feed changes; the same feed again changes nothing.
        hub.transport.settle(actionID: "act-1", .applied(result: nil))
        await press.value
        XCTAssertTrue(isBusy(InboxSwipeActions.state(rows, center: center)), "pressed until the feed says otherwise")
        var reads = center.reads
        center.cardsPublished()
        try await pollBounded({ center.reads > reads }, "the same feed read again")
        XCTAssertTrue(isBusy(InboxSwipeActions.state(rows, center: center)), "an unchanged feed does not settle it")

        var read = feed
        if let index = read.cards.firstIndex(where: { $0.id == Seed.roundup }) { read.cards[index].unread = false }
        hub.publish(read)
        center.cardsPublished()
        try await pollBounded({ center.feed?.cards.first { $0.id == Seed.roundup }?.unread == false }, "the changed feed read")
        XCTAssertNil(InboxSwipeActions.state(rows, center: center), "the feed says it is read")
        XCTAssertEqual(hub.requests.count, 1, "never a second action")
    }
}
