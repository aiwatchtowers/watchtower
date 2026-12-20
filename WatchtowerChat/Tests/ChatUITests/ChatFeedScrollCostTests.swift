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

    private func plainContext() -> ChatFeedContext {
        var context = ChatFeedContext()
        context.conversationID = 7
        return context
    }

    func testPlainFeedOpensAtBottom() throws {
        let hosted = try open(ChatFeedView(messages: Self.messages(120), context: plainContext()))
        XCTAssertGreaterThan(hosted.overflow, 0)
        XCTAssertEqual(hosted.fromEnd, 0, accuracy: 1)
    }

    func testFollowingFeedOpensAtBottom() throws {
        let hosted = try open(ChatFeedView(messages: Self.messages(120), context: followContext()))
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
            return ChatFeedView(messages: source.messages, context: context)
        }
    }

    /// A chat whose messages load after it appeared still lands at the bottom: the feed scrolls to its bottom marker
    /// when a new last row shows up.
    func testFeedWhoseMessagesArriveLateLandsAtBottom() throws {
        for context in [plainContext(), followContext()] {
            let source = Source()
            let hosted = try open(LateFeed(source: source, context: context))
            source.messages = Self.messages(120)
            for _ in 0..<60 { pump(hosted.window, hosted.view) }
            XCTAssertGreaterThan(hosted.overflow, 0)
            XCTAssertEqual(hosted.fromEnd, 0, accuracy: 1, "follows: \(context.follow != nil)")
        }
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
        for context in [plainContext(), followContext()] {
            let source = Source()
            source.messages = Self.messages(60)
            let hosted = try open(LateFeed(source: source, context: context))
            XCTAssertEqual(hosted.fromEnd, 0, accuracy: 1, "follows: \(context.follow != nil)")
            let before = hosted.overflow
            let longer = String(repeating: "Ещё одна строка ответа, который приходит потоком.\n\n", count: 30)
            source.messages[59] = ChatUIFixtures.message(60, role: "assistant", text: longer)
            for _ in 0..<60 { pump(hosted.window, hosted.view) }
            XCTAssertGreaterThan(hosted.overflow, before + 200, "follows: \(context.follow != nil)")
            XCTAssertEqual(hosted.fromEnd, 0, accuracy: 1, "follows: \(context.follow != nil)")
        }
    }

    /// A reader who scrolled up keeps their place while the last message grows; a chat that crosses from fitting its
    /// view to overflowing it as the last message grows still ends at the bottom.
    func testGrowthLeavesAReaderWhoScrolledUpAndFollowsAFeedThatStartsShort() throws {
        let longer = String(repeating: "Ещё одна строка ответа, который приходит потоком.\n\n", count: 30)
        for base in [plainContext(), followContext()] {
            // Just above the end (the growing reply is on screen), and far up, where its row is not laid out.
            for up in [300, 3000] as [CGFloat] {
                let name = "follows: \(base.follow != nil), \(up) up"
                let tops = Tops()
                var context = base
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
            let context = base

            let short = Source()
            short.messages = Self.messages(2)
            let crossing = try open(LateFeed(source: short, context: context))
            short.messages[1] = ChatUIFixtures.message(2, role: "user", text: longer)
            for _ in 0..<60 { pump(crossing.window, crossing.view) }
            XCTAssertGreaterThan(crossing.overflow, 0, "follows: \(context.follow != nil)")
            XCTAssertEqual(crossing.fromEnd, 0, accuracy: 1, "follows: \(context.follow != nil)")
        }
    }

    /// A search hit that arrives with an older page, while the feed sits at its bottom, stays in view: the growth that
    /// page brings does not pull the feed back down past the hit.
    func testFocusThatArrivesWithAnOlderPageIsNotPulledBackDown() throws {
        var context = plainContext()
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
        let hosted = try open(LateFeed(source: source, context: plainContext()))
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
        for follows in [false, true] {
            let probe = Probe()
            var context = follows ? followContext() : plainContext()
            context.messageAccessory = { _ in
                AnyView(GeometryReader { geo in
                    Color.clear.onAppear { probe.bottom = geo.frame(in: .global).maxY }
                        .onChange(of: geo.frame(in: .global).maxY) { _, y in probe.bottom = y }
                }.frame(height: 1))
            }
            let hosted = try open(ChatFeedView(messages: Self.messages(2), context: context))
            let bottom = try XCTUnwrap(probe.bottom, "follows: \(follows)")
            // The last row ends in the lower part of the view, by the composer, not right under the top.
            XCTAssertGreaterThan(bottom, hosted.view.bounds.height * 0.75, "follows: \(follows)")
        }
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
        for context in [plainContext(), followContext()] {
            let feed = try open(ChatFeedView(messages: messages, context: context))
            let feedCost = scrollCost(feed)
            XCTAssertLessThan(Double(feedCost), Double(bareCost) * 2,
                              "feed \(feedCost) vs bare rows \(bareCost), follows: \(context.follow != nil)")
            print("ChatFeedScrollCost follows=\(context.follow != nil) feed=\(feedCost / 1_000_000)M bare=\(bareCost / 1_000_000)M")
        }
    }

    /// The main chat's feed on the following path costs what it costs on the plain one, opening, scrolling and while an
    /// answer grows. Each path's first run warms its caches and does not count.
    func testTheFollowingPathCostsAsMuchAsThePlainOne() throws {
        var runs: [(plain: PathCost, following: PathCost)] = []
        for _ in 0..<4 { runs.append((try pathCost(plainContext()), try pathCost(followContext()))) }
        runs.removeFirst()
        guard runs.allSatisfy({ $0.plain.open > 0 }) else { throw XCTSkip("this machine does not count retired instructions") }
        for (name, cost) in [("open", \.open), ("scroll", \.scroll), ("growth", \.growth)] as [(String, KeyPath<PathCost, UInt64>)] {
            let plain = runs.map { $0.plain[keyPath: cost] }.sorted()[1]
            let following = runs.map { $0.following[keyPath: cost] }.sorted()[1]
            let ratio = Double(following) / Double(plain)
            print("ChatFeedPathCost \(name) plain=\(plain / 1_000_000)M following=\(following / 1_000_000)M ratio=\(ratio)")
            XCTAssertLessThanOrEqual(ratio, 1.1, "\(name): following \(following) vs plain \(plain)")
        }
    }

    private struct PathCost {
        var open: UInt64 = 0
        var scroll: UInt64 = 0
        var growth: UInt64 = 0
    }

    private func pathCost(_ context: ChatFeedContext) throws -> PathCost {
        var cost = PathCost()
        let source = Source()
        source.messages = Self.messages(59) + [Self.answer(lines: 1)]
        var start = Self.instructions()
        let hosted = try open(LateFeed(source: source, context: context))
        cost.open = Self.instructions() - start
        cost.scroll = scrollCost(hosted)
        XCTAssertEqual(hosted.fromEnd, 0, accuracy: 1)
        start = Self.instructions()
        for lines in 2...41 {
            source.messages[59] = Self.answer(lines: lines)
            for _ in 0..<5 { pump(hosted.window, hosted.view) }
        }
        cost.growth = Self.instructions() - start
        XCTAssertEqual(hosted.fromEnd, 0, accuracy: 1)
        hosted.window.close()
        windows.removeLast()
        return cost
    }

    private static func answer(lines: Int) -> ChatFeed.Message {
        ChatUIFixtures.message(60, role: "assistant",
                               text: String(repeating: "Ещё одна строка ответа, который приходит потоком.\n\n", count: lines))
    }
}
#endif
