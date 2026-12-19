#if os(macOS)
import AppKit
import ChatWire
import SwiftUI
import XCTest
@testable import ChatUI

/// What changes at the newest end of a chat keeps its order and leaves the text being read where it is (#3251).
@MainActor
final class ChatFeedReaderPlaceTests: XCTestCase {
    @Observable final class Source {
        var messages: [ChatFeed.Message] = []
        var footer: [Line]?
        var headerLines: [Line]?
    }

    struct Line: Identifiable {
        let id: String
        var height: CGFloat = 30
    }

    /// Frames in the window, y down.
    final class Frames {
        var byID: [String: CGRect] = [:]
        /// How many times each row was built from scratch: a rebuilt row has lost its state.
        var built: [String: Int] = [:]
    }

    /// Counts in `built` once for the life of its state.
    private struct Built: View {
        let id: String
        let frames: Frames
        @State private var counted = false
        var body: some View {
            Color.blue.frame(height: 4).onAppear {
                guard !counted else { return }
                counted = true
                frames.built[id, default: 0] += 1
            }
        }
    }

    private struct Marked<Content: View>: View {
        let id: String
        let frames: Frames
        @ViewBuilder let content: () -> Content
        var body: some View {
            content().background(GeometryReader { geo in
                Color.clear.onChange(of: geo.frame(in: .global), initial: true) { _, frame in frames.byID[id] = frame }
            })
            .onDisappear { frames.byID[id] = nil }
        }
    }

    private struct Feed: View {
        let source: Source
        let follows: Bool
        let frames: Frames

        private func lines(_ lines: [Line]) -> AnyView {
            AnyView(ForEach(lines) { line in
                Marked(id: line.id, frames: frames) { Color.red.frame(height: line.height) }
            })
        }

        var body: some View {
            var context = ChatFeedContext()
            context.conversationID = 1
            if follows {
                var follow = ChatFeedFollow(conversationID: 1)
                follow.anchorsBottom = true
                context.follow = follow
            }
            if let footer = source.footer { context.footer = lines(footer) }
            if let header = source.headerLines { context.header = lines(header) }
            context.messageHeader = { [frames] message in
                AnyView(Marked(id: "m\(message.id)", frames: frames) { Built(id: "m\(message.id)", frames: frames) })
            }
            return ChatFeedView(messages: source.messages, context: context)
        }
    }

    private struct Hosted {
        let source: Source
        let frames: Frames
        let window: NSWindow
        let scroll: NSScrollView
        var fromEnd: CGFloat { scroll.contentView.bounds.origin.y }
        func top(_ id: String) -> CGFloat? { frames.byID[id]?.minY }
    }

    private var windows: [NSWindow] = []
    override func tearDown() {
        windows.forEach { $0.close() }
        windows = []
        super.tearDown()
    }

