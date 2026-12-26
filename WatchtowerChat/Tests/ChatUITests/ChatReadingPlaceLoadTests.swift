#if os(macOS)
import AppKit
import ChatWire
import SwiftUI
import XCTest
@testable import ChatUI

/// A reading place or a search hit beyond the loaded messages (spec §5.4 rules 1 and 5), over the shared conversation
/// model: the pages it needs are loaded, a place at most 300 messages back and within 3 s of the opening, and a page that
/// comes late never moves the text.
@MainActor
final class ChatReadingPlaceLoadTests: HostedFeedTestCase {
    private var hand = ManualSchedule()
    private var suites: [String] = []
    private var client = FakeChatClient()
    private var modelClock = ManualClock()
    private var model: ChatConversationModel!
    private var composer: ChatComposerModel!
    private var earlierPageFailed = false

    override func tearDown() {
        suites.forEach { UserDefaults().removePersistentDomain(forName: $0) }
        suites = []
        model?.stop()
        super.tearDown()
    }

    // MARK: - The bench

    /// The conversation screen's feed without its composer: the model's own context, a reading place and the focus
    /// task keyed as `ChatConversationView` keys it.
    private struct ModelFeed: View {
        let model: ChatConversationModel
        let composer: ChatComposerModel
        let place: ChatReadingPlace?
        let earlierPageFailed: Bool
        let clock: ChatPlaceClock
        let frames: Frames

        var body: some View {
            var context = model.feedContext(composer: composer, partActions: ChatPartActions())
            context.readingPlace = place
            context.earlierPageFailed = earlierPageFailed
            context.onFocusApplied = { [model] in model.focusMessageID = nil }
            context.messageHeader = HostedFeedTestCase.marks(frames)
            return ChatFeedView(messages: model.messages, context: context, reader: model.readerSignals(of: composer))
                .environment(\.chatPlaceClock, clock)
                .task(id: model.focusKey) { await model.followFocus() }
        }
    }

    /// A new conversation model over a new client: one per opening of a loop's case.
    private func fresh(focusPatience: TimeInterval? = nil) {
        model?.stop()
        client = FakeChatClient()
        modelClock = ManualClock()
        model = ChatConversationModel(client: client, conversationID: 7, clock: modelClock)
        model.focusPatience = focusPatience
        composer = ChatComposerModel(conversation: model)
    }

    /// The fixtures' messages are written an hour before the tests' time.
    private var now: Date { ChatUIFixtures.date.addingTimeInterval(3_600 + hand.date.timeIntervalSince1970) }

    private var clock: ChatPlaceClock {
        ChatPlaceClock(schedule: hand.schedule) { [hand] in
            ChatUIFixtures.date.addingTimeInterval(3_600 + hand.date.timeIntervalSince1970)
        }
    }

    private func makeStore() throws -> ChatReadingPlaceStore {
        let name = "ChatReadingPlaceLoadTests.\(UUID().uuidString)"
        suites.append(name)
        return ChatReadingPlaceStore(defaults: try XCTUnwrap(UserDefaults(suiteName: name)), scope: "test", schedule: hand.schedule)
    }

    /// The reader left message `item`'s top at the view's top.
    private func keep(_ item: Int64, newest: Int64, in store: ChatReadingPlaceStore) {
        store.keep(ChatReadingPlaceRecord(item: "m\(item)", hidden: 0, newest: "m\(newest)", atEnd: false, savedAt: now),
                   for: "a")
    }

    private func open(_ store: ChatReadingPlaceStore?) throws -> Hosted {
        let frames = Frames()
        let place = store.map { ChatReadingPlace(key: "a", store: $0) }
        return try host(ModelFeed(model: model, composer: composer, place: place, earlierPageFailed: earlierPageFailed,
                                  clock: clock, frames: frames), frames: frames)
    }

    private func close(_ feed: Hosted) {
        feed.window.contentView = NSView()
        settle()
    }

    /// The pages asked for and the jumps they lead to have landed.
    private func land(_ feed: Hosted) {
        for _ in 0..<3 { settle() }
        settleUntilStill(feed)
    }

    private func chat(_ ids: [Int64], hasMore: Bool) -> ChatFeed {
        ChatFeed(conversation: ChatUIFixtures.feed(messages: []).conversation, messages: ids.map(Self.message), hasMore: hasMore)
    }

    private func chat(_ ids: ClosedRange<Int64>, hasMore: Bool) -> ChatFeed {
        chat(Array(ids), hasMore: hasMore)
    }

    nonisolated private static func message(_ id: Int64) -> ChatFeed.Message {
        ChatUIFixtures.message(id, role: id.isMultiple(of: 2) ? "user" : "assistant", text: "Message \(id)")
    }

