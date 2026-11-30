import XCTest
import SwiftUI
import Observation
import ViewInspector
import GRDB
import WatchtowerInterface
@testable import WatchtowerCore
import WatchtowerTestSupport
@testable import WatchtowerDesktop

@MainActor
final class HomeViewTests: XCTestCase {
    private static func card(_ feature: ReadinessFeature, _ title: String, _ readiness: Readiness?) -> GettingReadyCard {
        GettingReadyCard(
            feature: feature, copy: FeatureCardCopy(title: title, whatItIs: "\(title) sentence."), readiness: readiness)
    }

    private static let firstSync = FirstSyncLine(
        title: "Syncing Slack for the last 30 days — usually 3–5 min",
        detail: "Fetching channels · started 1 min ago")

    private func makeContent(
        _ snapshot: HomeSnapshot?,
        today: Date = Date(),
        onLink: @escaping (HomeLink) -> Void = { _ in },
        onHide: @escaping () -> Void = {}
    ) -> HomeContent {
        HomeContent(snapshot: snapshot, today: today, onLink: onLink, onHideGettingReady: onHide)
    }

    private func viewSnapshot(
        _ zone: GettingReadyZone = .hidden,
        firstSync: FirstSyncLine? = nil,
        workbench: [HomeWorkbenchBlock] = [],
        coach: HomeCoachProposal? = nil,
        workbenchFailed: Bool = false,
        links: [HomeLinkRow] = [],
        linksFailed: Bool = false,
        numbers: HomeNumbers? = nil
    ) -> HomeSnapshot {
        HomeSnapshot(
            gettingReady: zone, firstSync: firstSync,
            feed: HomeFeedBuilder.feed(HomeFeedData(), now: Date(), calendar: .current),
            workbench: workbench, coach: coach, workbenchFailed: workbenchFailed,
            links: links, linksFailed: linksFailed, numbers: numbers)
    }

    private func texts(_ view: some View) throws -> [String] {
        try view.inspect().findAll(ViewType.Text.self).map { try $0.string() }
    }

    // MARK: - Header

    func testHeaderShowsHomeAndDate() throws {
        let now = Date()
        let formatter = DateFormatter()
        formatter.locale = Locale(identifier: "en_US_POSIX")
        formatter.dateFormat = "EEEE, MMMM d"
        let view = makeContent(viewSnapshot())
        XCTAssertNoThrow(try view.inspect().find(text: "Home"))
        XCTAssertNoThrow(try makeContent(viewSnapshot(), today: now).inspect().find(text: formatter.string(from: now)))
        // Before the first snapshot: the header and a spinner, no all-clear.
        let loading = makeContent(nil)
        XCTAssertNoThrow(try loading.inspect().find(text: "Home"))
        XCTAssertNoThrow(try loading.inspect().find(ViewType.ProgressView.self))
        XCTAssertThrowsError(try loading.inspect().find(text: "Nothing needs you right now."))
    }

    // MARK: - Background AI (#1886, spec §6.3)

    /// The paused card shows whatever the Getting ready zone does (hidden
    /// here), and its Allow opens the consent screen; the organization's
    /// card has no button.
    func testBackgroundAICardOutsideGettingReady() throws {
        var allowed = 0
        let paused = HomeContent(
            snapshot: viewSnapshot(.hidden), today: Date(), onLink: { _ in }, onHideGettingReady: {},
            onAllowBackgroundAI: { allowed += 1 },
            backgroundAI: HomeBackgroundAICard.make(BackgroundAIConsent.resolve(answer: nil, policy: nil)))
        XCTAssertNoThrow(try paused.inspect().find(text: BackgroundAIConsentCopy.homeTitle))
        try paused.inspect().find(button: BackgroundAIConsentCopy.allowAction).tap()
        XCTAssertEqual(allowed, 1)

        let org = HomeContent(
            snapshot: nil, today: Date(), onLink: { _ in }, onHideGettingReady: {},
            backgroundAI: HomeBackgroundAICard.make(BackgroundAIConsent.resolve(answer: nil, policy: false)))
        XCTAssertNoThrow(try org.inspect().find(text: BackgroundAIConsentCopy.homeOrgBody))
        XCTAssertThrowsError(try org.inspect().find(button: BackgroundAIConsentCopy.allowAction))

        XCTAssertThrowsError(try makeContent(viewSnapshot()).inspect().find(text: BackgroundAIConsentCopy.homeTitle))
    }

    // MARK: - Layout

    /// The columns share the whole width about 60/40 (the mockup's 1.55 : 1).
    func testColumnsSplitTheWidth() {
        let layout = HomeColumnsLayout(spacing: 20)
        XCTAssertEqual(layout.columnWidths(1_040), [620, 400])
        XCTAssertEqual(layout.columnWidths(HomeContent.twoColumnWidth), [535, 345])
    }

    /// The layout takes the width it is offered; nil or an infinite one is
    /// the breakpoint (two columns), and two columns start at 900 pt.
    func testColumnsBreakpoint() {
        XCTAssertEqual(HomeColumnsLayout.layoutWidth(780), 780)
        XCTAssertEqual(HomeColumnsLayout.layoutWidth(1_040), 1_040)
        XCTAssertEqual(HomeColumnsLayout.layoutWidth(nil), 900)
        XCTAssertEqual(HomeColumnsLayout.layoutWidth(.infinity), 900)
        XCTAssertFalse(HomeColumnsLayout.isTwoColumn(899))
        XCTAssertTrue(HomeColumnsLayout.isTwoColumn(900))
        XCTAssertTrue(HomeColumnsLayout.isTwoColumn(1_040))
    }

    /// From the breakpoint up: side by side, each as tall as its content.
    func testColumnsFramesSideBySide() {
        let layout = HomeColumnsLayout(spacing: 20)
        var offered: [CGFloat] = []
        let frames = layout.frames(width: 1_040, count: 2) { index, width in
            offered.append(width)
            return index == 0 ? 600 : 250
        }
        XCTAssertEqual(offered, [620, 400])
        XCTAssertEqual(frames, [CGRect(x: 0, y: 0, width: 620, height: 600), CGRect(x: 640, y: 0, width: 400, height: 250)])
    }

    /// The size the layout reports: two columns as tall as the taller one
    /// from the breakpoint up (nil is the breakpoint), else the stacked
    /// height of both plus the spacing.
    func testColumnsSize() {
        let layout = HomeColumnsLayout(spacing: 20)
        let heights: (Int, CGFloat) -> CGFloat = { index, _ in index == 0 ? 600 : 250 }
        XCTAssertEqual(layout.size(proposedWidth: 780, count: 2, height: heights), CGSize(width: 780, height: 870))
        XCTAssertEqual(layout.size(proposedWidth: 1_040, count: 2, height: heights), CGSize(width: 1_040, height: 600))
        XCTAssertEqual(layout.size(proposedWidth: nil, count: 2, height: heights), CGSize(width: 900, height: 600))
        XCTAssertEqual(layout.size(proposedWidth: 780, count: 0, height: heights), CGSize(width: 780, height: 0))
    }

