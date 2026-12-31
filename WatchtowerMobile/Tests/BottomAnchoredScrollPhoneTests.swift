@testable import ChatUI
import ChatWire
import QuartzCore
import SwiftUI
import UIKit
import WatchtowerKit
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
            BubbleFeed(readingPlace: nil, isInSight: true, reader: .none, rows: [], onPlaceReached: {}, items: {
                ForEach(source.ids.reversed(), id: \.self) { id in
                    Text("Row \(id) " + String(repeating: "word ", count: source.words[id] ?? (id % 9) * 8))
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .onGeometryChange(for: CGRect.self) { $0.frame(in: .global) } action: { source.frames[id] = $0 }
                        .bottomUpItem()
                }
                if source.ids.isEmpty { Text("Asking your Mac…").bottomUpItem() }
            })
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

    /// Moves the feeds' time on by `seconds`, a little at a time. The feeds of these tests are scroll views alone: no
    /// SwiftUI animates in them, so an animated jump is over at its time too. What the main queue already holds runs
    /// before the first wait that comes due, as it would in real time.
    private func pass(_ seconds: TimeInterval) {
        endPass()
        #if DEBUG
        let end = FeedClock.now.addingTimeInterval(seconds)
        while FeedClock.now < end {
            FeedClock.skip(0.05, overAnimations: true)
            turn(3)
        }
        #else
        XCTFail("only a debug build of ChatUI has its time moved on")
        #endif
    }

    /// Runs the main queue up to here: a pass the last turn opened is over, and the next step is not taken for a move
    /// of the lazy stack's in it.
    private func endPass() {
        var isOver = false
        DispatchQueue.main.async { isOver = true }
        while !isOver { RunLoop.main.run(mode: .default, before: .distantPast) }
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
        var ownSends = 0
        var focus: Int64?
        /// Where the messages were last laid out, in the window, and how many views each has: a row that changes places
        /// has two for a moment.
        @ObservationIgnored var frames: [Int64: CGRect] = [:]
        @ObservationIgnored var views: [Int64: Int] = [:]
        var drawn: [Int64: CGRect] { frames.filter { views[$0.key, default: 0] > 0 } }
    }

    private struct Chat: View {
        let source: ChatSource
        var body: some View {
            var context = ChatFeedContext()
            var follow = ChatFeedFollow(conversationID: 1)
            follow.anchorsBottom = true
            context.follow = follow
            context.focusMessageID = source.focus
            context.messageHeader = { [source] message in
                AnyView(Color.blue.frame(height: 4)
                    .onGeometryChange(for: CGRect.self) { $0.frame(in: .global) } action: { source.frames[message.id] = $0 }
                    .onAppear { source.views[message.id, default: 0] += 1 }
                    .onDisappear { source.views[message.id, default: 0] -= 1 })
            }
            return ChatFeedView(messages: source.messages, context: context, reader: ChatReaderSignals(ownSends: source.ownSends) { 0 })
        }
    }

    private static func message(_ id: Int64, lines: Int = 1) -> ChatFeed.Message {
        ChatFeed.Message(id: id, role: "assistant", text: (1...lines).map { "Line \($0) of \(id)." }.joined(separator: "\n\n"),
                         status: "complete", errorCode: nil, createdAt: Date(timeIntervalSince1970: 0), steps: [], parts: nil)
    }

    /// The chat feed keeps its newest rows outside the lazy stack (`NewestRows`): near its end and far from it the text
    /// being read stays, whatever the newest rows do.
    func testAChatThatGoesOnLeavesAReaderFurtherUpInPlace() throws {
        for screens in [0.5, 1.5, 4] as [CGFloat] {
            let name = "\(screens) screens up"
            let base = (Int64(1)...80).map { Self.message($0) }
            let source = ChatSource()
            source.messages = base
            let scroll = try open(Chat(source: source))
            source.messages = base + [Self.message(81, lines: 6)]
            // The reader starts once the jump to that message has landed: no finger tells this scrolling from SwiftUI's.
            let landed = Date().addingTimeInterval(0.5)
            while Date() < landed { turn(1) }
            turn()
            let height = scroll.bounds.height
            scrollUp(scroll, to: height * screens)
            XCTAssertEqual(scroll.contentOffset.y, height * screens, accuracy: 2, name)
            let before = source.drawn.filter { $0.value.minY > 100 && $0.value.maxY < height - 100 && $0.key < 80 }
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
                    XCTAssertEqual(source.drawn[id]?.minY ?? .infinity, frame.minY, accuracy: 1,
                                   "\(name), step \(index): message \(id)")
                }
            }
        }
    }

    /// Rows that came while the reader was away have never been drawn, and the lazy stack guesses them too short: on the
    /// way back it would run out of room before the newest one. The text goes by smoothly, and the end looks like that of
    /// the same chat just opened.
    func testTheWayBackOverRowsNeverDrawnEndsAtTheNewestOne() throws {
        let tall = [20, 40, 1].enumerated().map { Self.message(81 + Int64($0.offset), lines: $0.element) }
        let catchUp = (Int64(81)...110).map { Self.message($0, lines: $0.isMultiple(of: 3) ? 30 : 2) }
        for (screens, newest) in [(4, tall), (4, catchUp), (1, catchUp)] as [(CGFloat, [ChatFeed.Message])] {
            let name = "\(screens) screens up, \(newest.count) new"
            let source = ChatSource()
            source.messages = (Int64(1)...80).map { Self.message($0) }
            let scroll = try open(Chat(source: source))
            scrollUp(scroll, to: scroll.bounds.height * screens)
            source.messages += newest
            turn()
            for step in 0..<800 where scroll.contentOffset.y > 0 {
                let (before, offset) = (source.drawn, scroll.contentOffset.y)
                let by = min(60, offset)
                scroll.contentOffset.y = offset - by
                turn(3)
                endPass()
                let middle = before.filter { $0.value.minY > 100 && $0.value.minY < scroll.bounds.height - 200 }
                for (id, frame) in middle {
                    XCTAssertEqual(source.drawn[id]?.minY ?? .infinity, frame.minY - by, accuracy: 3,
                                   "\(name), step \(step) from \(offset): message \(id)")
                }
            }
            turn()
            let opened = ChatSource()
            opened.messages = source.messages
            _ = try open(Chat(source: opened))
            let expected = opened.drawn.filter { $0.value.minY > 0 && $0.value.minY < scroll.bounds.height }
            XCTAssertNotNil(expected[try XCTUnwrap(newest.last).id])
            for (id, frame) in expected {
                XCTAssertEqual(source.drawn[id]?.minY ?? .infinity, frame.minY, accuracy: 2, "\(name): message \(id) at the end")
            }
        }
    }

    private final class HeldScroll: UIScrollView {
        var isHeld = false
        var coasts = false
        override var isDragging: Bool { isHeld }
        override var isDecelerating: Bool { coasts }
        var isTouched = false
        override var isTracking: Bool { isTouched }
        /// Where the feed was at each of its layouts.
        var laidOutAt: [CGFloat] = []

        override func layoutSubviews() {
            super.layoutSubviews()
            laidOutAt.append(contentOffset.y)
        }
    }

    /// Rows before the start wait until the reader lets go: their finger would go on from where it was.
    func testRowsBeforeTheStartWaitForTheReadersFinger() throws {
        for jumps in [false, true] { try rowsBeforeTheStartWaitForTheFinger(jumps: jumps) }
    }

    /// `jumps`: the feed goes to a message meanwhile.
    private func rowsBeforeTheStartWaitForTheFinger(jumps: Bool) throws {
        let host = try XCTUnwrap(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: host)
        window.isHidden = false
        defer { window.isHidden = true }
        let scroll = HeldScroll(frame: CGRect(x: 0, y: 0, width: 100, height: 100))
        scroll.contentSize = CGSize(width: 100, height: 3_000)
        window.addSubview(scroll)
        scroll.contentOffset.y = 480
        let place = BottomUpPlace()
        place.scroll = scroll
        let (reading, newer) = (UUID(), UUID())
        func frame(_ y: CGFloat) -> CGRect { CGRect(x: 0, y: y, width: 100, height: 50) }
        place.itemAppeared(reading, frame: frame(500), name: "reading")
        let laidOut = scroll.observe(\.contentOffset) { scroll, _ in
            MainActor.assumeIsolated {
                guard scroll.contentOffset.y == 0 else { return }
                place.itemMoved(newer, to: frame(0))
                place.itemMoved(reading, to: frame(620))
            }
        }
        defer { laidOut.invalidate() }
        scroll.isHeld = true
        if jumps { place.willJump(toEnd: false) }
        place.itemAppeared(newer, frame: frame(-120), name: "newer")
        turn()
        XCTAssertEqual(scroll.contentOffset.y, 480, "held, jumps: \(jumps)")
        scroll.isHeld = false
        pass(0.3)
        XCTAssertEqual(scroll.contentOffset.y, 600, "jumps: \(jumps)")
    }

    /// SwiftUI may land a jump to the newest end short of it, some layouts later, and leave it there.
    func testAJumpThatLandsShortOfTheEndIsTakenThere() throws {
        let host = try XCTUnwrap(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: host)
        window.isHidden = false
        defer { window.isHidden = true }
        for (toEnd, isHeld, later) in [(true, false, true), (true, false, false), (true, true, true), (false, false, true)] {
            let name = "to the end: \(toEnd), held: \(isHeld), later: \(later)"
            let scroll = HeldScroll(frame: CGRect(x: 0, y: 0, width: 100, height: 100))
            scroll.contentSize = CGSize(width: 100, height: 3_000)
            window.addSubview(scroll)
            scroll.contentOffset.y = 480
            let place = BottomUpPlace()
            place.scroll = scroll
            place.landing = 5
            place.itemAppeared(UUID(), frame: CGRect(x: 0, y: 500, width: 100, height: 50), name: "reading")
            place.willJump(toEnd: toEnd)
            scroll.contentOffset.y = later ? 0 : 649
            if later {
                turn()
                scroll.isHeld = isHeld
                scroll.contentOffset.y = 649
                scroll.isHeld = false
            }
            turn()
            XCTAssertEqual(scroll.contentOffset.y, toEnd && !isHeld ? 0 : 649, name)
            // One point away and back: SwiftUI lays out the newest rows for a move it is shown.
            XCTAssertEqual(scroll.laidOutAt.contains(1), toEnd && !isHeld, name)
            // A reader who took over keeps the feed from then on.
            scroll.contentOffset.y = 700
            turn()
            XCTAssertEqual(scroll.contentOffset.y, toEnd && !isHeld ? 0 : 700, name)
        }
    }

    private func jumpingFeed() throws -> (UIWindow, HeldScroll, BottomUpPlace) {
        let host = try XCTUnwrap(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: host)
        window.isHidden = false
        let scroll = HeldScroll(frame: CGRect(x: 0, y: 0, width: 100, height: 100))
        scroll.contentSize = CGSize(width: 100, height: 3_000)
        window.addSubview(scroll)
        let place = BottomUpPlace()
        place.scroll = scroll
        place.itemAppeared(UUID(), frame: CGRect(x: 0, y: 500, width: 100, height: 50), name: "reading")
        return (window, scroll, place)
    }

    /// A reader who moved the feed during a jump to the newest end, and let go before it was over, keeps their place.
    func testAFingerDuringAJumpToTheEndEndsIt() throws {
        let (window, scroll, place) = try jumpingFeed()
        defer { window.isHidden = true }
        place.landing = 5
        scroll.contentOffset.y = 480
        place.willJump(toEnd: true, lasting: 0.5)
        scroll.isHeld = true
        scroll.contentOffset.y = 120
        scroll.isHeld = false
        pass(1)
        XCTAssertEqual(scroll.contentOffset.y, 120)
    }

    /// What moves the feed within the landing time is the jump, unless the reader's finger is on it: a reader who takes
    /// the feed right after their send is no longer at its bubble.
    func testAFingerIsNotAJumpsLanding() throws {
        let (window, scroll, place) = try jumpingFeed()
        defer { window.isHidden = true }
        place.landing = 5
        place.willJump(toEnd: false)
        turn()
        XCTAssertTrue(place.isJumpLanding)
        scroll.isHeld = true
        XCTAssertFalse(place.isJumpLanding)
    }

    /// The feed still coasts from a flick before the jump to the newest end: the jump is the reader's last word.
    func testMomentumFromBeforeAJumpToTheEndDoesNotEndIt() throws {
        let (window, scroll, place) = try jumpingFeed()
        defer { window.isHidden = true }
        place.landing = 5
        scroll.coasts = true
        scroll.contentOffset.y = 480
        place.willJump(toEnd: true, lasting: 0.2)
        scroll.contentOffset.y = 300
        pass(0.5)
        XCTAssertEqual(scroll.contentOffset.y, 0)
        scroll.contentOffset.y = 40
        scroll.coasts = false
        turn()
        XCTAssertEqual(scroll.contentOffset.y, 0)
    }

    /// A finger that only rests on the feed does not move it: SwiftUI did.
    func testAFingerAtRestDoesNotEndAJumpToTheEnd() throws {
        let (window, scroll, place) = try jumpingFeed()
        defer { window.isHidden = true }
        place.landing = 5
        scroll.isTouched = true
        scroll.contentOffset.y = 480
        place.willJump(toEnd: true)
        scroll.contentOffset.y = 649
        turn()
        scroll.isTouched = false
        turn()
        XCTAssertEqual(scroll.contentOffset.y, 0)
    }

    /// A feed about to rest at its newest end goes to a message there instead, and holds it when rows come below.
    func testAMessageAtTheNewestEndIsHeldAfterAJumpToIt() throws {
        let (window, scroll, place) = try jumpingFeed()
        defer { window.isHidden = true }
        func frame(_ y: CGFloat) -> CGRect { CGRect(x: 0, y: y, width: 100, height: 50) }
        let (message, newer) = (UUID(), UUID())
        place.itemAppeared(message, frame: frame(20), name: "message")
        place.landing = 0
        scroll.contentOffset.y = 60
        scroll.contentOffset.y = 0
        place.landing = 5
        place.willJump(toEnd: false)
        pass(0.5)
        let laidOut = scroll.observe(\.contentOffset) { scroll, _ in
            MainActor.assumeIsolated {
                guard scroll.contentOffset.y == 0 else { return }
                place.itemMoved(newer, to: frame(0))
                place.itemMoved(message, to: frame(140))
            }
        }
        defer { laidOut.invalidate() }
        place.itemAppeared(newer, frame: frame(-100), name: "newer")
        turn()
        XCTAssertEqual(scroll.contentOffset.y, 120)
    }

    /// The feed was just taken to the newest end, and the reader moves it before that layout pass is over.
    func testAFingerRightAfterALandingMovesTheFeed() throws {
        let (window, scroll, place) = try jumpingFeed()
        defer { window.isHidden = true }
        place.landing = 5
        place.willJump(toEnd: true)
        turn()
        scroll.contentOffset.y = 649
        XCTAssertEqual(scroll.contentOffset.y, 0)
        scroll.isHeld = true
        scroll.contentOffset.y = 120
        scroll.isHeld = false
        turn()
        XCTAssertEqual(scroll.contentOffset.y, 120)
    }

    /// A feed about to rest at its newest end goes to a message instead, where SwiftUI lands it some layouts later.
    func testAJumpToAMessageFromTheNewestEndIsNotTakenBack() throws {
        let (window, scroll, place) = try jumpingFeed()
        defer { window.isHidden = true }
        place.landing = 0
        scroll.contentOffset.y = 60
        scroll.contentOffset.y = 0
        place.landing = 5
        place.willJump(toEnd: false)
        pass(0.5)
        scroll.contentOffset.y = 649
        turn()
        XCTAssertEqual(scroll.contentOffset.y, 649)
    }

    /// The time SwiftUI has to land a jump starts once the jump is over, however late a busy main thread gets to that.
    func testAJumpThatEndsLateIsStillTakenToTheEnd() throws {
        let (window, scroll, place) = try jumpingFeed()
        defer { window.isHidden = true }
        scroll.contentOffset.y = 480
        place.willJump(toEnd: true)
        scroll.contentOffset.y = 649
        let landedBy = FeedClock.now.addingTimeInterval(place.landing)
        // The jump's end tells of itself.
        var ended: Date?
        place.onChange = { ended = ended ?? FeedClock.now }
        #if DEBUG
        // Over other tests' feeds too: an animation one of them left behind must not keep the time where it is.
        FeedClock.skip(place.landing + 0.2, overAnimations: true)
        #endif
        turn()
        XCTAssertGreaterThan(try XCTUnwrap(ended, "the bench: the jump is over"), landedBy, "the bench: it ended late")
        XCTAssertEqual(scroll.contentOffset.y, 0)
    }

    /// A reader who got to the newest end and only later let go rests there too, and the feed stays at that end.
    func testAReaderWhoLetsGoAtTheNewestEndRestsThere() throws {
        let host = try XCTUnwrap(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: host)
        window.isHidden = false
        defer { window.isHidden = true }
        let scroll = HeldScroll(frame: CGRect(x: 0, y: 0, width: 100, height: 100))
        scroll.contentSize = CGSize(width: 100, height: 3_000)
        window.addSubview(scroll)
        let place = BottomUpPlace()
        place.scroll = scroll
        func frame(_ y: CGFloat) -> CGRect { CGRect(x: 0, y: y, width: 100, height: 50) }
        let (reading, newer) = (UUID(), UUID())
        place.itemAppeared(reading, frame: frame(20), name: "reading")
        scroll.isHeld = true
        scroll.contentOffset.y = 60
        scroll.contentOffset.y = 0
        place.itemAppeared(newer, frame: frame(-120), name: "newer")
        pass(0.3)
        scroll.isHeld = false
        pass(0.5)
        XCTAssertEqual(scroll.contentOffset.y, 0)
        let laidOut = scroll.observe(\.contentOffset) { scroll, _ in
            MainActor.assumeIsolated {
                guard scroll.contentOffset.y == 0 else { return }
                place.itemMoved(newer, to: frame(0))
                place.itemMoved(reading, to: frame(140))
            }
        }
        defer { laidOut.invalidate() }
        place.itemMoved(newer, to: frame(-100))
        turn()
        XCTAssertEqual(scroll.contentOffset.y, 0)
    }

    /// The same in the Workchat, whose rows are all in the lazy stack, with a tall card at the newest end.
    func testTheWayBackInTheWorkchatEndsAtTheNewestEntry() throws {
        func entry(_ id: Int, lines: Int = 1) -> SessionChat.Entry {
            let text = (1...lines).map { "Line \($0) of \(id)." }.joined(separator: "\n\n")
            return SessionChat.Entry(id: "e\(id)", kind: id.isMultiple(of: 2) ? .owner : .agent, text: text)
        }
        for card in [0, 1_500] as [CGFloat] {
            let source = EntrySource()
            source.entries = (1...80).map { entry($0) }
            let scroll = try open(MeasuredEntryFeed(source: source))
            scrollUp(scroll, to: scroll.bounds.height * 4)
            source.entries += (81...110).map { entry($0, lines: $0.isMultiple(of: 3) ? 60 : 2) }
            source.card = card
            turn()
            var steps = 0
            while scroll.contentOffset.y > 0, steps < 2_000 {
                let (before, offset) = (source.frames, scroll.contentOffset.y)
                let by = min(60, offset)
                scroll.contentOffset.y = offset - by
                turn(3)
                endPass()
                for (id, frame) in before where frame.minY > 100 && frame.minY < scroll.bounds.height - 200 {
                    XCTAssertEqual(source.frames[id]?.minY ?? .infinity, frame.minY - by, accuracy: 3,
                                   "card \(card), step \(steps) from \(offset): entry \(id)")
                }
                steps += 1
            }
            turn()
            let newest = try XCTUnwrap(source.frames[card > 0 ? "card" : "e110"], "card \(card)")
            XCTAssertTrue(newest.maxY > scroll.bounds.height - 120 && newest.maxY < scroll.bounds.height, "card \(card): \(newest)")
        }
    }

    /// A jump to the end over rows never drawn: the reader's own send.
    func testAJumpToTheEndOverRowsNeverDrawnReachesTheNewestOne() throws {
        for screens in [1, 4] as [CGFloat] {
            let source = ChatSource()
            source.messages = (Int64(1)...80).map { Self.message($0) }
            let scroll = try open(Chat(source: source))
            scrollUp(scroll, to: scroll.bounds.height * screens)
            source.messages += (Int64(81)...110).map { Self.message($0, lines: $0.isMultiple(of: 3) ? 30 : 2) }
            turn()
            source.ownSends += 1
            turn()
            let name = "\(screens) screens up"
            XCTAssertEqual(scroll.contentOffset.y, 0, accuracy: 1, name)
            let newest = try XCTUnwrap(source.drawn[110], name)
            XCTAssertTrue(newest.minY > scroll.bounds.height / 2 && newest.minY < scroll.bounds.height, "\(name): \(newest)")
        }
    }

    /// A chat opened at a message with rows never drawn after it shows that message, not the newest one.
    func testAChatOpenedAtAMessageShowsIt() throws {
        for after in [1, 3, 30] as [Int64] {
            let source = ChatSource()
            source.focus = 80
            source.messages = (Int64(1)...80).map { Self.message($0) }
                + (Int64(81)...(80 + after)).map { Self.message($0, lines: 30) }
            let scroll = try open(Chat(source: source))
            turn()
            let name = "\(after) after"
            let focused = try XCTUnwrap(source.drawn[80], name)
            XCTAssertTrue(focused.minY > 0 && focused.minY < scroll.bounds.height, "\(name): \(focused), offset \(scroll.contentOffset.y)")
        }
    }

    private func scrollUp(_ scroll: UIScrollView, to offset: CGFloat) {
        while scroll.contentOffset.y < offset - 1 {
            let before = scroll.contentOffset.y
            scroll.contentOffset.y = min(offset, before + 60)
            turn(5)
            guard scroll.contentOffset.y > before else { break }
        }
        turn()
    }

    @Observable final class EntrySource {
        var entries: [SessionChat.Entry] = []
        var earlier = ""
        /// The height of a card under the entries, in a `MeasuredEntryFeed`.
        var card: CGFloat = 0
        /// Where the items on screen are, in the window, in a `MeasuredEntryFeed`.
        @ObservationIgnored var frames: [String: CGRect] = [:]
    }

    private struct Measured: ViewModifier {
        let id: String
        let source: EntrySource
        func body(content: Content) -> some View {
            content
                .onGeometryChange(for: CGRect.self) { $0.frame(in: .global) } action: { source.frames[id] = $0 }
                .onDisappear { source.frames[id] = nil }
        }
    }

    /// The bubbles of `WorkchatEntryRow.feedItems`, which tell where they are, over a card with no name.
    private struct MeasuredEntryFeed: View {
        let source: EntrySource
        var body: some View {
            BubbleFeed(readingPlace: nil, isInSight: true, reader: .none, rows: [], onPlaceReached: {}, items: {
                if source.card > 0 {
                    Color.blue.frame(height: source.card).modifier(Measured(id: "card", source: source)).bottomUpItem()
                }
                ForEach(source.entries.reversed()) { entry in
                    ChatBubble(role: entry.kind == .owner ? .owner : .agent, text: entry.text)
                        .modifier(Measured(id: entry.id, source: source))
                        .bottomUpItem(name: entry.id)
                }
            })
        }
    }

    private struct EntryFeed: View {
        let source: EntrySource
        var body: some View {
            BubbleFeed(readingPlace: nil, isInSight: true, reader: .none, rows: [], onPlaceReached: {}, items: {
                WorkchatEntryRow.feedItems(source.entries) {}
                ChatBubble(role: .watchtower, text: source.earlier).bottomUpItem()
            })
        }
    }

    /// The whole chat arrives while the reader is at the top of its tail: the entries on screen stay, and only the
    /// line over them goes up.
    func testTheEarlierEntriesOfAChatGoAboveTheReader() throws {
        func entries(_ ids: ClosedRange<Int>) -> [SessionChat.Entry] {
            ids.map { SessionChat.Entry(id: "e\($0)", kind: $0.isMultiple(of: 2) ? .owner : .agent, text: "Entry \($0)") }
        }
        let source = EntrySource()
        source.entries = entries(61...100)
        source.earlier = "Loading earlier messages…"
        let scroll = try open(EntryFeed(source: source))
        scrollUp(scroll, to: scroll.contentSize.height - scroll.bounds.height)
        let offset = scroll.contentOffset.y
        XCTAssertGreaterThan(offset, 300, "the tail is longer than the screen")
        source.entries = entries(1...100)
        source.earlier = "20 earlier messages"
        turn()
        // The offset counts from the newest end: the entries below the reader did not change.
        XCTAssertEqual(scroll.contentOffset.y, offset, accuracy: 2)
    }

    /// A tap on the status bar would go to offset 0: the newest end, away from what the reader reads.
    func testTheStatusBarTapDoesNotMoveTheChat() throws {
        let source = Source()
        source.ids = Array(1...200)
        XCTAssertFalse(try open(source).scrollsToTop)
    }

    @Observable final class Cover {
        var path: [Int] = []
    }

    private struct CoveredFeed: View {
        let source: Source
        @Bindable var cover: Cover
        var body: some View {
            NavigationStack(path: $cover.path) {
                Feed(source: source).navigationDestination(for: Int.self) { _ in Color.red }
            }
        }
    }

    /// A pushed screen covers the feed and its newest row grows once: the rows the reader sees are where they were
    /// when the screen is popped, the first time and the next.
    func testACoveredFeedHoldsItsTextFromTheFirstGrowth() throws {
        let animated = UIView.areAnimationsEnabled
        UIView.setAnimationsEnabled(false)
        defer { UIView.setAnimationsEnabled(animated) }
        let (source, cover) = (Source(), Cover())
        source.ids = Array(1...60)
        let scroll = try open(CoveredFeed(source: source, cover: cover))
        let window = try XCTUnwrap(scroll.window)
        scrollUp(scroll, to: 100)
        for words in [120, 250] {
            let offset = scroll.contentOffset.y
            let view = try visible(source, scroll)
            let before = source.frames.filter { $0.key != 60 && $0.value.intersects(view) }
            XCTAssertGreaterThan(before.count, 3)
            cover.path = [1]
            turn()
            XCTAssertNil(scroll.window, "the screen covers the feed")
            source.words[60] = words
            turn()
            cover.path = []
            turn()
            XCTAssertTrue(scroll.window === window, "the feed is back")
            XCTAssertGreaterThan(scroll.contentOffset.y, offset + 100, "the newest row grew under the reader")
            for (id, frame) in before {
                XCTAssertEqual(try XCTUnwrap(source.frames[id]).minY, frame.minY, accuracy: 1, "row \(id), \(words) words")
            }
        }
    }

    /// Which way the offset grows toward older rows.
    private static let towardOlder: CGFloat = 1
}

