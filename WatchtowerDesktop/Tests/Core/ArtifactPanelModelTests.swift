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

    private func store(_ content: String, message: Int64) throws {
        _ = try dbQueue.write {
            try ChatArtifactQueries.saveVersion($0, conversationID: conversationID, messageID: message, draft: doc(content), edited: false)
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
            title: "Q3", previousVersion: 1,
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
        XCTAssertEqual(failing.turnNote, .failedOver(kept: 1), "no silent revert to v1")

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
        XCTAssertEqual(model.turnNote, .failedOver(kept: 1))
        model.reload()
        XCTAssertEqual(model.turnNote, .failedOver(kept: 1), "nothing newer: the note stays")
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

    func testKeyToAutoOpen() {
        let writing = doc("x", complete: false)
        XCTAssertEqual(ArtifactPanelModel.keyToAutoOpen(drafts: [writing], currentKey: nil, dismissedKeys: []), "q3")
        XCTAssertNil(ArtifactPanelModel.keyToAutoOpen(drafts: [writing], currentKey: "q3", dismissedKeys: []))
        XCTAssertNil(ArtifactPanelModel.keyToAutoOpen(drafts: [writing], currentKey: nil, dismissedKeys: ["q3"]))
        XCTAssertNil(ArtifactPanelModel.keyToAutoOpen(drafts: [doc("x")], currentKey: nil, dismissedKeys: []))
    }
}
