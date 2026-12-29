import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// The New Target sheet's two buttons (quiet start, part 3): Create writes the
/// target as written and calls no AI; Brainstorm creates it the same way first
/// and only then hands the text to the target's chat.
@MainActor
final class TargetCreationModelTests: XCTestCase {
    private static let text = "Prepare the client demo\nShow the new report.\n\nThe call is on Friday."

    private struct NoProvider: Error, LocalizedError {
        var errorDescription: String? { "No AI provider is connected" }
    }

    // MARK: - Fixtures

    private func makeModel(_ manager: DatabaseManager, center: TargetBriefCenter) -> TargetCreationModel {
        TargetCreationModel(database: { manager }, briefCenter: center)
    }

    /// A centre that fails the test when anything asks it for a chat.
    private func silentCenter() -> TargetBriefCenter {
        let center = TargetBriefCenter()
        center.makeChatVM = { _ in
            XCTFail("Create asked for the target's chat")
            return nil
        }
        return center
    }

    /// A centre whose brief runs on `chatVM`, as the app's does on the chat the
    /// target's container hands out.
    private func center(on chatVM: @escaping (Target) -> TargetChatViewModel?) -> TargetBriefCenter {
        let center = TargetBriefCenter()
        center.makeChatVM = { chatVM($0) }
        center.watchPause = { await Task.yield() }
        return center
    }

    private func makeChatVM(
        _ manager: DatabaseManager, target: Target, service: any AIServiceProtocol
    ) throws -> TargetChatViewModel {
        let conversationID = try manager.dbPool.write { db in
            try ChatConversationQueries.create(
                db, title: "Task", contextType: "target", contextID: String(target.id)
            ).id
        }
        return TargetChatViewModel(
            target: target,
            viewModel: TargetsViewModel(dbManager: manager, tower: manager.fakeTower),
            dbManager: manager,
            conversationID: conversationID,
            aiService: service
        )
    }

    // Sync helpers: inside an async test GRDB's async overload would win in an
    // autoclosure.
    private func targets(_ manager: DatabaseManager) throws -> [Target] {
        try manager.dbPool.read { db in try TargetQueries.fetchAll(db, filter: TargetFilter(includeDone: true)) }
    }

    private func fetchTarget(_ manager: DatabaseManager, id: Int) throws -> Target? {
        try manager.dbPool.read { db in try TargetQueries.fetchByID(db, id: id) }
    }

    private func ownerMessages(_ manager: DatabaseManager, targetID: Int) throws -> [String] {
        try manager.dbPool.read { db in
            try String.fetchAll(db, sql: """
                SELECT m.text FROM chat_messages m JOIN chat_conversations c ON c.id = m.conversation_id
                WHERE c.context_type = 'target' AND c.context_id = ? AND m.role = 'user' ORDER BY m.id
                """, arguments: [String(targetID)])
        }
    }

    private func conversationCount(_ manager: DatabaseManager) throws -> Int {
        try manager.dbPool.read { db in try Int.fetchOne(db, sql: "SELECT COUNT(*) FROM chat_conversations") ?? 0 }
    }

    private func failTargetInserts(_ manager: DatabaseManager) throws {
        try manager.dbPool.write { db in
            try db.execute(sql: """
                CREATE TRIGGER fail_target_insert BEFORE INSERT ON targets
                BEGIN SELECT RAISE(ABORT, 'disk full'); END
                """)
        }
    }

    private func failOwnerRows(_ manager: DatabaseManager) throws {
        try manager.dbPool.write { db in
            try db.execute(sql: """
                CREATE TRIGGER fail_owner_row BEFORE INSERT ON chat_messages
                BEGIN SELECT RAISE(ABORT, 'disk full'); END
                """)
        }
    }

    private func drop(trigger: String, _ manager: DatabaseManager) throws {
        try manager.dbPool.write { db in try db.execute(sql: "DROP TRIGGER \(trigger)") }
    }

    // MARK: - Create

    /// P24: the first line is the title, the rest the Intent, and nothing asks
    /// the assistant for anything.
    func testCreateCallsNoAI() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let center = silentCenter()
        let model = makeModel(manager, center: center)

