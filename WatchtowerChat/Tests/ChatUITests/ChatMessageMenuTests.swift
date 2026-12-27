import ChatWire
import CoreGraphics
import XCTest
@testable import ChatUI

/// The message menu's items, its actions and its state: the same conditions as the row's buttons, checked again when
/// an item is chosen.
@MainActor
final class ChatMessageMenuTests: XCTestCase {
    /// What the row's closures were called with, in order.
    private final class Calls {
        var all: [String] = []
    }

    private var calls = Calls()

    override func setUp() async throws {
        calls = Calls()
    }

    private static let versions = ChatFeed.Siblings(index: 2, count: 3, ids: [10, 11, 12])

    private func message(
        role: String = "assistant",
        text: String = "Hi.",
        status: String = ChatMessageStatus.complete,
        siblings: ChatFeed.Siblings = ChatFeed.Siblings(),
        errorCode: String? = nil,
        errorMessage: String? = nil,
        parts: [ChatPart]? = nil
    ) -> ChatFeed.Message {
        ChatFeed.Message(id: 11, role: role, text: text, status: status, errorCode: errorCode, errorMessage: errorMessage,
                         createdAt: ChatUIFixtures.date, siblings: siblings, parts: parts)
    }

    private func rowActions() -> ChatRowActions {
        let calls = calls
        return ChatRowActions(
            regenerate: { calls.all.append("regenerate \($0)") },
            edit: { calls.all.append("edit \($0.text)") },
            selectBranch: { calls.all.append("select \($0)") },
            copy: { calls.all.append("copy \($0)") },
            quote: { calls.all.append("quote \($0)") }
        )
    }

    private func items(_ message: ChatFeed.Message, _ actions: ChatRowActions? = nil, running: Bool = false) -> [ChatMessageMenuItem] {
        ChatMessageMenu.items(message: message, rowActions: actions ?? rowActions(), siblings: message.siblings,
                              isTurnRunning: running)
    }

    private func perform(_ item: ChatMessageMenuItem, on messages: [ChatFeed.Message], id: Int64 = 11, running: Bool = false) -> Bool {
        let calls = calls
        return ChatMessageMenu.perform(item, messageID: id, messages: messages, rowActions: rowActions(),
                                       isTurnRunning: running) { calls.all.append("ask \($0)") }
    }

    // MARK: - Items

    func testReplyItems() {
        XCTAssertEqual(items(message(siblings: Self.versions)),
                       [.copy, .ask, .regenerate, .previousVersion(10), .nextVersion(12)])
    }

    func testOwnItems() {
        XCTAssertEqual(items(message(role: "user")), [.copy, .edit])
        XCTAssertEqual(items(message(role: "user", siblings: Self.versions)),
                       [.copy, .edit, .previousVersion(10), .nextVersion(12)])
    }

    func testTitles() {
        let all: [ChatMessageMenuItem] = [.copy, .ask, .edit, .regenerate, .previousVersion(1), .nextVersion(1)]
        XCTAssertEqual(all.map(\.title),
                       ["Copy", "Ask about this", "Edit", "Regenerate", "Previous version", "Next version"])
    }

    func testRunningTurnLeavesCopyAndAsk() {
        XCTAssertEqual(items(message(siblings: Self.versions), running: true), [.copy, .ask])
        XCTAssertEqual(items(message(role: "user", siblings: Self.versions), running: true), [.copy])
    }

    func testLooksWithoutAnActionLeaveItOut() {
        let reply = message()
        let own = message(role: "user")
        var actions = rowActions()
        actions.allowsCopy = false
        XCTAssertEqual(items(reply, actions), [.ask, .regenerate])
        XCTAssertEqual(items(own, actions), [.edit])

        actions = rowActions()
        actions.quote = nil
        XCTAssertEqual(items(reply, actions), [.copy, .regenerate])

        actions = rowActions()
        actions.allowsEdit = false
        XCTAssertEqual(items(own, actions), [.copy])
        XCTAssertEqual(items(reply, actions), [.copy, .ask, .regenerate])

        actions = rowActions()
        actions.canEdit = { $0.id != own.id }
        XCTAssertEqual(items(own, actions), [.copy])

        actions = rowActions()
        actions.allowsRegenerate = false
        XCTAssertEqual(items(reply, actions), [.copy, .ask])
        XCTAssertEqual(items(own, actions), [.copy, .edit])

        actions = rowActions()
        actions.canRegenerate = { $0.id != reply.id }
        XCTAssertEqual(items(reply, actions), [.copy, .ask])
    }

    func testPendingReplyHasNoItems() {
        XCTAssertEqual(items(message(status: ChatMessageStatus.pending, siblings: Self.versions)), [])
    }

