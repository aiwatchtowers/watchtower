import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The Automations tab (spec §12.1, D12): always on, no feature id.
@MainActor
final class SidebarAutomationsVisibilityTests: XCTestCase {
    func testTabIdentity() {
        XCTAssertEqual(SidebarDestination.automations.title, "Automations")
        XCTAssertEqual(SidebarDestination.automations.icon, "gearshape.2")
        XCTAssertNil(SidebarDestination.automations.requiredFeatures)
        let root = SidebarDestination.rootItems
        let workbench = root.firstIndex(of: .workbench)
        XCTAssertEqual(root.firstIndex(of: .automations), workbench.map { $0 + 1 }, "right after Workbench")
    }

    func testAutomationsAlwaysVisible() {
        XCTAssertTrue(SidebarDestination.automations.isVisible(disabledFeatures: [], connected: .none, modules: .none),
                      "no source gate: recipes read whatever they declare")
        XCTAssertTrue(SidebarDestination.automations.isVisible(disabledFeatures: ["automations"], connected: .none, modules: .none),
                      "an old disabled id means nothing")
        XCTAssertNil(SidebarDestination.fallbackDestination(current: .automations, disabled: [], connected: .none, modules: .none))
    }

    func testBadgeColor() {
        XCTAssertEqual(SidebarView.badgeColor(for: .automations, overdue: false), .orange)
    }

    /// The badge's view model is built on the first-run path too, where the
    /// launch skipped the sidebar (review rule: every path that reveals the surface).
    func testViewModelConstructedOnCompleteOnboardingPath() throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let suite = "SidebarAutomationsVisibilityTests.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let features = FeatureManagerService(runner: FakeCLIRunner(stdout: Data(#"{"features":[]}"#.utf8)))
        let appState = AppState(onboardingDefaults: defaults, featureManager: features)
        appState.wireAppDatabaseOverride = { _ in }
        appState.databaseManager = manager
        XCTAssertNil(appState.automationsViewModel)

        appState.completeOnboarding()
        defer {
            appState.automationsViewModel?.stop()
            appState.stopSidebarCounts()
        }