    /// Written after the feed opened.
    private func live(_ id: Int64) -> ChatFeed.Message {
        ChatFeed.Message(id: id, role: "assistant", text: "Message \(id)", status: "complete", createdAt: now.addingTimeInterval(1))
    }

    /// The engine's page: the 60 messages of `history` before the one asked.
    nonisolated private static func page(_ op: ChatOperation, of history: [Int64]) -> ChatEcho {
        guard case let .page(_, before) = op else { return .applied(.none) }
        let older = history.filter { $0 < before }
        let ids = older.suffix(60)
        return .applied(.page(ChatPage(messages: ids.map(message), hasMore: older.count > ids.count)))
    }

    /// Every page from `history`, each behind `gate` when there is one.
    private func serve(_ history: [Int64], gate: Gate? = nil) {
        for _ in 0..<10 {
            client.respond { op in
                await gate?.wait()
                return Self.page(op, of: history)
            }
        }
    }

    private var pagesAsked: Int {
        client.ops.filter { if case .page = $0 { true } else { false } }.count
    }

    private func viewTop(_ feed: Hosted) -> CGFloat {
        feed.window.frame.height - (feed.window.contentView?.frame.height ?? 0)
    }

    private func assertAtPlace(_ id: String, in feed: Hosted, _ why: String = "", line: UInt = #line) throws {
        let top = try XCTUnwrap(feed.top(id), "\(id) is not laid out \(why)", line: line)
        XCTAssertEqual(top, viewTop(feed), accuracy: 2, why, line: line)
        XCTAssertGreaterThan(feed.fromEnd, 0, "not at the end \(why)", line: line)
    }

    private func assertAtEnd(_ feed: Hosted, _ why: String = "", line: UInt = #line) {
        XCTAssertEqual(feed.fromEnd, 0, accuracy: 1, why, line: line)
    }

    private func isShown(_ id: String, in feed: Hosted) -> Bool {
        shown(feed, from: viewTop(feed), to: feed.window.frame.height)[id] != nil
    }

    override func setUp() async throws {
        try await super.setUp()
        fresh()
    }

    // MARK: - A place further back

    func testAPlaceFourPagesBackIsLoadedAndShown() throws {
        let store = try makeStore()
        keep(51, newest: 300, in: store)
        serve(Array(1...300))
        model.store.apply(.snapshot(chat(241...300, hasMore: true)))
        let feed = try open(store)
        land(feed)
        XCTAssertEqual(pagesAsked, 4)
        try assertAtPlace("m51", in: feed)
    }

    func testAtMostThreeHundredAreLoaded() throws {
        let store = try makeStore()
        keep(100, newest: 500, in: store)
        serve(Array(1...500))
        model.store.apply(.snapshot(chat(441...500, hasMore: true)))
        let feed = try open(store)
        land(feed)
        XCTAssertEqual(pagesAsked, 4, "300 loaded: no fifth page")
        XCTAssertEqual(model.messages.count, 300)
        assertAtEnd(feed)
    }

    func testADeletedPlaceOpensAtTheEnd() throws {
        let store = try makeStore()
        keep(151, newest: 400, in: store)
        serve(Array(1...400).filter { $0 != 151 })
        model.store.apply(.snapshot(chat(361...400, hasMore: true)))
        let feed = try open(store)
        land(feed)
        XCTAssertEqual(pagesAsked, 4, "the fourth page reaches past message 151: no further page")
        XCTAssertTrue(model.hasEarlier)
        assertAtEnd(feed)
        hand.advance(1)
        settle()
        XCTAssertEqual(store.record(for: "a")?.atEnd, true, "the next capture replaces the record")
    }

    func testAFailedPageKeepsTheRecord() throws {
        let store = try makeStore()
        keep(200, newest: 300, in: store)
        client.respond { _ in .refused(code: "internal", message: "") }
        model.store.apply(.snapshot(chat(241...300, hasMore: true)))
        let feed = try open(store)
        land(feed)
        XCTAssertEqual(pagesAsked, 1)
        assertAtEnd(feed)
        hand.advance(5)
        settle()
        XCTAssertEqual(store.record(for: "a")?.item, "m200")
        let shown = try XCTUnwrap(model.feed)
        model.store.apply(.snapshot(ChatFeed(conversation: shown.conversation, messages: model.messages + [live(301)],
                                             hasMore: true)))
        settle()
        hand.advance(5)
        settle()
        XCTAssertEqual(store.record(for: "a")?.item, "m200", "also after a new message")
        close(feed)

        serve(Array(1...301))
        let again = try open(store)
        land(again)
        XCTAssertEqual(pagesAsked, 2, "the next opening asks again")
        try assertAtPlace("m200", in: again)
    }

