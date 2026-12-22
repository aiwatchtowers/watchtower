#if os(macOS)
import AppKit
import ChatWire
import SwiftUI
import XCTest
@testable import ChatUI

/// The feed opens at its bottom and scrolls about as cheaply as its bare rows. Cost is counted in retired
/// instructions, which a loaded machine does not skew, and compared between two views in one run, never against a
/// fixed figure.
@MainActor
final class ChatFeedScrollCostTests: XCTestCase {
    private var windows: [NSWindow] = []

    override func tearDown() {
        windows.forEach { $0.close() }
        windows = []
        super.tearDown()
    }

    private static func messages(_ count: Int) -> [ChatFeed.Message] {
        (1...Int64(count)).map { id in
            let owner = id.isMultiple(of: 2)
            let text = owner
                ? "Вопрос \(id): почему скролл тормозит в `ChatFeedView` и что с этим делать?"
                : """
                ## Ответ \(id)

                Короткий абзац с **жирным**, `inline code` и [ссылкой](https://example.com). Ещё немного текста, \
                чтобы строка переносилась и было похоже на реальный ответ агента в чате.

                - пункт один с `кодом`
                - пункт два, подлиннее, чтобы тоже переносился на следующую строку в узкой колонке
                - пункт три

                ```swift
                let rows = ChatFeedLayout.rows(messages: messages, actions: [], cache: cache)
                for row in rows { print(row.id) }
                ```

                Итог: \(String(repeating: "слово ", count: Int(id % 7) * 6))
                """
            return ChatUIFixtures.message(id, role: owner ? "user" : "assistant", text: text)
        }
    }

