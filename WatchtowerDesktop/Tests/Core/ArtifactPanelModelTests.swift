import XCTest
import GRDB
import WatchtowerTestSupport
@testable import WatchtowerCore
import WatchtowerChatText

@MainActor
final class ArtifactPanelModelTests: XCTestCase {
    private var dbQueue: DatabaseQueue!
    private var conversationID: Int64 = 0
    private var m1: Int64 = 0
    private var m2: Int64 = 0

    override func setUp() async throws {
        dbQueue = try TestDatabase.create()
        (conversationID, m1, m2) = try await dbQueue.write { db in
            try db.execute(sql: "INSERT INTO chat_conversations (title, created_at, updated_at) VALUES ('', 0, 0)")
            let conversation = db.lastInsertedRowID
            var ids: [Int64] = []
            for _ in 0..<2 {
                try db.execute(sql: "INSERT INTO chat_messages (conversation_id, role, text, turn_id, created_at) VALUES (?, 'assistant', '', '', 0)",
                               arguments: [conversation])
                ids.append(db.lastInsertedRowID)
            }
            return (conversation, ids[0], ids[1])
        }
    }

    private func doc(_ content: String, complete: Bool = true) -> ArtifactDraft {
        ArtifactDraft(key: "q3", kind: "document", title: "Q3", meta: [:], content: content, isComplete: complete)
    }

    private func store(_ content: String, message: Int64, edited: Bool = false) throws {
        _ = try dbQueue.write {
            try ChatArtifactQueries.saveVersion($0, conversationID: conversationID, messageID: message, draft: doc(content), edited: edited)
        }
    }

    func testShowsLatestAndSwitchesVersions() throws {
        try store("v1", message: m1)
        try store("v2", message: m2)
        let model = ArtifactPanelModel(db: dbQueue, writer: DatabaseArtifactWriter(db: dbQueue), conversationID: conversationID, key: "q3")
        XCTAssertEqual(model.versions.map(\.version), [1, 2])
        XCTAssertEqual(model.displayed?.content, "v2")
        model.selectedVersion = 1
        XCTAssertEqual(model.displayed?.content, "v1")
    }

    private func newModel() -> ArtifactPanelModel {
        ArtifactPanelModel(db: dbQueue, writer: DatabaseArtifactWriter(db: dbQueue), conversationID: conversationID, key: "q3")
    }

    private func storeVersions(_ numbers: ClosedRange<Int>) throws {
        for number in numbers {
            let message = try dbQueue.write {
                try TestDatabase.insertChatMessage($0, conversationID: conversationID, role: "assistant", text: "")
            }
            try store("v\(number)", message: message)
        }
    }

    /// The panel moves to a new version only from the newest one, and never under an open edit.
    func testFollowsOnlyTheNewest() throws {
        try storeVersions(1...4)
        let model = newModel()
        try storeVersions(5...5)
        model.reload()
        XCTAssertEqual(model.displayed?.content, "v5")
        XCTAssertNil(model.readyVersion)

        // Picked by its number, the newest is still the newest.
        model.choose(5)
        try storeVersions(6...6)
        model.reload()
        XCTAssertEqual(model.displayed?.content, "v6")

        // On an old one nothing moves; only what came after the choice is news.
        model.choose(3)
        XCTAssertNil(model.readyVersion)
        try storeVersions(7...7)
        model.reload()
        XCTAssertEqual(model.displayed?.content, "v3")
        XCTAssertEqual(model.readyVersion, 7)

        // While editing, the edit's own line is the only one.
        model.beginEdit()
        XCTAssertNil(model.readyVersion)
        XCTAssertEqual(model.editConflict, nil)
        try storeVersions(8...8)
        model.reload()
        XCTAssertEqual(model.editConflict, .newVersion(8))
        XCTAssertNil(model.readyVersion)
        model.editText = "v3"
        model.cancelEdit()

        model.choose(3)
        XCTAssertNil(model.readyVersion)
        try storeVersions(9...9)
        model.reload()
        XCTAssertEqual(model.readyVersion, 9)
        model.showReadyVersion()
        XCTAssertEqual(model.displayed?.content, "v9")
        XCTAssertNil(model.readyVersion)
        XCTAssertNil(model.selectedVersion, "followed from now on")
    }

    /// Picked while the next one is being written: it stays, and the line tells of the next one.
    func testAVersionPickedDuringAnAnswerStays() throws {
        try storeVersions(1...1)
        let model = newModel()
        model.applyStreaming([doc("half", complete: false)])
        model.choose(1)
        XCTAssertEqual(model.displayed?.content, "v1")
        try storeVersions(2...2)
        model.turnFinished()
        XCTAssertEqual(model.displayed?.content, "v1")
        XCTAssertEqual(model.readyVersion, 2)
    }

    /// With one stored version there is a choice only while the next one is written: v1, or what is being written.
    func testTheVersionPickerIsThereWhileTheSecondVersionIsWritten() throws {
        let model = newModel()
        model.applyStreaming([doc("half", complete: false)])
        XCTAssertFalse(model.offersVersions, "a first draft, nothing stored")
        model.turnFinished(.failed)
        try storeVersions(1...1)
        model.reload()
        XCTAssertFalse(model.offersVersions, "one version, no draft")
        model.applyStreaming([doc("half", complete: false)])
        XCTAssertTrue(model.offersVersions)
        model.choose(1)
        XCTAssertTrue(model.offersVersions)
        try storeVersions(2...2)
        model.turnFinished()
        XCTAssertEqual(model.displayed?.content, "v1")
        XCTAssertEqual(model.readyVersion, 2)
        XCTAssertTrue(model.offersVersions)
    }

