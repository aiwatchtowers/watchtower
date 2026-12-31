import GRDB
import SwiftUI
import ViewInspector
import XCTest
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerInterface
import WatchtowerTestSupport

/// The Older fold of Track my threads and Idea finder (the fresh start,
/// D140): what has nothing new since the Inbox was cleared, as Go marks it
/// (`LegacyItem.older`). Its rows still carry unread local records here, as
/// after a clearing.
@MainActor
final class InboxOlderFoldTests: XCTestCase {
    private var pool: DatabasePool!
    private var path = ""
    private var suite = ""
    private var tracks: [Int] = []
    private var ideas: [Int] = []
    private static let now = AutomationDates.parse("2026-11-16T12:00:00Z") ?? .distantPast

    override func setUp() async throws {
        (pool, path) = try TestDatabase.createPool()
        suite = "InboxOlderFoldTests.\(UUID().uuidString)"
        (tracks, ideas) = try await pool.write { db in
            let tracks = try ["Pricing page review", "Hiring plan", "Vendor migration", "Old server"].map {
                Int(try TestDatabase.insertTrack(db, text: $0, hasUpdates: true))
            }
            for track in tracks {
                try db.execute(
                    sql: "INSERT INTO track_events (track_id, summary, created_at) VALUES (?, 'news', '2026-11-16T10:00:00Z')",
                    arguments: [track])
            }
            try db.execute(sql: "UPDATE tracks SET dismissed_at = '2026-10-18T10:00:00Z' WHERE id = ?", arguments: [tracks[3]])
            let ideas = try ["Weekly metrics digest", "Merge the two trackers"].map {
                Int(try TestDatabase.insertIdea(db, title: $0, essence: "Essence of \($0)"))
            }
            return (tracks, ideas)
        }
    }

    override func tearDown() async throws {
        UserDefaults().removePersistentDomain(forName: suite)
        pool = nil
        TestDatabase.cleanup(path: path)
    }

