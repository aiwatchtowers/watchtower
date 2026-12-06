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

    private static func learnPage(_ learn: LearnSelection?) -> HomeContent {
        let snapshot = HomeSnapshot(
            gettingReady: .hidden, firstSync: nil,
            feed: HomeFeedBuilder.feed(HomeFeedData(), now: Date(), calendar: .current),
            links: [
                HomeLinkRow(kind: .briefing, title: "Briefing", status: nil, highlighted: false, link: .briefing(id: 7)),
                HomeLinkRow(kind: .catchUp, title: "Catch-Up", status: nil, highlighted: false, link: .catchUp)
            ],
            numbers: HomeNumbers())
        return HomeContent(snapshot: snapshot, today: Date(), onLink: { _ in }, onHideGettingReady: {}, learn: learn)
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
}