    /// Below it: one column, feed first, the side column `spacing` under it,
    /// both offered the whole width.
    func testColumnsFramesStackBelowTheBreakpoint() {
        let layout = HomeColumnsLayout(spacing: 20)
        var offered: [CGFloat] = []
        let frames = layout.frames(width: 780, count: 2) { index, width in
            offered.append(width)
            return index == 0 ? 600 : 250
        }
        XCTAssertEqual(offered, [780, 780])
        XCTAssertEqual(frames, [CGRect(x: 0, y: 0, width: 780, height: 600), CGRect(x: 0, y: 620, width: 780, height: 250)])
    }

    // MARK: - Getting ready

    func testGettingReadyShownRendersRowsInOrder() throws {
        let cards = [
            Self.card(.briefing, "Briefing", .waitingForSync(detail: nil)),
            Self.card(.digests, "Digests", .preparing(detail: nil)),
            Self.card(.tracks, "Tracks", .scheduled(.afterCurrentSync))
        ]
        let view = makeContent(viewSnapshot(.shown(cards: cards, sourceRows: [])))
        let all = try texts(view)
        XCTAssertEqual(all.filter(["Briefing", "Digests", "Tracks"].contains), ["Briefing", "Digests", "Tracks"])
        XCTAssertTrue(all.contains("Getting ready"))
        XCTAssertTrue(all.contains("· 0 of 3 ready"))
    }

    func testProgressDetail() {
        XCTAssertEqual(GettingReadyZoneView.progressDetail(ready: 6, of: 11), "6 of 11 ready")
        XCTAssertNil(GettingReadyZoneView.progressDetail(ready: 0, of: 0))
    }

    func testReadyFeaturesAreLinksOnTheReadyLine() throws {
        var tapped: HomeLink?
        let cards = [Self.card(.digests, "Digests", .ready), Self.card(.tracks, "Tracks", .preparing(detail: nil))]
        let view = makeContent(viewSnapshot(.shown(cards: cards, sourceRows: []))) { tapped = $0 }
        XCTAssertNoThrow(try view.inspect().find(text: "Ready"))
        XCTAssertNoThrow(try view.inspect().find(text: "· 1 of 2 ready"))
        XCTAssertThrowsError(try view.inspect().find(text: "Ready — Open"))
        let open = try view.inspect().find(button: "Digests")
        try open.tap()
        XCTAssertEqual(tapped, .feature(.digests))
        XCTAssertEqual(try open.accessibilityLabel().string(), "Open Digests")
    }

    func testPreparingCardShowsReadinessLine() throws {
        let preparing = Readiness.preparing(detail: "Messages · 3/10 channels")
        let cards = [Self.card(.digests, "Digests", preparing), Self.card(.memory, "Memory", nil)]
        let view = makeContent(viewSnapshot(.shown(cards: cards, sourceRows: [])))
        XCTAssertNoThrow(try view.inspect().find(text: FeatureReadiness.line(preparing)))
        // A nil readiness shows no line and is not a ready link.
        XCTAssertThrowsError(try view.inspect().find(button: "Memory"))
        XCTAssertNoThrow(try view.inspect().find(text: "Memory"))
    }

    /// No owner (OWNER-02): the owner-gated card says what to connect, or
    /// which source it waits on, and opens Connections.
    func testOwnerGapCardShowsLineAndOpensConnections() throws {
        for gap in [ReadinessSource.ownerIdentity, .ownerIdentityPending("Jira")] {
            var tapped: HomeLink?
            let cards = [Self.card(.briefing, "Briefing", .needsSource(gap))]
            let view = makeContent(viewSnapshot(.shown(cards: cards, sourceRows: []))) { tapped = $0 }
            XCTAssertNoThrow(try view.inspect().find(text: FeatureReadiness.line(.needsSource(gap))))
            try view.inspect().find(button: "Open Connections").tap()
            XCTAssertEqual(tapped, .connect(gap))
        }
        XCTAssertEqual(FeatureReadiness.line(.needsSource(.ownerIdentityPending("Jira"))), "Waiting for your Jira identity…")
        // Any other card has no such button.
        let other = makeContent(viewSnapshot(.shown(cards: [Self.card(.digests, "Digests", .preparing(detail: nil))], sourceRows: [])))
        XCTAssertThrowsError(try other.inspect().find(button: "Open Connections"))
    }

    /// #575: a card waiting on Slack Digests offers Turn on Slack Digests
    /// (one call to action, no "— Turn on" in the line), with the tabs'
    /// progress, busy and error.
    func testNeedsDigestsCardTurnsOnSlackDigests() throws {
        var tapped: HomeLink?
        let cards = [Self.card(.tracks, "Tracks", .needsDigests)]
        let view = makeContent(viewSnapshot(.shown(cards: cards, sourceRows: []))) { tapped = $0 }
        XCTAssertNoThrow(try view.inspect().find(text: "Needs Slack Digests"))
        try view.inspect().find(button: "Turn on Slack Digests").tap()
        XCTAssertEqual(tapped, .turnOn(featureID: "slack-digests"))

        let busy = HomeContent(
            snapshot: viewSnapshot(.shown(cards: cards, sourceRows: [])), today: Date(),
            digestsTurnOn: DigestsTurnOnState(busy: true, isTurningOn: true), onLink: { _ in }, onHideGettingReady: {})
        XCTAssertTrue(try busy.inspect().find(button: "Turn on Slack Digests").isDisabled())
        XCTAssertNoThrow(try busy.inspect().find(ViewType.ProgressView.self))

        // The restart failed: tracks is scheduled again, the retry stays.
        let failedCards = [Self.card(.tracks, "Tracks", .scheduled(.nextCycle(minutes: 15)))]
        let failed = HomeContent(
            snapshot: viewSnapshot(.shown(cards: failedCards, sourceRows: [])), today: Date(),
            digestsTurnOn: DigestsTurnOnState(error: "boom"), onLink: { tapped = $0 }, onHideGettingReady: {})
        XCTAssertNoThrow(try failed.inspect().find(text: "boom"))
        tapped = nil
        try failed.inspect().find(button: "Try again").tap()
        XCTAssertEqual(tapped, .turnOn(featureID: "slack-digests"))

        // R3: two cards with the same error show it, and its retry, once.
        let both = [
            Self.card(.tracks, "Tracks", .scheduled(.nextCycle(minutes: 15))),
            Self.card(.peopleCards, "People cards", .needsDigests)
        ]
        let once = HomeContent(
            snapshot: viewSnapshot(.shown(cards: both, sourceRows: [])), today: Date(),
            digestsTurnOn: DigestsTurnOnState(error: "boom"), onLink: { _ in }, onHideGettingReady: {})
        XCTAssertEqual(try once.inspect().findAll(ViewType.Text.self) { try $0.string() == "boom" }.count, 1)
        XCTAssertEqual(try once.inspect().findAll(ViewType.Button.self) {
            try $0.labelView().text().string() == "Try again"
        }.count, 1)
        XCTAssertThrowsError(try once.inspect().find(button: "Turn on Slack Digests"))
        XCTAssertEqual(GettingReadyZoneView.digestsOfferingCards(both, DigestsTurnOnState()), [.tracks, .peopleCards])
        XCTAssertEqual(GettingReadyZoneView.digestsOfferingCards(both, DigestsTurnOnState(error: "boom")), [.tracks])

        // Other cards never offer it.
        let other = makeContent(viewSnapshot(.shown(cards: [Self.card(.ideas, "Ideas", .scheduled(.inHours(6)))], sourceRows: [])))
        XCTAssertThrowsError(try other.inspect().find(button: "Turn on Slack Digests"))
    }

