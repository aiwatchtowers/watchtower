import XCTest
import SwiftUI
import ViewInspector
@testable import WatchtowerCore
import WatchtowerTestSupport
@testable import WatchtowerDesktop

/// Home's Learn Watchtower: the block with its cards and the list See all opens.
@MainActor
final class LearnZoneViewTests: XCTestCase {
    private static func card(
        _ id: String,
        _ area: LearnArea,
        level: LearnLevel = .basics,
        kind: LearnKind = .feature,
        since: String = "0.24.0",
        action: String = "",
        requires: String = "",
        page: String = "",
        hotkeyLabel: String = ""
    ) -> LearnCard {
        LearnCard(id: id, title: "Title \(id)", text: "Text \(id).", area: area, level: level, kind: kind,
                  since: since, action: action, requires: requires, page: page, hotkeyLabel: hotkeyLabel)
    }

    private static let cards = [
        card("inbox", .communication, action: "nav:inbox", page: "features/inbox.md"),
        card("ideas", .planning, level: .next, kind: .tip, action: "nav:ideas", requires: "feature:ideas"),
        card("help", .assistant, kind: .shortcut, action: "hotkey:help", hotkeyLabel: "⌘/"),
        card("guide", .setup, level: .power, page: "features/setup.md"),
        card("brand-new", .meetings, since: "0.25.0", action: "chat:Summarise my day")
    ]

    private func selection(seen: [String: LearnSeenHow] = [:], newAfter: LearnVersion? = nil) -> LearnSelection {
        LearnSelector.select(LearnSelectorInput(
            catalog: LearnCatalog(cards: Self.cards), seen: seen, newAfter: newAfter))
    }

    private struct Recorder {
        var primary: [String] = []
        var gotIt: [String] = []
        var showAgain: [String] = []
    }

    private final class Box {
        var value = Recorder()
        var actions: LearnZoneActions {
            LearnZoneActions(
                primary: { self.value.primary.append($0.id) },
                gotIt: { self.value.gotIt.append($0) },
                showAgain: { self.value.showAgain.append($0) })
        }
    }

    private func texts(_ view: some View) throws -> [String] {
        try view.inspect().findAll(ViewType.Text.self).map { try $0.string() }
    }

    /// Home's page with `learn`: the Learn block in row 3 while it has cards (D4).
    private func homePage(learn: LearnSelection?, actions: LearnZoneActions = .none) -> HomeContent {
        let snapshot = HomeSnapshot(
            gettingReady: .hidden, firstSync: nil,
            feed: HomeFeedBuilder.feed(HomeFeedData(), now: Date(), calendar: .current),
            links: [], numbers: nil)
        return HomeContent(
            snapshot: snapshot, today: Date(), onLink: { _ in }, onHideGettingReady: {}, learn: learn, learnActions: actions)
    }

    /// Five areas, one `nav:` card each: the block's three picks all say Show me.
    private static let navCards = [
        card("inbox", .communication, action: "nav:inbox"),
        card("tracks", .tasks, action: "nav:tracks"),
        card("workbench", .development, action: "nav:projects"),
        card("briefing", .planning, action: "nav:briefings"),
        card("setup", .setup, action: "nav:settings")
    ]

    private func navSelection(seen: [String: LearnSeenHow] = [:]) -> LearnSelection {
        LearnSelector.select(LearnSelectorInput(catalog: LearnCatalog(cards: Self.navCards), seen: seen))
    }

    // MARK: - Block

    func testHiddenWithoutASelection() throws {
        let page = homePage(learn: nil)
        XCTAssertFalse(try texts(page).contains("Learn Watchtower"))
        XCTAssertThrowsError(try page.inspect().find(LearnZoneView.self))
    }

    func testBlockShowsThreeCards() throws {
        let selection = navSelection()
        XCTAssertEqual(selection.home.count, 3)
        let block = try homePage(learn: selection).inspect().find(LearnZoneView.self)
        let strings = try block.findAll(ViewType.Text.self).map { try $0.string() }
        for pick in selection.home {
            XCTAssertTrue(strings.contains(pick.card.title), "\(strings)")
            XCTAssertTrue(strings.contains(pick.card.text), "\(strings)")
        }
        XCTAssertTrue(strings.contains("Learn Watchtower"))
        XCTAssertEqual(try block.findAll(ViewType.Button.self) { try $0.labelView().text().string() == "Show me" }.count, 3)
    }

    /// "3 of N new to you", N = total − seen.
    func testHeaderCounts() throws {
        let cards = (1...12).map { Self.card("c\($0)", LearnArea.allCases[$0 % LearnArea.allCases.count], action: "nav:inbox") }
        let seen = Dictionary(uniqueKeysWithValues: cards.prefix(4).map { ($0.id, LearnSeenHow.gotIt) })
        let selection = LearnSelector.select(LearnSelectorInput(catalog: LearnCatalog(cards: cards), seen: seen))
        XCTAssertEqual(selection.home.count, 3)
        XCTAssertEqual(LearnZoneView.detail(selection), "3 of 8 new to you")
        let strings = try texts(LearnZoneView(selection: selection, actions: .none) {})
        XCTAssertTrue(strings.contains { $0.contains("3 of 8 new to you") }, "\(strings)")
    }

