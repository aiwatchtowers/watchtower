import GRDB
import WatchtowerChatText
@testable import WatchtowerCore
import WatchtowerTestSupport
import XCTest

/// The panel's open edit against its own saves, a lost reply, a rewrite being streamed and a card that asks for a
/// version (spec 2026-12-19-chat-finish, Editor).
@MainActor
final class ArtifactPanelEditSafetyTests: XCTestCase {
    private var dbQueue: DatabaseQueue!
    private var writer: DatabaseArtifactWriter!
    private var chat: Int64 = 0
    private var messages: [Int64] = []

    private struct Lost: Error {}

    override func setUp() async throws {
        let queue = try TestDatabase.create()
        dbQueue = queue
        writer = DatabaseArtifactWriter(db: queue)
        (chat, messages) = try await queue.write { db in
            let chat = try TestDatabase.insertChatConversation(db)
            return (chat, try (0..<3).map { _ in
                try TestDatabase.insertChatMessage(db, conversationID: chat, role: "assistant", text: "")
            })
        }
    }

    private func draft(_ content: String, complete: Bool = true) -> ArtifactDraft {
        ArtifactDraft(key: "plan", kind: "document", title: "Plan", meta: [:], content: content, isComplete: complete)
    }

    /// The next version, by answer `answer`.
    private func store(_ content: String, answer: Int, edited: Bool = false) throws {
        _ = try dbQueue.write {
            try ChatArtifactQueries.saveVersion($0, conversationID: chat, messageID: messages[answer], draft: draft(content),
                                                edited: edited)
        }
    }

    private func contents() throws -> [String] {
        try dbQueue.read { try ChatArtifactQueries.versions($0, conversationID: chat, key: "plan").map(\.content) }
    }

    /// The panel over `versions`, one answer each, with an edit of the latest open.
    private func editing(_ text: String, over versions: String...) throws -> ArtifactPanelModel {
        for (answer, content) in versions.enumerated() { try store(content, answer: answer) }
        let model = ArtifactPanelModel(db: dbQueue, writer: writer, conversationID: chat, key: "plan")
        model.beginEdit()
        model.editText = text
        return model
    }

    // MARK: - The owner's own save

    /// The feed reads the panel again while the save runs: the version it just stored is the owner's, not news.
    func testTheOwnersVersionIsNotAnnouncedWhileItsSaveRuns() async throws {
        let model = try editing("mine", over: "one")
        var seen: [ArtifactEditConflict?] = []
        writer.afterWrite = {
            model.editText = "mine, and more"
            model.reload()
            seen.append(model.editConflict)
        }
        await model.saveEdit()
        XCTAssertEqual(seen, [nil])
        XCTAssertNil(model.editConflict)
        XCTAssertTrue(model.isEditing, "typed on")
    }

    /// Another version that lands behind the owner's while the save runs is told once it is over.
    func testAVersionBehindTheOwnersIsToldAfterTheSave() async throws {
        let model = try editing("mine", over: "one")
        writer.afterWrite = { [self] in
            model.editText = "mine, and more"
            try store("three", answer: 1)
            model.reload()
            XCTAssertNil(model.editConflict, "not while the save runs")
        }
        await model.saveEdit()
        XCTAssertEqual(model.editConflict, .newVersion(3))
        XCTAssertEqual(model.editText, "mine, and more")
    }

    // MARK: - A lost reply

    /// Stored, but the host closed before it answered: the text is there, so it is saved and nothing is left to write.
    func testALostReplyOfAStoredSaveIsASave() async throws {
        let model = try editing("mine", over: "one")
        writer.afterWrite = { throw Lost() }
        var saves = 0
        model.onSaved = { saves += 1 }
        await model.saveEdit()
        XCTAssertEqual(saves, 1, "the chat's list hears of it")
        XCTAssertNil(model.editConflict)
        XCTAssertFalse(model.isEditing)
        XCTAssertNil(model.errorMessage)
        XCTAssertEqual(model.displayed?.content, "mine")
        await model.saveEdit()
        XCTAssertEqual(try contents(), ["one", "mine"], "no second copy")
        XCTAssertEqual(writer.calls.count, 1)
    }

    /// The same with more typed meanwhile: the edit goes on over the stored version.
    func testALostReplyWithMoreTypedGoesOnOverTheStoredVersion() async throws {
        let model = try editing("mine", over: "one")
        writer.afterWrite = {
            model.editText = "mine, and more"
            throw Lost()
        }
        await model.saveEdit()
        XCTAssertNil(model.editConflict)
        XCTAssertEqual(model.editText, "mine, and more")
        writer.afterWrite = nil
        await model.saveEdit()
        XCTAssertEqual(writer.calls, ["edit plan v1", "edit plan v2"])
        XCTAssertEqual(try contents(), ["one", "mine", "mine, and more"])
        XCTAssertFalse(model.isEditing)
    }

