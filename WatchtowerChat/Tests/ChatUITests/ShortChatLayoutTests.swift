#if os(macOS)
import AppKit
import ChatWire
import SwiftUI
import XCTest
@testable import ChatUI

/// A chat shorter than its view: it sits at the view's bottom and its layout settles (#3234). With the scroll anchor's
/// `.alignment` role over a lazy stack, macOS 26 laid such a chat out again and again inside one run loop turn; the
/// looping cases are red there only, macOS 27 settles either way.
@MainActor
final class ShortChatLayoutTests: XCTestCase {
    /// Which feed a case lays out: the following one (Workchat), the plain one (the main chat), and bare lazy rows
    /// under `bottomAnchoredScroll` (no screen has these since #3251; they keep the modifier itself honest).
    enum Kind: CaseIterable { case following, plain, bare }

    @Observable final class Source {
        var messages: [ChatFeed.Message] = []
        var conversationID: Int64 = 7
        /// Every message drawn as a zero-height row.
        var zeroHeight = false
        var hasEarlier = false
        /// The host tells a page the layout asks for apart from the reader's (`loadEarlierForLayout`).
        var hasLayoutLoad = false
        /// The last page failed and nobody was told.
        var earlierPageFailed = false
        var viewHeight: CGFloat = 420
        /// A composer laid over the feed's bottom as a safe area inset.
        var composerHeight: CGFloat = 0
    }

    /// What the feed laid out, by layout pass.
    final class Log {
        var passes = 0
        var items: [CGRect] = []
        var viewport: CGRect = .zero
        var earlierLoads = 0
        var layoutLoads = 0
        var bottomGap: CGFloat { viewport.maxY - (items.map(\.maxY).max() ?? 0) }
    }

    private struct Harness: View {
        let kind: Kind
        let source: Source
        let log: Log

        var body: some View {
            Group {
                if kind == .bare { bare } else { feed }
            }
            .safeAreaInset(edge: .bottom, spacing: 0) { Color.clear.frame(height: source.composerHeight) }
            .onPreferenceChange(ChatFeedItemFramesKey.self) { frames in
                log.passes += 1
                log.items = frames.map(\.frame)
            }
            .background(GeometryReader { geo in
                Color.clear.onChange(of: geo.frame(in: .global), initial: true) { _, frame in log.viewport = frame }
            })
            .frame(width: 520, height: source.viewHeight)
        }

        private var feed: some View {
            var context = ChatFeedContext()
            if kind == .following {
                var follow = ChatFeedFollow(conversationID: source.conversationID)
                follow.anchorsBottom = true
                follow.loadsEarlierAtTop = true
                context.follow = follow
            } else {
                context.conversationID = source.conversationID
            }
            context.hasEarlier = source.hasEarlier
            context.earlierPageFailed = source.earlierPageFailed
            context.rowActions.loadEarlier = { log.earlierLoads += 1 }
            if source.hasLayoutLoad { context.rowActions.loadEarlierForLayout = { log.layoutLoads += 1 } }
            if source.zeroHeight { context.systemRow = { _ in AnyView(Color.clear.frame(height: 0)) } }
            return ChatFeedView(messages: source.messages, context: context, reader: .none)
                .environment(\.chatFeedBlankHooks, ChatFeedBlankHooks(delay: .zero) { _ in })
        }

        private var bare: some View {
            ScrollView {
                LazyVStack(alignment: .leading, spacing: 16) {
                    ForEach(source.messages) { message in
                        Group {
                            if source.zeroHeight {
                                Color.clear.frame(height: 0)
                            } else {
                                Text(message.text).frame(maxWidth: .infinity, alignment: .leading)
                            }
                        }
                        .chatFeedItemFrame(of: nil)
                    }
                }
                .padding(.vertical, 12)
                .bottomAlignedInScroll()
            }
            .environment(\.chatFeedMeasuresItems, true)
            .bottomAnchoredScroll()
        }
    }

    private struct Hosted {
        let view: NSView
        let scroll: NSScrollView
        let log: Log
        /// A `ChatFeedView` is laid out from its newest end (`BottomUpScroll`): offset 0 is the end there.
        let bottomUp: Bool
        /// How far the view is from the newest end.
        var fromEnd: CGFloat { bottomUp ? offset : bottomOffset - offset }
        var offset: CGFloat { scroll.contentView.bounds.origin.y }
        var bottomOffset: CGFloat { max(0, (scroll.documentView?.frame.height ?? 0) - scroll.contentView.bounds.height) }

