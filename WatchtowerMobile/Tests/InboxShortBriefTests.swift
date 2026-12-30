import SwiftUI
import WatchtowerInterface
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The short brief on the phone (docs/superpowers/specs/2026-12-30-short-brief-design.md): the lines Go sends, where
/// each button goes, a target open in place, and "What else happened" over the full brief.
@MainActor
final class InboxShortBriefTests: XCTestCase {
    private typealias Seed = DemoSeed.Inbox

    /// 2026-12-08, 12:00 UTC.
    private let now = Date(timeIntervalSince1970: 1_796_731_200)

    override func setUp() {
        super.setUp()
        HostedStack.setAccessibilityAutomation(true)
    }

    override func tearDown() {
        HostedStack.setAccessibilityAutomation(false)
        super.tearDown()
    }

    // MARK: - Go's cases

    private struct File: Decodable { let cases: [Case] }

    private struct Case: Decodable {
        struct Shown: Decodable {
            struct Line: Decodable, Equatable {
                let title: String
                let reason: String
                let button: String?
            }

            let sentence: String?
            let lines: [Line]?
        }

        let name: String
        let tz: String
        let short: ShortBrief?
        let shown: Shown?
    }

    /// Go's own cases, which the Mac's tests read too: the same lines, reasons and buttons, and each button opens
    /// something once the phone holds the record.
    func testShortBriefMatchesTheMac() throws {
        let repo = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        let url = repo.appendingPathComponent("internal/inboxfeed/testdata/short_brief_cases.json")
        let cases = try JSONDecoder().decode(File.self, from: Data(contentsOf: url)).cases
        var drawn = 0
        for item in cases {
            guard let short = item.short, let shown = item.shown else { continue }
            let zone = try XCTUnwrap(TimeZone(identifier: item.tz), item.name)
            let lines = models(short.lines, records(holding: short.lines), timeZone: zone)
            XCTAssertEqual(lines.map { Case.Shown.Line(title: $0.title, reason: $0.reason, button: $0.button) }, shown.lines, item.name)
            XCTAssertEqual(ShortBriefText.sentence(short), shown.sentence, item.name)
            for line in lines {
                XCTAssertEqual(line.destination != nil, line.button != nil, "\(item.name): \(line.id)")
                XCTAssertNil(line.note, item.name)
            }
            XCTAssertEqual(InboxBriefFolds().rest.isOpen(short), short.restOpen, item.name)
            drawn += lines.count
        }
        XCTAssertGreaterThan(cases.count, 70)
        XCTAssertGreaterThan(drawn, 60)
    }

    // MARK: - Where each button goes

    func testEveryButtonOpensItsRecord() throws {
        let row = InboxRefRowModel(facts: message(7), platform: .phone, grants: .all)
        let ticket = try XCTUnwrap(URL(string: "https://acme.example.com/browse/DEMO-12"))
        let expected: [(BriefLine, String, InboxBriefDestination)] = [
            (Seed.briefLine("A", "R", .reply, .inboxItem, "7"), "Reply", .reply(cardID: "waiting", row: row)),
            (Seed.briefLine("A", "R", .open, .inboxItem, "7"), "Open", .row(cardID: "waiting", key: "inbox_item:7")),
            (Seed.briefLine("A", "R", .open, .track, "8"), "Open", .row(cardID: "tracks", key: "track:8")),
            (Seed.briefLine("A", "R", .open, .workbench, "9"), "Open", .workbench(9)),
            (Seed.briefLine("A", "R", .open, .issue, "DEMO-12", link: ticket.absoluteString), "Open", .link(ticket)),
            (Seed.briefLine("A", "R", .prepare, .event, "e1"), "Prepare", .event("e1")),
            (Seed.briefLine("A", "R", .open, .target, "5"), "Open", .details)
        ]
        for (line, button, destination) in expected {
            let model = try XCTUnwrap(models([line], records(holding: [line])).first)
            XCTAssertEqual(model.button, button, model.id)
            XCTAssertEqual(model.destination, destination, model.id)
        }
    }