    /// The store is seen only at a later read, also when another version came after it.
    func testALostReplyFoundLaterIsNoNewsButWhatCameAfterIs() async throws {
        let model = try editing("mine", over: "one")
        try await dbQueue.write { try $0.execute(sql: "ALTER TABLE chat_artifacts RENAME TO gone") }
        await model.saveEdit()
        XCTAssertNotNil(model.errorMessage)
        XCTAssertTrue(model.isEditing)
        try await dbQueue.write { try $0.execute(sql: "ALTER TABLE gone RENAME TO chat_artifacts") }
        model.editText = "mine, and more"
        try store("mine", answer: 0, edited: true)
        model.reload()
        XCTAssertNil(model.editConflict)
        XCTAssertEqual(model.editText, "mine, and more")
        try store("three", answer: 1)
        model.reload()
        XCTAssertEqual(model.editConflict, .newVersion(3))
    }

    /// Pressed again before any read saw the stored text: the press reads first and writes nothing twice.
    func testSavingAgainAfterALostReplyMakesNoDuplicate() async throws {
        let model = try editing("mine", over: "one")
        try await dbQueue.write { try $0.execute(sql: "ALTER TABLE chat_artifacts RENAME TO gone") }
        await model.saveEdit()
        try await dbQueue.write { try $0.execute(sql: "ALTER TABLE gone RENAME TO chat_artifacts") }
        try store("mine", answer: 0, edited: true)
        await model.saveEdit()
        XCTAssertEqual(try contents(), ["one", "mine"])
        XCTAssertFalse(model.isEditing)
    }

    /// A save that stored nothing: the same text in a version known before it, under another one, is not that save.
    func testAFailedSaveIsNotTakenForAnOlderVersionWithTheSameText() async throws {
        let model = try editing("mine", over: "one")
        try store("mine", answer: 1)
        try store("three", answer: 2)
        model.reload()
        XCTAssertEqual(model.editConflict, .newVersion(3))
        try await dbQueue.write { try $0.execute(sql: "ALTER TABLE chat_artifacts RENAME TO gone") }
        await model.saveEdit()
        try await dbQueue.write { try $0.execute(sql: "ALTER TABLE gone RENAME TO chat_artifacts") }
        model.reload()
        XCTAssertTrue(model.isEditing)
        XCTAssertEqual(model.editConflict, .newVersion(3))
    }

    /// The stored latest text is what the owner sent, whoever stored it: no warning and nothing left to write.
    func testALatestVersionWithTheSentTextEndsTheEdit() async throws {
        let model = try editing("mine", over: "one")
        try store("mine", answer: 1)
        model.reload()
        writer.beforeWrite = { throw Lost() }
        await model.saveEdit()
        XCTAssertFalse(model.isEditing)
        XCTAssertNil(model.editConflict)
        XCTAssertEqual(try contents(), ["one", "mine"])
    }

    /// A version that came after the failed save is first seen by the read before the retry: Save stops with the warning
    /// and writes nothing until it is pressed again.
    func testARetryStopsAtAVersionItSeesFirst() async throws {
        let model = try editing("mine", over: "one")
        writer.beforeWrite = { throw Lost() }
        await model.saveEdit()
        writer.beforeWrite = nil
        try store("two", answer: 1)
        await model.saveEdit()
        XCTAssertEqual(try contents(), ["one", "two"], "nothing written over a version not seen")
        XCTAssertEqual(model.editConflict, .newVersion(2))
        XCTAssertEqual(model.editText, "mine")
        XCTAssertNil(model.errorMessage, "the warning is what it says now")
        await model.saveEdit()
        XCTAssertEqual(try contents(), ["one", "two", "mine"], "the owner's choice")
        XCTAssertFalse(model.isEditing)
    }

    /// A warning the owner has already seen does not stop the retry of Save mine.
    func testARetryOverAKnownVersionWrites() async throws {
        let model = try editing("mine", over: "one")
        try store("two", answer: 1)
        model.reload()
        writer.beforeWrite = { throw Lost() }
        await model.saveEdit()
        writer.beforeWrite = nil
        await model.saveEdit()
        XCTAssertEqual(try contents(), ["one", "two", "mine"])
    }

    /// The version under the warning changed once more since the failed save: the warning reads the same, so the retry
    /// says it and stops, whether its own read or an earlier one found it.
    func testARetryStopsAtAVersionChangedOnceMore() async throws {
        for readBefore in [false, true] {
            try await dbQueue.write { try $0.execute(sql: "DELETE FROM chat_artifacts") }
            let model = try editing("mine", over: "one")
            try store("one, changed", answer: 0)
            model.reload()
            XCTAssertEqual(model.editConflict, .changedInPlace(1))
            writer.beforeWrite = { throw Lost() }
            await model.saveEdit()
            writer.beforeWrite = nil
            try store("one, changed twice", answer: 0)
            if readBefore { model.reload() }
            await model.saveEdit()
            XCTAssertEqual(try contents(), ["one, changed twice"], "read before: \(readBefore)")
            XCTAssertEqual(model.editText, "mine")
            let told = "v1 was changed again. Save once more to keep your text."
            XCTAssertEqual(model.errorMessage, told)
            model.reload()
            XCTAssertEqual(model.errorMessage, told, "until the next Save")
            await model.saveEdit()
            XCTAssertEqual(try contents(), ["one, changed twice", "mine"])
            XCTAssertFalse(model.isEditing)
        }
    }

