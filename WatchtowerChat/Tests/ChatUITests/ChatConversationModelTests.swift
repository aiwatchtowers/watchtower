import ChatWire
import WatchtowerChatText
import XCTest
@testable import ChatUI

/// The conversation and composer models over a fake client (unified chat spec §8 rows, CHAT-01/02).
@MainActor
final class ChatConversationModelTests: XCTestCase {
    private var client: FakeChatClient!
    private var conversation: ChatConversationModel!
    private var composer: ChatComposerModel!
    private var clock: ManualClock!

    override func setUp() async throws {
        client = FakeChatClient()
        clock = ManualClock()
        conversation = ChatConversationModel(client: client, conversationID: 7, clock: clock)
        composer = ChatComposerModel(conversation: conversation)
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(messages: [ChatUIFixtures.message(2, text: "Hi.")])))
    }

    override func tearDown() async throws {
        conversation.stop()
    }

    private func turnRequest(_ op: ChatOperation?) -> ChatTurnRequest? {
        guard case .turn(let request)? = op else { return nil }
        return request
    }

    private static let started = ChatEcho.applied(.turn(ChatTurnStarted(userMessageID: 3, assistantMessageID: 4, turnID: "t1")))

    // MARK: - The running reply

    private func lease(_ turn: String?) -> ChatFeedUpdate {
        .conversation(ChatUIFixtures.feed(messages: [], lease: turn.map { ChatFeed.Lease(owner: "hub", turnID: $0) }).conversation)
    }

    private func partial(_ id: Int64, _ text: String = "Half") -> ChatFeed.Message {
        ChatUIFixtures.message(id, text: text, status: ChatMessageStatus.partial)
    }

    private func showSnapshot(_ messages: [ChatFeed.Message], turn: String? = nil) {
        let lease = turn.map { ChatFeed.Lease(owner: "hub", turnID: $0) }
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(messages: messages, lease: lease)))
    }

    /// `pending`, or the newest reply `partial` under the lease; a stopped reply is not running, also not while the next
    /// turn runs.
    func testTheRunningReplyIsThePartialOneUnderTheLease() {
        showSnapshot([partial(4)], turn: "t1")
        XCTAssertEqual(conversation.runningReply?.id, 4)
        showSnapshot([partial(4)])
        XCTAssertNil(conversation.runningReply, "stopped")
        showSnapshot([partial(4), ChatUIFixtures.message(5, role: "user")], turn: "t2")
        XCTAssertNil(conversation.runningReply, "the next turn's reply is not in yet")
        showSnapshot([partial(4), ChatUIFixtures.message(5, role: "user"), partial(6, "")], turn: "t2")
        XCTAssertEqual(conversation.runningReply?.id, 6)
        showSnapshot([ChatUIFixtures.message(4)], turn: "t1")
        XCTAssertNil(conversation.runningReply, "complete")
        showSnapshot([ChatUIFixtures.message(4, status: ChatMessageStatus.pending)])
        XCTAssertEqual(conversation.runningReply?.id, 4)
    }

    /// The lease and the reply come as separate events, in either order; a change is told once each.
    func testTheRunningReplyFollowsTheLeaseEvents() {
        var told: [Int64?] = []
        conversation.onRunningReplyChanged = { [weak conversation] in told.append(conversation?.runningReply?.id) }
        conversation.store.apply(.messageUpsert(partial(4)))
        XCTAssertNil(conversation.runningReply)
        conversation.store.apply(lease("t1"))
        conversation.store.apply(.messageUpsert(partial(4, "Half and more")))
        conversation.store.apply(lease(nil))
        XCTAssertEqual(told, [4, nil])
        conversation.store.apply(lease("t2"))
        XCTAssertNil(conversation.runningReply, "the stopped reply of t1")
        conversation.store.apply(.messageUpsert(ChatUIFixtures.message(5, role: "user")))
        conversation.store.apply(.messageUpsert(partial(6)))
        XCTAssertEqual(told, [4, nil, 6])
    }

    /// Every change of the loaded messages is told once, with no view on screen; an event that changes none is not.
    func testAChangeOfTheMessagesIsTold() {
        var told: [String] = []
        conversation.onMessagesChanged = { [weak conversation] in told.append(conversation?.messages.last?.text ?? "") }
        conversation.store.apply(lease("t1"))
        conversation.store.apply(.messageUpsert(partial(4)))
        conversation.store.apply(.messageUpsert(partial(4, "Half and more")))
        conversation.store.apply(.messageUpsert(partial(4, "Half and more")))
        conversation.store.apply(lease(nil))
        XCTAssertEqual(told, [partial(4).text, "Half and more"])
    }

    /// A lease hidden while its heartbeat was late (the Mac slept) comes back with the same turn: the reply runs on.
    func testALeaseThatComesBackKeepsItsReply() {
        showSnapshot([partial(4)], turn: "t1")
        conversation.store.apply(lease(nil))
        XCTAssertNil(conversation.runningReply)
        conversation.store.apply(lease("t1"))
        XCTAssertEqual(conversation.runningReply?.id, 4)
        showSnapshot([partial(4)])
        showSnapshot([partial(4)], turn: "t3")
        XCTAssertEqual(conversation.runningReply?.id, 4, "one read has both")
    }

    func testStateLineCopyIsPinned() {
        XCTAssertNil(ChatStateLine.content(for: .connected))
        XCTAssertEqual(ChatStateLine.content(for: .starting), .init(text: "Chat is starting…", action: nil))
        XCTAssertEqual(ChatStateLine.content(for: .unavailable),
                       .init(text: "Chat is unavailable — Watchtower's background service is not running", action: "Retry"))
        XCTAssertEqual(ChatStateLine.content(for: .stoppedOnPurpose),
                       .init(text: "Chat needs Watchtower's background service, which is stopped", action: "Start"))
    }

    func testDaemonUnreachableKeepsDraftAndShowsRetry() async {
        composer.draft = "Where are we on Q3?"
        conversation.reachability = .unavailable
        XCTAssertFalse(composer.canSend)
        await composer.send()
        XCTAssertTrue(client.ops.isEmpty, "nothing is sent while the chat is unreachable")
        XCTAssertEqual(composer.draft, "Where are we on Q3?")
        XCTAssertEqual(composer.stateLine,
                       .init(text: "Chat is unavailable — Watchtower's background service is not running", action: "Retry"))
        var started = 0
        conversation.onStartDaemon = { started += 1 }
        conversation.performStateAction()
        XCTAssertEqual(started, 1, "Retry runs the start chain")
    }

    func testStoppedOnPurposeShowsStartAndDoesNotStartDaemon() {
        var started = 0
        conversation.onStartDaemon = { started += 1 }
        composer.draft = "kept"
        conversation.reachability = .stoppedOnPurpose
        XCTAssertEqual(composer.stateLine?.action, "Start")
        XCTAssertFalse(composer.canSend)
        XCTAssertEqual(started, 0, "an owner stop is never undone silently")
        conversation.performStateAction()
        XCTAssertEqual(started, 1, "only the tap starts it")
        XCTAssertEqual(composer.draft, "kept")
    }

    func testBusyEchoReturnsTextToComposer() async {
        client.respond { _ in .refused(code: "busy", message: "a turn is running") }
        composer.draft = "Second device text"
        await composer.send()
        XCTAssertEqual(composer.draft, "Second device text")
        XCTAssertEqual(composer.line, ChatConversationModel.busyLine)
    }

    func testRefusedSendRestoresDraft() async {
        client.respond { _ in .refused(code: "invalid", message: "The message is too long.") }
        composer.draft = "Some text"
        composer.quotes = [.init(quote: "quoted", comment: "")]
        await composer.send()
        XCTAssertEqual(composer.draft, "Some text")
        XCTAssertEqual(composer.quotes.count, 1, "the quotes stay with the text")
        XCTAssertEqual(composer.line, "The message is too long.")
    }

    /// BEHAVIOR CHAT-01 — see docs/inventory/chat.md
    func testChat01DraftStaysUntilApplied() async {
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return Self.started
        }
        composer.draft = "Hello"
        let send = Task { await composer.send() }
        let op = await client.nextOp()
        XCTAssertEqual(turnRequest(op)?.text, "Hello")
        XCTAssertEqual(composer.draft, "Hello", "the text stays in the field until the engine applied it")
        XCTAssertFalse(composer.canSend, "Send is off while the send is in flight")
        await gate.release()
        await send.value
        XCTAssertEqual(composer.draft, "")
    }

    func testDroppedEchoResendsWithSameKeyNoDuplicate() async {
        conversation.start()
        client.respond { _ in throw FakeChatClient.Dropped() }
        client.respond { _ in Self.started }
        composer.draft = "Ship it"
        await composer.send()
        let keys = client.ops.compactMap { turnRequest($0)?.clientKey }
        XCTAssertEqual(keys.count, 2, "a lost answer goes again at once")
        XCTAssertEqual(Set(keys).count, 1, "the resend carries the same client key")
        XCTAssertEqual(composer.draft, "")
    }

    /// Lost twice: the send waits for the client's next `.connected`, shown as Reconnecting…, then goes again with
    /// the same key (the `ChatClient.reachability` contract: `.connected` again after every reconnect).
    func testDroppedTwiceWaitsForReconnectThenResendsSameKey() async {
        conversation.start()
        client.respond { _ in throw FakeChatClient.Dropped() }
        client.respond { _ in throw FakeChatClient.Dropped() }
        client.respond { _ in Self.started }
        composer.draft = "Ship it"
        let send = Task { await composer.send() }
        while !conversation.isWaitingToResend { await Task.yield() }
        XCTAssertEqual(composer.draft, "Ship it", "a lost answer keeps the text")
        XCTAssertEqual(composer.stateLine?.text, ChatConversationModel.reconnectingLine)
        conversation.reachability = .connected
        await send.value
        let keys = client.ops.compactMap { turnRequest($0)?.clientKey }
        XCTAssertEqual(keys.count, 3)
        XCTAssertEqual(Set(keys).count, 1, "every resend carries the same client key")
        XCTAssertEqual(composer.draft, "")
        XCTAssertNil(composer.stateLine)
    }

    /// Reachability never changes after the drop: the send gives up when its patience runs out (the injected
    /// clock), keeps the text, says why, and Send is back.
    func testLostSendWithNoReconnectGivesUpAndKeepsDraft() async {
        conversation.start()
        client.respond { _ in throw FakeChatClient.Dropped() }
        client.respond { _ in throw FakeChatClient.Dropped() }
        composer.draft = "Ship it"
        let send = Task { await composer.send() }
        while clock.pendingSleeps == 0 { await Task.yield() }
        clock.fire()
        await send.value
        XCTAssertEqual(client.ops.count, 2)
        XCTAssertEqual(composer.draft, "Ship it")
        XCTAssertEqual(composer.line, ChatConversationModel.unreachableSendLine)
        XCTAssertFalse(conversation.isReconnecting)
        XCTAssertTrue(composer.canSend, "the composer is not left parked")
        let keys = client.ops.compactMap { turnRequest($0)?.clientKey }
        XCTAssertEqual(client.givenUp, [keys.first], "the client hears the send will not go again")
    }

    /// The screen stops while a lost send waits for the client: the client hears it, the text stays.
    func testLostSendOfAStoppedScreenIsGivenUp() async {
        conversation.start()
        client.respond { _ in throw FakeChatClient.Dropped() }
        client.respond { _ in throw FakeChatClient.Dropped() }
        composer.draft = "Ship it"
        let send = Task { await composer.send() }
        while !conversation.isWaitingToResend { await Task.yield() }
        conversation.stop()
        await send.value
        let keys = client.ops.compactMap { turnRequest($0)?.clientKey }
        XCTAssertEqual(client.givenUp, [keys.first])
        XCTAssertEqual(composer.draft, "Ship it")
    }

    /// A failure that is not the transport is reported at once, never retried or parked.
    func testNonTransportErrorIsReportedNotRetried() async {
        conversation.start()
        client.respond { _ in throw FakeChatClient.Broken() }
        composer.draft = "Ship it"
        await composer.send()
        XCTAssertEqual(client.ops.count, 1)
        XCTAssertEqual(composer.draft, "Ship it")
        XCTAssertEqual(composer.line, ChatConversationModel.couldNotSend)
        XCTAssertFalse(conversation.isWaitingToResend)
    }

    func testSkillPickerSetsSkillAndRemovesTheTrigger() async {
        let catalog = [ChatSkill(name: "review", description: "Review a PR"), ChatSkill(name: "plan", description: "Plan")]
        client.respond { _ in .applied(.skills(catalog)) }
        composer.draft = "/rev"
        composer.picker.update(text: "/rev", cursor: 4)
        await composer.picker.searchSettled()
        XCTAssertEqual(composer.picker.items.map(\.title), ["review"])
        let edit = composer.picker.accept(index: 0, text: "/rev", cursor: 4)
        XCTAssertEqual(edit?.cursor, 0)
        composer.draft = edit?.text ?? ""
        XCTAssertEqual(composer.skill, "review")
        XCTAssertEqual(composer.draft, "")
        composer.picker.update(text: "/", cursor: 1)
        await composer.picker.searchSettled()
        XCTAssertEqual(composer.picker.items.count, 2)
        XCTAssertEqual(client.ops, [.skillsList], "the catalog is read once")
        composer.draft = "summarise the thread"
        composer.picker.update(text: composer.draft, cursor: 5)
        await composer.picker.searchSettled()
        XCTAssertFalse(composer.picker.isOpen, "no `/` trigger, no picker")
        await composer.send()
        XCTAssertEqual(turnRequest(client.ops.last)?.compose?.skill, "review")
        XCTAssertNil(composer.skill, "a sent skill is cleared")
    }

    func testQuotedPassageGoesWithTheNextMessage() async {
        composer.addQuote("  keep the retry budget small ")
        composer.draft = "Why?"
        await composer.send()
        let text = turnRequest(client.ops.last)?.text ?? ""
        XCTAssertTrue(text.contains("keep the retry budget small"))
        XCTAssertTrue(text.contains("Why?"))
        XCTAssertTrue(composer.quotes.isEmpty)
    }

    func testReconnectAfterDropShowsSessionLost() throws {
        conversation.store.apply(.resync)
        XCTAssertTrue(conversation.isStale)
        XCTAssertEqual(conversation.messages.map(\.id), [2], "the last feed stays on screen")
        let lost = ChatUIFixtures.message(4, text: "Half an ans", status: "partial", errorCode: "session_lost")
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(messages: [ChatUIFixtures.message(3, role: "user", text: "Q"), lost])))
        XCTAssertFalse(conversation.isStale)
        let error = try XCTUnwrap(ChatMessageParts.parts(for: lost).first { $0.kind == ChatPartKind.error })
        XCTAssertTrue(ChatPartRegistry.viewType(for: error, context: ChatPartContext(message: lost)) == ErrorPartView.self)
        let payload = try XCTUnwrap(error.decodePayload(ChatErrorPayload.self))
        XCTAssertEqual(payload.code, "session_lost")
        XCTAssertTrue(ChatErrorText.isRetryable(payload.code), "the error card offers Retry")
    }

    func testRemoteTurnShowsStopAndStreams() async {
        let lease = ChatFeed.Lease(owner: "phone", turnID: "t9")
        let streaming = ChatUIFixtures.message(4, text: "Draft", status: "pending")
        let owner = ChatUIFixtures.message(3, role: "user", text: "Q")
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(messages: [owner, streaming], lease: lease)))
        XCTAssertTrue(conversation.isTurnRunning)
        XCTAssertTrue(conversation.canStop, "a turn another device started has the normal Stop")
        conversation.store.apply(.messageUpsert(ChatUIFixtures.message(4, text: "Draft answer, streaming", status: "pending")))
        XCTAssertEqual(conversation.messages.last?.text, "Draft answer, streaming")
        composer.draft = "next"
        XCTAssertTrue(composer.canSend, "Send queues the message while that conversation's turn runs")
        XCTAssertTrue(composer.queuesSend)
        await conversation.cancelTurn()
        XCTAssertEqual(client.ops, [.cancel(conversationID: 7, turnID: "t9")])
    }

    /// BEHAVIOR CHAT-02 — see docs/inventory/chat.md
    func testChat02WaitingStepVisibleUntilEnd() {
        let waiting = ChatFeed.Step(name: "send_slack_message", outcome: .running, summary: "Waiting for your approval")
        let running = ChatUIFixtures.message(4, text: "Sending.", status: "pending", steps: [waiting])
        let parts = ChatMessageParts.parts(for: running)
        XCTAssertTrue(parts.contains { $0.kind == ChatPartKind.steps }, "the waiting step shows while the turn runs")
        XCTAssertEqual(StepsPartView.header(count: 1, running: true), "Working… · 1 step")
        let ended = ChatUIFixtures.message(4, text: "Sent.", status: "complete", steps: [
            ChatFeed.Step(name: "send_slack_message", outcome: .succeeded, summary: "Sent")
        ])
        XCTAssertTrue(ChatMessageParts.parts(for: ended).contains { $0.kind == ChatPartKind.steps }, "and after it ends")
        XCTAssertEqual(StepsPartView.header(count: 1, running: false), "Worked · 1 step")
    }

    func testConversationDeletedElsewhereShowsGoneAndKeepsDraft() async {
        composer.draft = "unsent words"
        conversation.store.apply(.gone)
        XCTAssertTrue(conversation.isGone)
        XCTAssertFalse(composer.canSend)
        XCTAssertEqual(composer.stateLine?.text, ChatConversationModel.goneLine)
        await composer.send()
        XCTAssertTrue(client.ops.isEmpty)
        XCTAssertEqual(composer.draft, "unsent words")
    }

    func testFirstSendCreatesTheConversation() async {
        let fresh = ChatConversationModel(client: client, conversationID: nil)
        let first = ChatComposerModel(conversation: fresh)
        var created: Int64?
        fresh.onConversationCreated = { created = $0 }
        client.respond { _ in .applied(.conversation(id: 12)) }
        client.respond { _ in Self.started }
        first.draft = "New topic"
        await first.send()
        XCTAssertEqual(created, 12)
        XCTAssertEqual(fresh.conversationID, 12)
        XCTAssertEqual(turnRequest(client.ops.last)?.conversationID, 12)
        XCTAssertEqual(first.draft, "")
    }

    func testPrewarmAndSendShareOneNewChat() async {
        let fresh = ChatConversationModel(client: client, conversationID: nil)
        let first = ChatComposerModel(conversation: fresh)
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return .applied(.conversation(id: 12))
        }
        client.respond { _ in Self.started }
        let prewarm = Task { await first.prepareConversation() }
        guard case .new? = await client.nextOp() else { return XCTFail("chat_new") }
        first.draft = "New topic"
        let send = Task { await first.send() }
        // Once Send is on, the send is already suspended on the creation: nothing in between awaits.
        while !first.isSending { await Task.yield() }
        await gate.release()
        let prepared = await prewarm.value
        let sent = await send.value
        XCTAssertEqual(prepared, 12)
        XCTAssertTrue(sent)
        XCTAssertEqual(client.ops.filter { if case .new = $0 { true } else { false } }.count, 1, "one chat_new")
        XCTAssertEqual(turnRequest(client.ops.last)?.conversationID, 12)
        XCTAssertEqual(fresh.conversationID, 12)
    }

    func testSendOnATurnCreatingClientWaitsForThePrewarmedChat() async {
        client.createsOnTurn = true
        let fresh = ChatConversationModel(client: client, conversationID: nil)
        let first = ChatComposerModel(conversation: fresh)
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return .applied(.conversation(id: 12))
        }
        client.respond { _ in Self.started }
        let prewarm = Task { await first.prepareConversation() }
        guard case .new? = await client.nextOp() else { return XCTFail("chat_new") }
        first.draft = "New topic"
        let send = Task { await first.send() }
        // Once Send is on, the send is already suspended on the creation: nothing in between awaits.
        while !first.isSending { await Task.yield() }
        await gate.release()
        _ = await prewarm.value
        _ = await send.value
        XCTAssertEqual(turnRequest(client.ops.last)?.conversationID, 12, "the turn goes into the prewarmed chat, not a second one")
    }

    func testPrewarmDuringATurnCreatingSendJoinsTheCreatedChat() async {
        client.createsOnTurn = true
        let fresh = ChatConversationModel(client: client, conversationID: nil)
        let first = ChatComposerModel(conversation: fresh)
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return .applied(.turn(ChatTurnStarted(userMessageID: 3, assistantMessageID: 4, turnID: "t1", conversationID: 12)))
        }
        first.draft = "New topic"
        let send = Task { await first.send() }
        guard case .turn? = await client.nextOp() else { return XCTFail("chat_turn") }
        // The keystroke prewarm (or an attach) while the creating turn is in flight. Once `entered` is seen the prewarm
        // has run on the main actor up to its first suspension: the creation await (or, unfixed, its own chat_new).
        var entered = false
        let prewarm = Task {
            entered = true
            return await first.prepareConversation()
        }
        while !entered { await Task.yield() }
        await gate.release()
        let sent = await send.value
        let prepared = await prewarm.value
        XCTAssertTrue(sent)
        XCTAssertEqual(prepared, 12, "the prewarm gets the chat the turn created")
        XCTAssertFalse(client.ops.contains { if case .new = $0 { true } else { false } }, "no second chat_new")
    }

    func testAnAttachDuringARefusedCreatingTurnSaysWhy() async {
        client.createsOnTurn = true
        let fresh = ChatConversationModel(client: client, conversationID: nil)
        let first = ChatComposerModel(conversation: fresh)
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return .refused(code: "invalid", message: "The hub refused it.")
        }
        first.draft = "New topic"
        let send = Task { await first.send() }
        guard case .turn? = await client.nextOp() else { return XCTFail("chat_turn") }
        var entered = 0
        let attach = Task {
            entered += 1
            await first.attach(.path("/tmp/acme-notes.md"))
        }
        let second = Task {
            entered += 1
            await first.attach(.path("/tmp/acme-plan.md"))
        }
        while entered < 2 { await Task.yield() }
        await gate.release()
        let sent = await send.value
        await attach.value
        await second.value
        XCTAssertFalse(sent)
        XCTAssertTrue(["acme-notes.md: The hub refused it.", "acme-plan.md: The hub refused it."].contains(first.line),
                      "the file is named with the creation's own reason, not another file's line: \(first.line ?? "nil")")
        XCTAssertTrue(first.importing.isEmpty)
        XCTAssertFalse(client.ops.contains { if case .new = $0 { true } else { false } }, "no second chat_new")
    }

    func testLoadEarlierHidesAfterTheLastPage() async {
        let feed = ChatUIFixtures.feed(messages: [ChatUIFixtures.message(61, role: "user"), ChatUIFixtures.message(62)])
        conversation.store.apply(.snapshot(ChatFeed(conversation: feed.conversation, messages: feed.messages, hasMore: true)))
        XCTAssertTrue(conversation.hasEarlier)
        let last = ChatPage(messages: [ChatUIFixtures.message(40, role: "user"), ChatUIFixtures.message(41)], hasMore: false)
        client.respond { _ in .applied(.page(last)) }
        await conversation.loadEarlier()
        XCTAssertFalse(conversation.hasEarlier, "the last older page leaves nothing to load")
        XCTAssertFalse(conversation.feedContext(composer: composer, partActions: ChatPartActions()).hasEarlier)
        // A later snapshot of the newest page still says hasMore: the older pages already answered.
        conversation.store.apply(.snapshot(ChatFeed(conversation: feed.conversation, messages: feed.messages, hasMore: true)))
        XCTAssertFalse(conversation.hasEarlier)
    }

    func testAPageForAMessageOffTheBranchDropsTheStalePages() async {
        let feed = ChatUIFixtures.feed(messages: [ChatUIFixtures.message(61, role: "user"), ChatUIFixtures.message(62)])
        conversation.store.apply(.snapshot(ChatFeed(conversation: feed.conversation, messages: feed.messages, hasMore: true)))
        let older = ChatPage(messages: [ChatUIFixtures.message(40, role: "user"), ChatUIFixtures.message(41)], hasMore: true)
        client.respond { _ in .applied(.page(older)) }
        await conversation.loadEarlier()
        // Another device switched the branch: message 40 left it, so its page comes back empty.
        client.respond { _ in .applied(.page(ChatPage(messages: [], hasMore: false))) }
        await conversation.loadEarlier()
        XCTAssertEqual(conversation.messages.map(\.id), [61, 62], "the old branch's pages go")
        XCTAssertTrue(conversation.hasEarlier, "the feed's own hasMore decides again")
        await conversation.loadEarlier()
        XCTAssertEqual(client.ops.last, .page(conversationID: 7, beforeMessageID: 61))
    }

    func testABranchSwitchAboveTheNewestPageDropsTheOlderPages() async {
        let feed = ChatUIFixtures.feed(messages: [ChatUIFixtures.message(61, role: "user"), ChatUIFixtures.message(62)])
        conversation.store.apply(.snapshot(ChatFeed(conversation: feed.conversation, messages: feed.messages, hasMore: true)))
        let last = ChatPage(messages: [ChatUIFixtures.message(40, role: "user"), ChatUIFixtures.message(41)], hasMore: false)
        client.respond { _ in .applied(.page(last)) }
        await conversation.loadEarlier()
        XCTAssertFalse(conversation.hasEarlier)
        // Another device switched to a branch whose point lies above the newest page: no loaded message leads into it.
        let switched = [ChatUIFixtures.message(90, role: "user"), ChatUIFixtures.message(91)]
        conversation.store.apply(.snapshot(ChatFeed(conversation: feed.conversation, messages: switched, hasMore: true)))
        XCTAssertEqual(conversation.messages.map(\.id), [90, 91], "the old branch's pages go")
        XCTAssertTrue(conversation.hasEarlier, "the feed's own hasMore decides again")
        await conversation.loadEarlier()
        XCTAssertEqual(client.ops.last, .page(conversationID: 7, beforeMessageID: 90))
    }

    func testANewestPageThatSlidesForwardKeepsTheOlderPagesWhole() async {
        let feed = ChatUIFixtures.feed(messages: [ChatUIFixtures.message(61, role: "user"), ChatUIFixtures.message(62)])
        conversation.store.apply(.snapshot(ChatFeed(conversation: feed.conversation, messages: feed.messages, hasMore: true)))
        let last = ChatPage(messages: [ChatUIFixtures.message(40, role: "user"), ChatUIFixtures.message(41)], hasMore: false)
        client.respond { _ in .applied(.page(last)) }
        await conversation.loadEarlier()
        // A new reply pushed message 61 out of the newest page: it was loaded, so it stays between the pages.
        let slid = [ChatUIFixtures.message(62), ChatUIFixtures.message(63, role: "user")]
        conversation.store.apply(.snapshot(ChatFeed(conversation: feed.conversation, messages: slid, hasMore: true)))
        XCTAssertEqual(conversation.messages.map(\.id), [40, 41, 61, 62, 63])
        XCTAssertFalse(conversation.hasEarlier, "the older pages still answer")
        // A branch switched below the page's oldest message: what is above it stays, the old branch's rows go.
        let below = [ChatUIFixtures.message(62), ChatUIFixtures.message(95, role: "user")]
        conversation.store.apply(.snapshot(ChatFeed(conversation: feed.conversation, messages: below, hasMore: true)))
        XCTAssertEqual(conversation.messages.map(\.id), [40, 41, 61, 62, 95])
    }

    func testAPageThatArrivesAfterABranchSwitchIsDiscarded() async {
        let feed = ChatUIFixtures.feed(messages: [ChatUIFixtures.message(61, role: "user"), ChatUIFixtures.message(62)])
        conversation.store.apply(.snapshot(ChatFeed(conversation: feed.conversation, messages: feed.messages, hasMore: true)))
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return .applied(.page(ChatPage(messages: [ChatUIFixtures.message(40, role: "user")], hasMore: false)))
        }
        let load = Task { await conversation.loadEarlier() }
        guard case .page? = await client.nextOp() else { return XCTFail("chat_page") }
        // Another device switched the branch above the page while the old branch's page was on its way.
        let switched = [ChatUIFixtures.message(90, role: "user"), ChatUIFixtures.message(91)]
        conversation.store.apply(.snapshot(ChatFeed(conversation: feed.conversation, messages: switched, hasMore: true)))
        await gate.release()
        await load.value
        XCTAssertEqual(conversation.messages.map(\.id), [90, 91], "the old branch's page is not stitched on")
        XCTAssertTrue(conversation.hasEarlier, "the feed's own hasMore still decides")
    }

    func testAFirstPageThatArrivesAfterTheNewestPageSlidIsKept() async {
        let feed = ChatUIFixtures.feed(messages: [ChatUIFixtures.message(61, role: "user"), ChatUIFixtures.message(62)])
        conversation.store.apply(.snapshot(ChatFeed(conversation: feed.conversation, messages: feed.messages, hasMore: true)))
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return .applied(.page(ChatPage(messages: [ChatUIFixtures.message(40, role: "user")], hasMore: false)))
        }
        let load = Task { await conversation.loadEarlier() }
        guard case .page? = await client.nextOp() else { return XCTFail("chat_page") }
        // A new reply pushed message 61, the page's anchor, out of the newest page while the page was on its way.
        let slid = [ChatUIFixtures.message(62), ChatUIFixtures.message(63, role: "user")]
        conversation.store.apply(.snapshot(ChatFeed(conversation: feed.conversation, messages: slid, hasMore: true)))
        await gate.release()
        await load.value
        XCTAssertEqual(conversation.messages.map(\.id), [40, 61, 62, 63])
        XCTAssertFalse(conversation.hasEarlier)
    }

    func testRowsKeptByASlideFollowALaterBranchSwitchAfterAFailedFirstPage() async {
        let feed = ChatUIFixtures.feed(messages: [ChatUIFixtures.message(61, role: "user"), ChatUIFixtures.message(62)])
        conversation.store.apply(.snapshot(ChatFeed(conversation: feed.conversation, messages: feed.messages, hasMore: true)))
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return .refused(code: "internal", message: "")
        }
        let load = Task { await conversation.loadEarlier() }
        guard case .page? = await client.nextOp() else { return XCTFail("chat_page") }
        let slid = [ChatUIFixtures.message(62), ChatUIFixtures.message(63, role: "user")]
        conversation.store.apply(.snapshot(ChatFeed(conversation: feed.conversation, messages: slid, hasMore: true)))
        await gate.release()
        await load.value
        XCTAssertEqual(conversation.messages.map(\.id), [61, 62, 63], "the slid-out row stays though the page failed")
        let switched = [ChatUIFixtures.message(90, role: "user"), ChatUIFixtures.message(91)]
        conversation.store.apply(.snapshot(ChatFeed(conversation: feed.conversation, messages: switched, hasMore: true)))
        XCTAssertEqual(conversation.messages.map(\.id), [90, 91], "the old branch's row goes")
    }

    func testASwappedStoreTakesTheOlderPagesWithIt() async {
        let feed = ChatUIFixtures.feed(messages: [ChatUIFixtures.message(61, role: "user"), ChatUIFixtures.message(62)])
        conversation.store.apply(.snapshot(ChatFeed(conversation: feed.conversation, messages: feed.messages, hasMore: true)))
        client.respond { _ in .applied(.page(ChatPage(messages: [ChatUIFixtures.message(40, role: "user")], hasMore: false))) }
        await conversation.loadEarlier()
        let old = conversation.store
        conversation.store = ChatFeedStore()
        XCTAssertTrue(conversation.messages.isEmpty)
        XCTAssertNil(old.willReplace, "the old store no longer reaches the model")
        // The new store's snapshots are still watched: none of its pages connect to the dropped ones.
        conversation.store.apply(.snapshot(ChatFeed(conversation: feed.conversation, messages: feed.messages, hasMore: true)))
        XCTAssertEqual(conversation.messages.map(\.id), [61, 62])
        XCTAssertTrue(conversation.hasEarlier)
    }

    // MARK: - Pages toward a search hit

    private func chat(_ ids: ClosedRange<Int64>, hasMore: Bool = true) -> ChatFeed {
        ChatFeed(conversation: ChatUIFixtures.feed(messages: []).conversation, messages: ids.map { ChatUIFixtures.message($0) },
                 hasMore: hasMore)
    }

    private func respond(page ids: ClosedRange<Int64>, hasMore: Bool = true, gate: Gate? = nil) {
        client.respond { _ in
            await gate?.wait()
            return .applied(.page(ChatPage(messages: ids.map { ChatUIFixtures.message($0) }, hasMore: hasMore)))
        }
    }

    private var pagesAsked: Int { client.ops.filter { if case .page = $0 { true } else { false } }.count }

    func testAHitThatJoinedTheReadersPageAsksForTheNextOne() async {
        conversation.store.apply(.snapshot(chat(61...62)))
        let gate = Gate()
        respond(page: 41...60, gate: gate)
        respond(page: 21...40)
        let manual = Task { await conversation.loadEarlier() }
        guard case .page? = await client.nextOp() else { return XCTFail("chat_page") }
        conversation.focusMessageID = 30
        var isSearching = false
        var hasEnded = false
        let search = Task {
            isSearching = true
            await conversation.followFocus()
            hasEnded = true
        }
        // The search runs up to its first wait in one go: with one page asked and the gate shut, that is the join.
        await settle { isSearching }
        for _ in 0..<20 { await Task.yield() }
        XCTAssertFalse(hasEnded, "it waits for the reader's page")
        XCTAssertEqual(pagesAsked, 1, "it asked for no page of its own")
        await gate.release()
        _ = await manual.value
        await search.value
        XCTAssertEqual(conversation.focusMessageID, 30)
        XCTAssertEqual(conversation.messages.first?.id, 21)
        XCTAssertEqual(pagesAsked, 2)
    }

    /// The phone's relay refuses before its reachability stream tells the model.
    func testAnUnreachableRefusalIsOfflineBeforeTheStreamSaysSo() async {
        conversation.focusPatience = 30
        conversation.store.apply(.snapshot(chat(61...62)))
        for _ in 0..<2 { client.respond { _ in .refused(code: "unreachable", message: "Away") } }
        conversation.focusMessageID = 50
        await conversation.followFocus()
        XCTAssertEqual(conversation.focusMessageID, 50, "it waits for the reconnect")
        conversation.reachability = .offline(reason: "Away")
        conversation.reachability = .connected
        respond(page: 41...60)
        await conversation.followFocus()
        XCTAssertEqual(conversation.focusMessageID, 50)
        XCTAssertEqual(conversation.messages.first?.id, 41)
    }

    func testAPageNotAnsweredWhileConnectedFails() async {
        conversation.store.apply(.snapshot(chat(61...62)))
        client.respond { _ in .refused(code: "no_answer", message: "Try again.") }
        let outcome = await conversation.loadEarlier()
        XCTAssertEqual(outcome, .failed)
    }

    // MARK: - A page asked for quietly

    /// Refused, unreachable, broken, dropped, and an answer that is no page.
    private static let pageFailures: [(String, FakeChatClient.Responder)] = [
        ("refused", { _ in .refused(code: "internal", message: "No.") }),
        ("unreachable", { _ in .refused(code: ChatConversationModel.unreachableCode, message: "Away.") }),
        ("broken", { _ in throw FakeChatClient.Broken() }),
        ("no answer", { _ in throw FakeChatClient.Dropped() }),
        ("no page", { _ in .applied(.none) })
    ]

    func testAPageNobodyAskedForFailsWithoutANotice() async {
        conversation.store.apply(.snapshot(chat(61...62)))
        for notice in [nil, "Kept."] {
            for (why, failure) in Self.pageFailures {
                conversation.notice = notice
                client.respond(failure)
                let outcome = await conversation.loadEarlier(quietly: true)
                XCTAssertEqual(outcome, why == "unreachable" ? .offline : .failed, why)
                XCTAssertEqual(conversation.notice, notice, why)
            }
        }
    }

    /// After a quiet page, and with no word of a quiet one that follows.
    func testTheReadersOwnPageTellsOfItsFailure() async {
        conversation.store.apply(.snapshot(chat(61...62)))
        client.respond { _ in .refused(code: "internal", message: "No.") }
        await conversation.loadEarlier(quietly: true)
        XCTAssertNil(conversation.notice)
        client.respond { _ in .refused(code: "internal", message: "No.") }
        await conversation.loadEarlier()
        XCTAssertEqual(conversation.notice, "No.")

        conversation.notice = nil
        client.respond { _ in .refused(code: "internal", message: "No.") }
        await conversation.loadEarlier(quietly: true)
        XCTAssertNil(conversation.notice, "the reader's page is over")
    }

    func testAPageTheReaderSharesTellsOfItsFailure() async {
        conversation.store.apply(.snapshot(chat(61...62)))
        for isReaderFirst in [false, true] {
            conversation.notice = nil
            let gate = Gate()
            client.respond { _ in
                await gate.wait()
                return .refused(code: "internal", message: "No.")
            }
            let first = Task { await conversation.loadEarlier(quietly: !isReaderFirst) }
            guard case .page? = await client.nextOp() else { return XCTFail("chat_page") }
            let asked = pagesAsked
            var second: Task<ChatEarlierOutcome, Never>?
            // From this signal to its wait for the page the second caller never leaves the main actor.
            await withCheckedContinuation { joins in
                second = Task { @MainActor in
                    joins.resume()
                    return await conversation.loadEarlier(quietly: isReaderFirst)
                }
            }
            await gate.release()
            let outcomes = await [first.value, second?.value]
            XCTAssertEqual(outcomes, [.failed, .failed])
            XCTAssertEqual(pagesAsked, asked, "one page for both")
            XCTAssertEqual(conversation.notice, "No.", "reader first: \(isReaderFirst)")
        }
    }

    /// The deadline ends a wait, not a search whose pages are answered.
    func testPagesAnsweredPastTheDeadlineStillFindTheHit() async {
        conversation.focusPatience = 30
        conversation.store.apply(.snapshot(chat(61...62)))
        let gate = Gate()
        respond(page: 41...60, gate: gate)
        respond(page: 21...40)
        conversation.focusMessageID = 30
        let search = Task { await conversation.followFocus() }
        guard case .page? = await client.nextOp() else { return XCTFail("chat_page") }
        await settle { clock.pendingSleeps == 1 }
        clock.advance(by: .seconds(31))
        for _ in 0..<20 { await Task.yield() }
        XCTAssertEqual(conversation.focusMessageID, 30)
        await gate.release()
        await search.value
        XCTAssertEqual(conversation.focusMessageID, 30)
        XCTAssertEqual(conversation.messages.first?.id, 21)
    }

    /// The page left at 0 s, the link dropped, the refusal came at 20 s: 10 s of the patience are left.
    func testAPageLostWithTheLinkLeavesTheRestOfThePatience() async {
        conversation.focusPatience = 30
        conversation.store.apply(.snapshot(chat(61...62)))
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return .refused(code: "unreachable", message: "Away")
        }
        conversation.focusMessageID = 50
        let search = Task { await conversation.followFocus() }
        guard case .page? = await client.nextOp() else { return XCTFail("chat_page") }
        await settle { clock.pendingSleeps == 1 }
        clock.advance(by: .seconds(20))
        conversation.reachability = .offline(reason: "Away")
        await gate.release()
        await search.value
        XCTAssertEqual(conversation.focusMessageID, 50, "it waits for the reconnect")
        await settle { clock.pendingSleeps == 1 }
        clock.advance(by: .seconds(9))
        for _ in 0..<20 { await Task.yield() }
        XCTAssertEqual(conversation.focusMessageID, 50)
        clock.advance(by: .seconds(1))
        await settle { conversation.focusMessageID == nil }
    }

    func testAWaitBegunAfterTheDeadlineEndsAtOnce() async {
        conversation.focusPatience = 30
        conversation.store.apply(.snapshot(chat(61...62)))
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return .refused(code: "unreachable", message: "Away")
        }
        conversation.focusMessageID = 50
        let search = Task { await conversation.followFocus() }
        guard case .page? = await client.nextOp() else { return XCTFail("chat_page") }
        await settle { clock.pendingSleeps == 1 }
        clock.advance(by: .seconds(30))
        await settle { clock.pendingSleeps == 0 }
        for _ in 0..<20 { await Task.yield() }
        conversation.reachability = .offline(reason: "Away")
        await gate.release()
        await search.value
        XCTAssertNil(conversation.focusMessageID)
    }

    /// The same hit chosen again while it waits: nothing `focusKey` holds changes, so no `followFocus` runs.
    func testTheSameHitChosenAgainGetsAFullPatience() async {
        conversation.focusPatience = 30
        conversation.store.apply(.keptCopy(chat(31...40)))
        conversation.focusMessageID = 50
        await conversation.followFocus()
        await settle { clock.pendingSleeps == 1 }
        clock.advance(by: .seconds(20))
        conversation.focusMessageID = 50
        // The old sleep ends cancelled and the new one starts.
        for _ in 0..<20 { await Task.yield() }
        XCTAssertEqual(clock.pendingSleeps, 1)
        clock.advance(by: .seconds(29))
        for _ in 0..<20 { await Task.yield() }
        XCTAssertEqual(conversation.focusMessageID, 50)
        clock.advance(by: .seconds(1))
        await settle { conversation.focusMessageID == nil }
    }

    /// The copy holds a page of a branch the Mac has left, and the page before it is empty: each round would be
    /// answered on the spot, so a second one never ends.
    func testAHeldPageThenAnEmptyOneOfAKeptCopyWaitsForTheMacsFeed() async {
        conversation.focusPatience = 30
        conversation.focusMessageID = 30
        conversation.store.apply(.keptCopy(chat(61...62)))
        for _ in 0..<3 {
            respond(page: 41...60)
            client.respond { _ in .applied(.page(ChatPage(messages: [], hasMore: false))) }
        }
        await conversation.followFocus()
        XCTAssertEqual(conversation.focusMessageID, 30, "the copy judges nothing")
        XCTAssertEqual(pagesAsked, 2)
        // The view's own task, started by the first id our paging moved; then the copy sent again.
        await conversation.followFocus()
        conversation.store.apply(.keptCopy(chat(61...62)))
        await conversation.followFocus()
        XCTAssertEqual(conversation.focusMessageID, 30)
        XCTAssertEqual(pagesAsked, 2, "no news from the Mac")
        conversation.store.apply(.snapshot(chat(25...70)))
        await conversation.followFocus()
        XCTAssertEqual(conversation.focusMessageID, 30, "found")
        XCTAssertEqual(pagesAsked, 2)
    }

    /// On the phone the feed of the branch the Mac went to may be on its way: the bound waits for it.
    func testAHeldPageThenAnEmptyOneOfAPhonesFeedWaitsForTheNextFeed() async {
        conversation.focusPatience = 30
        conversation.focusMessageID = 30
        conversation.store.apply(.snapshot(chat(61...62)))
        for _ in 0..<5 {
            respond(page: 41...60)
            client.respond { _ in .applied(.page(ChatPage(messages: [], hasMore: false))) }
        }
        await conversation.followFocus()
        XCTAssertEqual(conversation.focusMessageID, 30)
        XCTAssertEqual(pagesAsked, 4)
        await conversation.followFocus()
        XCTAssertEqual(pagesAsked, 4, "no news from the Mac")
        conversation.store.apply(.snapshot(chat(25...70)))
        await conversation.followFocus()
        XCTAssertEqual(conversation.focusMessageID, 30, "found")
        XCTAssertEqual(pagesAsked, 4)
    }

    /// Each snapshot takes the message its page was asked before away: no page was empty, so nothing is counted.
    func testSnapshotsDuringThePagesDoNotGiveTheHitUp() async {
        conversation.focusMessageID = 50
        conversation.store.apply(.snapshot(chat(61...62)))
        let snapshots: [ClosedRange<Int64>] = [71...72, 61...62, 71...72, 61...62]
        let gates = snapshots.map { _ in Gate() }
        gates.forEach { respond(page: 1...2, gate: $0) }
        respond(page: 41...60)
        let search = Task { await conversation.followFocus() }
        for (gate, snapshot) in zip(gates, snapshots) {
            guard case .page? = await client.nextOp() else { return XCTFail("chat_page") }
            conversation.store.apply(.snapshot(chat(snapshot)))
            await gate.release()
        }
        await search.value
        XCTAssertEqual(conversation.focusMessageID, 50)
        XCTAssertEqual(conversation.messages.first?.id, 41)
        XCTAssertEqual(pagesAsked, 5)
    }

    /// The second hit's own call finds the first one's running and leaves the search to it.
    func testAHitChosenDuringAnothersPageIsSearchedForWhenThatPageFails() async {
        conversation.store.apply(.snapshot(chat(61...62)))
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return .refused(code: "no_answer", message: "Try again.")
        }
        respond(page: 41...60)
        conversation.focusMessageID = 50
        let search = Task { await conversation.followFocus() }
        guard case .page? = await client.nextOp() else { return XCTFail("chat_page") }
        conversation.focusMessageID = 45
        await conversation.followFocus()
        XCTAssertEqual(pagesAsked, 1)
        await gate.release()
        await search.value
        XCTAssertEqual(conversation.focusMessageID, 45)
        XCTAssertEqual(conversation.messages.first?.id, 41, "its page is loaded")
        XCTAssertEqual(pagesAsked, 2)
    }

    /// The same under the Mac's own feed, which has nothing more to wait for: one more try, then the hit is given up.
    func testAHeldPageThenAnEmptyOneOfTheMacsFeedGivesTheHitUp() async {
        conversation.focusMessageID = 30
        conversation.store.apply(.snapshot(chat(61...62)))
        for _ in 0..<5 {
            respond(page: 41...60)
            client.respond { _ in .applied(.page(ChatPage(messages: [], hasMore: false))) }
        }
        await conversation.followFocus()
        XCTAssertNil(conversation.focusMessageID)
        XCTAssertEqual(pagesAsked, 4)
    }

    /// The wait for the Mac's feed ran for 20 s, then the feed came and is paged back from.
    func testAPageAfterAWaitIsNotCutByThePatience() async {
        conversation.focusPatience = 30
        conversation.focusMessageID = 50
        conversation.store.apply(.keptCopy(chat(31...40)))
        await conversation.followFocus()
        await settle { clock.pendingSleeps == 1 }
        clock.advance(by: .seconds(20))
        conversation.store.apply(.snapshot(chat(61...62)))
        let gate = Gate()
        respond(page: 41...60, gate: gate)
        let search = Task { await conversation.followFocus() }
        guard case .page? = await client.nextOp() else { return XCTFail("chat_page") }
        clock.advance(by: .seconds(11))
        for _ in 0..<20 { await Task.yield() }
        XCTAssertEqual(conversation.focusMessageID, 50)
        await gate.release()
        await search.value
        XCTAssertEqual(conversation.messages.first?.id, 41)
    }

    /// The phone's saved copy is of a branch the Mac has left: its page comes back empty.
    func testAnEmptyPageOfAKeptCopyWaitsForTheMacsFeed() async {
        for macAnswers in [true, false] {
            conversation = ChatConversationModel(client: client, conversationID: 7, clock: clock)
            conversation.focusPatience = 30
            conversation.focusMessageID = 50
            conversation.store.apply(.keptCopy(chat(61...62)))
            client.respond { _ in .applied(.page(ChatPage(messages: [], hasMore: false))) }
            await conversation.followFocus()
            XCTAssertEqual(conversation.focusMessageID, 50, "the copy judges nothing")
            if macAnswers {
                conversation.store.apply(.snapshot(chat(45...70)))
                await conversation.followFocus()
                XCTAssertEqual(conversation.focusMessageID, 50, "found")
                XCTAssertEqual(pagesAsked, 1)
                // The feed went to it.
                conversation.focusMessageID = nil
                await settle { clock.pendingSleeps == 0 }
            } else {
                await settle { clock.pendingSleeps == 1 }
                clock.advance(by: .seconds(30))
                await settle { conversation.focusMessageID == nil }
                XCTAssertNil(conversation.focusMessageID, "no feed within the patience")
            }
        }
    }

    /// The Mac's feed came while the copy's page was on its way: the feed's own first message is paged back from.
    func testAFeedThatComesDuringTheCopysPageJudgesAgain() async {
        conversation.focusPatience = 30
        conversation.focusMessageID = 50
        conversation.store.apply(.keptCopy(chat(61...62)))
        let gate = Gate()
        client.respond { _ in
            await gate.wait()
            return .applied(.page(ChatPage(messages: [], hasMore: false)))
        }
        respond(page: 41...60)
        let search = Task { await conversation.followFocus() }
        guard case .page? = await client.nextOp() else { return XCTFail("chat_page") }
        conversation.store.apply(.snapshot(chat(61...70)))
        await gate.release()
        await search.value
        XCTAssertEqual(conversation.focusMessageID, 50)
        XCTAssertEqual(conversation.messages.first?.id, 41)
    }

    func testAPageWithNothingNewLeadsNowhere() async {
        conversation.store.apply(.snapshot(chat(61...62)))
        respond(page: 61...62)
        let outcome = await conversation.loadEarlier()
        XCTAssertEqual(outcome, .replaced)
        XCTAssertEqual(conversation.messages.map(\.id), [61, 62])
    }

    func testNothingLoadedHasNoPage() async {
        conversation.store.apply(.snapshot(ChatFeed(conversation: chat(1...1).conversation, messages: [], hasMore: true)))
        let outcome = await conversation.loadEarlier()
        XCTAssertEqual(outcome, .nothing)
        XCTAssertEqual(pagesAsked, 0)
    }

    /// Lets the model's tasks run until `isDone`, a bounded number of turns.
    private func settle(_ isDone: () -> Bool) async {
        for _ in 0..<200 where !isDone() { await Task.yield() }
        XCTAssertTrue(isDone())
    }

    func testTheReadKeyMovesWhenAStreamingReplyCompletes() async {
        let user = ChatUIFixtures.message(3, role: "user", text: "Why?")
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(messages: [
            ChatUIFixtures.message(2, text: "Hi."), user, ChatUIFixtures.message(4, status: ChatMessageStatus.pending)
        ])))
        XCTAssertEqual(conversation.readKey.messageID, 2, "a streaming reply is not read yet")
        conversation.store.apply(.snapshot(ChatUIFixtures.feed(messages: [
            ChatUIFixtures.message(2, text: "Hi."), user, ChatUIFixtures.message(4, text: "Because.")
        ])))
        XCTAssertEqual(conversation.readKey.messageID, 4, "the same reply, now complete, changes the key so the read runs again")
        await conversation.markRead()
        XCTAssertEqual(client.ops.last, .read(conversationID: 7, messageID: 4))
    }

    func testTheReadKeyMovesOnReconnectSoASkippedReadIsSent() async {
        conversation.reachability = .unavailable
        let offline = conversation.readKey
        await conversation.markRead()
        XCTAssertTrue(client.ops.isEmpty, "no read while unreachable")
        conversation.reachability = .connected
        XCTAssertNotEqual(conversation.readKey, offline, "reconnecting re-runs the read")
        await conversation.markRead()
        XCTAssertEqual(client.ops.last, .read(conversationID: 7, messageID: 2))
    }

    /// Decision 455 (#3456): while the feed holds the read (it opened above the end), the newest reply stays unread;
    /// once the reader reaches the end the key moves and the read goes out. The feed tells it through the context.
    func testAReadHeldByTheFeedWaitsForTheEnd() async {
        let context = conversation.feedContext(composer: composer, partActions: ChatPartActions())
        context.onReadHold?(true)
        XCTAssertTrue(conversation.holdsRead)
        let held = conversation.readKey
        await conversation.markRead()
        XCTAssertTrue(client.ops.isEmpty, "no read above the end")
        context.onReadHold?(false)
        XCTAssertNotEqual(conversation.readKey, held, "reaching the end re-runs the read")
        await conversation.markRead()
        XCTAssertEqual(client.ops.last, .read(conversationID: 7, messageID: 2))
    }

    func testFixedTextLeavesTheDraftAlone() async {
        composer.draft = "my own words"
        await composer.sendFixed("Please try again.")
        XCTAssertEqual(turnRequest(client.ops.first)?.text, "Please try again.")
        XCTAssertEqual(composer.draft, "my own words")
    }
}
