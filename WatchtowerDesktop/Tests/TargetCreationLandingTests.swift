import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Where Create and Brainstorm lead (quiet start, part 3, "After Create"): the
/// table, the Targets list, the digest's line and the Brainstorm button of a
/// target's page.
@MainActor
final class TargetCreationLandingTests: XCTestCase {
    // MARK: - Fixtures

    private func makeTarget(
        _ manager: DatabaseManager,
        text: String = "Prepare the client demo",
        intent: String = "",
        status: String = "todo"
    ) throws -> Target {
        let id = try manager.dbPool.write { db in
            try TargetQueries.create(db, text: text, intent: intent, periodStart: "2026-08-01",
                                     periodEnd: "2026-08-31", status: status)
        }
        return try XCTUnwrap(fetchTarget(manager, id: id))
    }

    private func fetchTarget(_ manager: DatabaseManager, id: Int) throws -> Target? {
        try manager.dbPool.read { db in try TargetQueries.fetchByID(db, id: id) }
    }

    private func makeCenter(_ manager: DatabaseManager, service: any AIServiceProtocol) -> TargetBriefCenter {
        let center = TargetBriefCenter()
        center.watchPause = { await Task.yield() }
        center.makeChatVM = { target in
            let conversationID = try await manager.dbPool.write { db in
                try ChatConversationQueries.create(
                    db, title: "Task", contextType: "target", contextID: String(target.id)
                ).id
            }
            return TargetChatViewModel(
                target: target, viewModel: TargetsViewModel(dbManager: manager, tower: manager.fakeTower),
                dbManager: manager, conversationID: conversationID, aiService: service
            )
        }
        return center
    }

    /// What the page passes as `saveIntent`: the view model's write, and its
    /// reason when it failed.
    private func save(with viewModel: TargetsViewModel, _ target: Target) -> (String) async -> String? {
        { intent in
            await viewModel.updateIntent(target, to: intent) ? nil : (viewModel.errorMessage ?? "not saved")
        }
    }

    // MARK: - The table

    /// One case per row and column of the spec's "After Create" table.
    func testLandingAfterCreateAndBrainstorm() {
        typealias Landing = TargetCreationLanding
        XCTAssertEqual(Landing.outcome(from: .targets, action: .create), .openDetails)
        XCTAssertEqual(Landing.outcome(from: .targets, action: .brainstorm), .openAssistant)
        XCTAssertEqual(Landing.outcome(from: .subTarget, action: .create), .stay)
        XCTAssertEqual(Landing.outcome(from: .subTarget, action: .brainstorm), .openAssistant)
        XCTAssertEqual(Landing.outcome(from: .digest, action: .create), .stay)
        XCTAssertEqual(Landing.outcome(from: .digest, action: .brainstorm), .openAssistant)
    }

    /// The table carried out on the app's own navigation: an open outcome
    /// goes to Targets and the new target, "stay" moves nothing. Details or
    /// Assistant follows from the brief centre (`opensOnAssistant`).
    func testLandingUsesTheAppsTargetNavigation() throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let appState = AppState.isolated()
        appState.selectedDestination = .digests
        let created = try makeTarget(manager)
        let brainstormed = try makeTarget(manager, text: "Another")

        TargetCreationLanding.land(.stay, on: created.id, in: appState)
        XCTAssertNil(appState.pendingTargetID)
        XCTAssertEqual(appState.selectedDestination, .digests)

        TargetCreationLanding.land(.openDetails, on: created.id, in: appState)
        XCTAssertEqual(appState.pendingTargetID, created.id)
        XCTAssertEqual(appState.selectedDestination, .targets)
        XCTAssertFalse(TargetCreationLanding.opensOnAssistant(created.id, center: appState.targetBriefCenter))