    /// Another answer chosen with the artifact open: its version there, else the panel has nothing of it to show.
    func testBranchSwitchWithOpenArtifact() throws {
        let (first, second) = try dbQueue.write { db in
            (try TestDatabase.insertChatMessage(db, conversationID: conversationID, role: "assistant", text: "", parentID: m1),
             try TestDatabase.insertChatMessage(db, conversationID: conversationID, role: "assistant", text: "", parentID: m1))
        }
        func show(_ leaf: Int64) throws {
            try dbQueue.write {
                try $0.execute(sql: "UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?", arguments: [leaf, conversationID])
            }
        }
        try show(first)
        try store("on the first", message: first)
        let model = newModel()
        XCTAssertFalse(model.hasLeftTheBranch)
        try show(second)
        model.reload()
        XCTAssertTrue(model.hasLeftTheBranch)
        try store("on the second", message: second)
        model.reload()
        XCTAssertFalse(model.hasLeftTheBranch)
        XCTAssertEqual(model.displayed?.content, "on the second")
        try show(first)
        model.reload()
        XCTAssertEqual(model.displayed?.content, "on the first")
    }

    /// "v3 is ready" is for a version that came while the owner looked at this branch, never for one another branch had.
    func testAnotherBranchsVersionIsNotNews() throws {
        func answer() throws -> Int64 {
            try dbQueue.write {
                try TestDatabase.insertChatMessage($0, conversationID: conversationID, role: "assistant", text: "", parentID: m1)
            }
        }
        func show(_ leaf: Int64) throws {
            try dbQueue.write {
                try $0.execute(sql: "UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?", arguments: [leaf, conversationID])
            }
        }
        let (first, second, third) = (try answer(), try answer(), try answer())
        try store("common", message: m1)
        try store("on the first", message: first)
        try store("on the second", message: second)
        try show(first)
        let model = newModel()
        model.choose(1)
        try show(second)
        model.reload()
        XCTAssertEqual(model.versions.map(\.version), [1, 3])
        XCTAssertNil(model.readyVersion, "v3 was there before")

        // Written on this branch meanwhile: news, until another branch is shown.
        try store("edited", message: second, edited: true)
        model.reload()
        XCTAssertEqual(model.readyVersion, 4)
        model.reload()
        XCTAssertEqual(model.readyVersion, 4, "still so after another read")
        try show(first)
        model.reload()
        XCTAssertNil(model.readyVersion)
        try show(second)
        model.reload()
        XCTAssertNil(model.readyVersion, "back: not what came before the eyes of the owner")

        // The branch and a version the panel never read come in one read: seen nowhere, but not before the owner's eyes.
        try store("on the third", message: third)
        try show(third)
        model.reload()
        XCTAssertEqual(model.versions.map(\.version), [1, 5])
        XCTAssertNil(model.readyVersion)
    }

    /// Nothing stored yet is not a branch left: a first version is being written, or its answer failed.
    func testAFirstVersionIsNotALeftBranch() throws {
        let model = newModel()
        XCTAssertFalse(model.hasLeftTheBranch)
        model.applyStreaming([doc("half", complete: false)])
        XCTAssertFalse(model.hasLeftTheBranch)
        model.turnFinished()
        XCTAssertFalse(model.hasLeftTheBranch)
    }

    func testLiveDraftWinsWhileStreamingThenStoredVersionAfter() throws {
        let model = ArtifactPanelModel(db: dbQueue, writer: DatabaseArtifactWriter(db: dbQueue), conversationID: conversationID, key: "q3")
        XCTAssertNil(model.displayed)
        model.applyStreaming([doc("partial", complete: false)])
        XCTAssertEqual(model.displayed?.content, "partial")
        model.applyStreaming([ArtifactDraft(key: "other", kind: "document", title: "O", meta: [:], content: "x", isComplete: false)])
        XCTAssertEqual(model.displayed?.content, "partial", "another key's draft does not touch this panel")
        try store("final", message: m1)
        model.turnFinished()
        XCTAssertNil(model.liveDraft)
        XCTAssertEqual(model.displayed?.content, "final")
    }

    func testEditSavesNewEditedVersion() async throws {
        try store("v1", message: m1)
        let model = ArtifactPanelModel(db: dbQueue, writer: DatabaseArtifactWriter(db: dbQueue), conversationID: conversationID, key: "q3")
        model.beginEdit()
        XCTAssertTrue(model.isEditing)
        XCTAssertEqual(model.editText, "v1")
        model.editText = "v1 edited"
        await model.saveEdit()
        XCTAssertFalse(model.isEditing)
        XCTAssertNil(model.errorMessage)
        XCTAssertEqual(model.versions.map(\.version), [1, 2])
        XCTAssertEqual(model.versions.last?.edited, true)
        XCTAssertEqual(model.displayed?.content, "v1 edited")
    }

    func testUnchangedEditWritesNothingAndEditIsBlockedWhileWriting() async throws {
        try store("v1", message: m1)
        let model = ArtifactPanelModel(db: dbQueue, writer: DatabaseArtifactWriter(db: dbQueue), conversationID: conversationID, key: "q3")
        model.beginEdit()
        await model.saveEdit()
        XCTAssertEqual(model.versions.count, 1)
        model.applyStreaming([doc("streaming", complete: false)])
        model.beginEdit()
        XCTAssertFalse(model.isEditing)
    }

    func testFailedSaveKeepsEditorOpen() async throws {
        try store("v1", message: m1)
        let model = ArtifactPanelModel(db: dbQueue, writer: DatabaseArtifactWriter(db: dbQueue), conversationID: conversationID, key: "q3")
        model.beginEdit()
        model.editText = "changed"
        try await dbQueue.write { try $0.execute(sql: "DROP TABLE chat_artifacts") }
        await model.saveEdit()
        XCTAssertTrue(model.isEditing, "UI state is cleared only after the write succeeds")
        XCTAssertEqual(model.editText, "changed")
        XCTAssertNotNil(model.errorMessage)
    }