// MARK: - The reading place's cost

/// The Mac's limits for the reading place (`ChatFeedScrollCostTests`, spec §5.10) on the simulator: it runs on the Mac's
/// processor, so it catches extra work of the phone's scroll path, not a slow phone. Counted in the main thread's retired
/// instructions, as the median of 3 runs after a warm-up, the cases taking turns. The Mac's cases count the whole process:
/// work a feed moved to another thread shows there, not here.
extension BottomAnchoredScrollPhoneTests {
    private typealias ThreadSelfCounts = @convention(c) (UInt32, UnsafeMutableRawPointer, Int) -> Int32

    private typealias ProcPidRusage = @convention(c) (Int32, Int32, UnsafeMutablePointer<rusage_info_v4>) -> Int32

    /// The iOS SDK declares neither; the simulator's system library has both. `RTLD_DEFAULT` is -2.
    private static let procPidRusage: ProcPidRusage? =
        dlsym(UnsafeMutableRawPointer(bitPattern: -2), "proc_pid_rusage").map { unsafeBitCast($0, to: ProcPidRusage.self) }
    private static let threadSelfCounts: ThreadSelfCounts? =
        dlsym(UnsafeMutableRawPointer(bitPattern: -2), "thread_selfcounts").map { unsafeBitCast($0, to: ThreadSelfCounts.self) }

