import XCTest
import GRDB
import SwiftUI
import ViewInspector
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport

/// The Inbox strip's Actions segment and its reaction cheat sheet: inline on
/// an empty strip (with the feature's enable/status line), in the card pane
/// when the "?" card asks for it, rows always from the live dictionary.
@MainActor
final class ActionStripActionsViewTests: XCTestCase {
    private var paths: [String] = []

    override func tearDown() {
        paths.forEach { TestDatabase.cleanup(path: $0) }
        paths = []
        super.tearDown()
    }

    private func makePool(_ seed: (Database) throws -> Void = { _ in }) throws -> DatabasePool {
        let (pool, path) = try TestDatabase.createPool()
        paths.append(path)
        try pool.write(seed)
        return pool
    }

    private func stripVM(_ pool: DatabasePool) async -> ActionStripViewModel {
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner())
        await vm.refresh()
        return vm
    }

    /// The rows the real `ActionStripView` passes in: the AppState-owned
    /// dictionary VM's `cheatSheetRows` over the same DB.
    private func dictionaryRows(_ pool: DatabasePool) async -> [ReactionCheatSheet.Row] {
        let dictionary = ReactionDictionaryViewModel(dbPool: pool)
        await dictionary.refreshAsync()
        return dictionary.cheatSheetRows
    }

    private func view(
        _ vm: ActionStripViewModel,
        rows: [ReactionCheatSheet.Row],
        feature: ReactionCheatSheetView.FeatureState,
        aux: InboxAuxPane? = nil
    ) -> ActionStripActionsView {
        ActionStripActionsView(
            vm: vm,
            cheatSheetRows: rows,
            feature: feature,
            isEnabling: false,
            featureError: nil,
            onEnable: {},
            onOpenSettings: {},
            onOpen: { _ in },
            aux: aux
        )
    }

    func testEmptyStripWithFeatureOffShowsTheCheatSheetAndEnableButton() async throws {
        let pool = try makePool { db in
            try TestDatabase.insertReactionCommandMapping(db, emoji: "pushpin", tool: "brief_context")
        }
        let sut = view(await stripVM(pool), rows: await dictionaryRows(pool), feature: .off)

        XCTAssertNoThrow(try sut.inspect().find(ReactionCheatSheetView.self))
        XCTAssertNoThrow(try sut.inspect().find(button: "Enable Reaction Commands"))
        XCTAssertNoThrow(try sut.inspect().find(text: "Brief me"))
    }

    func testEmptyStripWithFeatureOnShowsTheStatusLineAndNoEnableButton() async throws {
        let pool = try makePool()
        let sut = view(await stripVM(pool), rows: await dictionaryRows(pool), feature: .on(lastCheck: nil))

        XCTAssertNoThrow(try sut.inspect().find(ReactionCheatSheetView.self))
        XCTAssertNoThrow(try sut.inspect().find(text: "Watching your Slack reactions"))
        XCTAssertThrowsError(try sut.inspect().find(button: "Enable Reaction Commands"))
    }

    func testEnableButtonCallsBack() throws {
        var enabled = false
        // Labeled on purpose: a trailing closure would bind to the LAST
        // closure parameter, `onOpenSettings`, not `onEnable`.
        // swiftlint:disable:next trailing_closure
        let sut = ReactionCheatSheetView(rows: [], feature: .off, onEnable: { enabled = true })

        try sut.inspect().find(button: "Enable Reaction Commands").tap()

        XCTAssertTrue(enabled)
    }

    func testNonEmptyStripHidesTheSheetBehindTheHelpButton() async throws {
        // A pending brief_context proposal (Go's case), and :pushpin: mapped to it.
        let pool = try makePool { db in
            try TestDatabase.insertReactionCommandMapping(db, emoji: "pushpin", tool: "brief_context")
        }
        let tower = try FeedCaseTransport.seeded("desktop_actions_view_pending_brief_context", pool: pool)
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner())
        await vm.follow(tower)
        XCTAssertFalse(vm.actionRows.isEmpty, "fixture must produce a non-empty strip")
        let sut = view(vm, rows: await dictionaryRows(pool), feature: .off)

        // The negative finds walk only the card pane: the list panel holds no
        // cheat sheet, and walking it on every miss made this test take minutes.
        let inbox = try sut.inspect().find(viewWithAccessibilityIdentifier: InboxCardPane<EmptyView>.identifier)
        XCTAssertThrowsError(try inbox.find(ReactionCheatSheetView.self), "no inline sheet among real cards")
        XCTAssertThrowsError(try inbox.find(button: "Enable Reaction Commands"))
        // The "?" card's "Which reactions are commands?" opens it in the card pane, over the card.
        let asked = view(vm, rows: await dictionaryRows(pool), feature: .off, aux: .reactionCommands)
        let pane = try asked.inspect().find(viewWithAccessibilityIdentifier: InboxCardPane<EmptyView>.identifier)
        XCTAssertNoThrow(try pane.find(ReactionCheatSheetView.self))
        XCTAssertNoThrow(try pane.find(button: "Enable Reaction Commands"))
    }

    /// One source of truth: a mapping the owner added in Settings (a custom
    /// emoji on an existing tool) is a cheat-sheet row; a disabled one is not.
    func testRowsComeFromTheLiveDictionaryAndOmitDisabledMappings() async throws {
        let pool = try makePool { db in
            try TestDatabase.insertReactionCommandMapping(db, emoji: "rocket", tool: "create_idea")
            try TestDatabase.insertReactionCommandMapping(db, emoji: "eyes", tool: "create_track", enabled: false)
        }
        let sut = view(await stripVM(pool), rows: await dictionaryRows(pool), feature: .on(lastCheck: nil))

        XCTAssertNoThrow(try sut.inspect().find(text: "Save as idea"))
        XCTAssertNoThrow(try sut.inspect().find(text: ":rocket:"))
        XCTAssertThrowsError(try sut.inspect().find(text: "Track this"), "a disabled mapping is omitted")
    }

    /// An empty legacy list (opened from the root, as a route to Messages
    /// does) shows its own empty state; the cheat sheet stays behind the "?" card there.
    func testEmptyLegacyListShowsItsOwnEmptyState() async throws {
        let suite = "ActionStripActionsViewTests.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let vm = ActionStripViewModel(dbPool: try makePool(), cliRunner: FakeCLIRunner(), defaults: defaults)
        await vm.refresh()
        vm.openLegacy(.messages)
        let sut = view(vm, rows: [], feature: .off)

        XCTAssertNoThrow(try sut.inspect().find(text: "No messages waiting"))
        XCTAssertThrowsError(try sut.inspect().find(ReactionCheatSheetView.self))
        let asked = view(vm, rows: [], feature: .off, aux: .reactionCommands)
        XCTAssertNoThrow(try asked.inspect().find(ReactionCheatSheetView.self), "one question of the ? card away")
        XCTAssertNoThrow(try sut.inspect().find(viewWithAccessibilityIdentifier: "inbox.emptyLegacyList"))
    }

    /// Before the first read the Inbox shows a spinner, never "empty" and
    /// the cheat sheet for a moment.
    func testBeforeTheFirstReadNoEmptyStateFlashes() async throws {
        let vm = ActionStripViewModel(dbPool: try makePool(), cliRunner: FakeCLIRunner())
        let sut = view(vm, rows: [], feature: .off)

        XCTAssertNoThrow(try sut.inspect().find(viewWithAccessibilityIdentifier: "inbox.loading"))
        XCTAssertThrowsError(try sut.inspect().find(ReactionCheatSheetView.self))
        XCTAssertThrowsError(try sut.inspect().find(viewWithAccessibilityIdentifier: "actionStrip.cheatSheet"))
        XCTAssertThrowsError(try sut.inspect().find(viewWithAccessibilityIdentifier: "inbox.folderList"))
        XCTAssertThrowsError(try sut.inspect().find(viewWithAccessibilityIdentifier: "inbox.emptyFolder"))

        await vm.refresh()
        XCTAssertThrowsError(try sut.inspect().find(viewWithAccessibilityIdentifier: "inbox.loading"))
        XCTAssertNoThrow(try sut.inspect().find(ReactionCheatSheetView.self), "after the read: the empty root")
    }

    /// The very first read fails: the reason and Try Again in place of the
    /// spinner, which would otherwise never end; Try Again's read lands.
    func testAFailedFirstReadShowsItsErrorNotASpinner() async throws {
        // An artifact the tower lists, so the records read reaches its
        // automation, broken below (a table that reads without its columns).
        let pool = try makePool()
        let tower = try FeedCaseTransport.seeded("desktop_actions_view_one_artifact", pool: pool)
        try await pool.write { db in
            try db.execute(sql: "ALTER TABLE automations RENAME TO automations_kept")
            try db.execute(sql: "CREATE VIEW automations AS SELECT 1 AS unrelated")
        }
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner())
        let sut = view(vm, rows: [], feature: .off)

        // The tower lists the artifact; the first records read fails.
        await vm.follow(tower)

        XCTAssertFalse(vm.hasRead)
        XCTAssertNotNil(vm.firstReadError)
        XCTAssertThrowsError(try sut.inspect().find(viewWithAccessibilityIdentifier: "inbox.loading"))
        XCTAssertNoThrow(try sut.inspect().find(viewWithAccessibilityIdentifier: "inbox.readFailed"))
        XCTAssertNoThrow(try sut.inspect().find(text: "The Inbox could not be read"))
        XCTAssertThrowsError(try sut.inspect().find(ReactionCheatSheetView.self), "never the empty Inbox")

        try await pool.write { db in
            try db.execute(sql: "DROP VIEW automations")
            try db.execute(sql: "ALTER TABLE automations_kept RENAME TO automations")
        }
        try sut.inspect().find(button: "Try Again").tap()
        await vm.refresh()

        XCTAssertTrue(vm.hasRead)
        XCTAssertNil(vm.firstReadError)
        XCTAssertThrowsError(try sut.inspect().find(viewWithAccessibilityIdentifier: "inbox.readFailed"))
        XCTAssertThrowsError(try sut.inspect().find(viewWithAccessibilityIdentifier: "inbox.loading"))
        XCTAssertEqual(vm.outputRows.count, 1, "the read landed")
    }

    /// Asked for, the cheat sheet needs nothing of the Inbox: it shows before the first list and the first read, and
    /// over a read that failed.
    func testTheAskedForCheatSheetWaitsForNoRead() async throws {
        func shows(_ vm: ActionStripViewModel, _ what: String, line: UInt = #line) throws {
            let sut = try view(vm, rows: [], feature: .off, aux: .reactionCommands).inspect()
            XCTAssertNoThrow(try sut.find(ReactionCheatSheetView.self), what, line: line)
            for gone in ["inbox.loading", "inbox.readFailed"] {
                XCTAssertThrowsError(try sut.find(viewWithAccessibilityIdentifier: gone), "\(what): \(gone)", line: line)
            }
        }
        let pool = try makePool()
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner())
        XCTAssertFalse(vm.hasRead)
        try shows(vm, "nothing read")

        let tower = try FeedCaseTransport.seeded("desktop_actions_view_one_artifact", pool: pool)
        let client = TowerClient(transport: tower, clock: ContinuousClock(), restartDaemon: nil, startDaemon: nil)
        vm.attach(InboxFeedLoader(client: client) { FeedRequest() })
        XCTAssertNil(vm.towerFeed)
        try shows(vm, "the feed is not loaded")

        try await pool.write { db in
            try db.execute(sql: "ALTER TABLE automations RENAME TO automations_kept")
            try db.execute(sql: "CREATE VIEW automations AS SELECT 1 AS unrelated")
        }
        await vm.follow(tower)
        XCTAssertNotNil(vm.firstReadError)
        try shows(vm, "the first read failed")
    }

    func testFeatureStateFollowsTheLoadedFeatureList() {
        func info(_ state: String) -> FeatureInfo {
            FeatureInfo(
                id: "reaction-commands", title: "", description: "", tagline: "", benefits: [], icon: "",
                state: state, core: false, parent: "", configKey: "reaction_commands.enabled", cost: "light",
                feedsInto: [], subToggles: []
            )
        }
        XCTAssertEqual(ReactionCheatSheetView.FeatureState.from(features: [], lastCheck: nil), .unknown)
        XCTAssertEqual(ReactionCheatSheetView.FeatureState.from(features: [info("disabled")], lastCheck: "x"), .off)
        XCTAssertEqual(
            ReactionCheatSheetView.FeatureState.from(features: [info("enabled")], lastCheck: "x"),
            .on(lastCheck: "x")
        )
    }

    /// The Messages entry stands in for Waiting for me (before its first
    /// run): its message card, drawn through the legacy split view, has
    /// Reply… for a Slack item (B Task 18).
    func testMessagesStandInCardHasReplyThroughTheLegacySplit() async throws {
        let suite = "ActionStripActionsViewTests.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        // Slack mention 1 with a permalink; Waiting for me's built-in, no run yet.
        let item: Int64 = 1
        let pool = try makePool()
        let tower = try FeedCaseTransport.seeded("desktop_reply_standin_before_first_run", pool: pool)
        let vm = ActionStripViewModel(dbPool: pool, cliRunner: FakeCLIRunner(), defaults: defaults)
        vm.openLegacy(.messages)
        await vm.follow(tower)
        XCTAssertTrue(vm.folderMenu.snapshot.waitingForMe.messagesStandIn)
        vm.selection = .message(Int(item))
        let sut = view(vm, rows: [], feature: .off)

        XCTAssertNoThrow(try sut.inspect().find(InboxMessagePane.self), "the message card is shown")
        XCTAssertNoThrow(try sut.inspect().find(button: "Reply…"))
    }
}