    func testWritingOverAStoredVersionKeepsShowingItWithTheNextVersionsProgress() throws {
        try store("v1", message: m1)
        let model = ArtifactPanelModel(db: dbQueue, writer: DatabaseArtifactWriter(db: dbQueue), conversationID: conversationID, key: "q3")
        XCTAssertNil(model.writing)
        XCTAssertEqual(model.versionLabel, "v1", "the version shows even with one version")
        model.applyStreaming([doc(String(repeating: "a", count: 34_000), complete: false)])
        XCTAssertEqual(model.displayed?.content, "v1", "the stored version stays on screen while v2 is written")
        XCTAssertEqual(model.writing, ArtifactWritingState(
            title: "Q3", previousVersion: 1, nextVersion: 2,
            progress: ArtifactWritingProgress(content: String(repeating: "a", count: 34_000), isCut: false)))
        XCTAssertEqual(model.writing?.bannerText, "Writing v2… · 34 KB")
        XCTAssertNil(model.writing?.cutNotice)
        XCTAssertEqual(model.versionLabel, "v2 · writing")
        XCTAssertFalse(model.canComment, "no comments while writing")
        XCTAssertNil(model.writingElsewhereHint)
        model.selectedVersion = 1
        XCTAssertNil(model.writing, "an explicitly chosen version is not the one being written")
        XCTAssertEqual(model.versionLabel, "v1")
        XCTAssertEqual(model.writingElsewhereHint, "v2 is being written")
    }

    func testAFirstVersionBeingWrittenIsAPlaceholderWithItsSource() {
        let model = ArtifactPanelModel(db: dbQueue, writer: DatabaseArtifactWriter(db: dbQueue), conversationID: conversationID, key: "q3")
        model.applyStreaming([doc("partial", complete: false)])
        XCTAssertNil(model.writing?.previousVersion)
        XCTAssertEqual(model.writing?.placeholderTitle, "Writing Q3…")
        XCTAssertEqual(model.writing?.placeholderSize, "7 bytes so far")
        XCTAssertEqual(model.displayed?.content, "partial", "the source behind Show source")
        XCTAssertEqual(model.versionLabel, "v1 · writing")
    }

    func testACutLiveTextSaysThePreviewStoppedAndTheSizeIsAFloor() throws {
        try store("v1", message: m1)
        let model = ArtifactPanelModel(db: dbQueue, writer: DatabaseArtifactWriter(db: dbQueue), conversationID: conversationID, key: "q3")
        model.applyStreaming([doc(String(repeating: "a", count: 12_000), complete: false)], liveTextCut: true)
        XCTAssertEqual(model.writing?.bannerText, "Writing v2… · 12 KB+")
        XCTAssertEqual(model.writing?.cutNotice, ArtifactWritingProgress.panelCutNotice)
        model.applyStreaming([doc("whole")], liveTextCut: true)
        XCTAssertFalse(model.liveTextCut, "a finished draft is not the one at the cut")
        XCTAssertNil(model.writing)
    }

    func testFinishingOverAShownVersionNamesTheNewOneBriefly() throws {
        try store("v1", message: m1)
        let model = ArtifactPanelModel(db: dbQueue, writer: DatabaseArtifactWriter(db: dbQueue), conversationID: conversationID, key: "q3")
        model.applyStreaming([doc("v2 partial", complete: false)], liveTextCut: true)
        try store("v2", message: m2)
        model.turnFinished()
        XCTAssertEqual(model.justUpdatedTo, 2)
        XCTAssertEqual(model.displayed?.content, "v2")
        XCTAssertFalse(model.liveTextCut)
        XCTAssertEqual(model.versionLabel, "v2")
        model.clearUpdateNote()
        XCTAssertNil(model.justUpdatedTo)
    }

    func testAWholeDraftBeforeTheTurnEndsStillNamesTheNewVersion() throws {
        try store("v1", message: m1)
        let model = ArtifactPanelModel(db: dbQueue, writer: DatabaseArtifactWriter(db: dbQueue), conversationID: conversationID, key: "q3")
        model.applyStreaming([doc("v2 part", complete: false)])
        XCTAssertEqual(model.writingOverVersion, 1)
        model.applyStreaming([doc("v2 whole")])
        XCTAssertEqual(model.displayed?.content, "v2 whole", "the whole draft shows before it is stored")
        XCTAssertEqual(model.versionLabel, "v2", "no longer writing")
        XCTAssertEqual(model.writingOverVersion, 1, "kept once the draft is whole")
        try store("v2", message: m2)
        model.turnFinished()
        XCTAssertEqual(model.justUpdatedTo, 2)
        XCTAssertNil(model.writingOverVersion)
    }

    func testAPanelOpenedAfterTheBlockClosedStillKnowsTheVersionItWritesOver() throws {
        try store("v1", message: m1)
        let failing = ArtifactPanelModel(db: dbQueue, writer: DatabaseArtifactWriter(db: dbQueue), conversationID: conversationID, key: "q3")
        failing.applyStreaming([doc("v2 whole")])
        XCTAssertEqual(failing.writingOverVersion, 1)
        failing.turnFinished(.failed)
        XCTAssertEqual(failing.turnNote, .failedOver(kept: 1, next: 2), "no silent revert to v1")

        let completing = ArtifactPanelModel(db: dbQueue, writer: DatabaseArtifactWriter(db: dbQueue), conversationID: conversationID, key: "q3")
        completing.applyStreaming([doc("v2 whole")])
        try store("v2 whole", message: m2)
        completing.turnFinished(.complete)
        XCTAssertEqual(completing.turnNote?.text, "Updated to v2")
    }

