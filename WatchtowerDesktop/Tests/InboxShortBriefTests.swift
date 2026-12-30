import XCTest
import GRDB
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
@testable import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport

/// The short brief on the Mac (quiet start Task 18, spec
/// 2026-12-30-short-brief-design.md): Go's lines or its sentence over "What
/// else happened", which holds the present card; each line's one button opens
/// its record; the feed is read again when the shown meeting starts.
@MainActor
final class InboxShortBriefTests: XCTestCase {
    nonisolated private static let today = "2026-12-08"
    nonisolated private static let owner = Owner(
        id: "1:U1", source: .slack, slackUserID: "1:U1", email: "", jiraAccountID: "", displayName: "Me")
    nonisolated private static let attention = #"[{"text":"Reply to the release thread","priority":"high","source_type":"track","source_id":"3"}]"#

    private var manager: DatabaseManager!
    private var path = ""
    private var savedFolder: Any?

    override func setUp() async throws {
        (manager, path) = try TestDatabase.createDatabaseManager()
        savedFolder = UserDefaults.standard.object(forKey: ActionStripViewModel.folderKey)
        UserDefaults.standard.removeObject(forKey: ActionStripViewModel.folderKey)
    }

    override func tearDown() async throws {
        AppState.inboxNow = { Date() }
        UserDefaults.standard.set(savedFolder, forKey: ActionStripViewModel.folderKey)
        manager = nil
        TestDatabase.cleanup(path: path)
    }

    // MARK: - Fixtures

    private func line(
        _ kind: String,
        _ id: String,
        action: String = "open",
        title: String = "Finish the budget draft",
        reason: String = "Due tomorrow",
        link: String = "",
        start: String = ""
    ) -> BriefLine {
        BriefLine(title: title, reason: reason, action: BriefAction(rawValue: action), refKind: BriefRefKind(rawValue: kind),
                  refID: id, link: link, detail: "", due: "", start: start)
    }

    private func short(
        _ lines: [BriefLine] = [], sentence: String = "", waiting: Int = 0, restOpen: Bool = false
    ) -> ShortBrief {
        ShortBrief(lines: lines, waiting: waiting, sentence: BriefSentence(rawValue: sentence), restOpen: restOpen)
    }

    /// The pane over a stored brief and plan of `today`, as the Inbox makes it.
    private func pane(
        _ short: ShortBrief?,
        withPlan: Bool = true,
        restOpen: Binding<Bool>? = nil,
        timeZone: TimeZone = .gmt,
        onOpenLine: @escaping (BriefLine) -> Void = { _ in }
    ) async throws -> InboxDayPane {
        let (briefing, plan) = try await manager.dbPool.write { db -> (Briefing?, DayPlan?) in
            if try BriefingQueries.fetchByDate(db, date: Self.today) == nil {
                try TestDatabase.insertBriefing(db, date: Self.today, attention: Self.attention)
                if withPlan {
                    let id = try TestDatabase.insertDayPlan(db, planDate: Self.today)
                    try TestDatabase.insertDayPlanItem(db, dayPlanID: id, kind: "backlog", sourceType: "manual",
                                                       title: "Write tests")
                }
            }
            return (try BriefingQueries.fetchByDate(db, date: Self.today), try DayPlanQueries.fetchByDate(db, date: Self.today))
        }
        let viewModel = DayPlanViewModel(databasePool: manager.dbPool, cliRunner: FakeCLIRunner(), tower: manager.fakeTower)
        await viewModel.loadFor(date: Self.today)
        let card = InboxDayCard(date: Self.today, briefing: briefing, plan: plan, planDone: 0,
                                planTotal: viewModel.items.count, stamp: Date())
        let ignoreSource: (DayPlanItem) -> Void = { _ in }
        var sut = InboxDayPane(card: card, today: Self.today, plan: viewModel, owner: Self.owner,
                               onCommand: { _ in }, onOpenSource: ignoreSource)
        sut.short = short
        sut.restOpen = restOpen ?? .constant(short?.restOpen ?? false)
        sut.timeZone = timeZone
        sut.onOpenLine = onOpenLine
        return sut
    }

    private func texts(_ view: some View) throws -> [String] {
        try view.inspect().findAll(ViewType.Text.self).compactMap { try? $0.string() }
    }