    /// The host takes its "Load earlier messages" row away after a failed page: the page is there all the same.
    func testAFailedPageWithNoRowToOfferItKeepsTheRecord() throws {
        let store = try makeStore()
        keep(200, newest: 300, in: store)
        client.respond { _ in .refused(code: "internal", message: "") }
        model.store.apply(.snapshot(chat(241...300, hasMore: false)))
        earlierPageFailed = true
        let feed = try open(store)
        land(feed)
        XCTAssertEqual(pagesAsked, 1, "the opening asks once")
        hand.advance(5)
        settle()
        XCTAssertEqual(store.record(for: "a")?.item, "m200")
    }

    func testAPageThatAddsNothingEndsTheLoading() throws {
        let store = try makeStore()
        keep(200, newest: 300, in: store)
        for _ in 0..<2 {
            client.respond { _ in .applied(.page(ChatPage(messages: [Self.message(241)], hasMore: true))) }
        }
        model.store.apply(.snapshot(chat(241...300, hasMore: true)))
        let feed = try open(store)
        land(feed)
        XCTAssertEqual(pagesAsked, 1)
        let shown = try XCTUnwrap(model.feed)
        model.store.apply(.snapshot(ChatFeed(conversation: shown.conversation, messages: shown.messages + [live(301)],
                                             hasMore: true)))
        land(feed)
        XCTAssertEqual(pagesAsked, 1, "a new message does not start it again")
        assertAtEnd(feed)
        XCTAssertEqual(store.record(for: "a")?.item, "m200", "the record stays")
    }

    func testFifteenSecondsAtTheEndReplaceAnUnreachedPlace() throws {
        let store = try makeStore()
        keep(200, newest: 300, in: store)
        client.respond { _ in .refused(code: "internal", message: "") }
        model.store.apply(.snapshot(chat(241...300, hasMore: true)))
        let feed = try open(store)
        land(feed)
        hand.advance(14)
        settle()
        XCTAssertEqual(store.record(for: "a")?.item, "m200")
        hand.advance(2)
        settle()
        XCTAssertEqual(store.record(for: "a")?.atEnd, true)
    }

    // MARK: - A page that comes late

    func testLoadingNeverMovesAReaderWhoActed() throws {
        for act in ["scrolled", "sent", "typed"] {
            fresh()
            let store = try makeStore()
            keep(200, newest: 300, in: store)
            let gate = Gate()
            serve(Array(1...300), gate: gate)
            model.store.apply(.snapshot(chat(241...300, hasMore: true)))
            let feed = try open(store)
            land(feed)
            XCTAssertEqual(pagesAsked, 1, act)
            switch act {
            case "scrolled": scroll(feed, up: 300)
            case "sent": model.countOwnSend()
            default: composer.typedDraft = "x"
            }
            land(feed)
            let before = shown(feed, from: viewTop(feed), to: feed.window.frame.height).mapValues(\.minY)
            XCTAssertFalse(before.isEmpty, act)
            Task { await gate.release() }
            land(feed)
            XCTAssertEqual(model.messages.first?.id, 181, "\(act): the page came")
            for (id, top) in before {
                XCTAssertEqual(try XCTUnwrap(feed.top(id), "\(act): \(id)"), top, accuracy: 2, "\(act): \(id) stays")
            }
            XCTAssertEqual(pagesAsked, 1, "\(act): no further page")
            close(feed)
        }
    }

    func testNoJumpAfterThreeSeconds() throws {
        let store = try makeStore()
        keep(200, newest: 300, in: store)
        let gate = Gate()
        serve(Array(1...300), gate: gate)
        model.store.apply(.snapshot(chat(241...300, hasMore: true)))
        let feed = try open(store)
        land(feed)
        hand.advance(3.1)
        Task { await gate.release() }
        land(feed)
        XCTAssertEqual(model.messages.first?.id, 181, "the page came")
        assertAtEnd(feed)
        XCTAssertEqual(store.record(for: "a")?.item, "m200", "the record stays")
    }

    /// Where the rows in view are.
    private func rowsInView(_ feed: Hosted) -> [String: CGFloat] {
        shown(feed, from: viewTop(feed), to: feed.window.frame.height).mapValues(\.minY)
    }

    private func assertStill(_ before: [String: CGFloat], in feed: Hosted, _ why: String = "", line: UInt = #line) throws {
        XCTAssertFalse(before.isEmpty, why, line: line)
        for (id, top) in before {
            XCTAssertEqual(try XCTUnwrap(feed.top(id), "\(why) \(id)", line: line), top, accuracy: 2, "\(why) \(id) stays", line: line)
        }
    }

