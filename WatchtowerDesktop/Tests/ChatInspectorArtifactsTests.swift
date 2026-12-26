import ChatUI
import ChatWire
import GRDB
import SwiftUI
import ViewInspector
import WatchtowerChatText
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport
import XCTest

/// The right panel of the Chats tab around the list of a chat's artifacts: when it is open, what its Artifacts tab shows
/// in each chat, and what happens there on another branch or after a restart.
@MainActor
final class ChatInspectorArtifactsTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var suite = ""
    private var defaults: UserDefaults!
    private var client: RecordingChatClient!
    private var vm: ChatViewModel!
    private var chat: Int64 = 0
    private var other: Int64 = 0
    /// A question and its two answers: the branches.
    private var answers: [Int64] = []

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        suite = "ChatInspectorArtifactsTests.\(UUID().uuidString)"
        defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        (chat, other, answers) = try pool.write { db in
            let chat = try TestDatabase.insertChatConversation(db)
            let question = try TestDatabase.insertChatMessage(db, conversationID: chat, role: "user", text: "Plan?")
            let answers = try (0..<2).map { _ in
                try TestDatabase.insertChatMessage(db, conversationID: chat, role: "assistant", text: "", parentID: question)
            }
            return (chat, try TestDatabase.insertChatConversation(db), answers)
        }
        try choose(0)
        client = RecordingChatClient()
        vm = makeVM()
    }

    override func tearDown() {
        vm.conversation.stop()
        UserDefaults.standard.removePersistentDomain(forName: suite)
        TestDatabase.cleanup(path: path)
    }

    private func makeVM() -> ChatViewModel { ChatViewModel(client: client, dbPool: pool, provider: .claude, defaults: defaults) }

    private func store(_ key: String, _ content: String, answer: Int = 0, edited: Bool = false) throws {
        let draft = ArtifactDraft(key: key, kind: "document", title: key, meta: [:], content: content, isComplete: true)
        _ = try pool.write {
            try ChatArtifactQueries.saveVersion($0, conversationID: chat, messageID: answers[answer], draft: draft, edited: edited)
        }
    }

    private func choose(_ answer: Int) throws {
        try pool.write {
            try $0.execute(sql: "UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?", arguments: [answers[answer], chat])
        }
    }

    private func feed(_ answer: Int, _ text: String = "Done", running: Bool = false, status: String = ChatMessageStatus.complete) {
        let message = ChatFeed.Message(id: answers[answer], role: "assistant", text: text,
                                       status: running ? ChatMessageStatus.partial : status, createdAt: .distantPast)
        let conversation = ChatFeed.Conversation(id: chat, title: "", lease: running ? ChatFeed.Lease(owner: "hub", turnID: "t1") : nil)
        vm.conversation.store.apply(.snapshot(ChatFeed(conversation: conversation, messages: [message])))
        vm.feedChanged()
    }

    /// The owner goes to another answer by ‹ ›.
    private func switchBranch(to answer: Int) throws {
        try choose(answer)
        feed(answer)
    }

    private func listed(_ keys: [String]) async {
        await eventually("the list shows \(keys)") { self.vm.artifactList.rows?.map(\.key).sorted() == keys }
    }

    // MARK: - Open and closed

    /// The header button: the list, then closed; from another tab it comes back to the list; Open in the feed goes to
    /// the artifact.
    func testTheHeaderButtonOpensTheListAndClosesIt() async throws {
        try store("plan", "one")
        XCTAssertNil(vm.inspectorMode)
        vm.select(conversationID: chat)
        XCTAssertNil(vm.inspectorMode, "closed until it is opened")
        await listed(["plan"])
        vm.toggleArtifactsList()
        XCTAssertEqual(vm.inspectorMode, .artifacts)
        XCTAssertNil(vm.artifactPanel)
        XCTAssertEqual(vm.artifactsPlace, .list)
        vm.toggleArtifactsList()
        XCTAssertNil(vm.inspectorMode)

        vm.openArtifact(key: "plan")
        XCTAssertEqual(vm.artifactPanel?.key, "plan")
        XCTAssertEqual(vm.artifactsPlace, .artifact(key: "plan"))
        vm.showInspector(.sources)
        XCTAssertEqual(vm.inspectorMode, .sources)
        XCTAssertNil(vm.sourcesPanel, "nothing chosen is no reason to close")
        vm.showInspector(.artifacts)
        XCTAssertEqual(vm.artifactPanel?.key, "plan", "the tab is as it was left")
        vm.showInspector(.sources)
        vm.toggleArtifactsList()
        XCTAssertEqual(vm.inspectorMode, .artifacts)
        XCTAssertEqual(vm.artifactsPlace, .list)
        XCTAssertNil(vm.artifactPanel)
    }

    /// The panel stays open from chat to chat and after a restart, in this workspace only; the landing has none.
    func testTheOpenPanelComesBackAfterARestart() async throws {
        try store("plan", "one")
        vm.select(conversationID: chat)
        vm.openArtifact(key: "plan")
        vm.select(conversationID: other)
        XCTAssertEqual(vm.inspectorMode, .artifacts)
        vm.showLanding()
        XCTAssertNil(vm.inspectorMode)
        XCTAssertFalse(vm.showsInspectorColumn)
        vm.inspectorColumnDismissed()
        vm.conversation.stop()

        vm = makeVM()
        XCTAssertNil(vm.inspectorMode)
        vm.select(conversationID: chat)
        XCTAssertEqual(vm.inspectorMode, .artifacts)
        XCTAssertEqual(vm.artifactsPlace, .list, "the place is of one run")
        await listed(["plan"])
        vm.inspectorColumnDismissed()
        XCTAssertNil(vm.inspectorMode)
        vm.conversation.stop()

        vm = makeVM()
        vm.select(conversationID: chat)
        XCTAssertNil(vm.inspectorMode)
        let (elsewhere, elsewherePath) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: elsewherePath) }
        vm.openArtifact(key: "plan")
        XCTAssertFalse(ChatViewModel(client: client, dbPool: elsewhere, provider: .claude, defaults: defaults).isInspectorOpen)
    }

    // MARK: - The place in each chat

    func testThePlaceIsRememberedPerChat() async throws {
        try store("plan", "one")
        vm.select(conversationID: chat)
        vm.openArtifact(key: "plan")
        vm.select(conversationID: other)
        XCTAssertNil(vm.artifactPanel)
        XCTAssertEqual(vm.artifactsPlace, .list)
        vm.select(conversationID: chat)
        XCTAssertEqual(vm.artifactPanel?.key, "plan")
        vm.showArtifactsList()
        XCTAssertEqual(vm.inspectorMode, .artifacts)
        vm.select(conversationID: other)
        vm.select(conversationID: chat)
        XCTAssertNil(vm.artifactPanel)
        XCTAssertEqual(vm.artifactsPlace, .list)
    }

    /// Another answer with the artifact open: its version there, else the list; the edit left open waits for its branch.
    func testTheOpenArtifactFollowsTheBranch() throws {
        try store("plan", "first")
        try store("both", "first")
        try store("both", "second", answer: 1)
        vm.select(conversationID: chat)
        vm.openArtifact(key: "both")
        XCTAssertEqual(vm.artifactPanel?.displayed?.content, "first")
        try switchBranch(to: 1)
        XCTAssertEqual(vm.artifactPanel?.displayed?.content, "second")
        try switchBranch(to: 0)
        vm.openArtifact(key: "plan")
        vm.artifactPanel?.beginEdit()
        vm.artifactPanel?.editText = "mine"
        try switchBranch(to: 1)
        XCTAssertNil(vm.artifactPanel)
        XCTAssertEqual(vm.artifactsPlace, .list)
        XCTAssertEqual(vm.inspectorMode, .artifacts)
        try switchBranch(to: 0)
        vm.openArtifact(key: "plan")
        XCTAssertEqual(vm.artifactPanel?.showsEditor, true)
        XCTAssertEqual(vm.artifactPanel?.editText, "mine")
    }

    /// The branch changed elsewhere while another chat was on screen.
    func testAnArtifactNotOnTheBranchAnyMoreGivesWayOnReturn() throws {
        try store("plan", "first")
        vm.select(conversationID: chat)
        vm.openArtifact(key: "plan")
        vm.select(conversationID: other)
        try choose(1)
        vm.select(conversationID: chat)
        XCTAssertNil(vm.artifactPanel)
        XCTAssertEqual(vm.artifactsPlace, .list)
    }

    /// The panel was closed while the branch changed: the tab opened again has the list, not an artifact of another answer.
    func testAnArtifactNotOnTheBranchGivesWayWhenItsTabOpensAgain() throws {
        try store("plan", "first")
        vm.select(conversationID: chat)
        vm.openArtifact(key: "plan")
        vm.closeInspector()
        try switchBranch(to: 1)
        vm.showInspector(.sources)
        vm.showInspector(.artifacts)
        XCTAssertNil(vm.artifactPanel)
        XCTAssertEqual(vm.artifactsPlace, .list)
    }

    /// A read that failed says nothing about the branch: its error stays on screen, on return and at the next update.
    func testAFailedReadIsNotAnotherBranch() async throws {
        try store("plan", "first")
        vm.select(conversationID: chat)
        vm.openArtifact(key: "plan")
        vm.select(conversationID: other)
        try await pool.write { try $0.execute(sql: "ALTER TABLE chat_artifacts RENAME TO chat_artifacts_away") }
        vm.select(conversationID: chat)
        XCTAssertEqual(vm.artifactPanel?.key, "plan")
        feed(0)
        XCTAssertEqual(vm.artifactPanel?.key, "plan")
        XCTAssertNotNil(vm.artifactPanel?.errorMessage)
        try await pool.write { try $0.execute(sql: "ALTER TABLE chat_artifacts_away RENAME TO chat_artifacts") }
        feed(0, "Done.")
        XCTAssertEqual(vm.artifactPanel?.displayed?.content, "first")
    }

    /// An artifact whose first answer failed while another chat was on screen is stored nowhere: the list again.
    func testAnArtifactStoredNowhereGivesWayOnReturn() throws {
        vm.select(conversationID: chat)
        feed(0, Self.writing("plan"), running: true)
        XCTAssertEqual(vm.artifactPanel?.key, "plan")
        vm.select(conversationID: other)
        vm.select(conversationID: chat)
        feed(0, Self.writing("plan") + " and more", running: true)
        XCTAssertEqual(vm.artifactPanel?.key, "plan", "its first draft is still being written")
        vm.select(conversationID: other)
        vm.select(conversationID: chat)
        feed(0, "No luck")
        XCTAssertNil(vm.artifactPanel)
        XCTAssertEqual(vm.artifactsPlace, .list)
    }

    /// The first writing of an artifact failed. The note is that answer's: another one, which has no such artifact, has the
    /// list, and there the note is over, as every note is.
    func testAFailedFirstWritingStaysWithItsAnswer() async throws {
        client.answer = { [pool, chat] op in
            guard case .branchSelect(let id) = op else { return nil }
            try? pool?.write {
                try $0.execute(sql: "UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?", arguments: [id, chat])
            }
            return nil
        }
        vm.select(conversationID: chat)
        feed(0, Self.writing("plan"), running: true)
        feed(0, Self.writing("plan"), status: ChatMessageStatus.error)
        XCTAssertEqual(vm.artifactPanel?.turnNote, .failedFirst(title: "plan"))
        feed(0, Self.writing("plan") + " ", status: ChatMessageStatus.error)
        XCTAssertEqual(vm.artifactPanel?.turnNote, .failedFirst(title: "plan"), "it stays on its own answer")

        await vm.conversation.selectBranch(answers[1])
        feed(1)
        XCTAssertNil(vm.artifactPanel)
        XCTAssertEqual(vm.artifactsPlace, .list)
        await vm.conversation.selectBranch(answers[0])
        feed(0, Self.writing("plan"), status: ChatMessageStatus.error)
        XCTAssertNil(vm.artifactPanel)
    }

    /// ‹ › pressed while the answer still writes: how it ends is not told on the other one, which has the list.
    func testAnAnswerLeftWhileItWritesSaysNothingOnAnother() throws {
        vm.select(conversationID: chat)
        feed(0, Self.writing("plan"), running: true)
        XCTAssertNotNil(vm.artifactPanel?.liveDraft)
        try switchBranch(to: 1)
        feed(1)
        XCTAssertNil(vm.artifactPanel)
        XCTAssertEqual(vm.artifactsPlace, .list)
    }

    /// The same over a version both answers have: the version stays, the other answer's failure does not.
    func testAFailureOverASharedVersionStaysWithItsAnswer() throws {
        let draft = ArtifactDraft(key: "plan", kind: "document", title: "plan", meta: [:], content: "shared", isComplete: true)
        try pool.write { [chat, answers] db in
            let question = try XCTUnwrap(Int64.fetchOne(db, sql: "SELECT parent_id FROM chat_messages WHERE id = ?", arguments: [answers[0]]))
            _ = try ChatArtifactQueries.saveVersion(db, conversationID: chat, messageID: question, draft: draft, edited: false)
        }
        vm.select(conversationID: chat)
        feed(0, Self.writing("plan"), running: true)
        feed(0, Self.writing("plan"), status: ChatMessageStatus.error)
        XCTAssertEqual(vm.artifactPanel?.turnNote, .failedOver(kept: 1, next: 2))
        try switchBranch(to: 1)
        XCTAssertNil(vm.artifactPanel?.turnNote)
        XCTAssertEqual(vm.artifactPanel?.displayed?.content, "shared")
    }

    /// ‹ › pressed while the save runs: the panel waits for its end, then says where it went, or leaves with the edit kept.
    func testASwitchDuringASaveWaitsForItsEnd() async throws {
        try store("plan", "first")
        vm.select(conversationID: chat)
        for refused in [false, true] {
            try switchBranch(to: 0)
            vm.openArtifact(key: "plan")
            let panel = try XCTUnwrap(vm.artifactPanel)
            panel.beginEdit()
            panel.editText = "mine \(refused)"
            let version = refused ? 3 : 2
            client.answer = { [pool, chat, answers] _ in
                if refused { return .refused(code: "closed", message: "") }
                let draft = ArtifactDraft(key: "plan", kind: "document", title: "plan", meta: [:], content: "mine false", isComplete: true)
                _ = try? pool?.write {
                    try ChatArtifactQueries.saveVersion($0, conversationID: chat, messageID: answers[0], draft: draft, edited: true)
                }
                return .applied(.id(Int64(version)))
            }
            client.beforeAnswer = { [weak self] _ in
                await MainActor.run {
                    try? self?.switchBranch(to: 1)
                    XCTAssertEqual(self?.vm.artifactPanel?.key, "plan", "still saving")
                }
            }
            await panel.saveEdit()
            client.beforeAnswer = { _ in }
            if refused {
                XCTAssertNil(vm.artifactPanel)
                XCTAssertEqual(vm.artifactsPlace, .list)
            } else {
                XCTAssertEqual(vm.artifactPanel?.savedElsewhereText, "Your edit was saved as v2 in another answer")
            }
        }
        await listed([])
        XCTAssertEqual(vm.errorMessage, "Couldn't save your edit of “plan”. It is kept with the other answer. Use ‹ › to go back to it.")
        try switchBranch(to: 0)
        await listed(["plan"])
        XCTAssertEqual(vm.errorMessage, Self.unsavedLine)
    }

    // MARK: - An edit kept with another answer

    private func assertListSays(_ line: String?, _ name: String) async {
        await eventually("\(name): \(line ?? "no line")") {
            let view = ChatInspectorContent(chatVM: self.vm)
            let row = try? view.inspect().find(viewWithAccessibilityIdentifier: "chat.artifactList.keptEdit")
            return (try? row?.find(ViewType.Text.self).string()) == line
        }
    }

    private static let keptLine = "Your edit of “plan” is kept with the other answer. Use ‹ › to go back to it."

    /// The editor gave way to the list: the list says where the text is, until its artifact is back or the edit is over.
    func testTheListTellsOfAnEditKeptWithAnotherAnswer() async throws {
        try store("plan", "first")
        try store("mail", "dear")
        vm.select(conversationID: chat)
        vm.openArtifact(key: "plan")
        vm.artifactPanel?.beginEdit()
        vm.artifactPanel?.editText = "mine"
        try choose(1)
        feed(1, "Thinking", running: true)
        feed(1)
        XCTAssertNil(vm.artifactPanel)
        await assertListSays(Self.keptLine, "another answer")
        vm.select(conversationID: other)
        await assertListSays(nil, "another chat")
        vm.select(conversationID: chat)
        await assertListSays(Self.keptLine, "back")
        try switchBranch(to: 0)
        await assertListSays(nil, "its own answer")

        vm.openArtifact(key: "mail")
        vm.artifactPanel?.beginEdit()
        vm.artifactPanel?.editText = "my mail"
        try switchBranch(to: 1)
        await assertListSays("Your edits of “mail” and 1 more artifact are kept with other answers. Use ‹ › to go back to them.", "two edits")
        try switchBranch(to: 0)
        await listed(["mail", "plan"])
        vm.openArtifact(key: "mail")
        vm.artifactPanel?.cancelEdit()
        try switchBranch(to: 1)
        await assertListSays(Self.keptLine, "one discarded")
    }

    /// The line names the artifact as the owner knows it, also when this answer has no version to take the title from.
    func testTheKeptEditIsNamedByItsTitle() async throws {
        let draft = ArtifactDraft(key: "plan", kind: "document", title: "Launch plan", meta: [:], content: "one", isComplete: true)
        _ = try await pool.write { [chat, answers] in
            try ChatArtifactQueries.saveVersion($0, conversationID: chat, messageID: answers[0], draft: draft, edited: false)
        }
        vm.select(conversationID: chat)
        vm.openArtifact(key: "plan")
        vm.artifactPanel?.beginEdit()
        vm.artifactPanel?.editText = "mine"
        try switchBranch(to: 1)
        await assertListSays("Your edit of “Launch plan” is kept with the other answer. Use ‹ › to go back to it.", "title")
    }

    /// A new answer on another branch while an edit is open: the editor stays until that answer is over.
    func testARunningAnswerTakesNoEditAway() throws {
        try store("plan", "first")
        vm.select(conversationID: chat)
        vm.openArtifact(key: "plan")
        vm.artifactPanel?.beginEdit()
        vm.artifactPanel?.editText = "mine"
        try choose(1)
        feed(1, "Thinking", running: true)
        XCTAssertEqual(vm.artifactPanel?.editText, "mine")
        feed(1)
        XCTAssertNil(vm.artifactPanel)
    }

    /// "‹ All" while the artifact is being written: the rest of the answer does not bring it back.
    func testTheListStaysWhileTheArtifactIsWritten() throws {
        vm.select(conversationID: chat)
        let open = Self.writing("plan")
        feed(0, open, running: true)
        XCTAssertEqual(vm.inspectorMode, .artifacts, "an artifact being written opens the panel")
        XCTAssertEqual(vm.artifactPanel?.key, "plan")
        vm.showArtifactsList()
        feed(0, open + " and more", running: true)
        XCTAssertNil(vm.artifactPanel)
        XCTAssertEqual(vm.inspectorMode, .artifacts)
    }

    private static func writing(_ key: String) -> String { ":::artifact key=\"\(key)\" kind=\"document\" title=\"\(key)\"\nHalf" }

    /// An answer writes the plan while the owner is in an edit of another artifact: "‹ All" and Close turn down the plan too,
    /// also after another chat; the next answer opens what it writes.
    func testLeavingAnotherArtifactTurnsDownTheOneBeingWritten() throws {
        let exits: [(String, @MainActor (ChatViewModel) -> Void, ChatInspectorMode?)] = [
            ("the list", { $0.showArtifactsList() }, .artifacts), ("closed", { $0.closeInspector() }, nil)
        ]
        try store("both", "first")
        vm.select(conversationID: chat)
        for (name, exit, mode) in exits {
            vm.openArtifact(key: "both")
            vm.artifactPanel?.beginEdit()
            vm.artifactPanel?.editText = "mine"
            feed(0, Self.writing("plan"), running: true)
            XCTAssertEqual(vm.artifactPanel?.key, "both", name)
            exit(vm)
            feed(0, Self.writing("plan") + " and more", running: true)
            XCTAssertNil(vm.artifactPanel, name)
            XCTAssertEqual(vm.inspectorMode, mode, name)
            vm.select(conversationID: other)
            vm.select(conversationID: chat)
            feed(0, Self.writing("plan") + " and still more", running: true)
            XCTAssertNil(vm.artifactPanel, "\(name), back from another chat")
            XCTAssertEqual(vm.inspectorMode, mode, name)
            feed(1, Self.writing("plan"), running: true)
            XCTAssertEqual(vm.artifactPanel?.key, "plan", "\(name): another answer")
            feed(1)
            vm.showArtifactsList()
        }
    }

    // MARK: - The owner's choice while an answer runs

    private static func written(_ key: String) -> String { writing(key) + "\n:::\n" }

    /// The owner opened another artifact, from the list before the block starts or from a card over the one being written:
    /// the answer does not take its place. Opening the one being written follows the answer again; another answer does too.
    func testWhatTheOwnerOpensStaysForTheAnswer() throws {
        try store("both", "first")
        try store("both", "second", edited: true)
        vm.select(conversationID: chat)
        feed(0, "Thinking", running: true)
        vm.openArtifact(key: "both")
        feed(0, Self.writing("plan"), running: true)
        XCTAssertEqual(vm.artifactPanel?.key, "both", "opened before the block")
        vm.openArtifact(key: "plan")
        feed(0, Self.writing("plan") + " and more", running: true)
        XCTAssertEqual(vm.artifactPanel?.key, "plan")
        vm.openArtifact(key: "both", version: 1)
        feed(0, Self.writing("plan") + " and still more", running: true)
        XCTAssertEqual(vm.artifactPanel?.key, "both", "opened over the one being written")
        XCTAssertEqual(vm.artifactPanel?.displayed?.content, "first")

        vm.openArtifact(key: "plan")
        feed(0, Self.written("plan") + Self.writing("notes"), running: true)
        XCTAssertEqual(vm.artifactPanel?.key, "notes", "the answer is followed again")
        vm.openArtifact(key: "both")
        feed(1, Self.writing("plan"), running: true)
        XCTAssertEqual(vm.artifactPanel?.key, "plan", "another answer")
    }

    /// The same before the answer has a message at all, and when the owner leaves the chat and comes back meanwhile.
    func testAChoiceMadeBeforeTheReplyIsThereHolds() throws {
        try store("both", "first")
        vm.select(conversationID: chat)
        let lease = ChatFeed.Lease(owner: "hub", turnID: "t1")
        let question = ChatFeed.Message(id: 900, role: "user", text: "Go", status: ChatMessageStatus.complete, createdAt: .distantPast)
        vm.conversation.store.apply(.snapshot(ChatFeed(conversation: .init(id: chat, title: "", lease: lease), messages: [question])))
        vm.feedChanged()
        vm.openArtifact(key: "both")
        vm.select(conversationID: other)
        vm.select(conversationID: chat)
        feed(0, Self.writing("plan"), running: true)
        XCTAssertEqual(vm.artifactPanel?.key, "both")
        feed(0)
        feed(1, Self.writing("plan"), running: true)
        XCTAssertEqual(vm.artifactPanel?.key, "plan", "the next answer")
    }

    /// "‹ All" in a chat whose messages are not read yet: the answer that turns out to run there opens nothing.
    func testAChoiceMadeBeforeTheFirstReadHolds() throws {
        try store("plan", "first")
        vm.select(conversationID: chat)
        vm.openArtifact(key: "plan")
        vm.showArtifactsList()
        feed(0, Self.writing("plan"), running: true)
        XCTAssertNil(vm.artifactPanel)
        feed(0)
        vm.select(conversationID: other)
        vm.select(conversationID: chat)
        vm.openArtifact(key: "plan")
        vm.showArtifactsList()
        feed(0)
        feed(1, Self.writing("plan"), running: true)
        XCTAssertEqual(vm.artifactPanel?.key, "plan", "nothing ran then")
    }

    /// Another artifact, or another chat, takes the place of the changes being computed.
    func testLeavingAnArtifactCancelsItsComparison() async throws {
        for key in ["both", "notes"] {
            try store(key, "first")
            try store(key, "second", edited: true)
        }
        let exits: [(ChatViewModel) -> Void] = [{ $0.openArtifact(key: "notes") }, { [other] in $0.select(conversationID: other) }]
        for exit in exits {
            vm.select(conversationID: chat)
            vm.openArtifact(key: "both")
            vm.artifactPanel?.showsChanges = true
            let running = try XCTUnwrap(vm.artifactPanel?.changesTask)
            exit(vm)
            XCTAssertTrue(running.isCancelled)
            await running.value
            XCTAssertNil(vm.artifactPanel?.changes)
        }
        vm.select(conversationID: chat)
        vm.openArtifact(key: "both")
        XCTAssertEqual(vm.artifactPanel?.isShowingChanges, false, "back: the text first")
    }

    /// Regenerate and a message from the phone go past the composer: what was closed before them is not turned down.
    func testClosedWhileNothingRunsIsNotTurnedDown() throws {
        try store("plan", "first")
        for close in [{ $0.closeInspector() }, { $0.showArtifactsList() }] as [@MainActor (ChatViewModel) -> Void] {
            vm.select(conversationID: chat)
            feed(0)
            vm.openArtifact(key: "plan")
            close(vm)
            feed(1, Self.writing("plan"), running: true)
            XCTAssertEqual(vm.artifactPanel?.key, "plan")
            XCTAssertEqual(vm.inspectorMode, .artifacts)
            vm.select(conversationID: other)
        }
    }

    /// What one answer was turned down for does not come along with a later "‹ All".
    func testATurnedDownAnswerLeavesNothingToTheNext() throws {
        try store("notes", "first")
        vm.select(conversationID: chat)
        feed(0, Self.written("notes") + Self.writing("plan"), running: true)
        vm.openArtifact(key: "notes")
        vm.showArtifactsList()
        feed(0)
        vm.openArtifact(key: "notes")
        vm.showArtifactsList()
        feed(1, Self.writing("plan"), running: true)
        XCTAssertEqual(vm.artifactPanel?.key, "plan")
    }

    /// The list's rows are another answer's until they are read for this one: the lines name the edit and no way to it.
    func testAnEditIsNotPlacedByTheRowsOfAnotherAnswer() async throws {
        try store("plan", "first")
        vm.select(conversationID: chat)
        feed(0)
        await listed(["plan"])
        vm.openArtifact(key: "plan")
        let panel = try XCTUnwrap(vm.artifactPanel)
        panel.beginEdit()
        panel.editText = "mine"
        client.answer = { _ in .refused(code: "closed", message: "") }
        client.beforeAnswer = { [vm] _ in await MainActor.run { vm?.showArtifactsList() } }
        await panel.saveEdit()
        feed(0, "Done.")
        XCTAssertEqual(vm.errorMessage, Self.unsavedLine)
        XCTAssertNil(vm.keptEditLine)

        func assertPlaced(_ kept: String?, _ unsaved: String, _ name: String, line: UInt = #line) {
            XCTAssertEqual(vm.keptEditLine, kept, name, line: line)
            XCTAssertEqual(vm.errorMessage, unsaved, name, line: line)
        }
        let (unplaced, unsaved) = ("Your edit of “plan” is kept.", "Couldn't save your edit of “plan”. It is kept.")
        try switchBranch(to: 1)
        assertPlaced(unplaced, unsaved, "not read yet")
        await listed([])
        assertPlaced(Self.keptLine, "Couldn't save your edit of “plan”. It is kept with the other answer. Use ‹ › to go back to it.", "read")

        try await pool.write { try $0.execute(sql: "ALTER TABLE chat_artifacts RENAME TO chat_artifacts_away") }
        try switchBranch(to: 0)
        await eventually("the read failed") { self.vm.artifactList.failure != nil }
        assertPlaced(unplaced, unsaved, "the read failed")
        try await pool.write { try $0.execute(sql: "ALTER TABLE chat_artifacts_away RENAME TO chat_artifacts") }
        vm.readArtifactList()
        await listed(["plan"])
        assertPlaced(nil, Self.unsavedLine, "read again")
    }

    /// The chat stands on a message that is gone: the feed shows all of them, and the edit is placed as before.
    func testAnEditIsPlacedWhereTheLeafIsGone() async throws {
        try store("plan", "first")
        try await pool.write { [chat] in
            try $0.execute(sql: "UPDATE chat_conversations SET active_leaf_message_id = 999 WHERE id = ?", arguments: [chat])
        }
        vm.select(conversationID: chat)
        feed(0)
        await listed(["plan"])
        vm.openArtifact(key: "plan")
        let panel = try XCTUnwrap(vm.artifactPanel)
        panel.beginEdit()
        panel.editText = "mine"
        client.answer = { _ in .refused(code: "closed", message: "") }
        client.beforeAnswer = { [vm] _ in await MainActor.run { vm?.showArtifactsList() } }
        await panel.saveEdit()
        XCTAssertEqual(vm.errorMessage, Self.unsavedLine)
    }

    // MARK: - The list's reads

    /// The landing's first send makes the chat, and its answer comes before the send is over: the list is read once the
    /// chat is on screen, so the opened artifact's "‹ All" has its number.
    func testTheListOfANewChatIsReadWhenItsAnswerCameFirst() async throws {
        try store("notes", "one")
        client.answer = { [chat] op in
            switch op {
            case .new: .applied(.conversation(id: chat))
            case .turn: .applied(.turn(ChatTurnStarted(userMessageID: 1, assistantMessageID: 2, turnID: "t1")))
            default: nil
            }
        }
        client.beforeAnswer = { [weak self] op in
            guard case .turn = op else { return }
            await MainActor.run { self?.feed(0, Self.writing("plan"), running: true) }
        }
        vm.composer.draft = "Plan?"
        await vm.sendDraft()
        XCTAssertFalse(vm.isOnLanding)
        XCTAssertEqual(vm.artifactPanel?.key, "plan", "opened by the answer")
        await listed(["notes"])
        XCTAssertEqual(ArtifactListPresentation.backTitle(vm.artifactList.count), "All 1")
    }

    /// The list follows the answer, the branch, the owner's own save (the panel may be gone by then) and the chat.
    func testTheListFollowsTheChat() async throws {
        vm.select(conversationID: chat)
        vm.showArtifactsList()
        await listed([])
        try store("plan", "one")
        feed(0)
        await listed(["plan"])
        try store("mail", "dear", answer: 1)
        try switchBranch(to: 1)
        await listed(["mail"])
        try switchBranch(to: 0)
        await listed(["plan"])

        vm.openArtifact(key: "plan")
        let panel = try XCTUnwrap(vm.artifactPanel)
        panel.beginEdit()
        panel.editText = "mine"
        client.answer = { [pool, chat, answers] _ in
            let draft = ArtifactDraft(key: "plan", kind: "document", title: "plan", meta: [:], content: "mine", isComplete: true)
            _ = try? pool?.write { try ChatArtifactQueries.saveVersion($0, conversationID: chat, messageID: answers[0], draft: draft, edited: true) }
            return .applied(.id(2))
        }
        client.beforeAnswer = { [vm] _ in await MainActor.run { vm?.showArtifactsList() } }
        await panel.saveEdit()
        await eventually("the saved version is listed") { self.vm.artifactList.rows?.first?.version == 2 }
        XCTAssertEqual(vm.artifactList.rows?.first?.edited, true)

        vm.select(conversationID: other)
        await listed([])
        vm.showLanding()
        XCTAssertNil(vm.artifactList.rows)
    }

    // MARK: - What is drawn

    private static let unsavedLine = "Couldn't save your edit of “plan”. Open the artifact to try again."

    /// The panel over the conversation, on another tab than the edit whose save failed: its line is above the panel.
    func testAFailedSaveIsToldAboveAnExpandedPanel() async throws {
        try store("plan", "one")
        vm.select(conversationID: chat)
        vm.openArtifact(key: "plan")
        let panel = try XCTUnwrap(vm.artifactPanel)
        panel.beginEdit()
        panel.editText = "mine"
        vm.toggleInspectorExpanded()
        client.answer = { _ in .refused(code: "closed", message: "") }
        client.beforeAnswer = { [vm] _ in await MainActor.run { vm?.showArtifactsList() } }
        await panel.saveEdit()
        XCTAssertTrue(vm.isInspectorExpanded)
        let view = ChatExpandedInspector(chatVM: vm)
        XCTAssertNoThrow(try view.inspect().find(text: Self.unsavedLine))
        vm.openArtifact(key: "plan")
        XCTAssertThrowsError(try view.inspect().find(text: Self.unsavedLine), "the artifact's own line says why")
    }

    func testAFailedReadIsNeverAnEmptyList() async throws {
        let row = ChatArtifactRow(id: 1, key: "plan", kind: "document", title: "Launch plan", version: 4, createdAt: .distantPast,
                                  edited: true, inLastAnswer: true, rowCount: nil)
        var reads: [Result<[ChatArtifactRow], any Error>] = [.success([]), .success([row]), .failure(CLIRunnerError.binaryNotFound)]
        let list = ChatArtifactListModel { _ in try reads.removeFirst().get() }
        var retries = 0
        let view = ArtifactListView(list: list, open: { _ in }, retry: { retries += 1 })
        XCTAssertThrowsError(try view.inspect().find(text: "No artifacts in this chat"), "not read yet")
        await list.load(conversationID: 1)?.value
        XCTAssertNoThrow(try view.inspect().find(text: "No artifacts in this chat"))
        await list.load(conversationID: 1)?.value
        await list.load(conversationID: 1)?.value
        XCTAssertThrowsError(try view.inspect().find(text: "No artifacts in this chat"))
        try view.inspect().find(button: "Try Again").tap()
        XCTAssertEqual(retries, 1)
        let failed = ArtifactListView(list: ChatArtifactListModel { _ in throw CLIRunnerError.binaryNotFound }, open: { _ in }, retry: {})
        await failed.list.load(conversationID: 1)?.value
        XCTAssertThrowsError(try failed.inspect().find(text: "No artifacts in this chat"), "a failed read is not an empty chat")
        XCTAssertNoThrow(try failed.inspect().find(button: "Try Again"))
    }

    /// Nothing read, then a failed read: the error alone, nobody knows whether the chat has none.
    func testAFailedReadAfterAnEmptyOneIsNotAnEmptyChat() async throws {
        var reads: [Result<[ChatArtifactRow], any Error>] = [.success([]), .failure(CLIRunnerError.binaryNotFound)]
        let view = ArtifactListView(list: ChatArtifactListModel { _ in try reads.removeFirst().get() }, open: { _ in }, retry: {})
        await view.list.load(conversationID: 1)?.value
        await view.list.load(conversationID: 1)?.value
        XCTAssertNoThrow(try view.inspect().find(button: "Try Again"))
        XCTAssertThrowsError(try view.inspect().find(text: "No artifacts in this chat"))
    }

    func testTheHeaderButtonTellsTheNumber() throws {
        for (count, title) in [(nil, "Artifacts"), (0, "Artifacts"), (1, "1 artifact"), (4, "4 artifacts")] as [(Int?, String)] {
            var taps = 0
            let button = ChatArtifactsButton(count: count, isOpen: false) { taps += 1 }
            XCTAssertNoThrow(try button.inspect().find(text: title))
            try button.inspect().find(ViewType.Button.self).tap()
            XCTAssertEqual(taps, 1)
        }
    }
}