    func testStreamingAgainClearsTheUpdateNote() throws {
        try store("v1", message: m1)
        let model = ArtifactPanelModel(db: dbQueue, writer: DatabaseArtifactWriter(db: dbQueue), conversationID: conversationID, key: "q3")
        model.applyStreaming([doc("v2 part", complete: false)])
        try store("v2", message: m2)
        model.turnFinished()
        XCTAssertEqual(model.justUpdatedTo, 2)
        model.applyStreaming([doc("v3 part", complete: false)])
        XCTAssertNil(model.justUpdatedTo)
        XCTAssertEqual(model.writingOverVersion, 2)
    }

    func testFinishingWhileAVersionIsChosenKeepsItAndNamesNothing() throws {
        try store("v1", message: m1)
        let model = ArtifactPanelModel(db: dbQueue, writer: DatabaseArtifactWriter(db: dbQueue), conversationID: conversationID, key: "q3")
        model.applyStreaming([doc("v2 part", complete: false)])
        model.selectedVersion = 1
        try store("v2", message: m2)
        model.turnFinished()
        XCTAssertEqual(model.selectedVersion, 1)
        XCTAssertEqual(model.displayed?.content, "v1")
        XCTAssertNil(model.justUpdatedTo)
    }

    func testAStoppedAnswerSaysItsStoredVersionHoldsTheTextSoFar() throws {
        try store("v1", message: m1)
        let model = ArtifactPanelModel(db: dbQueue, writer: DatabaseArtifactWriter(db: dbQueue), conversationID: conversationID, key: "q3")
        model.applyStreaming([doc("v2 part", complete: false)])
        try store("v2 part", message: m2)
        model.turnFinished(.stopped)
        XCTAssertEqual(model.turnNote, .stopped(version: 2))
        XCTAssertEqual(model.turnNote?.text, "Stopped — v2 holds what was written so far")
        XCTAssertNil(model.justUpdatedTo, "no check mark for a stopped answer")
        model.clearUpdateNote()
        XCTAssertEqual(model.turnNote, .stopped(version: 2), "it does not go by itself")
    }

    func testAFailedAnswerOverAStoredVersionSaysItIsUnchanged() throws {
        try store("v1", message: m1)
        let model = ArtifactPanelModel(db: dbQueue, writer: DatabaseArtifactWriter(db: dbQueue), conversationID: conversationID, key: "q3")
        model.applyStreaming([doc("v2 part", complete: false)])
        model.turnFinished(.failed)
        XCTAssertEqual(model.turnNote?.text, "The answer failed before v2 was saved — v1 is unchanged")
        XCTAssertEqual(model.displayed?.content, "v1")
    }

    func testASavedEditClearsAFailedOrStoppedNote() async throws {
        try store("v1", message: m1)
        let model = ArtifactPanelModel(db: dbQueue, writer: DatabaseArtifactWriter(db: dbQueue), conversationID: conversationID, key: "q3")
        model.applyStreaming([doc("v2 part", complete: false)])
        model.turnFinished(.failed)
        XCTAssertEqual(model.turnNote, .failedOver(kept: 1, next: 2))
        model.reload()
        XCTAssertEqual(model.turnNote, .failedOver(kept: 1, next: 2), "nothing newer: the note stays")
        model.beginEdit()
        model.editText = "v1 edited"
        await model.saveEdit()
        XCTAssertEqual(model.versions.last?.version, 2)
        XCTAssertNil(model.turnNote, "v2 now exists: the note would be stale")
    }

    func testASavedEditClearsAStoppedNote() async throws {
        try store("v1", message: m1)
        let model = ArtifactPanelModel(db: dbQueue, writer: DatabaseArtifactWriter(db: dbQueue), conversationID: conversationID, key: "q3")
        model.applyStreaming([doc("v2 part", complete: false)])
        try store("v2 part", message: m2)
        model.turnFinished(.stopped)
        XCTAssertEqual(model.turnNote, .stopped(version: 2))
        model.beginEdit()
        model.editText = "v2 edited"
        await model.saveEdit()
        XCTAssertEqual(model.versions.last?.version, 3)
        XCTAssertNil(model.turnNote, "v3 now exists: the stopped note would be stale")
    }

    func testAFailedFirstVersionNamesWhatWasNotSaved() {
        let model = ArtifactPanelModel(db: dbQueue, writer: DatabaseArtifactWriter(db: dbQueue), conversationID: conversationID, key: "q3")
        model.applyStreaming([doc("part", complete: false)])
        model.turnFinished(.failed)
        XCTAssertEqual(model.turnNote?.text, "The answer failed before Q3 was saved")
        XCTAssertNil(model.displayed)
    }

    func testFinishingAFirstVersionOrWithoutANewVersionNamesNothing() throws {
        let model = ArtifactPanelModel(db: dbQueue, writer: DatabaseArtifactWriter(db: dbQueue), conversationID: conversationID, key: "q3")
        model.applyStreaming([doc("partial", complete: false)])
        try store("v1", message: m1)
        model.turnFinished()
        XCTAssertNil(model.justUpdatedTo, "the placeholder turning into v1 needs no note")
        model.applyStreaming([doc("partial", complete: false)])
        model.turnFinished()
        XCTAssertNil(model.justUpdatedTo, "a turn that stored nothing new names nothing")
    }