    /// What the calling thread, the main one, has retired. Not the process: other threads still finishing the work of
    /// earlier tests can count more than the feed does. 0 where instructions are not counted (`medians`).
    private static func instructions() -> UInt64 {
        dispatchPrecondition(condition: .onQueue(.main))
        var counts: (instructions: UInt64, cycles: UInt64) = (0, 0)
        // Kind 1 is instructions and cycles (`THSC_CPI`).
        guard let threadSelfCounts, threadSelfCounts(1, &counts, MemoryLayout.size(ofValue: counts)) == 0 else { return 0 }
        return counts.instructions
    }

    private struct CounterFailure: Error, CustomStringConvertible {
        let description: String
    }

    /// The process's count: 0 on a machine that counts none, like CI's virtual ones.
    private static func processInstructions() throws -> UInt64 {
        var info = rusage_info_v4()
        guard let procPidRusage, procPidRusage(getpid(), RUSAGE_INFO_V4, &info) == 0 else {
            throw CounterFailure(description: "proc_pid_rusage does not answer: a machine that counts nothing cannot be told")
        }
        return info.ri_instructions
    }

    /// Skips only on a machine that says it counted no instructions at all; a counter that is gone fails the case.
    private func medians(_ cases: [() throws -> UInt64]) throws -> [Double] {
        _ = try XCTUnwrap(Self.threadSelfCounts, "thread_selfcounts is gone: count the main thread another way")
        try cases.forEach { _ = try $0() }
        var costs = cases.map { _ in [UInt64]() }
        for _ in 0..<3 {
            for (index, run) in cases.enumerated() { costs[index].append(try run()) }
        }
        let medians = costs.map { Double($0.sorted()[1]) }
        guard medians.allSatisfy({ $0 > 0 }) else {
            guard try Self.processInstructions() == 0 else {
                throw CounterFailure(description: "the machine counts instructions, and the main thread's count reads 0")
            }
            throw XCTSkip("this machine does not count retired instructions")
        }
        return medians
    }

