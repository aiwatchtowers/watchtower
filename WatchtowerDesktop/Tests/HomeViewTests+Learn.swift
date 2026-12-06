import XCTest
import SwiftUI
import ViewInspector
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// Learn Watchtower on Home (Home switches spec, "4 · Learn Watchtower"): the
/// block while it has unseen cards; every card seen, the block gives way to
/// a link at the end of the links line and row 3 is Numbers left, Watchman
/// right (D14); a failed catalog shows neither.
@MainActor
extension HomeViewTests {
    private static let learnCards = [
        LearnCard(id: "inbox", title: "Title inbox", text: "Text inbox.", area: .communication, level: .basics,
                  kind: .feature, since: "0.24.0", action: "nav:inbox"),
        LearnCard(id: "ideas", title: "Title ideas", text: "Text ideas.", area: .planning, level: .basics,
                  kind: .feature, since: "0.24.0", action: "nav:ideas")
    ]

    private static func learnPage(_ learn: LearnSelection?, showsLearnAll: Bool = false) -> HomeContent {
        let snapshot = HomeSnapshot(
            gettingReady: .hidden, firstSync: nil,
            feed: HomeFeedBuilder.feed(HomeFeedData(), now: Date(), calendar: .current),
            links: [
                HomeLinkRow(kind: .briefing, title: "Briefing", status: nil, highlighted: false, link: .briefing(id: 7)),
                HomeLinkRow(kind: .catchUp, title: "Catch-Up", status: nil, highlighted: false, link: .catchUp)
            ],
            numbers: HomeNumbers())
        return HomeContent(snapshot: snapshot, today: Date(), onLink: { _ in }, onHideGettingReady: {}, learn: learn,
                           showsLearnAll: showsLearnAll)
    }

    private static func linkTitles(_ page: HomeContent) throws -> [String] {
        try page.inspect().find(LinksZoneView.self).findAll(ViewType.Button.self).map {
            try $0.labelView().text().string()
        }
    }

    func testLearnShownNoLink() throws {
        let page = Self.learnPage(LearnSelector.select(LearnSelectorInput(catalog: LearnCatalog(cards: Self.learnCards))))
        XCTAssertNoThrow(try page.inspect().find(LearnZoneView.self))
        XCTAssertEqual(try Self.linkTitles(page), ["Briefing", "Catch-Up"], "no link while the block shows")
    }

    func testLearnHiddenShowsLink() throws {
        let seen = Dictionary(uniqueKeysWithValues: Self.learnCards.map { ($0.id, LearnSeenHow.gotIt) })
        let selection = LearnSelector.select(LearnSelectorInput(catalog: LearnCatalog(cards: Self.learnCards), seen: seen))
        XCTAssertTrue(selection.home.isEmpty)
        let page = Self.learnPage(selection)
        XCTAssertThrowsError(try page.inspect().find(LearnZoneView.self), "every card seen: no block")
        XCTAssertEqual(try Self.linkTitles(page).last, "Learn Watchtower")
        // Row 3 without Learn: Numbers left, Watchman right (D14).
        XCTAssertNoThrow(try page.inspect().find(NumbersZoneView.self))
        XCTAssertNoThrow(try page.inspect().find(WatchmanHomeRow.self))
        let frames = HomeGridLayout.frames(
            width: 1_000, spacing: 20,
            heights: HomeGridHeights(
                waiting: 300, workbench: nil, dayFloor: 300, dayNatural: 300, learn: nil, watchman: 60, numbers: 120))
        let numbers = try XCTUnwrap(frames[.numbers])
        let watchman = try XCTUnwrap(frames[.watchman])
        XCTAssertEqual(numbers.minX, 0)
        XCTAssertGreaterThan(watchman.minX, numbers.maxX)
        XCTAssertEqual(numbers.minY, watchman.minY)
    }

    func testFailedCatalogNoBlockNoLink() throws {
        let page = Self.learnPage(nil)
        XCTAssertThrowsError(try page.inspect().find(LearnZoneView.self))
        XCTAssertFalse(try Self.linkTitles(page).contains("Learn Watchtower"))
        // An empty catalog: neither, too.
        let empty = Self.learnPage(LearnSelector.select(LearnSelectorInput(catalog: LearnCatalog(cards: []))))
        XCTAssertThrowsError(try empty.inspect().find(LearnZoneView.self))
        XCTAssertFalse(try Self.linkTitles(empty).contains("Learn Watchtower"))
    }

    // MARK: - See all, one sheet on the page

    private static func selection(seen ids: [String]) -> LearnSelection {
        let seen = Dictionary(uniqueKeysWithValues: ids.map { ($0, LearnSeenHow.gotIt) })
        return LearnSelector.select(LearnSelectorInput(catalog: LearnCatalog(cards: learnCards), seen: seen))
    }

    /// Opened from the link (every card seen), Show again brings a card back
    /// and the block returns: the sheet stays, with its Done.
    func testSeeAllSurvivesShowAgainFromTheLink() throws {
        let allSeen = Self.learnPage(Self.selection(seen: ["inbox", "ideas"]), showsLearnAll: true)
        XCTAssertNoThrow(try allSeen.inspect().find(LearnAllSheet.self))
        let afterShowAgain = Self.learnPage(Self.selection(seen: ["ideas"]), showsLearnAll: true)
        XCTAssertNoThrow(try afterShowAgain.inspect().find(LearnZoneView.self), "the block is back")
        let sheet = try afterShowAgain.inspect().find(LearnAllSheet.self)
        XCTAssertNoThrow(try sheet.find(button: "Done").tap())
        XCTAssertNoThrow(try sheet.find(button: "Show again"))
    }

    /// Opened from the block, Got it on the last unseen card hides the block:
    /// the sheet stays open.
    func testSeeAllSurvivesTheLastGotIt() throws {
        let oneLeft = Self.learnPage(Self.selection(seen: ["inbox"]), showsLearnAll: true)
        XCTAssertNoThrow(try oneLeft.inspect().find(LearnZoneView.self))
        XCTAssertNoThrow(try oneLeft.inspect().find(LearnAllSheet.self).find(button: "Got it"))
        let afterGotIt = Self.learnPage(Self.selection(seen: ["inbox", "ideas"]), showsLearnAll: true)
        XCTAssertThrowsError(try afterGotIt.inspect().find(LearnZoneView.self), "the block hid")
        XCTAssertNoThrow(try afterGotIt.inspect().find(LearnAllSheet.self).find(button: "Done"))
    }

    /// Closed until See all, whichever entry shows.
    func testSeeAllClosedByDefault() throws {
        XCTAssertThrowsError(try Self.learnPage(Self.selection(seen: [])).inspect().find(LearnAllSheet.self))
        XCTAssertThrowsError(try Self.learnPage(Self.selection(seen: ["inbox", "ideas"])).inspect().find(LearnAllSheet.self))
    }
}