    // MARK: - What the pane draws

    func testNoShortBriefFromAnOlderTowerDrawsTheOldCard() async throws {
        let all = try texts(try await pane(nil))
        XCTAssertEqual(all.first, "Your day")
        XCTAssertTrue(all.contains("Tue 8 Dec"))
        XCTAssertTrue(all.contains("Write tests"))
        XCTAssertTrue(all.contains("Reply to the release thread"))
        XCTAssertFalse(all.contains("Morning brief"))
        XCTAssertFalse(all.contains(ShortBriefText.whatElse))
    }

    func testThreeLinesUnderTheHeader() async throws {
        let sut = try await pane(short([
            line("inbox_item", "1", action: "reply", title: "Answer Colleague A", reason: "They asked yesterday."),
            line("issue", "DEMO-12", title: "Finish DEMO-12"),
            line("event", "e1", action: "prepare", title: "Prepare for \"Release planning\"", reason: "You run it",
                 start: "2026-12-08T10:00:00Z")
        ]), timeZone: try XCTUnwrap(TimeZone(identifier: "Europe/Berlin")))
        XCTAssertEqual(try texts(sut), [
            "Morning brief", "Tuesday, December 8", "Discuss in Chat",
            "Answer Colleague A", "They asked yesterday.", "Reply",
            "Finish DEMO-12", "Due tomorrow", "Open",
            "Prepare for \"Release planning\"", "You run it, starts at 11:00", "Prepare",
            "What else happened"
        ])
    }

    /// The old card's texts after its header, which ends with Discuss in Chat.
    private func underTheHeader(_ old: [String]) -> [String] {
        Array(old.drop { $0 != "Discuss in Chat" }.dropFirst())
    }

    func testWhatElseHappenedHoldsTheRestUnchanged() async throws {
        var isOpen = false
        let rest = Binding(get: { isOpen }, set: { isOpen = $0 })
        let old = try texts(try await pane(nil))
        let shut = try await pane(short(sentence: "nothing_urgent"), restOpen: rest)
        XCTAssertEqual(try texts(shut), [
            "Morning brief", "Tuesday, December 8", "Discuss in Chat", "Nothing of yours is urgent today", "What else happened"
        ])
        let button = try shut.inspect().find(viewWithAccessibilityIdentifier: "inbox.briefRest").button()
        XCTAssertEqual(try button.accessibilityValue().string(), "Collapsed")
        try button.tap()
        XCTAssertTrue(isOpen)

        let open = try await pane(short(sentence: "nothing_urgent"), restOpen: rest)
        let all = try texts(open)
        let after = try XCTUnwrap(all.firstIndex(of: "What else happened"))
        XCTAssertEqual(Array(all[(after + 1)...]), underTheHeader(old), "the plan and every section, as the old card draws them")
        XCTAssertNoThrow(try open.inspect().find(viewWithAccessibilityLabel: "Add to the plan"))
        try open.inspect().find(viewWithAccessibilityIdentifier: "inbox.briefRest").button().tap()
        XCTAssertFalse(isOpen)
    }

    /// Today's brief without a plan keeps its Make a plan offer, inside the rest.
    func testTheRestKeepsTheMakeRows() async throws {
        let old = try texts(try await pane(nil, withPlan: false))
        let all = try texts(try await pane(short(restOpen: true), withPlan: false))
        let after = try XCTUnwrap(all.firstIndex(of: "What else happened"))
        XCTAssertEqual(Array(all[(after + 1)...]), underTheHeader(old))
    }

    /// `short` with neither lines nor a sentence is not a missing `short`:
    /// only "What else happened", open.
    func testNoLinesAndNoSentenceShowOnlyTheRestOpen() async throws {
        let all = try texts(try await pane(short(restOpen: true)))
        XCTAssertEqual(all[..<4], ["Morning brief", "Tuesday, December 8", "Discuss in Chat", "What else happened"])
        XCTAssertTrue(all.contains("Reply to the release thread"))
    }