    func testPagesGoOnAfterThreeSecondsAndServeTheNextOpening() throws {
        let store = try makeStore()
        keep(100, newest: 300, in: store)
        let first = Gate(), second = Gate()
        for gate in [first, second] {
            client.respond { op in
                await gate.wait()
                return Self.page(op, of: Array(1...300))
            }
        }
        serve(Array(1...300))
        model.store.apply(.snapshot(chat(241...300, hasMore: true)))
        let feed = try open(store)
        land(feed)
        let before = rowsInView(feed)
        hand.advance(3.1)
        Task { await first.release() }
        land(feed)
        XCTAssertEqual(pagesAsked, 2, "asked for after the 3 s")
        try assertStill(before, in: feed)
        assertAtEnd(feed)

        let shown = try XCTUnwrap(model.feed)
        model.store.apply(.snapshot(ChatFeed(conversation: shown.conversation, messages: shown.messages + [live(301)], hasMore: true)))
        land(feed)
        assertAtEnd(feed, "a new message is followed")
        XCTAssertTrue(isShown("m301", in: feed))
        let followed = rowsInView(feed)
        Task { await second.release() }
        land(feed)
        XCTAssertEqual(model.messages.first?.id, 61)
        XCTAssertEqual(pagesAsked, 3, "the page with message 100 is the last")
        try assertStill(followed, in: feed)
        assertAtEnd(feed)
        hand.advance(5)
        settle()
        XCTAssertEqual(store.record(for: "a")?.item, "m100", "the record stays")
        close(feed)

        let again = try open(store)
        land(again)
        XCTAssertEqual(pagesAsked, 3, "the pages are there")
        try assertAtPlace("m100", in: again)
    }

    /// Nobody asked for these pages: the feed and the composer say nothing of one that fails.
    func testAFailedPageOfThePlaceShowsNothing() throws {
        for isLate in [false, true] {
            fresh()
            let store = try makeStore()
            keep(20, newest: 300, in: store)
            let first = Gate(), second = Gate()
            client.respond { op in
                await first.wait()
                return Self.page(op, of: Array(1...300))
            }
            client.respond { _ in
                await second.wait()
                return .refused(code: "internal", message: "")
            }
            model.store.apply(.snapshot(chat(241...300, hasMore: true)))
            let feed = try open(store)
            land(feed)
            if isLate { hand.advance(3.1) }
            Task { await first.release() }
            land(feed)
            XCTAssertEqual(pagesAsked, 2)
            let before = rowsInView(feed)
            Task { await second.release() }
            land(feed)
            XCTAssertNil(model.notice, "late: \(isLate)")
            try assertStill(before, in: feed, "late: \(isLate)")
            assertAtEnd(feed)
            close(feed)
        }
    }

    func testPagesAfterThreeSecondsStopAtThreeHundred() throws {
        let store = try makeStore()
        keep(100, newest: 500, in: store)
        let gate = Gate()
        serve(Array(1...500), gate: gate)
        model.store.apply(.snapshot(chat(441...500, hasMore: true)))
        let feed = try open(store)
        land(feed)
        let before = rowsInView(feed)
        hand.advance(3.1)
        Task { await gate.release() }
        land(feed)
        XCTAssertEqual(pagesAsked, 4)
        XCTAssertEqual(model.messages.count, 300)
        try assertStill(before, in: feed)
        assertAtEnd(feed)
        hand.advance(1)
        settle()
        XCTAssertEqual(store.record(for: "a")?.atEnd, true, "the next capture replaces the record")
    }

    func testPagesAfterThreeSecondsStopWhenTheReaderActsOrStays() throws {
        for act in ["scrolled", "sent", "typed", "stayed"] {
            fresh()
            let store = try makeStore()
            keep(20, newest: 300, in: store)
            let first = Gate(), second = Gate()
            for gate in [first, second] {
                client.respond { op in
                    await gate.wait()
                    return Self.page(op, of: Array(1...300))
                }
            }
            serve(Array(1...300))
            model.store.apply(.snapshot(chat(241...300, hasMore: true)))
            let feed = try open(store)
            land(feed)
            hand.advance(3.1)
            Task { await first.release() }
            land(feed)
            XCTAssertEqual(pagesAsked, 2, act)
            switch act {
            case "scrolled": scroll(feed, up: 300)
            case "sent": model.countOwnSend()
            case "typed": composer.typedDraft = "x"
            default: hand.advance(15)
            }
            land(feed)
            let before = rowsInView(feed)
            Task { await second.release() }
            land(feed)
            XCTAssertEqual(model.messages.first?.id, 121, "\(act): the page on its way came")
            XCTAssertEqual(pagesAsked, 2, "\(act): no further page")
            try assertStill(before, in: feed, act)
            if act == "stayed" { XCTAssertEqual(store.record(for: "a")?.atEnd, true) }
            // The reader's own paging at the top goes on from there.
            Task { await model.loadEarlier() }
            land(feed)
            XCTAssertEqual(model.messages.first?.id, 61, act)
            XCTAssertEqual(pagesAsked, 3, "\(act): only the reader's page")
            close(feed)
        }
    }