    func testDestinationsUseTheAppsOwnScreens() throws {
        let center = InboxCenter.detached()
        let ticket = try XCTUnwrap(URL(string: "https://acme.example.com/browse/DEMO-12"))
        var opened: [URL] = []
        var toggles = 0
        func go(_ destination: InboxBriefDestination) -> AppNavigation {
            let navigation = AppNavigation()
            destination.open(center: center, navigation: navigation, sheetTab: .inbox, openURL: { opened.append($0) }, toggle: { toggles += 1 })
            return navigation
        }

        let row = InboxRefRowModel(facts: message(7), platform: .phone, grants: .all)
        guard case let .reply(request)? = go(.reply(cardID: "waiting", row: row)).sheet[.inbox] else { return XCTFail("the reply sheet") }
        XCTAssertEqual(request.cardID, "waiting")
        XCTAssertEqual(request.row, row)

        XCTAssertEqual(go(.row(cardID: "tracks", key: "track:8")).inboxPath, NavigationPath([InboxRoute.row(cardID: "tracks", row: "track:8")]))
        XCTAssertEqual(go(.event("e1")).inboxPath, NavigationPath([CalendarRoute.event("e1")]))

        let workbench = go(.workbench(9))
        XCTAssertEqual(workbench.tab, .workbench)
        XCTAssertEqual(workbench.workbenchPath, [.workbench(WorkbenchRoute(id: 9))])

        XCTAssertTrue(go(.link(ticket)).inboxPath.isEmpty)
        XCTAssertEqual(opened, [ticket])
        XCTAssertTrue(go(.details).inboxPath.isEmpty)
        XCTAssertEqual(toggles, 1)
    }

    /// A phone that may not type, or a reply already waiting for approval: the message opens instead.
    func testReplyBecomesOpenWhenThisPhoneCannotAnswer() {
        let line = Seed.briefLine("A", "R", .reply, .inboxItem, "7")
        let open = InboxBriefDestination.row(cardID: "waiting", key: "inbox_item:7")
        var held = records(holding: [line])
        held.grants = Grants(permissions: true, typing: false)
        XCTAssertEqual(models([line], held).map(\.button), ["Open"])
        XCTAssertEqual(models([line], held).map(\.destination), [open])

        held = records(holding: [line])
        held.cards[0].refFacts[0].replyWaiting = true
        XCTAssertEqual(models([line], held).map(\.button), ["Open"])
        XCTAssertEqual(models([line], held).map(\.destination), [open])
    }

    /// The hub cut the record off, or its slice has not come: no dead button, but the words History uses.
    func testARecordThePhoneDoesNotHoldSaysWhereToOpenIt() {
        let lines = [
            Seed.briefLine("A", "R", .reply, .inboxItem, "7"), Seed.briefLine("B", "R", .open, .track, "8"),
            Seed.briefLine("C", "R", .prepare, .event, "e1"), Seed.briefLine("D", "R", .open, .workbench, "9"),
            Seed.briefLine("E", "R", .open, .issue, "DEMO-1", link: "not a link")
        ]
        let none = InboxBriefRecords(cards: [], grants: .all, holdsEvent: { _ in false }, holdsWorkbench: { _ in false })
        for line in models(lines, none) {
            XCTAssertNil(line.button, line.id)
            XCTAssertNil(line.destination, line.id)
            XCTAssertEqual(line.note, "Open on the Mac", line.id)
        }
        XCTAssertEqual(models(lines, none).count, 5, "each keeps its words")
        XCTAssertEqual(models([lines[1]], none, host: .server(device: nil)).map(\.note), ["Open on your tower"])
    }