    func testVersionItemsStopAtTheEnds() {
        XCTAssertEqual(items(message(role: "user", siblings: .init(index: 1, count: 2, ids: [11, 12]))),
                       [.copy, .edit, .nextVersion(12)])
        XCTAssertEqual(items(message(role: "user", siblings: .init(index: 2, count: 2, ids: [10, 11]))),
                       [.copy, .edit, .previousVersion(10)])
    }

    func testSiblingsWithoutIDsGiveNoVersionItems() {
        XCTAssertEqual(items(message(siblings: .init(index: 1, count: 2, ids: []))), [.copy, .ask, .regenerate])
    }

    /// An error with no words of the answer: its detail can be copied, there is no passage to ask about.
    func testAReplyWithNoWordsHasNoAsk() {
        let failed = message(text: " \n", status: ChatMessageStatus.error, errorMessage: "It broke.")
        XCTAssertEqual(items(failed), [.copy, .regenerate])
        XCTAssertFalse(perform(.ask, on: [failed]))
    }

    func testNothingToCopyHasNoCopy() {
        let own = message(role: "user", text: "")
        XCTAssertEqual(items(own), [.edit])
        XCTAssertEqual(items(own, running: true), [])
        XCTAssertFalse(perform(.copy, on: [own]))
        // Only the skill's line, which the bubble shows as a chip.
        XCTAssertEqual(items(message(role: "user", text: "Use skill review: load it with load_skill first.\n\n")), [.edit])
        let silent = message(text: "", status: ChatMessageStatus.partial)
        XCTAssertEqual(items(silent), [.regenerate])
        XCTAssertEqual(items(silent, running: true), [])
        let card = ChatPart(kind: "poll", payload: nil, fallback: ChatPartFallback(text: "A poll"))
        XCTAssertEqual(items(message(text: "", parts: [card])), [.copy, .regenerate])
    }

    /// The hub never runs it again (`ChatMessageRow.isQuotaStopped`).
    func testAReplyStoppedByTheQuotaHasNoRegenerate() {
        let stopped = message(text: "Half", status: ChatMessageStatus.error, siblings: Self.versions, errorCode: "quota_exhausted")
        XCTAssertEqual(items(stopped), [.copy, .ask, .previousVersion(10), .nextVersion(12)])
        XCTAssertFalse(perform(.regenerate, on: [stopped]))
    }

    // MARK: - Actions

    func testEachItemCallsItsOwnClosure() {
        let reply = message(text: "Answer", siblings: Self.versions)
        for item in items(reply) { XCTAssertTrue(perform(item, on: [reply])) }
        XCTAssertTrue(perform(.edit, on: [message(role: "user", text: "Question")]))
        XCTAssertEqual(calls.all, ["copy Answer", "ask Answer", "regenerate 11", "select 10", "select 12", "edit Question"])
    }

    func testActionIsCheckedAgain() {
        XCTAssertFalse(perform(.regenerate, on: [message()], running: true))
        XCTAssertFalse(perform(.regenerate, on: [message()], id: 99))
        XCTAssertFalse(perform(.copy, on: []))
        XCTAssertEqual(calls.all, [])
    }

    func testVersionThatMovedIsNotSelected() {
        let moved = message(siblings: .init(index: 2, count: 3, ids: [10, 11, 13]))
        XCTAssertEqual(items(moved).last, .nextVersion(13))
        XCTAssertFalse(perform(.nextVersion(12), on: [moved]))
        XCTAssertEqual(calls.all, [])
    }

    // MARK: - Copy

    func testCopyTakesTheTextOfNow() {
        let pressed = message(text: "Half")
        let item = items(pressed)[0]
        XCTAssertTrue(perform(item, on: [message(text: "Half and more")]))
        XCTAssertEqual(calls.all, ["copy Half and more"])
    }

    func testCopyOfFailedReplyAndFallback() {
        let text = ChatPart(kind: ChatPartKind.text, payload: .object(["text": .string("Half"), "text_cut": .bool(false)]),
                            fallback: ChatPartFallback(text: "Half"))
        let error = ChatPart(kind: ChatPartKind.error, payload: .object(["code": .string("internal"), "message": .string(" It broke. ")]),
                             fallback: ChatPartFallback(text: "not shown"))
        let unknown = ChatPart(kind: "poll", payload: nil, fallback: ChatPartFallback(text: "A poll"))
        let empty = ChatPart(kind: "poll", payload: nil, fallback: ChatPartFallback(text: " "))
        let status = ChatMessageStatus.error
        // The order is fixed, whatever the parts' order.
        XCTAssertEqual(ChatMessageMenu.copyText(message(text: "Half", status: status, parts: [unknown, text, error, empty])),
                       "Half\n\nIt broke.\n\nA poll")
        XCTAssertEqual(ChatMessageMenu.copyText(message(text: "", status: status, parts: [error])), "It broke.")
        XCTAssertEqual(ChatMessageMenu.copyText(message(text: "", parts: [unknown])), "A poll")
        // A Mac one version behind sends no parts.
        XCTAssertEqual(ChatMessageMenu.copyText(message(text: "Half", status: status, errorMessage: "It broke.")),
                       "Half\n\nIt broke.")
        // A known kind this client cannot read shows its fallback card; text is never taken twice.
        let unreadable = ChatPart(kind: ChatPartKind.sources, payload: nil, fallback: ChatPartFallback(text: "Sources: a page"))
        let bareText = ChatPart(kind: ChatPartKind.text, payload: nil, fallback: ChatPartFallback(text: "Half"))
        XCTAssertEqual(ChatMessageMenu.copyText(message(text: "Half", parts: [bareText, unreadable])), "Half\n\nSources: a page")
        // Words that only the fallback card has are taken, once.
        XCTAssertEqual(ChatMessageMenu.copyText(message(text: "Other words", parts: [text, bareText])), "Other words\n\nHalf")
        XCTAssertEqual(ChatMessageMenu.copyText(message(text: "", parts: [bareText])), "Half")
    }