    func testADraftOutlivesItsTurnWhenTheReplyChangesOrNoLongerWritesTheKey() {
        let model = ArtifactPanelModel(db: dbQueue, writer: DatabaseArtifactWriter(db: dbQueue), conversationID: conversationID, key: "q3")
        let writing = [doc("part", complete: false)]
        XCTAssertFalse(model.draftOutlivedItsTurn(pendingMessageID: nil, drafts: []), "no draft, nothing to end")
        model.applyStreaming(writing, messageID: 7)
        XCTAssertEqual(model.liveMessageID, 7)
        XCTAssertFalse(model.draftOutlivedItsTurn(pendingMessageID: 7, drafts: writing))
        XCTAssertTrue(model.draftOutlivedItsTurn(pendingMessageID: nil, drafts: []), "the reply finished")
        XCTAssertTrue(model.draftOutlivedItsTurn(pendingMessageID: 8, drafts: writing), "a new turn's reply")
        XCTAssertTrue(model.draftOutlivedItsTurn(pendingMessageID: 7, drafts: []), "the key is gone from the reply")
        model.turnFinished()
        XCTAssertNil(model.liveMessageID)
    }

    func testEscapeClosesCancelsAnUnchangedEditAndKeepsAChangedOne() throws {
        try store("v1", message: m1)
        let model = ArtifactPanelModel(db: dbQueue, writer: DatabaseArtifactWriter(db: dbQueue), conversationID: conversationID, key: "q3")
        XCTAssertEqual(model.escapeAction, .close)
        model.beginEdit()
        XCTAssertEqual(model.escapeAction, .cancelEdit, "nothing typed yet")
        model.editText = "v1 changed"
        XCTAssertEqual(model.escapeAction, .ignore, "typing is never lost to Esc")
    }

    // MARK: - The visible branch

    /// One question with two answers: v1 from the first, v2 from the second; the second is shown.
    private func storeTwoAnswers() async throws -> (first: Int64, second: Int64) {
        let (conversation, second) = (conversationID, m2)
        let first = try await dbQueue.write { [m1] db in
            try db.execute(sql: "UPDATE chat_messages SET role = 'user' WHERE id = ?", arguments: [m1])
            try db.execute(sql: "UPDATE chat_messages SET parent_id = ? WHERE id = ?", arguments: [m1, second])
            return try TestDatabase.insertChatMessage(db, conversationID: conversation, role: "assistant", text: "", parentID: m1)
        }
        try store("first answer", message: first)
        try store("second answer", message: second)
        try show(second)
        return (first, second)
    }

    private func show(_ leaf: Int64) throws {
        try dbQueue.write { try ChatTreeQueries.setActiveLeaf($0, conversationID: conversationID, messageID: leaf) }
    }

    private func makeModel(writer: DatabaseArtifactWriter? = nil) -> ArtifactPanelModel {
        ArtifactPanelModel(db: dbQueue, writer: writer ?? DatabaseArtifactWriter(db: dbQueue),
                           conversationID: conversationID, key: "q3")
    }

    /// The key was made in the first answer only; the second answer has none.
    private func storeInTheFirstAnswerOnly() async throws -> (first: Int64, second: Int64) {
        let (first, second) = try await storeTwoAnswers()
        _ = try await dbQueue.write { try $0.execute(sql: "DELETE FROM chat_artifacts WHERE message_id = ?", arguments: [second]) }
        try show(first)
        return (first, second)
    }

    func testVersionsFollowTheBranch() async throws {
        let (first, second) = try await storeTwoAnswers()
        let model = makeModel()
        XCTAssertEqual(model.versions.map(\.version), [2], "the other answer's version is not listed")
        XCTAssertEqual(model.displayed?.content, "second answer")
        model.beginEdit()
        model.editText = "typed by the owner"

        try show(first)
        model.reload()
        XCTAssertEqual(model.versions.map(\.version), [1])
        XCTAssertEqual(model.displayed?.content, "first answer")
        XCTAssertTrue(model.isEditing, "an open draft is kept")
        XCTAssertEqual(model.editText, "typed by the owner")

        await model.saveEdit()
        XCTAssertNil(model.errorMessage)
        XCTAssertFalse(model.isEditing)
        XCTAssertEqual(model.versions.map(\.version), [1, 3], "the save is on the branch the owner sees")
        XCTAssertEqual(model.displayed?.content, "typed by the owner")

        try show(second)
        model.reload()
        XCTAssertEqual(model.versions.map(\.version), [2], "and not on the other one")
    }

    /// The shown answer has no version of the key, so the save lands in the answer the edit began on: the panel says so.
    func testASaveInAnotherAnswerIsSaid() async throws {
        let (first, second) = try await storeInTheFirstAnswerOnly()
        let model = makeModel()
        model.beginEdit()
        model.editText = "typed by the owner"
        try show(second)
        model.reload()
        await model.saveEdit()
        XCTAssertFalse(model.isEditing)
        XCTAssertTrue(model.versions.isEmpty)
        XCTAssertEqual(model.savedElsewhere, 2)
        XCTAssertEqual(model.savedElsewhereText, "Your edit was saved as v2 in another answer")

        model.reload()
        model.applyStreaming([doc("partial", complete: false)])
        model.turnFinished(.failed)
        XCTAssertEqual(model.savedElsewhere, 2, "a reply written meanwhile does not take it away")

        try show(first)
        model.reload()
        XCTAssertEqual(model.displayed?.content, "typed by the owner")
        XCTAssertNil(model.savedElsewhere, "it is on screen now")
        try show(second)
        model.reload()
        XCTAssertNil(model.savedElsewhere, "the owner saw it: no reminder on every switch")
    }

