import XCTest
import SwiftUI
import ViewInspector
import WatchtowerCore
import WatchtowerTestSupport
@testable import WatchtowerDesktop

/// Each AI-output tab's no-data branch renders the shared `FeatureEmptyState`
/// with the tab's copy, keeping its own content inside. (The Inbox filters'
/// empty lists — the former Briefings, Day Plan, Tracks and Ideas tabs — are
/// pinned in the Inbox tests.) The tab views read
/// `@Environment(AppState.self)`, which ViewInspector can't populate, so
/// these drive the environment-free pieces those views render.
@MainActor
final class EmptyStateTabWiringTests: XCTestCase {
    private var context: EmptyStateContext {
        var context = EmptyStateContext()
        context.readiness = { _ in .scheduled(.nextCycle(minutes: 15)) }
        return context
    }
    private var dbPath = ""

    override func tearDown() {
        if !dbPath.isEmpty { TestDatabase.cleanup(path: dbPath) }
        super.tearDown()
    }

    private func copy(_ destination: SidebarDestination) throws -> EmptyStateCopy {
        try XCTUnwrap(EmptyStateCopyTable.copy(for: destination.rawValue, briefingHour: 8))
    }

    private func assertSharedState<V: View>(
        _ view: V, _ destination: SidebarDestination, file: StaticString = #filePath, line: UInt = #line
    ) throws {
        let copy = try copy(destination)
        XCTAssertNoThrow(try view.inspect().find(text: copy.title), file: file, line: line)
        XCTAssertNoThrow(try view.inspect().find(text: copy.landsHere), file: file, line: line)
        // A tab with no pipeline (Targets, Workbench) has no readiness line.
        guard copy.feature != nil else { return }
        XCTAssertNoThrow(try view.inspect().find(text: "Within ~15 min"), "the readiness line", file: file, line: line)
    }

    func testPeopleEmptyUsesSharedState() throws {
        try assertSharedState(PeopleListView.emptyState(context: context), .people)
    }

    func testDigestsEmptyUsesSharedState() throws {
        XCTAssertEqual(DigestListView.emptyKind(feedIsEmpty: true, visibleIsEmpty: true), .noData)
        try assertSharedState(DigestListView.emptyFeed(.noData, context: context), .digests)

        // Digests exist but the search (or the unread filter) hides them all.
        XCTAssertEqual(DigestListView.emptyKind(feedIsEmpty: false, visibleIsEmpty: true), .noMatches)
        let noMatches = DigestListView.emptyFeed(.noMatches, context: context)
        XCTAssertNoThrow(try noMatches.inspect().find(text: "No matches"))
        XCTAssertThrowsError(try noMatches.inspect().find(text: try copy(.digests).title))
        XCTAssertNil(DigestListView.emptyKind(feedIsEmpty: false, visibleIsEmpty: false))
    }

    func testMemoryEmptyVaultUsesSharedState() throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        dbPath = path
        let vm = MemoryViewModel(dbPool: manager.dbPool)
        XCTAssertFalse(vm.vaultExists)
        try assertSharedState(MemoryView(vm: vm, emptyState: context), .memory)

