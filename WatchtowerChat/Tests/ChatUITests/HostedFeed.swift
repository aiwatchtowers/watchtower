#if os(macOS)
import AppKit
import ChatWire
import SwiftUI
import XCTest
@testable import ChatUI

/// A feed hosted in a window that is never shown, its messages' tops marked: what the tests of the reader's place share.
/// Async tests host and settle with the yielding variants (`hostYielding`, `settleYielding`).
@MainActor
class HostedFeedTestCase: XCTestCase {
    @Observable final class Source {
        var messages: [ChatFeed.Message] = []
        var footer: [Line]?
        var headerLines: [Line]?
        var focus: Int64?
        var conversation: Int64 = 1
        var live: Int64?
        var hasEarlier = false
        var provisional: ChatFeedProvisional?
        var isTurnRunning = false
        var isTurnKnown = true
        var ownSends = 0
        var jumpToEnd = 0
        /// Told when the feed starts or stops following.
        @ObservationIgnored var onFollowing: (Bool) -> Void = { _ in }
        @ObservationIgnored var onFocusApplied: () -> Void = {}
        @ObservationIgnored var onFocusAbandoned: () -> Void = {}
        @ObservationIgnored var onReadHold: (Bool) -> Void = { _ in }
        var readingPlace: ChatReadingPlace?
        var isInSight = true
        var focusIsPager = false
        var hasOrderedIDs = true
        var liveReplyName: String?
        var edits = 0
        /// Told each time a view reads `edits`.
        @ObservationIgnored var onEditsRead: () -> Void = {}
        @ObservationIgnored var clock: ChatPlaceClock?
    }

    struct Line: Identifiable {
        let id: String
        var height: CGFloat = 30
    }

    /// Frames in the window, y down.
    final class Frames {
        /// Every set of frames of the test, for `settle` to tell when nothing moves. Main thread only, as are the tests.
        nonisolated(unsafe) static var all: [Frames] = []
        init() { Self.all.append(self) }
        var byID: [String: CGRect] = [:]
        /// The view each frame is from: a row that moves is drawn anew before the old view goes.
        var owners: [String: UUID] = [:]
        /// How many times each row was built from scratch: a rebuilt row has lost its state.
        var built: [String: Int] = [:]
    }

    /// Counts in `built` once for the life of its state.
    struct Built: View {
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

    struct Marked<Content: View>: View {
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

    /// Marks each message's top in `frames`.
    static func marks(_ frames: Frames) -> (ChatFeed.Message) -> AnyView? {
        { message in
            AnyView(Marked(id: "m\(message.id)", frames: frames) { Built(id: "m\(message.id)", frames: frames) })
        }
    }

    /// What the host's context says of following.
    enum Follow {
        /// The main chat and Workchat: a short chat stands at the bottom.
        case anchored
        /// An embedded chat: a short chat stands at the top.
        case embedded
        /// Nothing: the feed takes the main chat's way.
        case none
    }

    struct Feed: View {
        let source: Source
        let follow: Follow
        let frames: Frames

        func lines(_ lines: [Line]) -> AnyView {
            AnyView(ForEach(lines) { line in
                Marked(id: line.id, frames: frames) { Color.red.frame(height: line.height) }
            })
        }

        var body: some View {
            var context = ChatFeedContext()
            context.conversationID = source.conversation
            if follow != .none {
                var following = ChatFeedFollow(conversationID: source.conversation)
                following.anchorsBottom = follow == .anchored
                following.liveMessageID = source.live
                following.onFollowingChange = { [source] in source.onFollowing($0) }
                following.focusIsPager = source.focusIsPager
                following.hasOrderedIDs = source.hasOrderedIDs
                context.follow = following
            }
            if let footer = source.footer { context.footer = lines(footer) }
            if let header = source.headerLines { context.header = lines(header) }
            context.focusMessageID = source.focus
            context.onFocusApplied = { [source] in source.onFocusApplied() }
            context.onFocusAbandoned = { [source] in source.onFocusAbandoned() }
            context.onReadHold = { [source] in source.onReadHold($0) }
            context.readingPlace = source.readingPlace
            context.isInSight = source.isInSight
            context.liveReplyName = source.liveReplyName
            context.jumpToEnd = source.jumpToEnd
            context.hasEarlier = source.hasEarlier
            context.provisional = source.provisional
            context.isTurnRunning = source.isTurnRunning
            context.isTurnKnown = source.isTurnKnown
            context.messageHeader = HostedFeedTestCase.marks(frames)
            return ChatFeedView(messages: source.messages, context: context,
                                reader: ChatReaderSignals(ownSends: source.ownSends) {
                                    source.onEditsRead()
                                    return source.edits
                                })
                .environment(\.chatPlaceClock, source.clock)
        }
    }