    private func host(_ view: some View, size: NSSize = NSSize(width: 900, height: 800)) -> (NSWindow, NSView) {
        let window = NSWindow(contentRect: NSRect(origin: .zero, size: size), styleMask: [.titled],
                              backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        let hosting = NSHostingView(rootView: view)
        hosting.frame = window.contentLayoutRect
        window.contentView = hosting
        windows.append(window)
        return (window, hosting)
    }

    private func scrollView(in view: NSView) -> NSScrollView? {
        if let scroll = view as? NSScrollView, scroll.documentView != nil { return scroll }
        for sub in view.subviews { if let found = scrollView(in: sub) { return found } }
        return nil
    }

    private func pump(_ window: NSWindow, _ view: NSView) {
        view.layoutSubtreeIfNeeded()
        window.displayIfNeeded()
        RunLoop.main.run(until: Date())
    }

    /// The process's retired instructions.
    private static func instructions() -> UInt64 {
        var info = rusage_info_v4()
        let status = withUnsafeMutablePointer(to: &info) {
            $0.withMemoryRebound(to: rusage_info_t?.self, capacity: 1) { proc_pid_rusage(getpid(), RUSAGE_INFO_V4, $0) }
        }
        return status == 0 ? info.ri_instructions : 0
    }

    private struct Hosted {
        let window: NSWindow
        let view: NSView
        let scroll: NSScrollView
        var clip: NSClipView { scroll.contentView }
        /// How far the view can scroll: from the newest end to the oldest row.
        var overflow: CGFloat { max(0, (scroll.documentView?.frame.height ?? 0) - clip.bounds.height) }
        /// How far the view is from the newest end; the feed is laid out from that end (`BottomUpScroll`).
        var fromEnd: CGFloat { clip.bounds.origin.y }
    }

    private func open(_ root: some View) throws -> Hosted {
        let (window, view) = host(root)
        for _ in 0..<60 { pump(window, view) }
        return Hosted(window: window, view: view, scroll: try XCTUnwrap(scrollView(in: view)))
    }

    private func scroll(_ hosted: Hosted, to y: CGFloat) {
        hosted.clip.scroll(to: NSPoint(x: 0, y: min(max(0, y), hosted.overflow)))
        hosted.scroll.reflectScrolledClipView(hosted.clip)
        pump(hosted.window, hosted.view)
    }

    /// Instructions spent scrolling `steps` steps up from the newest end and back down. `bottomUp` is off for rows in
    /// a plain scroll view, whose newest end is its largest offset.
    private func scrollCost(_ hosted: Hosted, bottomUp: Bool = true, steps: Int = 80) -> UInt64 {
        for _ in 0..<5 { scroll(hosted, to: bottomUp ? 0 : hosted.overflow) }
        let up: CGFloat = bottomUp ? 24 : -24
        var y = hosted.clip.bounds.origin.y
        let start = Self.instructions()
        for pass in 0..<2 {
            for _ in 0..<steps {
                y += pass == 0 ? up : -up
                scroll(hosted, to: y)
            }
        }
        return Self.instructions() - start
    }

    private func followContext() -> ChatFeedContext {
        var context = ChatFeedContext()
        var follow = ChatFeedFollow(conversationID: 7)
        follow.anchorsBottom = true
        context.follow = follow
        return context
    }

    func testAFeedToldNothingOfFollowingOpensAtBottom() throws {
        let hosted = try open(ChatFeedView(messages: Self.messages(120), context: ChatFeedContext(), reader: .none))
        XCTAssertGreaterThan(hosted.overflow, 0)
        XCTAssertEqual(hosted.fromEnd, 0, accuracy: 1)
    }

    func testFollowingFeedOpensAtBottom() throws {
        let hosted = try open(ChatFeedView(messages: Self.messages(120), context: followContext(), reader: .none))
        XCTAssertGreaterThan(hosted.overflow, 0)
        XCTAssertEqual(hosted.fromEnd, 0, accuracy: 1)
    }

    private struct BareRow: Identifiable {
        let message: ChatFeed.Message
        let parts: [ChatPart]
        var id: Int64 { message.id }
    }

    @Observable final class Source {
        var messages: [ChatFeed.Message] = []
        var focus: Int64?
    }

    private struct LateFeed: View {
        let source: Source
        let context: ChatFeedContext
        var body: some View {
            var context = context
            if let focus = source.focus { context.focusMessageID = focus }
            return ChatFeedView(messages: source.messages, context: context, reader: .none)
        }
    }

    /// A chat whose messages load after it appeared still lands at the bottom: the feed scrolls to its bottom marker
    /// when a new last row shows up.
    func testFeedWhoseMessagesArriveLateLandsAtBottom() throws {
        let context = followContext()
        let source = Source()
        let hosted = try open(LateFeed(source: source, context: context))
        source.messages = Self.messages(120)
        for _ in 0..<60 { pump(hosted.window, hosted.view) }
        XCTAssertGreaterThan(hosted.overflow, 0)
        XCTAssertEqual(hosted.fromEnd, 0, accuracy: 1)
    }

    /// Only the system's move after the overflow is undone: a reader's step up from the bottom, or any move of a
    /// view that was not at the bottom, stays.
    func testFitShiftUndoesOnlyTheSystemMove() {
        XCTAssertTrue(FitShift.isSystemMove(fitOffset: -776, wasAtBottom: true, by: -776))
        XCTAssertTrue(FitShift.isSystemMove(fitOffset: -774, wasAtBottom: true, by: -774.6))
        XCTAssertFalse(FitShift.isSystemMove(fitOffset: -776, wasAtBottom: false, by: -776), "a reader above the bottom")
        XCTAssertFalse(FitShift.isSystemMove(fitOffset: -776, wasAtBottom: true, by: -24), "a reader's scroll step")
        XCTAssertFalse(FitShift.isSystemMove(fitOffset: -20, wasAtBottom: true, by: -20), "a chat that nearly fitted")
        XCTAssertFalse(FitShift.isSystemMove(fitOffset: 0, wasAtBottom: true, by: 0))
    }

    /// A chat whose last message grows after it opened (a reply streams in) keeps its bottom in view: the last row
    /// stays the same, so only the size-change role holds the bottom.
    func testFeedThatGrowsAfterTheOpenStaysAtBottom() throws {
        let context = followContext()
        let source = Source()
        source.messages = Self.messages(60)
        let hosted = try open(LateFeed(source: source, context: context))
        XCTAssertEqual(hosted.fromEnd, 0, accuracy: 1)
        let before = hosted.overflow
        let longer = String(repeating: "Ещё одна строка ответа, который приходит потоком.\n\n", count: 30)
        source.messages[59] = ChatUIFixtures.message(60, role: "assistant", text: longer)
        for _ in 0..<60 { pump(hosted.window, hosted.view) }
        XCTAssertGreaterThan(hosted.overflow, before + 200)
        XCTAssertEqual(hosted.fromEnd, 0, accuracy: 1)
    }

    /// A reader who scrolled up keeps their place while the last message grows; a chat that crosses from fitting its
    /// view to overflowing it as the last message grows still ends at the bottom.
    func testGrowthLeavesAReaderWhoScrolledUpAndFollowsAFeedThatStartsShort() throws {
        let longer = String(repeating: "Ещё одна строка ответа, который приходит потоком.\n\n", count: 30)
        let context = followContext()
        // Just above the end (the growing reply is on screen), and far up, where its row is not laid out.
        for up in [300, 3000] as [CGFloat] {
            let name = "\(up) up"
            let tops = Tops()
            var context = context
            context.messageAccessory = { tops.marker($0.id) }
            let source = Source()
            source.messages = Self.messages(60)
            let hosted = try open(LateFeed(source: source, context: context))
            // In steps: a lazy stack lays out on the way, as it does under a wheel.
            for _ in 0..<100 where hosted.fromEnd < up - 1 { scroll(hosted, to: min(up, hosted.fromEnd + 100)) }
            XCTAssertEqual(hosted.fromEnd, up, accuracy: 1, name)
            for _ in 0..<60 { pump(hosted.window, hosted.view) }
            let before = tops.onScreen(hosted.view.bounds.height, except: 60)
            XCTAssertFalse(before.isEmpty, name)
            source.messages[59] = ChatUIFixtures.message(60, role: "assistant", text: longer)
            for _ in 0..<60 { pump(hosted.window, hosted.view) }
            for (id, y) in before {
                XCTAssertEqual(try XCTUnwrap(tops.values[id], name), y, accuracy: 1, "message \(id), \(name)")
            }
        }
        let short = Source()
        short.messages = Self.messages(2)
        let crossing = try open(LateFeed(source: short, context: context))
        short.messages[1] = ChatUIFixtures.message(2, role: "user", text: longer)
        for _ in 0..<60 { pump(crossing.window, crossing.view) }
        XCTAssertGreaterThan(crossing.overflow, 0)
        XCTAssertEqual(crossing.fromEnd, 0, accuracy: 1)
    }

    /// A search hit that arrives with an older page, while the feed sits at its bottom, stays in view: the growth that
    /// page brings does not pull the feed back down past the hit.
    func testFocusThatArrivesWithAnOlderPageIsNotPulledBackDown() throws {
        var context = followContext()
        context.focusMessageID = 10
        let source = Source()
        source.messages = Array(Self.messages(100).suffix(60))
        let hosted = try open(LateFeed(source: source, context: context))
        XCTAssertEqual(hosted.fromEnd, 0, accuracy: 1)
        source.messages = Self.messages(100)
        for _ in 0..<60 { pump(hosted.window, hosted.view) }
        XCTAssertGreaterThan(hosted.fromEnd, hosted.overflow / 2)
    }

    /// A jump to a search hit after a streamed reply was followed down stays put when the content changes again. (The
    /// modifier also drops its bottom target once a pull lands; this harness did not reproduce a snap without that.)
    func testJumpAfterAFollowedGrowthIsNotSnappedBack() throws {
        let longer = String(repeating: "Ещё одна строка ответа, который приходит потоком.\n\n", count: 30)
        let source = Source()
        source.messages = Self.messages(60)
        let hosted = try open(LateFeed(source: source, context: followContext()))
        source.messages[59] = ChatUIFixtures.message(60, role: "assistant", text: longer)
        for _ in 0..<60 { pump(hosted.window, hosted.view) }
        XCTAssertEqual(hosted.fromEnd, 0, accuracy: 1)
        source.focus = 10
        for _ in 0..<60 { pump(hosted.window, hosted.view) }
        source.messages[59] = ChatUIFixtures.message(60, role: "assistant", text: longer + longer)
        for _ in 0..<60 { pump(hosted.window, hosted.view) }
        XCTAssertGreaterThan(hosted.fromEnd, hosted.overflow / 2)
    }

    /// Where each laid-out message's accessory sits in the window, measured from the top.
    @MainActor final class Tops {
        var values: [Int64: CGFloat] = [:]

        func marker(_ id: Int64) -> AnyView {
            AnyView(GeometryReader { geo in
                Color.clear.onAppear { self.values[id] = geo.frame(in: .global).minY }
                    .onChange(of: geo.frame(in: .global).minY) { _, y in self.values[id] = y }
                    .onDisappear { self.values[id] = nil }
            }.frame(height: 1))
        }

        func onScreen(_ height: CGFloat, except: Int64) -> [Int64: CGFloat] {
            values.filter { $0.key != except && $0.value > 0 && $0.value < height }
        }
    }

    /// Where the last message's accessory sits in the window, read off a frame the feed reports.
    @MainActor final class Probe {
        var bottom: CGFloat?
    }

    /// A chat shorter than its view sits at the view's bottom, by the composer: the alignment role.
    func testShortFeedSitsAtTheBottomOfItsView() throws {
        let probe = Probe()
        var context = followContext()
        context.messageAccessory = { _ in
            AnyView(GeometryReader { geo in
                Color.clear.onAppear { probe.bottom = geo.frame(in: .global).maxY }
                    .onChange(of: geo.frame(in: .global).maxY) { _, y in probe.bottom = y }
            }.frame(height: 1))
        }
        let hosted = try open(ChatFeedView(messages: Self.messages(2), context: context, reader: .none))
        let bottom = try XCTUnwrap(probe.bottom)
        // The last row ends in the lower part of the view, by the composer, not right under the top.
        XCTAssertGreaterThan(bottom, hosted.view.bounds.height * 0.75)
    }

    /// The bottom anchor's initial-offset role, left on after the open, made each scroll step about four times
    /// dearer than the same rows in a bare lazy stack; with it limited to the open the feed costs about the same.
    /// Before macOS 15 the roles cannot be set apart and the plain anchor stays, cost and all.
    func testFeedScrollCostsAboutAsMuchAsItsBareRows() throws {
        guard #available(macOS 15, *) else { throw XCTSkip("the anchor's roles are split from macOS 15") }
        let messages = Self.messages(120)
        let pairs = ChatFeedLayout.rows(messages: messages, actions: []).compactMap { row -> BareRow? in
            if case let .message(message, parts) = row { return BareRow(message: message, parts: parts) }
            return nil
        }
        let bareRows = ScrollView {
            LazyVStack(alignment: .leading, spacing: 16) {
                ForEach(pairs) { pair in
                    ChatMessageRow(message: pair.message, parts: pair.parts, context: ChatPartContext(message: pair.message),
                                   rowActions: ChatRowActions(), isTurnRunning: false)
                }
            }
            .padding()
        }
        // A first pass warms the text caches the feeds then share, so the baseline is not inflated by them.
        _ = scrollCost(try open(bareRows), bottomUp: false)
        let bareCost = scrollCost(try open(bareRows), bottomUp: false)
        // A virtual machine (the CI runners) reports no retired instructions: nothing to compare there.
        guard bareCost > 0 else { throw XCTSkip("this machine does not count retired instructions") }
        let context = followContext()
        let feed = try open(ChatFeedView(messages: messages, context: context, reader: .none))
        let feedCost = scrollCost(feed)
        XCTAssertLessThan(Double(feedCost), Double(bareCost) * 2,
                          "feed \(feedCost) vs bare rows \(bareCost)")
        print("ChatFeedScrollCost feed=\(feedCost / 1_000_000)M bare=\(bareCost / 1_000_000)M")
    }

    // MARK: - The reading place

    /// The median cost of three runs of each case, after one of each that warms the text caches. The cases take turns,
    /// so what else the process does falls on all of them.
    private func medians(_ cases: [() throws -> UInt64]) throws -> [Double] {
        try cases.forEach { _ = try $0() }
        var costs = cases.map { _ in [UInt64]() }
        for _ in 0..<3 {
            for (index, run) in cases.enumerated() { costs[index].append(try run()) }
        }
        let medians = costs.map { Double($0.sorted()[1]) }
        // A virtual machine (the CI runners) reports no retired instructions.
        guard medians.allSatisfy({ $0 > 0 }) else { throw XCTSkip("this machine does not count retired instructions") }
        return medians
    }

    /// A store with a place in it, or an empty one.
    private func place(_ record: ChatReadingPlaceRecord? = nil) throws -> ChatReadingPlace {
        let name = "ChatFeedScrollCostTests.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: name))
        addTeardownBlock { defaults.removePersistentDomain(forName: name) }
        let store = ChatReadingPlaceStore(defaults: defaults, scope: "cost")
        if let record { store.keep(record, for: "chat") }
        return ChatReadingPlace(key: "chat", store: store)
    }

    private func costOfOpening(_ messages: [ChatFeed.Message], at place: ChatReadingPlace?, isAtEnd: Bool = true) throws -> UInt64 {
        var context = followContext()
        context.readingPlace = place
        let start = Self.instructions()
        let hosted = try open(ChatFeedView(messages: messages, context: context, reader: .none))
        let cost = Self.instructions() - start
        XCTAssertEqual(hosted.fromEnd <= 1, isAtEnd)
        hosted.window.contentView = nil
        return cost
    }

    func testOpeningAtAPlaceCostsAtMostTwice() throws {
        let messages = Self.messages(60)
        let record = ChatReadingPlaceRecord(item: "m31", hidden: 40, newest: "m60", atEnd: false, savedAt: ChatUIFixtures.date)
        let costs = try medians([
            { try self.costOfOpening(messages, at: self.place()) },
            { try self.costOfOpening(messages, at: self.place(record), isAtEnd: false) }
        ])
        print("ChatFeedPlaceCost end=\(costs[0] / 1_000_000)M place=\(costs[1] / 1_000_000)M ratio=\(costs[1] / costs[0])")
        XCTAssertLessThanOrEqual(costs[1], costs[0] * 2)
    }

    /// A chat that shows its newest 60 messages and pages the rest in, 60 at a time, as the feed asks.
    @Observable final class Pages {
        let all: [ChatFeed.Message]
        var messages: [ChatFeed.Message]
        var hasEarlier: Bool { messages.first?.id != all.first?.id }
        init(_ all: [ChatFeed.Message]) {
            self.all = all
            messages = Array(all.suffix(60))
        }
        func loadEarlier() -> ChatEarlierOutcome {
            guard let first = messages.first, let index = all.firstIndex(where: { $0.id == first.id }), index > 0 else {
                return .nothing
            }
            messages = Array(all[max(0, index - 60)..<index]) + messages
            return .loaded
        }
    }

    private struct PagedFeed: View {
        let pages: Pages
        let context: ChatFeedContext
        var body: some View {
            var context = context
            context.hasEarlier = pages.hasEarlier
            context.loadEarlierPage = { [pages] in pages.loadEarlier() }
            return ChatFeedView(messages: pages.messages, context: context, reader: .none)
        }
    }

    /// The oldest of 300 messages is the place: the feed opens at the end of the newest 60, and four pages load before
    /// it goes there.
    func testLoadingToThreeHundredAndJumpingCostsAtMostTwice() throws {
        let messages = Self.messages(300)
        let record = ChatReadingPlaceRecord(item: "m1", hidden: 40, newest: "m300", atEnd: false, savedAt: ChatUIFixtures.date)
        func paging() throws -> UInt64 {
            var context = followContext()
            context.readingPlace = try place(record)
            let pages = Pages(messages)
            let start = Self.instructions()
            let hosted = try open(PagedFeed(pages: pages, context: context))
            for _ in 0..<120 where pages.messages.count < 300 || hosted.fromEnd <= 1 { pump(hosted.window, hosted.view) }
            let cost = Self.instructions() - start
            XCTAssertEqual(pages.messages.count, 300)
            XCTAssertGreaterThan(hosted.fromEnd, 1, "at the place")
            hosted.window.contentView = nil
            return cost
        }
        let costs = try medians([
            { try self.costOfOpening(Array(messages.suffix(60)), at: self.place()) },
            { try paging() }
        ])
        // The opening at the end is part of both; what the pages and the jump add is held against it (spec §5.10).
        let added = costs[1] - costs[0]
        print("ChatFeedLoadCost end=\(costs[0] / 1_000_000)M added=\(added / 1_000_000)M ratio=\(added / costs[0])")
        XCTAssertLessThanOrEqual(added, costs[0] * 2)
    }

    func testAStoreCostsNextToNothing() throws {
        let messages = Self.messages(60)
        let longer = String(repeating: "Ещё одна строка ответа, который приходит потоком.\n\n", count: 30)
        func feed(_ place: ChatReadingPlace?) throws -> (Hosted, Source) {
            var context = followContext()
            context.readingPlace = place
            let source = Source()
            source.messages = messages
            return (try open(LateFeed(source: source, context: context)), source)
        }
        func scrolling(_ place: ChatReadingPlace?) throws -> UInt64 {
            let (hosted, _) = try feed(place)
            defer { hosted.window.contentView = nil }
            return scrollCost(hosted)
        }
        func growth(_ place: ChatReadingPlace?) throws -> UInt64 {
            let (hosted, source) = try feed(place)
            defer { hosted.window.contentView = nil }
            let start = Self.instructions()
            for part in 1...10 {
                source.messages[59] = ChatUIFixtures.message(60, role: "assistant", text: String(longer.prefix(longer.count * part / 10)))
                for _ in 0..<6 { pump(hosted.window, hosted.view) }
            }
            return Self.instructions() - start
        }
        let costs = try medians([
            { try self.costOfOpening(messages, at: nil) }, { try self.costOfOpening(messages, at: self.place()) },
            { try scrolling(nil) }, { try scrolling(self.place()) },
            { try growth(nil) }, { try growth(self.place()) }
        ])
        for (index, name) in ["open", "scroll", "growth"].enumerated() {
            let (without, with) = (costs[index * 2], costs[index * 2 + 1])
            print("ChatFeedStoreCost \(name) without=\(without / 1_000_000)M with=\(with / 1_000_000)M ratio=\(with / without)")
            XCTAssertLessThanOrEqual(with, without * 1.1, name)
        }
    }
}
#endif
