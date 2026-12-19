@testable import ChatUI
import ChatWire
import QuartzCore
import SwiftUI
import UIKit
import XCTest
@testable import WatchtowerMobile

/// The phone's Workchat open on a real UIScrollView (#3118): the feed shows a placeholder that fits, then the session's
/// chat arrives in one update and overflows; it must end at its bottom, not at the oldest message. Animations stay on,
/// as on a phone.
@MainActor
final class BottomAnchoredScrollPhoneTests: XCTestCase {
    @Observable final class Source {
        var ids: [Int] = []
        /// Rows drawn with another number of words than their id gives.
        var words: [Int: Int] = [:]
        /// A bar over the feed's top and a composer over its bottom, as safe area insets.
        var barHeight: CGFloat = 0
        var composerHeight: CGFloat = 0
        /// Where the rows were last laid out, in the window.
        @ObservationIgnored var frames: [Int: CGRect] = [:]
    }

    private struct Feed: View {
        let source: Source
        var body: some View {
            BubbleFeed {
                ForEach(source.ids.reversed(), id: \.self) { id in
                    Text("Row \(id) " + String(repeating: "word ", count: source.words[id] ?? (id % 9) * 8))
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .onGeometryChange(for: CGRect.self) { $0.frame(in: .global) } action: { source.frames[id] = $0 }
                        .bottomUpItem()
                }
                if source.ids.isEmpty { Text("Asking your Mac…").bottomUpItem() }
            }
            .safeAreaInset(edge: .top, spacing: 0) { Color.clear.frame(height: source.barHeight) }
            .safeAreaInset(edge: .bottom, spacing: 0) { Color.clear.frame(height: source.composerHeight) }
        }
    }

    private func scrollView(in view: UIView) -> UIScrollView? {
        if let scroll = view as? UIScrollView { return scroll }
        for sub in view.subviews { if let found = scrollView(in: sub) { return found } }
        return nil
    }

    private func turn(_ times: Int = 60) {
        for _ in 0..<times {
            CATransaction.flush()
            RunLoop.main.run(mode: .default, before: .distantPast)
        }
    }

    /// A feed on screen in a window of its own, closed by the test's teardown.
    private func open(_ source: Source) throws -> UIScrollView { try open(Feed(source: source)) }

    private func open(_ view: some View) throws -> UIScrollView {
        let scene = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first
        let window = scene.map { UIWindow(windowScene: $0) } ?? UIWindow(frame: UIScreen.main.bounds)
        if let scene { window.frame = scene.screen.bounds }
        window.rootViewController = UIHostingController(rootView: view)
        window.makeKeyAndVisible()
        addTeardownBlock { @MainActor in
            window.isHidden = true
            window.rootViewController = nil
        }
        turn()
        return try XCTUnwrap(scrollView(in: window))
    }

    /// A chat shorter than the screen sits at the bottom of what its bar and composer leave visible, with nothing to
    /// scroll (#3234).
    func testAShortChatSitsAtTheBottomWithNothingToScroll() throws {
        for (bar, composer) in [(0, 0), (0, 90), (60, 0), (60, 90)] as [(CGFloat, CGFloat)] {
            let name = "bar \(bar), composer \(composer)"
            let source = Source()
            source.barHeight = bar
            source.composerHeight = composer
            let scroll = try open(source)
            source.ids = [1, 2, 3]
            turn()
            XCTAssertEqual(source.frames.count, 3, name)
            try assertNewestRowAtTheBottom(name, source, scroll)
            let insets = scroll.adjustedContentInset
            XCTAssertLessThanOrEqual(scroll.contentSize.height + insets.top + insets.bottom, scroll.bounds.height + 0.5,
                                     "\(name): nothing to scroll")
            XCTAssertEqual(scroll.contentOffset.y, -insets.top, accuracy: 1, "\(name): at rest")
        }
    }

    func testFeedThatJumpsFromAPlaceholderToALongChatEndsAtBottom() throws {
        let source = Source()
        let scroll = try open(source)
        source.ids = Array(1...300)
        turn()
        XCTAssertGreaterThan(scroll.contentSize.height, scroll.bounds.height)
        try assertNewestRowAtTheBottom("overflowed", source, scroll)
    }