    private static func costMessages(_ count: Int) -> [ChatFeed.Message] {
        (1...Int64(count)).map { id in
            let text = id.isMultiple(of: 2)
                ? "Question \(id): why does the feed stutter, and what can be done about it?"
                : """
                ## Answer \(id)

                A short paragraph with **bold**, `inline code` and [a link](https://example.com), long enough to wrap \
                on a phone's narrow column, like an agent's real answer.

                - item one with `code`
                - item two, a little longer, so that it wraps onto the next line too
                - item three

                Summary: \(String(repeating: "word ", count: Int(id % 7) * 6))
                """
            return ChatFeed.Message(id: id, role: id.isMultiple(of: 2) ? "user" : "assistant", text: text,
                                    status: "complete", errorCode: nil, createdAt: Date(timeIntervalSince1970: 0), steps: [],
                                    parts: nil)
        }
    }

    private func place(_ record: ChatReadingPlaceRecord? = nil) throws -> ChatReadingPlace {
        let name = "BottomAnchoredScrollPhoneTests.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: name))
        addTeardownBlock { defaults.removePersistentDomain(forName: name) }
        let store = ChatReadingPlaceStore(defaults: defaults, scope: "cost")
        if let record { store.keep(record, for: "chat") }
        return ChatReadingPlace(key: "chat", store: store)
    }