    /// A newer tower's kind or action: the line is told, with no button.
    func testAnUnknownKindIsALineWithoutAButton() async throws {
        let sut = try await pane(short([line("parcel", "1", title: "A parcel", reason: "It came")]))
        XCTAssertEqual(try texts(sut), [
            "Morning brief", "Tuesday, December 8", "Discuss in Chat", "A parcel", "It came", "What else happened"
        ])
        let state = AppState.isolated()
        state.selectedDestination = .home
        await state.openBriefLine(line("parcel", "1")) { _ in XCTFail("nothing to open") }?.value
        XCTAssertEqual(state.selectedDestination, .home)
    }

    func testTheButtonNamesItsLineForVoiceOver() async throws {
        let sut = try await pane(short([line("target", "4")]))
        XCTAssertNoThrow(try sut.inspect().find(viewWithAccessibilityLabel: "Open: Finish the budget draft"))
        XCTAssertNoThrow(try sut.inspect().find(viewWithAccessibilityIdentifier: "inbox.briefLine"))
    }

    // MARK: - Go's cases

    /// The pane and the list row over every case Go builds
    /// (`internal/inboxfeed/testdata/short_brief_cases.json`).
    func testThePaneDrawsGosCases() async throws {
        let cases = try ShortBriefCases.all()
        XCTAssertGreaterThan(cases.count, 70)
        for item in cases {
            guard let shown = item.shown else { continue }
            var card = try InboxListFeeds.brief(history: 0)
            card.id = "brief-\(Self.today)"
            card.legacy?.dayTitle = shown.row
            card.legacy?.short = item.short
            let list = InboxListModel(feed: InboxListFeeds.feed(cards: [card]), filter: .all, platform: .mac,
                                      hidden: InboxHiddenRows(), now: InboxListFeeds.now)
            XCTAssertEqual(list.listedEntries.map(\.detail), [shown.row], item.name)

            let zone = try XCTUnwrap(TimeZone(identifier: item.tz), item.name)
            let sut = try await pane(item.short, restOpen: .constant(false), timeZone: zone)
            guard let short = item.short else {
                XCTAssertEqual(try texts(sut).first, "Your day", item.name)
                continue
            }
            var expected = ["Morning brief", "Tuesday, December 8", "Discuss in Chat"]
            for line in shown.lines ?? [] { expected += [line.title, line.reason] + (line.button.map { [$0] } ?? []) }
            if let sentence = shown.sentence { expected.append(sentence) }
            XCTAssertEqual(try texts(sut), expected + ["What else happened"], item.name)
            XCTAssertEqual(short.lines.count, shown.lines?.count ?? 0, item.name)
        }
    }

    // MARK: - Open and closed

    private func strip(_ tower: FeedCaseTransport) async -> ActionStripViewModel {
        let state = appState()
        guard let vm = state.actionStripViewModel else { fatalError("no Inbox view model") }
        await vm.follow(tower)
        return vm
    }

    private func appState() -> AppState {
        let state = AppState.isolated()
        state.databaseManager = manager
        state.featureVisibility.connectedSources = .all
        state.initActionStrip(dbPool: manager.dbPool)
        return state
    }

    private func briefFeed(_ short: ShortBrief?, date: String = InboxShortBriefTests.today) throws -> Feed {
        var card = try InboxListFeeds.brief(history: 0)
        card.id = "brief-\(date)"
        card.legacy?.short = short
        return InboxListFeeds.feed(cards: [card])
    }

    /// `rest_open` starts the rest; the owner's own press wins from then on,
    /// over every later feed, for that day only.
    func testRestOpenStartsItAndTheOwnersPressStaysPerDay() async throws {
        let tower = FeedCaseTransport(serving: try briefFeed(short(restOpen: true)), pool: manager.dbPool)
        try tower.seedFolders()
        let vm = await strip(tower)
        XCTAssertEqual(vm.shortBrief(of: Self.today), short(restOpen: true))
        XCTAssertNil(vm.shortBrief(of: "2026-12-07"), "a day the feed does not list")
        XCTAssertTrue(vm.isBriefRestOpen(Self.today))
        XCTAssertFalse(vm.isBriefRestOpen("2026-12-07"))

        vm.setBriefRestOpen(false, of: Self.today)
        vm.receiveTowerFeed(try briefFeed(short(restOpen: true)))
        await vm.refresh()
        XCTAssertFalse(vm.isBriefRestOpen(Self.today), "the owner closed it")

        vm.receiveTowerFeed(try briefFeed(short(restOpen: true), date: "2026-12-09"))
        XCTAssertTrue(vm.isBriefRestOpen("2026-12-09"), "another day starts as Go says")

        vm.setBriefRestOpen(true, of: Self.today)
        vm.receiveTowerFeed(try briefFeed(short([line("target", "4")])))
        XCTAssertTrue(vm.isBriefRestOpen(Self.today), "the owner opened it")
        await vm.refresh()
    }