    struct Hosted {
        let source: Source
        let frames: Frames
        let window: NSWindow
        let scroll: NSScrollView
        var fromEnd: CGFloat { scroll.contentView.bounds.origin.y }
        func top(_ id: String) -> CGFloat? { frames.byID[id]?.minY }
    }

    var windows: [NSWindow] = []
    override func tearDown() {
        windows.forEach { $0.close() }
        windows = []
        Frames.all = []
        super.tearDown()
    }

    func open(
        _ follow: Follow = .anchored, messages: [ChatFeed.Message], footer: [Line]? = nil, header: [Line]? = nil
    ) throws -> Hosted {
        let source = Source(), frames = Frames()
        source.messages = messages
        source.footer = footer
        source.headerLines = header
        return try host(Feed(source: source, follow: follow, frames: frames), source: source, frames: frames)
    }

    /// Hosts any view with a feed whose messages are marked in `frames`.
    func host(_ view: some View, source: Source = Source(), frames: Frames) throws -> Hosted {
        let window = window(showing: view)
        settle()
        return try hosted(in: window, source: source, frames: frames)
    }

    /// `host` for an async test: it settles with `settleYielding`.
    func hostYielding(_ view: some View, source: Source = Source(), frames: Frames) async throws -> Hosted {
        let window = window(showing: view)
        await settleYielding()
        return try hosted(in: window, source: source, frames: frames)
    }

    private func window(showing view: some View) -> NSWindow {
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 800, height: 600), styleMask: [.titled],
                              backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        window.contentView = NSHostingView(rootView: view)
        windows.append(window)
        return window
    }

    private func hosted(in window: NSWindow, source: Source, frames: Frames) throws -> Hosted {
        let scroll = try XCTUnwrap(window.contentView.flatMap(Self.scrollView(in:)))
        return Hosted(source: source, frames: frames, window: window, scroll: scroll)
    }

    static func scrollView(in view: NSView) -> NSScrollView? {
        if let scroll = view as? NSScrollView, scroll.documentView != nil { return scroll }
        return view.subviews.lazy.compactMap(scrollView(in:)).first
    }

    /// Lays the windows out without showing them, until nothing has moved for `stillTurns` turns and no feed has work
    /// due on time alone (`FeedWorkDue`). Such a wait is not sat out: once nothing moves, the feeds' time is moved on
    /// (`FeedClock.skip`), a little a turn, so each thing that comes due is laid out before the next. An animated jump
    /// takes real time, and so does `settleFloor`, which starts again at each skip, as the still turns do: what is not on
    /// the feeds' time (SwiftUI's own updates, the blank check) gets it whole. After `settleWall` and `settleLimit` turns,
    /// both, it gives up and fails the test: the step after it would start on a feed still moving.
    func settle(file: StaticString = #filePath, line: UInt = #line) {
        var settling = Settling(look: stillLook())
        while !settleTurn(&settling, file: file, line: line) {}
    }

    /// `settle` for an async test. Such a test runs as a job of the main queue, so the work a feed queues there
    /// (`asyncAfter`) waits for the test's next await, and a run loop turn inside the test does not run it; this awaits
    /// once a turn so that work runs.
    func settleYielding(file: StaticString = #filePath, line: UInt = #line) async {
        var settling = Settling(look: stillLook())
        while !settleTurn(&settling, file: file, line: line) { await Task.yield() }
    }

    private struct Settling {
        let start = ContinuousClock.now
        var turns = 0
        var look: [[String: CGRect]]
        var still = 0
        /// The start, or the last time the feeds' time was moved on.
        var floorStart = Date()
    }

    /// One turn of `settle`; true once it is done.
    private func settleTurn(_ settling: inout Settling, file: StaticString, line: UInt) -> Bool {
        for window in windows {
            window.contentView?.layoutSubtreeIfNeeded()
            window.displayIfNeeded()
        }
        RunLoop.main.run(until: Date().addingTimeInterval(0.002))
        let now = stillLook()
        settling.still = now == settling.look ? settling.still + 1 : 0
        settling.look = now
        settling.turns += 1
        let isDue = Self.feedHasWorkDue
        let isPastFloor = Date().timeIntervalSince(settling.floorStart) >= Self.settleFloor
        if settling.still >= Self.stillTurns, !isDue, isPastFloor { return true }
        let elapsed = ContinuousClock.now - settling.start
        guard elapsed >= .seconds(Self.settleWall), settling.turns >= Self.settleLimit else {
            #if DEBUG
            if isDue, settling.still >= 3, FeedClock.skip(0.05) {
                settling.still = 0
                settling.floorStart = Date()
            }
            #endif
            return false
        }
        let why = isDue ? "a feed still has work due" : "the feed still moves"
        XCTFail("settle gave up after \(settling.turns) turns: \(why)", file: file, line: line)
        return true
    }