    /// The part of the window the bars leave visible.
    private func visible(_ source: Source, _ scroll: UIScrollView) throws -> CGRect {
        let window = try XCTUnwrap(scroll.window)
        return window.bounds.inset(by: window.safeAreaInsets)
            .inset(by: UIEdgeInsets(top: source.barHeight, left: 0, bottom: source.composerHeight, right: 0))
    }

    private func assertNewestRowAtTheBottom(
        _ name: String,
        _ source: Source,
        _ scroll: UIScrollView,
        line: UInt = #line
    ) throws {
        let newest = try XCTUnwrap(source.ids.last)
        let frame = try XCTUnwrap(source.frames[newest], "\(name): row \(newest) is not laid out", line: line)
        let gap = try visible(source, scroll).maxY - frame.maxY
        XCTAssertGreaterThanOrEqual(gap, 0, "\(name): above the composer", line: line)
        XCTAssertLessThan(gap, 40, "\(name): at the bottom", line: line)
    }

    /// The chat is there when the screen opens (a kept copy): it opens at its newest row, and stays there as rows
    /// arrive and as the composer grows with the keyboard.
    func testALoadedChatOpensAtItsNewestRowAndStaysThere() throws {
        for (bar, composer) in [(0, 0), (60, 90)] as [(CGFloat, CGFloat)] {
            let name = "bar \(bar), composer \(composer)"
            let source = Source()
            source.barHeight = bar
            source.composerHeight = composer
            source.ids = Array(1...200)
            let scroll = try open(source)
            try assertNewestRowAtTheBottom("\(name), opened", source, scroll)
            for count in 201...215 {
                source.ids = Array(1...count)
                turn(20)
                try assertNewestRowAtTheBottom("\(name), \(count) rows", source, scroll)
            }
            source.composerHeight = composer + 300
            turn()
            try assertNewestRowAtTheBottom("\(name), keyboard", source, scroll)
            source.composerHeight = composer
            turn()
            try assertNewestRowAtTheBottom("\(name), keyboard gone", source, scroll)
        }
    }

    /// Rows that arrive while the reader is further up leave the text they read where it was.
    func testNewRowsLeaveAReaderFurtherUpInPlace() throws {
        let source = Source()
        source.ids = Array(1...200)
        let scroll = try open(source)
        for _ in 0..<15 {
            scroll.contentOffset.y += Self.towardOlder * 60
            turn(5)
        }
        turn()
        let area = try visible(source, scroll)
        let before = source.frames.filter { $0.value.minY > area.minY && $0.value.maxY < area.maxY }
        XCTAssertGreaterThan(before.count, 3)
        XCTAssertFalse(before.keys.contains(200), "the reader left the newest row")
        source.ids = Array(1...210)
        turn()
        for (id, frame) in before {
            XCTAssertEqual(try XCTUnwrap(source.frames[id]).minY, frame.minY, accuracy: 1, "row \(id)")
        }
    }

    /// Whatever else changes at the newest end, the rows being read stay: a reply grows or shrinks, the newest row goes,
    /// is replaced, or is followed by another while it grows.
    func testChangesAtTheNewestEndLeaveAReaderFurtherUpInPlace() throws {
        let base = Array(1...199)
        let changes: [(String, (Source) -> Void)] = [
            ("grows", { $0.words[200] = 300 }),
            ("shrinks", { $0.words[200] = 60 }),
            ("goes", { $0.ids = base }),
            ("is replaced", { $0.words[201] = 300; $0.ids = base + [201] }),
            ("grows and a row arrives", { $0.words[200] = 300; $0.ids = base + [200, 201] })
        ]
        for (name, change) in changes {
            let source = Source()
            source.ids = base + [200]
            source.words[200] = 150
            let scroll = try open(source)
            for _ in 0..<15 {
                scroll.contentOffset.y += Self.towardOlder * 60
                turn(5)
            }
            turn()
            let area = try visible(source, scroll)
            let before = source.frames.filter { $0.value.minY > area.minY && $0.value.maxY < area.maxY && $0.key < 199 }
            XCTAssertGreaterThan(before.count, 3, name)
            change(source)
            turn()
            for (id, frame) in before {
                XCTAssertEqual(try XCTUnwrap(source.frames[id]).minY, frame.minY, accuracy: 1, "\(name): row \(id)")
            }
        }
    }