        let created = await model.create(Self.text, prefill: nil)

        let target = try XCTUnwrap(created)
        XCTAssertEqual(target.text, "Prepare the client demo")
        XCTAssertEqual(target.intent, "Show the new report.\n\nThe call is on Friday.")
        XCTAssertEqual(try fetchTarget(manager, id: target.id), target, "what Create returns is the stored row")
        XCTAssertTrue(center.briefs.isEmpty)
        XCTAssertEqual(center.phase, .idle)
        XCTAssertNil(center.task)
        XCTAssertEqual(try conversationCount(manager), 0, "no chat is opened for a target that was only created")
        XCTAssertNil(model.errorText)
        XCTAssertFalse(model.isCreating)
    }

    /// A day named in the text stays text: Create never reads a date out of it.
    func testCreateSetsNoDueDate() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let model = makeModel(manager, center: silentCenter())

        let created = await model.create("Send the report by Friday\nDue tomorrow at 10:00.", prefill: nil)

        let target = try XCTUnwrap(created)
        XCTAssertEqual(target.dueDate, "")
        XCTAssertEqual(target.snoozeUntil, "")
        XCTAssertEqual(target.status, "todo")
        XCTAssertEqual(target.level, "day")
    }

    /// A failed write leaves the sheet's text alone (the model never takes
    /// it), says why, and the same text can be created once the cause is gone.
    func testCreateFailureKeepsTheTextAndTheReason() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let center = silentCenter()
        let model = makeModel(manager, center: center)
        try failTargetInserts(manager)

        let failed = await model.create(Self.text, prefill: nil)

        XCTAssertNil(failed)
        XCTAssertTrue(try XCTUnwrap(model.errorText).contains("disk full"), model.errorText ?? "")
        XCTAssertFalse(model.isCreating, "the sheet's buttons work again")
        XCTAssertTrue(try targets(manager).isEmpty)

        // Brainstorm fails the same way, and starts no chat for a target that
        // does not exist.
        let failedBrainstorm = await model.brainstorm(Self.text, prefill: nil)
        XCTAssertNil(failedBrainstorm)
        XCTAssertTrue(try XCTUnwrap(model.errorText).contains("disk full"))
        XCTAssertTrue(center.briefs.isEmpty)

        try drop(trigger: "fail_target_insert", manager)
        let created = await model.create(Self.text, prefill: nil)
        XCTAssertEqual(created?.text, "Prepare the client demo")
        XCTAssertNil(model.errorText, "the old reason goes with the next try")
    }

    /// No database yet: the reason, and nothing else.
    func testCreateWithoutADatabaseSaysSo() async {
        let model = TargetCreationModel(database: { nil }, briefCenter: silentCenter())

        let created = await model.create(Self.text, prefill: nil)

        XCTAssertNil(created)
        XCTAssertEqual(model.errorText, "Database not available")
    }

    /// The second press lands while the first is being saved: it is ignored.
    func testTwoQuickEntersMakeOneTarget() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let model = makeModel(manager, center: silentCenter())

        async let first = model.create(Self.text, prefill: nil)
        async let second = model.create(Self.text, prefill: nil)
        let results = await [first, second]

        XCTAssertEqual(results.compactMap { $0 }.count, 1)
        XCTAssertEqual(try targets(manager).count, 1)
        XCTAssertNil(model.errorText, "an ignored press is not a failure")
        XCTAssertFalse(model.isCreating)
    }

    /// The sheet is still on screen for a moment after the save: a second
    /// Enter then, on the same sheet, makes no second target.
    func testASecondPressAfterTheSaveMakesNoSecondTarget() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }

        let model = makeModel(manager, center: silentCenter())
        let first = await model.create(Self.text, prefill: nil)
        XCTAssertNotNil(first)
        XCTAssertTrue(model.isDone, "the sheet's buttons stay disabled")
        let second = await model.create(Self.text, prefill: nil)
        XCTAssertNil(second)
        XCTAssertEqual(try targets(manager).count, 1)
        XCTAssertNil(model.errorText)

        // The same for Brainstorm, by either second button.
        let mock = MockClaudeService(events: [.sessionID("s1"), .text("ok"), .done])
        let center = center { try? self.makeChatVM(manager, target: $0, service: mock) }
        let other = makeModel(manager, center: center)
        let brainstormed = await other.brainstorm("Call the bank", prefill: nil)
        let again = await other.brainstorm("Call the bank", prefill: nil)
        let created = await other.create("Call the bank", prefill: nil)
        await center.task?.value
        XCTAssertNotNil(brainstormed)
        XCTAssertNil(again)
        XCTAssertNil(created)
        XCTAssertEqual(try targets(manager).count, 2)
        XCTAssertEqual(mock.prompts, ["Call the bank"], "one brainstorm")

        // A failed create is not done: the same sheet can try again.
        let retried = makeModel(manager, center: silentCenter())
        try failTargetInserts(manager)
        let failed = await retried.create("Pay the invoice", prefill: nil)
        XCTAssertNil(failed)
        XCTAssertFalse(retried.isDone)
        try drop(trigger: "fail_target_insert", manager)
        let saved = await retried.create("Pay the invoice", prefill: nil)
        XCTAssertEqual(saved?.text, "Pay the invoice")
        XCTAssertTrue(retried.isDone)
    }

    /// One reason at a time under the field: starting Split into several…
    /// clears an old Create failure, and its own failure is shown instead.
    func testSplitStartClearsAnOldCreateError() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let model = makeModel(manager, center: silentCenter())
        try failTargetInserts(manager)
        _ = await model.create(Self.text, prefill: nil)
        XCTAssertTrue(try XCTUnwrap(model.errorText).contains("disk full"))

        model.splitStarts()
        XCTAssertNil(model.errorText, "nothing stale under Splitting…")

        model.splitCouldNotStart("watchtower CLI not found in PATH")
        XCTAssertEqual(model.errorText, "watchtower CLI not found in PATH")

        try drop(trigger: "fail_target_insert", manager)
        _ = await model.create(Self.text, prefill: nil)
        XCTAssertNil(model.errorText, "and a create clears a Split failure")
    }

    /// Nothing but white space is no target, by either button.
    func testBlankTextCannotBeCreated() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let center = silentCenter()
        let model = makeModel(manager, center: center)

        let created = await model.create("  \n\t\n ", prefill: nil)
        let brainstormed = await model.brainstorm("", prefill: nil)

        XCTAssertNil(created)
        XCTAssertNil(brainstormed)
        XCTAssertTrue(try targets(manager).isEmpty)
        XCTAssertNil(model.errorText)
        XCTAssertTrue(center.briefs.isEmpty)
    }

    /// A target made from a digest keeps its source and the links found for it.
    func testPrefillStillLinksItsSource() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let model = makeModel(manager, center: silentCenter())
        let prefill = TargetPrefill(
            text: "Ship the release", intent: "From #release", sourceType: "digest", sourceID: "42",
            secondaryLinks: [TargetPrefillLink(externalRef: "jira:ACME-1", relation: "related")]
        )

        let created = await model.create("Ship the release\n\nFrom #release", prefill: prefill)

        let target = try XCTUnwrap(created)
        XCTAssertEqual(target.sourceType, "digest")
        XCTAssertEqual(target.sourceID, "42")
        XCTAssertEqual(target.intent, "From #release")
        let links = try await manager.dbPool.read { db in try TargetQueries.fetchLinks(db, targetID: target.id) }
        XCTAssertEqual(links.map(\.externalRef), ["jira:ACME-1"])
        XCTAssertEqual(links.map(\.relation), ["related"])
    }

    /// Add sub-target: the new one takes its parent's level and period.
    func testSubTargetTakesItsParentsLevelAndPeriod() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let parentID = try await manager.dbPool.write { db in
            try TargetQueries.create(db, text: "Quarter goal", level: "quarter",
                                     periodStart: "2026-10-01", periodEnd: "2026-12-31")
        }
        let model = makeModel(manager, center: silentCenter())
        let prefill = TargetPrefill(text: "", intent: "", sourceType: "manual", sourceID: "", parentID: parentID)

        let created = await model.create("Hire an agency", prefill: prefill)

        let target = try XCTUnwrap(created)
        XCTAssertEqual(target.parentId, parentID)
        XCTAssertEqual(target.level, "quarter")
        XCTAssertEqual(target.periodStart, "2026-10-01")
        XCTAssertEqual(target.periodEnd, "2026-12-31")
    }

    // MARK: - Brainstorm

    /// TGT-BRIEF-02: the row exists, with its full text, before the centre is
    /// asked for anything.
    func testBrainstormCreatesFirst() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let mock = MockClaudeService(events: [.sessionID("s1"), .text("What must the client see?"), .done])
        var seenWhenAsked: [Target?] = []
        let center = center { target in
            seenWhenAsked.append(try? self.fetchTarget(manager, id: target.id))
            return try? self.makeChatVM(manager, target: target, service: mock)
        }
        center.targetExists = { id in
            seenWhenAsked.append(try? self.fetchTarget(manager, id: id))
            return true
        }
        let model = makeModel(manager, center: center)

        let created = await model.brainstorm(Self.text, prefill: nil)

        let target = try XCTUnwrap(created)
        XCTAssertNotEqual(center.phase(for: target.id), .idle, "the page opens on Assistant from this phase")
        await center.task?.value
        XCTAssertEqual(seenWhenAsked.count, 2)
        for seen in seenWhenAsked {
            XCTAssertEqual(seen?.text, "Prepare the client demo")
            XCTAssertEqual(seen?.intent, "Show the new report.\n\nThe call is on Friday.")
        }
        XCTAssertEqual(mock.prompts, [Self.text], "the chat gets the text as written")
        XCTAssertEqual(try ownerMessages(manager, targetID: target.id), [Self.text])
        XCTAssertEqual(try fetchTarget(manager, id: target.id)?.dueDate, "")
        XCTAssertEqual(center.phase(for: target.id), .idle)
    }

    /// The assistant cannot be reached: the target is there as written, the
    /// reason is shown on it, and the text is not lost. It is the chat's
    /// message, which Retry sends again.
    func testBrainstormWithoutAProviderKeepsTheTarget() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let mock = MockClaudeService(error: NoProvider())
        var chat: TargetChatViewModel?
        let center = center { target in
            chat = try? self.makeChatVM(manager, target: target, service: mock)
            return chat
        }
        let model = makeModel(manager, center: center)

        let created = await model.brainstorm(Self.text, prefill: nil)
        await center.task?.value

        let target = try XCTUnwrap(created)
        let stored = try XCTUnwrap(fetchTarget(manager, id: target.id))
        XCTAssertEqual(stored.text, "Prepare the client demo")
        XCTAssertEqual(stored.intent, "Show the new report.\n\nThe call is on Friday.")
        XCTAssertEqual(center.phase(for: target.id),
                       .failed(targetID: target.id, message: "No AI provider is connected"))
        XCTAssertNil(model.errorText, "the target was created: the sheet has nothing to report")
        XCTAssertEqual(try ownerMessages(manager, targetID: target.id), [Self.text])
        XCTAssertEqual(chat?.inputText, "", "one copy: the message, not a second one in the box")
    }

    // MARK: - Brainstorm again (D14)

    /// The app's own wiring (`TargetBriefCenter.wire`) over a target's chat
    /// container whose chats talk to `service()` as it is at that moment.
    /// A second call on the same centre is the app after a restart: new
    /// containers and chat view models over the same database.
    private func wire(
        _ center: TargetBriefCenter,
        _ manager: DatabaseManager,
        service: @escaping () -> any AIServiceProtocol
    ) -> TargetAssistantCenter {
        let assistants = TargetAssistantCenter { target, targets, manager in
            TargetAssistantViewModel(target: target, viewModel: targets, dbManager: manager) { conversationID in
                TargetChatViewModel(target: target, viewModel: targets, dbManager: manager,
                                    conversationID: conversationID, aiService: service())
            }
        }
        center.watchPause = { await Task.yield() }
        center.wire { target in
            assistants.container(for: target,
                                 viewModel: TargetsViewModel(dbManager: manager, tower: manager.fakeTower),
                                 dbManager: manager)
        }
        return assistants
    }

    private func chatTitles(_ manager: DatabaseManager, targetID: Int) throws -> [String] {
        try manager.dbPool.read { db in
            try ChatConversationQueries.fetchAllByContext(db, type: "target", id: String(targetID)).map(\.title)
        }
    }

    private func replies(_ manager: DatabaseManager, targetID: Int) throws -> [String] {
        try manager.dbPool.read { db in
            try String.fetchAll(db, sql: """
                SELECT m.text FROM chat_messages m JOIN chat_conversations c ON c.id = m.conversation_id
                WHERE c.context_type = 'target' AND c.context_id = ? AND m.role = 'assistant' AND m.text <> ''
                ORDER BY m.id
                """, arguments: [String(targetID)])
        }
    }

    /// D14: a brainstorm whose text got no word of a reply is not a
    /// conversation yet. Brainstorm pressed again, from the page, does what
    /// Retry does there: the same tab, the one message, and the reply
    /// arrives. The same after a restart, on new view models.
    func testBrainstormAgainAfterNoReplyRetriesInTheSameTab() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        for restarts in [false, true] {
            let center = TargetBriefCenter()
            let failing = MockClaudeService(error: NoProvider())
            let answering = MockClaudeService(events: [.sessionID("s1"), .text("What must the client see?"), .done])
            let service = SwitchedService(failing)
            var assistants = wire(center, manager) { service }
            let model = makeModel(manager, center: center)

            let created = await model.brainstorm(Self.text, prefill: nil)
            await center.task?.value
            let target = try XCTUnwrap(created)
            XCTAssertEqual(center.phase(for: target.id),
                           .failed(targetID: target.id, message: "No AI provider is connected"))
            XCTAssertEqual(try chatTitles(manager, targetID: target.id), ["Brainstorm"])

            // The provider is back. The chat's view model is the same one,
            // unless the app was restarted in between.
            service.current = answering
            if restarts { assistants = wire(center, manager) { service } }
            // The page's button: the title, a blank line and the Intent.
            center.startBrief(target: target,
                              text: TargetComposerLogic.brainstormText(title: target.text, intent: target.intent),
                              brainstorm: true)
            await center.task?.value

            XCTAssertEqual(try chatTitles(manager, targetID: target.id), ["Brainstorm"], "no new tab")
            XCTAssertEqual(try ownerMessages(manager, targetID: target.id), [Self.text], "no second copy")
            XCTAssertEqual(try replies(manager, targetID: target.id), ["What must the client see?"])
            XCTAssertEqual(answering.prompts.count, 1)
            XCTAssertEqual(center.phase(for: target.id), .idle, "the old reason goes with the reply")
            let container = assistants.container(
                for: target, viewModel: TargetsViewModel(dbManager: manager, tower: manager.fakeTower),
                dbManager: manager)
            XCTAssertEqual(container.activeChat?.inputText, "", "nothing is put into the box")
        }
    }

    /// The tab list could not be read when the target's chats were opened: it
    /// is read again before the choice, so the retry still finds its tab.
    func testBrainstormRetryFindsItsTabAfterAFailedRead() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        func rename(_ from: String, to name: String) async throws {
            try await manager.dbPool.writeWithoutTransaction { db in
                try db.execute(sql: "PRAGMA legacy_alter_table = ON; ALTER TABLE \(from) RENAME TO \(name);"
                    + " PRAGMA legacy_alter_table = OFF")
            }
        }
        let center = TargetBriefCenter()
        let answering = MockClaudeService(events: [.sessionID("s1"), .text("What must the client see?"), .done])
        let service = SwitchedService(MockClaudeService(error: NoProvider()))
        _ = wire(center, manager) { service }
        let created = await makeModel(manager, center: center).brainstorm(Self.text, prefill: nil)
        await center.task?.value
        let target = try XCTUnwrap(created)

        // The app starts again and cannot read the chats at first.
        service.current = answering
        let assistants = wire(center, manager) { service }
        try await rename("chat_conversations", to: "chat_conversations_away")
        let container = assistants.container(
            for: target, viewModel: TargetsViewModel(dbManager: manager, tower: manager.fakeTower), dbManager: manager)
        XCTAssertNil(container.activeChat)
        try await rename("chat_conversations_away", to: "chat_conversations")

        center.startBrief(target: target, text: Self.text, brainstorm: true)
        await center.task?.value

        XCTAssertEqual(try chatTitles(manager, targetID: target.id), ["Brainstorm"], "no new tab")
        XCTAssertEqual(try ownerMessages(manager, targetID: target.id), [Self.text], "no second copy")
        XCTAssertEqual(try replies(manager, targetID: target.id), ["What must the client see?"])
    }

    /// A retried brainstorm that fails again is a failure like the first,
    /// still one tab and one message, and can be retried once more.
    func testARetriedBrainstormThatFailsAgainStaysRetryable() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let center = TargetBriefCenter()
        let answering = MockClaudeService(events: [.sessionID("s1"), .text("What must the client see?"), .done])
        let service = SwitchedService(MockClaudeService(error: NoProvider()))
        _ = wire(center, manager) { service }
        let model = makeModel(manager, center: center)
        let created = await model.brainstorm(Self.text, prefill: nil)
        await center.task?.value
        let target = try XCTUnwrap(created)

        center.startBrief(target: target, text: Self.text, brainstorm: true)
        await center.task?.value
        XCTAssertEqual(center.phase(for: target.id),
                       .failed(targetID: target.id, message: "No AI provider is connected"))
        XCTAssertEqual(try ownerMessages(manager, targetID: target.id), [Self.text])

        service.current = answering
        center.startBrief(target: target, text: Self.text, brainstorm: true)
        await center.task?.value
        XCTAssertEqual(try chatTitles(manager, targetID: target.id), ["Brainstorm"])
        XCTAssertEqual(try ownerMessages(manager, targetID: target.id), [Self.text])
        XCTAssertEqual(try replies(manager, targetID: target.id), ["What must the client see?"])
        XCTAssertEqual(center.phase(for: target.id), .idle)
    }

    /// The text has changed since: the old message would send the old words,
    /// so the new ones go to a new tab and the old chat stays as it was.
    func testBrainstormAgainWithChangedTextOpensANewTab() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let center = TargetBriefCenter()
        let answering = MockClaudeService(events: [.sessionID("s1"), .text("What must the client see?"), .done])
        let service = SwitchedService(MockClaudeService(error: NoProvider()))
        _ = wire(center, manager) { service }
        let model = makeModel(manager, center: center)
        let created = await model.brainstorm(Self.text, prefill: nil)
        await center.task?.value
        let target = try XCTUnwrap(created)

        service.current = answering
        let changed = "Prepare the client demo\n\nShow the old report instead."
        center.startBrief(target: target, text: changed, brainstorm: true)
        await center.task?.value

        XCTAssertEqual(try chatTitles(manager, targetID: target.id), ["Brainstorm", "Brainstorm 2"])
        XCTAssertEqual(try ownerMessages(manager, targetID: target.id), [Self.text, changed])
        XCTAssertEqual(answering.prompts, [changed])
        XCTAssertEqual(center.phase(for: target.id), .idle)
    }

    /// A reply that broke off after its first words is a conversation: the
    /// same text pressed again goes to a new tab, as beside any chat.
    func testBrainstormAgainAfterAPartialReplyOpensANewTab() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let center = TargetBriefCenter()
        let answering = MockClaudeService(events: [.sessionID("s2"), .text("What must the client see?"), .done])
        let service = SwitchedService(MockClaudeService(
            events: [.sessionID("s1"), .text("What must")], thenError: NoProvider()))
        _ = wire(center, manager) { service }
        let model = makeModel(manager, center: center)
        let created = await model.brainstorm(Self.text, prefill: nil)
        await center.task?.value
        let target = try XCTUnwrap(created)
        XCTAssertEqual(try replies(manager, targetID: target.id), ["What must"])

        service.current = answering
        center.startBrief(target: target, text: Self.text, brainstorm: true)
        await center.task?.value

        XCTAssertEqual(try chatTitles(manager, targetID: target.id), ["Brainstorm", "Brainstorm 2"])
        XCTAssertEqual(try ownerMessages(manager, targetID: target.id), [Self.text, Self.text])
        XCTAssertEqual(try replies(manager, targetID: target.id), ["What must", "What must the client see?"])
    }

    /// A send that never started gives the text back to the chat's box.
    /// Brainstorm pressed again sends it once and takes that copy out; words
    /// the owner added there stay.
    func testBrainstormAgainAfterAFailedSendLeavesNoCopy() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        for added in ["", "Also ask about the budget."] {
            let mock = MockClaudeService(events: [.sessionID("s1"), .text("What must the client see?"), .done])
            var chats: [Int: TargetChatViewModel] = [:]
            // One chat per target, as the target's container keeps it.
            let center = center { target in
                if let chat = chats[target.id] { return chat }
                chats[target.id] = try? self.makeChatVM(manager, target: target, service: mock)
                return chats[target.id]
            }
            let model = makeModel(manager, center: center)
            try failOwnerRows(manager)

            let created = await model.brainstorm(Self.text, prefill: nil)
            await center.task?.value

            let target = try XCTUnwrap(created)
            let chat = try XCTUnwrap(chats[target.id])
            XCTAssertEqual(chat.inputText, Self.text, "the text waits in the chat's box")
            XCTAssertTrue(mock.prompts.isEmpty)
            if !added.isEmpty { chat.inputText += "\n\n" + added }
            try drop(trigger: "fail_owner_row", manager)

            // Brainstorm on the target's page: the title and the Intent.
            let again = TargetComposerLogic.brainstormText(title: target.text, intent: target.intent)
            center.startBrief(target: target, text: again, brainstorm: true)
            await center.task?.value

            XCTAssertEqual(mock.prompts, [again], "sent once")
            XCTAssertEqual(try ownerMessages(manager, targetID: target.id), [again])
            XCTAssertEqual(chat.inputText, added, "no copy of the sent text stays in the box")
            XCTAssertEqual(center.phase(for: target.id), .idle)
        }
    }
}

