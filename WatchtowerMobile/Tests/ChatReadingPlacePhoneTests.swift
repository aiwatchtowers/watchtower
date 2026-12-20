@testable import ChatUI
import ChatWire
import ObjectiveC
import QuartzCore
import SwiftUI
import UIKit
import XCTest
@testable import WatchtowerMobile

/// A chat opens on the phone at the place where its reader left it, over a real UIScrollView and a real store. SwiftUI
/// may land the jump there some layouts after it was asked to: until then nothing is kept.
@MainActor
final class ChatReadingPlacePhoneTests: XCTestCase {
    /// The place's clock, moved by hand; the landing itself takes real time.
    @MainActor private final class Clock {
        private struct Job {
            let id: Int
            let due: TimeInterval
            let work: @MainActor () -> Void
        }

        private var now: TimeInterval = 3_600
        private var lastID = 0
        private var jobs: [Job] = []
        var date: Date { Date(timeIntervalSince1970: now) }

        var schedule: ChatPlaceSchedule {
            { [self] seconds, work in
                lastID += 1
                let id = lastID
                jobs.append(Job(id: id, due: now + seconds, work: work))
                return { [self] in jobs.removeAll { $0.id == id } }
            }
        }

        func advance(_ seconds: TimeInterval) {
            now += seconds
            while let job = jobs.filter({ $0.due <= now }).min(by: { $0.due < $1.due }) {
                jobs.removeAll { $0.id == job.id }
                job.work()
            }
        }
    }

    @Observable final class Source {
        var messages: [ChatFeed.Message] = []
        /// Taken off the feed's height at its top, where the newest end does not move.
        var lost: CGFloat = 0
        @ObservationIgnored var frames: [Int64: CGRect] = [:]
    }

    private struct Chat: View {
        let source: Source
        let place: ChatReadingPlace
        let clock: ChatPlaceClock

        var body: some View {
            var context = ChatFeedContext()
            var follow = ChatFeedFollow(conversationID: 1)
            follow.anchorsBottom = true
            context.follow = follow
            context.readingPlace = place
            context.messageHeader = { [source] message in
                AnyView(Color.blue.frame(height: 4)
                    .onGeometryChange(for: CGRect.self) { $0.frame(in: .global) } action: { source.frames[message.id] = $0 })
            }
            return ChatFeedView(messages: source.messages, context: context, reader: ChatReaderSignals(ownSends: 0) { 0 })
                .environment(\.chatPlaceClock, clock)
                .padding(.top, source.lost)
        }
    }

    private let clock = Clock()
    private var suite = ""
    private var store: ChatReadingPlaceStore!

    override func setUp() async throws {
        try await super.setUp()
        suite = "ChatReadingPlacePhoneTests.\(UUID().uuidString)"
        store = ChatReadingPlaceStore(defaults: try XCTUnwrap(UserDefaults(suiteName: suite)), scope: "test",
                                      schedule: clock.schedule)
    }

    override func tearDown() async throws {
        UserDefaults().removePersistentDomain(forName: suite)
        store = nil
        try await super.tearDown()
    }

    /// Rows of many heights, so a guess of one that was never drawn is wrong.
    private static let messages: [ChatFeed.Message] = (Int64(1)...200).map { id in
        let lines = id.isMultiple(of: 3) ? 12 : 2
        return ChatFeed.Message(id: id, role: "assistant", text: (1...lines).map { "Line \($0) of \(id)." }.joined(separator: "\n\n"),
                                status: "complete", errorCode: nil, createdAt: Date(timeIntervalSince1970: 0), steps: [], parts: nil)
    }

