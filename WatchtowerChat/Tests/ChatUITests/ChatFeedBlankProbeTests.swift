import ChatWire
import SwiftUI
import XCTest
@testable import ChatUI

/// #2543: the probe that logs a chat feed showing none of its content.
final class ChatFeedBlankProbeTests: XCTestCase {
    private let viewport = CGRect(x: 0, y: 100, width: 400, height: 300)

    func testNothingLaidOutIsBlank() {
        XCTAssertTrue(ChatFeedBlankProbe.isBlank(viewport: viewport, items: []))
    }

    func testItemsAboveOrBelowTheViewportAreBlank() {
        let above = CGRect(x: 0, y: -900, width: 400, height: 500)
        let below = CGRect(x: 0, y: 500, width: 400, height: 200)
        XCTAssertTrue(ChatFeedBlankProbe.isBlank(viewport: viewport, items: [above, below]))
    }

    func testASliverOfAnItemIsStillBlank() {
        let sliver = CGRect(x: 0, y: 398, width: 400, height: 200)
        XCTAssertTrue(ChatFeedBlankProbe.isBlank(viewport: viewport, items: [sliver]))
    }

    func testAnItemThatOnlyTouchesASideIsStillBlank() {
        let beside = CGRect(x: 400, y: 100, width: 200, height: 300)
        XCTAssertTrue(ChatFeedBlankProbe.isBlank(viewport: viewport, items: [beside]))
    }

    func testAnItemOnScreenIsNotBlank() {
        let onScreen = CGRect(x: 0, y: 350, width: 400, height: 200)
        XCTAssertFalse(ChatFeedBlankProbe.isBlank(viewport: viewport, items: [onScreen]))
    }

    func testTheEventFollowsWhatChanged() {
        typealias Trigger = ChatFeedBlankProbe.Trigger
        let open = Trigger(conversation: 7, hasMessages: true, activations: 0)
        XCTAssertEqual(ChatFeedBlankProbe.event(from: nil, to: open), .appear)
        XCTAssertEqual(ChatFeedBlankProbe.event(from: Trigger(conversation: 7, hasMessages: false, activations: 0),
                                                to: open), .loaded)
        // A plain feed's key appears with its first messages: still `loaded`, not a switch.
        XCTAssertEqual(ChatFeedBlankProbe.event(from: Trigger(conversation: nil, hasMessages: false, activations: 0),
                                                to: open), .loaded)
        XCTAssertEqual(ChatFeedBlankProbe.event(from: open, to: Trigger(conversation: 8, hasMessages: true,
                                                                        activations: 0)), .switched)
        XCTAssertEqual(ChatFeedBlankProbe.event(from: open, to: Trigger(conversation: 7, hasMessages: true,
                                                                        activations: 1)), .active)
        // A new chat adopting its id while still empty is not a switch.
        XCTAssertEqual(ChatFeedBlankProbe.event(from: Trigger(conversation: nil, hasMessages: false, activations: 0),
                                                to: Trigger(conversation: 9, hasMessages: false, activations: 0)),
                       .loaded)
        // From an empty conversation straight to a populated one.
        XCTAssertEqual(ChatFeedBlankProbe.event(from: Trigger(conversation: 7, hasMessages: false, activations: 0),
                                                to: Trigger(conversation: 8, hasMessages: true, activations: 0)),
                       .switched)
        // A switch to a conversation still loading: its messages arriving are still the switch.
        let emptyB = Trigger(conversation: 8, hasMessages: false, activations: 0)
        XCTAssertEqual(ChatFeedBlankProbe.event(from: open, to: emptyB), .switched)
        XCTAssertEqual(ChatFeedBlankProbe.event(from: emptyB, lastEvent: .switched,
                                                to: Trigger(conversation: 8, hasMessages: true, activations: 0)),
                       .switched)
    }

