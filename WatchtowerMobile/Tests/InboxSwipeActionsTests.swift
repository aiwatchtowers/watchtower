import Foundation
import WatchtowerInterface
import XCTest
@testable import WatchtowerMobile

/// The list's swipe table (Inbox redesign spec §3, mockup final.html §5): an approval only opens, a thread row
/// replies and snoozes that row alone (P3b), a due reminder is done or snoozed, any other card is marked read or
/// done where it has Done; nothing the row or its detail does not offer, nothing only the Mac sends.
@MainActor
final class InboxSwipeActionsTests: XCTestCase {
    typealias Seed = DemoSeed.Inbox

    /// A fixed afternoon: Today and the snooze ends never depend on when the test runs.
    private let now: Date = {
        var parts = DateComponents(year: 2026, month: 11, day: 28, hour: 15)
        parts.timeZone = .current
        return Calendar.current.date(from: parts) ?? Date(timeIntervalSince1970: 1_795_000_000)
    }()

    private func entries(_ feed: Feed) -> [InboxListEntry] {
        InboxListModel(feed: feed, filter: .all, platform: .phone, hidden: InboxHiddenRows(), now: now, expanding: [])
            .groups.flatMap(\.entries)
    }

    private func entry(_ id: String, in feed: Feed) throws -> InboxListEntry {
        try XCTUnwrap(entries(feed).first { $0.id == id }, "no row \(id)")
    }

    private func card(_ id: String, in feed: Feed, grants: Grants = .all) throws -> InboxCardModel {
        let card = try XCTUnwrap(feed.cards.first { $0.id == id })
        return InboxCardModel(card: card, platform: .phone, grants: grants, blocksReadable: true, now: now)
    }

    /// The request a `.send` swipe makes, under request_id "r".
    private func sent(_ press: InboxSwipePress?) throws -> ActRequest {
        guard case let .send(build)? = press else {
            XCTFail("not a send: \(String(describing: press))")
            throw CancellationError()
        }
        return build("r")
    }

    func testApprovalHasNoApproveSwipe() throws {
        let feed = Seed.feed(now: now)
        for id in [Seed.slackProposal, Seed.replyProposal, "a103"] {
            let row = try entry(id, in: feed)
            XCTAssertEqual(row.cardClass, .approval, "the class comes from the shared model, never re-derived here")
            let model = try card(id, in: feed)
            XCTAssertEqual(InboxSwipeActions.leading(row, card: model), [.open], id)
            XCTAssertEqual(InboxSwipeActions.trailing(row, card: model), [], id)
            guard case let .open(route)? = InboxSwipeActions.press(.open, row, card: model, now: now) else {
                return XCTFail("Open pushes the card")
            }
            XCTAssertEqual(route, .card(id), "its content is seen in the card before Approve")
        }
        // No row of the table, approval or not, approves, rejects or retries a proposal from a swipe.
        for row in entries(feed) {
            let model = try card(row.cardID, in: feed)
            for swipe in InboxSwipeActions.leading(row, card: model) + InboxSwipeActions.trailing(row, card: model) {
                guard case let .send(build)? = InboxSwipeActions.press(swipe, row, card: model, now: now) else { continue }
                let request = build("r")
                XCTAssertNotEqual(request.verb, .approval, "\(row.id) \(swipe)")
                XCTAssertFalse([.approve, .reject, .notNow].contains(request.params.refVerb), "\(row.id) \(swipe)")
            }
        }
    }