    func testSomeoneElsesTurnDuringALoadMovesNobody() throws {
        let store = try makeStore()
        keep(200, newest: 300, in: store)
        let gate = Gate()
        serve(Array(1...300), gate: gate)
        model.store.apply(.snapshot(chat(241...300, hasMore: true)))
        let feed = try open(store)
        land(feed)
        // Another device's turn starts while the page is on its way.
        let conversation = ChatUIFixtures.feed(messages: [], lease: ChatFeed.Lease(owner: "desktop", turnID: "t")).conversation
        model.store.apply(.snapshot(ChatFeed(conversation: conversation, messages: model.messages + [live(301)], hasMore: true)))
        land(feed)
        Task { await gate.release() }
        land(feed)
        try assertAtPlace("m200", in: feed, "the page brings the place")
        let fresh = try XCTUnwrap(model.feed)
        model.store.apply(.snapshot(ChatFeed(conversation: conversation, messages: fresh.messages + [live(302)], hasMore: true)))
        land(feed)
        try assertAtPlace("m200", in: feed, "the turn's reply leaves the reader where it is")
    }

    func testAPageOfAnEarlierOpeningIsIgnored() throws {
        let store = try makeStore()
        keep(200, newest: 300, in: store)
        let gate = Gate()
        serve(Array(1...300), gate: gate)
        model.store.apply(.snapshot(chat(241...300, hasMore: true)))
        let first = try open(store)
        land(first)
        close(first)
        let second = try open(store)
        land(second)
        XCTAssertEqual(pagesAsked, 1, "the second opening waits for the same page")
        Task { await gate.release() }
        land(second)
        try assertAtPlace("m200", in: second)
        XCTAssertEqual(pagesAsked, 1)
    }

    // MARK: - The iPhone's kept copy, then a fresh feed without the place

    /// The reader read messages 241-300 to the end and left. The chat opens again from the kept copy, at its end and still
    /// long enough for a capture. Returns the row the reader left at the top and where it was.
    private func openKeptCopy(_ store: ChatReadingPlaceStore) throws -> (feed: Hosted, item: String, top: CGFloat) {
        model.store.apply(.snapshot(chat(241...300, hasMore: true)))
        let read = try open(store)
        land(read)
        hand.advance(1)
        close(read)
        XCTAssertEqual(store.record(for: "a")?.atEnd, true)
        fresh()
        model.store.apply(.keptCopy(chat(241...300, hasMore: true)))
        let feed = try open(store)
        land(feed)
        assertAtEnd(feed, "the copy brought nothing new")
        hand.advance(1)
        settle()
        let item = try XCTUnwrap(store.record(for: "a")?.item)
        return (feed, item, try XCTUnwrap(feed.top(item)))
    }

    func testAFreshFeedWithoutThePlaceLoadsBackToIt() throws {
        let store = try makeStore()
        let (feed, item, top) = try openKeptCopy(store)
        let gate = Gate()
        serve(Array(1...460), gate: gate)
        // 160 missed messages: the tower's 60 do not reach the copy, so the model drops the copy's rows.
        model.store.apply(.snapshot(chat(401...460, hasMore: true)))
        land(feed)
        XCTAssertEqual(model.messages.first?.id, 401)
        XCTAssertEqual(pagesAsked, 1)
        assertAtEnd(feed, "the end is shown while the pages load")
        hand.advance(1)
        settle()
        XCTAssertEqual(store.record(for: "a")?.newest, "m300", "no capture at the end replaces the record")
        Task { await gate.release() }
        land(feed)
        XCTAssertEqual(pagesAsked, 2, "341-400, then 281-340 with the place")
        XCTAssertEqual(try XCTUnwrap(feed.top(item)), top, accuracy: 2, "the text last seen, where it was")
        XCTAssertGreaterThan(feed.fromEnd, 0)
    }

    /// The window slid by a few messages: the copy's newer rows are still there, its place is not.
    func testAFreshFeedThatOverlapsTheCopyLoadsBackToThePlaceToo() throws {
        let store = try makeStore()
        keep(245, newest: 300, in: store)
        serve(Array(1...320))
        model.store.apply(.keptCopy(chat(241...300, hasMore: true)))
        let feed = try open(store)
        land(feed)
        try assertAtPlace("m245", in: feed)
        model.store.apply(.snapshot(chat(261...320, hasMore: true)))
        land(feed)
        XCTAssertEqual(pagesAsked, 1)
        try assertAtPlace("m245", in: feed, "loaded again")
    }

