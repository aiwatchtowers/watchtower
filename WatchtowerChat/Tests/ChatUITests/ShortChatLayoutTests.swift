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
    /// under the modifier (the phone's session screens).
    enum Kind: CaseIterable { case following, plain, bare }

    @Observable final class Source {
        var messages: [ChatFeed.Message] = []
        var conversationID: Int64 = 7
        /// Every message drawn as a zero-height row.
        var zeroHeight = false
        var hasEarlier = false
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
                log.items = frames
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
            context.rowActions.loadEarlier = { log.earlierLoads += 1 }
            if source.zeroHeight { context.systemRow = { _ in AnyView(Color.clear.frame(height: 0)) } }
            return ChatFeedView(messages: source.messages, context: context)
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
                        .chatFeedItemFrame()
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
        var offset: CGFloat { scroll.contentView.bounds.origin.y }
        var bottomOffset: CGFloat { max(0, (scroll.documentView?.frame.height ?? 0) - scroll.contentView.bounds.height) }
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

    private func pump(_ view: NSView, for seconds: TimeInterval = 0.15) {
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
        pump(view)
        return Hosted(view: view, scroll: try XCTUnwrap(scrollView(in: view)), log: log)
    }

    /// Changes a feed and fails when its layout does not settle: the passes are counted, so a slow machine does not
    /// matter.
    private func assertSettles(_ name: String, _ feed: Hosted, line: UInt = #line, change: () -> Void) {
        let before = feed.log.passes
        change()
        pump(feed.view, for: 0.05)
        let passes = feed.log.passes - before
        XCTAssertLessThan(passes, Self.passLimit, "\(name): the layout loops", line: line)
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
                    assertSettles("\(name) grows", feed) { source.messages = short + Self.messages(1, from: 900) }
                    assertSettles("\(name) shrinks", feed) { source.messages = short }
                    assertSettles("\(name) lower view", feed) { source.viewHeight = height - 5 }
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
                pump(feed.view, for: 0.05)
            }
            // The following feed jumps to a marker above its column's bottom margin.
            let margin: CGFloat = kind == .following ? 13 : 1
            func assertAtBottom(_ name: String, line: UInt = #line) {
                XCTAssertGreaterThan(feed.bottomOffset, 0, "\(kind) \(name) overflows", line: line)
                XCTAssertEqual(feed.offset, feed.bottomOffset, accuracy: margin, "\(kind) \(name)", line: line)
            }
            assertAtBottom("row by row")
            source.messages = Self.messages(80)
            pump(feed.view)
            assertAtBottom("many at once")
        }
    }

    func testAReaderWhoScrolledUpInAFollowingChatIsNotPulled() throws {
        let source = Source()
        source.messages = Self.messages(60)
        let feed = try open(.following, source)
        let clip = feed.scroll.contentView
        clip.scroll(to: NSPoint(x: 0, y: clip.bounds.origin.y - 400))
        feed.scroll.reflectScrolledClipView(clip)
        pump(feed.view)
        let readerAt = clip.bounds.origin.y
        source.messages = Self.messages(70)
        pump(feed.view)
        XCTAssertEqual(clip.bounds.origin.y, readerAt, accuracy: 1)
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
}
#endif