        /// The measured rows that are in the scrolled content. After a switch or a removal macOS 26 goes on publishing
        /// the last frames of rows its lazy stack has dropped; they lie past the content's end and are not drawn.
        var rows: [CGRect] {
            if bottomUp {
                let top = log.viewport.maxY + offset - (scroll.documentView?.frame.height ?? 0)
                return log.items.filter { $0.maxY > top }
            }
            let end = log.viewport.minY + (scroll.documentView?.frame.height ?? 0) - offset
            return log.items.filter { $0.minY < end }
        }

        /// The measured rows that are drawn where they say: see `DrawnRows`.
        @MainActor var shownRows: [CGRect] {
            let drawn = DrawnRows.frames(in: view, of: scroll)
            return Set(rows.filter { DrawnRows.draws($0, drawn: drawn, viewTop: log.viewport.minY) }.map(NSStringFromRect)).map(NSRectFromString)
        }

        /// Where the text on screen is drawn, from the layers: rows that arrive outside the view can leave the
        /// published frames (`rows`) short of rows that are on screen.
        var drawnRows: [CGFloat] {
            guard let root = view.layer, let document = scroll.documentView?.layer else { return [] }
            var found: [CGFloat] = []
            func walk(_ layer: CALayer) {
                if let children = layer.sublayers, !children.isEmpty { return children.forEach(walk) }
                let frame = layer.convert(layer.bounds, to: root)
                // A layer taller than the view is the content's backing, not a row.
                if frame.height > 4, frame.height < root.bounds.height, frame.intersects(root.bounds) { found.append(frame.minY) }
            }
            walk(document)
            return found.sorted()
        }
    }

    private var windows: [NSWindow] = []

    override func tearDown() {
        windows.forEach { $0.close() }
        windows = []
        super.tearDown()
    }

    /// Passes one change may take. Measured on a macOS 26 runner: at most 14 when the layout settles, 48 to 126
    /// in a loop.
    private static let passLimit = 30

    private static func messages(_ count: Int, from first: Int64 = 1, words: Int = 12) -> [ChatFeed.Message] {
        (first..<first + Int64(count)).map {
            ChatUIFixtures.message($0, role: ChatMessageRow.systemRole,
                                   text: "Line \($0) " + String(repeating: "word ", count: Int($0 % 5) * words))
        }
    }

    private static func dialog(_ count: Int, from first: Int64 = 1) -> [ChatFeed.Message] {
        (first..<first + Int64(count)).map {
            ChatUIFixtures.message($0, role: $0.isMultiple(of: 2) ? "assistant" : "user",
                                   text: "Message \($0) with **bold** text. " + String(repeating: "word ", count: Int($0 % 4) * 9))
        }
    }

    /// Lays the feed out until it is quiet: no new pass and no scroll for `quietTurns` real turns, so a slow machine gets
    /// the time it needs, and no feed has work due on time alone (`FeedWorkDue`: a landing, a relayout held back), as in
    /// `HostedFeedTestCase.settle`. That work is not sat out: a quiet feed's time is moved on (`FeedClock.skip`), and the
    /// quiet turns start again. `floor`: at least so many real seconds. A loop that never ends stops after `turnLimit`
    /// turns, with its passes counted, and fails.
    private func pumpUntilQuiet(
        _ feed: Hosted, quietTurns: Int = 15, floor: TimeInterval = 0, file: StaticString = #filePath, line: UInt = #line
    ) {
        let end = Date().addingTimeInterval(floor)
        var last = (passes: feed.log.passes, offset: feed.offset, bottom: feed.bottomOffset)
        var quiet = 0
        for _ in 0..<Self.turnLimit {
            feed.view.layoutSubtreeIfNeeded()
            RunLoop.main.run(until: Date().addingTimeInterval(0.002))
            let now = (passes: feed.log.passes, offset: feed.offset, bottom: feed.bottomOffset)
            quiet = now == last ? quiet + 1 : 0
            last = now
            #if DEBUG
            if FeedWorkDue.any {
                if quiet >= 3, FeedClock.skip(0.05) { quiet = 0 }
                continue
            }
            #endif
            if quiet >= quietTurns, Date() >= end { return }
        }
        XCTFail("the feed is not quiet after \(Self.turnLimit) turns", file: file, line: line)
    }