    /// Only a debug build of ChatUI tells (`swift test` builds one).
    private static var feedHasWorkDue: Bool {
        #if DEBUG
        FeedWorkDue.any
        #else
        false
        #endif
    }

    /// More than the three that tell a feed at rest: a margin for SwiftUI's own updates after a change.
    static let stillTurns = 10
    /// Seconds of real time.
    static let settleFloor: TimeInterval = 0.1
    /// Past the longest animated jump, which takes real time however fast the turns go.
    static let settleWall: TimeInterval = 2
    /// The turns a feed gets whatever the clock says: a stalled process spends `settleWall` in a few. The longest settle
    /// seen takes 141, so a settle never hangs on a feed that keeps scheduling work or moving, and no healthy one is
    /// cut short. On a CI runner, which makes under 100 turns in 2 s, this is what ends it.
    static let settleLimit = 1_000

    /// What `settle` watches: every marked row and every scroll view's offset and content.
    private func stillLook() -> [[String: CGRect]] {
        var scrolls: [String: CGRect] = [:]
        func walk(_ view: NSView, _ path: String) {
            if let scroll = view as? NSScrollView {
                scrolls[path + "o"] = scroll.contentView.bounds
                scrolls[path + "c"] = scroll.documentView?.frame ?? .zero
            }
            for (index, sub) in view.subviews.enumerated() { walk(sub, path + ".\(index)") }
        }
        for (index, window) in windows.enumerated() {
            if let view = window.contentView { walk(view, "\(index)") }
        }
        return [scrolls] + Frames.all.map(\.byID)
    }

    /// Lays the windows out until nothing has moved for ten turns, with no clock: a test of many steps would take minutes
    /// on a runner. Not for a feed on its way to its end, which rests by the clock.
    func settleUntilStill(_ hosted: Hosted) {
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

    func scroll(_ hosted: Hosted, up points: CGFloat) {
        let clip = hosted.scroll.contentView
        for _ in 0..<5 {
            clip.scroll(to: NSPoint(x: 0, y: clip.bounds.origin.y + points / 5))
            hosted.scroll.reflectScrolledClipView(clip)
            if points > 0 { settleUntilStill(hosted) } else { settle() }
        }
    }

    /// One scroll event.
    func step(_ hosted: Hosted, up points: CGFloat) {
        let clip = hosted.scroll.contentView
        clip.scroll(to: NSPoint(x: 0, y: max(0, clip.bounds.origin.y + points)))
        hosted.scroll.reflectScrolledClipView(clip)
        for _ in 0..<6 { hosted.window.contentView?.layoutSubtreeIfNeeded(); RunLoop.main.run(until: Date()) }
    }

    /// The rows that start between two heights and are drawn there: see `DrawnRows`.
    func shown(_ hosted: Hosted, from top: CGFloat, to bottom: CGFloat) -> [String: CGRect] {
        guard let view = hosted.window.contentView else { return [:] }
        let drawn = DrawnRows.frames(in: view, of: hosted.scroll)
        let viewTop = hosted.window.frame.height - view.frame.height
        return hosted.frames.byID.filter {
            $0.value.minY > top && $0.value.minY < bottom
                && DrawnRows.draws($0.value, drawn: drawn, viewTop: viewTop, sameWidth: true)
        }
    }

    /// The button as a screen reader finds it, when it is there.
    func jumpButton(in hosted: Hosted) throws -> AnyObject? {
        func find(_ element: AnyObject) -> AnyObject? {
            if element.accessibilityRole?() == .button, element.accessibilityLabel?() == ChatFollowingScroll.jumpLabel {
                return element
            }
            return (element.accessibilityChildren?() ?? []).lazy.compactMap { find($0 as AnyObject) }.first
        }
        return find(try XCTUnwrap(hosted.window.contentView))
    }

    /// SwiftUI builds its accessibility tree only for a screen reader; with one it needs no window on screen.
    func setScreenReader(_ on: Bool) {
        NSApplication.shared.perform(NSSelectorFromString("accessibilitySetValue:forAttribute:"),
                                     with: on as NSNumber, with: "AXEnhancedUserInterface")
    }

    static func messages(_ ids: ClosedRange<Int64>) -> [ChatFeed.Message] {
        ids.map { ChatUIFixtures.message($0, role: $0.isMultiple(of: 2) ? "user" : "assistant", text: "Message \($0)") }
    }

    static func reply(_ id: Int64, lines: Int) -> ChatFeed.Message {
        ChatUIFixtures.message(id, role: "assistant",
                               text: (1...lines).map { "Line \($0) of the reply." }.joined(separator: "\n\n"))
    }
}
#endif