    /// The record closed while the line is on screen: its row left every list of the phone, and so does the line.
    func testALineLeavesWithItsRecord() {
        let lines = [Seed.briefLine("A", "R", .reply, .inboxItem, "7"), Seed.briefLine("B", "R", .open, .target, "5")]
        var held = records(holding: lines)
        held.hidden.hideOnOK("inbox_item:7")
        XCTAssertEqual(models(lines, held).map(\.id), ["target:5"], "answered here")
        held = records(holding: lines)
        held.cards[0].refFacts[0].open = false
        XCTAssertEqual(models(lines, held).map(\.id), ["target:5"], "closed in the feed")
    }

    func testAnUnknownKindHasNoButton() {
        let lines = [
            Seed.briefLine("A", "R", .open, .unknown("parcel"), "1"), Seed.briefLine("B", "R", .unknown("dance"), .target, "2"),
            Seed.briefLine("C", "R", .unknown(""), .issue, "DEMO-1")
        ]
        let drawn = models(lines, records(holding: lines), open: ["target:2"])
        XCTAssertEqual(drawn.map(\.title), ["A", "B", "C"])
        XCTAssertEqual(drawn.map(\.reason), ["R", "R", "R"])
        for line in drawn {
            XCTAssertNil(line.button, line.id)
            XCTAssertNil(line.destination, line.id)
            XCTAssertNil(line.note, line.id)
            XCTAssertNil(line.details, line.id)
        }
    }

    func testATargetOpensInPlace() {
        let line = Seed.briefLine("Finish the budget draft", "Due tomorrow", .open, .target, "5", detail: "With the hiring plan.", due: "2026-12-09")
        let held = records(holding: [line])
        XCTAssertEqual(models([line], held).map(\.button), ["Open"])
        XCTAssertNil(models([line], held).first?.details)
        let open = models([line], held, open: ["target:5"]).first
        XCTAssertEqual(open?.button, "Close")
        XCTAssertEqual(open?.details, .init(text: "With the hiring plan.", due: "Due December 9"))
        XCTAssertEqual(InboxPhoneText.briefDue("2025-12-09", now: now, timeZone: .gmt), "Due December 9, 2025")
        XCTAssertNil(InboxPhoneText.briefDue("", now: now, timeZone: .gmt))
    }

    // MARK: - What else happened (its rule: `ShortBriefRestTests` in WatchtowerInterface)

    /// The owner closed the rest and left; it closed and opened again in feeds nobody saw: the feed's own change
    /// opens it. One opened and closed unseen stays closed.
    func testAFeedOffScreenIsTakenIn() throws {
        func feed(restOpen: Bool) -> Feed {
            let short = ShortBrief(lines: [], waiting: 0, sentence: restOpen ? .unknown("") : .nothingUrgent, restOpen: restOpen)
            return Feed(v: 1, builtAt: "", folders: [], cards: [Seed.legacyBrief(now: now, short: short, dayTitle: "")])
        }
        func isOpen(_ center: InboxCenter) throws -> Bool {
            let short = try XCTUnwrap(center.feed?.cards.first?.legacy?.short)
            return (center.briefFolds[Seed.brief] ?? InboxBriefFolds()).rest.isOpen(short)
        }
        let center = InboxCenter.detached()
        center.apply(feed(restOpen: true))
        XCTAssertEqual(try isOpen(center), true)
        center.apply(feed(restOpen: false))
        XCTAssertEqual(try isOpen(center), false, "nobody saw it open")

        center.apply(feed(restOpen: true))
        if let short = center.feed?.cards.first?.legacy?.short {
            center.briefFolds[Seed.brief, default: InboxBriefFolds()].rest.toggle(short)
        }
        XCTAssertEqual(try isOpen(center), false, "the owner closed it")
        center.apply(feed(restOpen: true))
        XCTAssertEqual(try isOpen(center), false)
        center.apply(feed(restOpen: false))
        center.apply(feed(restOpen: true))
        XCTAssertEqual(try isOpen(center), true)
    }

