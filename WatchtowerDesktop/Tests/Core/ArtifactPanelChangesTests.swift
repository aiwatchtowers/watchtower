import GRDB
import WatchtowerChatText
@testable import WatchtowerCore
import WatchtowerTestSupport
import XCTest

/// "Show changes" on the artifact panel: which two versions, and when.
@MainActor
final class ArtifactPanelChangesTests: XCTestCase {
    private var dbQueue: DatabaseQueue!
    private var chat: Int64 = 0

    override func setUp() async throws {
        dbQueue = try TestDatabase.create()
        chat = try await dbQueue.write { try TestDatabase.insertChatConversation($0) }
    }

    /// The answer after `parent`, writing the next version; it is the branch shown.
    @discardableResult
    private func store(_ content: String, after parent: Int64? = nil, kind: String = "document") throws -> Int64 {
        try dbQueue.write { db in
            let message = try TestDatabase.insertChatMessage(db, conversationID: chat, role: "assistant", text: "", parentID: parent)
            let draft = ArtifactDraft(key: "q3", kind: kind, title: "Q3", meta: [:], content: content, isComplete: true)
            _ = try ChatArtifactQueries.saveVersion(db, conversationID: chat, messageID: message, draft: draft, edited: false)
            try db.execute(sql: "UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?", arguments: [message, chat])
            return message
        }
    }

    private func newModel() -> ArtifactPanelModel {
        ArtifactPanelModel(db: dbQueue, writer: DatabaseArtifactWriter(db: dbQueue), conversationID: chat, key: "q3")
    }

    /// The old and the new text on screen, once they are compared.
    private func texts(_ model: ArtifactPanelModel) async -> [String] {
        await model.changesTask?.value
        guard case .lines(let lines) = model.changes?.body else { return [] }
        return [lines.filter { $0.kind != .added }, lines.filter { $0.kind != .removed }].map { $0.map(\.text).joined(separator: "\n") }
    }

    func testTheVersionBeforeIsTheOneOnTheVisibleBranch() async throws {
        let second = try store("v2", after: store("v1"))
        try store("v4", after: store("v3", after: second))
        try store("v5", after: second)
        let model = newModel()
        XCTAssertEqual(model.versions.map(\.version), [1, 2, 5])
        XCTAssertNil(model.changes)
        model.showsChanges = true
        XCTAssertTrue(model.isShowingChanges)
        let shown = await texts(model)
        XCTAssertEqual(shown, ["v2", "v5"])
        XCTAssertEqual(model.changes?.oldVersion, 2)
    }

    func testAnotherVersionCancelsTheComparison() async throws {
        try store("v3", after: store("v2", after: store("v1")))
        let model = newModel()
        model.showsChanges = true
        let running = try XCTUnwrap(model.changesTask)
        model.choose(2)
        XCTAssertTrue(running.isCancelled)
        // Whichever ends first, the cancelled one says nothing.
        let shown = await texts(model)
        await running.value
        XCTAssertEqual(shown, ["v1", "v2"])
        XCTAssertEqual(model.changes?.oldVersion, 1)

        // Not a moment of v1 → v2 under the header of v3.
        model.choose(nil)
        XCTAssertNil(model.changes)
        // The first version has nothing before it; the button is back with the next.
        model.choose(1)
        XCTAssertFalse(model.canShowChanges)
        XCTAssertFalse(model.isShowingChanges)
        model.choose(2)
        XCTAssertTrue(model.isShowingChanges)
    }

    func testLeavingAndReturningComputesAgain() async throws {
        try store("v2", after: store("v1"))
        let model = newModel()
        model.showsChanges = true
        _ = await texts(model)
        XCTAssertNotNil(model.changes)
        model.showsChanges = false
        XCTAssertNil(model.changes)
        XCTAssertTrue(model.canComment)
        model.showsChanges = true
        XCTAssertNil(model.changes)
        XCTAssertFalse(model.canComment)
        let shown = await texts(model)
        XCTAssertEqual(shown, ["v1", "v2"])
        // A read that finds the same texts does not start over.
        model.reload()
        XCTAssertNotNil(model.changes)
    }

    /// Another artifact or another chat takes the panel's place: the model goes, and its comparison with it.
    func testAPanelThatGoesCancelsItsComparison() async throws {
        try store("v2", after: store("v1"))
        var model: ArtifactPanelModel? = newModel()
        model?.showsChanges = true
        let running = try XCTUnwrap(model?.changesTask)
        model = nil
        XCTAssertTrue(running.isCancelled)
        await running.value
    }