    func testWaitingForMeRowSwipes() throws {
        let feed = Seed.feed(now: now)
        let row = try entry("\(Seed.waitingForMe)#inbox_item:301", in: feed)
        let model = try card(Seed.waitingForMe, in: feed)
        XCTAssertEqual(InboxSwipeActions.leading(row, card: model), [.reply])
        XCTAssertEqual(InboxSwipeActions.trailing(row, card: model), [.snooze])

        // Reply opens the reply sheet on that row; its Propose is `reply_propose` on the row's ref (C19).
        guard case let .reply(ref)? = InboxSwipeActions.press(.reply, row, card: model, now: now) else {
            return XCTFail("Reply opens the sheet")
        }
        XCTAssertEqual(ref.key, "inbox_item:301")
        let reply = ref.replyRequest(text: "On it", cardID: model.id, requestID: "r")
        XCTAssertEqual(reply.verb, .replyPropose)
        XCTAssertEqual(reply.target, Seed.waitingForMe)
        XCTAssertEqual(reply.params.refKind, .inboxItem)
        XCTAssertEqual(reply.params.refID, 301)

        // Snooze is the row's `ref` snooze for a day, never the card's own done/dismiss (P3b).
        let snooze = try sent(InboxSwipeActions.press(.snooze, row, card: model, now: now))
        XCTAssertEqual(snooze.verb, .ref)
        XCTAssertEqual(snooze.target, Seed.waitingForMe)
        XCTAssertEqual(snooze.params.refKind, .inboxItem)
        XCTAssertEqual(snooze.params.refID, 301)
        XCTAssertEqual(snooze.params.refVerb, .snooze)
        XCTAssertEqual(snooze.params.until, InboxSnooze.day.until(from: now))
        XCTAssertNil(snooze.params.contentHash, "a row press, not the card's drawn version")
        XCTAssertEqual(InboxSwipeActions.pressRows(row, card: model), ["inbox_item:301"], "the press shows on the row alone")

        // A row with a reply already waiting, or a phone that may not type, offers no Reply: never a dead swipe.
        var waiting = feed
        if let index = waiting.cards.firstIndex(where: { $0.id == Seed.waitingForMe }) {
            waiting.cards[index].refFacts = waiting.cards[index].refFacts.map { facts in
                var facts = facts
                if facts.id == 301 { facts.replyWaiting = true }
                return facts
            }
        }
        let replied = try entry("\(Seed.waitingForMe)#inbox_item:301", in: waiting)
        XCTAssertEqual(InboxSwipeActions.leading(replied, card: try card(Seed.waitingForMe, in: waiting)), [])
        let noTyping = try card(Seed.waitingForMe, in: feed, grants: Grants(permissions: true, typing: false))
        XCTAssertEqual(InboxSwipeActions.leading(row, card: noTyping), [])
        XCTAssertEqual(InboxSwipeActions.trailing(row, card: noTyping), [.snooze])
    }

    func testReminderSwipes() throws {
        let feed = Seed.feed(now: now)
        let row = try entry("r104", in: feed)
        XCTAssertEqual(row.cardClass, .reminder)
        let model = try card("r104", in: feed)
        XCTAssertEqual(InboxSwipeActions.leading(row, card: model), [.done])
        XCTAssertEqual(InboxSwipeActions.trailing(row, card: model), [.snooze])
        let done = try sent(InboxSwipeActions.press(.done, row, card: model, now: now))
        XCTAssertEqual(done.verb, .ref)
        XCTAssertEqual(done.params.refKind, .reminder)
        XCTAssertEqual(done.params.refID, 104)
        XCTAssertEqual(done.params.refVerb, .done)
        let snooze = try sent(InboxSwipeActions.press(.snooze, row, card: model, now: now))
        XCTAssertEqual(snooze.params.refVerb, .snooze)
        XCTAssertEqual(snooze.params.until, InboxSnooze.hour.until(from: now), "a reminder snoozes for an hour")
        XCTAssertEqual(InboxSwipeActions.pressRows(row, card: model), ["reminder:104"], "hidden through its ref row, as its card hides it")
    }

    /// A card that is neither an approval, a thread row nor a reminder: Mark as Read while unread (the tower has
    /// no unread verb, so a read card offers no Mark as Unread), Done only where the card's screen has Done.
    func testReadCardOffersNoMarkUnread() throws {
        let feed = Seed.feed(now: now)
        let roundup = try entry(Seed.roundup, in: feed)
        let roundupCard = try card(Seed.roundup, in: feed)
        XCTAssertEqual(InboxSwipeActions.leading(roundup, card: roundupCard), [.markRead])
        XCTAssertEqual(InboxSwipeActions.trailing(roundup, card: roundupCard), [.done], "an artifact's screen has Done")
        let read = try sent(InboxSwipeActions.press(.markRead, roundup, card: roundupCard, now: now))
        XCTAssertEqual(read.verb, .read)
        XCTAssertEqual(read.target, Seed.roundup)
        XCTAssertEqual(read.params.contentHash, roundupCard.card.contentHash, "it marks the drawn version")
        let done = try sent(InboxSwipeActions.press(.done, roundup, card: roundupCard, now: now))
        XCTAssertEqual(done.verb, .done)
        XCTAssertEqual(InboxSwipeActions.pressRows(roundup, card: roundupCard), [Seed.roundup, "\(Seed.roundup)@read"])

        // The brief marks read; it has no Done.
        let brief = try entry(Seed.brief, in: feed)
        let briefCard = try card(Seed.brief, in: feed)
        XCTAssertEqual(InboxSwipeActions.leading(brief, card: briefCard), [.markRead])
        XCTAssertEqual(InboxSwipeActions.trailing(brief, card: briefCard), [])

        // Once read: nothing on the leading edge (no Mark as Unread on the wire), Done stays.
        var readFeed = feed
        readFeed.cards = readFeed.cards.map { card in
            var card = card
            card.unread = false
            return card
        }
        XCTAssertEqual(InboxSwipeActions.leading(try entry(Seed.roundup, in: readFeed), card: try card(Seed.roundup, in: readFeed)), [])
        XCTAssertEqual(InboxSwipeActions.trailing(try entry(Seed.roundup, in: readFeed), card: try card(Seed.roundup, in: readFeed)), [.done])
        XCTAssertEqual(InboxSwipeActions.leading(try entry(Seed.brief, in: readFeed), card: try card(Seed.brief, in: readFeed)), [])
    }