        appState.targetBriefCenter.startBrief(target: brainstormed, text: "Another")
        TargetCreationLanding.land(.openAssistant, on: brainstormed.id, in: appState)
        XCTAssertEqual(appState.pendingTargetID, brainstormed.id)
        XCTAssertTrue(TargetCreationLanding.opensOnAssistant(brainstormed.id, center: appState.targetBriefCenter),
                      "a brainstorm that waits, runs or failed opens the page on Assistant")
        XCTAssertFalse(TargetCreationLanding.opensOnAssistant(created.id, center: appState.targetBriefCenter))
    }

    // MARK: - The Targets list

    /// After Create in Targets the list scrolls to the new row.
    func testCreateScrollsToTheNewRow() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let viewModel = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        viewModel.load()
        let model = TargetCreationModel(database: { manager }, briefCenter: TargetBriefCenter())
        let made = await model.create("Prepare the client demo\nShow the new report.", prefill: nil)
        let target = try XCTUnwrap(made)

        var scroll = TargetListScroll()
        scroll.open(target.id, in: viewModel)

        XCTAssertEqual(scroll.rowID, target.id, "the list is read again, so the new row is there to scroll to")
        XCTAssertTrue((viewModel.todayTargets + viewModel.allTargets).contains { $0.id == target.id })

        // The same row asked for again scrolls again.
        let first = scroll
        scroll.open(target.id, in: viewModel)
        XCTAssertNotEqual(scroll, first)
        XCTAssertEqual(scroll.rowID, target.id)
    }

    /// A filter or a search hides the new row: the target still opens (the
    /// detail reads it by id), nothing is scrolled, and the filter stays.
    func testCreateOpensATargetTheFilterHides() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let viewModel = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        viewModel.priorityFilter = "high"
        viewModel.searchText = "invoice"
        viewModel.load()
        let model = TargetCreationModel(database: { manager }, briefCenter: TargetBriefCenter())
        let made = await model.create("Prepare the client demo", prefill: nil)
        let target = try XCTUnwrap(made)

        var scroll = TargetListScroll()
        scroll.open(target.id, in: viewModel)

        XCTAssertNil(scroll.rowID)
        XCTAssertFalse((viewModel.todayTargets + viewModel.allTargets).contains { $0.id == target.id })
        XCTAssertEqual(viewModel.itemByID(target.id), target, "the page opens the target all the same")
        XCTAssertEqual(viewModel.priorityFilter, "high")
        XCTAssertEqual(viewModel.searchText, "invoice")
    }

    /// Open on a target deleted meanwhile, or one that cannot be read: no
    /// empty pane without a word — the list's banner says why, and nothing is
    /// selected or scrolled to.
    func testOpeningAMissingOrUnreadableTargetSaysWhy() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let viewModel = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let kept = try makeTarget(manager, text: "kept")
        let gone = try makeTarget(manager, text: "gone")
        try await manager.dbPool.write { db in try TargetQueries.delete(db, id: gone.id) }
        var scroll = TargetListScroll()

        XCTAssertTrue(scroll.open(kept.id, in: viewModel))
        XCTAssertNil(viewModel.errorMessage)

        XCTAssertFalse(scroll.open(gone.id, in: viewModel))
        XCTAssertNil(scroll.rowID)
        XCTAssertEqual(viewModel.errorMessage, "This target no longer exists")

        try await manager.dbPool.writeWithoutTransaction { db in
            try db.execute(sql: "PRAGMA legacy_alter_table = ON; ALTER TABLE targets RENAME TO targets_away;"
                + " PRAGMA legacy_alter_table = OFF")
        }
        XCTAssertFalse(scroll.open(kept.id, in: viewModel))
        XCTAssertNil(scroll.rowID)
        let reason = try XCTUnwrap(viewModel.errorMessage)
        XCTAssertTrue(reason.hasPrefix("Couldn't open the target: "), reason)
    }

    // MARK: - The digest's line

    /// "Target created" with Open: shown in the digest the target was made
    /// from, replaced by the next one made there, gone for another digest.
    func testDigestShowsTargetCreatedAndOpens() throws {
        var line = TargetCreatedLine()
        XCTAssertNil(line.targetID(in: 7))

        line.created(11, from: 7)
        XCTAssertEqual(line.targetID(in: 7), 11)
        XCTAssertNil(line.targetID(in: 8), "another digest shows no line")

        line.created(12, from: 7)
        XCTAssertEqual(line.targetID(in: 7), 12, "another target made from it takes the line")

        line.created(13, from: 8)
        XCTAssertNil(line.targetID(in: 7))
        XCTAssertEqual(line.targetID(in: 8), 13)

        // Open: Targets, on that target.
        let appState = AppState.isolated()
        appState.selectedDestination = .digests
        TargetCreationLanding.land(.openDetails, on: try XCTUnwrap(line.targetID(in: 8)), in: appState)
        XCTAssertEqual(appState.pendingTargetID, 13)
        XCTAssertEqual(appState.selectedDestination, .targets)
    }

    // MARK: - Brainstorm on the target's page

    /// D10: the button is there while the target is open, done and dismissed
    /// targets have none.
    func testBrainstormButtonOnlyOnOpenTargets() throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        for status in ["todo", "in_progress", "blocked", "snoozed"] {
            XCTAssertTrue(TargetPageBrainstorm.isOffered(for: try makeTarget(manager, status: status)), status)
        }
        for status in ["done", "dismissed"] {
            XCTAssertFalse(TargetPageBrainstorm.isOffered(for: try makeTarget(manager, status: status)), status)
        }
    }

    /// Disabled while this target's brainstorm waits or its first reply is
    /// written; another target's is no reason.
    func testBrainstormButtonDisabledWhileOneRuns() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let running = try makeTarget(manager, text: "running")
        let waiting = try makeTarget(manager, text: "waiting")
        let idle = try makeTarget(manager, text: "idle")
        let mock = MockClaudeService(events: [.sessionID("s1"), .text("What must")], thenAwaitsRelease: true)
        let center = makeCenter(manager, service: mock)
        let page = TargetPageBrainstorm()
        XCTAssertFalse(page.isDisabled(running.id, center: center))

        center.startBrief(target: running, text: "running")
        center.startBrief(target: waiting, text: "waiting")

        XCTAssertEqual(center.phase(for: running.id), .briefing(targetID: running.id))
        XCTAssertEqual(center.phase(for: waiting.id), .queued(targetID: waiting.id))
        XCTAssertTrue(page.isDisabled(running.id, center: center))
        XCTAssertTrue(page.isDisabled(waiting.id, center: center))
        XCTAssertFalse(page.isDisabled(idle.id, center: center))

        mock.release()
        await untilObserved { center.phase(for: running.id) == .idle && center.phase(for: waiting.id) == .idle }
        XCTAssertFalse(page.isDisabled(running.id, center: center), "the first reply is written: it can be pressed again")
        XCTAssertFalse(page.isDisabled(waiting.id, center: center))
    }

    /// P33: the page saves the Intent still being typed, sends the title and
    /// that Intent, and goes to Assistant.
    func testBrainstormFromTheTargetPage() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "Old words.")
        let viewModel = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let mock = MockClaudeService(events: [.sessionID("s1"), .text("What must the client see?"), .done])
        let center = makeCenter(manager, service: mock)
        let page = TargetPageBrainstorm()

        let started = await page.start(target: target, typedIntent: "  Show the new report.\nThe call is on Friday. ",
                                       center: center, saveIntent: save(with: viewModel, target))

        XCTAssertTrue(started, "the page goes to Assistant")
        XCTAssertNil(page.error(for: target.id))
        XCTAssertEqual(try fetchTarget(manager, id: target.id)?.intent, "Show the new report.\nThe call is on Friday.")
        XCTAssertTrue(page.isDisabled(target.id, center: center))
        await center.task?.value
        XCTAssertEqual(mock.prompts, ["Prepare the client demo\n\nShow the new report.\nThe call is on Friday."])

        // An unchanged Intent is not written again; an empty one sends the title alone.
        let bare = try makeTarget(manager, text: "Call the bank")
        var saves = 0
        let again = await page.start(target: bare, typedIntent: " ", center: center) { _ in
            saves += 1
            return nil
        }
        XCTAssertTrue(again)
        XCTAssertEqual(saves, 0)
        await center.task?.value
        XCTAssertEqual(mock.prompts.last, "Call the bank")
    }

    /// The Intent cannot be saved: nothing is sent, the page stays on Details
    /// and shows the reason; the next press works.
    func testPageBrainstormStopsWhenTheIntentCannotBeSaved() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "Old words.")
        let viewModel = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let mock = MockClaudeService(events: [.sessionID("s1"), .text("ok"), .done])
        let center = makeCenter(manager, service: mock)
        let page = TargetPageBrainstorm()
        try await manager.dbPool.write { db in
            try db.execute(sql: """
                CREATE TRIGGER fail_intent BEFORE UPDATE ON targets
                BEGIN SELECT RAISE(ABORT, 'disk full'); END
                """)
        }

        let started = await page.start(target: target, typedIntent: "New words.", center: center,
                                       saveIntent: save(with: viewModel, target))

        XCTAssertFalse(started, "the page stays on Details")
        XCTAssertTrue(try XCTUnwrap(page.error(for: target.id)).contains("disk full"), page.error(for: target.id) ?? "")
        XCTAssertTrue(center.briefs.isEmpty)
        XCTAssertNil(center.task)
        XCTAssertTrue(mock.prompts.isEmpty)
        XCTAssertEqual(try fetchTarget(manager, id: target.id)?.intent, "Old words.")
        XCTAssertFalse(page.isDisabled(target.id, center: center))
        XCTAssertNil(page.error(for: target.id + 1), "the reason belongs to this target's page")

        try await manager.dbPool.write { db in try db.execute(sql: "DROP TRIGGER fail_intent") }
        let retried = await page.start(target: target, typedIntent: "New words.", center: center,
                                       saveIntent: save(with: viewModel, target))
        XCTAssertTrue(retried)
        XCTAssertNil(page.error(for: target.id))
        await center.task?.value
        XCTAssertEqual(mock.prompts, ["Prepare the client demo\n\nNew words."])
    }

    /// The save fails after the owner left the page: the words they typed are
    /// kept beside the reason and come back into the editor, so the next
    /// press does not send the old Intent. A later successful save of that
    /// target's Intent, or its deletion, drops both.
    func testUnsavedIntentIsKeptBesideTheReason() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager, intent: "Old words.")
        let other = try makeTarget(manager, text: "Another", intent: "Its own.")
        let viewModel = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let mock = MockClaudeService(events: [.sessionID("s1"), .text("ok"), .done])
        let center = makeCenter(manager, service: mock)
        let page = TargetPageBrainstorm()
        func failSaves(_ on: Bool) async throws {
            try await manager.dbPool.write { db in
                try db.execute(sql: on
                    ? "CREATE TRIGGER fail_intent BEFORE UPDATE ON targets BEGIN SELECT RAISE(ABORT, 'disk full'); END"
                    : "DROP TRIGGER fail_intent")
            }
        }
        XCTAssertNil(page.unsavedIntent(for: target))

        try await failSaves(true)
        _ = await page.start(target: target, typedIntent: "New words, typed with care.", center: center,
                             saveIntent: save(with: viewModel, target))

        XCTAssertEqual(page.unsavedIntent(for: target), "New words, typed with care.")
        XCTAssertNil(page.unsavedIntent(for: other))
        XCTAssertNotNil(page.error(for: target.id))

        // Another failed save from the field: the newer words win.
        page.intentNotSaved(target, typed: "Newer words.")
        XCTAssertEqual(page.unsavedIntent(for: target), "Newer words.")
        page.intentNotSaved(target, typed: "New words, typed with care.")
        page.intentNotSaved(other, typed: "Never pressed.")
        XCTAssertNil(page.unsavedIntent(for: other))
        // The Intent was changed elsewhere while the page was closed: the
        // kept words do not come back over it.
        try await failSaves(false)
        try await manager.dbPool.write { db in
            try db.execute(sql: "UPDATE targets SET intent = 'Changed elsewhere.' WHERE id = ?", arguments: [target.id])
        }
        let changed = try await manager.dbPool.read { db in try TargetQueries.fetchByID(db, id: target.id) }
        XCTAssertNil(page.unsavedIntent(for: try XCTUnwrap(changed)))
        try await manager.dbPool.write { db in
            try db.execute(sql: "UPDATE targets SET intent = 'Old words.' WHERE id = ?", arguments: [target.id])
        }
        try await failSaves(true)

        // The page appears again and shows the kept words; Brainstorm sends them.
        try await failSaves(false)
        let restored = try XCTUnwrap(page.unsavedIntent(for: target))
        let started = await page.start(target: target, typedIntent: restored, center: center,
                                       saveIntent: save(with: viewModel, target))
        XCTAssertTrue(started)
        XCTAssertNil(page.unsavedIntent(for: target), "saved: nothing left to restore")
        XCTAssertNil(page.error(for: target.id))
        await center.task?.value
        XCTAssertEqual(mock.prompts, ["Prepare the client demo\n\nNew words, typed with care."])

        // Any other successful save of the Intent (the field losing focus) drops them too.
        try await failSaves(true)
        _ = await page.start(target: other, typedIntent: "Typed.", center: center, saveIntent: save(with: viewModel, other))
        XCTAssertEqual(page.unsavedIntent(for: other), "Typed.")
        page.intentSaved(other.id)
        XCTAssertNil(page.unsavedIntent(for: other))
        XCTAssertNil(page.error(for: other.id))

        // A deleted target leaves nothing behind.
        _ = await page.start(target: other, typedIntent: "Typed again.", center: center,
                             saveIntent: save(with: viewModel, other))
        XCTAssertNotNil(page.unsavedIntent(for: other))
        page.forget(targetID: other.id)
        XCTAssertNil(page.unsavedIntent(for: other))
        XCTAssertNil(page.error(for: other.id))
    }

    /// A second press while the Intent is being saved starts nothing more.
    func testTwoQuickPressesOnThePageStartOneBrainstorm() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let target = try makeTarget(manager)
        let viewModel = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let mock = MockClaudeService(events: [.sessionID("s1"), .text("ok"), .done])
        let center = makeCenter(manager, service: mock)
        let page = TargetPageBrainstorm()

        async let first = page.start(target: target, typedIntent: "New words.", center: center,
                                     saveIntent: save(with: viewModel, target))
        async let second = page.start(target: target, typedIntent: "New words.", center: center,
                                      saveIntent: save(with: viewModel, target))
        let results = await [first, second]
        await center.task?.value

        XCTAssertEqual(results.filter { $0 }.count, 1)
        XCTAssertEqual(mock.prompts, ["Prepare the client demo\n\nNew words."])
    }
}