    /// A capture before the fresh feed replaced the record the chat opened with. Pages that come after the 3 s go on
    /// for the next opening only while the store holds the record the load began with: that is the captured one.
    func testAFreshFeedLoadsBackAfterACaptureToo() throws {
        let store = try makeStore()
        keep(245, newest: 295, in: store)
        let gate = Gate()
        serve(Array(1...460), gate: gate)
        model.store.apply(.keptCopy(chat(241...300, hasMore: true)))
        let feed = try open(store)
        land(feed)
        hand.advance(1)
        settle()
        XCTAssertEqual(store.record(for: "a")?.newest, "m300", "captured")
        model.store.apply(.snapshot(chat(401...460, hasMore: true)))
        land(feed)
        XCTAssertEqual(pagesAsked, 1)
        hand.advance(3)
        Task { await gate.release() }
        land(feed)
        XCTAssertEqual(pagesAsked, 3, "the pages go on for the next opening")
        assertAtEnd(feed, "too late to move")
        XCTAssertEqual(model.messages.first?.id, 221, "the place is loaded")
    }

    func testAFreshFeedWhosePageFailsKeepsThePlaceForTheNextOpening() throws {
        for (why, echo) in [("failed", ChatEcho.refused(code: "internal", message: "")),
                            ("offline", .refused(code: ChatConversationModel.unreachableCode, message: ""))] {
            fresh()
            let store = try makeStore()
            let (feed, item, top) = try openKeptCopy(store)
            client.respond { _ in echo }
            model.store.apply(.snapshot(chat(341...400, hasMore: true)))
            land(feed)
            XCTAssertEqual(pagesAsked, 1, why)
            assertAtEnd(feed, why)
            XCTAssertNil(model.notice, why)
            hand.advance(5)
            settle()
            XCTAssertEqual(store.record(for: "a")?.newest, "m300", why)
            close(feed)
            serve(Array(1...400))
            let again = try open(store)
            land(again)
            XCTAssertEqual(try XCTUnwrap(again.top(item), why), top, accuracy: 2, why)
            close(again)
        }
    }

    func testAFreshFeedsPageNeverMovesAReaderWhoScrolled() throws {
        let store = try makeStore()
        let (feed, _, _) = try openKeptCopy(store)
        let gate = Gate()
        serve(Array(1...400), gate: gate)
        model.store.apply(.snapshot(chat(341...400, hasMore: true)))
        land(feed)
        XCTAssertEqual(pagesAsked, 1)
        scroll(feed, up: 300)
        land(feed)
        let before = rowsInView(feed)
        Task { await gate.release() }
        land(feed)
        XCTAssertEqual(model.messages.first?.id, 281, "the page came")
        XCTAssertEqual(pagesAsked, 1)
        try assertStill(before, in: feed)
    }

    func testAChatClosedWhileTheFreshFeedsPageLoadsOpensAtThePlace() throws {
        let store = try makeStore()
        let (feed, item, top) = try openKeptCopy(store)
        let gate = Gate()
        serve(Array(1...400), gate: gate)
        model.store.apply(.snapshot(chat(341...400, hasMore: true)))
        land(feed)
        hand.advance(1)
        settle()
        close(feed)
        XCTAssertEqual(store.record(for: "a")?.newest, "m300")
        let again = try open(store)
        land(again)
        Task { await gate.release() }
        land(again)
        XCTAssertEqual(try XCTUnwrap(again.top(item)), top, accuracy: 2)
        XCTAssertEqual(pagesAsked, 1)
    }

    func testAFreshFeedMoreThanThreeHundredPastThePlaceEndsAtTheEnd() throws {
        let store = try makeStore()
        let (feed, _, _) = try openKeptCopy(store)
        serve(Array(1...760))
        model.store.apply(.snapshot(chat(701...760, hasMore: true)))
        land(feed)
        XCTAssertEqual(pagesAsked, 4)
        XCTAssertEqual(model.messages.count, 300)
        assertAtEnd(feed)
        hand.advance(1)
        settle()
        XCTAssertEqual(store.record(for: "a")?.newest, "m760", "the end is the place now")
    }

    /// The reader has been at the copy's end for longer than the 3 s: no late jump, and the next opening goes to the place.
    func testAFreshFeedAfterThreeSecondsKeepsThePlaceForTheNextOpening() throws {
        let store = try makeStore()
        let (feed, item, top) = try openKeptCopy(store)
        serve(Array(1...400))
        hand.advance(3)
        model.store.apply(.snapshot(chat(341...400, hasMore: true)))
        land(feed)
        assertAtEnd(feed)
        hand.advance(5)
        settle()
        assertAtEnd(feed)
        XCTAssertEqual(pagesAsked, 0)
        XCTAssertEqual(store.record(for: "a")?.newest, "m300")
        close(feed)
        let again = try open(store)
        land(again)
        XCTAssertEqual(try XCTUnwrap(again.top(item)), top, accuracy: 2)
    }