    /// The window as it is at its first frame.
    private func open(_ source: Source) throws -> UIScrollView {
        source.messages = Self.messages
        let view = Chat(source: source, place: ChatReadingPlace(key: "a", store: store),
                        clock: ChatPlaceClock(schedule: clock.schedule) { [clock] in clock.date })
        let scene = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first
        let window = scene.map { UIWindow(windowScene: $0) } ?? UIWindow(frame: UIScreen.main.bounds)
        if let scene { window.frame = scene.screen.bounds }
        window.rootViewController = UIHostingController(rootView: view)
        window.makeKeyAndVisible()
        addTeardownBlock { @MainActor in
            window.isHidden = true
            window.rootViewController = nil
        }
        window.layoutIfNeeded()
        return try XCTUnwrap(Self.scrollView(in: window))
    }

    private static func scrollView(in view: UIView) -> UIScrollView? {
        if let scroll = view as? UIScrollView { return scroll }
        return view.subviews.lazy.compactMap(scrollView(in:)).first
    }

    private func turn(_ times: Int = 1) {
        for _ in 0..<times {
            CATransaction.flush()
            RunLoop.main.run(mode: .default, before: .distantPast)
        }
    }

    /// Longer than a landing with its second scroll; `each` runs after every turn.
    private func land(_ each: () throws -> Void) rethrows {
        let end = Date().addingTimeInterval(1)
        while Date() < end {
            turn()
            try each()
        }
    }