    /// #2543's repair acts only on a following feed with messages, a usable viewport and nothing on screen.
    func testOnlyABlankFollowingFeedIsRepaired() {
        let onScreen = CGRect(x: 0, y: 200, width: 400, height: 50)
        let below = CGRect(x: 0, y: 900, width: 400, height: 50)
        let pane = viewport
        func repairs(following: Bool = true, count: Int = 10, viewport: CGRect? = nil, items: [CGRect]) -> Bool {
            ChatFollowingScroll.isBlankWhileFollowing(following: following, messageCount: count,
                                                      viewport: viewport ?? pane, items: items)
        }
        XCTAssertTrue(repairs(items: []))
        XCTAssertTrue(repairs(items: [below]))
        XCTAssertFalse(repairs(items: [onScreen]), "rows on screen")
        XCTAssertFalse(repairs(following: false, items: []), "the reader scrolled up: their spot is theirs")
        XCTAssertFalse(repairs(count: 0, items: []), "an empty feed")
        XCTAssertFalse(repairs(viewport: CGRect(x: 0, y: 0, width: 400, height: 30), items: []), "a collapsed pane")
    }

    /// A row flashing on screen during a spell (a lazy stack's passing frames, a jump's own layout) does not refill the
    /// budget: only rows that stay for `settle` end the spell. Either order of the flash and the jumps keeps the cap.
    func testTheJumpBudgetStartsOverOnlyAfterRowsStayOnScreen() {
        let start = ContinuousClock.now
        func at(_ milliseconds: Int) -> ContinuousClock.Instant { start + .milliseconds(milliseconds) }
        var budget = ChatFollowingScroll.BlankRepairBudget(cap: 3, settle: .milliseconds(250))
        func jumps(from milliseconds: Int, flashingAfterFirst flash: Bool) -> Int {
            var made = 0
            var now = milliseconds
            budget.observe(blank: true, at: at(now))
            while budget.canRepair, made < 10 {
                budget.repaired()
                made += 1
                if flash, made == 1 {
                    now += 5
                    budget.observe(blank: false, at: at(now))
                    now += 5
                    budget.observe(blank: true, at: at(now))
                }
                now += 1
                budget.observe(blank: true, at: at(now))
            }
            return made
        }
        XCTAssertEqual(jumps(from: 0, flashingAfterFirst: true), 3, "a flash after a jump is not a new spell")

        // A flash before the first jump, then the spell's jumps.
        budget.observe(blank: false, at: at(100))
        XCTAssertEqual(jumps(from: 110, flashingAfterFirst: false), 0, "the spell's budget is spent")

        // Rows that stay on screen past `settle` end the spell: the next blank gets the whole budget.
        budget.observe(blank: false, at: at(200))
        budget.observe(blank: false, at: at(300))
        XCTAssertEqual(jumps(from: 450, flashingAfterFirst: true), 3, "rows stayed: a new spell")

        // A restart (another conversation, the app back) is a new spell at once.
        budget.restart()
        XCTAssertTrue(budget.canRepair)
        XCTAssertEqual(budget.repairs, 0)
    }