    // MARK: - A search hit further back

    func testGivingUpAHitLeavesANewerOne() {
        model.focusMessageID = 30
        let context = model.feedContext(composer: composer, partActions: ChatPartActions())
        model.focusMessageID = 50
        context.onFocusAbandoned?()
        XCTAssertEqual(model.focusMessageID, 50)
        model.feedContext(composer: composer, partActions: ChatPartActions()).onFocusAbandoned?()
        XCTAssertNil(model.focusMessageID)
    }

    func testADeletedHitIsGivenUp() throws {
        serve(Array(1...300).filter { $0 != 55 })
        model.focusMessageID = 55
        model.store.apply(.snapshot(chat(241...300, hasMore: true)))
        let feed = try open(nil)
        land(feed)
        XCTAssertEqual(pagesAsked, 4)
        XCTAssertNil(model.focusMessageID)
        assertAtEnd(feed)
    }

    func testAHitOnAnotherBranchIsGivenUp() throws {
        // The message the page was asked before left the active branch.
        client.respond { _ in .applied(.page(ChatPage(messages: [], hasMore: false))) }
        model.focusMessageID = 200
        model.store.apply(.snapshot(chat(241...300, hasMore: true)))
        let feed = try open(nil)
        land(feed)
        XCTAssertEqual(pagesAsked, 1)
        XCTAssertNil(model.focusMessageID)
        assertAtEnd(feed)
    }

    func testAHitWhosePageFailsIsGivenUp() throws {
        client.respond { _ in .refused(code: "internal", message: "") }
        model.focusMessageID = 200
        model.store.apply(.snapshot(chat(241...300, hasMore: true)))
        let feed = try open(nil)
        land(feed)
        XCTAssertEqual(pagesAsked, 1)
        XCTAssertNil(model.focusMessageID)
        assertAtEnd(feed)
        // The hit's message comes after all: nothing goes to it.
        model.store.apply(.snapshot(chat(181...300, hasMore: true)))
        land(feed)
        assertAtEnd(feed)
    }

    func testAHitNewerThanTheCopyWaitsForTheMacsFeed() throws {
        fresh(focusPatience: 30)
        serve(Array(1...150))
        model.focusMessageID = 140
        model.store.apply(.keptCopy(chat(41...100, hasMore: true)))
        let feed = try open(nil)
        land(feed)
        XCTAssertEqual(pagesAsked, 0, "the copy alone judges nothing")
        XCTAssertEqual(model.focusMessageID, 140)
        model.store.apply(.snapshot(chat(61...120, hasMore: true)))
        land(feed)
        XCTAssertEqual(pagesAsked, 0)
        XCTAssertEqual(model.focusMessageID, 140, "a feed still older than the hit")
        model.store.apply(.snapshot(chat(91...150, hasMore: true)))
        land(feed)
        XCTAssertTrue(isShown("m140", in: feed))
        XCTAssertGreaterThan(feed.fromEnd, 0)
        XCTAssertEqual(pagesAsked, 0)
    }

    /// Over the real screen, whose task starts again on every first id it sees: the copy's page moves it back, the empty
    /// page before that one puts it where it was. The order of its asks is not fixed here;
    /// `testAHeldPageThenAnEmptyOneOfAKeptCopyWaitsForTheMacsFeed` is the deterministic guard.
    func testTheScreenDoesNotPageAKeptCopyAgainByItsOwnPaging() throws {
        fresh(focusPatience: 30)
        let gate = Gate()
        for _ in 0..<10 {
            client.respond { op in
                guard case .page(_, 241) = op else {
                    await gate.wait()
                    return .applied(.page(ChatPage(messages: [], hasMore: false)))
                }
                return .applied(.page(ChatPage(messages: (181...240).map(Self.message), hasMore: true)))
            }
        }
        model.store.apply(.keptCopy(chat(241...300, hasMore: true)))
        let screen = ChatConversationView(conversation: model, composer: composer, partActions: ChatPartActions(),
                                          attachButton: nil, onPasteData: nil, composerFiles: nil, focusMessageID: 140)
        let feed = try host(screen, frames: Frames())
        land(feed)
        XCTAssertEqual(model.messages.first?.id, 181, "the screen has seen the copy's page")
        Task { await gate.release() }
        land(feed)
        XCTAssertEqual(model.messages.first?.id, 241)
        XCTAssertEqual(pagesAsked, 2)
        XCTAssertEqual(model.focusMessageID, 140, "it waits for the Mac's feed")
        model.store.apply(.snapshot(chat(131...300, hasMore: true)))
        land(feed)
        XCTAssertEqual(pagesAsked, 2)
        XCTAssertGreaterThan(feed.fromEnd, 0, "the feed went to the hit")
    }