    /// Only a fallback whose whole paragraphs the copied text has is left out.
    func testCopyComparesAFallbackWithWhatIsCopied() {
        func copy(_ text: String, fallback: String) -> String {
            let bare = ChatPart(kind: ChatPartKind.text, payload: nil, fallback: ChatPartFallback(text: fallback))
            return ChatMessageMenu.copyText(message(text: text, parts: [bare]))
        }
        XCTAssertEqual(copy("Yesterday it failed", fallback: "Yes"), "Yesterday it failed\n\nYes", "a piece of a word")
        XCTAssertEqual(copy("One\n\nTwo\n\nThree", fallback: "Two \n \nThree \n"), "One\n\nTwo\n\nThree")
        XCTAssertEqual(copy("One\n\nTwo\n\nThree", fallback: "One\n\nThree"), "One\n\nTwo\n\nThree\n\nOne\n\nThree")
        XCTAssertEqual(copy("One\r\n\r\nTwo\r\n\r\nThree", fallback: "Two\n\nThree"), "One\r\n\r\nTwo\r\n\r\nThree", "other line breaks")
        XCTAssertEqual(copy("One\n\n    code", fallback: "code"), "One\n\n    code\n\ncode", "an indent is part of the text")
        let card = "Pick one.\n```watchtower-question\n"
            + #"{"questions":[{"id":"q1","question":"Which day?","options":[{"label":"Monday"},{"label":"Friday"}]}]}"#
            + "\n```"
        let readable = "Pick one.\n\nWhich day?\n- Monday\n- Friday"
        XCTAssertEqual(copy(card, fallback: card), readable, "the raw block is never copied")
        XCTAssertEqual(copy(card, fallback: readable), readable, "the engine's own fallback")
        XCTAssertEqual(copy(card, fallback: "Monday"), readable + "\n\nMonday", "words that only the raw block has")
        XCTAssertEqual(copy("Other", fallback: card), "Other\n\n" + readable)
    }

    func testCopyOfACompleteReplyIsTheRowsText() {
        XCTAssertEqual(ChatMessageMenu.copyText(message(text: "  Two\n\nlines \n")), "  Two\n\nlines \n")
        let card = "Pick one.\n```watchtower-question\n"
            + #"{"questions":[{"id":"q1","question":"Which day?","options":[{"label":"Monday"},{"label":"Friday"}]}]}"#
            + "\n```"
        XCTAssertEqual(ChatMessageMenu.copyText(message(text: card)), "Pick one.\n\nWhich day?\n- Monday\n- Friday")
    }

    func testCopyOfAnOwnMessageIsItsWords() {
        let stored = "Use skill review: load it with load_skill first.\n\nLook at this\n\nREFERENCED: target:5 \"Ship it\""
        XCTAssertEqual(ChatMessageMenu.copyText(message(role: "user", text: stored)), "Look at this")
    }

    // MARK: - No Mac