    /// The line of a save that did not go is the edit's: Cancel takes it away with the edit. A failed read's stays.
    func testCancelTakesTheSavesLineAway() async throws {
        let model = try editing("mine", over: "one")
        try store("one, changed", answer: 0)
        model.reload()
        writer.beforeWrite = { throw Lost() }
        await model.saveEdit()
        writer.beforeWrite = nil
        try store("one, changed twice", answer: 0)
        await model.saveEdit()
        XCTAssertEqual(model.errorMessage, "v1 was changed again. Save once more to keep your text.")
        model.cancelEdit()
        XCTAssertNil(model.errorMessage)

        model.beginEdit()
        try await dbQueue.write { try $0.execute(sql: "ALTER TABLE chat_artifacts RENAME TO gone") }
        model.reload()
        let unread = try XCTUnwrap(model.errorMessage)
        model.cancelEdit()
        XCTAssertEqual(model.errorMessage, unread, "the version shown may be old")
    }

    /// A change the owner has looked at ("See v2") does not stop the retry.
    func testARetryOverAChangeLookedAtWrites() async throws {
        let model = try editing("mine", over: "one")
        try store("two", answer: 1)
        model.reload()
        writer.beforeWrite = { throw Lost() }
        await model.saveEdit()
        writer.beforeWrite = nil
        try store("two, changed", answer: 1)
        model.reload()
        model.viewNewVersion()
        model.backToEdit()
        await model.saveEdit()
        XCTAssertEqual(try contents(), ["one", "two, changed", "mine"])
    }

    /// The fake keeps the engine's rule (`TestEditArtifact_SameText`).
    func testTheBasesOwnTextIsAVersionOnlyOverANewerOne() async throws {
        try store("one", answer: 0)
        let same = try await writer.edit(conversationID: chat, key: "plan", version: 1, content: "one")
        XCTAssertEqual(same, 1)
        try store("two", answer: 1)
        let next = try await writer.edit(conversationID: chat, key: "plan", version: 1, content: "one")
        XCTAssertEqual(next, 3)
        XCTAssertEqual(try contents(), ["one", "two", "one"])
    }

    // MARK: - A rewrite streamed while the text waits

    func testAParkedDraftShowsStoredVersionsOnly() throws {
        let model = try editing("mine", over: "one")
        try store("two", answer: 1)
        model.reload()
        model.viewNewVersion()
        model.applyStreaming([draft("three, ha", complete: false)])
        XCTAssertEqual(model.displayed?.content, "two")
        XCTAssertNil(model.writing)
        XCTAssertEqual(model.versionLabel, "v2")
        XCTAssertEqual(model.writingElsewhereHint, "v3 is being written")
        model.applyStreaming([draft("three, whole")])
        XCTAssertEqual(model.displayed?.content, "two", "written, not stored")
        XCTAssertEqual(model.versionLabel, "v2")
        model.cancelEdit()
        XCTAssertEqual(model.displayed?.content, "three, whole", "with no draft waiting the panel follows the rewrite again")
    }

    // MARK: - A card's version

    func testShowPicksTheVersionAndFollowsTheLatest() throws {
        for (answer, content) in ["one", "two", "three"].enumerated() { try store(content, answer: answer) }
        let model = ArtifactPanelModel(db: dbQueue, writer: writer, conversationID: chat, key: "plan")
        model.show(version: 2)
        XCTAssertEqual(model.selectedVersion, 2)
        XCTAssertEqual(model.displayed?.content, "two")
        model.show(version: 3)
        XCTAssertNil(model.selectedVersion, "the latest is followed")
        model.show(version: 1)
        model.show(version: 9)
        XCTAssertNil(model.selectedVersion, "a version this answer does not have")
        try store("four", answer: 2, edited: true)
        model.show(version: 4)
        XCTAssertEqual(model.displayed?.content, "four", "read before it is shown")
    }

    func testShowChangesNothingUnderAnOpenEdit() throws {
        let model = try editing("mine", over: "one", "two")
        model.show(version: 1)
        XCTAssertNil(model.selectedVersion)
        XCTAssertTrue(model.showsEditor)
        try store("three", answer: 2)
        model.reload()
        model.viewNewVersion()
        model.show(version: 1)
        XCTAssertTrue(model.isViewingOverDraft)
        XCTAssertEqual(model.displayed?.content, "three")
    }
}