    /// Fix round 1 F7 (#3456): the screen's own `.task(id: readKey) { markRead() }`. The kept copy opens at its end, and
    /// the fresh feed brings replies missed before the opening and moves to the place: none of them is marked read until
    /// the reader reaches the end.
    func testTheScreenMarksNothingReadAboveTheEnd() throws {
        let store = try makeStore()
        store.keep(ChatReadingPlaceRecord(item: "m300", hidden: 0, newest: "m300", atEnd: true, savedAt: now), for: "a")
        model.store.apply(.keptCopy(chat(241...300, hasMore: true)))
        let screen = ChatConversationView(conversation: model, composer: composer, partActions: ChatPartActions(),
                                          attachButton: nil, onPasteData: nil, composerFiles: nil, focusMessageID: nil,
                                          readingPlace: ChatReadingPlace(key: "a", store: store))
            .environment(\.chatPlaceClock, clock)
        let feed = try host(screen, frames: Frames())
        land(feed)
        assertAtEnd(feed, "the copy brought nothing new")
        model.store.apply(.snapshot(chat(241...320, hasMore: true)))
        land(feed)
        XCTAssertGreaterThan(feed.fromEnd, 0, "at the place, above the missed replies")
        let reads = {
            self.client.ops.compactMap { op -> Int64? in
                if case let .read(_, id) = op { id } else { nil }
            }
        }
        XCTAssertFalse(reads().contains { $0 > 300 }, "nothing past the copy is read: \(reads())")
        let clip = feed.scroll.contentView
        clip.scroll(to: .zero)
        feed.scroll.reflectScrolledClipView(clip)
        land(feed)
        XCTAssertEqual(reads().last, 319, "the end reached: the newest reply is read")
    }

    func testAHitWithNothingLoadedIsNotJudged() throws {
        model.focusMessageID = 140
        model.store.apply(.snapshot(chat([], hasMore: true)))
        let feed = try open(nil)
        land(feed)
        XCTAssertEqual(pagesAsked, 0)
        XCTAssertEqual(model.focusMessageID, 140)
    }

    func testAHitIsGivenUpAfterThePatience() throws {
        fresh(focusPatience: 30)
        model.focusMessageID = 140
        model.store.apply(.keptCopy(chat(41...100, hasMore: true)))
        let feed = try open(nil)
        land(feed)
        modelClock.advance(by: .seconds(29))
        land(feed)
        XCTAssertEqual(model.focusMessageID, 140)
        modelClock.advance(by: .seconds(1))
        land(feed)
        XCTAssertNil(model.focusMessageID)
        assertAtEnd(feed)
    }

    func testAPageRefusedOfflineIsAskedForAgainOnReconnect() throws {
        for reconnects in [true, false] {
            fresh(focusPatience: 30)
            model.reachability = .offline(reason: "Away")
            client.respond { _ in .refused(code: "unreachable", message: "Away") }
            serve(Array(1...300))
            model.focusMessageID = 200
            model.store.apply(.snapshot(chat(241...300, hasMore: true)))
            let feed = try open(nil)
            land(feed)
            XCTAssertEqual(pagesAsked, 1)
            XCTAssertEqual(model.focusMessageID, 200, "offline is no failure")
            modelClock.advance(by: .seconds(10))
            land(feed)
            if reconnects {
                model.reachability = .connected
                land(feed)
                XCTAssertEqual(pagesAsked, 2, "asked once more")
                XCTAssertTrue(isShown("m200", in: feed))
            } else {
                XCTAssertEqual(model.focusMessageID, 200)
                modelClock.advance(by: .seconds(20))
                land(feed)
                XCTAssertNil(model.focusMessageID, "offline until 30 s: given up")
                XCTAssertEqual(pagesAsked, 1)
                assertAtEnd(feed)
            }
            close(feed)
        }
    }

    func testOnTheMacTheFirstSnapshotJudges() throws {
        model.focusMessageID = 140
        let feed = try open(nil)
        land(feed)
        XCTAssertEqual(model.focusMessageID, 140, "nothing loaded yet")
        model.store.apply(.snapshot(chat(41...100, hasMore: false)))
        land(feed)
        XCTAssertNil(model.focusMessageID)
        XCTAssertEqual(pagesAsked, 0)
        assertAtEnd(feed)
    }
}
#endif