        let vm = try XCTUnwrap(appState.automationsViewModel)
        appState.completeOnboarding()
        XCTAssertTrue(appState.automationsViewModel === vm, "built once, so in-flight state survives")
    }

    func testOpenAutomationRunNavigates() throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let suite = "SidebarAutomationsVisibilityTests.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let features = FeatureManagerService(runner: FakeCLIRunner(stdout: Data(#"{"features":[]}"#.utf8)))
        let appState = AppState(onboardingDefaults: defaults, featureManager: features)
        appState.wireAppDatabaseOverride = { _ in }
        appState.databaseManager = manager
        appState.completeOnboarding()
        defer {
            appState.automationsViewModel?.stop()
            appState.stopSidebarCounts()
        }

        appState.openAutomationRun(automationID: 4, runID: 9)

        XCTAssertEqual(appState.selectedDestination, .automations)
        XCTAssertEqual(appState.automationsViewModel?.selectedID, 4)
        XCTAssertEqual(appState.automationsViewModel?.expandedRuns, [9])
    }

    /// The "turned off" notice (#584) of a built-in the daemon stopped (AUTO-08)
    /// opens the automation's `.card`, which renders `BuiltinAutomationCard`
    /// for a built-in row: its **Turn On** goes through `setBuiltinEnabled` →
    /// `resumeStoppedBuiltin` (`features enable`), never `automations enable`
    /// (refused for a built-in; AppStateBuiltinAutomationsTests).
    func testDisabledNoticeOfABuiltinOpensItsBuiltinCard() throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let id = try manager.dbPool.write { db -> Int64 in
            try db.execute(sql: """
                INSERT INTO automations (slug, scope, path, name, trigger_kind, trigger_spec, origin, builtin_id,
                    enabled, disabled_reason)
                VALUES ('morning-brief', 'personal', 'builtin:morning-brief', 'Morning brief', 'sync',
                    '{"sync":"morning_brief"}', 'builtin', 'morning-brief', 0, 'runaway script — check and re-enable')
                """)
            // No disabled_at: the app's failure watch would post a real
            // notification from the test process; the click is driven below.
            return db.lastInsertedRowID
        }
        let suite = "SidebarAutomationsVisibilityTests.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let features = FeatureManagerService(runner: FakeCLIRunner(stdout: Data(#"{"features":[]}"#.utf8)))
        let appState = AppState(onboardingDefaults: defaults, featureManager: features)
        appState.wireAppDatabaseOverride = { _ in }
        appState.databaseManager = manager
        appState.completeOnboarding()
        defer {
            appState.automationsViewModel?.stop()
            appState.stopSidebarCounts()
        }

        // What a click on the notice does (NotificationDelegate.routeAutomationRun
        // with the notice's AutomationRunNotifier.userInfo), without the window.
        let target = try XCTUnwrap(NotificationDelegate.automationRunTarget(
            AutomationRunNotifier.userInfo(automationID: id, runID: 7)))
        appState.openAutomationRun(automationID: target.automationID, runID: target.runID)

        XCTAssertEqual(appState.selectedDestination, .automations)
        let vm = try XCTUnwrap(appState.automationsViewModel)
        guard case let .card(shown) = vm.panel else { return XCTFail("panel = \(vm.panel), want the card") }
        XCTAssertEqual(shown, id)
    }

    /// New Automation… in a workbench's menu (spec 2026-10-20 §4, A2): the
    /// tab opens the New panel with that workbench's scope fixed.
    func testNewAutomationForWorkbenchNavigates() throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let suite = "SidebarAutomationsVisibilityTests.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let features = FeatureManagerService(runner: FakeCLIRunner(stdout: Data(#"{"features":[]}"#.utf8)))
        let appState = AppState(onboardingDefaults: defaults, featureManager: features)
        appState.wireAppDatabaseOverride = { _ in }
        appState.databaseManager = manager
        appState.completeOnboarding()
        defer {
            appState.automationsViewModel?.stop()
            appState.stopSidebarCounts()
        }

        let workbench = try manager.dbPool.write { db -> Workbench in
            let id = try TestDatabase.insertWorkbench(db, name: "acme", folder: "/tmp/acme")
            return try XCTUnwrap(Workbench.fetchOne(db, sql: "SELECT * FROM projects WHERE id = ?", arguments: [id]))
        }

        appState.newAutomation(forWorkbench: workbench)

        XCTAssertEqual(appState.selectedDestination, .automations)
        XCTAssertEqual(appState.automationsViewModel?.panel, .new(AutomationNewFlow(
            fixedScope: .workbench(id: workbench.id, name: "acme", folder: "/tmp/acme"))))
    }

    /// Another surface (an Inbox card) opens the editor on a recipe text in
    /// a scope: a fresh new draft starting from that text.
    func testOpenAutomationDraftShowsTheEditor() throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let suite = "SidebarAutomationsVisibilityTests.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let features = FeatureManagerService(runner: FakeCLIRunner(stdout: Data(#"{"features":[]}"#.utf8)))
        let appState = AppState(onboardingDefaults: defaults, featureManager: features)
        appState.wireAppDatabaseOverride = { _ in }
        appState.databaseManager = manager
        appState.completeOnboarding()
        defer {
            appState.automationsViewModel?.stop()
            appState.stopSidebarCounts()
        }

        appState.openAutomationDraft(text: "---\nname: Digest\n---\n", scope: .personal)

        XCTAssertEqual(appState.selectedDestination, .automations)
        guard case let .editor(.newDraft(contextID, scope, startText)) = appState.automationsViewModel?.panel else {
            return XCTFail("the editor opens on a new draft")
        }
        XCTAssertFalse(contextID.isEmpty)
        XCTAssertEqual(scope, .personal)
        XCTAssertEqual(startText, "---\nname: Digest\n---\n")
    }

    /// A `save_automation` proposal's **Open Draft** (ask #1985): the new
    /// draft it opens carries the proposal (row, file, pinned hash, text),
    /// handed to the editor under the draft's context id.
    func testOpenSaveProposalDraftLinksTheProposal() throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let suite = "SidebarAutomationsVisibilityTests.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let features = FeatureManagerService(runner: FakeCLIRunner(stdout: Data(#"{"features":[]}"#.utf8)))
        let appState = AppState(onboardingDefaults: defaults, featureManager: features)
        appState.wireAppDatabaseOverride = { _ in }
        appState.databaseManager = manager
        appState.completeOnboarding()
        defer {
            appState.automationsViewModel?.stop()
            appState.stopSidebarCounts()
        }
        let args = #"{"slug":"digest","path":"/acme/automations/digest.md","is_new":true,"#
            + #""existing_content_hash":"","recipe_text":"---\nname: Digest\n---\n"}"#
        let model = SaveAutomationCardModel(action: AgentAction(row: Row([
            "id": 41, "tool": "save_automation", "args_json": args, "reason": "r", "status": "pending", "turn_id": "t1"
        ])))

        appState.openSaveProposalDraft(model)

        guard case let .editor(.newDraft(contextID, scope, startText)) = appState.automationsViewModel?.panel else {
            return XCTFail("the editor opens on a new draft")
        }
        XCTAssertEqual(scope, .personal)
        XCTAssertEqual(startText, "---\nname: Digest\n---\n")
        XCTAssertEqual(appState.automationEditorCenter?.pendingNewProposals[contextID], model.proposalLink)
        XCTAssertEqual(model.proposalLink.actionID, 41)
    }

    /// An edit proposal over a saved automation: **Open Draft** opens the
    /// editor on it with the proposal's text and hands the editor the
    /// proposal, installed once that text is adopted.
    func testOpenSaveProposalDraftOverASavedAutomationLinksTheProposal() throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let appState = try makeAutomationsAppState(manager)
        defer {
            appState.automationsViewModel?.stop()
            appState.stopSidebarCounts()
        }
        let id = try manager.dbPool.write { try TestDatabase.insertAutomation($0) }
        let model = Self.editProposal()

        appState.openSaveProposalDraft(model)

        XCTAssertEqual(appState.automationsViewModel?.panel,
                       .editor(.existing(id, startText: model.recipeText)))
        XCTAssertEqual(appState.automationEditorCenter?.pendingEditProposals[id], model.proposalLink)
    }

    /// **Open Draft** while a confirm (or save) of that automation runs:
    /// refused with a message, the editor not opened, nothing linked. The
    /// press is made from inside the held confirm (no gate to wait on).
    func testOpenSaveProposalDraftWhileTheAutomationIsBusyIsRefused() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let runner = ProbingConfirmRunner()
        let appState = try makeAutomationsAppState(manager, runner: runner)
        defer {
            appState.automationsViewModel?.stop()
            appState.stopSidebarCounts()
        }
        if appState.actionStripViewModel == nil {
            appState.initActionStrip(dbPool: manager.dbPool, cliRunner: FakeCLIRunner(stdout: Data()))
        }
        let id = try await manager.dbPool.write { try TestDatabase.insertAutomation($0) }
        let center = try XCTUnwrap(appState.automationEditorCenter)
        let seen = OpenProbe()
        runner.setOnConfirm { [weak appState, weak center] in
            guard let appState, let center else { return }
            let before = appState.automationsViewModel?.panel
            appState.openSaveProposalDraft(Self.editProposal())
            seen.ran = true
            seen.error = appState.actionStripViewModel?.lastError
            seen.panelUnchanged = appState.automationsViewModel?.panel == before
            seen.linked = center.pendingEditProposals[id] != nil
        }

        await center.confirmForeign(id, shownHash: "h1", contentHash: "c1")

        XCTAssertTrue(seen.ran, "the open was pressed while the confirm ran")
        XCTAssertEqual(seen.error, AutomationEditorCenter.proposalWhileSaving)
        XCTAssertTrue(seen.panelUnchanged, "the editor is not opened")
        XCTAssertFalse(seen.linked)
    }

    /// An AppState through onboarding, its Automations wired.
    private func makeAutomationsAppState(
        _ manager: DatabaseManager,
        runner: (any CLIRunnerProtocol)? = nil
    ) throws -> AppState {
        let suite = "SidebarAutomationsVisibilityTests.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        addTeardownBlock { defaults.removePersistentDomain(forName: suite) }
        let features = FeatureManagerService(runner: FakeCLIRunner(stdout: Data(#"{"features":[]}"#.utf8)))
        let appState = AppState(onboardingDefaults: defaults, featureManager: features)
        appState.automationsRunnerOverride = runner
        appState.wireAppDatabaseOverride = { _ in }
        appState.databaseManager = manager
        appState.completeOnboarding()
        return appState
    }

    /// A pending edit proposal of `TestDatabase.insertAutomation`'s file.
    private static func editProposal() -> SaveAutomationCardModel {
        let args = #"{"slug":"digest","path":"/tmp/acme/automations/digest.md","is_new":false,"#
            + #""existing_content_hash":"c1","recipe_text":"---\nname: Digest\n---\nnew\n"}"#
        return SaveAutomationCardModel(action: AgentAction(row: Row([
            "id": 44, "tool": "save_automation", "args_json": args, "reason": "r", "status": "pending", "turn_id": "t1"
        ])))
    }

    /// One list (Built in, Personal, workbenches): the segmented section
    /// picker and the Reactions / Tracks sections are gone (C3), and the
    /// Slack pointer and the cheat sheet select the Reactions built-in.
    func testAutomationsHasNoSectionPicker() throws {
        let automations = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .appendingPathComponent("Sources/Views/Automations")
        let view = try String(contentsOf: automations.appendingPathComponent("AutomationsView.swift"), encoding: .utf8)
        for gone in ["KitSegmentedPicker", "automations.section", "ReactionsSectionView", "TracksSectionView",
                     "tracksVisible"] {
            XCTAssertFalse(view.contains(gone), "AutomationsView still has \(gone)")
        }
        for file in ["ReactionsSectionView.swift", "TracksSectionView.swift"] {
            XCTAssertFalse(FileManager.default.fileExists(atPath: automations.appendingPathComponent(file).path), file)
        }

        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let id = try manager.dbPool.write { db -> Int64 in
            try db.execute(sql: """
                INSERT INTO automations (slug, scope, path, name, trigger_kind, trigger_spec, origin, builtin_id, enabled)
                VALUES ('reactions', 'personal', 'builtin:reactions', 'Reactions', 'sync', '{"sync":"reactions"}',
                    'builtin', 'reactions', 1)
                """)
            return db.lastInsertedRowID
        }
        let suite = "SidebarAutomationsVisibilityTests.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        defer { defaults.removePersistentDomain(forName: suite) }
        let features = FeatureManagerService(runner: FakeCLIRunner(stdout: Data(#"{"features":[]}"#.utf8)))
        let appState = AppState(onboardingDefaults: defaults, featureManager: features)
        appState.wireAppDatabaseOverride = { _ in }
        appState.databaseManager = manager
        appState.completeOnboarding()
        defer {
            appState.automationsViewModel?.stop()
            appState.stopSidebarCounts()
        }
        appState.automationsViewModel?.refresh()

        appState.openBuiltinAutomation(BuiltinAutomationCard.reactionsID)

        XCTAssertEqual(appState.selectedDestination, .automations)
        XCTAssertEqual(appState.automationsViewModel?.selectedID, id)
        XCTAssertEqual(appState.automationsViewModel?.panel, .card(id))
        XCTAssertEqual(ReactionCheatSheetView.editLabel, "Edit reaction commands in Automations…")
    }
}

/// What a press made inside a fake saw.
@MainActor
private final class OpenProbe {
    var ran = false
    var error: String?
    var panelUnchanged = false
    var linked = true
}

/// A CLI that runs `onConfirm` on the main actor while `automations
/// confirm` is in flight; everything else answers empty.
private final class ProbingConfirmRunner: CLIRunnerProtocol, @unchecked Sendable {
    private let lock = NSLock()
    private var onConfirm: (@MainActor @Sendable () -> Void)?

    func setOnConfirm(_ probe: @escaping @MainActor @Sendable () -> Void) {
        lock.withLock { onConfirm = probe }
    }

    func run(args: [String]) async throws -> Data {
        if args.count > 1, args[1] == "confirm", let probe = lock.withLock({ onConfirm }) {
            await probe()
        }
        return Data()
    }

    func run(args: [String], timeout _: TimeInterval) async throws -> Data { try await run(args: args) }
    func run(args: [String], stdin _: Data) async throws -> Data { try await run(args: args) }
}