    func testAnOlderTowersFeedHasNoShortBrief() async throws {
        let tower = FeedCaseTransport(serving: try briefFeed(nil), pool: manager.dbPool)
        try tower.seedFolders()
        let vm = await strip(tower)
        XCTAssertNotNil(vm.feedCard("brief-\(Self.today)"))
        XCTAssertNil(vm.shortBrief(of: Self.today))
    }

    // MARK: - The buttons

    /// Presses the one button of `line` in the pane and carries it out as the app does.
    private func press(
        _ line: BriefLine, in state: AppState, openURL: @escaping (URL) -> Void = { _ in XCTFail("no page to open") }
    ) async throws {
        var pressed: [BriefLine] = []
        let sut = try await pane(short([line])) { pressed.append($0) }
        try sut.inspect().find(button: XCTUnwrap(ShortBriefText.button(line))).tap()
        XCTAssertEqual(pressed, [line])
        await state.openBriefLine(line, openURL: openURL)?.value
    }

    func testEachActionOpensItsRecord() async throws {
        let state = appState()
        try await press(line("target", "4"), in: state)
        XCTAssertEqual(state.selectedDestination, .targets)
        XCTAssertEqual(state.pendingTargetID, 4)

        try await press(line("event", "e1", action: "prepare", start: "2026-12-08T10:00:00Z"), in: state)
        XCTAssertEqual(state.selectedDestination, .calendar)
        XCTAssertEqual(state.pendingCalendarEventID, "e1")

        try await press(line("workbench", "7"), in: state)
        XCTAssertEqual(state.selectedDestination, .workbench)
        XCTAssertEqual(state.pendingWorkbenchRoute, WorkbenchRoute(projectID: 7, pane: .board))

        var opened: [URL] = []
        state.selectedDestination = .inbox
        try await press(line("issue", "DEMO-12", link: "https://acme.example.com/browse/DEMO-12"), in: state) { opened.append($0) }
        XCTAssertEqual(opened.map(\.absoluteString), ["https://acme.example.com/browse/DEMO-12"])
        XCTAssertEqual(state.selectedDestination, .inbox, "the Inbox stays behind the browser")
        // Only a web page opens: a link is text from outside.
        await state.openBriefLine(line("issue", "DEMO-12", link: "file:///etc/hosts")) { _ in XCTFail("not a page") }?.value
    }

    func testAThreadOpensItsCard() async throws {
        let caseNow = try XCTUnwrap(AutomationDates.parse("2026-11-16T12:00:00Z"))
        AppState.inboxNow = { caseNow }
        try await manager.dbPool.write { db in _ = try TestDatabase.insertSlackAccount(db, currentUserID: "1:U1") }
        let tower = try FeedCaseTransport.seeded("desktop_route_navigate_helpers", pool: manager.dbPool)
        let state = appState()
        let vm = try XCTUnwrap(state.actionStripViewModel)
        await vm.follow(tower)
        try await press(line("track", "7"), in: state)
        XCTAssertEqual(state.selectedDestination, .inbox)
        XCTAssertEqual(vm.legacyList, .tracks)
        XCTAssertEqual(vm.selection, .track(7))
    }

    /// An AppState whose Inbox lists Go's case `name`.
    private func listing(_ name: String) async throws -> (state: AppState, vm: ActionStripViewModel, tower: FeedCaseTransport) {
        let tower = try FeedCaseTransport.seeded(name, pool: manager.dbPool)
        let state = appState()
        let vm = try XCTUnwrap(state.actionStripViewModel)
        await vm.followWriting(tower)
        return (state, vm, tower)
    }