    /// Another hub's Inbox starts closed, as its Older fold does.
    func testAHubSwitchClosesWhatWasOpen() {
        let center = InboxCenter.detached()
        center.briefFolds[Seed.brief, default: InboxBriefFolds()].toggle(line: "target:431")
        center.resetList()
        XCTAssertTrue(center.briefFolds.isEmpty)
    }

    func testTheDayOverTheLines() {
        var card = Seed.shortBriefCard(now: now)
        card.id = "brief-2026-12-08"
        XCTAssertEqual(InboxBriefHistory.longLabel(card), "Tuesday, December 8")
        card.id = "brief-today"
        card.stamp = "2026-12-08T23:30:00Z"
        XCTAssertEqual(InboxBriefHistory.longLabel(card, timeZone: TimeZone(secondsFromGMT: 3_600) ?? .gmt), "Wednesday, December 9")
    }

    // MARK: - On screen

    private static let plan = "Sign off the 2.0 checklist"

    /// The demo's brief open on the phone, `change`d first.
    private func openBrief(
        _ route: InboxRoute = .card(Seed.brief), typeSize: DynamicTypeSize = .large, _ change: (inout InboxCard) -> Void = { _ in }
    ) async throws -> (AppRoot, HostedStack) {
        let root = try await WorkbenchHostedDemo.root(self)
        let env = root.env
        try await pollBounded(
            { env.inbox.fetched && !env.inbox.briefDays.isEmpty && !env.calendarReplica.snapshot.events.isEmpty }, "the demo's records")
        try apply(change, to: env)
        let host = HostedStack(RootTabView().dynamicTypeSize(typeSize), env: env, linking: root.linking, size: DuoLayoutTests.phone)
        env.navigation.inboxPath = NavigationPath([route])
        return (root, host)
    }

    private func apply(_ change: (inout InboxCard) -> Void, to env: AppEnvironment) throws {
        var feed = try XCTUnwrap(env.inbox.feed)
        let index = try XCTUnwrap(feed.cards.firstIndex { $0.id == Seed.brief })
        change(&feed.cards[index])
        env.inbox.apply(feed)
    }

    private func shows(_ text: String, _ host: HostedStack) -> Bool {
        HostedStack.accessibilityLabels(in: host.window).contains { $0.contains(text) }
    }

    func testNoShortBriefFromAnOlderTowerDrawsTheOldCard() async throws {
        let (_, host) = try await openBrief { $0.legacy?.short = nil }
        defer { host.close() }
        try await DuoLayoutTests.turn(host, "the plan is drawn at once") { self.shows(Self.plan, host) }
        XCTAssertTrue(shows("Plan: 2 of 4 done", host), "its source line")
        XCTAssertTrue(shows(InboxPhoneText.historyHeader, host))
        XCTAssertFalse(shows(ShortBriefText.whatElse, host))
    }

    /// The lines, a target opened in place, the rest opened; a new feed and a fold of the phone keep both open.
    func testWhatTheOwnerOpenedStaysThroughARefreshAndAFold() async throws {
        let (root, host) = try await openBrief()
        defer { host.close() }
        try await DuoLayoutTests.turn(host, "the lines") { self.shows("Answer Colleague A about the release review", host) }
        XCTAssertTrue(shows("You run it, starts at", host))
        XCTAssertTrue(shows(InboxPhoneText.historyHeader, host), "History stays")
        XCTAssertFalse(shows(Self.plan, host), "the full brief is closed")

        let detail = "The draft for the first quarter"
        try await DuoLayoutTests.turn(host, "Open takes the tap") { WorkbenchHostedDemo.activate("Open, Finish the budget draft") }
        try await DuoLayoutTests.turn(host, "the target's details") { self.shows(detail, host) }
        try await DuoLayoutTests.turn(host, "What else happened takes the tap") { WorkbenchHostedDemo.activate(ShortBriefText.whatElse) }
        try await DuoLayoutTests.turn(host, "the plan") { self.shows(Self.plan, host) }

        try apply({ $0.legacy?.short?.lines[1].reason = "Due today" }, to: root.env)
        try await DuoLayoutTests.turn(host, "the new feed is drawn") { self.shows("Due today", host) }
        XCTAssertTrue(shows(detail, host) && shows(Self.plan, host), "both stay open over a new feed")

        host.resize(to: DuoLayoutTests.inner)
        try await DuoLayoutTests.turn(host, "two columns, both still open") {
            root.env.navigation.columnMode == .columns && self.shows(detail, host) && self.shows(Self.plan, host)
        }
        try await DuoLayoutTests.turn(host, "Close takes the tap") { WorkbenchHostedDemo.activate("Close, Finish the budget draft") }
        try await DuoLayoutTests.turn(host, "closed") { !self.shows(detail, host) }
    }