    @Observable final class CostSource {
        let all: [ChatFeed.Message]
        var messages: [ChatFeed.Message]
        var hasEarlier: Bool { messages.first?.id != all.first?.id }
        init(_ all: [ChatFeed.Message], shown: Int) {
            self.all = all
            messages = Array(all.suffix(shown))
        }
        /// The 60 messages before the first shown, as a host's `loadEarlier` brings them.
        func loadEarlier() -> ChatEarlierOutcome {
            guard let first = messages.first, let index = all.firstIndex(where: { $0.id == first.id }), index > 0 else {
                return .nothing
            }
            messages = Array(all[max(0, index - 60)..<index]) + messages
            return .loaded
        }
    }

    private struct CostFeed: View {
        let source: CostSource
        let place: ChatReadingPlace?
        var style: any ChatUIStyle = PlainChatUIStyle()
        var body: some View {
            var context = ChatFeedContext()
            var follow = ChatFeedFollow(conversationID: 7)
            follow.anchorsBottom = true
            context.follow = follow
            context.readingPlace = place
            context.hasEarlier = source.hasEarlier
            context.loadEarlierPage = { [source] in source.loadEarlier() }
            return ChatFeedView(messages: source.messages, context: context, reader: .none)
                .environment(\.chatUIStyle, style)
        }
    }