    /// One unseen card left: the block still shows it, counts it and its
    /// button works.
    func testOnePickBlock() throws {
        let seen = Dictionary(uniqueKeysWithValues: Self.navCards.dropFirst().map { ($0.id, LearnSeenHow.gotIt) })
        let selection = navSelection(seen: seen)
        XCTAssertEqual(selection.home.map(\.id), ["inbox"])
        let box = Box()
        let page = homePage(learn: selection, actions: box.actions)
        let block = try page.inspect().find(LearnZoneView.self)
        XCTAssertEqual(LearnZoneView.detail(selection), "1 of 1 new to you")
        XCTAssertTrue(try block.findAll(ViewType.Text.self).map { try $0.string() }.contains { $0.contains("1 of 1 new to you") })
        XCTAssertEqual(try block.findAll(LearnBlockCard.self).count, 1)
        try block.find(button: "Show me").tap()
        XCTAssertEqual(box.value.primary, ["inbox"])
    }

    func testShowMeCallsPrimary() throws {
        let box = Box()
        let selection = navSelection()
        let block = LearnZoneView(selection: selection, actions: box.actions) {}
        try block.inspect().findAll(ViewType.Button.self) { try $0.labelView().text().string() == "Show me" }[1].tap()
        XCTAssertEqual(box.value.primary, [selection.home[1].id])
        XCTAssertEqual(box.value.gotIt, [])
    }

    /// The block's button is the Learn screen's own primary: Show me only for
    /// a `nav:` card, the connect / turn-on label otherwise.
    func testButtonLabelFollowsLearnPrimary() throws {
        let cards = [
            Self.card("connect", .communication, action: "connect:jira"),
            Self.card("turn-on", .planning, action: "nav:ideas", requires: "feature:ideas"),
            Self.card("nav", .setup, action: "nav:inbox")
        ]
        let selection = LearnSelector.select(LearnSelectorInput(catalog: LearnCatalog(cards: cards)))
        XCTAssertEqual(Set(selection.home.map(\.id)), ["connect", "turn-on", "nav"])
        let block = LearnZoneView(selection: selection, actions: .none) {}
        func card(_ id: String) throws -> InspectableView<ViewType.View<LearnBlockCard>> {
            try block.inspect().find(LearnBlockCard.self) { try $0.actualView().pick.id == id }
        }
        XCTAssertNoThrow(try card("connect").find(button: "Connect Jira"))
        XCTAssertNoThrow(try card("turn-on").find(button: "Turn on"))
        XCTAssertNoThrow(try card("nav").find(button: "Show me"))
        XCTAssertThrowsError(try card("connect").find(button: "Show me"))
        XCTAssertThrowsError(try card("turn-on").find(button: "Show me"))
        let connect = try XCTUnwrap(selection.home.first { $0.id == "connect" })
        XCTAssertEqual(LearnZoneView.buttonTitle(connect), LearnText.primaryTitle(.connect(source: "jira")))
    }

    /// See all asks Home for its one sheet (`HomeContent` hosts it).
    func testSeeAllCallsTheClosure() throws {
        var opened = 0
        let block = LearnZoneView(selection: navSelection(), actions: .none) { opened += 1 }
        try block.inspect().find(button: "See all ›").tap()
        XCTAssertEqual(opened, 1)
        XCTAssertThrowsError(try block.inspect().find(LearnAllSheet.self), "the block hosts no sheet")
    }

    func testNoGotItOnTheBlock() throws {
        let block = LearnZoneView(selection: navSelection(), actions: .none) {}
        XCTAssertThrowsError(try block.inspect().find(button: "Got it"))
    }

    func testListNewBadgeComesFirst() throws {
        let sheet = LearnAllSheet(selection: selection(newAfter: LearnVersion(major: 0, minor: 24, patch: 0)),
                                  actions: .none) {}
        XCTAssertNoThrow(try sheet.inspect().find(text: "NEW IN 0.25"))
        XCTAssertNoThrow(try sheet.inspect().find(button: "Try in chat"))
    }

    /// An unseen card's Got it and main button call their actions.
    func testListButtonsCallTheirActions() throws {
        let box = Box()
        let sheet = LearnAllSheet(selection: selection(seen: ["guide": .gotIt]), actions: box.actions) {}
        let inbox = try sheet.inspect().find(LearnAllRow.self) { try $0.actualView().pick.id == "inbox" }
        try inbox.find(button: "Open Inbox").tap()
        try inbox.find(button: "Got it").tap()
        XCTAssertEqual(box.value.primary, ["inbox"])
        XCTAssertEqual(box.value.gotIt, ["inbox"])
        let guide = try sheet.inspect().find(LearnAllRow.self) { try $0.actualView().pick.id == "guide" }
        XCTAssertThrowsError(try guide.find(button: "Got it"), "a seen card offers Show again instead")
    }