    /// The shown answer has its own version, but the save landed on the one the edit began from: the engine keeps an
    /// edit of a local model's version there while a source stays on this Mac. The panel says so here too.
    func testASaveInAnotherAnswerIsSaidBesideTheShownVersion() async throws {
        let (first, second) = try await storeTwoAnswers()
        try show(first)
        let writer = DatabaseArtifactWriter(db: dbQueue)
        writer.afterWrite = { [self] in
            try await dbQueue.write { db in
                try db.execute(sql: "UPDATE chat_artifacts SET message_id = ? WHERE version = 3", arguments: [first])
            }
        }
        let model = makeModel(writer: writer)
        model.beginEdit()
        model.editText = "typed by the owner"
        try show(second)
        model.reload()
        await model.saveEdit()
        XCTAssertFalse(model.isEditing)
        XCTAssertEqual(model.versions.map(\.version), [2])
        XCTAssertEqual(model.displayed?.content, "second answer")
        XCTAssertEqual(model.savedElsewhereText, "Your edit was saved as v3 in another answer")
    }

    func testASaveOnTheShownAnswerSaysNothing() async throws {
        let (first, _) = try await storeTwoAnswers()
        let model = makeModel()
        model.beginEdit()
        model.editText = "typed"
        await model.saveEdit()
        XCTAssertNil(model.savedElsewhere)
        try show(first)
        model.reload()
        XCTAssertNil(model.savedElsewhere, "a save seen on screen is not announced after a switch")
    }

    /// The answer changes after the save landed and before the panel reads, while the owner has undone the edit: the
    /// next Save still has a change to write.
    func testTypingOnWhileTheSavedVersionIsHiddenRebasesOnIt() async throws {
        let (first, second) = try await storeInTheFirstAnswerOnly()
        let writer = DatabaseArtifactWriter(db: dbQueue)
        let model = makeModel(writer: writer)
        model.beginEdit()
        model.editText = "B"
        writer.afterWrite = { [self] in
            writer.afterWrite = nil
            model.editText = "first answer"
            try show(second)
        }
        await model.saveEdit()
        XCTAssertTrue(model.isEditing)
        XCTAssertEqual(model.savedElsewhere, 2)
        XCTAssertEqual(model.escapeAction, .ignore, "the text differs from what the last save stored")

        await model.saveEdit()
        XCTAssertFalse(model.isEditing)
        XCTAssertEqual(writer.calls, ["edit q3 v1", "edit q3 v2"])
        try show(first)
        model.reload()
        XCTAssertEqual(model.versions.map(\.content), ["first answer", "B", "first answer"])
    }

    /// The save landed but the panel could not read: no claim about another answer, then the truth once it can.
    func testASaveWhoseReadFailedClaimsNothing() async throws {
        try store("v1", message: m1)
        let writer = DatabaseArtifactWriter(db: dbQueue)
        let model = makeModel(writer: writer)
        model.beginEdit()
        model.editText = "typed"
        let queue: DatabaseQueue = dbQueue
        writer.afterWrite = {
            try await queue.write { try $0.execute(sql: "ALTER TABLE chat_artifacts RENAME TO parked") }
        }
        await model.saveEdit()
        XCTAssertNotNil(model.errorMessage)
        XCTAssertNil(model.savedElsewhere)
        try await dbQueue.write { try $0.execute(sql: "ALTER TABLE parked RENAME TO chat_artifacts") }
        model.reload()
        XCTAssertNil(model.errorMessage)
        XCTAssertNil(model.savedElsewhere)
        XCTAssertEqual(model.displayed?.content, "typed")
    }

    func testAChosenVersionOfAnotherAnswerGivesWayToTheVisibleOne() async throws {
        let (first, _) = try await storeTwoAnswers()
        let model = makeModel()
        model.selectedVersion = 2
        try show(first)
        model.reload()
        XCTAssertNil(model.selectedVersion)
        XCTAssertEqual(model.displayed?.content, "first answer")
    }

    /// An untouched draft stays untouched when another answer is shown under it: Save writes nothing.
    func testAnUntouchedDraftIsNotSavedOverAnotherAnswer() async throws {
        let (first, _) = try await storeTwoAnswers()
        let model = makeModel()
        model.beginEdit()
        try show(first)
        model.reload()
        XCTAssertEqual(model.escapeAction, .cancelEdit, "nothing was typed")
        await model.saveEdit()
        XCTAssertFalse(model.isEditing)
        XCTAssertEqual(model.versions.map(\.version), [1])
        XCTAssertEqual(model.displayed?.content, "first answer")
    }

    /// The number being written is the key's next one on any branch; what stays on screen is the visible version.
    func testTheNumberBeingWrittenCountsHiddenVersions() async throws {
        let (first, _) = try await storeTwoAnswers()
        try show(first)
        let model = makeModel()
        model.applyStreaming([doc("partial", complete: false)])
        XCTAssertEqual(model.writingOverVersion, 2, "the key's highest version, on any branch")
        XCTAssertEqual(model.writing?.previousVersion, 1)
        XCTAssertEqual(model.writing?.bannerText, "Writing v3… · 7 bytes")
        XCTAssertEqual(model.versionLabel, "v3 · writing")
        XCTAssertEqual(model.displayed?.content, "first answer")
        model.selectedVersion = 1
        XCTAssertEqual(model.writingElsewhereHint, "v3 is being written")
        model.selectedVersion = nil
        model.turnFinished(.failed)
        XCTAssertEqual(model.turnNote?.text, "The answer failed before v3 was saved — v1 is unchanged")

        model.applyStreaming([doc("partial", complete: false)])
        try store("third", message: first, edited: true)
        model.turnFinished()
        XCTAssertEqual(model.justUpdatedTo, 3)
    }

