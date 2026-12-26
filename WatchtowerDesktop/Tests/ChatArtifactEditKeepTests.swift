import ChatUI
import ChatWire
import GRDB
import WatchtowerChatText
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport
import XCTest

/// The owner's typed text in the artifact editor is never dropped without Cancel: every way out of the panel keeps it
/// for its chat and artifact, and opening that artifact again brings it back with its warning recomputed.
@MainActor
final class ChatArtifactEditKeepTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var client: RecordingChatClient!
    private var vm: ChatViewModel!
    private var chat: Int64 = 0
    private var other: Int64 = 0
    private var replies: [Int64] = []

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        client = RecordingChatClient()
        vm = ChatViewModel(client: client, dbPool: pool, provider: .claude)
        (chat, other, replies) = try pool.write { db in
            let chat = try TestDatabase.insertChatConversation(db)
            let other = try TestDatabase.insertChatConversation(db)
            return (chat, other, try (0..<2).map { _ in
                try TestDatabase.insertChatMessage(db, conversationID: chat, role: "assistant", text: "")
            })
        }
        try store("plan", "one", reply: 0)
        try store("mail", "dear", reply: 0)
        vm.select(conversationID: chat)
    }

    override func tearDown() {
        vm.conversation.stop()
        TestDatabase.cleanup(path: path)
    }

    private func store(_ key: String, _ content: String, reply: Int) throws {
        let draft = ArtifactDraft(key: key, kind: "document", title: key, meta: [:], content: content, isComplete: true)
        _ = try pool.write {
            try ChatArtifactQueries.saveVersion($0, conversationID: chat, messageID: replies[reply], draft: draft, edited: false)
        }
    }

    private func edit(_ text: String, of key: String = "plan") throws {
        vm.openArtifact(key: key)
        let panel = try XCTUnwrap(vm.artifactPanel)
        panel.beginEdit()
        panel.editText = text
    }

    /// One read of the feed, as the engine gives it: the turn's lease is there exactly while a reply runs.
    private func show(_ messages: [ChatFeed.Message]) {
        let running = messages.contains { $0.status == ChatMessageStatus.partial }
        let conversation = ChatFeed.Conversation(id: chat, title: "",
                                                 lease: running ? ChatFeed.Lease(owner: "hub", turnID: "t1") : nil)
        vm.conversation.store.apply(.snapshot(ChatFeed(conversation: conversation, messages: messages)))
        vm.feedChanged()
    }

    private func message(
        _ reply: Int, _ text: String = "On it", running: Bool = false, edits: [ChatFeed.EditedArtifact] = []
    ) -> ChatFeed.Message {
        ChatFeed.Message(id: replies[reply], role: "assistant", text: text,
                         status: running ? ChatMessageStatus.partial : ChatMessageStatus.complete, createdAt: .distantPast,
                         editedArtifacts: edits)
    }

    private func writing(_ key: String) -> ChatFeed.Message {
        message(1, ":::artifact key=\"\(key)\" kind=\"document\" title=\"New\"\nHalf", running: true)
    }

    private func edited(_ version: Int, passages: Int = 1) -> ChatFeed.EditedArtifact {
        ChatFeed.EditedArtifact(key: "plan", kind: "document", title: "plan", version: version, passages: passages)
    }

    /// Leaves an edit of the plan by `exit`, changes the plan meanwhile, opens it again: the text is back in the editor,
    /// warns of the change, and Save mine is written over the version it began from.
    private func assertKept(
        by exit: () throws -> Void, _ name: String, file: StaticString = #filePath, line: UInt = #line
    ) async throws {
        try edit("mine")
        try exit()
        XCTAssertFalse(vm.artifactPanel?.key == "plan", "\(name) left the panel", file: file, line: line)
        try store("plan", "two", reply: 1)
        if vm.conversationID != chat || vm.isOnLanding { vm.select(conversationID: chat) }
        vm.openArtifact(key: "plan")
        let panel = try XCTUnwrap(vm.artifactPanel, file: file, line: line)
        XCTAssertTrue(panel.showsEditor, name, file: file, line: line)
        XCTAssertEqual(panel.editText, "mine", name, file: file, line: line)
        XCTAssertEqual(panel.editConflict, .newVersion(2), name, file: file, line: line)
        await panel.saveEdit()
        let writes = client.ops.compactMap { op -> ChatArtifactRequest? in
            guard case .artifact(let request) = op else { return nil }
            return request
        }
        XCTAssertEqual(writes, [ChatArtifactRequest(op: .edit, conversationID: chat, key: "plan", version: 1, content: "mine")],
                       name, file: file, line: line)
    }

    // MARK: - The exits

    func testOpeningAnotherArtifactKeepsTheEdit() async throws {
        try await assertKept(by: { vm.openArtifact(key: "mail") }, "another artifact")
    }

    func testGoingBackToTheListKeepsTheEdit() async throws {
        try await assertKept(by: { vm.showArtifactsList() }, "the list")
        XCTAssertEqual(vm.inspectorMode, .artifacts)
    }

    func testTheHeaderButtonKeepsTheEdit() async throws {
        try await assertKept(by: { vm.toggleArtifactsList() }, "the button closed the panel")
    }

    func testClosingTheInspectorKeepsTheEdit() async throws {
        try await assertKept(by: { vm.closeInspector() }, "close the inspector")
    }

    func testDismissingTheInspectorColumnKeepsTheEdit() async throws {
        try await assertKept(by: { vm.inspectorColumnDismissed() }, "the column went away")
    }

    func testOpeningAProjectKeepsTheEdit() async throws {
        try await assertKept(by: { vm.openProject(3) }, "a project page")
    }

    func testSwitchingChatsKeepsTheEdit() async throws {
        try await assertKept(by: { vm.select(conversationID: other) }, "another chat")
    }

    func testTheLandingKeepsTheEdit() async throws {
        try await assertKept(by: { vm.showLanding() }, "the landing")
    }

    /// Archiving stops showing the chat and loses nothing in it.
    func testArchivingTheChatKeepsTheEdit() async throws {
        try await assertKept(by: { vm.forget(conversationID: chat) }, "archive")
    }

    func testEachArtifactKeepsItsOwnEdit() throws {
        try edit("my plan")
        try edit("my mail", of: "mail")
        vm.openArtifact(key: "plan")
        XCTAssertEqual(vm.artifactPanel?.editText, "my plan")
        vm.openArtifact(key: "mail")
        XCTAssertEqual(vm.artifactPanel?.editText, "my mail")
    }

    /// A draft parked behind "See v2" comes back as the open edit.
    func testADraftParkedBehindAVersionIsKept() throws {
        try edit("mine")
        try store("plan", "two", reply: 1)
        vm.artifactPanel?.reload()
        vm.artifactPanel?.viewNewVersion()
        vm.closeInspector()
        vm.openArtifact(key: "plan")
        XCTAssertEqual(vm.artifactPanel?.showsEditor, true)
        XCTAssertEqual(vm.artifactPanel?.editText, "mine")
        XCTAssertEqual(vm.artifactPanel?.editConflict, .newVersion(2))
    }

    /// Left while an answer wrote the plan: its half-written draft does not come back with the edit.
    func testAKeptEditComesBackWithoutAnOldRewrite() throws {
        try edit("mine")
        show([writing("plan")])
        XCTAssertNotNil(vm.artifactPanel?.liveDraft)
        vm.closeInspector()
        show([message(1)])
        vm.openArtifact(key: "plan")
        XCTAssertEqual(vm.artifactPanel?.editText, "mine")
        XCTAssertNil(vm.artifactPanel?.liveDraft)
    }

    // MARK: - What drops it

    func testCancelDropsTheEdit() throws {
        try edit("mine")
        vm.artifactPanel?.cancelEdit()
        vm.closeInspector()
        vm.openArtifact(key: "plan")
        XCTAssertEqual(vm.artifactPanel?.isEditing, false)
    }

    /// The save was still running when the owner left: it decides.
    func testASaveThatEndsAfterTheExitDecides() async throws {
        for refused in [false, true] {
            client.answer = { _ in refused ? .refused(code: "closed", message: "") : .applied(.id(2)) }
            try edit("mine")
            let panel = try XCTUnwrap(vm.artifactPanel)
            client.beforeAnswer = { [vm] _ in await MainActor.run { vm?.closeInspector() } }
            await panel.saveEdit()
            client.beforeAnswer = { _ in }
            XCTAssertNil(vm.artifactPanel)
            vm.openArtifact(key: "plan")
            XCTAssertEqual(vm.artifactPanel?.isEditing, refused)
            XCTAssertEqual(vm.artifactPanel?.editText, refused ? "mine" : "")
            vm.closeInspector()
        }
    }

    /// The owner left while the save ran and it failed: the chat says so, and the artifact opened again says why, also
    /// after the feed had the panel read its rows again.
    func testASaveThatFailsAfterTheExitIsTold() async throws {
        try await saveRefused { $0.closeInspector() }
        XCTAssertEqual(vm.errorMessage, Self.unsavedLine)
        vm.openArtifact(key: "plan")
        XCTAssertNil(vm.errorMessage, "the panel says it now")
        let panel = try XCTUnwrap(vm.artifactPanel)
        XCTAssertEqual(panel.editText, "mine")
        let told = try XCTUnwrap(panel.errorMessage)
        XCTAssertTrue(told.hasPrefix("Could not save the edit"), told)
        show([message(1)])
        XCTAssertEqual(panel.errorMessage, told, "until the next Save or Cancel")
        client.answer = { _ in .applied(.id(2)) }
        await panel.saveEdit()
        XCTAssertNil(panel.errorMessage)
        XCTAssertFalse(panel.isEditing)
        vm.closeInspector()
        XCTAssertNil(vm.errorMessage, "saved")
    }

    private static let unsavedLine = "Couldn't save your edit of “plan”. Open the artifact to try again."

    /// Another chat, or a page without the chat, is not told of it; the chat says it once it is back, until the edit ends.
    func testAFailedSaveOfAChatNotOnScreenIsToldWhenItIsBack() async throws {
        let exits: [@MainActor (ChatViewModel) -> Void] = [
            { [other] in $0.select(conversationID: other) }, { $0.showLanding() }, { $0.openProject(3) }
        ]
        for exit in exits {
            try await saveRefused(whileLeavingBy: exit)
            XCTAssertNil(vm.errorMessage)
            vm.select(conversationID: chat)
            // The panel comes back with its artifact and says why; behind another tab the chat says it.
            XCTAssertNil(vm.errorMessage)
            XCTAssertNotNil(vm.artifactPanel?.errorMessage)
            vm.showInspector(.sources)
            XCTAssertEqual(vm.errorMessage, Self.unsavedLine)
            vm.openArtifact(key: "plan")
            vm.artifactPanel?.cancelEdit()
            vm.artifactPanel?.reload()
            XCTAssertNil(vm.artifactPanel?.errorMessage, "gone with the edit")
            vm.closeInspector()
            XCTAssertNil(vm.errorMessage, "cancelled")
        }
    }

    /// The panel was closed when the owner left: the chat says it once it is back.
    func testAFailedSaveBehindAClosedPanelIsToldOnReturn() async throws {
        try await saveRefused { [other] in
            $0.closeInspector()
            $0.select(conversationID: other)
        }
        XCTAssertNil(vm.errorMessage)
        vm.select(conversationID: chat)
        XCTAssertNil(vm.inspectorMode)
        XCTAssertEqual(vm.errorMessage, Self.unsavedLine)
    }

    /// The inspector shows Sources over the panel: the panel lives on, and nobody sees its error.
    func testAFailedSaveBehindTheSourcesIsTold() async throws {
        try await saveRefused { $0.openSources(messageID: 1, sources: [ChatSource(kind: "web", title: "a", url: "https://example.com", ref: "")]) }
        XCTAssertEqual(vm.inspectorMode, .sources)
        XCTAssertEqual(vm.errorMessage, Self.unsavedLine)
        vm.openArtifact(key: "plan")
        XCTAssertNil(vm.errorMessage)
        XCTAssertNotNil(vm.artifactPanel?.errorMessage)
        vm.showInspector(.sources)
        XCTAssertEqual(vm.errorMessage, Self.unsavedLine)
        vm.artifactPanel?.cancelEdit()
        XCTAssertNil(vm.errorMessage)
    }

    /// The save was stored after all (its reply was lost): a read of the chat finds it, and the line goes.
    func testAFailedSaveFoundStoredIsNoLongerTold() async throws {
        try await saveRefused { $0.closeInspector() }
        XCTAssertNotNil(vm.errorMessage)
        try store("plan", "mine", reply: 1)
        show([message(1)])
        XCTAssertNil(vm.errorMessage)
        vm.openArtifact(key: "plan")
        XCTAssertEqual(vm.artifactPanel?.isEditing, false)
    }

    /// Left again with its retry stopped by a warning: the text is still not saved. The shell's own error stands beside it,
    /// and several such edits make one line.
    func testTheLineStaysWhileAnyFailedSaveIsLeft() async throws {
        try await saveRefused { $0.closeInspector() }
        try store("plan", "two", reply: 1)
        vm.openArtifact(key: "plan")
        try store("plan", "two, changed", reply: 1)
        client.answer = { _ in .applied(.id(3)) }
        await vm.artifactPanel?.saveEdit()
        XCTAssertEqual(vm.artifactPanel?.isEditing, true, "stopped")
        vm.closeInspector()
        XCTAssertEqual(vm.errorMessage, Self.unsavedLine)
        try await saveRefused(of: "mail") { $0.closeInspector() }
        XCTAssertEqual(vm.errorMessage?.components(separatedBy: "\n").count, 1)
        vm.errorMessage = "Other"
        XCTAssertEqual(vm.errorMessage?.components(separatedBy: "\n").count, 2)
        vm.errorMessage = nil
        for key in ["plan", "mail"] {
            XCTAssertNotNil(vm.errorMessage)
            vm.openArtifact(key: key)
            vm.artifactPanel?.cancelEdit()
            vm.closeInspector()
        }
        XCTAssertNil(vm.errorMessage)
    }

    /// Opened again before the save failed: the panel on screen says it, not the chat.
    func testAFailedSaveOfAReopenedPanelIsToldThere() async throws {
        try await saveRefused {
            $0.closeInspector()
            $0.openArtifact(key: "plan")
        }
        XCTAssertNil(vm.errorMessage)
        XCTAssertNotNil(vm.artifactPanel?.errorMessage)
    }

    private func saveRefused(
        of key: String = "plan", whileLeavingBy exit: @escaping @MainActor (ChatViewModel) -> Void
    ) async throws {
        client.answer = { _ in .refused(code: "closed", message: "") }
        try edit("mine", of: key)
        let panel = try XCTUnwrap(vm.artifactPanel)
        client.beforeAnswer = { [vm] _ in await MainActor.run { vm.map(exit) } }
        await panel.saveEdit()
        client.beforeAnswer = { _ in }
    }

    func testDeletingTheChatDropsTheEdit() async throws {
        for withUndo in [false, true] {
            try edit("mine")
            vm.showLanding()
            if withUndo {
                vm.list.delete(chat)
                await vm.list.commitPendingDelete()
            } else {
                _ = await vm.list.deleteNow(chat)
            }
            vm.select(conversationID: chat)
            vm.openArtifact(key: "plan")
            XCTAssertEqual(vm.artifactPanel?.isEditing, false, withUndo ? "the Undo window ended" : "at once")
        }
    }

    func testAnUndoneOrRefusedDeleteKeepsTheEdit() async throws {
        try edit("mine")
        vm.showLanding()
        vm.list.delete(chat)
        vm.list.undo()
        client.answer = { _ in .refused(code: "busy", message: "") }
        _ = await vm.list.deleteNow(chat)
        vm.select(conversationID: chat)
        vm.openArtifact(key: "plan")
        XCTAssertEqual(vm.artifactPanel?.editText, "mine")
    }

    // MARK: - Auto-open

    /// An answer that starts another artifact opens the panel by itself, but never over an open edit.
    func testAutoOpenNeverReplacesAnOpenEdit() throws {
        // The chat is read, no answer runs: what is opened now is no choice over the answer that comes.
        show([message(0)])
        try edit("mine")
        show([writing("notes")])
        XCTAssertEqual(vm.artifactPanel?.key, "plan")
        XCTAssertEqual(vm.artifactPanel?.editText, "mine")
        try store("plan", "two", reply: 1)
        vm.artifactPanel?.reload()
        vm.artifactPanel?.viewNewVersion()
        show([writing("notes")])
        XCTAssertEqual(vm.artifactPanel?.key, "plan", "a draft behind See v2 is an open edit")
        vm.artifactPanel?.cancelEdit()
        show([writing("notes")])
        XCTAssertEqual(vm.artifactPanel?.key, "notes", "as before with no edit")
    }

    // MARK: - Open on a card

    func testOpenOnAnEditCardShowsItsVersion() throws {
        try store("plan", "two", reply: 1)
        vm.openArtifact(key: "plan", version: 1)
        XCTAssertEqual(vm.artifactPanel?.displayed?.content, "one")
        let panel = vm.artifactPanel
        vm.openArtifact(key: "plan", version: 2)
        XCTAssertTrue(vm.artifactPanel === panel, "the open panel moves")
        XCTAssertEqual(vm.artifactPanel?.displayed?.content, "two")
        XCTAssertNil(vm.artifactPanel?.selectedVersion, "the latest is followed")
        vm.closeInspector()
        vm.openArtifact(key: "plan")
        XCTAssertNil(vm.artifactPanel?.selectedVersion, "an ordinary card follows the latest")
    }

    func testOpenOnAnEditCardOnlyBringsAnOpenEditForward() throws {
        try edit("mine")
        try store("plan", "two", reply: 1)
        vm.showInspector(.sources)
        vm.openArtifact(key: "plan", version: 2)
        XCTAssertEqual(vm.preferredInspectorMode, .artifacts)
        XCTAssertEqual(vm.artifactPanel?.showsEditor, true)
        vm.openArtifact(key: "mail")
        vm.openArtifact(key: "plan", version: 2)
        XCTAssertEqual(vm.artifactPanel?.showsEditor, true, "a kept edit too")
        XCTAssertEqual(vm.artifactPanel?.editText, "mine")
        XCTAssertEqual(vm.artifactPanel?.editConflict, .newVersion(2))
    }

    // MARK: - An edit of an earlier reply

    /// The owner approves an earlier reply's edit while a new reply runs: the warning does not wait for its end.
    func testALateEditOfAnEarlierReplyWarnsAtOnce() throws {
        show([message(0, edits: [edited(1)]), message(1, running: true)])
        try edit("mine")
        try store("plan", "one, changed", reply: 0)
        show([message(0, edits: [edited(1)]), message(1, "On it, more", running: true)])
        XCTAssertNil(vm.artifactPanel?.editConflict, "an update without an edit reads nothing")
        show([message(0, edits: [edited(1, passages: 2)]), message(1, "On it, more", running: true)])
        XCTAssertEqual(vm.artifactPanel?.editConflict, .changedInPlace(1))
        XCTAssertEqual(vm.artifactPanel?.editText, "mine")
    }
}
