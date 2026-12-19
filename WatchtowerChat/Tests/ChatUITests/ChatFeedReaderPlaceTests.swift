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
        var focus: Int64?
        var conversation: Int64 = 1
        var live: Int64?
        var hasEarlier = false
        var provisional: ChatFeedProvisional?
        /// Told when the feed starts or stops following.
        @ObservationIgnored var onFollowing: (Bool) -> Void = { _ in }
    }

    struct Line: Identifiable {
        let id: String
        var height: CGFloat = 30
    }

    /// Frames in the window, y down.
    final class Frames {
        var byID: [String: CGRect] = [:]
        /// The view each frame is from: a row that moves is drawn anew before the old view goes.
        var owners: [String: UUID] = [:]
        /// How many times each row was built from scratch: a rebuilt row has lost its state.
        var built: [String: Int] = [:]
    }

    /// Counts in `built` once for the life of its state.
    private struct Built: View {
        let id: String
        let frames: Frames
        @State private var counted = false
        var body: some View {
            // Each row's own width: it tells the rows apart in what is drawn (`DrawnRows`).
            Color.blue.frame(width: 100 + (Double(id.dropFirst()) ?? 0), height: 4).onAppear {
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
        @State private var owner = UUID()
        var body: some View {
            content().background(GeometryReader { geo in
                Color.clear.onChange(of: geo.frame(in: .global), initial: true) { _, frame in
                    frames.byID[id] = frame
                    frames.owners[id] = owner
                }
            })
            .onDisappear { if frames.owners[id] == owner { frames.byID[id] = nil } }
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
            context.conversationID = source.conversation
            if follows {
                var follow = ChatFeedFollow(conversationID: source.conversation)
                follow.anchorsBottom = true
                follow.liveMessageID = source.live
                follow.onFollowingChange = { [source] in source.onFollowing($0) }
                context.follow = follow
            }
            if let footer = source.footer { context.footer = lines(footer) }
            if let header = source.headerLines { context.header = lines(header) }
            context.focusMessageID = source.focus
            context.hasEarlier = source.hasEarlier
            context.provisional = source.provisional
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

    /// Lays the windows out until nothing has moved for ten turns, with no clock: a test of many steps would take minutes
    /// on a runner. Not for a feed on its way to its end, which rests by the clock.
    private func settleUntilStill(_ hosted: Hosted) {
        func look() -> [String: CGRect] {
            let more = ["offset": hosted.scroll.contentView.bounds, "content": hosted.scroll.documentView?.frame ?? .zero]
            return hosted.frames.byID.merging(more) { $1 }
        }
        var last = look(), still = 0
        for _ in 0..<500 where still < 10 {
            hosted.window.contentView?.layoutSubtreeIfNeeded()
            hosted.window.displayIfNeeded()
            RunLoop.main.run(until: Date())
            let now = look()
            still = now == last ? still + 1 : 0
            last = now
        }
        XCTAssertEqual(still, 10, "the feed never comes to rest")
    }

    private func scroll(_ hosted: Hosted, up points: CGFloat) {
        let clip = hosted.scroll.contentView
        for _ in 0..<5 {
            clip.scroll(to: NSPoint(x: 0, y: clip.bounds.origin.y + points / 5))
            hosted.scroll.reflectScrolledClipView(clip)
            if points > 0 { settleUntilStill(hosted) } else { settle() }
        }
    }

    /// One scroll event.
    private func step(_ hosted: Hosted, up points: CGFloat) {
        let clip = hosted.scroll.contentView
        clip.scroll(to: NSPoint(x: 0, y: max(0, clip.bounds.origin.y + points)))
        hosted.scroll.reflectScrolledClipView(clip)
        for _ in 0..<6 { hosted.window.contentView?.layoutSubtreeIfNeeded(); RunLoop.main.run(until: Date()) }
    }

    /// The rows that start between two heights and are drawn there: see `DrawnRows`.
    private func shown(_ hosted: Hosted, from top: CGFloat, to bottom: CGFloat) -> [String: CGRect] {
        guard let view = hosted.window.contentView else { return [:] }
        let drawn = DrawnRows.frames(in: view, of: hosted.scroll)
        let viewTop = hosted.window.frame.height - view.frame.height
        return hosted.frames.byID.filter {
            $0.value.minY > top && $0.value.minY < bottom
                && DrawnRows.draws($0.value, drawn: drawn, viewTop: viewTop, sameWidth: true)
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

    /// A footer (the streaming reply of an embedded chat) taller than two views: at its end no message is in view, and
    /// the feed still knows that it is the end.
    func testAFeedFollowsAgainAtTheEndOfATallFooter() throws {
        for back: CGFloat in [300, 280] {
            let hosted = try open(follows: true, messages: Self.messages(1...60), footer: [Line(id: "reply", height: 2_400)])
            var following: [Bool] = []
            hosted.source.onFollowing = { following.append($0) }
            scroll(hosted, up: 300)
            scroll(hosted, up: -back)
            XCTAssertEqual(following, [false, true], "back \(back)")
            hosted.source.footer = [Line(id: "reply", height: 2_600)]
            settle()
            XCTAssertEqual(hosted.fromEnd, 0, accuracy: 1, "back \(back)")
        }
    }

    /// One move takes a reader from far up to near the end, where the newest row is laid out only then: the feed
    /// follows with no further scrolling.
    func testOneMoveBackNearTheEndFollowsAgain() throws {
        for left: CGFloat in [0, 10, 20, 30] {
            let hosted = try open(follows: true, messages: Self.messages(1...200))
            var following: [Bool] = []
            hosted.source.onFollowing = { following.append($0) }
            scroll(hosted, up: 4_000)
            hosted.source.messages += [Self.reply(201, lines: 4)]
            settle()
            step(hosted, up: left - hosted.fromEnd)
            settle()
            XCTAssertEqual(following, [false, true], "left \(left), now \(hosted.fromEnd)")
        }
    }

    /// After a turn's start took the feed to that end, a scroll up is the reader's: what grows does not pull them back.
    func testAScrollUpInATallFooterAfterAJumpIsTheReaders() throws {
        let hosted = try open(follows: true, messages: Self.messages(1...60), footer: [Line(id: "reply", height: 2_400)])
        scroll(hosted, up: 900)
        hosted.source.live = 61
        settle()
        XCTAssertEqual(hosted.fromEnd, 0, accuracy: 1)
        step(hosted, up: 100)
        settle()
        hosted.source.footer = [Line(id: "reply", height: 2_600)]
        settle()
        XCTAssertEqual(hosted.fromEnd, 300, accuracy: 2)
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
                step(hosted, up: -40)
                for (id, frame) in before {
                    XCTAssertEqual(hosted.top(id) ?? .infinity, frame.minY - 40, accuracy: 2,
                                   "\(id) at step \(steps); follows: \(follows)")
                }
                steps += 1
            }
            XCTAssertGreaterThan(steps, 50, "the whole reply was scrolled through; follows: \(follows)")
        }
    }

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
                settleUntilStill(feed)
            }
            XCTAssertGreaterThanOrEqual(changes, steps.count, "follows \(follows): the reply grew")
            XCTAssertLessThanOrEqual(changes, steps.count * 2, "follows \(follows): the height changed \(changes) times")
        }
    }

    /// Far from the reader the newest rows are not drawn again at each step, as a lazy stack would not draw them.
    func testAReplyGrowingFarFromTheReaderIsNotLaidOut() throws {
        for follows in [false, true] {
            let base = Self.messages(1...199)
            let feed = try open(follows: follows, messages: base + [Self.reply(200, lines: 8)])
            scroll(feed, up: 4_000)
            let read = feed.frames.byID.filter { $0.value.minY > 50 && $0.value.minY < 550 }
            XCTAssertFalse(read.isEmpty)
            for lines in [9, 15, 30] {
                feed.source.messages = base + [Self.reply(200, lines: lines)]
                settle()
                XCTAssertNil(feed.top("m200"), "follows \(follows), \(lines) lines: not laid out")
                for (id, frame) in read {
                    XCTAssertEqual(feed.top(id) ?? .infinity, frame.minY, accuracy: 1, "follows \(follows), \(id)")
                }
            }
        }
    }

    /// Coming back, the reader meets everything that came while they were away, and the text does not jump.
    func testWhatCameWhileTheReaderWasFarIsThereWhenTheyComeBack() throws {
        let base = Self.messages(1...199)
        let feed = try open(follows: true, messages: base + [Self.reply(200, lines: 8)])
        scroll(feed, up: 4_000)
        feed.source.messages = base + [Self.reply(200, lines: 30)] + Self.messages(201...230)
        settle()
        var steps = 0, compared = 0
        var following: [Bool] = []
        feed.source.onFollowing = { following.append($0) }
        while feed.fromEnd > 41, steps < 300 {
            let before = shown(feed, from: 50, to: 590)
            compared += before.count
            let changes = following.count
            step(feed, up: -40)
            for (id, frame) in before {
                XCTAssertEqual(feed.top(id) ?? .infinity, frame.minY - 40, accuracy: 2, "\(id) at step \(steps)")
            }
            // After the step, not as following starts: the frames told here are still those from before it then.
            if following.count > changes {
                let newest = feed.top("m230") ?? .infinity
                XCTAssertTrue((0..<600).contains(newest), "follows with the newest row in view only, not at \(newest)")
            }
            // A step of 40 from more than 41 ends short of the end: at the end, something pulled the feed there.
            XCTAssertGreaterThan(feed.fromEnd, 0.5, "thrown to the end at step \(steps)")
            steps += 1
        }
        // None starts on screen while the long reply fills it, for a few steps.
        XCTAssertGreaterThan(compared, steps, "rows were found to compare")
        let seen = feed.frames.byID.filter { $0.value.minY > 0 && $0.value.minY < 600 }.keys
        for _ in 0..<5 where feed.fromEnd > 0 { step(feed, up: -feed.fromEnd) }
        settle()
        XCTAssertEqual(following, [true], "back at the end")
        XCTAssertTrue(seen.contains("m230"), "\(seen.sorted())")
    }

    /// The same with long replies among what came: the lazy stack guesses rows it has never drawn too short.
    func testLongRepliesThatCameWhileTheReaderWasFarAreThereWhenTheyComeBack() throws {
        let feed = try open(follows: true, messages: Self.messages(1...199))
        scroll(feed, up: 4_000)
        feed.source.messages += (Int64(200)...229).map { Self.reply($0, lines: $0.isMultiple(of: 3) ? 40 : 2) }
        settle()
        var steps = 0, compared = 0
        for step in 0..<800 where feed.fromEnd > 0 {
            let before = shown(feed, from: 50, to: 500)
            steps += 1
            compared += before.count
            let by = min(40, feed.fromEnd)
            self.step(feed, up: -by)
            for (id, frame) in before {
                XCTAssertEqual(feed.top(id) ?? .infinity, frame.minY - by, accuracy: 2, "\(id) at step \(step)")
            }
        }
        settle()
        // Long replies fill the view for many steps, with no row that starts in it.
        XCTAssertGreaterThan(compared, steps / 4, "rows were found to compare")
        let newest = try XCTUnwrap(feed.frames.byID["m229"])
        XCTAssertTrue(newest.maxY > 300 && newest.maxY <= 601, "\(newest)")
    }

    /// Back at the newest row, the reader may open a block in it at once: nothing later builds that row anew.
    func testTheNewestRowKeepsItsStateOnceTheReaderIsBack() throws {
        for follows in [false, true] {
            let base = Self.messages(1...199)
            let feed = try open(follows: follows, messages: base + [Self.reply(200, lines: 8)])
            scroll(feed, up: 4_000)
            feed.source.messages = base + [Self.reply(200, lines: 9)]
            settle()
            XCTAssertNil(feed.top("m200"), "follows \(follows): far")
            for _ in 0..<5 where feed.fromEnd > 0 { step(feed, up: -feed.fromEnd) }
            settle()
            let built = try XCTUnwrap(feed.frames.built["m200"])
            feed.source.messages = base + [Self.reply(200, lines: 10)]
            settle()
            feed.source.messages = base + [Self.reply(200, lines: 10)] + Self.messages(201...201)
            settle()
            XCTAssertEqual(feed.frames.built["m200"], built, "follows \(follows)")
        }
    }

    /// A turn's start takes a following feed to its end, a new row a plain one.
    func testAJumpToTheEndFromFarShowsTheNewestRow() throws {
        for follows in [false, true] {
            let base = Self.messages(1...199)
            let feed = try open(follows: follows, messages: base + [Self.reply(200, lines: 8)])
            scroll(feed, up: 4_000)
            XCTAssertGreaterThan(feed.fromEnd, 3_000)
            feed.source.messages += Self.messages(201...203)
            feed.source.live = 203
            settle()
            XCTAssertEqual(feed.fromEnd, 0, accuracy: 1, "follows \(follows)")
            let end = try XCTUnwrap(feed.top("m203"), "follows \(follows): the newest row is drawn")
            XCTAssertTrue((300...600).contains(end), "follows \(follows): at \(end)")
        }
    }

    /// A long reply under the reader's eyes keeps its state and place while the next one grows far below it.
    func testAReplyBeingReadStaysAsItIsWhileTheNextOneGrowsFarBelow() throws {
        for follows in [false, true] {
            let base = Self.messages(1...38) + [Self.reply(39, lines: 40)]
            let feed = try open(follows: follows, messages: base)
            feed.source.messages = base + [Self.reply(40, lines: 3)]
            settle()
            scroll(feed, up: 300)
            let top = try XCTUnwrap(feed.top("m39"))
            for lines in stride(from: 20, through: 120, by: 20) {
                feed.source.messages = base + [Self.reply(40, lines: lines)]
                settle()
                XCTAssertEqual(feed.top("m39") ?? .infinity, top, accuracy: 2, "follows \(follows), \(lines) lines")
            }
            XCTAssertGreaterThan(feed.fromEnd, 1_500, "the newest reply is far below")
            // A new row takes a plain feed to its end.
            for id in Int64(41)...44 where follows {
                feed.source.messages.append(Self.reply(id, lines: 3))
                settle()
                XCTAssertEqual(feed.top("m39") ?? .infinity, top, accuracy: 2, "message \(id)")
            }
            XCTAssertEqual(feed.frames.built["m39"], 1, "follows \(follows): the reply being read was rebuilt")
        }
    }

    /// An older page goes above the rows: they stay, and the "Load earlier" button over them moves up.
    func testAnOlderPageLeavesTheRowsUnderTheButtonInPlace() throws {
        for follows in [false, true] {
            let feed = try open(follows: follows, messages: Self.messages(41...80))
            feed.source.hasEarlier = true
            settle()
            let top = try XCTUnwrap(feed.scroll.documentView).frame.height - feed.scroll.contentView.bounds.height
            scroll(feed, up: top)
            let before = feed.frames.byID.filter { $0.value.minY > 20 && $0.value.minY < 550 }
            XCTAssertTrue(before.keys.contains("m42"), "\(before.keys.sorted())")
            feed.source.messages = Self.messages(1...80)
            settle()
            for (id, frame) in before {
                XCTAssertEqual(feed.top(id) ?? .infinity, frame.minY, accuracy: 2, "follows \(follows), \(id)")
            }
        }
    }

    /// The owner sees what they sent, however much stands under it.
    func testASendIsInViewOverATallFooter() throws {
        for (footer, height) in [([Line(id: "card", height: 900)], 900), (nil, 0)] as [([Line]?, CGFloat)] {
            let feed = try open(follows: false, messages: Self.messages(1...60), footer: footer)
            feed.source.provisional = ChatFeedProvisional(
                turn: ChatProvisionalTurn(clientKey: "k", text: "Sent", ownerMessageFloor: nil), caption: "Sending…"
            )
            settle()
            if footer == nil {
                XCTAssertEqual(feed.fromEnd, 0, accuracy: 1)
            } else {
                XCTAssertEqual(try XCTUnwrap(feed.top("card")), 600, accuracy: 60, "\(height) pt card under the bubble")
            }
        }
    }

    /// A focused message that came while the reader was far is one to jump to.
    func testAFocusOnAMessageThatCameWhileTheReaderWasFar() throws {
        for follows in [false, true] {
            let base = Self.messages(1...199)
            let feed = try open(follows: follows, messages: base + [Self.reply(200, lines: 8)])
            scroll(feed, up: 4_000)
            feed.source.focus = 220
            feed.source.messages = base + [Self.reply(200, lines: 8)] + Self.messages(201...240)
            settle()
            let top = try XCTUnwrap(feed.top("m220"), "follows \(follows): drawn")
            XCTAssertTrue((0...600).contains(top), "follows \(follows): at \(top)")
        }
    }

    /// The same view shows another chat: nothing of the first one stays, however far up the reader was in it.
    func testAnotherChatReplacesOneReadFarUp() throws {
        for follows in [false, true] {
            let feed = try open(follows: follows, messages: Self.messages(1...200))
            scroll(feed, up: 4_000)
            feed.source.conversation = 2
            feed.source.messages = Self.messages(1_001...1_100)
            settle()
            XCTAssertEqual(feed.frames.byID.keys.filter { $0.count < 5 }, [], "follows \(follows)")
            XCTAssertNotNil(feed.top("m1100"), "follows \(follows)")
        }
    }

    /// Every change at the newest end, with the reader further up: the row being read does not move.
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
                    settleUntilStill(hosted)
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
