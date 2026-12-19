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
                    MainActor.assumeIsolated { frames.items = items }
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
                                  backing: .buffered, defer: false)
            window.isReleasedWhenClosed = false
            window.contentView = NSHostingView(rootView: Feed(source: source, follows: follows, frames: frames))
            window.alphaValue = 0.01
            window.ignoresMouseEvents = true
            window.orderBack(nil)
            defer { window.close() }
            settle(0.8)
            for added in [0, 1, 3, 10, 2, 25] as [Int64] {
                let last = (source.messages.last?.id ?? start) + added
                source.messages = Self.messages(start...last)
                settle(1.2)
                let shown = frames.items.filter { $0.height > 1 && $0.maxY > 0 && $0.minY < height }
                XCTAssertFalse(shown.isEmpty, "blank after +\(added) at \(last)", file: file, line: line)
                let end = frames.items.map(\.maxY).max() ?? .infinity
                XCTAssertEqual(end, height, accuracy: 40, "newest row's end after +\(added) at \(last)",
                               file: file, line: line)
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
                                  backing: .buffered, defer: false)
            window.isReleasedWhenClosed = false
            let host = NSHostingView(rootView: Feed(source: source, follows: follows, frames: frames))
            window.contentView = host
            window.alphaValue = 0.01
            window.ignoresMouseEvents = true
            window.orderBack(nil)
            defer { window.close() }
            settle(0.8)
            let scroll = try XCTUnwrap(Self.scrollView(in: host))
            for _ in 0..<10 {
                try Self.wheelUp(40, in: scroll)
                settle(0.05)
            }
            settle(0.3)
            let tallest = { frames.items.max { $0.height < $1.height } ?? .zero }
            let before = tallest()
            XCTAssertGreaterThan(before.maxY, 900, "the reader is up inside the reply; follows: \(follows)")
            for lines in [81, 84, 95] {
                source.messages = Self.messages(150...199) + [reply(lines)]
                settle(0.5)
                XCTAssertGreaterThan(tallest().height, before.height, "the reply grew; follows: \(follows)")
                XCTAssertEqual(tallest().minY, before.minY, accuracy: 2, "at \(lines) lines; follows: \(follows)")
            }
        }
    }

    private static func scrollView(in view: NSView) -> NSScrollView? {
        if let scroll = view as? NSScrollView, scroll.documentView != nil { return scroll }
        return view.subviews.lazy.compactMap(scrollView(in:)).first
    }

    private static func wheelUp(_ points: Int32, in scroll: NSScrollView) throws {
        let event = try XCTUnwrap(CGEvent(scrollWheelEvent2Source: nil, units: .pixel, wheelCount: 1, wheel1: points,
                                          wheel2: 0, wheel3: 0))
        scroll.scrollWheel(with: try XCTUnwrap(NSEvent(cgEvent: event)))
    }

    private func settle(_ seconds: TimeInterval) { RunLoop.main.run(until: Date().addingTimeInterval(seconds)) }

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
