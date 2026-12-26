import ChatUI
import ChatWire
import GRDB
import WatchtowerChatText
@testable import WatchtowerCore
@testable import WatchtowerDesktop
import WatchtowerTestSupport
import XCTest

/// A turn as the engine streams it: its reply is `partial` from the start, and only the conversation's lease tells it from
/// a stopped one. The two come as separate events, in either order; the panel and the whole texts follow both.
@MainActor
final class ChatArtifactTurnTests: XCTestCase {
    private var pool: DatabasePool!
    private var path: String!
    private var vm: ChatViewModel!
    private var chat: Int64 = 0
    private var first: Int64 = 0
    private var reply: Int64 = 0

    private static let half = ":::artifact key=\"plan\" kind=\"document\" title=\"Plan\"\nHalf"

    override func setUpWithError() throws {
        (pool, path) = try TestDatabase.createPool()
        vm = ChatViewModel(client: RecordingChatClient(), dbPool: pool, provider: .claude)
        (chat, first, reply) = try pool.write { db in
            let chat = try TestDatabase.insertChatConversation(db)
            return (chat, try TestDatabase.insertChatMessage(db, conversationID: chat, role: "assistant", text: ""),
                    try TestDatabase.insertChatMessage(db, conversationID: chat, role: "assistant", text: "half",
                                                       status: ChatMessageStatus.partial))
        }
        try store("one", by: first)
        openChat()
    }

    override func tearDown() {
        vm.conversation.stop()
        TestDatabase.cleanup(path: path)
    }

    /// The chat anew, idle, with its first reply.
    private func openChat() {
        vm.showLanding()
        vm.select(conversationID: chat)
        vm.conversation.store.apply(.snapshot(ChatFeed(conversation: conversation(lease: nil), messages: [message(first, "Done")])))
        vm.feedChanged()
    }

    private func store(_ content: String, by message: Int64) throws {
        let draft = ArtifactDraft(key: "plan", kind: "document", title: "Plan", meta: [:], content: content, isComplete: true)
        _ = try pool.write {
            try ChatArtifactQueries.saveVersion($0, conversationID: chat, messageID: message, draft: draft, edited: false)
        }
    }

    private func setText(_ text: String) throws {
        try pool.write { try $0.execute(sql: "UPDATE chat_messages SET text = ? WHERE id = ?", arguments: [text, reply]) }
    }

    private func conversation(lease turn: String?) -> ChatFeed.Conversation {
        ChatFeed.Conversation(id: chat, title: "", lease: turn.map { ChatFeed.Lease(owner: "hub", turnID: $0) })
    }

    private func message(
        _ id: Int64, _ text: String, status: String = ChatMessageStatus.complete, cut: Bool = false, role: String = "assistant"
    ) -> ChatFeed.Message {
        ChatFeed.Message(id: id, role: role, text: text, textCut: cut, status: status, createdAt: .distantPast)
    }

    private func running(_ text: String = ChatArtifactTurnTests.half, cut: Bool = false) -> ChatFeedUpdate {
        .messageUpsert(message(reply, text, status: ChatMessageStatus.partial, cut: cut))
    }

    private func ended(_ status: String, cut: Bool = false) -> ChatFeedUpdate {
        .messageUpsert(message(reply, Self.half, status: status, cut: cut))
    }

    private func lease(_ turn: String?) -> ChatFeedUpdate { .conversation(conversation(lease: turn)) }

    /// One event at a time, as the thread view takes them: it reports a change of the messages, and of nothing else.
    private func receive(_ updates: ChatFeedUpdate...) {
        for update in updates {
            let before = vm.conversation.messages
            vm.conversation.store.apply(update)
            if vm.conversation.messages != before { vm.feedChanged() }
        }
    }

    private func shownText() -> String? { vm.messages.first { $0.id == reply }?.text }

    // MARK: - The start

    func testARunningReplyOpensThePanelInEitherOrder() {
        for replyFirst in [false, true] {
            let updates = replyFirst ? [running(), lease("t1")] : [lease("t1"), running()]
            updates.forEach { receive($0) }
            XCTAssertEqual(vm.artifactPanel?.key, "plan", "reply first: \(replyFirst)")
            XCTAssertEqual(vm.artifactPanel?.liveDraft?.content, "Half")
            XCTAssertNotNil(vm.artifactPanel?.writing)
            openChat()
        }
    }

    /// Stopped while it wrote the plan, then the owner's next message: the lease comes before that turn's own messages,
    /// and the old reply is not the one it writes.
    func testAnOlderStoppedReplyIsNotRunningInTheNextTurn() {
        receive(running())
        XCTAssertNil(vm.artifactPanel, "no turn: a stopped reply")
        vm.conversation.store.apply(.snapshot(ChatFeed(
            conversation: conversation(lease: nil), messages: [message(reply, Self.half, status: ChatMessageStatus.partial)]
        )))
        receive(lease("t2"))
        XCTAssertNil(vm.artifactPanel)
        receive(.messageUpsert(message(90, "And now?", role: "user")))
        XCTAssertNil(vm.artifactPanel)
        receive(.messageUpsert(message(91, "On it", status: ChatMessageStatus.partial)))
        XCTAssertNil(vm.artifactPanel)
    }

    // MARK: - The end

