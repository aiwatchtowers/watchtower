#if os(macOS)
import AppKit
import ChatWire
import SwiftUI
import XCTest
@testable import ChatUI

/// The newest message stays on screen as messages arrive (#3251). A lazy stack placed at its bottom by guessed row
/// heights could lay out no row at all there, until the reader scrolled up.
@MainActor
final class ChatFeedNewestRowTests: XCTestCase {
    @Observable final class Source { var messages: [ChatFeed.Message] = [] }
    final class Frames { var items: [CGRect] = [] }

    private struct Feed: View {
        let source: Source
        let follows: Bool
        let frames: Frames

        var body: some View {
            var context = ChatFeedContext()
            context.conversationID = 1
            if follows {
                var follow = ChatFeedFollow(conversationID: 1)
                follow.anchorsBottom = true
                context.follow = follow
            }
            return ChatFeedView(messages: source.messages, context: context)
                .environment(\.chatFeedMeasuresItems, true)
                .onPreferenceChange(ChatFeedItemFramesKey.self) { [frames] items in
                    MainActor.assumeIsolated { frames.items = items.map(\.frame) }
                }
        }
    }

    func testPlainFeedKeepsItsNewestRowOnScreenAsMessagesArrive() {
        assertNewestRowStaysOnScreen(follows: false)
    }

    func testFollowingFeedKeepsItsNewestRowOnScreenAsMessagesArrive() {
        assertNewestRowStaysOnScreen(follows: true)
    }

    private func assertNewestRowStaysOnScreen(follows: Bool, file: StaticString = #filePath, line: UInt = #line) {
        let height: CGFloat = 700
        for start in stride(from: Int64(100), through: 1000, by: 180) {
            let source = Source(), frames = Frames()
            source.messages = Self.messages(start...(start + 50))
            let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 800, height: height), styleMask: [.titled],
                                  backing: .buffered, defer: true)
            window.isReleasedWhenClosed = false
            window.contentView = NSHostingView(rootView: Feed(source: source, follows: follows, frames: frames))
            defer { window.close() }
            settle(window, frames)
            for added in [0, 1, 3, 10, 2, 25] as [Int64] {
                let last = (source.messages.last?.id ?? start) + added
                source.messages = Self.messages(start...last)
                settle(window, frames)
                // Once more by the clock: what a timer does later must not take the row away either.
                for later in added == 25 ? [false, true] : [false] {
                    if later { RunLoop.main.run(until: Date().addingTimeInterval(0.4)); settle(window, frames) }
                    let shown = frames.items.filter { $0.height > 1 && $0.maxY > 0 && $0.minY < height }
                    XCTAssertFalse(shown.isEmpty, "blank after +\(added) at \(last), later: \(later)", file: file, line: line)
                    let end = frames.items.map(\.maxY).max() ?? .infinity
                    XCTAssertEqual(end, height, accuracy: 40, "newest row's end after +\(added) at \(last), later: \(later)",
                                   file: file, line: line)
                }
            }
        }
    }

    /// The reader scrolled up inside a long reply that is still being written: the text they read stays put.
    func testAReplyThatGrowsDoesNotMoveTheReaderInsideIt() throws {
        for follows in [false, true] {
            let source = Source(), frames = Frames()
            func reply(_ lines: Int) -> ChatFeed.Message {
                let text = (1...lines).map { "Line \($0) of the reply." }.joined(separator: "\n\n")
                return ChatUIFixtures.message(200, role: "assistant", text: text)
            }
            source.messages = Self.messages(150...199) + [reply(80)]
            let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 800, height: 700), styleMask: [.titled],
                                  backing: .buffered, defer: true)
            window.isReleasedWhenClosed = false
            let host = NSHostingView(rootView: Feed(source: source, follows: follows, frames: frames))
            window.contentView = host
            defer { window.close() }
            settle(window, frames)
            let scroll = try XCTUnwrap(Self.scrollView(in: host))
            for _ in 0..<10 {
                scroll.contentView.scroll(to: NSPoint(x: 0, y: scroll.contentView.bounds.origin.y + 40))
                scroll.reflectScrolledClipView(scroll.contentView)
                settle(window, frames)
            }
            settle(window, frames)
            let tallest = { frames.items.max { $0.height < $1.height } ?? .zero }
            let before = tallest()
            XCTAssertGreaterThan(before.maxY, 900, "the reader is up inside the reply; follows: \(follows)")
            for lines in [81, 84, 95] {
                source.messages = Self.messages(150...199) + [reply(lines)]
                settle(window, frames)
                XCTAssertGreaterThan(tallest().height, before.height, "the reply grew; follows: \(follows)")
                XCTAssertEqual(tallest().minY, before.minY, accuracy: 2, "at \(lines) lines; follows: \(follows)")
            }
        }
    }

    private static func scrollView(in view: NSView) -> NSScrollView? {
        if let scroll = view as? NSScrollView, scroll.documentView != nil { return scroll }
        return view.subviews.lazy.compactMap(scrollView(in:)).first
    }

    /// Lays the window out, without showing it, until nothing has moved for ten turns. No clock: these tests have many
    /// steps, which would take minutes on a runner.
    private func settle(_ window: NSWindow, _ frames: Frames) {
        let scroll = window.contentView.flatMap(Self.scrollView(in:))
        func look() -> [CGRect] {
            [scroll?.contentView.bounds ?? .zero, scroll?.documentView?.frame ?? .zero] + frames.items
        }
        var last = look(), still = 0
        for _ in 0..<500 where still < 10 {
            window.contentView?.layoutSubtreeIfNeeded()
            window.displayIfNeeded()
            RunLoop.main.run(until: Date())
            let now = look()
            still = now == last ? still + 1 : 0
            last = now
        }
        XCTAssertEqual(still, 10, "the feed never comes to rest")
    }

    /// Replies of very different heights: the lazy stack's guess is wrong for most of them.
    private static func messages(_ ids: ClosedRange<Int64>) -> [ChatFeed.Message] {
        ids.map { id in
            guard !id.isMultiple(of: 2) else { return ChatUIFixtures.message(id, role: "user", text: "Question \(id)") }
            let blocks = id.isMultiple(of: 11) ? 61 : Int(id % 7) + 1
            let block = "Some **bold** text and `code` here, long enough to wrap around.\n\n- item one\n- item two\n\n"
            return ChatUIFixtures.message(id, role: "assistant",
                                          text: "## Answer \(id)\n\n" + String(repeating: block, count: blocks))
        }
    }
}
#endif