    /// Reply: the message's own row in Waiting for me with its composer
    /// open; Open: the same row without it. Neither writes a reply.
    func testAMessageOpensInWaitingForMe() async throws {
        let (state, vm, tower) = try await listing("desktop_folder_pane_reply_row")
        vm.setListFilter(.needsApproval)
        try await press(line("inbox_item", "1"), in: state)
        XCTAssertEqual(vm.selectedEntryID, "o1#inbox_item:1")
        XCTAssertNil(vm.replyState(1), "Open starts no reply")

        try await press(line("inbox_item", "1", action: "reply"), in: state)
        XCTAssertEqual(state.selectedDestination, .inbox)
        XCTAssertEqual(vm.selectedEntryID, "o1#inbox_item:1")
        XCTAssertEqual(vm.replyState(1), .composing(text: "", error: nil))
        XCTAssertFalse(tower.acts.contains { $0.verb != .read }, "nothing is proposed: \(tower.acts)")
    }

    /// While Messages stands in for Waiting for me the message opens in its list.
    func testAMessageOpensInTheMessagesStandIn() async throws {
        let (state, vm, _) = try await listing("desktop_reply_standin_before_first_run")
        try await press(line("inbox_item", "1", action: "reply"), in: state)
        XCTAssertEqual(vm.legacyList, .messages)
        XCTAssertEqual(vm.selection, .message(1))
        XCTAssertEqual(vm.replyState(1), .composing(text: "", error: nil))
    }

    /// A message past the card's five drawn rows: its fold opens.
    func testAMessageInsideAThreadFoldOpens() async throws {
        let feed = InboxListFeeds.feed(cards: [try InboxListFeeds.threads(n: 8)])
        let tower = FeedCaseTransport(serving: feed, pool: manager.dbPool)
        try tower.seedFolders()
        try await seedThreads(8)
        let state = appState()
        let vm = try XCTUnwrap(state.actionStripViewModel)
        await vm.follow(tower)
        XCTAssertFalse(vm.listEntries.contains { $0.id == "o7#inbox_item:8" }, "folded before the press")
        await state.openBriefLine(line("inbox_item", "8", action: "reply"))?.value
        XCTAssertEqual(vm.selectedEntryID, "o7#inbox_item:8")
        XCTAssertEqual(vm.replyState(8), .composing(text: "", error: nil))
    }

    private func seedThreads(_ count: Int) async throws {
        try await manager.dbPool.write { db in
            for id in 1...count {
                try db.execute(sql: """
                    INSERT INTO inbox_items (id, channel_id, message_ts, sender_user_id, trigger_type, snippet, permalink, status)
                    VALUES (?, '1:C1', ?, '1:U2', 'mention', 'Can you look?', ?, 'pending')
                    """, arguments: [id, "\(id).0", "https://acme.example.com/p\(id)"])
            }
        }
    }

    /// Closed by another hand after the feed was drawn: the pane says the
    /// card is gone, as for any press on a closed record, and no reply opens.
    func testAMessageClosedMeanwhileIsGone() async throws {
        let (state, vm, tower) = try await listing("desktop_folder_pane_reply_row")
        var feed = try XCTUnwrap(vm.towerFeed)
        feed.cards.removeAll { $0.id == "o1" || $0.id == "messages" }
        tower.feedOverride = feed
        await state.openBriefLine(line("inbox_item", "1", action: "reply"))?.value
        XCTAssertTrue(vm.selectedCardGone)
        XCTAssertNil(vm.replyState(1))
    }

    /// A waiting message no list shows (Waiting for me is off, or its folder
    /// is hidden): the button opens the message where it was written.
    func testAMessageNoListShowsOpensAtItsSource() async throws {
        let tower = FeedCaseTransport(serving: try briefFeed(short([line("inbox_item", "1")])), pool: manager.dbPool)
        try tower.seedFolders()
        try await seedThreads(1)
        let state = appState()
        await state.actionStripViewModel?.follow(tower)
        var opened: [URL] = []
        try await press(line("inbox_item", "1", action: "reply"), in: state) { opened.append($0) }
        XCTAssertEqual(opened.map(\.absoluteString), ["https://acme.example.com/p1"])
        XCTAssertNil(state.actionStripViewModel?.lastError)

        await state.openBriefLine(line("inbox_item", "99")) { _ in XCTFail("no such message") }?.value
        XCTAssertEqual(state.actionStripViewModel?.lastError, AppState.briefMessageNotFound)
    }