    func testTheEndNoteFollowsTheFinalStatusInEitherOrder() throws {
        for leaseFirst in [false, true] {
            for (status, stores, note) in [
                (ChatMessageStatus.complete, true, ArtifactTurnNote.updated(version: 2)),
                (ChatMessageStatus.partial, true, .stopped(version: 2)),
                (ChatMessageStatus.error, false, .failedOver(kept: 1, next: 2))
            ] {
                try pool.write { try $0.execute(sql: "DELETE FROM chat_artifacts WHERE version > 1") }
                receive(lease("t1"), running())
                XCTAssertNotNil(vm.artifactPanel?.liveDraft)
                if stores { try store("two", by: reply) }
                let updates = leaseFirst ? [lease(nil), ended(status)] : [ended(status), lease(nil)]
                updates.forEach { receive($0) }
                XCTAssertNil(vm.artifactPanel?.liveDraft)
                XCTAssertEqual(vm.artifactPanel?.turnNote, note, "\(status), lease first: \(leaseFirst)")
                openChat()
            }
        }
    }

    /// A Stop whose text was already streamed sends no more of the reply: the lease going away alone ends it.
    func testTheLeaseAloneEndsAStoppedReply() throws {
        receive(lease("t1"), running())
        try store("two", by: reply)
        receive(lease(nil))
        XCTAssertNil(vm.artifactPanel?.liveDraft)
        XCTAssertEqual(vm.artifactPanel?.turnNote, .stopped(version: 2))
        XCTAssertEqual(vm.artifactPanel?.displayed?.content, "two")
    }

    // MARK: - With no view at all

    /// The expanded inspector takes the thread view away: the models alone bring the panel every change.
    func testTheDraftGrowsWithNoThreadView() {
        vm.conversation.store.apply(lease("t1"))
        vm.conversation.store.apply(running())
        vm.toggleInspectorExpanded()
        XCTAssertTrue(vm.isInspectorExpanded)
        vm.conversation.store.apply(running(Self.half + " and more"))
        XCTAssertEqual(vm.artifactPanel?.liveDraft?.content, "Half and more")
        vm.conversation.store.apply(ended(ChatMessageStatus.error))
        XCTAssertEqual(vm.artifactPanel?.turnNote, .failedOver(kept: 1, next: 2))
    }

    /// An approved action wrote a version: the panel reads its rows when the action's row changes, also under a running reply.
    func testAChangedActionRowReachesThePanelWithNoThreadView() throws {
        for isRunning in [false, true] {
            if isRunning {
                vm.conversation.store.apply(lease("t1"))
                vm.conversation.store.apply(running("On it"))
            }
            vm.openArtifact(key: "plan")
            try store(isRunning ? "three" : "two", by: isRunning ? reply : first)
            try insertAction()
            vm.actionFeed.refresh()
            XCTAssertEqual(vm.artifactPanel?.versions.last?.content, isRunning ? "three" : "two")
        }
    }

    /// The thread view tells of the same change again: nothing is read for it.
    func testAChangeToldTwiceIsTakenOnce() throws {
        vm.openArtifact(key: "plan")
        vm.conversation.store.apply(.messageUpsert(message(first, "Done, really")))
        try store("two", by: first)
        vm.feedChanged()
        XCTAssertEqual(vm.artifactPanel?.versions.last?.content, "one")
    }

    func testNothingOfTheChatLeftArrives() throws {
        try insertAction()
        vm.actionFeed.refresh()
        let left = vm.conversation
        vm.showLanding()
        XCTAssertTrue(vm.actionFeed.rows.isEmpty)
        vm.actionFeed.refresh()
        XCTAssertTrue(vm.actionFeed.rows.isEmpty, "its actions are no longer read")
        let other = try pool.write { try TestDatabase.insertChatConversation($0) }
        vm.select(conversationID: other)
        vm.openArtifact(key: "plan")
        let panel = vm.artifactPanel
        left.store.apply(lease("t1"))
        left.store.apply(running())
        XCTAssertTrue(vm.artifactPanel === panel)
        XCTAssertNil(panel?.liveDraft)
        XCTAssertTrue(vm.messages.isEmpty)
    }

    private func insertAction() throws {
        _ = try pool.write { try TestDatabase.insertAgentAction($0, conversationID: chat) }
    }

    // MARK: - The whole text of a cut reply

    func testTheWholeTextIsReadOnceAndOnlyAfterTheEnd() async throws {
        receive(lease("t1"), running("ha", cut: true))
        await vm.fullTextLoad?.value
        XCTAssertNil(vm.fullTextLoad, "not read while it runs")
        XCTAssertEqual(shownText(), "ha")
        try setText("whole")
        receive(ended(ChatMessageStatus.complete, cut: true), lease(nil))
        await vm.fullTextLoad?.value
        XCTAssertEqual(shownText(), "whole")
        try setText("read again")
        vm.feedChanged()
        await vm.fullTextLoad?.value
        XCTAssertEqual(shownText(), "whole", "read once")
    }

    func testAStoppedRepliesWholeTextIsReadWhenTheLeaseGoes() async throws {
        receive(lease("t1"), running("ha", cut: true))
        try setText("whole")
        receive(lease(nil))
        await vm.fullTextLoad?.value
        XCTAssertEqual(shownText(), "whole")
    }

    /// Seen without its lease the running reply looks stopped, at its start and at its end: the half text read then does
    /// not stay.
    func testAHalfTextReadBetweenTheEventsDoesNotStay() async throws {
        receive(running("ha", cut: true))
        await vm.fullTextLoad?.value
        receive(lease("t1"))
        XCTAssertEqual(shownText(), "ha", "the live text again")
        receive(lease(nil))
        await vm.fullTextLoad?.value
        XCTAssertEqual(shownText(), "half")
        try setText("whole")
        receive(ended(ChatMessageStatus.complete, cut: true))
        await vm.fullTextLoad?.value
        XCTAssertEqual(shownText(), "whole")
    }

    /// A read still on its way when the turn's lease arrives brings nothing.
    func testAReadOvertakenByTheLeaseIsDropped() async {
        receive(running("ha", cut: true), lease("t1"))
        await vm.fullTextLoad?.value
        XCTAssertEqual(shownText(), "ha")
    }
}