    func testNoMacWritesNothing() async throws {
        let client = FakeChatClient()
        let clock = ManualClock()
        let conversation = ChatConversationModel(client: client, conversationID: 7, clock: clock)
        let composer = ChatComposerModel(conversation: conversation)
        let own = ChatUIFixtures.message(5, role: "user", text: "Question")
        let reply = message(text: "Answer", siblings: Self.versions)
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(messages: [own, reply])))
        conversation.start()
        defer { conversation.stop() }
        conversation.reachability = .unavailable

        var copied: [String] = []
        var asked: [String] = []
        var partActions = ChatPartActions()
        partActions.copy = { copied.append($0) }
        let context = conversation.feedContext(composer: composer, partActions: partActions)
        func choose(_ item: ChatMessageMenuItem, _ id: Int64) -> Bool {
            ChatMessageMenu.perform(item, messageID: id, messages: conversation.messages, rowActions: context.rowActions,
                                    isTurnRunning: context.locksControls) { asked.append($0) }
        }

        XCTAssertTrue(choose(.copy, 11))
        XCTAssertTrue(choose(.ask, 11))
        XCTAssertTrue(choose(.edit, 5))
        XCTAssertEqual(copied, ["Answer"])
        XCTAssertEqual(asked, ["Answer"])
        XCTAssertEqual(composer.draft, "Question")
        XCTAssertEqual(composer.editing, 5)

        // The first operation the client sees is Regenerate's: the three above sent none.
        client.respond { _ in throw FakeChatClient.Dropped() }
        client.respond { _ in throw FakeChatClient.Dropped() }
        XCTAssertTrue(choose(.regenerate, 11))
        await until("the send waits before its retry") { clock.pendingSleeps > 0 }
        XCTAssertTrue(conversation.isReconnecting)
        clock.fire()
        await until("the lost Regenerate says so") { conversation.notice != nil }
        XCTAssertEqual(conversation.notice, ChatConversationModel.unreachableSendLine)
        let requests = client.ops.compactMap { op in if case .turn(let request) = op { request } else { nil } }
        XCTAssertEqual(client.ops.count, 2, "one call, sent again once with its key")
        XCTAssertEqual(requests.map(\.messageID), [11, 11])
        XCTAssertEqual(requests.map(\.mode), [.regenerate, .regenerate])
        XCTAssertEqual(Set(requests.map(\.clientKey)).count, 1)

        for (item, version) in [(ChatMessageMenuItem.previousVersion(10), Int64(10)), (.nextVersion(12), 12)] {
            conversation.notice = nil
            let before = client.ops.count
            client.respond { _ in throw FakeChatClient.Dropped() }
            XCTAssertTrue(choose(item, 11))
            await until("the refused version pick says so") { conversation.notice != nil }
            XCTAssertEqual(conversation.notice, ChatConversationModel.couldNotSend)
            XCTAssertEqual(client.ops.count, before + 1)
            guard case .branchSelect(let id)? = client.ops.last else { return XCTFail("chat_branch_select") }
            XCTAssertEqual(id, version)
        }
        XCTAssertEqual(conversation.messages, [own, reply], "the shown version is as it was")
    }

    /// Yields until `condition` holds, a bounded number of times; `state` names what did not come.
    private func until(_ state: String, _ condition: () -> Bool) async {
        for _ in 0..<1_000 where !condition() { await Task.yield() }
        XCTAssertTrue(condition(), state)
    }

    // MARK: - State

    private let pressed = ChatMessageMenuModel.Lifted(messageID: 11, pieceID: "text#0", title: nil,
                                                      frame: CGRect(x: 16, y: 100, width: 200, height: 40))

    func testPressLiftsOnePieceUntilItCloses() {
        let menu = ChatMessageMenuModel()
        menu.press(pressed)
        XCTAssertEqual(menu.lifted, pressed)
        let other = ChatMessageMenuModel.Lifted(messageID: 12, pieceID: "error#0", title: nil, frame: .zero)
        menu.press(other)
        XCTAssertEqual(menu.lifted, pressed, "a second finger changes nothing")
        menu.close()
        XCTAssertNil(menu.lifted)
        menu.press(other)
        XCTAssertEqual(menu.lifted, other)
    }

    func testMessageGoneCloses() {
        let menu = ChatMessageMenuModel()
        menu.press(pressed)
        menu.messagesChanged([ChatUIFixtures.message(12)])
        XCTAssertNil(menu.lifted)
    }

    func testNewMessagesKeepItOpen() {
        let menu = ChatMessageMenuModel()
        menu.press(pressed)
        menu.messagesChanged([message(text: "Changed"), ChatUIFixtures.message(12), ChatUIFixtures.message(13)])
        XCTAssertEqual(menu.lifted, pressed)
    }

    func testSizeChangeCloses() {
        let menu = ChatMessageMenuModel()
        menu.press(pressed)
        menu.sizeChanged(CGSize(width: 390, height: 700))
        XCTAssertEqual(menu.lifted, pressed, "the first size is no change")
        menu.sizeChanged(CGSize(width: 390, height: 350))
        XCTAssertNil(menu.lifted)
    }

    func testSameSizeKeepsItOpen() {
        let menu = ChatMessageMenuModel()
        menu.sizeChanged(CGSize(width: 390, height: 700))
        menu.press(pressed)
        menu.sizeChanged(CGSize(width: 390, height: 700))
        XCTAssertEqual(menu.lifted, pressed)
    }

    func testNewModelHasNoMenu() {
        ChatMessageMenuModel().press(pressed)
        XCTAssertNil(ChatMessageMenuModel().lifted, "a menu lives in its screen only")
    }
}
