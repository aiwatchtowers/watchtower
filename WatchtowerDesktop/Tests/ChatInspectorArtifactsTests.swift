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

    private func makeVM() -> ChatViewModel { ChatViewModel(client: client, dbPool: pool, defaults: defaults) }

    private func store(_ key: String, _ content: String, answer: Int = 0) throws {
        let draft = ArtifactDraft(key: key, kind: "document", title: key, meta: [:], content: content, isComplete: true)
        _ = try pool.write {
            try ChatArtifactQueries.saveVersion($0, conversationID: chat, messageID: answers[answer], draft: draft, edited: false)
        }
    }

    private func choose(_ answer: Int) throws {
        try pool.write {
            try $0.execute(sql: "UPDATE chat_conversations SET active_leaf_message_id = ? WHERE id = ?", arguments: [answers[answer], chat])
        }
    }

    private func feed(_ answer: Int, _ text: String = "Done", running: Bool = false) {
        let message = ChatFeed.Message(id: answers[answer], role: "assistant", text: text,
                                       status: running ? ChatMessageStatus.partial : ChatMessageStatus.complete, createdAt: .distantPast)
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
        XCTAssertFalse(ChatViewModel(client: client, dbPool: elsewhere, defaults: defaults).isInspectorOpen)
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
        let open = ":::artifact key=\"plan\" kind=\"document\" title=\"Plan\"\n"
        feed(0, open + "Half", running: true)
        XCTAssertEqual(vm.inspectorMode, .artifacts, "an artifact being written opens the panel")
        XCTAssertEqual(vm.artifactPanel?.key, "plan")
        vm.showArtifactsList()
        feed(0, open + "Half and more", running: true)
        XCTAssertNil(vm.artifactPanel)
        XCTAssertEqual(vm.inspectorMode, .artifacts)
    }

    // MARK: - The list's reads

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