    /// The panel follows the answer's version, and its changes with it.
    func testAnAnswerAddsAVersion() async throws {
        let second = try store("v2", after: store("v1"))
        let model = newModel()
        model.showsChanges = true
        _ = await texts(model)
        let draft = ArtifactDraft(key: "q3", kind: "document", title: "Q3", meta: [:], content: "v", isComplete: false)
        model.applyStreaming([draft], messageID: 9)
        XCTAssertTrue(model.isShowingChanges, "v2 is still on screen")
        XCTAssertNotNil(model.changes)
        let whole = ArtifactDraft(key: "q3", kind: "document", title: "Q3", meta: [:], content: "v3", isComplete: true)
        model.applyStreaming([whole], messageID: 9)
        XCTAssertFalse(model.isShowingChanges, "the draft is not stored yet")
        try store("v3", after: second)
        model.turnFinished()
        XCTAssertTrue(model.isShowingChanges)
        let shown = await texts(model)
        XCTAssertEqual(shown, ["v2", "v3"])
    }

    /// The changes of an older version the owner chose stay under an answer that adds one.
    func testAnAnswerLeavesTheChangesOfAnOlderVersion() async throws {
        let third = try store("v3", after: store("v2", after: store("v1")))
        let model = newModel()
        model.choose(2)
        model.showsChanges = true
        _ = await texts(model)
        let compared = try XCTUnwrap(model.changesTask)
        let shown = try XCTUnwrap(model.changes)
        XCTAssertEqual(shown.oldVersion, 1)
        for isComplete in [false, true] {
            let draft = ArtifactDraft(key: "q3", kind: "document", title: "Q3", meta: [:], content: "v4", isComplete: isComplete)
            model.applyStreaming([draft], messageID: 9)
            XCTAssertTrue(model.isShowingChanges)
            XCTAssertEqual(model.changes, shown)
        }
        try store("v4", after: third)
        model.turnFinished()
        XCTAssertEqual(model.readyVersion, 4)
        XCTAssertTrue(model.isShowingChanges)
        XCTAssertEqual(model.selectedVersion, 2)
        XCTAssertEqual(model.changes, shown)
        XCTAssertEqual(model.changesTask, compared, "not compared again")
    }

    /// The same version written anew is compared anew.
    func testAChangeInPlaceIsComparedAgain() async throws {
        try store("v2", after: store("v1"))
        let model = newModel()
        model.showsChanges = true
        _ = await texts(model)
        try await dbQueue.write { try $0.execute(sql: "UPDATE chat_artifacts SET content = 'other' WHERE version = 2") }
        model.reload()
        let shown = await texts(model)
        XCTAssertEqual(shown, ["v1", "other"])
    }

    func testAnEditTakesThePlaceOfTheChanges() async throws {
        try store("v2", after: store("v1"))
        let model = newModel()
        model.showsChanges = true
        let running = try XCTUnwrap(model.changesTask)
        model.beginEdit()
        XCTAssertTrue(running.isCancelled)
        XCTAssertFalse(model.canShowChanges)
        XCTAssertTrue(model.showsEditor)
        await running.value
        XCTAssertNil(model.changes)
        model.cancelEdit()
        let shown = await texts(model)
        XCTAssertEqual(shown, ["v1", "v2"])

        // Kept off screen as an edit, it comes back as one.
        model.beginEdit()
        model.leaveScreen()
        XCTAssertFalse(model.showsChanges)
    }

    /// The two texts are the ones the panel has read: a failed read is said, and what is on screen stays.
    func testAFailedReadKeepsTheText() async throws {
        try store("v2", after: store("v1"))
        let model = newModel()
        try await dbQueue.write { try $0.execute(sql: "ALTER TABLE chat_artifacts RENAME TO gone") }
        model.reload()
        XCTAssertNotNil(model.errorMessage)
        XCTAssertEqual(model.displayed?.content, "v2")
        model.showsChanges = true
        let shown = await texts(model)
        XCTAssertEqual(shown, ["v1", "v2"])
        XCTAssertNotNil(model.errorMessage)

        // Nothing was ever read: nothing to compare.
        let empty = newModel()
        empty.showsChanges = true
        XCTAssertNotNil(empty.errorMessage)
        XCTAssertFalse(empty.isShowingChanges)
    }

    func testAPageHasNoChanges() throws {
        try store("<p>2</p>", after: store("<p>1</p>", kind: "html"), kind: "html")
        let model = newModel()
        model.showsChanges = true
        XCTAssertFalse(model.isShowingChanges)
        XCTAssertNil(model.changesTask)
    }
}