    /// Regenerate of the answer that made the key: nothing of it is on the new branch yet.
    func testAFirstVersionOnThisBranchIsAPlaceholderWithTheRealNumber() async throws {
        _ = try await storeTwoAnswers()
        let third = try await dbQueue.write { [conversationID, m1] in
            try TestDatabase.insertChatMessage($0, conversationID: conversationID, role: "assistant", text: "", parentID: m1)
        }
        try show(third)
        let model = makeModel()
        XCTAssertNil(model.displayed)
        model.applyStreaming([doc("partial", complete: false)])
        XCTAssertNil(model.writing?.previousVersion, "no version of this branch to keep on screen")
        XCTAssertEqual(model.versionLabel, "v3 · writing")
        XCTAssertEqual(model.displayed?.content, "partial")
        model.turnFinished(.failed)
        XCTAssertEqual(model.turnNote, .failedFirst(title: "Q3"), "another answer's version is not what stayed")

        model.applyStreaming([doc("partial", complete: false)])
        try store("third answer", message: third)
        model.turnFinished()
        XCTAssertEqual(model.versions.map(\.version), [3])
        XCTAssertNil(model.turnNote, "the placeholder turning into v3 needs no note")
    }

    func testANoteAboutAnotherAnswerGoesWithIt() async throws {
        let (first, second) = try await storeTwoAnswers()
        let model = makeModel()
        model.applyStreaming([doc("partial", complete: false)])
        try store("second, again", message: second, edited: true)
        model.turnFinished(.stopped)
        XCTAssertEqual(model.turnNote, .stopped(version: 3))
        try show(first)
        model.reload()
        XCTAssertNil(model.turnNote, "v3 is not on this branch")
    }

    // MARK: - The artifact changed under the open editor

    /// v1…v3 of the first answer's key by older messages, v4 by `m1`: the edit's base.
    private func storeFourVersions() throws {
        for content in ["one", "two", "three"] { try store(content, message: m1, edited: true) }
        try store("four", message: m1)
        XCTAssertEqual(try versionRows().map(\.version), [1, 2, 3, 4])
    }

    private func versionRows() throws -> [ChatArtifact] {
        try dbQueue.read { try ChatArtifactQueries.versions($0, conversationID: conversationID, key: "q3") }
    }

    func testSaveMineAfterNewVersion() async throws {
        try storeFourVersions()
        let writer = DatabaseArtifactWriter(db: dbQueue)
        let model = makeModel(writer: writer)
        model.beginEdit()
        model.editText = "four, mine"
        try store("five", message: m2)
        model.reload()
        XCTAssertEqual(model.editConflict, .newVersion(5))
        XCTAssertEqual(model.editConflict?.message, "v5 appeared while you were editing")
        XCTAssertEqual(model.editConflict?.version, 5)
        XCTAssertEqual(model.editText, "four, mine")
        await model.saveEdit()
        XCTAssertEqual(writer.calls, ["edit q3 v4"], "written over the version the edit began from")
        XCTAssertFalse(model.isEditing)
        XCTAssertNil(model.editConflict)
        XCTAssertEqual(try versionRows().map(\.content), ["one", "two", "three", "four", "five", "four, mine"], "both are kept")
        XCTAssertEqual(model.displayed?.content, "four, mine")
    }

    /// The owner kept the old text as it was: Save mine still writes it, as it says.
    func testSaveMineWritesAnUntouchedText() async throws {
        try storeFourVersions()
        let model = ArtifactPanelModel(db: dbQueue, writer: DatabaseArtifactWriter(db: dbQueue), conversationID: conversationID, key: "q3")
        model.beginEdit()
        try store("five", message: m2)
        model.reload()
        await model.saveEdit()
        XCTAssertFalse(model.isEditing)
        XCTAssertEqual(model.displayed?.content, "four")
        XCTAssertEqual(model.versions.last?.version, 6)
    }

    func testInPlaceChangeWhileEditingWarns() throws {
        try storeFourVersions()
        try store("five", message: m2)
        let model = makeModel()
        let base = try XCTUnwrap(model.versions.last)
        model.beginEdit()
        model.editText = "five, mine"
        try store("five, changed", message: m2)
        model.reload()
        XCTAssertEqual(model.versions.last?.id, base.id, "the same row, another text")
        XCTAssertEqual(model.editConflict, .changedInPlace(5))
        XCTAssertEqual(model.editConflict?.message, "v5 was changed while you were editing")
        XCTAssertEqual(model.editText, "five, mine")
    }

    /// Changed in place and then followed by a version: the line names the newest, which See opens.
    func testANewVersionAfterAnInPlaceChangeIsTheOneNamed() throws {
        try store("one", message: m1)
        let model = makeModel()
        model.beginEdit()
        try store("one, changed", message: m1)
        try store("two", message: m2)
        model.reload()
        XCTAssertEqual(model.editConflict, .newVersion(2))
    }

    func testSeeNewVersionKeepsDraft() throws {
        try storeFourVersions()
        let model = makeModel()
        model.beginEdit()
        let typed = "four, mine \u{00e9} e\u{0301}\r\n\t тест  \n"
        model.editText = typed
        try store("five", message: m2)
        model.reload()
        model.viewNewVersion()
        XCTAssertTrue(model.isViewingOverDraft)
        XCTAssertTrue(model.isEditing, "the edit is still open")
        XCTAssertEqual(model.displayed?.content, "five")
        XCTAssertEqual(model.versionLabel, "v5")
        XCTAssertTrue(model.canComment, "the comments work on the version shown")
        XCTAssertEqual(model.escapeAction, .ignore, "a stray key neither closes the panel nor drops the text")
        model.beginEdit()
        model.reload()
        XCTAssertEqual(Array(model.editText.utf8), Array(typed.utf8))
        model.backToEdit()
        XCTAssertFalse(model.isViewingOverDraft)
        XCTAssertTrue(model.isEditing)
        XCTAssertEqual(Array(model.editText.utf8), Array(typed.utf8), "byte for byte")
        XCTAssertEqual(model.editConflict, .newVersion(5), "the line stays until the owner decides")
        XCTAssertFalse(model.canComment)
    }

