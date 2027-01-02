@testable import ChatUI
import ChatWire
import ObjectiveC
import QuartzCore
import SwiftUI
import UIKit
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// A chat opens on the phone at the place where its reader left it, over a real UIScrollView and a real store. SwiftUI
/// may land the jump there some layouts after it was asked to: until then nothing is kept.
@MainActor
final class ChatReadingPlacePhoneTests: WatchmanBranchHarness {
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
        /// What earlier pages bring, 60 messages each; none when empty.
        @ObservationIgnored var earlier: [ChatFeed.Message] = []
        /// The turn that writes the last message.
        var isTurnRunning = false
        var hasEarlier: Bool { !earlier.isEmpty && messages.first?.id != earlier.first?.id }

        func loadEarlier() -> ChatEarlierOutcome {
            guard let first = messages.first?.id, let index = earlier.firstIndex(where: { $0.id == first }), index > 0 else {
                return .nothing
            }
            messages = Array(earlier[max(0, index - 60)..<index]) + messages
            return .loaded
        }
    }

    private struct Chat: View {
        let source: Source
        let place: ChatReadingPlace
        let clock: ChatPlaceClock
        var style: any ChatUIStyle = PlainChatUIStyle()

        var body: some View {
            var context = ChatFeedContext()
            var follow = ChatFeedFollow(conversationID: 1)
            follow.anchorsBottom = true
            context.follow = follow
            context.readingPlace = place
            context.isTurnRunning = source.isTurnRunning
            if !source.earlier.isEmpty {
                context.hasEarlier = source.hasEarlier
                context.loadEarlierPage = { [source] in source.loadEarlier() }
            }
            context.messageHeader = { [source] message in
                AnyView(Color.blue.frame(height: 4)
                    .onGeometryChange(for: CGRect.self) { $0.frame(in: .global) } action: { source.frames[message.id] = $0 })
            }
            return ChatFeedView(messages: source.messages, context: context, reader: ChatReaderSignals(ownSends: 0) { 0 })
                .environment(\.chatPlaceClock, clock)
                .environment(\.chatUIStyle, style)
                .padding(.top, source.lost)
        }
    }

    private let clock = Clock()
    private var placeClock: ChatPlaceClock { ChatPlaceClock(schedule: clock.schedule) { [clock] in clock.date } }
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
    private func open(
        _ source: Source,
        _ messages: [ChatFeed.Message] = messages,
        style: any ChatUIStyle = PlainChatUIStyle()
    ) throws -> UIScrollView {
        source.messages = messages
        let view = Chat(source: source, place: ChatReadingPlace(key: "a", store: store),
                        clock: placeClock, style: style)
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
        feed = Self.feeds(in: window).first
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

    /// Longer than a landing with its second scroll, and on until the feed rests (`FeedRest`); `each` runs after every
    /// turn.
    private func land(_ each: () throws -> Void) rethrows {
        var rest = FeedRest(floor: 1)
        repeat {
            turn()
            try each()
        } while !rest.isOver()
    }

    /// The display's frames as they come, counted: SwiftUI's own animations run on them.
    @MainActor private final class FrameCount: NSObject {
        private(set) var count = 0
        private var link: CADisplayLink?

        override init() {
            super.init()
            let link = CADisplayLink(target: self, selector: #selector(tick))
            link.add(to: .main, forMode: .default)
            self.link = link
        }

        @objc private func tick() { count += 1 }

        /// The link holds its target until then.
        func stop() {
            link?.invalidate()
            link = nil
        }
    }

    /// The frames of the display nothing may move for to be still.
    private static let stillFrames = 12

    /// Waits until `label`, the feed's offset and its content's size have all stayed as they are for `stillFrames`
    /// frames of the display, with no work of the feed due. A tap on the steps is animated (`withAnimation`), on the
    /// display's frames and not on the feed's own time: `FeedRest` does not see it, and on a busy runner its first
    /// frame came late enough for the fold to be still under way after `land`.
    private func waitUntilStill(_ label: String, in scroll: UIScrollView, line: UInt = #line) throws {
        let frames = FrameCount()
        defer { frames.stop() }
        let deadline = Date().addingTimeInterval(20)
        func look() -> [CGRect?] {
            [frame(label, in: scroll), CGRect(origin: scroll.contentOffset, size: scroll.contentSize)]
        }
        var last = look()
        var since = frames.count
        while frames.count - since < Self.stillFrames {
            guard Date() < deadline else {
                XCTFail("\(label) never came to rest: \(last) after \(frames.count) frames, work due \(FeedWorkDue.any)", line: line)
                throw CancellationError()
            }
            turn()
            let now = look()
            if now != last || FeedWorkDue.any { (last, since) = (now, frames.count) }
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

    /// Pushed onto a screen that is already up, the feed has its window and its size when it opens: the place is still
    /// there at the first frame.
    func testAPushedFeedIsAtThePlaceAtTheFirstFrame() throws {
        _ = try keepPlace()
        let source = Source()
        source.messages = Self.messages
        let scene = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first
        let window = scene.map { UIWindow(windowScene: $0) } ?? UIWindow(frame: UIScreen.main.bounds)
        if let scene { window.frame = scene.screen.bounds }
        let navigation = UINavigationController(rootViewController: UIViewController())
        window.rootViewController = navigation
        window.makeKeyAndVisible()
        addTeardownBlock { @MainActor in
            window.isHidden = true
            window.rootViewController = nil
        }
        window.layoutIfNeeded()
        let chat = UIHostingController(rootView: Chat(source: source, place: ChatReadingPlace(key: "a", store: store), clock: placeClock))
        navigation.pushViewController(chat, animated: false)
        window.layoutIfNeeded()
        let scroll = try XCTUnwrap(Self.scrollView(in: chat.view))
        let first = try XCTUnwrap(source.frames[102], "the row is laid out in the first frame").minY
        XCTAssertEqual(scroll.convert(CGPoint(x: 0, y: scroll.contentOffset.y + scroll.bounds.height), to: nil).y - first, 120,
                       accuracy: 8, "120 pt of the row are above the view")
        land {}
        XCTAssertEqual(try XCTUnwrap(source.frames[102]).minY, first, accuracy: 2, "still there after the landing")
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
        XCTAssertEqual(ends, [.yielded])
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
        XCTAssertEqual(ends, [.yielded])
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

    // MARK: - The feed and its screens

    /// The feed on screen, kept while a screen covers it.
    private var feed: BottomUpPlace!

    private static func feeds(in view: UIView) -> [BottomUpPlace] {
        ((view as? BottomUpScrollFinder.Probe)?.place).map { [$0] } ?? view.subviews.flatMap(feeds(in:))
    }

    /// The text at the top of the view. No row changes its height here, so with it every row in view stays.
    private func top(_ names: [String], line: UInt = #line) throws -> ChatReadingPlaceRecord {
        let row = try XCTUnwrap(feed.topmost(among: Set(names), newest: names.last ?? ""), "no row in view", line: line)
        return ChatReadingPlaceRecord(item: row.name, hidden: row.hidden, newest: "", atEnd: false, savedAt: .distantPast)
    }

    private func assertTop(
        _ names: [String], is item: String, _ hidden: Double, _ message: String = "", line: UInt = #line
    ) throws {
        let now = try top(names, line: line)
        XCTAssertEqual(now.item, item, message, line: line)
        XCTAssertEqual(now.hidden, hidden, accuracy: 2, message, line: line)
    }

    private static func names(_ ids: ClosedRange<Int>) -> [String] { ids.map { "m\($0)" } }

    /// The scene and the screens over the feed.
    @Observable final class Sight {
        var phase: ScenePhase = .active
        var path: [Int] = []
    }

    private struct Host<Root: View>: View {
        @Bindable var sight: Sight
        let clock: ChatPlaceClock
        let root: Root

        var body: some View {
            NavigationStack(path: $sight.path) {
                root.navigationDestination(for: Int.self) { _ in Color.red }
            }
            .environment(\.scenePhase, sight.phase)
            .environment(\.chatPlaceClock, clock)
        }
    }

    /// A real screen in a stack, once its feed has rows; with no `names`, at once.
    @discardableResult
    private func openScreen(_ view: some View, env: AppEnvironment? = nil, rows names: [String]) async throws -> (UIWindow, Sight) {
        let scene = try XCTUnwrap(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        let sight = Sight()
        let animated = UIView.areAnimationsEnabled
        UIView.setAnimationsEnabled(false)
        let host = Host(sight: sight, clock: placeClock, root: view)
        let environment = try env ?? AppEnvironment(backend: .inMemoryDemo, defaults: makeDefaults())
        window.rootViewController = UIHostingController(rootView: host.environment(environment))
        window.makeKeyAndVisible()
        addTeardownBlock { @MainActor in
            window.isHidden = true
            window.rootViewController = nil
            UIView.setAnimationsEnabled(animated)
        }
        try await findFeed(in: window, rows: names)
        await settle()
        return (window, sight)
    }

    private func findFeed(in window: UIWindow, rows names: [String]) async throws {
        var found: BottomUpPlace?
        try await turnUntil("the feed has its rows") {
            found = Self.feeds(in: window).first { names.isEmpty || $0.topmost(among: Set(names), newest: names.last ?? "") != nil }
            return found != nil
        }
        feed = found
    }

    private func turnUntil(_ message: String, line: UInt = #line, _ isDone: () -> Bool) async throws {
        let deadline = Date().addingTimeInterval(20)
        while !isDone() {
            guard Date() < deadline else {
                XCTFail(message, line: line)
                throw CancellationError()
            }
            turn()
            await Task.yield()
        }
    }

    /// Past a landing with its second scroll, and on until the feeds rest (`FeedRest`); the yields let the main actor's
    /// tasks run.
    private func settle() async {
        var rest = FeedRest(floor: 0.6)
        repeat {
            turn()
            await Task.yield()
        } while !rest.isOver()
    }

    /// Up from where the feed is; the jump that opened the chat has landed.
    private func scrollUp(_ points: CGFloat) async throws {
        let scroll = try XCTUnwrap(feed.scroll)
        let target = scroll.contentOffset.y + points
        while scroll.contentOffset.y < target {
            let before = scroll.contentOffset.y
            scroll.contentOffset.y = min(target, before + 60)
            turn(3)
            await Task.yield()
            guard scroll.contentOffset.y > before else { break }
        }
        await settle()
        XCTAssertGreaterThan(scroll.contentOffset.y, 300, "the reader is above the end")
    }

    private func type(_ text: String, in window: UIWindow) async throws {
        func field(_ view: UIView) -> UITextView? {
            if let field = view as? UITextView, field.isEditable { return field }
            return view.subviews.lazy.compactMap(field).first
        }
        try XCTUnwrap(field(window), "the composer's field").insertText(text)
        await settle()
    }

    /// Kept before the place's chat got its last message.
    private func keep(_ item: String, hidden: Double = 0, newest: String, for key: String) {
        store.keep(ChatReadingPlaceRecord(item: item, hidden: hidden, newest: newest, atEnd: false, savedAt: clock.date), for: key)
    }

    private struct MainChat {
        let center: ChatsCenter
        let view: WatchtowerMobile.ChatConversationView

        @MainActor
        func publish(_ messages: ArraySlice<ChatFeed.Message>, hasMore: Bool = false) {
            var snapshot = center.snapshot
            snapshot.feeds[7] = ChatFixture.entry(ChatFixture.feed(messages: Array(messages), hasMore: hasMore))
            center.apply(snapshot)
        }

        /// The Mac's answer to a page.
        @MainActor
        func publish(page: ArraySlice<ChatFeed.Message>, hasMore: Bool) {
            var snapshot = center.snapshot
            snapshot.pages[7, default: [:]][(page.last?.id ?? 0) + 1] = ChatFixture.page(Array(page), hasMore: hasMore)
            center.apply(snapshot)
        }
    }

    /// The phone's own screen of chat 7, which keeps its places in `store`.
    private func mainChat(_ messages: ArraySlice<ChatFeed.Message>, hasMore: Bool = false, hit: Int64? = nil) -> MainChat {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        center.setGate(ChatsGateModel(ChatFixture.inputs()))
        center.readingPlaces = store
        let shot = ChatsShot(center: center, heartbeat: ChatFixture.heartbeat(), route: .hostedRelay(macDeviceID: "mac"),
                             grant: ChatFixture.grant(chat: true))
        let chat = MainChat(center: center, view: WatchtowerMobile.ChatConversationView(
            route: ChatRoute(id: 7, messageID: hit), center: center, shot: shot))
        chat.publish(messages, hasMore: hasMore)
        return chat
    }

    // MARK: - The main chat

    /// Only the newest rows differ. The reader was at the end, where a feed with no place would follow them.
    func testTheKeptCopyThenTheFreshOneKeepThePlace() throws {
        let names = Self.names(1...200)
        _ = try open(Source(), Array(Self.messages.prefix(195)))
        land {}
        clock.advance(5)
        XCTAssertEqual(try XCTUnwrap(store.record(for: "a")).newest, "m195")

        let source = Source()
        _ = try open(source, Array(Self.messages.prefix(195)))
        land {}
        let before = try top(names)
        clock.advance(60)
        source.messages = Self.messages
        land {}
        try assertTop(names, is: before.item, before.hidden, "the missed rows are below")
        XCTAssertGreaterThan(try XCTUnwrap(feed.offset), 100)
    }

    /// Rows whose heights follow no period, the oldest ones much taller: a place guessed from a row's index misses.
    private static let unevenMessages: [ChatFeed.Message] = {
        var seed: UInt64 = 42
        return (Int64(1)...200).map { id in
            seed = seed &* 6_364_136_223_846_793_005 &+ 1_442_695_040_888_963_407
            let lines = 4 + Int(seed >> 61) + (id <= 70 ? 8 : 0)
            return ChatFeed.Message(id: id, role: "assistant", text: (1...lines).map { "Line \($0) of \(id)." }.joined(separator: "\n\n"),
                                    status: "complete", errorCode: nil, createdAt: Date(timeIntervalSince1970: 0), steps: [], parts: nil)
        }
    }()

    /// The phone looks for a row that pages brought far above the view near where its place among the rows puts it,
    /// then a view height at a time toward it: that search lands it, with no `scrollTo` and no walk from the newest end.
    func testAPlaceThatPagesBringIsLandedOn() throws {
        let names = Self.names(1...200)
        for (item, hidden) in [("m39", 120.0), ("m1", 30.0), ("m100", 60.0)] {
            store.keep(ChatReadingPlaceRecord(item: item, hidden: hidden, newest: "m200", atEnd: false, savedAt: clock.date), for: "a")
            let source = Source()
            source.earlier = Self.unevenMessages
            _ = try open(source, Array(Self.unevenMessages.suffix(60)))
            land {}
            XCTAssertEqual(source.messages.count, item == "m1" ? 200 : item == "m39" ? 180 : 120, item)
            try assertTop(names, is: item, hidden, "at \(item)")
            XCTAssertEqual(feed.finds, BottomUpPlace.Finds(seek: 1), item)
        }
    }

    /// A loaded row that the phone's search and the walk both miss is still landed on: the caller's `scrollTo` brings it.
    func testARowTheSearchMissesIsBroughtByScrollTo() throws {
        BottomUpPlace.seekAndWalkMiss = true
        addTeardownBlock { @MainActor in BottomUpPlace.seekAndWalkMiss = false }
        store.keep(ChatReadingPlaceRecord(item: "m39", hidden: 120, newest: "m200", atEnd: false, savedAt: clock.date), for: "a")
        let source = Source()
        source.earlier = Self.unevenMessages
        _ = try open(source, Array(Self.unevenMessages.suffix(60)))
        land {}
        XCTAssertEqual(source.messages.count, 180)
        try assertTop(Self.names(1...200), is: "m39", 120, "at m39")
        XCTAssertEqual(feed.finds, BottomUpPlace.Finds(brought: 1))
    }

    /// The `scrollTo` issued at the landing's last turn, when the feed was ready only by then, still gets a turn to
    /// settle before the landing is judged.
    func testARowBroughtAtTheLastTurnIsLandedOn() throws {
        BottomUpPlace.seekAndWalkMiss = true
        BottomUpPlace.firstTurnNotReady = true
        addTeardownBlock { @MainActor in
            BottomUpPlace.seekAndWalkMiss = false
            BottomUpPlace.firstTurnNotReady = false
        }
        store.keep(ChatReadingPlaceRecord(item: "m39", hidden: 120, newest: "m200", atEnd: false, savedAt: clock.date), for: "a")
        let source = Source()
        source.earlier = Self.unevenMessages
        _ = try open(source, Array(Self.unevenMessages.suffix(60)))
        land {}
        XCTAssertEqual(source.messages.count, 180)
        try assertTop(Self.names(1...200), is: "m39", 120, "at m39")
        XCTAssertEqual(feed.finds, BottomUpPlace.Finds(brought: 1))
    }

    /// The same when every turn of the main thread takes longer than the landing waits: its last turn is then due before
    /// SwiftUI has laid out what the `scrollTo` brought, and must not judge the landing without that layout.
    func testARowBroughtOnAStarvedMainThreadIsLandedOn() throws {
        try bringsOnAStarvedMainThread(firstTurnNotReady: true)
    }

    /// The same for a row brought at the first turn: the later turn is the one that judges it.
    func testARowBroughtAtTheFirstTurnOnAStarvedMainThreadIsLandedOn() throws {
        try bringsOnAStarvedMainThread(firstTurnNotReady: false)
    }

    private func bringsOnAStarvedMainThread(firstTurnNotReady: Bool) throws {
        BottomUpPlace.seekAndWalkMiss = true
        BottomUpPlace.firstTurnNotReady = firstTurnNotReady
        addTeardownBlock { @MainActor in
            BottomUpPlace.seekAndWalkMiss = false
            BottomUpPlace.firstTurnNotReady = false
        }
        store.keep(ChatReadingPlaceRecord(item: "m39", hidden: 120, newest: "m200", atEnd: false, savedAt: clock.date), for: "a")
        let source = Source()
        source.earlier = Self.unevenMessages
        _ = try open(source, Array(Self.unevenMessages.suffix(60)))
        feed.landing = 0.02
        let slowTurn = CFRunLoopObserverCreateWithHandler(nil, CFRunLoopActivity.beforeTimers.rawValue, true, 0) { _, _ in
            Thread.sleep(forTimeInterval: 0.04)
        }
        CFRunLoopAddObserver(CFRunLoopGetMain(), slowTurn, .commonModes)
        defer { CFRunLoopRemoveObserver(CFRunLoopGetMain(), slowTurn, .commonModes) }
        land {}
        XCTAssertEqual(source.messages.count, 180)
        try assertTop(Self.names(1...200), is: "m39", 120, "at m39")
        XCTAssertEqual(feed.finds, BottomUpPlace.Finds(brought: 1))
    }

    func testALiveMessageIsFollowedAtTheEnd() throws {
        let source = Source()
        _ = try open(source)
        land {}
        clock.advance(10)
        source.messages.append(ChatFeed.Message(
            id: 201, role: "assistant", text: "Live", status: "complete", errorCode: nil, createdAt: clock.date, steps: [], parts: nil))
        land {}
        XCTAssertEqual(feed.screensAway("m201"), 0)
        XCTAssertEqual(try XCTUnwrap(feed.offset), 0, accuracy: 1)
    }

    // MARK: - The place inside a reply, with the phone's look

    /// Above every bubble test's reply, so the reader is far from the oldest end too.
    private static let earlier = Array(messages[100..<199])

    private static func textPart(_ lines: ClosedRange<Int>) -> ChatPart {
        let text = lines.map { "Line \($0) of the answer." }.joined(separator: "\n\n")
        return ChatPart(kind: ChatPartKind.text, payload: .object(["text": .string(text)]), fallback: ChatPartFallback(text: text))
    }

    private static let twelveSteps = ChatPart(
        kind: ChatPartKind.steps,
        payload: .object(["steps": .array(Array(repeating: .object(["name": .string("Read"), "ok": .bool(true)]), count: 12))]),
        fallback: ChatPartFallback(text: "Steps"))

    private static func reply(_ parts: [ChatPart], status: String = "complete") -> ChatFeed.Message {
        ChatFeed.Message(id: 200, role: "assistant", text: "Text", status: status, errorCode: nil,
                         createdAt: Date(timeIntervalSince1970: 0), steps: [], parts: parts)
    }

    /// A line of the feed's text on screen, by its accessibility label.
    private func frame(_ label: String, in scroll: UIScrollView) -> CGRect? {
        guard let window = scroll.window else { return nil }
        return HostedStack.accessibilityFrames(in: window, labelled: label).first { window.bounds.contains($0) }
    }

    /// A chat with the phone's look, scrolled up from its newest end until `label` is in the middle of the view.
    private func openPhone(_ source: Source, _ messages: [ChatFeed.Message], at label: String) throws -> UIScrollView {
        HostedStack.setAccessibilityAutomation(true)
        addTeardownBlock { @MainActor in HostedStack.setAccessibilityAutomation(false) }
        let scroll = try open(source, messages, style: PhoneChatStyle())
        land {}
        let middle = scroll.bounds.height / 2
        for _ in 0..<60 where (frame(label, in: scroll)?.minY ?? 0) < middle {
            scroll.contentOffset.y += 60
            turn(3)
        }
        land {}
        _ = try XCTUnwrap(frame(label, in: scroll), "the bench: \(label) is in view")
        return scroll
    }

    /// How much of the reply is above the view.
    private func hidden() throws -> CGFloat {
        let row = try XCTUnwrap(feed.topmost(among: Set(Self.names(1...201)), newest: "m201"))
        XCTAssertEqual(row.name, "m200", "the bench: the reply is the topmost row")
        return row.hidden
    }

    /// The reader is inside the running answer; its open steps, above the text, fold when the turn ends.
    func testTheStepsFoldingOverTheTextKeepTheReadersLine() throws {
        let source = Source()
        source.isTurnRunning = true
        let parts = [Self.textPart(1...60), Self.twelveSteps]
        let scroll = try openPhone(source, Self.earlier + [Self.reply(parts, status: "pending")], at: "Line 30 of the answer.")
        let before = try XCTUnwrap(frame("Line 30 of the answer.", in: scroll))
        let above = try hidden()

        source.messages = Self.earlier + [Self.reply(parts)]
        source.isTurnRunning = false
        land {}
        XCTAssertLessThan(try hidden(), above - 100, "the bench: the steps folded")
        XCTAssertEqual(try XCTUnwrap(frame("Line 30 of the answer.", in: scroll)).minY, before.minY, accuracy: 2)
    }

    func testAnAnswerThatGrowsAtItsEndKeepsTheReadersLine() throws {
        let source = Source()
        source.isTurnRunning = true
        let label = "Line 30 of the answer."
        let scroll = try openPhone(source, Self.earlier + [Self.reply([Self.textPart(1...60)], status: "pending")], at: label)
        XCTAssertGreaterThan(try hidden(), 100)
        let before = try XCTUnwrap(frame(label, in: scroll))
        let content = scroll.contentSize.height

        for last in [62, 70, 80] {
            source.messages = Self.earlier + [Self.reply([Self.textPart(1...last)], status: "pending")]
            land {}
            XCTAssertEqual(try XCTUnwrap(frame(label, in: scroll)).minY, before.minY, accuracy: 2, "\(last) lines")
        }
        XCTAssertGreaterThan(scroll.contentSize.height, content + 200, "the bench: the answer grew")
    }

    /// The steps' own line is what the reader looks at when they tap it, with an earlier message at the top of the view.
    func testATapOnTheStepsLeavesTheirLineInPlace() throws {
        let source = Source()
        let label = "Worked · 12 steps"
        let newer = ChatFeed.Message(id: 201, role: "assistant", text: Self.messages[2].text, status: "complete", errorCode: nil,
                                     createdAt: Date(timeIntervalSince1970: 0), steps: [], parts: nil)
        let messages = Self.earlier + [Self.reply([Self.textPart(1...20), Self.twelveSteps]), newer]
        let scroll = try openPhone(source, messages, at: label)
        let before = try XCTUnwrap(frame(label, in: scroll))
        func gap() throws -> CGFloat {
            try XCTUnwrap(frame("Line 1 of the answer.", in: scroll), "the bench: the text is in view too").minY - before.minY
        }
        let folded = try gap()

        XCTAssertTrue(WorkbenchHostedDemo.activate(label))
        land {}
        try waitUntilStill(label, in: scroll)
        XCTAssertGreaterThan(try gap(), folded + 100, "the bench: the steps opened")
        XCTAssertEqual(try XCTUnwrap(frame(label, in: scroll)).minY, before.minY, accuracy: 2, "opened")

        XCTAssertTrue(WorkbenchHostedDemo.activate(label))
        land {}
        try waitUntilStill(label, in: scroll)
        XCTAssertEqual(try gap(), folded, accuracy: 2, "the bench: the steps folded")
        XCTAssertEqual(try XCTUnwrap(frame(label, in: scroll)).minY, before.minY, accuracy: 2, "folded")
    }

    /// The card goes from between the bubbles into the steps above both.
    func testACardThatFoldsAboveTheBubblesKeepsTheReadersLine() throws {
        func parts(_ status: String) -> [ChatPart] {
            let card = ChatPart(kind: ChatPartKind.approval, payload: .object([
                "id": .integer(7), "tool": .string("create_target"), "status": .string(status),
                "args_display": .string(#"{"text":"Write the notes"}"#)
            ]), fallback: ChatPartFallback(text: "Create a target"))
            return [Self.textPart(1...20), card, Self.textPart(21...60)]
        }
        let source = Source()
        let label = "Line 45 of the answer."
        let scroll = try openPhone(source, Self.earlier + [Self.reply(parts("pending"))], at: label)
        let above = try hidden()
        let before = try XCTUnwrap(frame(label, in: scroll))

        source.messages = Self.earlier + [Self.reply(parts("applied"))]
        land {}
        XCTAssertGreaterThan(abs(try hidden() - above), 40, "the bench: the height above the line changed")
        XCTAssertEqual(try XCTUnwrap(frame(label, in: scroll)).minY, before.minY, accuracy: 2)
    }

    /// The place kept names the row, never a bubble in it, and brings the reader back to the same line.
    func testAPlaceInsideABubbleIsKeptAndReturnedTo() throws {
        let label = "Line 30 of the answer."
        let messages = Self.earlier + [Self.reply([Self.textPart(1...60), Self.twelveSteps])]
        let first = try openPhone(Source(), messages, at: label)
        let before = try XCTUnwrap(frame(label, in: first))
        let hidden = try self.hidden()
        clock.advance(5)
        let kept = try XCTUnwrap(store.record(for: "a"))
        XCTAssertEqual(kept.item, "m200")
        XCTAssertEqual(kept.hidden, hidden, accuracy: 2)
        first.window?.isHidden = true

        let second = try open(Source(), messages, style: PhoneChatStyle())
        land {}
        XCTAssertFalse(first === second)
        XCTAssertEqual(try XCTUnwrap(frame(label, in: second)).minY, before.minY, accuracy: 2)
    }

    /// The reader is inside an earlier reply's bubble, and opens and folds the steps of the one under it.
    func testATapOnTheStepsBelowKeepsTheLineOfTheReplyAbove() throws {
        let (label, line) = ("Worked · 12 steps", "Line 58 of the answer.")
        let above = ChatFeed.Message(id: 199, role: "assistant", text: "Text", status: "complete", errorCode: nil,
                                     createdAt: Date(timeIntervalSince1970: 0), steps: [], parts: [Self.textPart(1...60)])
        let messages = Array(Self.earlier.dropLast()) + [above, Self.reply([Self.textPart(101...130), Self.twelveSteps])]
        let scroll = try openPhone(Source(), messages, at: label)
        let before = try XCTUnwrap(frame(line, in: scroll), "the bench: the reply above is in view")
        let row = try XCTUnwrap(feed.topmost(among: Set(Self.names(1...200)), newest: "m200"))
        XCTAssertEqual(row.name, "m199", "the bench: the reader is in the reply above")
        XCTAssertGreaterThan(row.hidden, 100)

        for state in ["opened", "folded"] {
            let offset = scroll.contentOffset.y
            XCTAssertTrue(WorkbenchHostedDemo.activate(label))
            land {}
            try waitUntilStill(line, in: scroll)
            XCTAssertGreaterThan(abs(scroll.contentOffset.y - offset), 100, "the bench: the steps \(state)")
            XCTAssertEqual(try XCTUnwrap(frame(line, in: scroll)).minY, before.minY, accuracy: 2, state)
        }
    }

    /// Over a plain scroll view: a screen covers the feed, and the steps over the bubble fold meanwhile.
    func testABubbleIsHeldAcrossACoveringScreen() throws {
        let scene = try XCTUnwrap(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.isHidden = false
        defer { window.isHidden = true }
        let scroll = UIScrollView(frame: CGRect(x: 0, y: 0, width: 100, height: 100))
        scroll.contentSize = CGSize(width: 100, height: 3_000)
        window.addSubview(scroll)
        scroll.contentOffset.y = 480
        let place = BottomUpPlace()
        place.scroll = scroll
        let (row, bubble) = (UUID(), UUID())
        place.itemAppeared(row, frame: CGRect(x: 0, y: 200, width: 100, height: 700), name: "row")
        place.bubblePlaced(bubble, row: "row", piece: "text#0", inRow: CGRect(x: 0, y: 100, width: 100, height: 500))
        turn(3)

        scroll.removeFromSuperview()
        place.itemDisappeared(row, name: "row")
        place.bubbleDisappeared(bubble, row: "row", piece: "text#0")
        window.addSubview(scroll)
        place.putStartRight()
        place.itemAppeared(row, frame: CGRect(x: 0, y: 200, width: 100, height: 640), name: "row")
        place.bubblePlaced(bubble, row: "row", piece: "text#0", inRow: CGRect(x: 0, y: 60, width: 100, height: 500))
        turn(5)
        XCTAssertEqual(try XCTUnwrap(place.offset), 460, "the bubble went down by 20 pt, its row's top by 60")
    }

    func testTheBackgroundAndBackReturnsToThePlace() async throws {
        let defaults = try makeDefaults()
        let env = AppEnvironment(backend: .inMemoryDemo, defaults: defaults)
        store = env.readingPlaces.store(scope: "hub")
        let chat = mainChat(Self.messages[100..<195])
        let names = Self.names(101...200)
        let (_, sight) = try await openScreen(chat.view, env: env, rows: names)
        let before = try top(names)
        clock.advance(1)
        sight.phase = .inactive
        await settle()
        // In one turn, so the store's own write, 2 s after a change, has no time to come.
        store.keep(before, for: "chat:8")
        env.setActive(false)
        XCTAssertNotNil(ChatReadingPlaceStore(defaults: defaults, scope: "hub").record(for: "chat:8"), "written at once")

        clock.advance(600)
        chat.publish(Self.messages[100..<200])
        await settle()
        clock.advance(5)
        XCTAssertEqual(store.record(for: "chat:7")?.newest, "m195", "nobody saw the new rows")
        sight.phase = .active
        await settle()
        try assertTop(names, is: before.item, before.hidden)
    }

    func testAScreenOverTheChatKeepsItsPlace() async throws {
        let chat = mainChat(Self.messages[100..<195])
        let names = Self.names(101...200)
        let (window, sight) = try await openScreen(chat.view, rows: names)
        for newest in [198, 200] {
            let before = try top(names)
            clock.advance(5)
            sight.path = [1]
            try await turnUntil("covered") { self.feed.scroll?.window == nil }
            clock.advance(600)
            chat.publish(Self.messages[100..<newest])
            await settle()
            clock.advance(5)
            sight.path = []
            try await turnUntil("back") { self.feed.scroll?.window === window }
            await settle()
            try assertTop(names, is: before.item, before.hidden, "newest \(newest)")
        }
    }

    /// The place still waited to be captured.
    func testAScrollThenACoverAtOnceKeepsThePlace() async throws {
        let chat = mainChat(Self.messages[100..<200])
        let names = Self.names(101...200)
        let (window, sight) = try await openScreen(chat.view, rows: names)
        clock.advance(5)
        try await scrollUp(900)
        let before = try top(names)
        sight.path = [1]
        try await turnUntil("covered") { self.feed.scroll?.window == nil }
        await settle()
        let kept = try XCTUnwrap(store.record(for: "chat:7"))
        XCTAssertEqual(kept.item, before.item)
        XCTAssertEqual(kept.hidden, before.hidden, accuracy: 2)
        sight.path = []
        try await turnUntil("back") { self.feed.scroll?.window === window }
        await settle()
        try assertTop(names, is: before.item, before.hidden)
    }

    /// The place is 2 pages back. With no letter typed the feed goes there once they came.
    func testTypingStopsALateJump() async throws {
        for isTyping in [false, true] {
            keep("m145", hidden: 30, newest: "m200", for: "chat:7")
            let chat = mainChat(Self.messages[180..<200], hasMore: true)
            let names = Self.names(141...200)
            let (window, _) = try await openScreen(chat.view, rows: names)
            if isTyping { try await type("a", in: window) }
            let before = try top(names)
            chat.publish(page: Self.messages[160..<180], hasMore: true)
            await settle()
            chat.publish(page: Self.messages[140..<160], hasMore: true)
            await settle()
            if isTyping {
                try assertTop(names, is: before.item, before.hidden, "a letter was typed")
            } else {
                try assertTop(names, is: "m145", 30)
            }
        }
    }

    /// On a slow link the pages come after the 3 s: they move nothing, and the next opening finds them on the phone.
    func testPagesThatComeLateServeTheNextOpening() async throws {
        keep("m145", hidden: 30, newest: "m200", for: "chat:7")
        let chat = mainChat(Self.messages[180..<200], hasMore: true)
        let names = Self.names(141...200)
        let (window, _) = try await openScreen(chat.view, rows: names)
        let before = try top(names)
        clock.advance(4)
        chat.publish(page: Self.messages[160..<180], hasMore: true)
        await settle()
        chat.publish(page: Self.messages[140..<160], hasMore: true)
        await settle()
        try assertTop(names, is: before.item, before.hidden, "after the 3 s")
        XCTAssertEqual(store.record(for: "chat:7")?.item, "m145")
        XCTAssertEqual(recorder.sent.filter { $0.kind == .chatPage }.count, 2)
        window.rootViewController = nil
        await settle()

        let again = WatchtowerMobile.ChatConversationView(
            route: ChatRoute(id: 7, messageID: nil), center: chat.center,
            shot: ChatsShot(center: chat.center, heartbeat: ChatFixture.heartbeat(), route: .hostedRelay(macDeviceID: "mac"),
                            grant: ChatFixture.grant(chat: true)))
        try await openScreen(again, rows: names)
        try assertTop(names, is: "m145", 30)
        XCTAssertEqual(recorder.sent.filter { $0.kind == .chatPage }.count, 2, "no page is asked for again")
    }

    func testASearchHitIsUsedOnce() async throws {
        let chat = mainChat(Self.messages[100..<200], hit: 120)
        let names = Self.names(101...200)
        let (window, sight) = try await openScreen(chat.view, rows: names)
        try await turnUntil("the hit is shown") { self.feed.screensAway("m120") == 0 }
        await settle()
        let scroll = try XCTUnwrap(feed.scroll)
        scroll.contentOffset.y -= 2 * scroll.bounds.height
        await settle()
        let before = try top(names)
        XCTAssertNotEqual(feed.screensAway("m120"), 0, "the reader went on")
        clock.advance(5)
        sight.path = [1]
        try await turnUntil("covered") { self.feed.scroll?.window == nil }
        await settle()
        sight.path = []
        try await turnUntil("back") { self.feed.scroll?.window === window }
        await settle()
        try assertTop(names, is: before.item, before.hidden)
    }

    /// Back from a pushed screen with the animated pop a reader gets: the text is where it was once the pop is over.
    func testTheTextStaysOverAnAnimatedReturn() async throws {
        let chat = mainChat(Self.messages[100..<200], hit: 120)
        let names = Self.names(101...200)
        let (window, sight) = try await openScreen(chat.view, rows: names)
        try await turnUntil("the hit is shown") { self.feed.screensAway("m120") == 0 }
        await settle()
        let scroll = try XCTUnwrap(feed.scroll)
        scroll.contentOffset.y -= 2 * scroll.bounds.height
        await settle()
        let before = try top(names)
        clock.advance(5)
        sight.path = [1]
        try await turnUntil("covered") { self.feed.scroll?.window == nil }
        await settle()
        UIView.setAnimationsEnabled(true)
        defer { UIView.setAnimationsEnabled(false) }
        sight.path = []
        var popAnimated = false
        try await turnUntil("back") {
            popAnimated = popAnimated || Self.isInTransition(window)
            return self.feed.scroll?.window === window
        }
        try await turnUntil("the pop animates") { popAnimated = popAnimated || Self.isInTransition(window); return popAnimated }
        try await turnUntil("the pop is over") { !Self.isInTransition(window) }
        await settle()
        try assertTop(names, is: before.item, before.hidden)
    }

    /// A navigation controller of the window's is in an animated push or pop.
    private static func isInTransition(_ window: UIWindow) -> Bool {
        func walk(_ controller: UIViewController) -> Bool {
            (controller as? UINavigationController)?.transitionCoordinator?.isAnimated == true
                || controller.children.contains(where: walk) || controller.presentedViewController.map(walk) == true
        }
        return window.rootViewController.map(walk) ?? false
    }

    /// A chat push or a hit shows its chat in place of the one on screen, which may be the same one.
    func testAnotherHitInTheOpenChatIsGoneTo() async throws {
        let root = try await WorkbenchHostedDemo.root(self)
        let env = root.env
        let chat = mainChat(Self.messages[100..<200])
        let shot = ChatsShot(center: chat.center, heartbeat: ChatFixture.heartbeat(), route: .hostedRelay(macDeviceID: "mac"),
                             grant: ChatFixture.grant(chat: true))
        env.navigation.show(conversation: 7, messageID: 120)
        let tab = ChatsTabView(shot: shot).environment(\.scenePhase, .active).environment(\.chatPlaceClock, placeClock)
        let host = HostedStack(tab, env: env, linking: root.linking)
        defer { host.close() }
        try await findFeed(in: host.window, rows: Self.names(101...200))
        try await turnUntil("the first hit") { self.feed.screensAway("m120") == 0 }
        await settle()
        for hit in [Int64(180), 120] {
            env.navigation.show(conversation: 7, messageID: hit)
            await settle()
            try await findFeed(in: host.window, rows: Self.names(101...200))
            try await turnUntil("hit \(hit)") { self.feed.screensAway("m\(hit)") == 0 }
        }
    }

    /// A hit's own patience is the one the relay gives the Mac's record.
    func testAHitWaitsAsLongAsTheRelay() {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        XCTAssertEqual(center.conversation(ChatRoute(id: 7, messageID: 20)).0.focusPatience, 30)
    }

    func testTwoHubsDoNotMix() throws {
        let env = AppEnvironment(backend: .inMemoryDemo, defaults: try makeDefaults())
        for hub in DemoSeed.hubs.prefix(2) {
            let session = try HubSession(
                transport: InMemoryCloudTransport(), replicaPath: try makeReplicaPath(), backend: .inMemoryDemo, hubID: hub.hubID,
                defaults: try makeDefaults(), recordingsDirectory: try makeRecordingsDirectory())
            addTeardownBlock { @MainActor in session.stop() }
            env.add(session)
        }
        let places = try DemoSeed.hubs.prefix(2).map { hub in
            try XCTUnwrap(env.session(hub.hubID)?.chats.readingPlace(ChatReadingPlaceKey.conversation(7)))
        }
        places[0].store.keep(ChatReadingPlaceRecord(item: "m1", hidden: 0, newest: "m2", atEnd: false, savedAt: clock.date),
                             for: places[0].key)
        XCTAssertNotNil(places[0].store.record(for: places[0].key))
        XCTAssertNil(places[1].store.record(for: places[1].key), "the same conversation id on another hub")
    }

    // MARK: - A sheet over the chat

    /// Text comes behind a sheet: nothing of it is the reader's until the sheet is gone, and then the place is as it was.
    /// `publish` brings the rows after `names`. `isUnderAScreen`: a full-screen cover, as the camera's, hides the sheet
    /// meanwhile without closing it.
    private func assertASheetCovers(
        _ window: UIWindow,
        key: String,
        names: [String],
        in places: ChatReadingPlaceStore? = nil,
        isUnderAScreen: Bool = false,
        open: () throws -> Void,
        publish: () async throws -> Void,
        close: () -> Void,
        line: UInt = #line
    ) async throws {
        let places = try XCTUnwrap(places ?? store)
        clock.advance(5)
        await settle()
        let before = try top(names, line: line)
        XCTAssertEqual(try XCTUnwrap(feed.offset), 0, accuracy: 1, "the reader is at the end", line: line)
        try open()
        try await turnUntil("the sheet is up", line: line) { window.rootViewController?.presentedViewController?.view.window != nil }
        await settle()
        let kept = places.record(for: key)
        XCTAssertEqual(kept?.item, before.item, "kept as the sheet came", line: line)
        let sheet = window.rootViewController?.presentedViewController
        if isUnderAScreen {
            let camera = UIViewController()
            camera.modalPresentationStyle = .fullScreen
            sheet?.present(camera, animated: false)
            try await turnUntil("the sheet is hidden", line: line) { camera.view.window != nil && sheet?.view.window == nil }
            await settle()
        }
        try await publish()
        await settle()
        clock.advance(5)
        await settle()
        XCTAssertEqual(places.record(for: key), kept, "nobody saw the new rows", line: line)
        if isUnderAScreen {
            sheet?.dismiss(animated: false)
            try await turnUntil("the sheet is back", line: line) { sheet?.presentedViewController == nil && sheet?.view.window != nil }
            await settle()
            clock.advance(5)
            XCTAssertEqual(places.record(for: key), kept, "the sheet still covers the chat", line: line)
        }
        close()
        try await turnUntil("the sheet is gone", line: line) { window.rootViewController?.presentedViewController == nil }
        await settle()
        try assertTop(names, is: before.item, before.hidden, line: line)
        try await scrollUp(60)
        clock.advance(5)
        await settle()
        XCTAssertNotEqual(places.record(for: key), kept, "the chat is in sight again", line: line)
    }

    func testTextBehindTheArtifactSheetIsNotSeen() async throws {
        try await assertTheArtifactSheetCovers(isUnderAScreen: false)
    }

    func testTextBehindAScreenOverTheArtifactSheetIsNotSeen() async throws {
        try await assertTheArtifactSheetCovers(isUnderAScreen: true)
    }

    private func assertTheArtifactSheetCovers(isUnderAScreen: Bool) async throws {
        HostedStack.setAccessibilityAutomation(true)
        defer { HostedStack.setAccessibilityAutomation(false) }
        let artifact = ":::artifact key=\"plan\" kind=\"document\" title=\"Acme plan\"\nOne line.\n:::"
        var messages = Self.messages[100..<195]
        messages[194] = ChatFixture.message(195, "assistant", artifact)
        let chat = mainChat(messages)
        let names = Self.names(101...200)
        let (window, _) = try await openScreen(chat.view, rows: names)
        try await assertASheetCovers(window, key: "chat:7", names: names, isUnderAScreen: isUnderAScreen, open: {
            let card = try XCTUnwrap(WorkbenchHostedDemo.labels().first { $0.contains("Acme plan") }, "the artifact's card")
            XCTAssertTrue(WorkbenchHostedDemo.activate(card))
        }, publish: {
            chat.publish(messages + Self.messages[195..<200])
        }, close: {
            window.rootViewController?.dismiss(animated: false)
        })
    }

    func testTextBehindTheSheetOverTuneIsNotSeen() async throws {
        let names = Self.names(101...200)
        let (session, center, window) = try await openTune(isWatchman: false, Self.messages[100..<195])
        try await assertASheetCovers(window, key: "chat:9", names: names, open: {
            session.artifact = ChatArtifactContent(key: "k", kind: "markdown", title: "Rules", content: "x")
        }, publish: {
            publish(center, Self.record(branches: false, messages: Array(Self.messages[100..<200])))
        }, close: {
            session.artifact = nil
        })
    }

    /// The hand-over form belongs to the screen around the workchat.
    func testTextBehindASheetOfTheScreenAroundAWorkchatIsNotSeen() async throws {
        try await assertTheHandOverFormCovers(isUnderAScreen: false)
    }

    func testTextBehindAScreenOverASheetOfAWorkchatIsNotSeen() async throws {
        try await assertTheHandOverFormCovers(isUnderAScreen: true)
    }

    private func assertTheHandOverFormCovers(isUnderAScreen: Bool) async throws {
        let chat = try await workchat()
        try await chat.publish(1...95)
        let env = chat.root.env
        let sessions = WatchmanSessionCenter(store: chat.demo.store, outbox: ActionOutbox(
            transport: chat.demo.hub, store: chat.demo.store, deviceID: DemoSeed.device.deviceID),
                                             now: { Date() }, sleep: { _ in await untilCancelled() })
        let record = WatchmanSession(sessionID: 10, targetID: 430, armed: false, since: nil, goal: nil, merging: .stored(.umbrella))
        sessions.receive(.init(records: [10: record], agents: [10: .claudeCode], rows: []))
        let model = sessions.model(sessionID: 10)
        // The goal sheet opens on its tab's host (`tabSheetHost`, iPhone Duo spec §7), as `RootTabView` hosts it.
        let screen = SessionScreenContent(model: model, replica: env.workbenchReplica, store: chat.demo.store, requester: env.chatRequests)
            .tabSheetHost(env.navigation.tab)
        let (window, _) = try await openScreen(screen, env: env, rows: Self.entryNames)
        try await assertASheetCovers(window, key: "session:10", names: Self.entryNames, in: env.chats.readingPlaces,
                                     isUnderAScreen: isUnderAScreen, open: {
            model.openHandOver(targetText: "")
        }, publish: {
            try await chat.publish(1...100)
        }, close: {
            model.closeForm()
        })
    }

    /// At its medium height the list of agents leaves the text in view: what comes is seen. Pulled up, it covers it.
    func testTheAgentsSheetCoversTheChatOnlyAtItsFullHeight() async throws {
        HostedStack.setAccessibilityAutomation(true)
        defer { HostedStack.setAccessibilityAutomation(false) }
        let chat = try await workchat()
        try await chat.publish(1...95, hasAgent: true)
        let (window, _) = try await openScreen(chat.view(store), env: chat.root.env, rows: Self.entryNames)
        clock.advance(5)
        // The toolbar's button may come some turns after the feed's rows: tapped once it is there.
        try await turnUntil("the agents button takes the tap") { WorkbenchHostedDemo.activate(WorkchatAgentsText.title) }
        try await turnUntil("the sheet is up") { window.rootViewController?.presentedViewController?.view.window != nil }
        await settle()
        try await chat.publish(1...97, hasAgent: true)
        await settle()
        clock.advance(5)
        XCTAssertEqual(store.record(for: "session:10")?.newest, "e97", "seen over the sheet")
        let sheet = try XCTUnwrap(window.rootViewController?.presentedViewController?.sheetPresentationController)
        // As a finger does it: UIKit tells its delegate, and SwiftUI the sheet's detent.
        sheet.selectedDetentIdentifier = .large
        sheet.delegate?.sheetPresentationControllerDidChangeSelectedDetentIdentifier?(sheet)
        await settle()
        try await chat.publish(1...100, hasAgent: true)
        await settle()
        clock.advance(5)
        XCTAssertEqual(store.record(for: "session:10")?.newest, "e97", "nobody saw the new rows")
    }

    /// Correct… under a Watchman decision opens on the tab's host (iPhone Duo spec §7, `TabSheet.watchmanCorrection`):
    /// at its medium height what comes is seen; pulled up it covers the chat, as it did on the chat's own screen
    /// (Task 6 review I2). The real Correct… button opens it.
    func testTheCorrectSheetCoversTheChatOnlyAtItsFullHeight() async throws {
        HostedStack.setAccessibilityAutomation(true)
        defer { HostedStack.setAccessibilityAutomation(false) }
        recorder = RecordingChatSender()
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        center.readingPlaces = store
        let session = try await openedWatchman(center, Self.record(branches: true, messages: Array(Self.messages[100..<195])))
        let env = try AppEnvironment(backend: .inMemoryDemo, defaults: makeDefaults())
        let decision = WatchmanSession.Decision(itemID: 12, messageID: 195, sessionID: 10, question: "Keep the v1 reader?", choice: "Keep it")
        let feedback = WatchmanFeedbackModel(link: .init(send: { _, _, _, _ in }, dismiss: { _ in }, sendError: { _ in "" },
                                                         undelivered: { "" }))
        let inbox = InboxInputs(capability: "on", hubName: "Acme Mac", grants: .all, now: ChatFixture.now)
        let pane = TuneChatPane(
            session: session, chats: center, inbox: InboxCenter(transport: FakeInboxHub().transport),
            shot: InboxTuneShot(gate: Self.inputs(), inbox: inbox),
            messageFrame: { message, body in
                message.id == 195 ? AnyView(VStack { body; WatchmanJudgeRow(decision: decision, feedback: feedback) }) : nil
            },
            header: { EmptyView() }
        )
            .tabSheetHost(env.navigation.tab)
        let (window, _) = try await openScreen(pane, env: env, rows: Self.names(101...195))
        clock.advance(5)
        try await turnUntil("Correct… takes the tap") { WorkbenchHostedDemo.activate(WatchmanPhoneText.correct) }
        try await turnUntil("the sheet is up") { window.rootViewController?.presentedViewController?.view.window != nil }
        await settle()
        publish(center, Self.record(branches: true, messages: Array(Self.messages[100..<197])))
        await settle()
        clock.advance(5)
        XCTAssertEqual(store.record(for: "chat:9")?.newest, "m197", "seen over the sheet")
        let sheet = try XCTUnwrap(window.rootViewController?.presentedViewController?.sheetPresentationController)
        sheet.selectedDetentIdentifier = .large
        sheet.delegate?.sheetPresentationControllerDidChangeSelectedDetentIdentifier?(sheet)
        await settle()
        publish(center, Self.record(branches: true, messages: Array(Self.messages[100..<200])))
        await settle()
        clock.advance(5)
        XCTAssertEqual(store.record(for: "chat:9")?.newest, "m197", "nobody saw the new rows")
    }

    // MARK: - Tune and Watchman

    private func pane(_ session: InboxTuneSession, _ center: ChatsCenter, _ gate: ChatsGateInputs) -> some View {
        let inbox = InboxInputs(capability: "on", hubName: "Acme Mac", grants: .all, now: ChatFixture.now)
        return TuneChatPane(session: session, chats: center, inbox: InboxCenter(transport: FakeInboxHub().transport),
                            shot: InboxTuneShot(gate: gate, inbox: inbox))
    }

    /// Either chat on chat 9 over its own pane, its places in `store`.
    private func openTune(
        isWatchman: Bool, _ messages: ArraySlice<ChatFeed.Message>
    ) async throws -> (session: InboxTuneSession, center: ChatsCenter, window: UIWindow) {
        recorder = RecordingChatSender()
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        center.readingPlaces = store
        let record = Self.record(branches: isWatchman, messages: Array(messages))
        let session = isWatchman ? try await openedWatchman(center, record) : try await openedTune(center, record)
        let (window, _) = try await openScreen(
            pane(session, center, isWatchman ? Self.inputs() : Self.tuneInputs), rows: messages.map { "m\($0.id)" })
        return (session, center, window)
    }

    func testTuneAndWatchmanHaveTheirPlaces() async throws {
        for isWatchman in [false, true] {
            let names = Self.names(101...200)
            _ = try await openTune(isWatchman: isWatchman, Self.messages[100..<200])
            try await scrollUp(900)
            clock.advance(5)
            let seen = try top(names)
            XCTAssertEqual(store.record(for: "chat:9")?.item, seen.item, "Watchman \(isWatchman)")
            _ = try await openTune(isWatchman: isWatchman, Self.messages[100..<200])
            try assertTop(names, is: seen.item, seen.hidden, "Watchman \(isWatchman)")
        }
    }

    func testTypingInTuneAndWatchmanStopsALateMove() async throws {
        for isWatchman in [false, true] {
            keep("m150", hidden: 20, newest: "m195", for: "chat:9")
            let names = Self.names(101...200)
            let (session, center, window) = try await openTune(isWatchman: isWatchman, Self.messages[100..<195])
            try assertTop(names, is: "m150", 20, "Watchman \(isWatchman)")
            try await type("a", in: window)
            XCTAssertEqual(session.composer.edits, 1)
            let before = try top(names)
            publish(center, Self.record(branches: isWatchman, messages: Array(Self.messages[100..<200])))
            await settle()
            XCTAssertEqual(session.conversation.messages.count, 100)
            try assertTop(names, is: before.item, before.hidden, "Watchman \(isWatchman)")
        }
    }

    func testATunePlaceOlderThanItsRecordOpensAtTheEnd() async throws {
        keep("m20", newest: "m195", for: "chat:9")
        _ = try await openTune(isWatchman: false, Self.messages[100..<200])
        XCTAssertEqual(try XCTUnwrap(feed.offset), 0, accuracy: 1)
        XCTAssertFalse(recorder.sent.contains { $0.kind == .chatPage })
        clock.advance(5)
        XCTAssertEqual(store.record(for: "chat:9")?.newest, "m200", "the end is the reader's place now")
    }

    // MARK: - A session's chat

    private static let entryNames = (1...100).map { "e\($0)" }

    private static func entries(_ ids: ClosedRange<Int>) -> [SessionChat.Entry] {
        ids.map { id in
            SessionChat.Entry(id: "e\(id)", kind: id.isMultiple(of: 2) ? .owner : .agent, text: text(id))
        }
    }

    fileprivate static func text(_ id: Int) -> String {
        (1...(id.isMultiple(of: 3) ? 12 : 2)).map { "Line \($0) of \(id)." }.joined(separator: "\n\n")
    }

    private struct Session: View {
        let entries: [SessionChat.Entry]
        let place: ChatReadingPlace
        var onPlaceReached: () -> Void = {}

        var body: some View {
            BubbleFeed(readingPlace: place, isInSight: true, reader: .none,
                       rows: entries.map { BubbleFeedRow(name: $0.id, writtenAt: $0.at) }, onPlaceReached: onPlaceReached) {
                WorkchatEntryRow.feedItems(entries) {}
            }
        }
    }

    func testAWorkchatOpensAtItsPlace() async throws {
        keep("e42", hidden: 40, newest: "e99", for: "session:5")
        var reached = 0
        let place = ChatReadingPlace(key: "session:5", store: store)
        try await openScreen(Session(entries: Self.entries(1...100), place: place) { reached += 1 }, rows: Self.entryNames)
        try assertTop(Self.entryNames, is: "e42", 40)
        XCTAssertEqual(reached, 1, "the open is measured here: its newest row may never show")
    }

    func testASessionPlaceOutsideItsThreeHundredEntriesOpensAtTheEnd() async throws {
        keep("e7", hidden: 40, newest: "e299", for: "session:5")
        try await openScreen(Session(entries: Self.entries(101...400), place: ChatReadingPlace(key: "session:5", store: store)),
                             rows: (101...400).map { "e\($0)" })
        XCTAssertEqual(feed.screensAway("e400"), 0)
        XCTAssertEqual(try XCTUnwrap(feed.offset), 0, accuracy: 1)
    }

    /// The demo's session 10 over its own replica.
    private struct Workchat {
        /// The live line's word on the main agent's turn; an older tower sends none.
        enum Turn { case unknown, active, over }

        let demo: DemoReplica
        let root: AppRoot

        @MainActor
        func publish(
            _ ids: Range<Int>,
            isPartial: Bool = false,
            agent: String? = nil,
            hasAgent: Bool = false,
            newestText: String = "",
            turn: Turn = .unknown
        ) async throws {
            let now = Date()
            var entries: [[String: Any]] = ids.map { id in
                ["id": "e\(id)", "kind": id.isMultiple(of: 2) ? "owner" : "agent", "at": 1_000, "text": ChatReadingPlacePhoneTests.text(id)]
            }
            if let last = entries.indices.last, !newestText.isEmpty { entries[last]["text"] = newestText }
            if hasAgent {
                entries.insert(["id": "s1", "kind": "subagent", "at": 1_000, "text": "", "subagent": [
                    "agent_id": "demo-2", "tool_use_id": "toolu_demo2", "type": "Explore", "description": "Find callers", "status": "running"
                ]], at: 0)
            }
            var json: [String: Any] = ["session_id": 10, "live": true, "entries_more": isPartial ? ids.lowerBound - 1 : 0, "entries": entries]
            if isPartial { json["partial"] = true }
            if let agent { json["agent_id"] = agent }
            if turn != .unknown { json["activity"] = ["turn_active": turn == .active] }
            let payload = try JSONSerialization.data(withJSONObject: json, options: [.sortedKeys])
            let id = agent.map { "10-\($0)" } ?? "10"
            try await demo.hub.save([CloudRecordFactory.record(
                for: SliceRecord(kind: .sessionChat, id: id, modifiedAt: now, payload: payload))])
            try await demo.sync()
        }

        @MainActor
        func publish(
            _ ids: ClosedRange<Int>,
            isPartial: Bool = false,
            agent: String? = nil,
            hasAgent: Bool = false,
            newestText: String = "",
            turn: Turn = .unknown
        ) async throws {
            try await publish(Range(ids), isPartial: isPartial, agent: agent, hasAgent: hasAgent, newestText: newestText, turn: turn)
        }

        /// The workbench of `demo`, which a test writes to; the root's own is the demo's as it is.
        @MainActor
        func replica() -> WorkbenchReplicaModel {
            let replica = WorkbenchReplicaModel()
            replica.start(store: demo.store)
            return replica
        }

        /// The tower's word on the session: `state` is its `state_kind`, `glyph` its `state_glyph`.
        @MainActor
        func publish(state: String, glyph: String = "") async throws {
            try await demo.hub.save([DemoSeed.record(
                kind: .terminalSession, id: 10,
                json: DemoSeed.JSON.session(10, workbench: 1, ["state_kind": state, "state_glyph": glyph]), modifiedAt: Date())])
            try await demo.sync()
        }

        @MainActor
        func view(_ store: ChatReadingPlaceStore, replica: WorkbenchReplicaModel? = nil) -> WorkchatView {
            WorkchatView(replica: replica ?? root.env.workbenchReplica, sessionID: 10, store: demo.store,
                         requester: root.env.chatRequests, recordConfirm: { _, _ in }, readingPlaces: store)
        }
    }

    private func workchat() async throws -> Workchat {
        let root = try await WorkbenchHostedDemo.root(self)
        await root.env.deviceSettings.setTypingRequested(true)
        return Workchat(demo: try await DemoReplica.make(self, now: Date()), root: root)
    }

    func testTypingStopsALateMoveInAWorkchat() async throws {
        let chat = try await workchat()
        try await chat.publish(1...95)
        keep("e42", hidden: 40, newest: "e95", for: "session:10")
        let (window, _) = try await openScreen(chat.view(store), env: chat.root.env, rows: Self.entryNames)
        try assertTop(Self.entryNames, is: "e42", 40)
        try await type("a", in: window)
        let before = try top(Self.entryNames)
        try await chat.publish(1...100)
        await settle()
        try assertTop(Self.entryNames, is: before.item, before.hidden)
    }

    /// The kept copy opens at the place; the tail joined under it, then the whole chat, leave the reader there.
    func testTheJoinedCopyThenTheFullChatKeepThePlace() async throws {
        let chat = try await workchat()
        try await chat.publish(1...95)
        try await chat.demo.deleteChat("session_chat-10")
        keep("e42", hidden: 40, newest: "e95", for: "session:10")
        _ = try await openScreen(chat.view(store), env: chat.root.env, rows: Self.entryNames)
        try assertTop(Self.entryNames, is: "e42", 40, "the kept copy")
        let content = try XCTUnwrap(feed.scroll).contentSize.height

        try await chat.publish(61...100, isPartial: true)
        await settle()
        // The end is too far from the place to be laid out; its five new rows add to the height.
        XCTAssertGreaterThan(try XCTUnwrap(feed.scroll).contentSize.height, content + 100, "the tail shows at once")
        try assertTop(Self.entryNames, is: "e42", 40, "the tail is joined under the kept entries")

        try await chat.publish(1...100)
        await settle()
        try assertTop(Self.entryNames, is: "e42", 40, "the whole chat")
    }

    /// Both chat screens over a joined view: a borrowed running subagent is listed, not counted, until the whole chat.
    func testTheAgentsButtonCountsNoBorrowedMarker() async throws {
        HostedStack.setAccessibilityAutomation(true)
        defer { HostedStack.setAccessibilityAutomation(false) }
        for agent in [nil, "demo-2"] {
            let chat = try await workchat()
            let env = chat.root.env
            try await chat.publish(1...8, agent: agent, hasAgent: true)
            try await chat.demo.deleteChat("session_chat-10" + (agent.map { "-\($0)" } ?? ""))
            let screen = agent.map { id in
                AnyView(SessionChatView(
                    replica: env.workbenchReplica, route: SessionChatRoute(sessionID: 10, agentID: id, toolUseID: "toolu_demo2"),
                    store: chat.demo.store, requester: env.chatRequests) { _, _ in })
            } ?? AnyView(chat.view(store))
            let (window, _) = try await openScreen(screen, env: env, rows: Self.entryNames)
            func values() -> [String] { HostedStack.accessibilityValues(in: window, labelled: WorkchatAgentsText.title) }
            func isShown(_ text: String) -> Bool { HostedStack.accessibilityLabels(in: window).contains { $0.contains(text) } }

            try await chat.publish(6...9, isPartial: true, agent: agent, newestText: "The tail is here.")
            try await turnUntil("the tail shows") { isShown("The tail is here.") }
            XCTAssertFalse(isShown("as of "), "joined: the end is fresh")
            // The kept copy listed it too: the button is read at rest, so a count that comes late is seen.
            await settle()
            XCTAssertEqual(Set(values()), [WorkchatAgentsText.badgeValue(.listed)], agent ?? "the session's chat")

            try await chat.publish(1...9, agent: agent, hasAgent: true, newestText: "The whole chat is here.")
            try await turnUntil("the whole chat shows") { isShown("The whole chat is here.") }
            // The button can still carry its earlier value when the text is already shown.
            try await turnUntil("\(agent ?? "the session's chat"): counted, not \(values())") {
                Set(values()) == [WorkchatAgentsText.badgeValue(.working(1))]
            }
        }
    }

    /// A cold open's tail comes first, then the whole chat, which holds the place.
    func testAPlaceBeforeAWorkchatsTailWaitsForTheWholeChatUnlessTheReaderTypes() async throws {
        for isTyping in [false, true] {
            let chat = try await workchat()
            try await chat.publish(61...100, isPartial: true)
            keep("e25", hidden: 40, newest: "e100", for: "session:10")
            let (window, _) = try await openScreen(chat.view(store), env: chat.root.env, rows: Self.entryNames)
            if isTyping { try await type("a", in: window) }
            let before = try top(Self.entryNames)
            try await chat.publish(1...100)
            await settle()
            if isTyping {
                try assertTop(Self.entryNames, is: before.item, before.hidden, "a letter was typed")
            } else {
                try assertTop(Self.entryNames, is: "e25", 40)
            }
        }
    }

    /// The open is measured where the chat opens: the end shown while the place is on its way is not that yet.
    func testAWorkchatOnItsWayToAPlaceIsMeasuredOnceItIsThere() async throws {
        let chat = try await workchat()
        let timings = chat.root.env.chatRequests.timings
        try await chat.publish(61...100, isPartial: true)
        keep("e25", hidden: 40, newest: "e100", for: "session:10")
        _ = try await openScreen(chat.view(store), env: chat.root.env, rows: Self.entryNames)
        await settle()
        XCTAssertEqual(feed.screensAway("e100"), 0)
        XCTAssertNil(timings.last, "the place is still to come")
        try await chat.publish(1...100)
        await settle()
        try assertTop(Self.entryNames, is: "e25", 40)
        XCTAssertNotNil(try XCTUnwrap(timings.last).firstFrameMs)
    }

    /// The place does not come, or the reader acts first: the end is where the chat opened.
    func testAWorkchatThatStaysAtItsEndIsMeasuredThere() async throws {
        for isTyping in [false, true] {
            let chat = try await workchat()
            let timings = chat.root.env.chatRequests.timings
            try await chat.publish(61...100, isPartial: true)
            keep("e25", hidden: 40, newest: "e100", for: "session:10")
            let (window, _) = try await openScreen(chat.view(store), env: chat.root.env, rows: Self.entryNames)
            await settle()
            XCTAssertNil(timings.last, "the place is still to come")
            if isTyping {
                try await type("a", in: window)
            } else {
                try await chat.publish(61...100)
                await settle()
            }
            XCTAssertEqual(feed.screensAway("e100"), 0)
            let timing = try XCTUnwrap(timings.last, "typing: \(isTyping)")
            XCTAssertNotNil(timing.firstFrameMs)
            XCTAssertNil(timing.abandonedMs)
            window.rootViewController = nil
            await settle()
            XCTAssertEqual(timings.last, timing, "once")
        }
    }

    /// The whole chat does not come at all: the end drawn for the tail is where the chat opened, once the 3 s are over
    /// (#3463), with no change of the feed to tell it.
    func testAWorkchatWhoseWholeChatStallsIsMeasuredAtTheThreeSeconds() async throws {
        let chat = try await workchat()
        let timings = chat.root.env.chatRequests.timings
        try await chat.publish(61...100, isPartial: true)
        keep("e25", hidden: 40, newest: "e100", for: "session:10")
        _ = try await openScreen(chat.view(store), env: chat.root.env, rows: Self.entryNames)
        await settle()
        clock.advance(2.8)
        await settle()
        XCTAssertNil(timings.last, "the place may still come")
        clock.advance(0.3)
        await settle()
        XCTAssertEqual(feed.screensAway("e100"), 0)
        XCTAssertNotNil(try XCTUnwrap(timings.last, "measured at the 3 s").firstFrameMs)
    }

    /// The letter comes before the first rows, so the feed opens where they are and stays.
    func testALetterBeforeAWorkchatsFirstRowsLeavesThemInPlace() async throws {
        for isTyping in [false, true] {
            let chat = try await workchat()
            try await chat.publish(1..<1)
            keep("e25", hidden: 40, newest: "e100", for: "session:10")
            let record = store.record(for: "session:10")
            let (window, _) = try await openScreen(chat.view(store), env: chat.root.env, rows: [])
            if isTyping { try await type("a", in: window) }
            try await chat.publish(61...100, isPartial: true)
            try await findFeed(in: window, rows: Self.entryNames)
            await settle()
            let before = try top(Self.entryNames)
            try await chat.publish(1...100)
            await settle()
            guard isTyping else {
                try assertTop(Self.entryNames, is: "e25", 40)
                window.rootViewController = nil
                await settle()
                continue
            }
            try assertTop(Self.entryNames, is: before.item, before.hidden, "a letter was typed")
            clock.advance(5)
            XCTAssertEqual(store.record(for: "session:10"), record, "the place was not reached")
        }
    }

    /// The agent's newest line grows under its id while it works, so its end is not the reader's until the turn is over.
    func testALineThatGrewWhileTheReaderWasAwayIsBelowThePlace() async throws {
        let chat = try await workchat()
        try await chat.publish(1...99)
        for (state, isAtEnd) in [("finished", true), ("working", false)] {
            // A place that is gone: the chat opens at its end, and what is kept there is new.
            keep("e900", hidden: 0, newest: "e900", for: "session:10")
            try await chat.publish(state: state)
            let replica = chat.replica()
            try await turnUntil("the session") { replica.snapshot.session(10)?.stateKind.rawValue == state }
            let (window, _) = try await openScreen(chat.view(store, replica: replica), env: chat.root.env, rows: Self.entryNames)
            clock.advance(5)
            XCTAssertEqual(store.record(for: "session:10")?.newest, "e99", state)
            XCTAssertEqual(store.record(for: "session:10")?.atEnd, isAtEnd, state)
            window.rootViewController = nil
            await settle()
        }
        let kept = try XCTUnwrap(store.record(for: "session:10"))
        try await chat.publish(1...99, newestText: (1...60).map { "Line \($0)." }.joined(separator: "\n\n"))
        try await openScreen(chat.view(store), env: chat.root.env, rows: Self.entryNames)
        try assertTop(Self.entryNames, is: kept.item, kept.hidden)
        XCTAssertGreaterThan(try XCTUnwrap(feed.offset), 300, "the line's new text is below")
    }

    /// The tower says Working for background shells and agents too: the turn is over, so nothing grows.
    func testBackgroundWorkAfterTheTurnLeavesTheReaderAtTheEnd() async throws {
        let chat = try await workchat()
        try await chat.publish(1...99, turn: .over)
        try await chat.publish(state: "working", glyph: "hourglass")
        let replica = chat.replica()
        try await turnUntil("the session") { replica.snapshot.session(10)?.stateGlyph == "hourglass" }
        keep("e900", hidden: 0, newest: "e900", for: "session:10")
        let (window, _) = try await openScreen(chat.view(store, replica: replica), env: chat.root.env, rows: Self.entryNames)
        clock.advance(5)
        let kept = try XCTUnwrap(store.record(for: "session:10"))
        XCTAssertEqual(kept.newest, "e99")
        XCTAssertTrue(kept.atEnd, "only background work runs")
        window.rootViewController = nil
        await settle()

        try await chat.publish(1...100, turn: .over)
        try await openScreen(chat.view(store, replica: replica), env: chat.root.env, rows: Self.entryNames)
        try assertTop(Self.entryNames, is: kept.item, kept.hidden, "the new entry is below what was read")
        XCTAssertGreaterThan(try XCTUnwrap(feed.offset), 1)
    }

    /// The reader stays at the end while the turn runs and after it: its text is then all there, and read.
    func testATurnThatEndsBeforeTheReaderMakesTheEndTheirs() async throws {
        // The session finishes, or a background shell the turn started runs on.
        for hasShell in [false, true] {
            let chat = try await workchat()
            try await chat.publish(1...99, turn: .active)
            try await chat.publish(state: "working")
            let replica = chat.replica()
            try await turnUntil("the session") { replica.snapshot.session(10)?.stateKind == .working }
            keep("e900", hidden: 0, newest: "e900", for: "session:10")
            let (window, _) = try await openScreen(chat.view(store, replica: replica), env: chat.root.env, rows: Self.entryNames)
            clock.advance(5)
            XCTAssertEqual(store.record(for: "session:10")?.newest, "e99")
            XCTAssertEqual(store.record(for: "session:10")?.atEnd, false, "the turn runs")
            if !hasShell { try await chat.publish(state: "finished") }
            try await chat.publish(1...99, turn: .over)
            await settle()
            clock.advance(5)
            XCTAssertEqual(store.record(for: "session:10")?.atEnd, true, "the turn is over, shell \(hasShell)")
            window.rootViewController = nil
            await settle()
        }
    }

    /// The cards of open asks fill the view, and the newest entry is not laid out.
    func testAReaderAmongTheCardsUnderAWorkchatIsAtItsNewestEntrysEnd() async throws {
        let asks = (901...930).map(Int64.init)
        let chat = try await workchat()
        try await chat.publish(1...100)
        try await chat.demo.hub.save(asks.map { id in
            try DemoSeed.record(kind: .ownerAsk, id: id, json: DemoSeed.JSON.ask(id, workbench: 1, ["session_id": 10]), modifiedAt: Date())
        })
        try await chat.demo.sync()
        let replica = chat.replica()
        try await turnUntil("the asks") { replica.snapshot.asks.count >= asks.count }
        keep("e900", hidden: 0, newest: "e900", for: "session:10")
        var (window, _) = try await openScreen(chat.view(store, replica: replica), env: chat.root.env, rows: [])
        XCTAssertEqual(try XCTUnwrap(feed.offset), 0, accuracy: 1, "its place is gone, so it opens at the end")
        clock.advance(5)
        try assertAtNewestEntrysEnd()
        window.rootViewController = nil

        (window, _) = try await openScreen(chat.view(store, replica: replica), env: chat.root.env, rows: [])
        let inView = asks.filter { feed.screensAway("ask-\(WaitingCardModel.Destination.ask($0))") == 0 }
        XCTAssertFalse(inView.isEmpty, "the cards are in view")
        XCTAssertGreaterThan(try XCTUnwrap(feed.offset), 300, "from the first one on, not the last")
        XCTAssertEqual(feed.screensAway("e100").map { $0 < 0.1 }, true, "the entry is right above the view")
        window.rootViewController = nil

        try await chat.demo.hub.save(asks.map { id in
            try DemoSeed.record(kind: .ownerAsk, id: id, json: DemoSeed.JSON.ask(id, workbench: 1, [
                "session_id": 10, "status": "answered"
            ]), modifiedAt: Date())
        })
        try await chat.demo.sync()
        try await turnUntil("no asks") { !replica.snapshot.asks.contains { asks.contains($0.id) && $0.status == .open } }
        try await openScreen(chat.view(store, replica: replica), env: chat.root.env, rows: [])
        XCTAssertEqual(try XCTUnwrap(feed.offset), 0, accuracy: 1, "the cards are gone, and the entry's end is the chat's")
    }

    /// A line on its way that is taller than the view, over the real outbox.
    func testAReaderInALongOwnLineIsAtTheNewestEntrysEnd() async throws {
        let chat = try await workchat()
        try await chat.publish(1...100)
        let line = String(repeating: "Check the export of settings again. ", count: 110)
        let sent = try await chat.root.env.sessionInputs.send(sessionID: 10, text: line)
        XCTAssertTrue(sent)
        keep("e900", hidden: 0, newest: "e900", for: "session:10")
        try await openScreen(chat.view(store), env: chat.root.env, rows: [])
        XCTAssertEqual(try XCTUnwrap(feed.offset), 0, accuracy: 1, "its place is gone, so it opens at the end")
        clock.advance(5)
        try assertAtNewestEntrysEnd()
    }

    private func assertAtNewestEntrysEnd(line: UInt = #line) throws {
        XCTAssertNil(feed.screensAway("e100"), "the bench: the entry is not laid out", line: line)
        let kept = try XCTUnwrap(store.record(for: "session:10"), line: line)
        XCTAssertEqual(kept.item, "e100", line: line)
        XCTAssertEqual(kept.hidden, BottomUpPlace.wholeRow, line: line)
        XCTAssertEqual(kept.newest, "e100", line: line)
    }

    func testAnOwnSendInAWorkchatGoesToTheEnd() async throws {
        HostedStack.setAccessibilityAutomation(true)
        defer { HostedStack.setAccessibilityAutomation(false) }
        let chat = try await workchat()
        try await chat.publish(1...100)
        let (window, _) = try await openScreen(chat.view(store), env: chat.root.env, rows: Self.entryNames)
        try await scrollUp(600)
        try await type("What is next?", in: window)
        XCTAssertTrue(WorkbenchHostedDemo.activate("Send"))
        try await turnUntil("the message has its bubble at the end") {
            HostedStack.accessibilityLabels(in: window).contains { $0.contains("What is next?") } && (self.feed.offset ?? 1) < 1
        }
    }

    func testASubagentReportLeavesItsSessionsPlaceAlone() async throws {
        let chat = try await workchat()
        try await chat.publish(1...100, agent: "demo-2")
        let env = chat.root.env
        let places = try XCTUnwrap(env.chats.readingPlaces)
        places.keep(ChatReadingPlaceRecord(item: "e42", hidden: 40, newest: "e100", atEnd: false, savedAt: clock.date), for: "session:10")
        let kept = places.record(for: "session:10")
        let route = SessionChatRoute(sessionID: 10, agentID: "demo-2", toolUseID: "toolu_demo2")
        let (window, _) = try await openScreen(
            SessionChatView(
                replica: env.workbenchReplica, route: route, store: chat.demo.store, requester: env.chatRequests
            ) { _, _ in },
            env: env, rows: Self.entryNames)
        XCTAssertEqual(try XCTUnwrap(feed.offset), 0, accuracy: 1, "a report opens at its end")
        try await scrollUp(600)
        clock.advance(5)
        window.rootViewController = nil
        await settle()
        XCTAssertEqual(places.record(for: "session:10"), kept)
    }

    /// #3459: a cold open's tail comes before the chat's activity. Until the phone knows the turn is over, the newest
    /// entry may still grow, and the place keeps no end over it.
    func testNoEndIsKeptOverAnEntryThatMayGrow() {
        func chat(live: Bool = true, _ activity: SessionChat.Activity?) -> SessionChat {
            SessionChat(sessionID: 10, live: live, partial: activity == nil, entries: [], activity: activity)
        }
        XCTAssertTrue(WorkchatView.newestMayGrow(agentWorks: false, chat: chat(nil)), "the tail: no activity yet")
        XCTAssertTrue(WorkchatView.newestMayGrow(agentWorks: false, chat: chat(.init(turnActive: true))),
                      "the chat's turn runs, the hook state lags")
        XCTAssertFalse(WorkchatView.newestMayGrow(agentWorks: false, chat: chat(.init(turnActive: false))))
        XCTAssertTrue(WorkchatView.newestMayGrow(agentWorks: true, chat: chat(.init(turnActive: false))))
        XCTAssertFalse(WorkchatView.newestMayGrow(agentWorks: false, chat: chat(live: false, nil)), "a finished session")
        XCTAssertFalse(WorkchatView.newestMayGrow(agentWorks: false, chat: nil))
        XCTAssertFalse(WorkchatView.newestMayGrow(agentWorks: false, chat: SessionChat(sessionID: 10, live: true, entries: [])),
                       "a whole chat with no activity (an older Mac): the hook state says")
    }
}