    /// The reader's finger, which UIKit tells only of a real touch.
    private var isDragging = false
    private func replaceDragging() throws {
        let method = try XCTUnwrap(class_getInstanceMethod(UIScrollView.self, #selector(getter: UIScrollView.isDragging)))
        let finger: @convention(block) (UIScrollView) -> Bool = { [weak self] _ in MainActor.assumeIsolated { self?.isDragging ?? false } }
        let mine = imp_implementationWithBlock(finger)
        let original = method_setImplementation(method, mine)
        addTeardownBlock { @MainActor in
            method_setImplementation(method, original)
            imp_removeBlock(mine)
        }
    }

    /// Kept before the last message came, so the first capture after the opening writes another record.
    private func keepPlace() throws -> ChatReadingPlaceRecord {
        store.keep(ChatReadingPlaceRecord(item: "m102", hidden: 120, newest: "m199", atEnd: false, savedAt: clock.date), for: "a")
        return try XCTUnwrap(store.record(for: "a"))
    }

    // MARK: -

    func testTheFirstFrameIsAtThePlaceAndTheLandingKeepsNothingElse() throws {
        let record = try keepPlace()
        let source = Source()
        let scroll = try open(source)
        let first = try XCTUnwrap(source.frames[102], "the row is laid out in the first frame").minY
        XCTAssertEqual(scroll.convert(CGPoint(x: 0, y: scroll.contentOffset.y + scroll.bounds.height), to: nil).y - first, 120,
                       accuracy: 8, "120 pt of the row are above the view")
        let began = Date()
        try land {
            // A capture, if any were allowed, would run at once.
            clock.advance(1)
            let kept = try XCTUnwrap(store.record(for: "a"))
            // SwiftUI may land its jump again for 0.3 s.
            if Date().timeIntervalSince(began) < 0.25 { XCTAssertEqual(kept, record, "nothing is kept on the way") }
            XCTAssertEqual(kept.item, record.item, "kept at \(scroll.contentOffset.y)")
            XCTAssertEqual(kept.hidden, record.hidden, accuracy: 2)
        }
        XCTAssertEqual(try XCTUnwrap(source.frames[102]).minY, first, accuracy: 2, "still there after the landing")
        XCTAssertEqual(store.record(for: "a")?.newest, "m200", "from then on it is kept")
    }

    func testTheReadersScrollEndsTheLanding() throws {
        let record = try keepPlace()
        try replaceDragging()
        let source = Source()
        let scroll = try open(source)
        turn(2)
        isDragging = true
        let start = scroll.contentOffset.y
        for step in 1...10 {
            scroll.contentOffset.y = start + CGFloat(step) * 80
            turn()
        }
        isDragging = false
        land {}
        XCTAssertEqual(scroll.contentOffset.y, start + 800, accuracy: 40, "the landing does not take the feed back")
        clock.advance(5)
        let kept = try XCTUnwrap(store.record(for: "a"))
        XCTAssertNotEqual(kept.item, record.item, "the reader's place is kept")
    }

    private final class HeldScroll: UIScrollView {
        var isHeld = false
        override var isDragging: Bool { isHeld }
    }

    /// A jump to a search hit looks once more after SwiftUI's late landing; a finger before that keeps the feed.
    func testTheReadersFingerEndsAJumpToARow() throws {
        let scene = try XCTUnwrap(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.isHidden = false
        defer { window.isHidden = true }
        let scroll = HeldScroll(frame: CGRect(x: 0, y: 0, width: 100, height: 100))
        scroll.contentSize = CGSize(width: 100, height: 3_000)
        window.addSubview(scroll)
        let place = BottomUpPlace()
        place.scroll = scroll
        place.itemAppeared(UUID(), frame: CGRect(x: 0, y: 900, width: 100, height: 50), name: "row")
        var ends: [BottomUpPlace.Landing] = []
        place.willJump(to: "row") { ends.append($0) }
        scroll.isHeld = true
        scroll.contentOffset.y = 200
        land {}
        XCTAssertEqual(ends, [.interrupted])
        XCTAssertEqual(scroll.contentOffset.y, 200, "the reader's place")
    }

    /// UIKit may tell of the finger before it has moved anything.
    func testAFingerThatHasNotMovedYetEndsAJumpToARow() throws {
        let scene = try XCTUnwrap(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.isHidden = false
        defer { window.isHidden = true }
        let scroll = HeldScroll(frame: CGRect(x: 0, y: 0, width: 100, height: 100))
        scroll.contentSize = CGSize(width: 100, height: 3_000)
        window.addSubview(scroll)
        scroll.contentOffset.y = 200
        let place = BottomUpPlace()
        place.scroll = scroll
        place.itemAppeared(UUID(), frame: CGRect(x: 0, y: 900, width: 100, height: 50), name: "row")
        var ends: [BottomUpPlace.Landing] = []
        place.willJump(to: "row") { ends.append($0) }
        scroll.isHeld = true
        land {}
        XCTAssertEqual(ends, [.interrupted])
        XCTAssertEqual(scroll.contentOffset.y, 200, "the reader's place")
    }

    /// The composer grows or a bar comes: the offset is the same, the top of the view is not.
    func testAnotherHeightOfTheViewIsKept() throws {
        _ = try keepPlace()
        let source = Source()
        let scroll = try open(source)
        land {}
        clock.advance(5)
        let (before, offset) = (try XCTUnwrap(store.record(for: "a")), scroll.contentOffset.y)
        source.lost = 260
        land {}
        XCTAssertEqual(scroll.contentOffset.y, offset, accuracy: 1, "the bench: the offset is as it was")
        clock.advance(5)
        let after = try XCTUnwrap(store.record(for: "a"))
        XCTAssertTrue(after.item != before.item || abs(after.hidden - before.hidden) > 100, "\(before) and \(after)")
    }

    /// The same over a plain scroll view, with no row to report anything.
    func testAnotherHeightOfTheViewIsReported() {
        let scroll = UIScrollView(frame: CGRect(x: 0, y: 0, width: 100, height: 300))
        scroll.contentSize = CGSize(width: 100, height: 3_000)
        scroll.contentOffset.y = 400
        let place = BottomUpPlace()
        place.scroll = scroll
        var (changes, steps) = (0, 0)
        place.onChange = { changes += 1 }
        place.onReaderScroll = { steps += 1 }
        scroll.frame.size.height = 200
        XCTAssertEqual(scroll.contentOffset.y, 400)
        XCTAssertEqual(scroll.bounds.height, 200)
        XCTAssertGreaterThan(changes, 0)
        XCTAssertEqual(steps, 0, "not the reader's scroll")
    }
}