    /// Rebuilds (#2543) are counted past a pane's appear and disappear: only rows that stay on screen past `settle`
    /// or another conversation give them back, so a flash or a lifecycle event can never loop them.
    func testRebuildsComeBackOnlyAfterRowsStayOrAnotherConversation() {
        let start = ContinuousClock.now
        func at(_ milliseconds: Int) -> ContinuousClock.Instant { start + .milliseconds(milliseconds) }
        var budget = ChatFollowingScroll.BlankRepairBudget(cap: 3, settle: .milliseconds(250))
        budget.observe(blank: true, at: at(0))
        for _ in 0..<3 { budget.rebuilt() }
        XCTAssertFalse(budget.canRebuild)
        budget.restart()
        XCTAssertFalse(budget.canRebuild, "an appear restarts the jumps, not the rebuilds")
        budget.observe(blank: false, at: at(10))
        budget.observe(blank: true, at: at(20))
        XCTAssertFalse(budget.canRebuild, "a flash of rows is not rows that stayed")
        budget.observe(blank: false, at: at(30))
        budget.observe(blank: true, at: at(300))
        XCTAssertTrue(budget.canRebuild, "rows stayed past settle")
        for _ in 0..<3 { budget.rebuilt() }
        budget.newConversation()
        XCTAssertTrue(budget.canRebuild)
        XCTAssertTrue(budget.canRepair)

        // The last rebuild worked, rows stayed, then the pane came back blank: the restart keeps that credit.
        for _ in 0..<3 { budget.rebuilt() }
        budget.observe(blank: false, at: at(1000))
        budget.restart(at: at(1300))
        XCTAssertTrue(budget.canRebuild, "rows had stayed past settle before the restart")
        for _ in 0..<3 { budget.rebuilt() }
        budget.observe(blank: false, at: at(2000))
        budget.restart(at: at(2100))
        XCTAssertFalse(budget.canRebuild, "rows showed only briefly before the restart")

        // Clear with no row on screen (a pane collapsed below the checked height) gives nothing back.
        budget.observe(blank: false, rowsShown: false, at: at(3000))
        budget.observe(blank: false, rowsShown: false, at: at(3400))
        budget.observe(blank: true, at: at(3500))
        XCTAssertFalse(budget.canRebuild, "nothing was shown while the pane was collapsed")

        // Rows that stayed, then the pane collapsed: what they stayed still counts.
        budget.observe(blank: false, at: at(4000))
        budget.observe(blank: false, rowsShown: false, at: at(4300))
        budget.observe(blank: true, at: at(4400))
        XCTAssertTrue(budget.canRebuild, "rows had stayed before the pane collapsed")

        // Rows that flashed, then the pane left for a while: the hidden time is not rows on screen.
        for _ in 0..<3 { budget.rebuilt() }
        budget.observe(blank: false, at: at(5000))
        budget.paneHidRows(at: at(5010))
        budget.restart(at: at(6000))
        XCTAssertFalse(budget.canRebuild, "the pane was hidden, not showing rows")
    }

    func testTheLineNamesWhereTheItemsSit() {
        let report = ChatFeedBlankProbe.Report(
            event: .switched, messageCount: 80, follows: true, anchorsBottom: true, compact: false, viewport: viewport,
            items: [CGRect(x: 0, y: -900, width: 400, height: 500), CGRect(x: 0, y: -400, width: 400, height: 300)]
        )
        XCTAssertEqual(report.line, "event=switched blank=true follows=true anchors=true compact=false messages=80 "
            + "items=2 viewport=100…400x400 laidOut=-900…-100")
    }
}

#if os(macOS)
import AppKit

/// The probe wired into a real feed (laid out in a window that is never shown): it checks on open, on a switch, when
/// messages arrive and when the app comes back, and finds what the feed shows.
@MainActor
final class ChatFeedBlankProbeWiringTests: XCTestCase {
    final class Feed: ObservableObject {
        @Published var messages: [ChatFeed.Message] = []
        @Published var conversationID: Int64 = 7
        @Published var footer: String?
        /// Draws every message as a zero-height system row: a populated feed with nothing to see.
        @Published var invisibleRows = false
        /// Draws every message as nothing at all: a populated feed with nothing laid out.
        @Published var emptyRows = false
        /// The feed's width: Workchat narrows while an ask's drawer stands beside it.
        @Published var width: CGFloat = 520
        @Published var footerHeight: CGFloat = 900
    }

    struct Harness: View {
        @ObservedObject var feed: Feed
        let follows: Bool
        var onFollowingChange: ((Bool) -> Void)?
        /// A reflow lasts the whole test unless a test ends it at once (`.zero`): pass counts, not the clock.
        var reflowSettle: Duration = .seconds(3600)
        let sink: (ChatFeedBlankProbe.Report) -> Void

        var body: some View {
            var context = ChatFeedContext()
            if follows {
                var follow = ChatFeedFollow(conversationID: feed.conversationID)
                follow.anchorsBottom = true
                follow.onFollowingChange = onFollowingChange
                context.follow = follow
            } else {
                context.conversationID = feed.conversationID
            }
            if feed.invisibleRows {
                context.systemRow = { _ in AnyView(Color.clear.frame(height: 0)) }
            }
            if feed.emptyRows {
                context.systemRow = { _ in AnyView(EmptyView()) }
            }
            if let footer = feed.footer {
                context.footer = AnyView(Text(footer).frame(height: feed.footerHeight))
            }
            return ChatFeedView(messages: feed.messages, context: context)
                .environment(\.chatFeedBlankHooks, ChatFeedBlankHooks(delay: .zero, sink: sink, reflowSettle: reflowSettle))
                .frame(width: feed.width, height: 420)
        }
    }