        // The search-empty state inside an existing vault is unchanged.
        let vault = (path as NSString).deletingLastPathComponent + "/memory"
        try FileManager.default.createDirectory(atPath: vault, withIntermediateDirectories: true)
        vm.searchText = "nothing-matches-this"
        let searching = MemoryView(vm: vm, emptyState: context)
        XCTAssertNoThrow(try searching.inspect().find(text: "No matches"))
        XCTAssertThrowsError(try searching.inspect().find(text: try copy(.memory).title))
    }

    func testCatchUpEmptyKeepsFirstSyncLine() throws {
        var built = false
        let view = CatchUpView.emptyPane(
            firstSync: FirstSyncLine(title: "Syncing Slack…", detail: "Messages · 3/10 channels"),
            context: context
        ) { built = true }
        try assertSharedState(view, .catchUp)
        XCTAssertNoThrow(try view.inspect().find(text: "Syncing Slack…"))
        try view.inspect().find(button: "Build a recap").tap()
        XCTAssertTrue(built)
    }

    // MARK: - Source and work tabs

    private func withReadiness(_ readiness: Readiness) -> EmptyStateContext {
        var context = EmptyStateContext()
        context.readiness = { _ in readiness }
        return context
    }

    /// #575: the Inbox Tracks filter's Turn on, progress and error are Slack
    /// Digests' while it waits on it, and its error and retry stay after a
    /// failed restart moved the state on (review F1).
    func testTracksTabTurnsOnSlackDigests() throws {
        var performed: EmptyStateAction?
        var context = withReadiness(.needsDigests)
        context.isTurningOn = { $0 == "slack-digests" }
        context.perform = { performed = $0 }
        let waiting = TabEmptyState(copyKey: InboxLegacyList.tracks.emptyCopyKey, context: context) {}
        XCTAssertNoThrow(try waiting.inspect().find(text: "Needs Slack Digests"))
        let button = try waiting.inspect().find(button: "Turn on Slack Digests")
        XCTAssertTrue(button.isDisabled(), "progress is keyed by slack-digests")
        XCTAssertNoThrow(try waiting.inspect().find(ViewType.ProgressView.self))

        context = withReadiness(.scheduled(.nextCycle(minutes: 15)))
        context.turnOnError = { $0 == "slack-digests" ? "boom" : nil }
        context.perform = { performed = $0 }
        let failed = TabEmptyState(copyKey: InboxLegacyList.tracks.emptyCopyKey, context: context) {}
        XCTAssertNoThrow(try failed.inspect().find(text: "boom"))
        try failed.inspect().find(button: "Try again").tap()
        XCTAssertEqual(performed, .turnOn(featureID: "slack-digests"))
    }

    func testCalendarEmptyOffersConnect() throws {
        var performed: EmptyStateAction?
        var context = withReadiness(.needsSource(.calendar))
        context.perform = { performed = $0 }
        let view = CalendarEventsView.notConnectedState(context: context) { Text("google") }
        let copy = try copy(.calendar)
        XCTAssertNoThrow(try view.inspect().find(text: copy.title))
        try view.inspect().find(button: "Connect a calendar").tap()
        XCTAssertEqual(performed, .connect(.calendar))
        XCTAssertNoThrow(try view.inspect().find(text: "google"), "the in-place connect options stay")

        // Connected and synced but nothing upcoming: the tab's own line, not "connect".
        let noEvents = CalendarEventsView.noEventsState(context: withReadiness(.ready))
        XCTAssertNoThrow(try noEvents.inspect().find(text: "No upcoming events"))
        let scheduled = withReadiness(.scheduled(.nextCycle(minutes: 15)))
        try assertSharedState(CalendarEventsView.noEventsState(context: scheduled), .calendar)
    }

    func testStatisticsEmptyNoLongerSaysNoData() throws {
        let views: [AnyView] = [
            AnyView(ActivityStatisticsView.emptyState(context: context)),
            AnyView(ChannelStatisticsView.emptyState(context: context)),
            AnyView(UserStatisticsView.emptyState(context: context))
        ]
        for view in views {
            try assertSharedState(view, .statistics)
            XCTAssertThrowsError(try view.inspect().find(text: "No data"))
        }
    }

    func testTargetsEmptyUsesSharedState() throws {
        var created = false
        let view = TargetsListView.emptyState(context: context) { created = true }
        try assertSharedState(view, .targets)
        try view.inspect().find(button: "New target").tap()
        XCTAssertTrue(created)
        XCTAssertNoThrow(try view.inspect().find(text: TargetsListView.reactionHint))
        XCTAssertTrue(TargetsListView.reactionHint.contains("React with an emoji in Slack"))
    }

    func testWorkbenchEmptyOffersAddFolder() throws {
        var added = false
        let view = WorkbenchesView.emptyState(
            hasWorkbenches: false, agentName: "Claude Code", context: context
        ) { added = true }
        let copy = try copy(.workbench)
        XCTAssertNoThrow(try view.inspect().find(text: copy.title))
        try view.inspect().find(button: "Add a folder").tap()
        XCTAssertTrue(added)
        // Workbenches exist, none picked: the tab's own hint.
        let picking = WorkbenchesView.emptyState(hasWorkbenches: true, agentName: "Claude Code", context: context) {}
        XCTAssertThrowsError(try picking.inspect().find(text: copy.title))
        XCTAssertNoThrow(try picking.inspect().find(text: "Pick a folder to start a workbench. Claude Code sets it up from there."))
    }

    func testInboxEmptyKeepsCheatSheet() async throws {
        let (pool, path) = try TestDatabase.createPool()
        dbPath = path
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner())
        // The empty state is drawn once a read has landed (a spinner before).
        await vm.refresh()
        let view = ActionStripActionsView(
            vm: vm, cheatSheetRows: [], feature: .on(lastCheck: nil), isEnabling: false, featureError: nil,
            onEnable: {}, onOpenSettings: {}, onOpen: { _ in }, emptyState: context)
        try assertSharedState(view, .inbox)
        XCTAssertNoThrow(try view.inspect().find(ReactionCheatSheetView.self))
    }
}
