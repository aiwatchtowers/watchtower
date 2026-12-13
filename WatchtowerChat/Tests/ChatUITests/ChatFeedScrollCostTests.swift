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
                              backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        let hosting = NSHostingView(rootView: view)
        hosting.frame = window.contentLayoutRect
        window.contentView = hosting
        window.orderFrontRegardless()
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
        var bottomOffset: CGFloat { max(0, (scroll.documentView?.frame.height ?? 0) - clip.bounds.height) }
    }

    private func open(_ root: some View) throws -> Hosted {
        let (window, view) = host(root)
        for _ in 0..<60 { pump(window, view) }
        return Hosted(window: window, view: view, scroll: try XCTUnwrap(scrollView(in: view)))
    }

    private func scroll(_ hosted: Hosted, to y: CGFloat) {
        hosted.clip.scroll(to: NSPoint(x: 0, y: min(max(0, y), hosted.bottomOffset)))
        hosted.scroll.reflectScrolledClipView(hosted.clip)
        pump(hosted.window, hosted.view)
    }

    /// Instructions spent scrolling up `steps` steps from the bottom and back down.
    private func scrollCost(_ hosted: Hosted, steps: Int = 80) -> UInt64 {
        for _ in 0..<5 { scroll(hosted, to: hosted.bottomOffset) }
        var y = hosted.clip.bounds.origin.y
        let start = Self.instructions()
        for pass in 0..<2 {
            for _ in 0..<steps {
                y += pass == 0 ? -24 : 24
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
        XCTAssertGreaterThan(hosted.bottomOffset, 0)
        XCTAssertEqual(hosted.clip.bounds.origin.y, hosted.bottomOffset, accuracy: 1)
    }

    func testFollowingFeedOpensAtBottom() throws {
        let hosted = try open(ChatFeedView(messages: Self.messages(120), context: followContext()))
        XCTAssertGreaterThan(hosted.bottomOffset, 0)
        XCTAssertEqual(hosted.clip.bounds.origin.y, hosted.bottomOffset, accuracy: 1)
    }

    @Observable final class Source {
        var messages: [ChatFeed.Message] = []
    }

    private struct LateFeed: View {
        let source: Source
        let context: ChatFeedContext
        var body: some View { ChatFeedView(messages: source.messages, context: context) }
    }

    /// A chat whose messages load after it appeared still lands at the bottom: the size-change role outlives the open.
    func testFeedWhoseMessagesArriveLateLandsAtBottom() throws {
        for context in [plainContext(), followContext()] {
            let source = Source()
            let hosted = try open(LateFeed(source: source, context: context))
            source.messages = Self.messages(120)
            for _ in 0..<60 { pump(hosted.window, hosted.view) }
            XCTAssertGreaterThan(hosted.bottomOffset, 0)
            XCTAssertEqual(hosted.clip.bounds.origin.y, hosted.bottomOffset, accuracy: 1, "follows: \(context.follow != nil)")
        }
    }

    /// The bottom anchor's initial-offset role, left on after the open, made each scroll step about four times
    /// dearer than the same rows in a bare lazy stack; with it limited to the open the feed costs about the same.
    func testFeedScrollCostsAboutAsMuchAsItsBareRows() throws {
        let messages = Self.messages(120)
        let bare = try open(ScrollView {
            LazyVStack(alignment: .leading, spacing: 16) {
                ForEach(ChatFeedLayout.rows(messages: messages, actions: [])) { row in
                    if case let .message(message, parts) = row {
                        ChatMessageRow(message: message, parts: parts, context: ChatPartContext(message: message),
                                       rowActions: ChatRowActions(), isTurnRunning: false)
                    }
                }
            }
            .padding()
        })
        let bareCost = scrollCost(bare)
        for context in [plainContext(), followContext()] {
            let feed = try open(ChatFeedView(messages: messages, context: context))
            let feedCost = scrollCost(feed)
            XCTAssertLessThan(Double(feedCost), Double(bareCost) * 2,
                              "feed \(feedCost) vs bare rows \(bareCost), follows: \(context.follow != nil)")
            print("ChatFeedScrollCost follows=\(context.follow != nil) feed=\(feedCost / 1_000_000)M bare=\(bareCost / 1_000_000)M")
        }
    }
}