    func testMacOnlyActionNeverASwipe() throws {
        var feed = Seed.feed(now: now)
        // A Watchman night and Track my threads: the tower marks neither read, and neither has Done.
        feed.cards.append(Seed.card(
            "watchman", Seed.rootID, .legacy, "Watchman", source: "Tonight · 4 decided", at: now.addingTimeInterval(-600), unread: true,
            legacy: LegacySection(kind: .watchman, items: [], attention: [], history: [], historyMore: false, dayTitle: "")
        ))
        if let tracks = feed.cards.firstIndex(where: { $0.id == Seed.tracks }) { feed.cards[tracks].unread = true }
        for id in ["watchman", Seed.tracks] {
            let row = try entry(id, in: feed)
            let model = try card(id, in: feed)
            XCTAssertEqual(InboxSwipeActions.leading(row, card: model), [], "\(id): no read the tower would refuse")
            XCTAssertEqual(InboxSwipeActions.trailing(row, card: model), [], id)
        }

        // Every swipe of every row is a press the phone sends, with or without grants: an Open, a Reply the row
        // offers, a row verb from its own menu (its enabled buttons), or the card's read and Done.
        for grants in [Grants.all, Grants(permissions: false, typing: false)] {
            for row in entries(feed) {
                let model = try card(row.cardID, in: feed, grants: grants)
                for swipe in InboxSwipeActions.leading(row, card: model) + InboxSwipeActions.trailing(row, card: model) {
                    switch InboxSwipeActions.press(swipe, row, card: model, now: now) {
                    case .open?:
                        XCTAssertEqual(swipe, .open)
                    case let .reply(ref)?:
                        XCTAssertTrue(ref.canReply, "\(row.id): Reply only where the row offers it")
                    case let .send(build)?:
                        let request = build("r")
                        if request.verb == .ref {
                            let ref = try XCTUnwrap(model.refRows.first { $0.facts.id == request.params.refID })
                            XCTAssertTrue(ref.menu.contains(try XCTUnwrap(request.params.refVerb)), "\(row.id) \(swipe)")
                        } else {
                            XCTAssertTrue([ActVerb.read, .done].contains(request.verb), "\(row.id) \(swipe)")
                        }
                    case nil:
                        XCTFail("\(row.id): \(swipe) offered with nothing behind it")
                    }
                }
            }
        }
        let noTyping = try card(Seed.waitingForMe, in: feed, grants: Grants(permissions: false, typing: false))
        XCTAssertFalse(
            entries(feed).filter { $0.cardID == Seed.waitingForMe }.contains { InboxSwipeActions.leading($0, card: noTyping).contains(.reply) },
            "Reply needs the typing grant"
        )
    }

    /// A row whose press is stuck keeps a way out on the row: Refresh when it could not be confirmed or its read waits
    /// for its card, the named Retry of the same action when it was not delivered; a press queued in the outbox has
    /// none (its line explains it), and a refusal leaves the table's swipes live.
    func testBlockedRowOffersItsWayOut() {
        let done = ActRequest(requestID: "r", target: "o1", verb: .ref, params: ActParams(refKind: .inboxItem, refID: 7, refVerb: .resolve))
        XCTAssertNil(InboxSwipeActions.recovery(.busy(done), awaitsCard: false),
                     "queued in the outbox (the Mac asleep): the outbox line explains it, no Refresh")
        XCTAssertEqual(InboxSwipeActions.recovery(.busy(done), awaitsCard: true), .refresh, "a read the hub applied, its card not yet")
        XCTAssertEqual(InboxSwipeActions.recovery(.unknown, awaitsCard: false), .refresh)
        XCTAssertEqual(InboxSwipeActions.recovery(.refused("Not delivered", .outbox(actionID: "a1", done)), awaitsCard: false),
                       .retry(title: "Retry Done", .outbox(actionID: "a1", done)))
        XCTAssertNil(InboxSwipeActions.recovery(.refused("Refused", .resend(done, dismiss: nil)), awaitsCard: false))
        XCTAssertNil(InboxSwipeActions.recovery(nil, awaitsCard: false))
        XCTAssertEqual(InboxRowRecovery.refresh.title, "Refresh")
    }

    func testSwipeTitlesAndTones() {
        XCTAssertEqual(InboxSwipe.allCases.map(InboxSwipeActions.title), ["Open", "Reply", "Later", "Done", "Mark as Read"])
        XCTAssertEqual(InboxSwipe.allCases.map(InboxSwipeActions.tone), [.blue, .blue, .gray, .green, .blue])
    }
}