    /// Card strings carry inline markdown from the guide: rendered, never as
    /// literal asterisks or backticks.
    func testInlineMarkdownRendered() throws {
        let bold = LearnCard(id: "bold", title: "Try `remember this:`", text: "Press **Got it** to hide it.",
                             area: .setup, level: .basics, kind: .tip, since: "0.24.0")
        let selection = LearnSelector.select(LearnSelectorInput(catalog: LearnCatalog(cards: [bold])))
        for strings in [try texts(LearnAllSheet(selection: selection, actions: .none) {})] {
            XCTAssertTrue(strings.contains("Press Got it to hide it."), "\(strings)")
            XCTAssertTrue(strings.contains("Try remember this:"), "\(strings)")
            XCTAssertFalse(strings.contains { $0.contains("**") || $0.contains("`") }, "\(strings)")
        }
        let styled = LearnText.styled("Press **Got it**")
        let boldRun = styled.runs.first { $0.inlinePresentationIntent == .stronglyEmphasized }
        XCTAssertEqual(boldRun.map { String(styled[$0.range].characters) }, "Got it")
        // A lone backtick (a key label) stays as written.
        XCTAssertEqual(String(LearnText.styled("Flip with ⌃`").characters), "Flip with ⌃`")
    }

    func testScreenTitles() {
        XCTAssertEqual(LearnText.primaryTitle(.nav(screen: "projects")), "Open Workbench")
        XCTAssertEqual(LearnText.primaryTitle(.nav(screen: "day-plan")), "Open Day Plan")
        XCTAssertEqual(LearnText.primaryTitle(.nav(screen: "catchUp")), "Open Catch Up")
    }

    // MARK: - See all

    func testSheetSectionsNewFirstThenAreas() {
        let sections = LearnAllSheet.sections(
            selection(seen: ["inbox": .gotIt], newAfter: LearnVersion(major: 0, minor: 24, patch: 0)),
            level: nil, kind: nil)
        XCTAssertEqual(sections.map(\.title),
                       ["New in 0.25", "Communication", "Meetings", "Assistant", "Planning", "Setup"])
        let communication = sections[1]
        XCTAssertEqual(communication.seenCount, 1)
        XCTAssertEqual(communication.total, 1)
    }

    func testSheetFilters() {
        let tips = LearnAllSheet.sections(selection(), level: nil, kind: .tip)
        XCTAssertEqual(tips.map(\.title), ["Planning"])
        let power = LearnAllSheet.sections(selection(), level: .power, kind: nil)
        XCTAssertEqual(power.flatMap(\.rows).map(\.id), ["guide"])
        XCTAssertTrue(LearnAllSheet.sections(selection(), level: .power, kind: .tip).isEmpty)
    }

    func testSheetShowAgainOnSeenRows() throws {
        let box = Box()
        var done = false
        let sheet = LearnAllSheet(selection: selection(seen: ["inbox": .gotIt]), actions: box.actions) { done = true }
        XCTAssertNoThrow(try sheet.inspect().find(text: "1 of 5 seen"))
        XCTAssertNoThrow(try sheet.inspect().find(text: "1 of 1"))
        try sheet.inspect().find(button: "Show again").tap()
        XCTAssertEqual(box.value.showAgain, ["inbox"])
        XCTAssertEqual(try sheet.inspect().findAll(ViewType.Button.self) { try $0.labelView().text().string() == "Show again" }.count, 1)
        try sheet.inspect().find(button: "Done").tap()
        XCTAssertTrue(done)
    }

    /// An in-use card stays listed without Show again (the next read would
    /// record it again).
    func testSheetInUseRowHasNoShowAgain() throws {
        let sheet = LearnAllSheet(selection: selection(seen: ["inbox": .inUse, "guide": .gotIt]), actions: .none) {}
        XCTAssertEqual(try sheet.inspect().findAll(ViewType.Button.self) { try $0.labelView().text().string() == "Show again" }.count, 1)
        let inbox = try sheet.inspect().find(LearnAllRow.self) { try $0.actualView().pick.id == "inbox" }
        XCTAssertNoThrow(try inbox.find(text: "In use"))
        XCTAssertThrowsError(try inbox.find(button: "Show again"))
    }

    func testSheetLevelFilterHidesRows() throws {
        let sheet = LearnAllSheet(selection: selection(), actions: .none, level: .power) {}
        XCTAssertNoThrow(try sheet.inspect().find(text: "Title guide"))
        XCTAssertThrowsError(try sheet.inspect().find(text: "Title inbox"))
    }
}