    private var windows: [NSWindow] = []

    override func tearDown() {
        windows.forEach { $0.close() }
        windows = []
        super.tearDown()
    }

    private static func messages(_ count: Int, from first: Int64 = 1) -> [ChatFeed.Message] {
        (0..<Int64(count)).map { offset in
            let id = first + offset
            let text = "## Answer \(id)\n\n" + String(repeating: "A paragraph with **bold** text and more words.\n\n",
                                                      count: Int(id % 5) + 2)
            return ChatUIFixtures.message(id, role: id.isMultiple(of: 2) ? "user" : "assistant", text: text)
        }
    }

    private func host(_ view: some View) -> NSView {
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 900, height: 420), styleMask: [.titled],
                              backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        let hosting = NSHostingView(rootView: view)
        hosting.frame = window.contentLayoutRect
        window.contentView = hosting
        windows.append(window)
        return hosting
    }

    /// Lays the view out and runs pending main-actor work, pass by pass, until `done` holds (no clock involved).
    private func drain(_ view: NSView, passes: Int = 400, until done: () -> Bool = { false }) {
        for _ in 0..<passes where !done() {
            view.layoutSubtreeIfNeeded()
            RunLoop.main.run(until: Date())
        }
    }

    /// Lays the view out and runs main-actor work for up to `seconds` of wall clock, until `done` holds: for chains of
    /// tasks whose pass count depends on the machine's load.
    private func drain(_ view: NSView, for seconds: TimeInterval, until done: () -> Bool = { false }) {
        let deadline = Date().addingTimeInterval(seconds)
        while !done(), Date() < deadline {
            view.layoutSubtreeIfNeeded()
            RunLoop.main.run(until: Date().addingTimeInterval(0.005))
        }
    }

    func testTheProbeFindsTheItemsOfAFeedOnOpenAndOnASwitch() {
        for follows in [true, false] {
            var reports: [ChatFeedBlankProbe.Report] = []
            let feed = Feed()
            feed.messages = Self.messages(60)
            let view = host(Harness(feed: feed, follows: follows) { reports.append($0) })
            drain(view) { reports.count == 1 }
            feed.conversationID = 8
            feed.messages = Self.messages(40, from: 1000)
            drain(view) { reports.count == 2 }

            XCTAssertEqual(reports.map(\.event), [.appear, .switched], "follows=\(follows)")
            for report in reports {
                XCTAssertGreaterThan(report.items.count, 0, report.line)
                XCTAssertFalse(report.isBlank, report.line)
            }
        }
    }

    func testASwitchToAConversationStillLoadingIsASwitch() {
        var reports: [ChatFeedBlankProbe.Report] = []
        let feed = Feed()
        feed.messages = Self.messages(20)
        let view = host(Harness(feed: feed, follows: false) { reports.append($0) })
        drain(view) { reports.count == 1 }
        feed.conversationID = 8
        feed.messages = []
        drain(view, passes: 20)
        feed.messages = Self.messages(20, from: 500)
        drain(view) { reports.count == 2 }
        XCTAssertEqual(reports.map(\.event), [.appear, .switched])
    }

    func testMessagesThatArriveAfterOpeningAreChecked() {
        for follows in [true, false] {
            var reports: [ChatFeedBlankProbe.Report] = []
            let feed = Feed()
            let view = host(Harness(feed: feed, follows: follows) { reports.append($0) })
            drain(view, passes: 20)
            XCTAssertEqual(reports, [], "an empty feed is not checked, follows=\(follows)")
            feed.messages = Self.messages(30)
            drain(view) { !reports.isEmpty }
            XCTAssertEqual(reports.map(\.event), [.loaded], "follows=\(follows)")
            XCTAssertEqual(reports.first?.messageCount, 30)
        }
    }

    func testAWindowThatSlidesIsNotASwitch() {
        for follows in [true, false] {
            var reports: [ChatFeedBlankProbe.Report] = []
            let feed = Feed()
            feed.messages = Self.messages(40)
            let view = host(Harness(feed: feed, follows: follows) { reports.append($0) })
            drain(view) { reports.count == 1 }
            // Workchat's window and the phone's snapshot drop their first entry as a new one arrives.
            feed.messages = Array(feed.messages.dropFirst()) + Self.messages(1, from: 41)
            drain(view, passes: 40)
            XCTAssertEqual(reports.map(\.event), [.appear], "follows=\(follows)")
        }
    }

    func testComingBackToTheAppIsChecked() {
        var reports: [ChatFeedBlankProbe.Report] = []
        let feed = Feed()
        feed.messages = Self.messages(20)
        let view = host(Harness(feed: feed, follows: true) { reports.append($0) })
        drain(view) { reports.count == 1 }
        NotificationCenter.default.post(name: NSApplication.didBecomeActiveNotification, object: NSApp)
        drain(view) { reports.count == 2 }
        XCTAssertEqual(reports.map(\.event), [.appear, .active])
    }

    func testAPopulatedFeedWithNothingOnScreenIsReportedBlank() {
        var reports: [ChatFeedBlankProbe.Report] = []
        let feed = Feed()
        feed.messages = Self.messages(20)
        let view = host(Harness(feed: feed, follows: false) { reports.append($0) })
        drain(view) { reports.count == 1 }
        feed.invisibleRows = true
        feed.conversationID = 8
        feed.messages = Self.messages(20, from: 300).map {
            ChatUIFixtures.message($0.id, role: ChatMessageRow.systemRole, text: $0.text)
        }
        drain(view) { reports.count == 2 }
        XCTAssertFalse(reports.first?.isBlank ?? true)
        XCTAssertEqual(reports.last?.event, .switched)
        XCTAssertTrue(reports.last?.isBlank ?? false, reports.last?.line ?? "no report")
    }

    /// A following feed that shows none of its rows jumps to the bottom again, at most `maxBlankRepairs` times when
    /// it stays blank whatever the scroll (rows with no height).
    func testAFeedThatStaysBlankStopsJumping() {
        var reports: [ChatFeedBlankProbe.Report] = []
        let feed = Feed()
        feed.invisibleRows = true
        feed.messages = Self.messages(20).map {
            ChatUIFixtures.message($0.id, role: ChatMessageRow.systemRole, text: $0.text)
        }
        let view = host(Harness(feed: feed, follows: true) { reports.append($0) })
        let repairs = { reports.filter { $0.event == .repaired }.count }
        drain(view) { repairs() >= ChatFollowingScroll.maxBlankRepairs }
        drain(view, passes: 100)
        XCTAssertEqual(repairs(), ChatFollowingScroll.maxBlankRepairs)
    }

    /// The jump budget is per blank spell: rows showing again reset it, and so do another conversation and the app
    /// coming back.
    func testTheJumpBudgetStartsOverAfterRowsShowAndOnASwitch() {
        var reports: [ChatFeedBlankProbe.Report] = []
        let feed = Feed()
        let blankMessages = { (first: Int64) in
            Self.messages(20, from: first).map {
                ChatUIFixtures.message($0.id, role: ChatMessageRow.systemRole, text: $0.text)
            }
        }
        feed.invisibleRows = true
        feed.messages = blankMessages(1)
        let view = host(Harness(feed: feed, follows: true) { reports.append($0) })
        let repairs = { reports.filter { $0.event == .repaired }.count }
        let cap = ChatFollowingScroll.maxBlankRepairs
        // The jumps one spell makes: they chain through tasks, so wait by the clock (a loaded runner needs more passes)
        // for the cap, then a while longer to catch a fourth jump.
        let spell = { (start: () -> Void) -> Int in
            let before = repairs()
            start()
            self.drain(view, for: 10) { repairs() - before >= cap }
            self.drain(view, for: 0.3)
            return repairs() - before
        }
        XCTAssertEqual(spell {}, cap)

        // The rows show and stay past `blankSpellSettle`. A blank moment while they lay out is a blank like any other;
        // it is not part of the next spell, which must still get the whole budget.
        feed.invisibleRows = false
        let settle = ChatFollowingScroll.blankSpellSettle.components
        drain(view, for: 0.3 + Double(settle.seconds) + Double(settle.attoseconds) / 1e18)
        XCTAssertEqual(spell { feed.invisibleRows = true }, cap, "rows showed: a new spell")

        XCTAssertEqual(spell {
            feed.conversationID = 8
            feed.messages = blankMessages(500)
        }, cap, "another conversation: a new spell")

        XCTAssertEqual(spell {
            NotificationCenter.default.post(name: NSApplication.didBecomeActiveNotification, object: NSApp)
        }, cap, "the app came back: a new spell")
    }

    func testAFooterOnScreenIsContent() {
        var reports: [ChatFeedBlankProbe.Report] = []
        let feed = Feed()
        feed.messages = Self.messages(3)
        feed.footer = "A streaming reply taller than the viewport"
        let view = host(Harness(feed: feed, follows: true) { reports.append($0) })
        drain(view) { !reports.isEmpty }
        XCTAssertEqual(reports.count, 1)
        XCTAssertFalse(reports.first?.isBlank ?? true, reports.first?.line ?? "no report")
    }

    /// An answered ask (#2543, reopened): while the ask is open Workchat is narrow (the drawer beside it) and its card
    /// closes the feed; once answered the card goes and the feed widens, so the content shrinks under a following
    /// view. That is not the reader scrolling away: the feed keeps following and shows its rows.
    func testAFeedThatShrinksUnderItKeepsFollowingAndShowsItsRows() {
        var reports: [ChatFeedBlankProbe.Report] = []
        var following: [Bool] = []
        let feed = Feed()
        feed.messages = Self.messages(40)
        feed.width = 360
        feed.footer = "Ask #1 · Question"
        feed.footerHeight = 160
        let view = host(Harness(feed: feed, follows: true, onFollowingChange: { following.append($0) },
                                sink: { reports.append($0) }))
        let active = { reports.first { $0.event == .active } }
        drain(view) { !reports.isEmpty }
        drain(view, passes: 40)
        XCTAssertFalse(reports.first?.isBlank ?? true, reports.first?.line ?? "no report")

        feed.footer = nil
        feed.width = 860
        drain(view, passes: 200)
        NotificationCenter.default.post(name: NSApplication.didBecomeActiveNotification, object: NSApp)
        drain(view) { active() != nil }

        XCTAssertFalse(following.contains(false), "the shrink read as a scroll away: \(following)")
        XCTAssertFalse(reports.contains { $0.event == .unfollowed }, reports.map(\.line).joined(separator: "\n"))
        XCTAssertFalse(active()?.isBlank ?? true, active()?.line ?? "no report")
    }

    /// The reader scrolling up lets the bottom go, and the feed logs it with what the scroll measured (#2543: the
    /// next blank behind "Jump to latest" shows whether a reader scroll explains it).
    func testLettingTheBottomGoIsLoggedWithTheScroll() throws {
        var reports: [ChatFeedBlankProbe.Report] = []
        var following: [Bool] = []
        let feed = Feed()
        feed.messages = Self.messages(40)
        let followingChanged: (Bool) -> Void = { following.append($0) }
        let view = host(Harness(feed: feed, follows: true, onFollowingChange: followingChanged, reflowSettle: .zero) {
            reports.append($0)
        })
        drain(view) { !reports.isEmpty }
        drain(view, passes: 40)
        let scroll = try XCTUnwrap(Self.scrollView(in: view))
        scroll.contentView.scroll(to: .zero)
        scroll.reflectScrolledClipView(scroll.contentView)
        let unfollowed = { reports.first { $0.event == .unfollowed } }
        drain(view) { unfollowed() != nil }

        // SwiftUI may put a clip-view scroll back at its bottom anchor afterwards: the flip is what counts here.
        XCTAssertTrue(following.contains(false), "\(following)")
        let line = try XCTUnwrap(unfollowed()).line
        XCTAssertTrue(line.contains("follows=true") && line.contains(" top=") && line.contains(" distance="), line)
        XCTAssertTrue(try XCTUnwrap(unfollowed()).isNotice)
    }

    /// Seen live (#2543): a following feed with nothing laid out (`items=0`) stays blank after every jump to the
    /// bottom. The repair builds the scroll again instead, at most `maxBlankRepairs` times until rows show: no appear
    /// or disappear of the rebuilt scroll resets that count, so a feed that stays empty stops (jumps after that are
    /// the usual bounded spell).
    func testAFeedWithNothingLaidOutIsBuiltAgainAFewTimesOnly() {
        var reports: [ChatFeedBlankProbe.Report] = []
        let feed = Feed()
        feed.emptyRows = true
        feed.messages = Self.messages(20).map {
            ChatUIFixtures.message($0.id, role: ChatMessageRow.systemRole, text: $0.text)
        }
        let view = host(Harness(feed: feed, follows: true) { reports.append($0) })
        let rebuilds = { reports.filter { $0.event == .rebuilt }.count }
        let cap = ChatFollowingScroll.maxBlankRepairs
        // Every scroll view the feed shows on the way (held, so no address is reused): a rebuild replaces it.
        var scrolls: [NSScrollView] = []
        drain(view, for: 10) {
            if let scroll = Self.scrollView(in: view), !scrolls.contains(where: { $0 === scroll }) {
                scrolls.append(scroll)
            }
            return rebuilds() >= cap
        }
        XCTAssertGreaterThan(scrolls.count, 1, "a rebuild replaces the scroll view")
        let settled = { () -> Int in
            let before = reports.count
            self.drain(view, for: 0.3)
            return reports.count - before
        }
        for _ in 0..<(cap + 2) where settled() > 0 {}
        XCTAssertEqual(settled(), 0, "the repairs stopped: " + reports.map(\.line).joined(separator: "\n"))
        XCTAssertEqual(rebuilds(), cap)
        XCTAssertLessThanOrEqual(reports.filter { $0.event == .repaired }.count, cap * (cap + 1))
        // The rebuilds spent, the jumps still run: they keep a count of their own.
        let lastRebuild = reports.lastIndex { $0.event == .rebuilt } ?? reports.endIndex
        XCTAssertTrue(reports[lastRebuild...].contains { $0.event == .repaired }, "no jump after the rebuilds")
        XCTAssertTrue(reports.filter { $0.event == .rebuilt }.allSatisfy { $0.items.isEmpty && $0.isNotice })
    }

    /// A switch in the middle of a reflow ends it (#2543, review): the new conversation's own row changes start a
    /// reflow of their own instead of reading as the reader scrolling away.
    func testASwitchDuringAReflowLeavesTheNextConversationProtected() {
        var reports: [ChatFeedBlankProbe.Report] = []
        let feed = Feed()
        feed.messages = Self.messages(40)
        let view = host(Harness(feed: feed, follows: true) { reports.append($0) })
        drain(view) { !reports.isEmpty }
        feed.messages = Array(feed.messages.dropFirst()) + Self.messages(1, from: 41)
        drain(view, passes: 20)
        feed.conversationID = 8
        feed.messages = Self.messages(40, from: 500)
        drain(view, passes: 60)
        feed.messages = Array(feed.messages.dropFirst()) + Self.messages(1, from: 540)
        drain(view, passes: 60)
        XCTAssertFalse(reports.contains { $0.event == .unfollowed }, reports.map(\.line).joined(separator: "\n"))
    }

    private static func scrollView(in view: NSView) -> NSScrollView? {
        if let scroll = view as? NSScrollView { return scroll }
        for child in view.subviews {
            if let found = scrollView(in: child) { return found }
        }
        return nil
    }
}
#endif