    func testFirstSyncLineOnTop() throws {
        let cards = [Self.card(.digests, "Digests", .waitingForSync(detail: nil))]
        let view = makeContent(viewSnapshot(.shown(cards: cards, sourceRows: []), firstSync: Self.firstSync))
        let all = try texts(view)
        let title = try XCTUnwrap(all.firstIndex(of: Self.firstSync.title))
        let detail = try XCTUnwrap(all.firstIndex(of: Self.firstSync.detail))
        let digests = try XCTUnwrap(all.firstIndex(of: "Digests"))
        XCTAssertLessThan(title, detail)
        XCTAssertLessThan(detail, digests)
        // No zone, no line.
        XCTAssertThrowsError(try makeContent(viewSnapshot(.hidden, firstSync: Self.firstSync))
            .inspect().find(text: Self.firstSync.title))
    }

    func testJiraSourceRowText() throws {
        var tapped: HomeLink?
        let rows = [GettingReadySourceRow(source: .jira, features: [.jira])]
        let view = makeContent(viewSnapshot(.shown(cards: [], sourceRows: rows))) { tapped = $0 }
        XCTAssertNoThrow(try view.inspect().find(text: "Connect Jira to get Workload, Blockers, Project Map and Releases"))
        try view.inspect().find(button: "Connect Jira").tap()
        XCTAssertEqual(tapped, .connect(.jira))
        // Two features on one tab name it once; the others by their tab.
        let slack = GettingReadySourceRow(source: .slack, features: [.digests, .streamDigests, .tracks])
        XCTAssertEqual(GettingReadyZoneView.connectLine(slack), "Connect Slack to get Digests and Track my threads")
        let calendar = GettingReadySourceRow(source: .calendar, features: [.calendar])
        XCTAssertEqual(GettingReadyZoneView.connectLine(calendar), "Connect a calendar to get Calendar")
    }

    func testHideButtonCallsHide() throws {
        var hidden = 0
        let cards = [Self.card(.digests, "Digests", .preparing(detail: nil))]
        let view = makeContent(viewSnapshot(.shown(cards: cards, sourceRows: []))) { _ in } onHide: { hidden += 1 }
        try view.inspect().find(button: "Hide").tap()
        XCTAssertEqual(hidden, 1)
    }

    func testAllReadyLine() throws {
        let view = makeContent(viewSnapshot(.allReady))
        XCTAssertNoThrow(try view.inspect().find(text: "Everything's ready"))
        XCTAssertThrowsError(try view.inspect().find(text: "Getting ready"))
        let hidden = makeContent(viewSnapshot(.hidden))
        XCTAssertThrowsError(try hidden.inspect().find(text: "Everything's ready"))
        XCTAssertThrowsError(try hidden.inspect().find(text: "Getting ready"))
    }

    // MARK: - Workbench zone

    private static func session(
        _ id: Int64, title: String, _ kind: SessionSwitcherPresentation.State.Kind
    ) -> SessionAgentStatus {
        SessionAgentStatus(
            sessionID: id, workbenchID: 1, workbenchName: "acme", title: title,
            state: SessionSwitcherPresentation.State(kind: kind, live: true), at: nil)
    }

    /// Open asks through the real query, so the rows are real `OwnerAsk`s.
    private func askRows(_ build: (Database) throws -> Void) throws -> WorkbenchAskRows {
        let db = try TestDatabase.create()
        return try db.write { d in
            try build(d)
            return try OwnerAskQueries.openAsksAllWorkbenches(d)
        }
    }

    private static func coach(_ lines: Int = 1, id: Int64 = 5) -> HomeCoachProposal {
        let after = (1...lines).map { "Line \($0)." }.joined(separator: "\n")
        return HomeCoachProposal(
            proposal: CoachProposalFixture.make(id: id, title: "Specs have no Non-goals", after: after), targetWorkbench: 2)
    }

    private static let coach = coach()

    func testNoBlocksHidesTheZone() throws {
        let all = try texts(makeContent(viewSnapshot()))
        XCTAssertFalse(all.contains("Workbench"))
        XCTAssertFalse(all.contains("Couldn't read Workbench — see the log."))
        // The coach row alone still shows the zone.
        XCTAssertTrue(try texts(makeContent(viewSnapshot(coach: Self.coach))).contains("Workbench"))
    }

    func testWorkbenchBlocksShowSessionsAndAsks() throws {
        let asks = try askRows { d in
            let acme = try TestDatabase.insertWorkbench(d, name: "acme", folder: "/tmp/acme")
            XCTAssertEqual(acme, 1, "the sessions' workbench")
            let api = try TestDatabase.insertWorkbench(d, name: "acme-api", folder: "/tmp/acme-api")
            try TestDatabase.insertOwnerAsk(d, projectID: api, kind: "question", title: "Which date format?")
        }
        let sessions = [
            Self.session(1, title: "Fix login redirect", .working),
            Self.session(2, title: "Export to CSV", .needsApproval)
        ]
        let blocks = HomeWorkbenchBuilder.blocks(sessions: sessions, asks: asks)
        var tapped: [HomeLink] = []
        let view = makeContent(viewSnapshot(workbench: blocks)) { tapped.append($0) }
        let all = try texts(view)
        let order = ["Workbench", "acme", "2 sessions", "Export to CSV", "Needs approval", "Fix login redirect",
                     "Working", "acme-api", "Question", "Which date format?"]
        XCTAssertEqual(Array(all.filter(order.contains).prefix(order.count)), order)

        try view.inspect().find(button: "Export to CSV").tap()
        try view.inspect().find(button: "Which date format?").tap()
        XCTAssertEqual(tapped.first, .workbench(WorkbenchRoute(projectID: 1, pane: .terminal, subjectID: 2)))
        XCTAssertEqual(tapped.last, HomeWorkbenchBuilder.link(for: try XCTUnwrap(asks.rows.first)))
        try view.inspect().find(button: "Open →").tap()
        XCTAssertEqual(tapped.last, .workbenches)
    }

    func testCoachRowIsTheLastRow() async throws {
        let blocks = HomeWorkbenchBuilder.blocks(
            sessions: [Self.session(1, title: "Rate limiter", .readyToCheck)],
            asks: WorkbenchAskRows(rows: [], unreadableIDs: []))
        let decided = expectation(description: "decided")
        var calls: [(Int64, Bool)] = []
        var opened: [Int64] = []
        let view = HomeContent(
            snapshot: viewSnapshot(workbench: blocks, coach: Self.coach), today: Date(), onLink: { _ in },
            onDecideCoach: { id, accept in
                calls.append((id, accept))
                decided.fulfill()
                return nil
            },
            onOpenCoach: { opened.append($0) },
            onHideGettingReady: {})
        let all = try texts(view)
        let rate = try XCTUnwrap(all.firstIndex(of: "Rate limiter"))
        let header = try XCTUnwrap(all.firstIndex(of: "Coach suggests · Session instructions · all workbenches"))
        XCTAssertLessThan(rate, header)
        XCTAssertEqual(Array(all[(header + 1)...].prefix(6)),
                       ["Specs have no Non-goals", "+ Line 1.", "Open in Analytics", "Decline", "Accept", "Watchman"],
                       "the coach row ends the Workbench tile; the Watchman tile follows")
        try view.inspect().find(button: "Open in Analytics").tap()
        XCTAssertEqual(opened, [2])
        try view.inspect().find(button: "Accept").tap()
        await fulfillment(of: [decided], timeout: 2)
        XCTAssertEqual(calls.map(\.0), [5])
        XCTAssertEqual(calls.map(\.1), [true])
    }