/// One service for a chat's whole life whose answers the test changes: the
/// provider that was away comes back under the same chat view model.
private final class SwitchedService: AIServiceProtocol, @unchecked Sendable {
    private let lock = NSLock()
    private var service: MockClaudeService

    var current: MockClaudeService {
        get { lock.withLock { service } }
        set { lock.withLock { service = newValue } }
    }

    init(_ service: MockClaudeService) {
        self.service = service
    }

    func withPrompt(elsewhere _: String) -> any AIServiceProtocol { self }

    func stream(
        prompt: String,
        systemPrompt: String?,
        sessionID: String?,
        dbPath: String?,
        model: String?,
        provider: String?,
        toolMode: ChatToolMode?
    ) -> AsyncThrowingStream<StreamEvent, Error> {
        current.stream(prompt: prompt, systemPrompt: systemPrompt, sessionID: sessionID, dbPath: dbPath,
                       model: model, provider: provider, toolMode: toolMode)
    }

    /// A database chat's turn (`ai query --persist`): the scripted events
    /// with the run's writes (`FakeEmbeddedPersist.wrap`).
    func stream( // swiftlint:disable:this function_parameter_count
        prompt: String,
        systemPrompt: String?,
        dbPath: String?,
        model: String?,
        provider: String?,
        toolMode: ChatToolMode?,
        readFolder: String?,
        ownerInstructions: Bool,
        purpose: String?,
        readFolderAskID: Int64?,
        readFolderRoundID: Int64?,
        persist: ChatQueryPersist
    ) -> AsyncThrowingStream<StreamEvent, Error> {
        FakeEmbeddedPersist.wrap({ [self] in
            stream(prompt: prompt, systemPrompt: systemPrompt, sessionID: nil, dbPath: dbPath, model: model,
                   provider: provider, toolMode: toolMode, readFolder: readFolder, ownerInstructions: ownerInstructions,
                   purpose: purpose, readFolderAskID: readFolderAskID, readFolderRoundID: readFolderRoundID)
        }, dbPath: dbPath, persist: persist, provider: provider)
    }
}
