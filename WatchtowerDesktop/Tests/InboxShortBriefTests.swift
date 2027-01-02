import XCTest
import GRDB
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
@testable import WatchtowerCore
import WatchtowerChatText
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
        XCTAssertEqual(all.first, "Morning brief", "the card's name in the list")
        XCTAssertTrue(all.contains("Tue 8 Dec"))
        XCTAssertTrue(all.contains("Write tests"))
        XCTAssertTrue(all.contains("Reply to the release thread"))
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
                XCTAssertEqual(Array(try texts(sut).prefix(2)), ["Morning brief", "Tue 8 Dec"], item.name)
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

        vm.receiveTowerFeed(try briefFeed(short(restOpen: true)))
        XCTAssertFalse(vm.isBriefRestOpen(Self.today), "today is as the owner left it")
        vm.setBriefRestOpen(true, of: Self.today)
        vm.receiveTowerFeed(try briefFeed(short([line("target", "4")])))
        XCTAssertTrue(vm.isBriefRestOpen(Self.today), "the owner opened it")
        await vm.refresh()
    }

    /// The owner looked at the rest and closed it; later the lines are done
    /// and something high-priority is left (C86): it opens again.
    func testAChangeToOpenOpensTheRestTheOwnerClosed() async throws {
        let lines = try briefFeed(short([line("target", "4")]))
        let tower = FeedCaseTransport(serving: lines, pool: manager.dbPool)
        try tower.seedFolders()
        let vm = await strip(tower)
        vm.setBriefRestOpen(true, of: Self.today)
        vm.setBriefRestOpen(false, of: Self.today)
        XCTAssertFalse(vm.isBriefRestOpen(Self.today))
        vm.receiveTowerFeed(try briefFeed(short(restOpen: true)))
        XCTAssertTrue(vm.isBriefRestOpen(Self.today))
        vm.briefRestShown(of: Self.today)
        vm.receiveTowerFeed(lines)
        XCTAssertTrue(vm.isBriefRestOpen(Self.today), "a new feed never closes what is being read")
        await vm.refresh()
    }

    /// Open and closed again before the owner looked at the brief: closed.
    func testAnOpenNobodySawDoesNotStay() async throws {
        let tower = FeedCaseTransport(serving: try briefFeed(short(restOpen: true)), pool: manager.dbPool)
        try tower.seedFolders()
        let vm = await strip(tower)
        vm.receiveTowerFeed(try briefFeed(short([line("target", "4")])))
        XCTAssertFalse(vm.isBriefRestOpen(Self.today))
        vm.briefRestShown(of: Self.today)
        XCTAssertFalse(vm.isBriefRestOpen(Self.today))
        await vm.refresh()
    }

    /// The pane says so when it comes on screen, on another day in its place
    /// and on a changed `rest_open`; not on every redraw.
    func testThePaneTellsWhatIsShown() async throws {
        var shown = 0
        var sut = try await pane(short(restOpen: true))
        sut.onRestShown = { shown += 1 }
        let (window, view) = host(sut)
        defer { window.close() }
        XCTAssertEqual(shown, 1)
        sut.short = short(waiting: 2, restOpen: true)
        view.rootView = AnyView(sut)
        view.layoutSubtreeIfNeeded()
        XCTAssertEqual(shown, 1)
        sut.short = short(sentence: "nothing_urgent")
        view.rootView = AnyView(sut)
        view.layoutSubtreeIfNeeded()
        XCTAssertEqual(shown, 2)
    }

    /// Neither a line nor a sentence, and `rest_open` false: the rest is all there is.
    func testABriefWithNothingToSayShowsTheRest() async throws {
        let tower = FeedCaseTransport(serving: try briefFeed(short()), pool: manager.dbPool)
        try tower.seedFolders()
        let vm = await strip(tower)
        XCTAssertTrue(vm.isBriefRestOpen(Self.today))
        vm.setBriefRestOpen(false, of: Self.today)
        XCTAssertFalse(vm.isBriefRestOpen(Self.today))
    }

    // MARK: - The ways in

    /// Home's Whole brief › and Day plan and `nav:dayPlan` promise the full
    /// brief or the plan: the rest opens with the card. The Briefing link,
    /// `nav:briefings` and the row itself leave it as it is.
    func testTheWaysInToTheFullDayOpenTheRest() async throws {
        let day = AppState.inboxToday()
        let ways: [(String, Bool, (AppState) -> Void)] = [
            ("Whole brief", true, { $0.openInboxFromHome(.brief(cardID: "brief-\(day)")) }),
            ("Day plan", true, { $0.openHomeLink(.feature(.dayPlan)) }),
            ("nav:dayPlan", true, { $0.openNavLink(NavLink.url("dayPlan")) }),
            ("nav:day-plan", true, { $0.openNavLink(NavLink.url("day-plan")) }),
            ("nav:briefings", false, { $0.openNavLink(NavLink.url("briefings")) }),
            ("Briefing", false, { $0.openHomeLink(.briefing(id: 99_999)) })
        ]
        let tower = FeedCaseTransport(serving: try briefFeed(short([line("target", "4")]), date: day), pool: manager.dbPool)
        try tower.seedFolders()
        for (name, opens, go) in ways {
            let state = appState()
            let vm = try XCTUnwrap(state.actionStripViewModel)
            await vm.follow(tower)
            await vm.selectListEntry(nil, byOwner: false)
            go(state)
            await untilObserved { vm.selectedEntryID == "brief-\(day)" }
            XCTAssertEqual(vm.isBriefRestOpen(day), opens, name)
        }
    }

    /// The Inbox tab as the app builds it: the feed's `short` reaches the
    /// card, a line's button opens its record, "What else happened" opens
    /// and closes, and the meeting's start reads the feed.
    func testTheInboxTabWiresTheShortBrief() async throws {
        let day = AppState.inboxToday()
        try await manager.dbPool.write { db in
            _ = try TestDatabase.insertSlackAccount(db, currentUserID: "1:U1")
            try TestDatabase.insertBriefing(db, date: day, attention: Self.attention)
        }
        let tower = FeedCaseTransport(serving: try briefFeed(short([line("target", "4")]), date: day), pool: manager.dbPool)
        try tower.seedFolders()
        let state = appState()
        state.initDayPlan(dbPool: manager.dbPool, runner: FakeCLIRunner())
        let vm = try XCTUnwrap(state.actionStripViewModel)
        await vm.follow(tower)
        await vm.selectListEntry("brief-\(day)", byOwner: false)
        let sut = ActionStripView().environment(state)
        func dayPane() throws -> InspectableView<ViewType.View<InboxDayPane>> { try sut.inspect().find(InboxDayPane.self) }

        XCTAssertNoThrow(try dayPane().find(text: "Finish the budget draft"))
        XCTAssertThrowsError(try dayPane().find(text: "Reply to the release thread"), "the rest starts closed")
        try dayPane().find(viewWithAccessibilityIdentifier: "inbox.briefRest").button().tap()
        XCTAssertNoThrow(try dayPane().find(text: "Reply to the release thread"))
        try dayPane().find(viewWithAccessibilityIdentifier: "inbox.briefRest").button().tap()
        XCTAssertThrowsError(try dayPane().find(text: "Reply to the release thread"))

        let before = tower.feedReads
        await (try dayPane().actualView()).onMeetingStart()
        XCTAssertEqual(tower.feedReads, before + 1)

        vm.receiveTowerFeed(try briefFeed(short([line("target", "4")], restOpen: true), date: day))
        try dayPane().actualView().onRestShown()
        vm.receiveTowerFeed(try briefFeed(short([line("target", "4")]), date: day))
        XCTAssertTrue(vm.isBriefRestOpen(day), "it was on screen")

        try dayPane().find(button: "Open").tap()
        XCTAssertEqual(state.selectedDestination, .targets)
        XCTAssertEqual(state.pendingTargetID, 4)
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

    /// The gone line is about the message: the brief it was pressed on
    /// is still there, so its title does not stand over it.
    func testAGoneMessageIsNotTitledMorningBrief() async throws {
        let tower = FeedCaseTransport(serving: InboxListFeeds.feed(cards: [
            try InboxListFeeds.threads(n: 2), try InboxListFeeds.brief(history: 0)
        ]), pool: manager.dbPool)
        try tower.seedFolders()
        try await seedThreads(2)
        let state = appState()
        let vm = try XCTUnwrap(state.actionStripViewModel)
        await vm.follow(tower)
        await vm.selectListEntry("brief-2025-11-16", byOwner: true)
        XCTAssertEqual(vm.paneEntry?.title, "Morning brief")
        tower.feedOverride = InboxListFeeds.feed(cards: [try InboxListFeeds.brief(history: 0)])
        await state.openBriefLine(line("inbox_item", "2", action: "reply"))?.value
        XCTAssertTrue(vm.selectedCardGone)
        let inbox = ActionStripActionsView(
            vm: vm, cheatSheetRows: [], feature: .on(lastCheck: nil), isEnabling: false, featureError: nil,
            onEnable: {}, onOpenSettings: {}, onOpen: { _ in })
        let title = try inbox.inspect().find(InboxCardHeader.self).actualView().title
        XCTAssertEqual(title, vm.listModel?.title)
        XCTAssertNotEqual(title, "Morning brief")
    }

    /// Reply still waits for its read when the owner opens a thread: the
    /// thread stays, and the late answer opens no reply over it.
    func testAThreadOpenedMeanwhileCancelsTheWaitingReply() async throws {
        let caseNow = try XCTUnwrap(AutomationDates.parse("2026-11-16T12:00:00Z"))
        AppState.inboxNow = { caseNow }
        try await manager.dbPool.write { db in _ = try TestDatabase.insertSlackAccount(db, currentUserID: "1:U1") }
        let tower = try FeedCaseTransport.seeded("desktop_route_navigate_helpers", pool: manager.dbPool)
        try await seedThreads(2)
        var feed = tower.current().feed
        feed.cards.append(try InboxListFeeds.threads(n: 2))
        tower.feedOverride = feed
        let state = appState()
        let vm = try XCTUnwrap(state.actionStripViewModel)
        await vm.follow(tower)

        tower.feedRefusal = "internal"
        await state.openBriefLine(line("inbox_item", "2", action: "reply"))?.value
        XCTAssertEqual(vm.pendingReply, 2, "the read failed: the reply still waits")
        await state.openBriefLine(line("track", "7"))?.value
        XCTAssertEqual(vm.selection, .track(7))
        XCTAssertNil(vm.pendingReply)
        tower.feedRefusal = nil
        await vm.rereadBrief()
        await vm.refresh()
        XCTAssertEqual(vm.selection, .track(7))
        XCTAssertNil(vm.replyState(2))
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

    /// An AppState whose Inbox lists no message.
    private func unlisted() async throws -> AppState {
        let tower = FeedCaseTransport(serving: try briefFeed(short([line("inbox_item", "1")])), pool: manager.dbPool)
        try tower.seedFolders()
        let state = appState()
        await state.actionStripViewModel?.follow(tower)
        return state
    }

    /// A tracker's message stores no link: its ticket's page opens. One whose
    /// ticket has no page is still in the Inbox, and is not called gone.
    func testATrackerMessageNoListShowsOpensItsTicket() async throws {
        try await manager.dbPool.write { db in
            let jira = try TestDatabase.insertJiraAccount(db, siteURL: "https://acme.example.com")
            try TestDatabase.insertJiraIssue(db, account: jira, key: "DEMO-1")
            let linear = try TestDatabase.insertLinearAccount(db)
            try TestDatabase.insertLinearIssue(db, account: linear, id: "l1", key: "DEMO-1") {
                $0.url = "https://linear.example.com/issue/DEMO-1"
            }
            for (id, trigger, key) in [(1, "jira_assigned", "DEMO-1"), (2, "linear_comment_mention", "DEMO-1"), (3, "jira_assigned", "DEMO-9")] {
                try db.execute(sql: """
                    INSERT INTO inbox_items (id, channel_id, message_ts, sender_user_id, trigger_type, snippet, status)
                    VALUES (?, ?, ?, '', ?, 'Look at this', 'pending')
                    """, arguments: [id, key, "\(id).0", trigger])
            }
        }
        let state = try await unlisted()
        for (id, page) in [("1", "https://acme.example.com/browse/DEMO-1"), ("2", "https://linear.example.com/issue/DEMO-1")] {
            var opened: [URL] = []
            await state.openBriefLine(line("inbox_item", id)) { opened.append($0) }?.value
            XCTAssertEqual(opened.map(\.absoluteString), [page])
            XCTAssertNil(state.actionStripViewModel?.lastError)
        }
        await state.openBriefLine(line("inbox_item", "3")) { _ in XCTFail("the ticket is not synced") }?.value
        XCTAssertEqual(state.actionStripViewModel?.lastError, AppState.briefMessageNotOpened)
    }

    /// The message names no account: only the one live ticket under its key
    /// opens, never a guess between two sites and never a deleted one.
    func testATrackerMessageOpensOnlyTheOneLiveTicket() async throws {
        try await manager.dbPool.write { db in
            let first = try TestDatabase.insertJiraAccount(db, cloudID: "c1", siteURL: "https://acme.example.com")
            let second = try TestDatabase.insertJiraAccount(db, cloudID: "c2", siteURL: "https://other.example.com")
            for account in [first, second] { try TestDatabase.insertJiraIssue(db, account: account, key: "DEMO-1") }
            try TestDatabase.insertJiraIssue(db, account: first, key: "DEMO-2") { $0.deleted = true }
            try TestDatabase.insertJiraIssue(db, account: second, key: "DEMO-2")
            try TestDatabase.insertJiraIssue(db, account: first, key: "DEMO-3") { $0.deleted = true }
            for id in 1...3 {
                try db.execute(sql: """
                    INSERT INTO inbox_items (id, channel_id, message_ts, sender_user_id, trigger_type, snippet, status)
                    VALUES (?, ?, ?, '', 'jira_assigned', 'Look at this', 'pending')
                    """, arguments: [id, "DEMO-\(id)", "\(id).0"])
            }
        }
        let state = try await unlisted()
        for (id, page) in [("1", nil), ("2", "https://other.example.com/browse/DEMO-2"), ("3", nil)] as [(String, String?)] {
            state.actionStripViewModel?.lastError = nil
            var opened: [String] = []
            await state.openBriefLine(line("inbox_item", id)) { opened.append($0.absoluteString) }?.value
            XCTAssertEqual(opened, page.map { [$0] } ?? [], id)
            XCTAssertEqual(state.actionStripViewModel?.lastError, page == nil ? AppState.briefMessageNotOpened : nil, id)
        }
    }

    /// A failed read says nothing about the message: it is not called gone.
    func testAMessageThatCannotBeReadIsNotCalledGone() async throws {
        let state = try await unlisted()
        try await manager.dbPool.write { db in try db.execute(sql: "DROP TABLE inbox_items") }
        await state.openBriefLine(line("inbox_item", "1")) { _ in XCTFail("nothing was read") }?.value
        XCTAssertEqual(state.actionStripViewModel?.lastError, AppState.briefMessageNotOpened)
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

    /// The pane's wait in a test's hands: it ends when the test says the
    /// meeting started, or with the pane's own task. No clock.
    @MainActor
    private final class StartGate {
        private(set) var starts: [Date] = []
        private(set) var cancelled = 0
        private var held: CheckedContinuation<Bool, Never>?
        var onChange: () -> Void = {}

        func wait(_ start: Date) async -> Bool {
            let started = await withTaskCancellationHandler {
                await withCheckedContinuation { continuation in
                    held = continuation
                    starts.append(start)
                    onChange()
                }
            } onCancel: {
                Task { @MainActor in self.end(false) }
            }
            if !started {
                cancelled += 1
                onChange()
            }
            return started
        }

        func end(_ started: Bool) {
            held?.resume(returning: started)
            held = nil
        }
    }

    /// Fulfilled once `condition` holds after a change of `gate`.
    private func reached(_ gate: StartGate, _ name: String, _ condition: @escaping () -> Bool) -> XCTestExpectation {
        let reached = expectation(description: name)
        var isDone = false
        gate.onChange = {
            guard !isDone, condition() else { return }
            isDone = true
            reached.fulfill()
        }
        gate.onChange()
        return reached
    }

    private static let startStamp = "2026-12-08T10:00:00Z"

    private func meetingBrief() -> ShortBrief {
        short([line("event", "e1", action: "prepare", reason: "You run it", start: Self.startStamp)])
    }

    func testTheFeedIsReadAgainOnceAtTheMeetingsStart() async throws {
        let gate = StartGate()
        let read = expectation(description: "read again")
        var reads = 0
        var sut = try await pane(meetingBrief())
        sut.waitForStart = { await gate.wait($0) }
        sut.onMeetingStart = {
            reads += 1
            read.fulfill()
        }
        let (window, _) = host(sut)
        defer { window.close() }
        await fulfillment(of: [reached(gate, "waiting") { gate.starts.count == 1 }], timeout: 30)
        XCTAssertEqual(gate.starts, [try XCTUnwrap(ISO8601DateFormatter().date(from: Self.startStamp))])
        XCTAssertEqual(reads, 0, "nothing is read before the start")
        gate.end(true)
        await fulfillment(of: [read], timeout: 30)
        XCTAssertEqual(reads, 1)
        XCTAssertEqual(gate.starts.count, 1, "the same start is not waited for again")
    }

    /// The brief lost its meeting, or the pane went: the wait goes with it.
    func testTheWaitEndsWithTheMeetingOrThePane() async throws {
        for paneGoes in [false, true] {
            let name = paneGoes ? "the pane" : "the meeting"
            let gate = StartGate()
            var reads = 0
            var sut = try await pane(meetingBrief())
            sut.waitForStart = { await gate.wait($0) }
            sut.onMeetingStart = { reads += 1 }
            let (window, view) = host(sut)
            defer { window.close() }
            await fulfillment(of: [reached(gate, "\(name): waiting") { gate.starts.count == 1 }], timeout: 30)
            sut.short = short([line("target", "4")])
            view.rootView = paneGoes ? AnyView(EmptyView()) : AnyView(sut)
            view.layoutSubtreeIfNeeded()
            await fulfillment(of: [reached(gate, "\(name): cancelled") { gate.cancelled == 1 }], timeout: 30)
            for _ in 0..<10 { await Task.yield() }
            XCTAssertEqual(reads, 0, name)
            XCTAssertEqual(gate.starts.count, 1, name)
        }
    }

    /// What the app does at the start: one more read of the feed.
    func testTheRereadAsksTheTowerOnce() async throws {
        let tower = FeedCaseTransport(serving: try briefFeed(meetingBrief()), pool: manager.dbPool)
        try tower.seedFolders()
        let vm = await strip(tower)
        let before = tower.feedReads
        tower.feedOverride = try briefFeed(short(sentence: "nothing_urgent"))
        await vm.rereadBrief()
        XCTAssertEqual(tower.feedReads, before + 1)
        XCTAssertEqual(vm.shortBrief(of: Self.today)?.lines, [])
    }
}