    /// Past the feed's own longest wait by far.
    private static let turnLimit = 1_000

    /// Lays the feed out for so many real seconds, whatever it still has due.
    private func pump(_ view: NSView, for seconds: TimeInterval) {
        let deadline = Date().addingTimeInterval(seconds)
        while Date() < deadline {
            view.layoutSubtreeIfNeeded()
            RunLoop.main.run(until: Date().addingTimeInterval(0.002))
        }
    }

    private func scrollView(in view: NSView) -> NSScrollView? {
        if let scroll = view as? NSScrollView, scroll.documentView != nil { return scroll }
        for sub in view.subviews { if let found = scrollView(in: sub) { return found } }
        return nil
    }

    private func open(_ kind: Kind, _ source: Source) throws -> Hosted {
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 520, height: 420), styleMask: [.titled],
                              backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        let log = Log()
        let view = NSHostingView(rootView: Harness(kind: kind, source: source, log: log))
        view.frame = window.contentLayoutRect
        window.contentView = view
        windows.append(window)
        view.layoutSubtreeIfNeeded()
        let feed = Hosted(view: view, scroll: try XCTUnwrap(scrollView(in: view)), log: log, bottomUp: kind != .bare)
        pumpUntilQuiet(feed, floor: 0.15)
        return feed
    }

    /// Changes a feed and fails when its layout does not settle: the passes are counted, not the time.
    private func assertSettles(_ name: String, _ feed: Hosted, line: UInt = #line, change: () -> Void) {
        let before = feed.log.passes
        change()
        pumpUntilQuiet(feed, line: line)
        let passes = feed.log.passes - before
        XCTAssertLessThan(passes, Self.passLimit, "\(name): the layout loops", line: line)
    }

    /// The feed shows its newest row at the view's bottom. A chat that fits has every row on screen and nothing to
    /// scroll; one that overflows is scrolled to its end, or at most `lowered` short of it: an overflowing feed without
    /// its own follow rules keeps its offset when its view gets lower (known limit, the same before #3234).
    private func assertAtBottom(
        _ name: String,
        _ feed: Hosted,
        _ kind: Kind,
        rows: Int,
        lowered: CGFloat = 0,
        line: UInt = #line
    ) {
        let (items, viewport) = (feed.bottomOffset > 0 ? feed.rows : feed.shownRows, feed.log.viewport)
        let gap = viewport.maxY - (items.map(\.maxY).max() ?? 0)
        // The column's margin, and the marker the following feed jumps to above it.
        XCTAssertGreaterThanOrEqual(gap, -1, "\(name): the newest row is whole", line: line)
        XCTAssertLessThan(gap, 40, "\(name): the newest row is at the bottom", line: line)
        if feed.bottomOffset > 0 {
            XCTAssertEqual(feed.fromEnd, 0, accuracy: kind == .bare ? 1 + lowered : 1,
                           "\(name): scrolled to its end", line: line)
            let extent = (items.map(\.maxY).max() ?? 0) - (items.map(\.minY).min() ?? 0)
            XCTAssertGreaterThan(extent + 40, viewport.height, "\(name): only a chat that fills its view scrolls", line: line)
        } else {
            XCTAssertEqual(items.count, rows, "\(name): every row is drawn", line: line)
            XCTAssertGreaterThanOrEqual(items.map(\.minY).min() ?? -1, viewport.minY, "\(name): every row is on screen", line: line)
        }
    }

    /// Red on macOS 26 with the `.alignment` role: tall rows turn to zero height, the content then fits.
    func testRowsThatShrinkToNothingSettle() throws {
        for kind in Kind.allCases {
            let source = Source()
            source.messages = Self.messages(20, words: 30)
            let feed = try open(kind, source)
            for spell in 1...3 {
                assertSettles("\(kind) blank \(spell)", feed) { source.zeroHeight = true }
                assertSettles("\(kind) back \(spell)", feed) { source.zeroHeight = false }
            }
        }
    }

    /// Chats with real rows: switched to from a long one, grown by a row, shrunk, resized. The sizes with five and
    /// seven messages nearly fill their view: those looped on macOS 26 with the `.alignment` role.
    func testShortChatsWithRealRowsSettleAtTheBottom() throws {
        for kind in Kind.allCases {
            for (count, height) in [(1, 420), (4, 420), (5, 400), (7, 300)] as [(Int, CGFloat)] {
                for (shape, short) in [("lines", Self.messages(count, from: 500)), ("dialog", Self.dialog(count, from: 500))] {
                    let name = "\(kind) \(shape) \(count)"
                    let source = Source()
                    source.viewHeight = height
                    source.messages = Self.dialog(60)
                    let feed = try open(kind, source)
                    assertSettles("\(name) switch", feed) {
                        source.conversationID += 1
                        source.messages = short
                    }
                    assertAtBottom("\(name) switch", feed, kind, rows: count)
                    assertSettles("\(name) grows", feed) { source.messages = short + Self.messages(1, from: 900) }
                    assertAtBottom("\(name) grows", feed, kind, rows: count + 1)
                    assertSettles("\(name) shrinks", feed) { source.messages = short }
                    assertAtBottom("\(name) shrinks", feed, kind, rows: count)
                    assertSettles("\(name) lower view", feed) { source.viewHeight = height - 5 }
                    assertAtBottom("\(name) lower view", feed, kind, rows: count, lowered: 5)
                }
            }
        }
    }

    /// Has the system ask for `style`, and tells the open views. Returns what puts the system's own answer back.
    private func setScrollBars(_ style: NSScroller.Style) throws -> () -> Void {
        let getter = #selector(getter: NSScroller.preferredScrollerStyle)
        let method = try XCTUnwrap(class_getClassMethod(NSScroller.self, getter))
        let answer: @convention(block) (AnyObject) -> Int = { _ in style.rawValue }
        let system = method_setImplementation(method, imp_implementationWithBlock(answer))
        NotificationCenter.default.post(name: NSScroller.preferredScrollerStyleDidChangeNotification, object: nil)
        return { method_setImplementation(method, system) }
    }

    /// A mouse connected while a chat is open: the bar gets its strip at once, also in a chat that shows no bar yet.
    func testAnOpenChatLeavesRoomForAScrollBarThatComesLater() throws {
        let overlay = try setScrollBars(.overlay)
        defer { overlay() }
        for kind in [Kind.following, .plain] {
            let source = Source()
            source.messages = Self.messages(2)
            let feed = try open(kind, source)
            pumpUntilQuiet(feed)
            let wide = try XCTUnwrap(feed.rows.first).width
            let legacy = try setScrollBars(.legacy)
            defer { legacy() }
            pumpUntilQuiet(feed)
            let bar = NSScroller.scrollerWidth(for: .regular, scrollerStyle: .legacy)
            XCTAssertEqual(try XCTUnwrap(feed.rows.first).width, wide - bar, accuracy: 0.5, "\(kind)")
        }
    }

    /// A scroll bar that is always shown (a mouse, the runner) takes a strip of the view once the chat overflows. The
    /// rows keep one width with and without it: on macOS 26 a chat exactly as tall as its view changed between the two
    /// widths without end, hundreds of layouts in one run loop turn (#3251).
    func testRowsKeepTheirWidthWhenTheScrollBarComes() throws {
        let restore = try setScrollBars(.legacy)
        defer { restore() }
        for kind in [Kind.following, .plain] {
            for count in [5, 7] {
                let source = Source()
                source.messages = Self.dialog(60)
                let feed = try open(kind, source)
                source.conversationID += 1
                source.messages = Self.messages(count, from: 500)
                pumpUntilQuiet(feed)
                XCTAssertEqual(feed.scroll.scrollerStyle, .legacy)
                let content = try XCTUnwrap(feed.scroll.documentView).frame.height
                let first = try XCTUnwrap(feed.rows.first)
                for height in stride(from: content + 3, through: content - 3, by: -1) {
                    let name = "\(kind) \(count) rows \(content) in \(height)"
                    assertSettles(name, feed) { source.viewHeight = height }
                    XCTAssertEqual(feed.scroll.documentView?.frame.height ?? 0, content, accuracy: 0.5, name)
                    XCTAssertEqual(feed.bottomOffset, max(0, content - height), accuracy: 0.5, name)
                    for row in feed.rows {
                        XCTAssertEqual(row.width, first.width, accuracy: 0.5, name)
                        XCTAssertEqual(row.minX, first.minX, accuracy: 0.5, name)
                    }
                }
            }
        }
    }

    func testAShortChatSitsAtTheBottom() throws {
        for kind in Kind.allCases {
            let source = Source()
            source.messages = Self.messages(2, words: 0)
            let feed = try open(kind, source)
            XCTAssertEqual(feed.log.items.count, 2, "\(kind)")
            XCTAssertGreaterThan(feed.log.items.map(\.minY).min() ?? 0, feed.log.viewport.midY, "\(kind): at the bottom")
            XCTAssertLessThan(feed.log.bottomGap, 40, "\(kind): only the column's margin below")
            XCTAssertGreaterThanOrEqual(feed.log.bottomGap, 0, "\(kind)")
        }
    }

    /// With a composer over the bottom the chat sits above it, and the box that holds it adds nothing to scroll.
    func testAShortChatSitsAboveAComposerInset() throws {
        for kind in Kind.allCases {
            let source = Source()
            source.messages = Self.messages(2, words: 0)
            source.composerHeight = 80
            let feed = try open(kind, source)
            XCTAssertGreaterThanOrEqual(feed.log.bottomGap, 80, "\(kind): above the composer")
            XCTAssertLessThan(feed.log.bottomGap, 120, "\(kind): at the bottom")
            let insets = feed.scroll.contentInsets
            let visible = feed.scroll.contentView.bounds.height - insets.top - insets.bottom
            XCTAssertLessThanOrEqual(feed.scroll.documentView?.frame.height ?? 0, visible, "\(kind): nothing to scroll")
        }
    }

    /// A short chat that grows past its view one row at a time, then by many at once, stays at its bottom.
    func testGrowthPastTheViewLandsAtTheBottom() throws {
        for kind in Kind.allCases {
            let source = Source()
            source.messages = Self.messages(2)
            let feed = try open(kind, source)
            for count in 3...20 {
                source.messages = Self.messages(count)
                // Real time only: the next row may come while the feed still has work due for the last one.
                pump(feed.view, for: 0.05)
            }
            pumpUntilQuiet(feed)
            func assertAtBottom(_ name: String, line: UInt = #line) {
                XCTAssertGreaterThan(feed.bottomOffset, 0, "\(kind) \(name) overflows", line: line)
                XCTAssertEqual(feed.fromEnd, 0, accuracy: 1, "\(kind) \(name)", line: line)
            }
            assertAtBottom("row by row")
            source.messages = Self.messages(80)
            pumpUntilQuiet(feed, floor: 0.15)
            assertAtBottom("many at once")
        }
    }

    func testAReaderWhoScrolledUpInAFollowingChatIsNotPulled() throws {
        let source = Source()
        source.messages = Self.messages(60)
        let feed = try open(.following, source)
        let clip = feed.scroll.contentView
        clip.scroll(to: NSPoint(x: 0, y: clip.bounds.origin.y + 400))
        feed.scroll.reflectScrolledClipView(clip)
        pumpUntilQuiet(feed)
        let before = feed.drawnRows
        XCTAssertGreaterThan(before.count, 2)
        source.messages = Self.messages(70)
        pumpUntilQuiet(feed)
        XCTAssertGreaterThan(feed.fromEnd, 400, "the new rows are below the reader")
        let after = feed.drawnRows
        XCTAssertEqual(after.count, before.count)
        for (old, new) in zip(before, after) {
            XCTAssertEqual(new, old, accuracy: 1, "the rows being read stay put")
        }
    }

    /// The follow tracker still measures the real content, not the box that fills the view: a short chat has no
    /// scroll to reach its top with, so it loads earlier messages by itself; a long one at its bottom does not.
    func testAShortChatLoadsEarlierMessagesByItself() throws {
        for (count, loads) in [(2, true), (60, false)] {
            let source = Source()
            source.messages = Self.messages(count)
            source.hasEarlier = true
            let feed = try open(.following, source)
            XCTAssertEqual(feed.log.earlierLoads > 0, loads, "\(count) messages")
        }
    }

    /// #3458: a short chat's own page is the layout's, not the reader's, so a host that tells them apart hears it as
    /// such (its failure shows no error); a reader who scrolls up to the top asks for the page themselves.
    func testAShortChatsOwnPageIsTheLayoutsAndAScrollToTheTopIsTheReaders() throws {
        let short = Source()
        short.messages = Self.messages(2)
        short.hasEarlier = true
        short.hasLayoutLoad = true
        let feed = try open(.following, short)
        XCTAssertGreaterThan(feed.log.layoutLoads, 0)
        XCTAssertEqual(feed.log.earlierLoads, 0, "nobody asked")

        let long = Source()
        long.messages = Self.messages(60)
        long.hasEarlier = true
        long.hasLayoutLoad = true
        let read = try open(.following, long)
        XCTAssertEqual(read.log.earlierLoads + read.log.layoutLoads, 0)
        let clip = read.scroll.contentView
        let top = (read.scroll.documentView?.frame.height ?? 0) - clip.bounds.height
        clip.scroll(to: NSPoint(x: 0, y: top))
        read.scroll.reflectScrolledClipView(clip)
        pumpUntilQuiet(read)
        XCTAssertGreaterThan(read.log.earlierLoads, 0, "the reader's page")
        XCTAssertEqual(read.log.layoutLoads, 0)
    }

    /// #3458: after the layout's page failed with nobody told, a short chat's top row is the reader's button; the
    /// layout asks no more.
    func testAShortChatWhosePageFailedQuietlyOffersTheReaderTheButton() throws {
        // SwiftUI builds its accessibility tree only for a screen reader.
        Self.setScreenReader(true)
        defer { Self.setScreenReader(false) }
        for failed in [false, true] {
            let source = Source()
            source.messages = Self.messages(2)
            source.hasEarlier = true
            source.hasLayoutLoad = true
            source.earlierPageFailed = failed
            let feed = try open(.following, source)
            XCTAssertEqual(feed.log.layoutLoads > 0, !failed, "failed: \(failed)")
            let button = Self.earlierButton(in: feed.view)
            guard failed else {
                XCTAssertNil(button, "a page on its way")
                continue
            }
            _ = try XCTUnwrap(button).accessibilityPerformPress?()
            XCTAssertEqual(feed.log.earlierLoads, 1, "the reader's page")
            XCTAssertEqual(feed.log.layoutLoads, 0)
        }
    }

    /// After a page failed with nobody told, the reader who scrolls a long chat up to its top row asks for the page
    /// (the reader's load, told if it fails), never the layout's quiet one (#3458; fix round 2 took F4 back).
    func testAfterAQuietFailureTheReadersScrollToTheTopAsks() throws {
        let long = Source()
        long.messages = Self.messages(60)
        long.hasEarlier = true
        long.hasLayoutLoad = true
        long.earlierPageFailed = true
        let read = try open(.following, long)
        let clip = read.scroll.contentView
        let top = (read.scroll.documentView?.frame.height ?? 0) - clip.bounds.height
        clip.scroll(to: NSPoint(x: 0, y: top))
        read.scroll.reflectScrolledClipView(clip)
        pumpUntilQuiet(read)
        XCTAssertEqual(read.log.earlierLoads, 1, "the reader's scroll asks")
        XCTAssertEqual(read.log.layoutLoads, 0, "the layout asks nothing")
    }

    private static func setScreenReader(_ on: Bool) {
        NSApplication.shared.perform(NSSelectorFromString("accessibilitySetValue:forAttribute:"),
                                     with: on as NSNumber, with: "AXEnhancedUserInterface")
    }

    private static func earlierButton(in view: NSView) -> AnyObject? {
        func find(_ element: AnyObject) -> AnyObject? {
            if element.accessibilityRole?() == .button, element.accessibilityLabel?() == SystemRow.earlierLabel {
                return element
            }
            return (element.accessibilityChildren?() ?? []).lazy.compactMap { find($0 as AnyObject) }.first
        }
        return find(view)
    }
}
#endif