    /// The strip over a feed of `root`.
    private func strip(_ root: [TestInboxFeeds.Entry]) async throws -> ActionStripViewModel {
        // The folders first: the feed is built over them.
        try FeedCaseTransport(serving: InboxListFeeds.feed(cards: []), pool: pool).seedFolders()
        let tower = try FeedCaseTransport(serving: TestInboxFeeds.feed(pool, root: root), pool: pool)
        let now = Self.now
        // Labeled: the init's last closure is findCLI, not the clock.
        // swiftlint:disable trailing_closure
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner(),
                                      defaults: try XCTUnwrap(UserDefaults(suiteName: suite)), clock: { now })
        // swiftlint:enable trailing_closure
        await vm.followWriting(tower)
        return vm
    }

    /// Track 1 has news, 2 and 3 are old, 4 is stopped; idea 1 waits, 2 is old.
    private func afterClearing() async throws -> ActionStripViewModel {
        try await strip([
            .tracks([Int64(tracks[0])], stopped: [Int64(tracks[3])], older: [Int64(tracks[1]), Int64(tracks[2])]),
            .ideas([], awaiting: [Int64(ideas[0])], older: [Int64(ideas[1])])
        ])
    }

    private func pane(_ vm: ActionStripViewModel) -> InboxLegacyListPane<EmptyView> {
        InboxLegacyListPane(
            vm: vm,
            proposalCard: { MacAgentActionCard(action: $0, inFlight: false, onApprove: {}, onReject: {}, onRetry: {}) },
            onCardAction: { _ in }, now: Self.now, emptyList: EmptyView.init)
    }

    private func titles(_ vm: ActionStripViewModel) -> [String] { vm.sections.map(\.title) }

    /// Older is the last group of both lists, after Stopped, and closed.
    func testOlderGroupIsLastAndClosed() async throws {
        let vm = try await afterClearing()

        vm.openLegacy(.tracks)
        XCTAssertEqual(titles(vm), ["Today", "Stopped · 1", "Older · 2"])
        XCTAssertEqual(vm.sections.last?.items, [], "closed")
        XCTAssertEqual(try pane(vm).inspect().findAll(InboxListRow.self).count, 1, "only the track with news")

        vm.openLegacy(.ideas)
        XCTAssertEqual(titles(vm), ["Waiting for you", "Older · 1"], "an old proposed idea does not wait for the owner")
        XCTAssertEqual(vm.sections.last?.items, [])
    }

    /// Nothing old: no group.
    func testNoOlderGroupWhenEmpty() async throws {
        let vm = try await strip([.tracks([Int64(tracks[0])], stopped: [Int64(tracks[3])]), .ideas([], awaiting: [Int64(ideas[0])])])
        vm.openLegacy(.tracks)
        XCTAssertEqual(titles(vm), ["Today", "Stopped · 1"])
        vm.openLegacy(.ideas)
        XCTAssertEqual(titles(vm), ["Waiting for you"])
    }

    /// Show opens Older alone, its rows unmarked; a row opens as any other;
    /// leaving the card closes the group.
    func testOldRowOpens() async throws {
        let vm = try await afterClearing()
        vm.openLegacy(.tracks)
        let shows = try pane(vm).inspect().findAll(ViewType.Button.self).filter {
            try $0.labelView().text().string() == "Show"
        }
        XCTAssertEqual(shows.count, 2, "Stopped's and Older's")
        try XCTUnwrap(shows.last).tap()

        XCTAssertTrue(vm.showsOlder)
        XCTAssertFalse(vm.showsStopped, "each group opens on its own")
        XCTAssertEqual(vm.sections.last?.items.map(\.id), [.track(tracks[1]), .track(tracks[2])])
        let rows = try pane(vm).inspect().findAll(InboxListRow.self).map { try $0.actualView() }
        XCTAssertEqual(rows.map(\.isOld), [false, true, true])
        XCTAssertNoThrow(try pane(vm).inspect().find(viewWithAccessibilityLabel: "Show Stopped"))
        XCTAssertNoThrow(try pane(vm).inspect().find(viewWithAccessibilityLabel: "Hide Older"))

        await vm.select(.track(tracks[1]))
        let opened = try pane(vm).inspect()
        XCTAssertThrowsError(try opened.find(InboxListRow.self), "the track opens in place of the list")
        XCTAssertNoThrow(try opened.find(button: "‹ Track my threads"))
        await vm.select(nil)
        XCTAssertTrue(vm.showsOlder, "back on the list, still open")

        vm.openLegacy(.ideas)
        XCTAssertFalse(vm.showsOlder, "the card was left")
        vm.openLegacy(.tracks)
        XCTAssertEqual(vm.sections.last?.items, [])
    }

    /// An old row has no dot and no "N new", though its record has both; an
    /// old idea keeps its essence.
    func testOldRowIsUnmarked() async throws {
        let vm = try await afterClearing()
        vm.openLegacy(.tracks)
        vm.showsOlder = true
        let track = try XCTUnwrap(vm.sections.last?.items.first)
        let fresh = InboxListRow.content(track, proposalLabel: nil, now: Self.now)
        XCTAssertTrue(fresh.unread)
        XCTAssertEqual(fresh.preview, "1 new")
        let old = InboxListRow.content(track, proposalLabel: nil, now: Self.now, isOld: true)
        XCTAssertFalse(old.unread)
        XCTAssertEqual(old.preview, "")
        XCTAssertEqual(old.title, "Hiring plan")

        vm.openLegacy(.ideas)
        vm.showsOlder = true
        let idea = try XCTUnwrap(vm.sections.last?.items.first)
        XCTAssertTrue(InboxListRow.content(idea, proposalLabel: nil, now: Self.now).unread)
        let oldIdea = InboxListRow.content(idea, proposalLabel: nil, now: Self.now, isOld: true)
        XCTAssertFalse(oldIdea.unread)
        XCTAssertEqual(oldIdea.preview, "Essence of Merge the two trackers")
    }

    /// A custom watch scanned today with nothing found: the scan moved its
    /// `updated_at`, its last news is Go's stamp, and the row says that.
    func testOldRowTellsItsLastNewsNotItsLastScan() async throws {
        let watch = tracks[1]
        try await pool.write { db in
            try db.execute(sql: "UPDATE track_events SET created_at = '2026-11-02T10:00:00Z' WHERE track_id = ?", arguments: [watch])
            try db.execute(sql: "UPDATE tracks SET updated_at = '2026-11-16T11:40:00Z' WHERE id = ?", arguments: [watch])
        }
        let vm = try await afterClearing()
        vm.openLegacy(.tracks)
        vm.showsOlder = true
        let rows = try pane(vm).inspect().findAll(InboxListRow.self).map { try $0.actualView() }
        let row = try XCTUnwrap(rows.first { $0.item.id == .track(watch) })
        XCTAssertNoThrow(try row.inspect().find(text: "Track · Nov 2"))
    }

    /// The same scan on a watch with news since the clearing, but none today:
    /// it stands under Earlier, and its row says when the news was.
    func testEarlierRowTellsItsLastNewsNotItsLastScan() async throws {
        let watch = tracks[0]
        try await pool.write { db in
            try db.execute(sql: "UPDATE tracks SET updated_at = '2026-11-16T11:40:00Z' WHERE id = ?", arguments: [watch])
        }
        let vm = try await strip([.tracks([Int64(watch)])])
        var feed = try TestInboxFeeds.feed(pool, root: [.tracks([Int64(watch)])])
        let card = try XCTUnwrap(feed.cards.firstIndex { $0.id == "tracks" })
        feed.cards[card].legacy?.items[0].stamp = "2026-11-14T10:00:00Z"
        await vm.showFeed(feed)
        vm.openLegacy(.tracks)
        XCTAssertEqual(titles(vm), ["Earlier"])
        let row = try XCTUnwrap(try pane(vm).inspect().findAll(InboxListRow.self).first).actualView()
        XCTAssertNoThrow(try row.inspect().find(text: "Track · Nov 14"))
    }

    /// A feed read leaves the group as the owner has it, open or closed.
    func testAFeedReadKeepsTheGroupAsItIs() async throws {
        let vm = try await afterClearing()
        let feed = try XCTUnwrap(vm.towerFeed)
        vm.openLegacy(.tracks)
        for isOpen in [false, true] {
            vm.showsOlder = isOpen
            await vm.showFeed(feed)
            XCTAssertEqual(vm.showsOlder, isOpen)
            XCTAssertEqual(vm.sections.last?.items.count, isOpen ? 2 : 0)
        }
    }

    /// Restore on a stopped track with nothing new: Go moves it to Older,
    /// and the track stays on screen, not its neighbour.
    func testARestoredOldTrackStaysOpen() async throws {
        let stopped = [tracks[2], tracks[3]].map(Int64.init)
        let vm = try await strip([.tracks([Int64(tracks[0])], stopped: stopped, older: [Int64(tracks[1])])])
        vm.openLegacy(.tracks)
        vm.showsStopped = true
        await vm.select(.track(tracks[2]))

        await vm.showFeed(try TestInboxFeeds.feed(pool, root: [
            .tracks([Int64(tracks[0])], stopped: [stopped[1]], older: [Int64(tracks[1]), stopped[0]])
        ]))
        XCTAssertEqual(vm.selection, .track(tracks[2]))
        XCTAssertTrue(vm.showsOlder, "its group opens for it")
        XCTAssertNoThrow(try pane(vm).inspect().find(button: "‹ Track my threads"), "the track, not the list")
    }

    /// The Inbox is cleared under an open track or idea: it stays open. A
    /// clearing with nothing old on screen opens no group.
    func testAnOpenItemStaysOpenThroughTheClearing() async throws {
        let before: [TestInboxFeeds.Entry] = [.tracks(tracks.prefix(3).map(Int64.init)), .ideas([], awaiting: ideas.map(Int64.init))]
        let after = try await afterClearing().towerFeed
        let cleared = try XCTUnwrap(after)
        for (list, item) in [(InboxLegacyList.tracks, InboxSelection.track(tracks[1])), (.ideas, .idea(ideas[1]))] {
            let vm = try await strip(before)
            vm.openLegacy(list)
            await vm.select(item)
            await vm.showFeed(cleared)
            XCTAssertEqual(vm.selection, item)
            XCTAssertTrue(vm.showsOlder)
        }
        let vm = try await strip(before)
        vm.openLegacy(.tracks)
        await vm.select(.track(tracks[0]))
        await vm.showFeed(cleared)
        XCTAssertEqual(vm.selection, .track(tracks[0]))
        XCTAssertFalse(vm.showsOlder)
    }

    /// A link to an old track or idea opens the group and selects it; one
    /// to a track with news leaves the group closed.
    func testARouteToAnOldRowOpensTheGroup() async throws {
        let vm = try await afterClearing()
        await vm.open(folder: nil, select: .card(.track(tracks[2])))
        XCTAssertTrue(vm.showsOlder)
        XCTAssertEqual(vm.selection, .track(tracks[2]))

        await vm.open(folder: nil, select: .card(.idea(ideas[1])))
        XCTAssertTrue(vm.showsOlder)
        XCTAssertEqual(vm.selection, .idea(ideas[1]))

        await vm.open(folder: nil, select: .card(.track(tracks[0])))
        XCTAssertFalse(vm.showsOlder)
        XCTAssertEqual(vm.selection, .track(tracks[0]))
    }
}