    /// Decline asks first: one press runs nothing.
    func testHomeDeclineNeedsConfirmation() async throws {
        var calls: [(Int64, Bool)] = []
        let view = HomeContent(
            snapshot: viewSnapshot(coach: Self.coach), today: Date(), onLink: { _ in },
            onDecideCoach: { id, accept in calls.append((id, accept)); return nil },
            onHideGettingReady: {})
        try view.inspect().find(button: "Decline").tap()
        try await Task.sleep(for: .milliseconds(100))
        XCTAssertTrue(calls.isEmpty)
    }

    /// The "changed" note shows with no row left, and beside a replacement row.
    func testCoachNoteShowsWithAndWithoutARow() throws {
        let note = "That proposal changed — showing the next one"
        let bare = HomeContent(snapshot: viewSnapshot(), today: Date(), onLink: { _ in }, onHideGettingReady: {}, coachNote: note)
        let all = try texts(bare)
        XCTAssertTrue(all.contains("Workbench"), "the zone shows for the note alone")
        XCTAssertTrue(all.contains(note))
        let replaced = HomeContent(
            snapshot: viewSnapshot(coach: Self.coach(1, id: 6)), today: Date(), onLink: { _ in },
            onHideGettingReady: {}, coachNote: note)
        let both = try texts(replaced)
        XCTAssertTrue(both.contains(note))
        XCTAssertTrue(both.contains("Specs have no Non-goals"))
        XCTAssertFalse(try texts(makeContent(viewSnapshot(coach: Self.coach()))).contains(note))
    }

    /// A change over 4 lines shows its first 4 and "…", without Accept.
    func testLongChangeHasNoAccept() throws {
        let view = makeContent(viewSnapshot(coach: Self.coach(6)))
        let all = try texts(view)
        XCTAssertTrue(all.contains("+ Line 4."))
        XCTAssertFalse(all.contains("+ Line 5."))
        XCTAssertTrue(all.contains("…"))
        XCTAssertNoThrow(try view.inspect().find(button: "Open in Analytics"))
        XCTAssertNoThrow(try view.inspect().find(button: "Decline"))
        XCTAssertThrowsError(try view.inspect().find(button: "Accept"))
    }

    func testWorkbenchReadFailedIsSaid() throws {
        let all = try texts(makeContent(viewSnapshot(workbenchFailed: true)))
        XCTAssertTrue(all.contains("Workbench"))
        XCTAssertTrue(all.contains("Couldn't read Workbench — see the log."))
    }

    // MARK: - Links zone

    private static let links = [
        HomeLinkRow(kind: .briefing, title: "Briefing", status: "ready 08:12", highlighted: false, link: .briefing(id: 7)),
        HomeLinkRow(kind: .dayPlan, title: "Day plan", status: "2 of 6 done", highlighted: false,
                    link: .feature(.dayPlan)),
        HomeLinkRow(kind: .catchUp, title: "Catch-Up", status: "new recap", highlighted: true, link: .catchUp),
        HomeLinkRow(kind: .digests, title: "Digests", status: nil, highlighted: false, link: .feature(.digests))
    ]

    func testNoLinksHidesTheLine() throws {
        XCTAssertFalse(try texts(makeContent(viewSnapshot())).contains("Briefing"))
    }

    func testLinksRowsInOrderAndOpen() throws {
        var tapped: [HomeLink] = []
        let view = makeContent(viewSnapshot(links: Self.links)) { tapped.append($0) }
        let order = ["Briefing", "Day plan", "Catch-Up", "Digests"]
        XCTAssertEqual(try texts(view).filter(order.contains), order)
        try view.inspect().find(button: "Catch-Up").tap()
        try view.inspect().find(button: "Day plan").tap()
        XCTAssertEqual(tapped, [.catchUp, .feature(.dayPlan)])
    }

    func testLinksReadFailedIsSaid() throws {
        let all = try texts(makeContent(viewSnapshot(links: Self.links, linksFailed: true)))
        XCTAssertTrue(all.contains("Couldn't read the links — see the log."))
        XCTAssertTrue(all.contains("Briefing"))
    }

    // MARK: - Numbers zone

    func testNumbersShowValuesLeaveOutNilAndDashFailed() throws {
        var numbers = HomeNumbers()
        numbers.messagesToMe = 38
        numbers.messagesSent = 12
        numbers.meetings = 4
        numbers.meetingHours = 3.5
        numbers.plan5h = 41
        numbers.planWeek = 63
        numbers.workbenchCreated = 5
        numbers.workbenchDone = 3
        numbers.meetingsRecorded = 1
        let spend = HomeAISpend(value: "≈ $1.84", tooltip: LLMUsagePresentation.homeAISpendTooltip)
        let all = try texts(NumbersZoneView(numbers: numbers, aiSpend: spend))
        for text in ["Today in numbers", "38 / 12", "messages to me / sent", "4 · 3.5 h", "meetings", "≈ $1.84",
                     "AI spend today", "41% · 63%", "Claude 5 h · week", "5 / 3", "workbench targets new / done", "1",
                     "meeting recorded"] {
            XCTAssertTrue(all.contains(text), text)
        }

        // Sources off: left out; a failed read: "—".
        var sparse = HomeNumbers()
        sparse.meetings = 0
        sparse.meetingHours = 0
        sparse.failed = ["plan5h"]
        let few = try texts(NumbersZoneView(numbers: sparse))
        XCTAssertTrue(few.contains("0"))
        XCTAssertTrue(few.contains("—"))
        XCTAssertTrue(few.contains("Claude 5 h · week"))
        XCTAssertTrue(few.contains("AI spend today"), "AI spend always shows, \"—\" until its read lands")
        XCTAssertFalse(few.contains("messages to me / sent"))
        // Nothing at all: the header still shows.
        XCTAssertTrue(try texts(NumbersZoneView(numbers: HomeNumbers())).contains("Today in numbers"))
    }