    func testReplyAndPrepareOnScreen() async throws {
        let (root, host) = try await openBrief()
        defer { host.close() }
        let navigation = root.env.navigation
        try await DuoLayoutTests.turn(host, "Prepare takes the tap") {
            WorkbenchHostedDemo.activate("Prepare, Prepare for \"Acme roadmap review\"")
        }
        try await DuoLayoutTests.turn(host, "the meeting's screen") {
            HostedStack.accessibilityIdentifiers(in: host.window).contains(ScreenID.event)
        }
        navigation.inboxPath = NavigationPath([InboxRoute.card(Seed.brief)])
        try await DuoLayoutTests.turn(host, "Reply takes the tap") {
            WorkbenchHostedDemo.activate("Reply, Answer Colleague A about the release review")
        }
        try await DuoLayoutTests.turn(host, "the reply sheet") {
            if case let .reply(request)? = navigation.sheet[.inbox] { request.row.key == "inbox_item:301" } else { false }
        }
    }

    /// The only line's record is closed here: the full brief opens until the next feed, and the fold is not touched.
    func testTheLastLineLeavingOpensTheFullBrief() async throws {
        let sentence = "Nothing is due today."
        let (root, host) = try await openBrief { $0.legacy?.short?.lines.removeLast(2) }
        defer { host.close() }
        try await DuoLayoutTests.turn(host, "the line, the rest closed") {
            self.shows("Answer Colleague A about the release review", host) && !self.shows(Self.plan, host)
        }
        var feed = try XCTUnwrap(root.env.inbox.feed)
        for card in feed.cards.indices {
            for ref in feed.cards[card].refFacts.indices where feed.cards[card].refFacts[ref].id == 301 {
                feed.cards[card].refFacts[ref].open = false
            }
        }
        root.env.inbox.apply(feed)
        try await DuoLayoutTests.turn(host, "the full brief in the line's place") {
            self.shows(Self.plan, host) && !self.shows("Answer Colleague A about the release review", host)
        }
        XCTAssertFalse(shows(sentence, host), "the phone makes up no sentence")
        try await DuoLayoutTests.turn(host, "the header closes it") { WorkbenchHostedDemo.activate(ShortBriefText.whatElse) }
        try await DuoLayoutTests.turn(host, "closed") { !self.shows(Self.plan, host) }
        try await DuoLayoutTests.turn(host, "and opens it") { WorkbenchHostedDemo.activate(ShortBriefText.whatElse) }
        try await DuoLayoutTests.turn(host, "open") { self.shows(Self.plan, host) }

        try apply({ $0.legacy?.short = ShortBrief(lines: [], waiting: 0, sentence: .nothingDue, restOpen: false) }, to: root.env)
        try await DuoLayoutTests.turn(host, "Go's sentence, the rest closed as before") {
            self.shows(sentence, host) && !self.shows(Self.plan, host)
        }
    }