    /// The bubbles of `base`, and how tall the tallest reply on the screen has been.
    private struct MeasuredReplyStyle: ChatUIStyle {
        final class Heights { var tallest: CGFloat = 0 }

        let base: any ChatUIStyle
        let heights = Heights()

        func primaryButton(_ title: String, action: @escaping () -> Void) -> AnyView { base.primaryButton(title, action: action) }
        func secondaryButton(_ title: String, action: @escaping () -> Void) -> AnyView { base.secondaryButton(title, action: action) }
        func card<C: View>(@ViewBuilder _ content: () -> C) -> AnyView { base.card(content) }
        func chip(_ title: String) -> AnyView { base.chip(title) }
        func ownerBubble(_ content: AnyView) -> AnyView { base.ownerBubble(content) }
        func replyBubble(_ content: AnyView) -> AnyView {
            AnyView(base.replyBubble(content).onGeometryChange(for: CGFloat.self) { $0.size.height } action: {
                heights.tallest = max(heights.tallest, $0)
            })
        }
    }

    /// Opens the feed in a window of its own and closes it once `measure` is done; returns what `measure` counted.
    private func withFeed(
        _ source: CostSource,
        at place: ChatReadingPlace?,
        style: any ChatUIStyle = PlainChatUIStyle(),
        _ measure: (UIScrollView) throws -> UInt64
    ) throws -> UInt64 {
        let scene = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first
        let window = scene.map { UIWindow(windowScene: $0) } ?? UIWindow(frame: UIScreen.main.bounds)
        if let scene { window.frame = scene.screen.bounds }
        defer {
            window.isHidden = true
            window.rootViewController = nil
        }
        window.rootViewController = UIHostingController(rootView: CostFeed(source: source, place: place, style: style))
        window.makeKeyAndVisible()
        turn()
        return try measure(try XCTUnwrap(scrollView(in: window)))
    }

