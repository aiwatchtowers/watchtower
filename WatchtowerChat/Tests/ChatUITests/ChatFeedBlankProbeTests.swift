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
    }

    struct Harness: View {
        @ObservedObject var feed: Feed
        let follows: Bool
        var started: ((ChatFeedBlankProbe.Event) -> Void)?
        var checked: ((ChatFeedBlankProbe.Event) -> Void)?
        var repairChecked: ((ChatFeedBlankHooks.RepairCheck) -> Void)?
        /// The feed was updated with another first message.
        var slid: (() -> Void)?
        let sink: (ChatFeedBlankProbe.Report) -> Void

        var body: some View {
            var context = ChatFeedContext()
            if follows {
                var follow = ChatFeedFollow(conversationID: feed.conversationID)
                follow.anchorsBottom = true
                context.follow = follow
            } else {
                context.conversationID = feed.conversationID
            }
            if feed.invisibleRows {
                context.systemRow = { _ in AnyView(Color.clear.frame(height: 0)) }
            }
            if let footer = feed.footer {
                context.footer = AnyView(Text(footer).frame(height: 900))
            }
            return ChatFeedView(messages: feed.messages, context: context)
                .environment(\.chatFeedBlankHooks, ChatFeedBlankHooks(
                    delay: .zero, sink: sink, started: started, checked: checked, repairChecked: repairChecked
                ))
                .onChange(of: feed.messages.first?.id) { slid?() }
                .frame(width: 520, height: 420)
        }
    }

    /// The probe over one row on screen that keeps the tag of conversation 7, whichever the feed shows.
    struct KeptRowHarness: View {
        @ObservedObject var feed: Feed
        let sink: (ChatFeedBlankProbe.Report) -> Void

        var body: some View {
            Color.clear
                .frame(height: 200)
                .chatFeedItemFrame(of: 7)
                .modifier(ChatFeedBlankProbe(conversation: feed.conversationID, itemsConversation: feed.conversationID,
                                             messageCount: 1, follows: true, anchorsBottom: true, compact: false))
                .environment(\.chatFeedBlankHooks, ChatFeedBlankHooks(delay: .zero, sink: sink))
                .frame(width: 520, height: 420)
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
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 520, height: 420), styleMask: [.titled],
                              backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        let hosting = NSHostingView(rootView: view)
        hosting.frame = window.contentLayoutRect
        window.contentView = hosting
        windows.append(window)
        return hosting
    }

    /// Lays the view out and runs pending main-actor work for a number of passes: for work that stays on the main
    /// thread (a state change reaching the view, a `.task` starting). A wait for a report goes by the clock (below): it
    /// comes from a task whose sleep or notification resumes off the main thread, which a loaded runner may not
    /// schedule within any pass count.
    private func drain(_ view: NSView, passes: Int) {
        for _ in 0..<passes {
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
            drain(view, for: 10) { reports.count == 1 }
            feed.conversationID = 8
            feed.messages = Self.messages(40, from: 1000)
            drain(view, for: 10) { reports.count == 2 }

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
        drain(view, for: 10) { reports.count == 1 }
        feed.conversationID = 8
        feed.messages = []
        drain(view, passes: 20)
        feed.messages = Self.messages(20, from: 500)
        drain(view, for: 10) { reports.count == 2 }
        XCTAssertEqual(reports.map(\.event), [.appear, .switched])
    }

    func testMessagesThatArriveAfterOpeningAreChecked() {
        for follows in [true, false] {
            var reports: [ChatFeedBlankProbe.Report] = []
            var checked: [ChatFeedBlankProbe.Event] = []
            let feed = Feed()
            let view = host(Harness(
                feed: feed, follows: follows, checked: { checked.append($0) }, sink: { reports.append($0) }
            ))
            // The open's check ran and wrote nothing.
            drain(view, for: 10) { !checked.isEmpty }
            XCTAssertEqual(checked, [.appear], "follows=\(follows)")
            XCTAssertEqual(reports, [], "an empty feed is not checked, follows=\(follows)")
            feed.messages = Self.messages(30)
            drain(view, for: 10) { !reports.isEmpty }
            XCTAssertEqual(reports.map(\.event), [.loaded], "follows=\(follows)")
            XCTAssertEqual(reports.first?.messageCount, 30)
        }
    }

    func testAWindowThatSlidesIsNotASwitch() {
        for follows in [true, false] {
            var reports: [ChatFeedBlankProbe.Report] = []
            var started: [ChatFeedBlankProbe.Event] = []
            var slid = false
            let feed = Feed()
            feed.messages = Self.messages(40)
            let view = host(Harness(
                feed: feed, follows: follows, started: { started.append($0) }, slid: { slid = true },
                sink: { reports.append($0) }
            ))
            drain(view, for: 10) { reports.count == 1 }
            // Workchat's window and the phone's snapshot drop their first entry as a new one arrives.
            feed.messages = Array(feed.messages.dropFirst()) + Self.messages(1, from: 41)
            // The feed has the slid window before the app comes back, so a check the slide started is not folded into
            // the activation's. Then the fence: the activation starts a check of its own, after any of the slide's.
            drain(view, for: 10) { slid }
            XCTAssertTrue(slid, "follows=\(follows)")
            NotificationCenter.default.post(name: NSApplication.didBecomeActiveNotification, object: NSApp)
            drain(view, for: 10) { reports.count == 2 }
            XCTAssertEqual(started, [.appear, .active], "follows=\(follows)")
            XCTAssertEqual(reports.map(\.event), [.appear, .active], "follows=\(follows)")
        }
    }

    func testComingBackToTheAppIsChecked() {
        var reports: [ChatFeedBlankProbe.Report] = []
        let feed = Feed()
        feed.messages = Self.messages(20)
        let view = host(Harness(feed: feed, follows: true) { reports.append($0) })
        drain(view, for: 10) { reports.count == 1 }
        NotificationCenter.default.post(name: NSApplication.didBecomeActiveNotification, object: NSApp)
        drain(view, for: 10) { reports.count == 2 }
        XCTAssertEqual(reports.map(\.event), [.appear, .active])
    }

    /// Rows of the last conversation that the lazy stack still keeps do not count for the one shown.
    func testOnlyTheItemsOfTheShownConversationCount() {
        let shown = CGRect(x: 0, y: 10, width: 100, height: 20)
        let items = [ChatFeedItem(conversation: 7, frame: CGRect(x: 0, y: 40, width: 100, height: 200)),
                     ChatFeedItem(conversation: 8, frame: shown)]
        XCTAssertEqual(items.frames(of: 8), [shown])
        XCTAssertEqual(items.frames(of: nil), [])
    }

    /// A switch that leaves the published items as they were (the new conversation laid nothing out, the stack kept
    /// rows of the last one) does not go on counting them.
    func testASwitchThatPublishesNothingNewIsBlank() {
        var reports: [ChatFeedBlankProbe.Report] = []
        let feed = Feed()
        feed.conversationID = 7
        let view = host(KeptRowHarness(feed: feed) { reports.append($0) })
        drain(view, for: 10) { reports.count == 1 }
        feed.conversationID = 8
        drain(view, for: 10) { reports.count == 2 }
        XCTAssertEqual(reports.map(\.event), [.appear, .switched])
        XCTAssertEqual(reports.map(\.isBlank), [false, true])
    }

    func testAPopulatedFeedWithNothingOnScreenIsReportedBlank() {
        var reports: [ChatFeedBlankProbe.Report] = []
        let feed = Feed()
        feed.messages = Self.messages(20)
        let view = host(Harness(feed: feed, follows: false) { reports.append($0) })
        drain(view, for: 10) { reports.count == 1 }
        feed.invisibleRows = true
        feed.conversationID = 8
        feed.messages = Self.messages(20, from: 300).map {
            ChatUIFixtures.message($0.id, role: ChatMessageRow.systemRole, text: $0.text)
        }
        drain(view, for: 10) { reports.count == 2 }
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
        let repairs = { reports.filter { $0.event == .repaired }.count }
        let cap = ChatFollowingScroll.maxBlankRepairs
        var spentChecks: [ChatFeedBlankHooks.RepairCheck] = []
        let view = host(Harness(feed: feed, follows: true, repairChecked: { check in
            if repairs() >= cap { spentChecks.append(check) }
        }, sink: { reports.append($0) }))
        drain(view, for: 10) { repairs() >= cap }
        XCTAssertEqual(repairs(), cap)
        // The check that ends the last jump's task (and any after it) finds the budget spent and leaves no jump
        // pending: a fourth could come only from a new spell, rows on screen for `blankSpellSettle`, which rows with
        // no height never give.
        XCTAssertFalse(spentChecks.isEmpty, "no check after the last jump")
        XCTAssertTrue(spentChecks.allSatisfy { !$0.pending && !$0.canRepair }, "\(spentChecks)")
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
        let repairs = { reports.filter { $0.event == .repaired }.count }
        let cap = ChatFollowingScroll.maxBlankRepairs
        var checks: [ChatFeedBlankHooks.RepairCheck] = []
        var spellStart = 0
        var spentChecks: [ChatFeedBlankHooks.RepairCheck] = []
        /// Since when every repair check found the feed clear.
        var clearSince: ContinuousClock.Instant?
        let view = host(Harness(feed: feed, follows: true, repairChecked: { check in
            checks.append(check)
            if repairs() - spellStart >= cap { spentChecks.append(check) }
            clearSince = check.blank ? nil : clearSince ?? .now
        }, sink: { reports.append($0) }))
        // One spell makes `cap` jumps, and the check that ends the last one leaves none pending and no budget. A chain
        // that stops early runs into the 10 s (#3234): the checks it made say what it saw.
        let assertSpell = { (name: String, line: UInt, start: () -> Void) in
            spellStart = repairs()
            spentChecks = []
            let firstCheck = checks.count
            start()
            self.drain(view, for: 10) { !spentChecks.isEmpty }
            let seen = "\(name); the last checks:\n"
                + checks.suffix(8).map { "\($0)" }.joined(separator: "\n") + "\n\(checks.count - firstCheck) in this spell"
            XCTAssertEqual(repairs() - spellStart, cap, seen, line: line)
            XCTAssertFalse(spentChecks.isEmpty, "no check after the last jump: \(seen)", line: line)
            XCTAssertTrue(spentChecks.allSatisfy { !$0.pending && !$0.canRepair }, seen, line: line)
        }
        assertSpell("the open", #line) {}

        // The rows show and stay past `blankSpellSettle`. A blank moment while they lay out is a blank like any other;
        // it is not part of the next spell, which must still get the whole budget.
        feed.invisibleRows = false
        let settled = { clearSince.map { ContinuousClock.now - $0 >= ChatFollowingScroll.blankSpellSettle } ?? false }
        drain(view, for: 10, until: settled)
        XCTAssertTrue(settled(), "the rows did not stay on screen: \(checks.suffix(8))")
        assertSpell("rows showed: a new spell", #line) { feed.invisibleRows = true }

        assertSpell("another conversation: a new spell", #line) {
            feed.conversationID = 8
            feed.messages = blankMessages(500)
        }

        assertSpell("the app came back: a new spell", #line) {
            NotificationCenter.default.post(name: NSApplication.didBecomeActiveNotification, object: NSApp)
        }
    }

    func testAFooterOnScreenIsContent() {
        var reports: [ChatFeedBlankProbe.Report] = []
        let feed = Feed()
        feed.messages = Self.messages(3)
        feed.footer = "A streaming reply taller than the viewport"
        let view = host(Harness(feed: feed, follows: true) { reports.append($0) })
        drain(view, for: 10) { !reports.isEmpty }
        XCTAssertEqual(reports.count, 1)
        XCTAssertFalse(reports.first?.isBlank ?? true, reports.first?.line ?? "no report")
    }
}
#endif