    func testCancelWhileViewingNewVersion() throws {
        try storeFourVersions()
        let model = makeModel()
        model.selectedVersion = 4
        model.beginEdit()
        model.editText = "four, mine"
        try store("five", message: m2)
        model.reload()
        model.viewNewVersion()
        model.cancelEdit()
        XCTAssertFalse(model.isEditing)
        XCTAssertFalse(model.isViewingOverDraft)
        XCTAssertNil(model.editConflict)
        XCTAssertEqual(model.editText, "")
        XCTAssertEqual(model.displayed?.content, "five", "the new version, not the edit's old base")
        XCTAssertEqual(model.escapeAction, .close)
    }

    func testNoWarningWithoutChange() throws {
        try storeFourVersions()
        let model = makeModel()
        model.beginEdit()
        model.editText = "mine"
        model.reload()
        XCTAssertNil(model.editConflict)
        model.viewNewVersion()
        XCTAssertFalse(model.isViewingOverDraft, "nothing new to see")
    }

    /// An edit begun on an older version does not warn about the newer ones the owner saw when they began.
    func testAnEditOfAnOlderVersionWarnsOnlyOfWhatCameLater() throws {
        try storeFourVersions()
        let model = makeModel()
        model.selectedVersion = 2
        model.beginEdit()
        model.reload()
        XCTAssertNil(model.editConflict)
        try store("five", message: m2)
        model.reload()
        XCTAssertEqual(model.editConflict, .newVersion(5))
        model.viewNewVersion()
        XCTAssertEqual(model.displayed?.content, "five", "not the chosen v2")
    }

    /// A version that changes again while the owner looks at it: the line and the view follow, the text stays.
    func testAnotherChangeWhileViewingKeepsTheDraft() throws {
        try storeFourVersions()
        let model = makeModel()
        model.beginEdit()
        model.editText = "mine"
        try store("five", message: m2)
        model.reload()
        model.viewNewVersion()
        model.applyStreaming([doc("six, half", complete: false)])
        XCTAssertEqual(model.displayed?.content, "five")
        try store("six", message: m2, edited: true)
        model.turnFinished()
        XCTAssertEqual(model.editConflict, .newVersion(6))
        XCTAssertEqual(model.displayed?.content, "six")
        XCTAssertTrue(model.isViewingOverDraft)
        model.backToEdit()
        XCTAssertEqual(model.editText, "mine")
    }

    /// The owner's own save never warns, also when they typed on while it was written; a version that landed first does
    /// not vanish, and one that lands later still warns.
    func testTheOwnersOwnSaveIsNoConflict() async throws {
        try store("one", message: m1)
        let writer = DatabaseArtifactWriter(db: dbQueue)
        let model = makeModel(writer: writer)
        model.beginEdit()
        model.editText = "mine"
        writer.beforeWrite = { model.editText = "mine, and more" }
        await model.saveEdit()
        XCTAssertTrue(model.isEditing)
        XCTAssertNil(model.editConflict)
        model.reload()
        XCTAssertNil(model.editConflict)
        XCTAssertEqual(model.editText, "mine, and more")
        try store("three", message: m2)
        model.reload()
        XCTAssertEqual(model.editConflict, .newVersion(3))
    }

    /// A failed save keeps the line and the text.
    func testAFailedSaveMineKeepsTheWarningAndTheText() async throws {
        try storeFourVersions()
        let writer = DatabaseArtifactWriter(db: dbQueue)
        let model = makeModel(writer: writer)
        model.beginEdit()
        model.editText = "mine"
        try store("five", message: m2)
        model.reload()
        try await dbQueue.write { try $0.execute(sql: "ALTER TABLE chat_artifacts RENAME TO gone") }
        await model.saveEdit()
        XCTAssertEqual(model.editText, "mine")
        XCTAssertTrue(model.isEditing)
        XCTAssertEqual(model.editConflict, .newVersion(5))
        XCTAssertNotNil(model.errorMessage)
    }

    /// Another answer shown meanwhile does not hold the base: nothing changed under the edit, and the warning of the
    /// first answer comes back with it.
    func testAnotherAnswerIsNoConflict() async throws {
        let (first, second) = try await storeTwoAnswers()
        let model = makeModel()
        model.beginEdit()
        model.editText = "mine"
        XCTAssertNil(model.editConflict)
        try show(first)
        model.reload()
        XCTAssertNil(model.editConflict, "v1 is older than the base, not a change of it")
        try show(second)
        model.reload()
        XCTAssertNil(model.editConflict)
        XCTAssertEqual(model.editText, "mine")
    }

    func testKeyToAutoOpen() {
        let writing = doc("x", complete: false)
        XCTAssertEqual(ArtifactPanelModel.keyToAutoOpen(drafts: [writing], currentKey: nil, dismissedKeys: []), "q3")
        XCTAssertNil(ArtifactPanelModel.keyToAutoOpen(drafts: [writing], currentKey: "q3", dismissedKeys: []))
        XCTAssertNil(ArtifactPanelModel.keyToAutoOpen(drafts: [writing], currentKey: nil, dismissedKeys: ["q3"]))
        XCTAssertNil(ArtifactPanelModel.keyToAutoOpen(drafts: [doc("x")], currentKey: nil, dismissedKeys: []))
    }
}