    /// A feed with a store opens with a jump to its end, and for `BottomUpPlace.landing` a scroll with no finger on it is
    /// taken back there; one without a store makes no jump. Past that time, and once the feed rests (`FeedRest`: a busy
    /// runner lands the jump later), both scroll alike. All of it takes its real time, nothing is skipped (`FeedClock.skip`):
    /// the costs count the whole process's instructions, and what the opening still has going on would run in the
    /// measured part. So both feeds, with a store and without, also end with the same idle time.
    private func letTheOpeningLand() {
        var rest = FeedRest(floor: 0.6)
        repeat { RunLoop.main.run(until: Date().addingTimeInterval(0.01)) } while !rest.isOver()
        RunLoop.main.run(until: Date().addingTimeInterval(0.3))
    }

    private func costOfOpening(_ source: CostSource, at place: ChatReadingPlace?, isAtEnd: Bool = true) throws -> UInt64 {
        let start = Self.instructions()
        return try withFeed(source, at: place) { scroll in
            let cost = Self.instructions() - start
            XCTAssertEqual(scroll.contentOffset.y <= 1, isAtEnd, "offset \(scroll.contentOffset.y)")
            return cost
        }
    }

    func testOpeningAtAPlaceCostsAtMostTwiceOnThePhone() throws {
        let messages = Self.costMessages(60)
        let record = ChatReadingPlaceRecord(item: "m31", hidden: 40, newest: "m60", atEnd: false, savedAt: Date(timeIntervalSince1970: 0))
        let costs = try medians([
            { try self.costOfOpening(CostSource(messages, shown: 60), at: self.place()) },
            { try self.costOfOpening(CostSource(messages, shown: 60), at: self.place(record), isAtEnd: false) }
        ])
        print("PhonePlaceCost end=\(costs[0] / 1_000_000)M place=\(costs[1] / 1_000_000)M ratio=\(costs[1] / costs[0])")
        XCTAssertLessThanOrEqual(costs[1], costs[0] * 2)
    }