    @Observable final class ChatSource {
        var messages: [ChatFeed.Message] = []
        /// Where the messages were last laid out, in the window.
        @ObservationIgnored var frames: [Int64: CGRect] = [:]
    }

    private struct Chat: View {
        let source: ChatSource
        var body: some View {
            var context = ChatFeedContext()
            var follow = ChatFeedFollow(conversationID: 1)
            follow.anchorsBottom = true
            context.follow = follow
            context.messageHeader = { [source] message in
                AnyView(Color.blue.frame(height: 4)
                    .onGeometryChange(for: CGRect.self) { $0.frame(in: .global) } action: { source.frames[message.id] = $0 }
                    .onDisappear { source.frames[message.id] = nil })
            }
            return ChatFeedView(messages: source.messages, context: context)
        }
    }

    private static func message(_ id: Int64, lines: Int = 1) -> ChatFeed.Message {
        ChatFeed.Message(id: id, role: "assistant", text: (1...lines).map { "Line \($0) of \(id)." }.joined(separator: "\n\n"),
                         status: "complete", errorCode: nil, createdAt: Date(timeIntervalSince1970: 0), steps: [], parts: nil)
    }

    /// The chat feed keeps its newest rows outside the lazy stack (`NewestRows`): near its end and far from it the text
    /// being read stays, whatever the newest rows do, and the way back ends at the newest one.
    func testAChatThatGoesOnLeavesAReaderFurtherUpInPlace() throws {
        for screens in [0.5, 1.5, 4] as [CGFloat] {
            let name = "\(screens) screens up"
            let base = (Int64(1)...80).map { Self.message($0) }
            let source = ChatSource()
            source.messages = base
            let scroll = try open(Chat(source: source))
            source.messages = base + [Self.message(81, lines: 6)]
            turn()
            let height = scroll.bounds.height
            while scroll.contentOffset.y < height * screens - 1 {
                let before = scroll.contentOffset.y
                scroll.contentOffset.y = min(height * screens, before + 60)
                turn(5)
                guard scroll.contentOffset.y > before else { break }
            }
            turn()
            XCTAssertEqual(scroll.contentOffset.y, height * screens, accuracy: 2, name)
            let before = source.frames.filter { $0.value.minY > 100 && $0.value.maxY < height - 100 && $0.key < 80 }
            XCTAssertGreaterThan(before.count, 2, name)
            let steps: [[ChatFeed.Message]] = [
                [Self.message(81, lines: 20)],
                [Self.message(81, lines: 20), Self.message(82, lines: 3)],
                [Self.message(81, lines: 20), Self.message(82, lines: 40)],
                [Self.message(81, lines: 20), Self.message(82, lines: 40), Self.message(83)]
            ]
            for (index, newest) in steps.enumerated() {
                source.messages = base + newest
                turn()
                for (id, frame) in before {
                    XCTAssertEqual(source.frames[id]?.minY ?? .infinity, frame.minY, accuracy: 1,
                                   "\(name), step \(index): message \(id)")
                }
            }
            for _ in 0..<400 where scroll.contentOffset.y > 0 {
                scroll.contentOffset.y = max(0, scroll.contentOffset.y - 60)
                turn(3)
            }
            turn()
            XCTAssertNotNil(source.frames[83], "\(name): the newest message is drawn")
        }
    }

    /// A tap on the status bar would go to offset 0: the newest end, away from what the reader reads.
    func testTheStatusBarTapDoesNotMoveTheChat() throws {
        let source = Source()
        source.ids = Array(1...200)
        XCTAssertFalse(try open(source).scrollsToTop)
    }

    /// Which way the offset grows toward older rows.
    private static let towardOlder: CGFloat = 1
}
