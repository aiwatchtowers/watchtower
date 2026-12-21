import XCTest
import GRDB
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// A target deleted in another process after the screen loaded it: the edit
/// must fail visibly and the vanished row must leave the list, not linger to
/// fail again on every retry.
@MainActor
final class TargetsViewModelMissingTargetTests: XCTestCase {
    /// A synchronous read: in an async test GRDB's async `read` overload
    /// would otherwise win inside an `XCTUnwrap` autoclosure.
    private func fetchTarget(_ manager: DatabaseManager, id: Int) throws -> Target? {
        try manager.dbPool.read { db in try TargetQueries.fetchByID(db, id: id) }
    }

    func testEditOfATargetDeletedElsewhere_ReportsIt_AndDropsTheRow() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let id = try await manager.dbPool.write { db in
            try TargetQueries.create(db, text: "gone soon", periodStart: "2026-09-01", periodEnd: "2026-09-30")
        }
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        vm.load()
        let stale = try XCTUnwrap((vm.todayTargets + vm.allTargets).first { $0.id == id })

        // No `load()` after this delete: the VM's observation never sees
        // another process's write, which is exactly the case under test.
        try await manager.dbPool.write { db in try db.execute(sql: "DELETE FROM targets WHERE id = ?", arguments: [id]) }

        await vm.updatePriority(stale, to: "high")

        XCTAssertEqual(
            vm.errorMessage,
            "Failed to update priority: \(TargetNotFoundError(id: id).localizedDescription)"
        )
        XCTAssertFalse((vm.todayTargets + vm.allTargets).contains { $0.id == id })
    }

    // MARK: - Move to… (final review m2)

    /// A failed read of the move candidates answers nil (no sheet over the
    /// banner saying "No other targets") and says why in `errorMessage`.
    func testMoveCandidatesReadFailureOpensNoSheet() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        _ = try await manager.dbPool.write { db in
            try TargetQueries.create(db, text: "one", periodStart: "2026-09-01", periodEnd: "2026-09-30")
        }
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        XCTAssertEqual(vm.moveCandidates()?.count, 1)

        try await manager.dbPool.write { db in try db.execute(sql: "ALTER TABLE targets RENAME TO targets_gone") }
        XCTAssertNil(vm.moveCandidates())
        XCTAssertNotNil(vm.errorMessage)
    }

    // MARK: - Missing parent / link endpoint (#145)

    func testCreateChildUnderAParentDeletedElsewhere_NamesTheParent() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let parent = try makeStaleTarget(manager, text: "parent")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)

        let childID = await vm.createChild(parent, text: "child", intent: "", priority: "medium")
        XCTAssertNil(childID)

        XCTAssertEqual(
            vm.errorMessage,
            "Failed to create child target: \(TargetNotFoundError(id: parent.id).localizedDescription)"
        )
    }

    func testLinkFromATargetDeletedElsewhere_NamesTheSource() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let other = try await manager.dbPool.write { db in
            try TargetQueries.create(db, text: "other", periodStart: "2026-09-01", periodEnd: "2026-09-30")
        }
        let source = try makeStaleTarget(manager, text: "source")
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)

        await vm.createLink(from: source.id, to: other, relation: "blocks")

        XCTAssertEqual(
            vm.errorMessage,
            "Failed to link target: \(TargetNotFoundError(id: source.id).localizedDescription)"
        )
    }

    /// The executor's no-op short-circuits ("already done") used to answer
    /// from the caller's stale snapshot and report success for a deleted row.
    func testExecutorNoOpOnATargetDeletedElsewhere_Fails() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let stale = try makeStaleTarget(manager, text: "gone", subItems: #"[{"text":"a","done":true}]"#)
        let vm = TargetsViewModel(dbManager: manager, tower: manager.fakeTower)
        let action = ProposedAction(type: .toggleSubItem, reason: "r", index: 0, match: "a", done: true)

        await assertThrowsAsync({ try await TargetActionExecutor.apply(action, target: stale, viewModel: vm) }, {
            XCTAssertEqual($0.localizedDescription, TargetNotFoundError(id: stale.id).localizedDescription)
        })
    }

    func testTargetChat_OnATargetDeletedElsewhere_FailsTheCard_AndStartsNoTurn() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let live = try await manager.dbPool.write { db in
            try TargetQueries.create(
                db, text: "task", periodStart: "2026-09-01", periodEnd: "2026-09-30",
                subItems: #"[{"text":"a","done":true}]"#
            )
        }
        let child = try await manager.dbPool.write { db in
            try TargetQueries.create(db, text: "sub-task", periodStart: "2026-09-01", periodEnd: "2026-09-30", parentId: live)
        }
        let target = try XCTUnwrap(fetchTarget(manager, id: live))
        let mock = MockClaudeService()
        let conversationID = try await manager.dbPool.write { db -> Int64 in
            try ChatConversationQueries.create(
                db, title: "Task", contextType: "target", contextID: String(target.id)
            ).id
        }
        let chat = TargetChatViewModel(
            target: target, viewModel: TargetsViewModel(dbManager: manager, tower: manager.fakeTower), dbManager: manager,
            conversationID: conversationID, aiService: mock, toolsAvailable: true
        )
        try await manager.dbPool.write { db in try db.execute(sql: "DELETE FROM targets WHERE id = ?", arguments: [live]) }

        let card = TargetActionCard(
            messageID: UUID(),
            action: ProposedAction(type: .toggleSubItem, reason: "r", index: 0, match: "a", done: true),
            state: .pending
        )
        // Addresses the (now detached) sub-task: must fail for the same reason,
        // not as "not in this task's tree".
        let childCard = TargetActionCard(
            messageID: UUID(),
            action: ProposedAction(type: .updateStatus, reason: "r", status: "done", targetId: child),
            state: .pending
        )
        chat.actionCards = [card, childCard]
        await chat.approve(card)
        await chat.approve(childCard)

        let gone = TargetActionCard.State.failed(TargetNotFoundError(id: live).localizedDescription)
        XCTAssertEqual(chat.actionCards.map(\.state), [gone, gone])
        let fetchByIDResult = try await manager.dbPool.read { db in try TargetQueries.fetchByID(db, id: child)?.status }
        XCTAssertEqual(fetchByIDResult, "todo")
        XCTAssertTrue(chat.targetGone)
        XCTAssertEqual(chat.errorMessage, "This task no longer exists — it may have been deleted.")
        XCTAssertFalse(chat.isStreaming, "no follow-up turn about a deleted task")

        chat.inputText = "still there?"
        chat.send()
        XCTAssertFalse(chat.isStreaming)
        XCTAssertEqual(chat.inputText, "still there?", "nothing was sent, so the text stays")
        XCTAssertTrue(mock.prompts.isEmpty)
    }

    /// Loads a target, then deletes its row behind the caller's back and
    /// returns the stale snapshot.
    private func makeStaleTarget(_ manager: DatabaseManager, text: String, subItems: String = "[]") throws -> Target {
        let id = try manager.dbPool.write { db in
            try TargetQueries.create(db, text: text, periodStart: "2026-09-01", periodEnd: "2026-09-30", subItems: subItems)
        }
        let snapshot = try XCTUnwrap(manager.dbPool.read { db in try TargetQueries.fetchByID(db, id: id) })
        try manager.dbPool.write { db in try db.execute(sql: "DELETE FROM targets WHERE id = ?", arguments: [id]) }
        return snapshot
    }
}