    /// No counters on the rows; the header's "N of M ready" is the one
    /// (owner, ask #432).
    func testNoCounterText() throws {
        let cards = [
            Self.card(.digests, "Digests", .ready),
            Self.card(.tracks, "Tracks", .preparing(detail: nil)),
            Self.card(.peopleCards, "People", .waitingForSync(detail: nil)),
            Self.card(.ideas, "Ideas", .scheduled(.inHours(5))),
            Self.card(.memory, "Memory", .error(message: "CLI timed out"))
        ]
        let rows = [GettingReadySourceRow(source: .jira, features: [.jira])]
        let view = makeContent(viewSnapshot(.shown(cards: cards, sourceRows: rows), firstSync: Self.firstSync))
        let counter = try NSRegularExpression(pattern: #"\d+ of \d+"#)
        for text in try texts(view) where text != "· 1 of 5 ready" {
            let range = NSRange(text.startIndex..., in: text)
            XCTAssertNil(counter.firstMatch(in: text, range: range), text)
        }
    }

    // MARK: - H2 (Inbox redesign Task 15, spec §5)

    private static let feedNow = Date(timeIntervalSince1970: 1_800_000_000)

    private static func event(_ id: String, _ title: String, minutes: Double, chip: String = "Meeting") -> FeedEvent {
        let start = feedNow.addingTimeInterval(minutes * 60)
        return FeedEvent(
            id: .event(id), start: start, end: start.addingTimeInterval(1800), title: title, chip: chip,
            prepReady: false, isNext: false, isOngoing: false, link: .calendarEvent(id: id))
    }

    private static func feed(
        later: [FeedEvent] = [],
        due: [FeedDue] = [],
        nextDay: FeedDay? = nil,
        failed: Set<FeedSource> = []
    ) -> HomeFeed {
        HomeFeed(ongoing: nil, laterToday: later, due: due, nextDay: nextDay, failed: failed)
    }

    private func briefZone(
        _ feed: HomeFeed,
        state: HomeBriefState = HomeBriefState(),
        calendar: Calendar = .current,
        onOpenBrief: @escaping (String) -> Void = { _ in },
        onRetry: @escaping (Set<HomeBriefPart>) -> Void = { _ in }
    ) -> HomeBriefZoneView {
        HomeBriefZoneView(
            feed: feed, state: state, onLink: { _ in }, onOpenBrief: onOpenBrief, onRetry: onRetry, calendar: calendar)
    }

    /// The mockup's Inbox (six rows waiting) as Home's Waiting for you reads it.
    private static func mockupWaiting() throws -> HomeWaitingModel {
        HomeWaitingModel(feed: try InboxListFeeds.mockup(), records: [:], now: InboxListFeeds.now)
    }

    private static let emptyWaiting = HomeWaitingModel(
        feed: InboxListFeeds.feed(cards: []), records: [:], now: InboxListFeeds.now)

    private func waitingZone(
        _ waiting: HomeWaitingModel?,
        readFailed: Bool = false,
        onOpen: @escaping (String?, Int?) -> Void = { _, _ in },
        onRetry: @escaping () -> Void = {}
    ) -> HomeWaitingZoneView {
        HomeWaitingZoneView(
            state: HomeWaitingState(waiting: waiting, readFailed: readFailed), onAct: { _ in }, onOpen: onOpen,
            onRetry: onRetry)
    }

    /// Row 1 is Waiting for you (3 fr) then Brief of the day (2 fr), as tall as the taller one.
    func testRowOneIsWaitingThenBrief() throws {
        let snapshot = HomeSnapshot(
            gettingReady: .hidden, firstSync: nil, feed: Self.feed(later: [Self.event("e1", "Release sync", minutes: 20)]))
        let page = HomeContent(
            snapshot: snapshot, today: Self.feedNow, onLink: { _ in }, onHideGettingReady: {},
            inbox: HomeWaitingState(waiting: try Self.mockupWaiting()))
        let all = try texts(page)
        let order = ["Waiting for you", "Create target “Upgrade SDK to 4.2”", "Daily brief", "Release sync"]
        XCTAssertEqual(all.filter(order.contains), order)

        let layout = HomeRowsLayout(shares: [3, 2], spacing: 20)
        XCTAssertEqual(layout.childWidths(1_020, count: 2), [600, 400])
        let frames = layout.frames(width: 1_020, count: 2) { index, _ in index == 0 ? 300 : 180 }
        XCTAssertEqual(frames, [
            CGRect(x: 0, y: 0, width: 600, height: 300), CGRect(x: 620, y: 0, width: 400, height: 300)
        ], "side by side, the shorter one as tall as the taller one")
    }

    /// Up to five rows, each with its primary button, then "N more ›" for
    /// every row past them; the header counts every row that waits.
    func testWaitingShowsFiveThenMore() throws {
        var opened: [String?] = []
        let waiting = try Self.mockupWaiting()
        XCTAssertEqual(waiting.rows.count, 5)
        XCTAssertEqual(waiting.count, 6)
        XCTAssertEqual(waiting.more, 1)
        let zone = waitingZone(waiting) { cardID, _ in opened.append(cardID) }
        let all = try texts(zone)
        XCTAssertTrue(all.contains("· 6"), "\(all)")
        // Ranked as the Inbox's All ranks them (P4): approvals, the reminder, then threads.
        let order = ["Create target “Upgrade SDK to 4.2”", "Save “Weekly mail roundup”", "Page edit “Runbook acme”",
                     "Call the contractor", "Colleague 1 · #release-acme"]
        XCTAssertEqual(all.filter(order.contains), order)
        XCTAssertFalse(all.contains("Colleague 2 · #release-acme"), "the sixth row is behind N more")
        try zone.inspect().find(button: "1 more ›").tap()
        try zone.inspect().find(button: "Inbox ›").tap()
        XCTAssertEqual(opened, [nil, nil], "both open the Inbox")
        XCTAssertEqual(try zone.inspect().findAll(ViewType.Button.self) { try $0.labelView().text().string() == "Reply" }.count, 1)
        XCTAssertNoThrow(try zone.inspect().find(button: "Done"), "the reminder's own Done")
    }

    /// Nothing waiting: one line, and the row is only as tall as that line
    /// or Brief of the day, whichever is taller.
    func testAllClearShrinksRowOne() throws {
        let all = try texts(waitingZone(Self.emptyWaiting))
        XCTAssertTrue(all.contains("All clear — nothing waits for you."))
        XCTAssertFalse(all.contains { $0.hasSuffix("more ›") })
        XCTAssertFalse(all.contains { $0.hasPrefix("· ") }, "no count at zero")
        let layout = HomeRowsLayout(shares: [3, 2], spacing: 20)
        let frames = layout.frames(width: 1_020, count: 2) { index, _ in index == 0 ? 60 : 140 }
        XCTAssertEqual(frames.map(\.height), [140, 140])

        // The all-clear is said once on the page, by Waiting for you.
        let page = HomeContent(
            snapshot: viewSnapshot(numbers: HomeNumbers()), today: Date(), onLink: { _ in }, onHideGettingReady: {},
            inbox: HomeWaitingState(waiting: Self.emptyWaiting))
        XCTAssertEqual(try texts(page).filter { $0 == "All clear — nothing waits for you." }.count, 1)
        XCTAssertThrowsError(try page.inspect().find(text: "Nothing is waiting for you."))
    }

    /// A failed feed read is said with Retry, never as the all-clear (PROJ-01).
    func testWaitingReadFailed() throws {
        var retried = 0
        let zone = waitingZone(nil, readFailed: true) { retried += 1 }
        let all = try texts(zone)
        XCTAssertTrue(all.contains("Couldn't read the Inbox."))
        XCTAssertFalse(all.contains("All clear — nothing waits for you."))
        try zone.inspect().find(button: "Retry").tap()
        XCTAssertEqual(retried, 1)
        // A feed held from before the failure is not shown as current.
        let stale = try texts(waitingZone(Self.emptyWaiting, readFailed: true))
        XCTAssertTrue(stale.contains("Couldn't read the Inbox."))
        XCTAssertFalse(stale.contains("All clear — nothing waits for you."))
    }

    /// Below 900 pt the rows stack: Waiting for you, Brief of the day,
    /// Workbench, Watchman, Numbers, Links.
    func testNarrowWindowStacksInOrder() throws {
        let layout = HomeRowsLayout(shares: [3, 2], spacing: 20)
        var offered: [CGFloat] = []
        let frames = layout.frames(width: 899, count: 2) { index, width in
            offered.append(width)
            return index == 0 ? 300 : 180
        }
        XCTAssertEqual(offered, [899, 899])
        XCTAssertEqual(frames, [CGRect(x: 0, y: 0, width: 899, height: 300), CGRect(x: 0, y: 320, width: 899, height: 180)])
        XCTAssertEqual(HomeRowsLayout(spacing: 20).frames(width: 899, count: 3) { _, _ in 100 }.map(\.minY), [0, 120, 240])

        let night = WatchmanNightCounts(start: Self.feedNow, decided: 4, unsure: 1, waiting: 0)
        let asks = try askRows { d in try TestDatabase.insertWorkbench(d, name: "acme", folder: "/tmp/acme") }
        let snapshot = HomeSnapshot(
            gettingReady: .hidden, firstSync: nil, feed: Self.feed(),
            workbench: HomeWorkbenchBuilder.blocks(sessions: [Self.session(1, title: "Fix login redirect", .working)], asks: asks),
            links: Self.links, numbers: HomeNumbers(), watchman: night)
        let all = try texts(HomeContent(
            snapshot: snapshot, today: Self.feedNow, onLink: { _ in }, onHideGettingReady: {},
            inbox: HomeWaitingState(waiting: Self.emptyWaiting)))
        let order = ["Waiting for you", "Daily brief", "Workbench", WatchmanJournalCopy.homeRow(night), "Today in numbers",
                     "Briefing"]
        XCTAssertEqual(all.filter(order.contains), order)
    }

    /// A row that cannot be decided in the row shows Review, which opens its card.
    func testReviewOpensTheCardInTheInbox() throws {
        var opened: [String?] = []
        let edit = try InboxListFeeds.approval("a10", tool: "edit_confluence_page", title: "Page edit “Runbook acme”")
        let waiting = HomeWaitingModel(feed: InboxListFeeds.feed(cards: [edit]), records: [:], now: InboxListFeeds.now)
        XCTAssertEqual(waiting.rows.map(\.press), [.review])
        let zone = waitingZone(waiting) { cardID, replyTo in
            opened.append(cardID)
            XCTAssertNil(replyTo)
        }
        XCTAssertThrowsError(try zone.inspect().find(button: "Approve"))
        try zone.inspect().find(button: "Review").tap()
        XCTAssertEqual(opened, ["a10"])
    }

    // MARK: - Brief of the day (its meetings and targets; Task 16 adds the brief)

    /// Event times use the builder's calendar zone, not the process's:
    /// 08:20 UTC is 17:20 in UTC+9.
    func testBriefTimesUseTheCalendarZone() throws {
        var tokyo = Calendar(identifier: .gregorian)
        tokyo.timeZone = try XCTUnwrap(TimeZone(secondsFromGMT: 9 * 3600))
        var utc = Calendar(identifier: .gregorian)
        utc.timeZone = try XCTUnwrap(TimeZone(secondsFromGMT: 0))
        let feed = Self.feed(later: [Self.event("e1", "Payments review", minutes: 20)])
        XCTAssertTrue(try texts(briefZone(feed, calendar: tokyo)).contains("17:20"))
        XCTAssertTrue(try texts(briefZone(feed, calendar: utc)).contains("08:20"))
    }

    /// Times reuse one formatter per pattern and calendar; another zone gets its own.
    func testFeedTimeReusesFormatters() throws {
        var tokyo = Calendar(identifier: .gregorian)
        tokyo.timeZone = try XCTUnwrap(TimeZone(secondsFromGMT: 9 * 3600))
        var utc = Calendar(identifier: .gregorian)
        utc.timeZone = try XCTUnwrap(TimeZone(secondsFromGMT: 0))
        let first = FeedTime.formatter("HH:mm", tokyo)
        let again = FeedTime.formatter("HH:mm", tokyo)
        XCTAssertTrue(first === again)
        XCTAssertFalse(first === FeedTime.formatter("HH:mm", utc))
        XCTAssertFalse(first === FeedTime.formatter("EEE", tokyo))
        XCTAssertEqual(FeedTime.string(Self.feedNow, "HH:mm", utc), "08:00")
    }

    func testBriefEmptyAndFailedLines() throws {
        XCTAssertTrue(try texts(briefZone(Self.feed())).contains("Nothing else today."))
        let failed = try texts(briefZone(Self.feed(failed: [.calendar, .targets])))
        XCTAssertEqual(failed.filter { $0 == HomeBriefZoneView.failedLine }.count, 1, "one line for every part")
        XCTAssertFalse(failed.contains("Nothing else today."), "a failed read is never an empty day")
    }

    func testTomorrowTitleNeverToday() throws {
        let monday = FeedDay(title: "Monday", events: [Self.event("e3", "Planning", minutes: 4000)])
        let all = try texts(briefZone(Self.feed(nextDay: monday)))
        XCTAssertTrue(all.contains("Monday"))
        XCTAssertTrue(all.contains("Planning"))
        XCTAssertFalse(all.contains { $0.localizedCaseInsensitiveContains("today") && $0 != "Nothing else today." })
    }

    // MARK: - Brief of the day, tiles, links (Inbox redesign Task 16)

    private static var utc: Calendar {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = TimeZone(identifier: "UTC") ?? .current
        return calendar
    }

    /// `feedNow` is 2027-01-15 08:00 UTC: today's brief card is brief-2027-01-15.
    private static func briefFeed(attention: [(String, String)] = [
        ("acme 2.0 release review", "high"), ("Q1 budget", "high"), ("Read the newsletter", "low")
    ]) throws -> Feed {
        InboxListFeeds.feed(cards: [try InboxListFeeds.todaysBrief(
            date: "2027-01-15", dayTitle: "3 meetings · 2 urgent",
            meetings: [
                ("Release sync", "2027-01-15T10:00:00Z", "2027-01-15T11:00:00Z"),
                ("Contractor call", "2027-01-15T13:45:00Z", "2027-01-15T14:30:00Z"),
                ("1:1 with colleague A", "2027-01-15T13:30:00Z", "2027-01-15T14:00:00Z"),
                ("Write the release notes", "", "")
            ],
            attention: attention)])
    }

    /// No brief yet: the readiness line, then today's meetings and the
    /// targets due from the calendar and the targets. A failed read — the
    /// calendar, the targets or the Inbox — says "Couldn't read today's
    /// plan." with Retry for exactly the parts that failed, and the day is
    /// never drawn as empty.
    func testBriefOfTheDayBeforeBriefAndOnReadFailure() throws {
        XCTAssertEqual(HomeBriefZoneView.readinessLine(.ready, briefingHour: 8), "Brief at 8:00 AM")
        XCTAssertEqual(HomeBriefZoneView.readinessLine(.scheduled(.at(hour: 13, tomorrow: false)), briefingHour: 13),
                       "Brief at 1:00 PM")
        XCTAssertEqual(HomeBriefZoneView.readinessLine(.scheduled(.nextCycle(minutes: 15)), briefingHour: 8),
                       "Brief within ~15 min")
        XCTAssertEqual(HomeBriefZoneView.readinessLine(.off, briefingHour: 8),
                       "The brief is off — turn it on in Settings → Features.")
        XCTAssertEqual(HomeBriefZoneView.readinessLine(.preparing(detail: nil), briefingHour: 8), "Brief: Preparing now")
        XCTAssertNil(HomeBriefZoneView.readinessLine(nil, briefingHour: 8))

        let feed = Self.feed(
            later: [Self.event("e1", "Release sync", minutes: 120)],
            due: [FeedDue(id: 1, title: "Q1 budget", overdue: false), FeedDue(id: 2, title: "Old plan", overdue: true)])
        let before = briefZone(feed, state: HomeBriefState(readiness: "Brief at 8:00 AM"))
        let all = try texts(before)
        let order = ["Daily brief", "Brief at 8:00 AM", "Release sync", "Due today: Q1 budget", "Overdue: Old plan"]
        XCTAssertEqual(all.filter(order.contains), order)
        XCTAssertFalse(all.contains("Nothing else today."))
        XCTAssertThrowsError(try before.inspect().find(button: "Whole brief ›"), "no brief yet")
        XCTAssertThrowsError(try before.inspect().find(text: HomeBriefZoneView.failedLine))

        // The calendar read failed: said once, Retry re-reads the calendar; never an empty day.
        var retried: [Set<HomeBriefPart>] = []
        let calendarFailed = briefZone(
            Self.feed(failed: [.calendar]), state: HomeBriefState(readiness: "Brief at 8:00 AM")) { _ in } onRetry: {
                retried.append($0)
            }
        let failedTexts = try texts(calendarFailed)
        XCTAssertTrue(failedTexts.contains(HomeBriefZoneView.failedLine))
        XCTAssertFalse(failedTexts.contains("Nothing else today."))
        try calendarFailed.inspect().find(button: "Retry").tap()
        XCTAssertEqual(retried, [[.calendar]])

        // The Inbox read failed before any brief: Retry re-reads the Inbox (with the targets that failed too).
        let inboxFailed = briefZone(
            Self.feed(failed: [.targets]), state: HomeBriefState(briefFailed: true)) { _ in } onRetry: {
                retried.append($0)
            }
        XCTAssertFalse(try texts(inboxFailed).contains("Nothing else today."))
        try inboxFailed.inspect().find(button: "Retry").tap()
        XCTAssertEqual(retried.last, [.brief, .targets])

        // With today's brief, a failed calendar read is not the brief's: no error line.
        let brief = try XCTUnwrap(HomeBriefOfTheDay(feed: try Self.briefFeed(), now: Self.feedNow, calendar: Self.utc))
        let withBrief = briefZone(Self.feed(failed: [.calendar]), state: HomeBriefState(brief: brief))
        XCTAssertThrowsError(try withBrief.inspect().find(text: HomeBriefZoneView.failedLine))
        XCTAssertEqual(HomeBriefZoneView.failedParts(Self.feed(failed: [.calendar]), HomeBriefState(brief: brief)), [])
    }

    /// Today's brief: Go's day title, the meetings with their times in the
    /// calendar's zone, what is urgent, and Whole brief ›, which opens the
    /// Inbox on the brief card (Home's `openFromHome`, an owner open that
    /// marks it read). Home derives no conflict: two overlapping meetings
    /// that Go does not call a conflict get no chip.
    func testWholeBriefOpensTheInboxOnTheBrief() throws {
        let brief = try XCTUnwrap(HomeBriefOfTheDay(feed: try Self.briefFeed(), now: Self.feedNow, calendar: Self.utc))
        XCTAssertEqual(brief.cardID, "brief-2027-01-15")
        XCTAssertEqual(brief.dayTitle, "3 meetings · 2 urgent")
        XCTAssertEqual(brief.meetings.map(\.time), ["10:00", "13:30", "13:45"])
        XCTAssertEqual(brief.meetings.map(\.title), ["Release sync", "1:1 with colleague A", "Contractor call"])
        XCTAssertEqual(brief.urgent, ["acme 2.0 release review", "Q1 budget"])

        var opened: [(String?, Int?)] = []
        let page = HomeContent(
            snapshot: HomeSnapshot(gettingReady: .hidden, firstSync: nil, feed: Self.feed()),
            today: Self.feedNow, calendar: Self.utc, onLink: { _ in }, onHideGettingReady: {},
            onOpenInbox: { opened.append(($0, $1)) }, brief: HomeBriefState(brief: brief))
        let all = try texts(page)
        for text in ["· 3 meetings · 2 urgent", "10:00", "Release sync", "Urgent: acme 2.0 release review, Q1 budget"] {
            XCTAssertTrue(all.contains(text), text)
        }
        // 13:30–14:00 and 13:45–14:30 overlap, and the feed carries no conflict for them.
        XCTAssertFalse(all.contains { $0.localizedCaseInsensitiveContains("conflict") }, "\(all)")
        XCTAssertFalse(all.contains("Nothing else today."))
        try page.inspect().find(button: "Whole brief ›").tap()
        XCTAssertEqual(opened.map(\.0), ["brief-2027-01-15"])
        XCTAssertEqual(opened.map(\.1), [nil])

        // The placeholder (no item, no attention) and another day's card are no brief.
        let placeholder = InboxListFeeds.feed(cards: [try InboxListFeeds.todaysBrief(
            date: "2027-01-15", dayTitle: "Your day", meetings: [])])
        XCTAssertNil(HomeBriefOfTheDay(feed: placeholder, now: Self.feedNow, calendar: Self.utc))
        let yesterday = InboxListFeeds.feed(cards: [try InboxListFeeds.todaysBrief(
            date: "2027-01-14", dayTitle: "1 meeting", meetings: [("Sync", "2027-01-14T10:00:00Z", "")])])
        XCTAssertNil(HomeBriefOfTheDay(feed: yesterday, now: Self.feedNow, calendar: Self.utc))
    }

    /// With today's brief, the targets due and overdue still show under it,
    /// and a failed targets read is said with Retry for the targets (Task 15
    /// review: a target due today never vanishes from Home).
    func testBriefShowsTheTargetsDue() throws {
        let brief = try XCTUnwrap(HomeBriefOfTheDay(feed: try Self.briefFeed(), now: Self.feedNow, calendar: Self.utc))
        let feed = Self.feed(due: [FeedDue(id: 1, title: "Q1 budget", overdue: false),
                                   FeedDue(id: 2, title: "Old plan", overdue: true)])
        let all = try texts(briefZone(feed, state: HomeBriefState(brief: brief)))
        let order = ["Release sync", "Urgent: acme 2.0 release review, Q1 budget", "Due today: Q1 budget",
                     "Overdue: Old plan"]
        XCTAssertEqual(all.filter(order.contains), order)

        var retried: [Set<HomeBriefPart>] = []
        let failed = briefZone(Self.feed(failed: [.targets, .calendar]), state: HomeBriefState(brief: brief)) { _ in } onRetry: {
            retried.append($0)
        }
        try failed.inspect().find(button: "Retry").tap()
        XCTAssertEqual(retried, [[.targets]], "the calendar is the brief's own; the targets are drawn")
    }

    /// A brief with attention items and no timed plan item says nothing
    /// about meetings: only Go knows the day had none, so no meetings line.
    func testBriefWithoutMeetingsHasNoMeetingsLine() throws {
        let feed = InboxListFeeds.feed(cards: [try InboxListFeeds.todaysBrief(
            date: "2027-01-15", dayTitle: "1 urgent", meetings: [], attention: [("Q1 budget", "high")])])
        let brief = try XCTUnwrap(HomeBriefOfTheDay(feed: feed, now: Self.feedNow, calendar: Self.utc))
        XCTAssertTrue(brief.meetings.isEmpty)
        let all = try texts(briefZone(Self.feed(), state: HomeBriefState(brief: brief)))
        XCTAssertTrue(all.contains("Urgent: Q1 budget"))
        XCTAssertFalse(all.contains { $0.localizedCaseInsensitiveContains("no meetings") }, "\(all)")
        XCTAssertFalse(all.contains("Nothing else today."))
    }

    /// The three tiles take equal shares and one row height, the tallest's,
    /// and each is at least `HomeTile.minHeight` tall however little it holds.
    func testTilesShareOneHeight() throws {
        let layout = HomeRowsLayout(spacing: 20)
        let frames = layout.frames(width: 1_020, count: 3) { index, _ in [60, 200, 120][index] }
        XCTAssertEqual(frames.map(\.height), [200, 200, 200])
        XCTAssertEqual(frames.map(\.width), [327, 327, 326])

        func height(_ view: some View) -> CGFloat {
            let host = NSHostingView(rootView: view.frame(width: 320))
            return host.fittingSize.height
        }
        XCTAssertEqual(HomeTile.minHeight, 150)
        XCTAssertGreaterThanOrEqual(height(WatchmanHomeRow(counts: nil) {}), HomeTile.minHeight)
        XCTAssertGreaterThanOrEqual(height(NumbersZoneView(numbers: HomeNumbers())), HomeTile.minHeight)
        XCTAssertGreaterThanOrEqual(
            height(WorkbenchZoneView(blocks: [], coach: nil, failed: true, onLink: { _ in },
                                     onDecideCoach: { _, _ in nil }, onOpenCoach: { _ in })),
            HomeTile.minHeight)

        // Watchman's tile shows on a quiet night too: three tiles, never a gap.
        let page = makeContent(HomeSnapshot(
            gettingReady: .hidden, firstSync: nil, feed: Self.feed(), numbers: HomeNumbers()))
        XCTAssertTrue(try texts(page).contains(WatchmanHomeRow.quietLine))
    }

    /// Watchman off (on for no workbench): the tile says what it does and
    /// offers Turn On, which opens Settings → Profile → Watchman; on, it opens
    /// the journal.
    func testWatchmanOffShowsTurnOn() throws {
        var links: [HomeLink] = []
        let off = makeContent(HomeSnapshot(gettingReady: .hidden, firstSync: nil, feed: Self.feed(), watchmanOff: true)) {
            links.append($0)
        }
        XCTAssertTrue(try texts(off).contains(WatchmanHomeRow.offLine))
        XCTAssertThrowsError(try off.inspect().find(button: "Journal ›"))
        try off.inspect().find(button: "Turn On").tap()
        XCTAssertEqual(links, [.watchmanSettings])

        let night = WatchmanNightCounts(start: Self.feedNow, decided: 4, unsure: 1, waiting: 0)
        let on = makeContent(HomeSnapshot(gettingReady: .hidden, firstSync: nil, feed: Self.feed(), watchman: night)) {
            links.append($0)
        }
        XCTAssertThrowsError(try on.inspect().find(button: "Turn On"))
        try on.inspect().find(button: "Journal ›").tap()
        XCTAssertEqual(links, [.watchmanSettings, .watchmanJournal])
    }

    /// Links and Learn are one quiet line under the tiles: Briefing · Day plan
    /// · Catch-Up · Digests · Learn Watchtower, with no zone of their own;
    /// a link's status is its tooltip.
    func testLinksAreOneLine() throws {
        let card = LearnCard(id: "inbox", title: "Title inbox", text: "Text.", area: .communication, level: .basics,
                             kind: .feature, since: "0.24.0")
        let learn = LearnSelector.select(LearnSelectorInput(catalog: LearnCatalog(cards: [card])))
        let line = LinksZoneView(links: Self.links, failed: false, learn: learn) { _ in }
        let row = try line.inspect().find(ViewType.HStack.self)
        let titles = try row.findAll(ViewType.Button.self).map { try $0.labelView().text().string() }
        XCTAssertEqual(titles, ["Briefing", "Day plan", "Catch-Up", "Digests", "Learn Watchtower"])
        let all = try texts(line)
        XCTAssertFalse(all.contains("Links"), "no zone title")
        XCTAssertEqual(try line.inspect().find(button: "Briefing").help().string(), "ready 08:12", "statuses are tooltips")
        XCTAssertFalse(all.contains("Title inbox"), "no Learn cards on Home")

        let page = HomeContent(
            snapshot: viewSnapshot(links: Self.links), today: Date(), onLink: { _ in }, onHideGettingReady: {},
            learn: learn)
        XCTAssertNoThrow(try page.inspect().find(button: "Learn Watchtower"))
        XCTAssertThrowsError(try page.inspect().find(button: "See all →"))
        let withoutLearn = LinksZoneView(links: Self.links, failed: false) { _ in }
        XCTAssertThrowsError(try withoutLearn.inspect().find(button: "Learn Watchtower"))
    }

    // MARK: - Navigation

    /// Coming back to Home shows the snapshot AppState already holds: the
    /// view itself never starts a read.
    func testSwitchingBackShowsSnapshotWithoutRead() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let appState = AppState.isolated()
        appState.databaseManager = manager
        appState.homeCenter.beginReading(pool: manager.dbPool)
        defer { appState.homeCenter.endReading() }

        let landed = expectation(description: "snapshot landed")
        func check() {
            if appState.homeCenter.snapshot != nil {
                landed.fulfill()
                return
            }
            withObservationTracking { _ = appState.homeCenter.snapshot } onChange: {
                Task { @MainActor in check() }
            }
        }
        check()
        await fulfillment(of: [landed], timeout: 5)
        appState.selectedDestination = .targets
        let reads = appState.homeCenter.todayReads

        appState.selectedDestination = .home
        _ = try ViewRenderProbe(size: NSSize(width: 900, height: 700))
            .render(HomeView().environment(appState), NSAppearance(named: .aqua) ?? NSAppearance())
        XCTAssertEqual(appState.homeCenter.todayReads, reads)
        let content = makeContent(appState.homeCenter.snapshot)
        XCTAssertThrowsError(try content.inspect().find(ViewType.ProgressView.self))
    }

    /// Slack Live only (ask #1572): one row with one Connect workspace app
    /// button; a policy that forbids Slack keeps the line, drops the button.
    func testLiveOnlyRowButtonFollowsPolicy() throws {
        var links: [HomeLink] = []
        let row = GettingReadySourceRow(source: .fullSlack, features: [.digests, .tracks])
        let line = GettingReadyZoneView.connectLine(row)
        XCTAssertEqual(line, "Connect your workspace's app to get Digests and Track my threads — Live answers in Chats only.")
        let allowed = makeContent(viewSnapshot(.shown(cards: [], sourceRows: [row]))) { links.append($0) }
        try allowed.inspect().find(button: "Connect workspace app").tap()
        XCTAssertEqual(links, [.connect(.fullSlack)])

        let forbiddenRow = GettingReadySourceRow(source: .fullSlack, features: [.digests], offersConnect: false)
        let forbidden = makeContent(viewSnapshot(.shown(cards: [], sourceRows: [forbiddenRow])))
        XCTAssertNoThrow(try forbidden.inspect().find(text: GettingReadyZoneView.connectLine(forbiddenRow)))
        XCTAssertThrowsError(try forbidden.inspect().find(button: "Connect workspace app"))
    }
}