    private func open(follows: Bool, messages: [ChatFeed.Message], footer: [Line]? = nil, header: [Line]? = nil) throws -> Hosted {
        let source = Source(), frames = Frames()
        source.messages = messages
        source.footer = footer
        source.headerLines = header
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 800, height: 600), styleMask: [.titled],
                              backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        let host = NSHostingView(rootView: Feed(source: source, follows: follows, frames: frames))
        window.contentView = host
        windows.append(window)
        settle()
        return Hosted(source: source, frames: frames, window: window, scroll: try XCTUnwrap(Self.scrollView(in: host)))
    }

    private static func scrollView(in view: NSView) -> NSScrollView? {
        if let scroll = view as? NSScrollView, scroll.documentView != nil { return scroll }
        return view.subviews.lazy.compactMap(scrollView(in:)).first
    }

    /// Lays the windows out without showing them.
    private func settle() {
        for _ in 0..<40 {
            for window in windows {
                window.contentView?.layoutSubtreeIfNeeded()
                window.displayIfNeeded()
            }
            RunLoop.main.run(until: Date().addingTimeInterval(0.005))
        }
    }

    private func scroll(_ hosted: Hosted, up points: CGFloat) {
        let clip = hosted.scroll.contentView
        for _ in 0..<5 {
            clip.scroll(to: NSPoint(x: 0, y: clip.bounds.origin.y + points / 5))
            hosted.scroll.reflectScrolledClipView(clip)
            settle()
        }
    }

    private static func messages(_ ids: ClosedRange<Int64>) -> [ChatFeed.Message] {
        ids.map { ChatUIFixtures.message($0, role: $0.isMultiple(of: 2) ? "user" : "assistant", text: "Message \($0)") }
    }

    private static func reply(_ id: Int64, lines: Int) -> ChatFeed.Message {
        ChatUIFixtures.message(id, role: "assistant",
                               text: (1...lines).map { "Line \($0) of the reply." }.joined(separator: "\n\n"))
    }

    private static func keepsLastRow(_ change: (Source) -> Void, base: [ChatFeed.Message]) -> Bool {
        let source = Source()
        source.messages = base + [reply(60, lines: 8)]
        change(source)
        return source.messages.last?.id == 60
    }

    // MARK: - Order

    func testAFooterAndAHeaderOfSeveralViewsKeepTheirOrder() throws {
        for follows in [false, true] {
            let lines = ["a", "b", "c"].map { Line(id: $0) }
            let hosted = try open(follows: follows, messages: Self.messages(1...3), footer: lines,
                                  header: ["x", "y", "z"].map { Line(id: $0) })
            let order = ["x", "y", "z", "m1", "m2", "m3", "a", "b", "c"]
            XCTAssertEqual(try order.sorted { try XCTUnwrap(hosted.top($0)) < XCTUnwrap(hosted.top($1)) }, order,
                           "follows: \(follows)")
        }
    }

    func testAnEmptyFooterTakesNoRoom() throws {
        let without = try open(follows: true, messages: Self.messages(1...60))
        let with = try open(follows: true, messages: Self.messages(1...60), footer: [])
        XCTAssertEqual(try XCTUnwrap(with.top("m60")), try XCTUnwrap(without.top("m60")), accuracy: 1)
    }

    // MARK: - Following

    /// Scrolled back almost to the end, the feed follows again and goes on following as the reply is written.
    func testAFeedNearItsEndGoesOnFollowingAReplyThatGrows() throws {
        let hosted = try open(follows: true, messages: Self.messages(1...59) + [Self.reply(60, lines: 10)])
        scroll(hosted, up: 120)
        scroll(hosted, up: -100)
        XCTAssertEqual(hosted.fromEnd, 20, accuracy: 2)
        for lines in [11, 13, 20] {
            hosted.source.messages = Self.messages(1...59) + [Self.reply(60, lines: lines)]
            settle()
            XCTAssertEqual(hosted.fromEnd, 0, accuracy: 1, "at \(lines) lines")
        }
    }

    /// The pane made taller is no scroll: a feed near its end goes on following.
    func testATallerPaneKeepsAFeedNearItsEndFollowing() throws {
        let hosted = try open(follows: true, messages: Self.messages(1...60))
        scroll(hosted, up: 120)
        scroll(hosted, up: -100)
        hosted.window.setContentSize(NSSize(width: 800, height: 700))
        settle()
        hosted.source.messages += [Self.reply(61, lines: 4)]
        settle()
        XCTAssertEqual(hosted.fromEnd, 0, accuracy: 1)
    }

    /// A new row gives the reader's next scroll up no pull back down.
    func testAScrollRightAfterANewRowIsTheReaders() throws {
        let hosted = try open(follows: true, messages: Self.messages(1...60))
        hosted.source.messages += [Self.reply(61, lines: 4)]
        for _ in 0..<3 { hosted.window.contentView?.layoutSubtreeIfNeeded(); RunLoop.main.run(until: Date()) }
        let clip = hosted.scroll.contentView
        clip.scroll(to: NSPoint(x: 0, y: 60))
        hosted.scroll.reflectScrolledClipView(clip)
        settle()
        XCTAssertEqual(hosted.fromEnd, 60, accuracy: 2)
    }

    // MARK: - The reader's place

    /// A reply that grew out of sight is met at its first line: each step of the scroll down moves the text by that step.
    func testScrollingDownIntoAReplyThatGrewOutOfSightIsSmooth() throws {
        for follows in [false, true] {
            let base = Self.messages(1...59)
            let hosted = try open(follows: follows, messages: base + [Self.reply(60, lines: 8)])
            scroll(hosted, up: 1200)
            hosted.source.messages = base + [Self.reply(60, lines: 60)]
            settle()
            var steps = 0
            while hosted.fromEnd > 41, steps < 200 {
                let before = hosted.frames.byID.filter { $0.value.minY > 50 && $0.value.minY < 590 }
                scroll(hosted, up: -40)
                for (id, frame) in before {
                    XCTAssertEqual(hosted.top(id) ?? .infinity, frame.minY - 40, accuracy: 2,
                                   "\(id) at step \(steps); follows: \(follows)")
                }
                steps += 1
            }
            XCTAssertGreaterThan(steps, 50, "the whole reply was scrolled through; follows: \(follows)")
        }
    }

    /// Every change at the newest end, with the reader further up: the row being read does not move.
    /// A row's state is the owner's: a half-typed card edit, picked answers, opened steps. A new message must not
    /// take it from a row on screen.
    func testANewMessageKeepsTheStateOfTheRowsOnScreen() throws {
        for follows in [false, true] {
            let feed = try open(follows: follows, messages: Self.messages(1...40))
            for id in Int64(41)...44 {
                feed.source.messages = Self.messages(1...id)
                settle()
                XCTAssertEqual(feed.frames.built["m\(id - 1)"], 1, "follows \(follows): message \(id - 1) was rebuilt")
                XCTAssertNotNil(feed.top("m\(id - 1)"), "follows \(follows): message \(id - 1) is on screen")
            }
            XCTAssertEqual(feed.frames.built["m40"], 1, "follows \(follows): the first newest row stays as it was")
        }
    }

    /// A growing reply lays the feed out once a step: the guess of the older rows' height does not follow its size.
    func testAGrowingReplyDoesNotShakeTheContentHeight() throws {
        for follows in [false, true] {
            let older = (Int64(1)...4).map { Self.reply($0, lines: Int($0)) }
            let feed = try open(follows: follows, messages: older + [Self.reply(5, lines: 20)])
            let document = try XCTUnwrap(feed.scroll.documentView)
            var changes = 0
            document.postsFrameChangedNotifications = true
            let observer = NotificationCenter.default.addObserver(
                forName: NSView.frameDidChangeNotification, object: document, queue: nil
            ) { _ in changes += 1 }
            defer { NotificationCenter.default.removeObserver(observer) }
            let steps = 21...60
            for lines in steps {
                feed.source.messages = older + [Self.reply(5, lines: lines)]
                settle()
            }
            XCTAssertGreaterThanOrEqual(changes, steps.count, "follows \(follows): the reply grew")
            XCTAssertLessThanOrEqual(changes, steps.count * 2, "follows \(follows): the height changed \(changes) times")
        }
    }

    func testChangesAtTheNewestEndLeaveTheReaderInPlace() throws {
        let base = Self.messages(1...59)
        let tall = [Line(id: "p1", height: 120), Line(id: "p2", height: 60)]
        let changes: [(String, [Line]?, (Source) -> Void)] = [
            ("a row arrives", nil, { $0.messages += [Self.reply(61, lines: 3)] }),
            ("five rows arrive", nil, { $0.messages += Self.messages(61...65) }),
            ("the newest row grows", nil, { $0.messages = base + [Self.reply(60, lines: 12)] }),
            ("the newest row shrinks", nil, { $0.messages = base + [Self.reply(60, lines: 3)] }),
            ("the newest row goes", nil, { $0.messages = base }),
            ("a row arrives and the last one grows", nil,
             { $0.messages = base + [Self.reply(60, lines: 12), Self.reply(61, lines: 3)] }),
            ("the newest row is replaced by a taller one", nil, { $0.messages = base + [Self.reply(61, lines: 12)] }),
            ("a card appears under the messages", nil, { $0.footer = tall }),
            ("one card of two goes", tall, { $0.footer = [tall[1]] }),
            ("both cards go", tall, { $0.footer = nil }),
            ("a card becomes a message", tall, { $0.footer = nil; $0.messages += [Self.reply(61, lines: 4)] })
        ]
        for follows in [false, true] {
            for up in [100, 150, 260] as [CGFloat] {
                for (name, footer, change) in changes {
                    // A plain feed goes to its end whenever its last row is another one.
                    if !follows, !Self.keepsLastRow(change, base: base) { continue }
                    let hosted = try open(follows: follows, messages: base + [Self.reply(60, lines: 8)], footer: footer)
                    scroll(hosted, up: up)
                    XCTAssertEqual(hosted.fromEnd, up, accuracy: 2, name)
                    // The row at the top of the view: far above every change.
                    let read = try XCTUnwrap(hosted.frames.byID.filter { $0.key.hasPrefix("m") && $0.value.minY > 20 }
                        .min { $0.value.minY < $1.value.minY })
                    change(hosted.source)
                    settle()
                    // Less is left below the reader than went: the end is as far down as the feed goes.
                    if hosted.fromEnd < 1, let top = hosted.top(read.key), top >= read.value.minY { continue }
                    let label = "\(name); \(Int(up)) pt up; follows: \(follows); row \(read.key)"
                    XCTAssertEqual(hosted.top(read.key) ?? .infinity, read.value.minY, accuracy: 2, label)
                    hosted.window.close()
                    windows.removeLast()
                }
            }
        }
    }
}
#endif