    // MARK: - The meeting's start

    /// The wait is told by the wall clock: waking early (a clock set back)
    /// sleeps on, and a start that passed while the Mac slept ends it at once.
    func testTheWaitEndsAtTheStartByTheWallClock() async {
        let start = Date(timeIntervalSince1970: 1_000)
        var now = Date(timeIntervalSince1970: 400)
        var naps: [Duration] = []
        let ended = await InboxBriefWait.until(start, now: { now }, sleep: { nap in
            naps.append(nap)
            // First woken at 900 of 1000, then far past the start.
            now = Date(timeIntervalSince1970: naps.count == 1 ? 900 : 5_000)
        })
        XCTAssertTrue(ended)
        XCTAssertEqual(naps, [.seconds(600), .seconds(100)])

        let passed = await InboxBriefWait.until(start, now: { now }, sleep: { _ in XCTFail("nothing to wait for") })
        XCTAssertTrue(passed)
    }

    func testACancelledWaitReadsNothing() async {
        let wait = Task { await InboxBriefWait.until(Date().addingTimeInterval(3_600)) }
        wait.cancel()
        let ended = await wait.value
        XCTAssertFalse(ended)
    }

    /// The pane as hosted, in a window never put on screen.
    private func host(_ pane: InboxDayPane) -> (window: NSWindow, view: NSHostingView<AnyView>) {
        let view = NSHostingView(rootView: AnyView(pane))
        view.frame = NSRect(x: 0, y: 0, width: 600, height: 400)
        let window = NSWindow(contentRect: view.frame, styleMask: [.borderless], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = view
        view.layoutSubtreeIfNeeded()
        return (window, view)
    }

    private func meeting(in seconds: TimeInterval) -> ShortBrief {
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        let start = formatter.string(from: Date().addingTimeInterval(seconds))
        return short([line("event", "e1", action: "prepare", reason: "You run it", start: start)])
    }

    func testTheFeedIsReadAgainOnceAtTheMeetingsStart() async throws {
        let read = expectation(description: "read again")
        var reads = 0
        var sut = try await pane(meeting(in: 0.5))
        sut.onMeetingStart = {
            reads += 1
            read.fulfill()
        }
        let (window, _) = host(sut)
        defer { window.close() }
        await fulfillment(of: [read], timeout: 10)
        try await Task.sleep(for: .milliseconds(200))
        XCTAssertEqual(reads, 1, "one read, no polling")
    }

    /// The brief lost its meeting, or the pane went: the wait goes with it.
    func testTheWaitEndsWithTheMeetingOrThePane() async throws {
        for (gone, expected) in [("nothing", 1), ("the meeting", 0), ("the pane", 0)] {
            var reads = 0
            var sut = try await pane(meeting(in: 1))
            sut.onMeetingStart = { reads += 1 }
            let (window, view) = host(sut)
            defer { window.close() }
            try await Task.sleep(for: .milliseconds(200))
            XCTAssertEqual(reads, 0, "\(gone): still waiting")
            if gone == "the meeting" {
                sut.short = short([line("target", "4")])
                view.rootView = AnyView(sut)
            } else if gone == "the pane" {
                view.rootView = AnyView(EmptyView())
            }
            view.layoutSubtreeIfNeeded()
            try await Task.sleep(for: .milliseconds(1_300))
            XCTAssertEqual(reads, expected, gone)
        }
    }

    /// What the app does at the start: one more read of the feed.
    func testTheRereadAsksTheTowerOnce() async throws {
        let tower = FeedCaseTransport(serving: try briefFeed(meeting(in: 60)), pool: manager.dbPool)
        try tower.seedFolders()
        let vm = await strip(tower)
        let before = tower.feedReads
        tower.feedOverride = try briefFeed(short(sentence: "nothing_urgent"))
        await vm.rereadBrief()
        XCTAssertEqual(tower.feedReads, before + 1)
        XCTAssertEqual(vm.shortBrief(of: Self.today)?.lines, [])
    }
}