    /// The button sits beside the line, and under it at an accessibility text size.
    func testTheButtonGoesUnderTheLineAtAccessibilitySizes() async throws {
        for size in [DynamicTypeSize.large, .accessibility3] {
            let (_, host) = try await openBrief(typeSize: size)
            defer { host.close() }
            var frames: (line: CGRect, button: CGRect)?
            try await DuoLayoutTests.turn(host, "\(size): the line and its button") {
                guard let line = HostedStack.accessibilityFrame(identified: "inbox.brief.line.target:431", in: host.window),
                      let button = HostedStack.accessibilityFrame(identified: "inbox.brief.button.target:431", in: host.window),
                      !line.isEmpty, !button.isEmpty else { return false }
                frames = (line, button)
                return true
            }
            let (line, button) = try XCTUnwrap(frames)
            if size.isAccessibilitySize {
                XCTAssertGreaterThanOrEqual(button.minY, line.maxY, "\(size): \(line) \(button)")
            } else {
                XCTAssertGreaterThanOrEqual(button.minX, line.maxX, "\(size): \(line) \(button)")
                XCTAssertLessThan(button.minY, line.maxY, "\(size): \(line) \(button)")
            }
        }
    }

    /// No lines and no sentence: the full brief is open from the start.
    func testRestOpenDrawsTheFullBrief() async throws {
        let (_, host) = try await openBrief {
            $0.legacy?.short = ShortBrief(lines: [], waiting: 0, sentence: .unknown(""), restOpen: true)
        }
        defer { host.close() }
        try await DuoLayoutTests.turn(host, "the plan") { self.shows(Self.plan, host) }
        XCTAssertTrue(shows(ShortBriefText.whatElse, host))
    }

    func testADayWithoutLinesSaysTheSentence() async throws {
        let (_, host) = try await openBrief {
            $0.legacy?.short = ShortBrief(lines: [], waiting: 3, sentence: .nothingDue, restOpen: false)
        }
        defer { host.close() }
        try await DuoLayoutTests.turn(host, "the sentence") { self.shows("Nothing is due today. 3 in your Inbox wait for you.", host) }
        XCTAssertFalse(shows(Self.plan, host))
    }

    /// A past day opens from its record with its own lines.
    func testAPastDayDrawsItsOwnLines() async throws {
        let day = try XCTUnwrap(Seed.briefHistory(now: Date()).first?.date)
        let (_, host) = try await openBrief(.briefDay(day))
        defer { host.close() }
        try await DuoLayoutTests.turn(host, "the day's line") { self.shows("Finish the budget draft", host) }
        XCTAssertFalse(shows("Answer Colleague A about the release review", host), "today's lines are not the day's")
        XCTAssertFalse(shows(Self.plan, host))
    }

    // MARK: - Helpers

    private func message(_ id: Int64) -> RefFacts {
        Seed.ref(.inboxItem, id, waits: true, reply: true)
    }

    /// The feed, the calendar and the workbenches that hold every record `lines` name.
    private func records(holding lines: [BriefLine]) -> InboxBriefRecords {
        func refs(_ kind: BriefRefKind, _ make: (Int64) -> RefFacts) -> [RefFacts] {
            lines.filter { $0.refKind == kind }.compactMap { Int64($0.refID).map(make) }
        }
        let cards = [
            Seed.card("waiting", Seed.rootID, .artifact, "Waiting for me", source: "", at: now, refs: refs(.inboxItem, message)),
            Seed.card("tracks", Seed.rootID, .legacy, "Track my threads", source: "", at: now,
                      refs: refs(.track) { Seed.ref(.track, $0, waits: false) })
        ]
        return InboxBriefRecords(cards: cards, grants: .all, holdsEvent: { _ in true }, holdsWorkbench: { _ in true })
    }

    private func models(
        _ lines: [BriefLine], _ records: InboxBriefRecords, open: [String] = [], timeZone: TimeZone = .gmt, host: TowerHost = .mac
    ) -> [InboxBriefLineModel] {
        var folds = InboxBriefFolds()
        for id in open { folds.toggle(line: id) }
        return lines.compactMap { InboxBriefLineModel($0, records: records, folds: folds, timeZone: timeZone, now: now, host: host) }
    }
}