    func testAStoreCostsNextToNothingOnThePhone() throws {
        let messages = Self.costMessages(60)
        let longer = String(repeating: "One more line of an answer that streams in.\n\n", count: 30)
        func scrolling(_ place: ChatReadingPlace?) throws -> UInt64 {
            try withFeed(CostSource(messages, shown: 60), at: place) { scroll in
                letTheOpeningLand()
                let start = Self.instructions()
                for pass in 0..<2 {
                    for _ in 0..<80 {
                        scroll.contentOffset.y = max(0, scroll.contentOffset.y + (pass == 0 ? 24 : -24))
                        turn(1)
                        // One turn may end on another source before the main queue: the step's pass would take the
                        // next step back.
                        endPass()
                    }
                    XCTAssertEqual(scroll.contentOffset.y, pass == 0 ? 80 * 24 : 0, accuracy: 1, "store: \(place != nil)")
                }
                return Self.instructions() - start
            }
        }
        func growth(_ place: ChatReadingPlace?) throws -> UInt64 {
            let source = CostSource(messages, shown: 60)
            return try withFeed(source, at: place) { _ in
                letTheOpeningLand()
                let start = Self.instructions()
                for part in 1...10 {
                    source.messages[59] = ChatFeed.Message(
                        id: 60, role: "assistant", text: String(longer.prefix(longer.count * part / 10)), status: "complete",
                        errorCode: nil, createdAt: Date(timeIntervalSince1970: 0), steps: [], parts: nil
                    )
                    turn(6)
                }
                return Self.instructions() - start
            }
        }
        let costs = try medians([
            { try self.costOfOpening(CostSource(messages, shown: 60), at: nil) },
            { try self.costOfOpening(CostSource(messages, shown: 60), at: self.place()) },
            { try scrolling(nil) }, { try scrolling(self.place()) },
            { try growth(nil) }, { try growth(self.place()) }
        ])
        for (index, name) in ["open", "scroll", "growth"].enumerated() {
            let (without, with) = (costs[index * 2], costs[index * 2 + 1])
            print("PhoneStoreCost \(name) without=\(without / 1_000_000)M with=\(with / 1_000_000)M ratio=\(with / without)")
            XCTAssertLessThanOrEqual(with, without * 1.1, name)
        }
    }

    /// A reply that streams in, in the phone's bubble and without one: the bubble measures the text once more to hug it.
    func testAGrowingReplyInABubbleOnThePhone() throws {
        let messages = Self.costMessages(60)
        let longer = String(repeating: "One more line of an answer that streams in.\n\n", count: 30)
        func growth(_ style: any ChatUIStyle, afterStep: () -> Void = {}) throws -> UInt64 {
            let source = CostSource(messages, shown: 60)
            return try withFeed(source, at: nil, style: style) { _ in
                letTheOpeningLand()
                let start = Self.instructions()
                for part in 1...10 {
                    source.messages[59] = ChatFeed.Message(
                        id: 60, role: "assistant", text: String(longer.prefix(longer.count * part / 10)), status: "complete",
                        errorCode: nil, createdAt: Date(timeIntervalSince1970: 0), steps: [], parts: nil
                    )
                    turn(6)
                    afterStep()
                }
                return Self.instructions() - start
            }
        }
        // The same steps, not timed: the answer grows on the screen, step by step. The scroll's own height does not tell,
        // it guesses the older rows.
        for base in [PlainChatUIStyle(), PhoneChatStyle()] as [any ChatUIStyle] {
            let style = MeasuredReplyStyle(base: base)
            var tallest: [CGFloat] = []
            _ = try growth(style) { tallest.append(style.heights.tallest) }
            XCTAssertEqual(tallest.count, 10)
            XCTAssertGreaterThan(tallest[9], tallest[4], "\(type(of: base)): \(tallest)")
            // Thirty paragraphs of one line each.
            XCTAssertGreaterThan(tallest[9], 30 * 17, "\(type(of: base)): \(tallest)")
        }
        let costs = try medians([{ try growth(PlainChatUIStyle()) }, { try growth(PhoneChatStyle()) }])
        print("PhoneBubbleCost plain=\(costs[0] / 1_000_000)M bubble=\(costs[1] / 1_000_000)M ratio=\(costs[1] / costs[0])")
        XCTAssertLessThanOrEqual(costs[1], costs[0] * 1.3)
    }

    /// The oldest of 300 messages is the place: the feed opens at the end of the newest 60, and four pages load before
    /// it goes there. What the pages and the jump add is held against the opening at the end.
    func testLoadingToThreeHundredAndJumpingCostsAtMostTwiceOnThePhone() throws {
        let messages = Self.costMessages(300)
        let record = ChatReadingPlaceRecord(item: "m1", hidden: 40, newest: "m300", atEnd: false, savedAt: Date(timeIntervalSince1970: 0))
        func paging() throws -> UInt64 {
            let source = CostSource(messages, shown: 60)
            let place = try place(record)
            let start = Self.instructions()
            return try withFeed(source, at: place) { scroll in
                for _ in 0..<120 where source.messages.count < 300 || scroll.contentOffset.y <= 1 { turn(1) }
                let cost = Self.instructions() - start
                XCTAssertEqual(source.messages.count, 300)
                XCTAssertGreaterThan(scroll.contentOffset.y, 1, "at the place")
                return cost
            }
        }
        let costs = try medians([
            { try self.costOfOpening(CostSource(Array(messages.suffix(60)), shown: 60), at: self.place()) },
            { try paging() }
        ])
        let added = costs[1] - costs[0]
        print("PhoneLoadCost end=\(costs[0] / 1_000_000)M added=\(added / 1_000_000)M ratio=\(added / costs[0])")
        XCTAssertLessThanOrEqual(added, costs[0] * 2)
    }
}
