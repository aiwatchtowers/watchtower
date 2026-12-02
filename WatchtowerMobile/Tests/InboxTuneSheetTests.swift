import ChatUI
import ChatWire
import WatchtowerInterface
import WatchtowerKit
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The Tune sheet on the iPhone (inbox redesign spec, "Phone Tune over the hub"): `TuneChatClient` over the Tune
/// kinds and the `tune_feed` record, the button's gate, the proposals strip through the Inbox's own approval card,
/// and every refusal leaving the owner's text in the composer.
@MainActor
final class InboxTuneSheetTests: XCTestCase {
    private var sleeper: TickSleeper!
    private var recorder: RecordingChatSender!
    private let now = Date()
    private static let phone = "PHONE-0000-4000-8000-000000000001"
    private static let otherPhone = "PHONE-0000-4000-8000-000000000002"

    override func setUp() async throws {
        sleeper = TickSleeper()
        recorder = RecordingChatSender()
    }

    override func tearDown() async throws {
        sleeper.cancelAll()
    }

    // MARK: - Helpers

    private func applied(_ index: Int, _ kind: ActionKind, _ result: [String: JSONValue]) -> ActionRequestPayload {
        var echo = ActionRequestPayload(id: RecordingChatSender.actionID(index), kind: kind, entityID: nil, createdAt: ChatFixture.now)
        echo.status = .applied
        echo.result = result
        return echo
    }

    private func refuse(_ center: ChatsCenter, _ index: Int, _ reason: ActionReason?, _ message: String) {
        var snapshot = center.snapshot
        snapshot.failures[RecordingChatSender.actionID(index)] = ChatActionFailure(reason: reason, message: message)
        center.apply(snapshot)
    }

    private func publish(_ center: ChatsCenter, _ conversation: Int64, _ tune: TuneFeed) {
        var snapshot = center.snapshot
        snapshot.tuneFeeds[conversation] = tune
        center.apply(snapshot)
    }

    private static func tune(
        _ conversation: Int64 = 3,
        messages: [ChatFeed.Message] = [],
        running: Bool = false,
        stoppable: Bool = false,
        turnID: String? = nil,
        startedBy: String? = nil,
        proposals: [TuneFeed.Proposal] = []
    ) -> TuneFeed {
        TuneFeed(
            feed: ChatFeed(conversation: .init(id: conversation, title: "Tune"), messages: messages),
            running: running, stoppable: stoppable, turnID: turnID, startedBy: startedBy, proposals: proposals, notice: nil, more: false
        )
    }

    /// A Tune screen over the center, the hub answering (or the gate given), its conversation started.
    private func screen(
        _ center: ChatsCenter, gate: ChatsGateModel = ChatsGateModel(ChatFixture.inputs())
    ) -> (TuneChatClient, ChatConversationModel, ChatComposerModel) {
        let (client, conversation, composer) = center.tune(folderID: 7, deviceID: Self.phone)
        client.setGate(gate)
        conversation.start()
        addTeardownBlock { @MainActor in conversation.stop() }
        return (client, conversation, composer)
    }

    /// A screen already on Tune chat 3.
    private func openedScreen(_ center: ChatsCenter) async throws -> (TuneChatClient, ChatConversationModel, ChatComposerModel) {
        let made = screen(center)
        made.1.adopt(3)
        try await pollBounded({ made.1.reachability == .connected }, "connected")
        return made
    }

    private func sendTurn(_ center: ChatsCenter, _ composer: ChatComposerModel, _ text: String) async throws -> Task<Bool, Never> {
        composer.draft = text
        let send = Task { await composer.send() }
        try await pollBounded({ ((try? self.recorder.params(TuneTurnParams.self)) ?? []).count == 1 }, "tune_turn sent")
        return send
    }

    /// The 1-based send index of the `tune_turn` (its action id), feed requests sent around it.
    private func turnIndex() throws -> Int {
        try XCTUnwrap(recorder.sent.firstIndex { $0.kind == .tuneTurn }) + 1
    }

    private func feedWithApproval(tool: String, status: String = "pending") -> Feed {
        var feed = DemoSeed.Inbox.feed(now: now)
        if let index = feed.cards.firstIndex(where: { $0.id == DemoSeed.Inbox.slackProposal }) {
            feed.cards[index].approval?.tool = tool
            feed.cards[index].approval?.status = status
        }
        return feed
    }

    private static let routeProposal = TuneFeed.Proposal(actionID: 101, tool: "propose_inbox_route", status: "pending", messageID: 2)

    // MARK: - Start

    func testSheetStartsInboxTuningConversation() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let (_, conversation, composer) = screen(center)
        try await pollBounded({ conversation.reachability == .connected }, "connected")
        let open = Task { await composer.prepareConversation() }
        try await pollBounded({ ((try? self.recorder.params(TuneStartParams.self)) ?? []).count == 1 }, "tune_start sent")
        let start = try XCTUnwrap(try recorder.params(TuneStartParams.self).first)
        XCTAssertEqual(start.folderID, 7, "the open folder's id")
        XCTAssertFalse(start.new, "reuses the newest Tune chat")
        center.receiveApplied(applied(1, .tuneStart, ["conversation_id": .integer(3)]))
        let opened = await open.value
        XCTAssertEqual(opened, 3)
        XCTAssertEqual(conversation.conversationID, 3)
        let watches = { ((try? self.recorder.params(TuneFeedRequestParams.self)) ?? []).contains { $0.conversationID == 3 } }
        try await pollBounded(watches, "the sheet watches its record")
        XCTAssertEqual(try recorder.params(TuneFeedRequestParams.self).first?.purpose, .open)
        XCTAssertTrue(try recorder.params(ChatNewParams.self).isEmpty, "never the main chat's chat_new")
    }

    // MARK: - Proposals

    func testRouteProposalApprovesOnThePhone() async throws {
        let hub = FakeInboxHub(feed: feedWithApproval(tool: "propose_inbox_route"))
        let inbox = try await startedInboxCenter(hub)
        let rows = InboxTuneProposals.rows([Self.routeProposal], inbox: inbox)
        guard case let .card(card)? = rows.first else { return XCTFail("the proposal's Needs approval card: \(rows)") }
        let services = InboxApprovalCard.services(center: inbox, card: card, grants: .all, hubAway: false, hubName: "Acme Mac", now: now)
        let action = ChatAgentAction(inboxCard: card)
        XCTAssertEqual(services.state?(action)?.canAnswer, true)
        services.decide(action, .approve(patch: nil))
        try await pollBounded({ hub.requests.count == 1 }, "inbox.act sent")
        let sent = try XCTUnwrap(hub.requests.first)
        XCTAssertEqual(sent.target, "a101")
        XCTAssertEqual(sent.verb, .approval)
        XCTAssertEqual(sent.params.approvalVerb, .approve)
        XCTAssertTrue(recorder.sent.isEmpty, "no chat action decides it")
    }

    func testSaveAutomationSaysApproveOnTheMac() async throws {
        let hub = FakeInboxHub(feed: feedWithApproval(tool: "save_automation"))
        let inbox = try await startedInboxCenter(hub)
        let proposal = TuneFeed.Proposal(actionID: 101, tool: "save_automation", status: "pending", messageID: 2)
        guard case let .card(card)? = InboxTuneProposals.rows([proposal], inbox: inbox).first else { return XCTFail("its card") }
        let services = InboxApprovalCard.services(center: inbox, card: card, grants: .all, hubAway: false, hubName: "Acme Mac", now: now)
        let action = ChatAgentAction(inboxCard: card)
        XCTAssertEqual(services.state?(action)?.approveNote, TowerText.openDraftOnYourMac)
        services.decide(action, .approve(patch: nil))
        for _ in 0..<50 { await Task.yield() }
        XCTAssertTrue(hub.requests.isEmpty, "a draft is never approved from the phone")
    }

    func testNoPermissionsGrantSaysApproveOnTheMac() async throws {
        let hub = FakeInboxHub(feed: feedWithApproval(tool: "propose_inbox_route"))
        let inbox = try await startedInboxCenter(hub)
        guard case let .card(card)? = InboxTuneProposals.rows([Self.routeProposal], inbox: inbox).first else { return XCTFail("its card") }
        let noGrant = Grants(permissions: false, typing: true)
        let services = InboxApprovalCard.services(center: inbox, card: card, grants: noGrant, hubAway: false, hubName: "Acme Mac", now: now)
        let action = ChatAgentAction(inboxCard: card)
        XCTAssertEqual(services.state?(action)?.approveNote, "Approve on the Mac")
        XCTAssertEqual(services.state?(action)?.canAnswer, true, "Decline stays live")
        services.decide(action, .reject)
        try await pollBounded({ hub.requests.count == 1 }, "Decline sent")
        XCTAssertEqual(hub.requests.first?.params.approvalVerb, .reject)
    }

    func testDecidedOnTheMacShowsTheOutcome() async throws {
        // Decided on the Mac: the Needs approval card is gone from the Inbox, the record carries the outcome.
        var feed = DemoSeed.Inbox.feed(now: now)
        feed.cards.removeAll { $0.id == DemoSeed.Inbox.slackProposal }
        let inbox = try await startedInboxCenter(FakeInboxHub(feed: feed))
        let decided = TuneFeed.Proposal(actionID: 101, tool: "propose_inbox_route", status: "applied", messageID: 2)
        XCTAssertEqual(InboxTuneProposals.rows([decided], inbox: inbox), [.status("Route rule · Done")])
        let rejected = TuneFeed.Proposal(actionID: 101, tool: "propose_inbox_route", status: "rejected", messageID: 2)
        XCTAssertEqual(InboxTuneProposals.rows([rejected], inbox: inbox), [.status("Route rule · Rejected")])
    }

    func testProposalNotInTheInboxShowsItsStatus() async throws {
        let inbox = try await startedInboxCenter(FakeInboxHub(feed: DemoSeed.Inbox.feed(now: now)))
        let cut = TuneFeed.Proposal(actionID: 999, tool: "save_automation", status: "pending", messageID: 2)
        let other = TuneFeed.Proposal(actionID: 998, tool: "propose_thing", status: "pending", messageID: 1)
        XCTAssertEqual(InboxTuneProposals.rows([other, cut], inbox: inbox), [
            .status("propose_thing · Awaiting your approval"), .status("Automation · Awaiting your approval")
        ], "oldest first, the record's order")
    }

    // MARK: - Sends

    func testBusyKeepsTheTextAndSaysWhy() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let (_, _, composer) = try await openedScreen(center)
        let send = try await sendTurn(center, composer, "Why is this card in Needs reply?")
        let turn = try XCTUnwrap(try recorder.params(TuneTurnParams.self).first)
        XCTAssertEqual(turn.conversationID, 3)
        XCTAssertEqual(turn.text, "Why is this card in Needs reply?")
        refuse(center, try turnIndex(), .conversationBusy, "This chat is already answering. Wait for it or stop it.")
        let sent = await send.value
        XCTAssertFalse(sent)
        XCTAssertEqual(composer.draft, "Why is this card in Needs reply?", "the text stays")
        XCTAssertEqual(composer.line, "This chat is already answering. Wait for it or stop it.", "the hub's own reason")
    }

    func testFailedStartKeepsTheText() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let (_, _, composer) = try await openedScreen(center)
        let send = try await sendTurn(center, composer, "Move the noisy channel")
        refuse(center, try turnIndex(), .writeFailed, "Your Mac couldn't start this reply")
        let sent = await send.value
        XCTAssertFalse(sent)
        XCTAssertEqual(composer.draft, "Move the noisy channel")
        XCTAssertEqual(composer.line, "Your Mac couldn't start this reply")
    }

    func testAppliedTurnEmptiesTheComposer() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let (_, _, composer) = try await openedScreen(center)
        let send = try await sendTurn(center, composer, "Hi")
        XCTAssertEqual(try recorder.params(TuneTurnParams.self).first?.clientKey.isEmpty, false)
        center.receiveApplied(applied(try turnIndex(), .tuneTurn, [
            "conversation_id": .integer(3), "turn_id": .string("hub-k"), "owner_message_id": .integer(40), "already": .bool(false)
        ]))
        let sent = await send.value
        XCTAssertTrue(sent)
        XCTAssertEqual(composer.draft, "")
    }

    func testOfflineHoldsSendAndKeepsTheText() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let away = ChatsGateModel(ChatFixture.inputs(mac: .asleep(lastSeen: ChatFixture.now)))
        let (_, conversation, composer) = screen(center, gate: away)
        conversation.adopt(3)
        composer.hold = InboxTuneSheet.hold(gate: away, host: .mac)
        XCTAssertEqual(composer.hold, "Waiting for your Mac…")
        composer.draft = "Keep this"
        let sent = await composer.send()
        XCTAssertFalse(sent)
        XCTAssertEqual(composer.draft, "Keep this")
        XCTAssertFalse(recorder.sent.contains { $0.kind == .tuneTurn }, "nothing queued while the Mac is away")
        XCTAssertNil(InboxTuneSheet.hold(gate: ChatsGateModel(ChatFixture.inputs()), host: .mac))
    }

    // MARK: - The record

    func testReconnectShowsTheFinishedReply() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let (client, conversation, _) = try await openedScreen(center)
        publish(center, 3, Self.tune(messages: [
            ChatFixture.message(1, "user", "Hi"), ChatFixture.message(2, "assistant", "Work", status: "pending")
        ], running: true))
        try await pollBounded({ conversation.messages.count == 2 }, "the running reply shows")
        client.setGate(ChatsGateModel(ChatFixture.inputs(mac: .asleep(lastSeen: ChatFixture.now))))
        let asked = try recorder.params(TuneFeedRequestParams.self).count
        client.setGate(ChatsGateModel(ChatFixture.inputs()))
        try await pollBounded({ ((try? self.recorder.params(TuneFeedRequestParams.self)) ?? []).count == asked + 1 }, "asked again on reconnect")
        publish(center, 3, Self.tune(messages: [
            ChatFixture.message(1, "user", "Hi"), ChatFixture.message(2, "assistant", "Done: moved it.")
        ]))
        try await pollBounded({ conversation.messages.last?.text == "Done: moved it." }, "the finished reply")
        XCTAssertFalse(conversation.isTurnRunning)
    }

    func testSheetClosedMidStreamReopensOnTheResult() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let (_, first, _) = try await openedScreen(center)
        publish(center, 3, Self.tune(messages: [ChatFixture.message(2, "assistant", "Wor", status: "pending")], running: true))
        try await pollBounded({ first.messages.count == 1 }, "streaming")
        first.stop()
        // The reply ends while the sheet is closed; the record keeps it.
        publish(center, 3, Self.tune(messages: [ChatFixture.message(2, "assistant", "Work done.")]))
        let (_, second, _) = try await openedScreen(center)
        try await pollBounded({ second.messages.first?.text == "Work done." }, "reopened on the result")
        XCTAssertFalse(second.isTurnRunning)
    }

    func testStopOnlyForThePhonesOwnTurn() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let (_, conversation, _) = try await openedScreen(center)
        let pending = [ChatFixture.message(2, "assistant", "…", status: "pending")]
        publish(center, 3, Self.tune(messages: pending, running: true, stoppable: true, turnID: "hub-a", startedBy: Self.phone))
        try await pollBounded({ conversation.canStop }, "Stop on this phone's turn")
        XCTAssertEqual(conversation.runningTurnID, "hub-a")
        let stop = Task { await conversation.cancelTurn() }
        try await pollBounded({ ((try? self.recorder.params(TuneCancelParams.self)) ?? []).count == 1 }, "tune_cancel sent")
        XCTAssertEqual(try recorder.params(TuneCancelParams.self).first, TuneCancelParams(conversationID: 3, turnID: "hub-a"))
        let cancelIndex = try XCTUnwrap(recorder.sent.firstIndex { $0.kind == .tuneCancel }) + 1
        center.receiveApplied(applied(cancelIndex, .tuneCancel, ["already": .bool(false)]))
        await stop.value
        XCTAssertNil(conversation.notice, "applied")

        publish(center, 3, Self.tune(messages: pending, running: true, stoppable: true, turnID: "hub-b", startedBy: Self.otherPhone))
        try await pollBounded({ conversation.feed?.conversation.lease?.turnID.isEmpty == true }, "another phone's turn")
        XCTAssertTrue(conversation.isTurnRunning)
        XCTAssertFalse(conversation.canStop, "another phone's turn: no Stop")
        publish(center, 3, Self.tune(messages: pending + [ChatFixture.message(3, "user", "x")], running: true))
        try await pollBounded({ conversation.messages.count == 2 }, "a Mac turn")
        XCTAssertTrue(conversation.isTurnRunning)
        XCTAssertFalse(conversation.canStop, "a Mac turn: no Stop")
    }

    // MARK: - The button and the grant

    func testOlderMacHidesTune() {
        let grant = ChatFixture.grant(chat: true, device: Self.phone)
        XCTAssertFalse(InboxTune.showsButton(heartbeat: ChatFixture.heartbeat(), grant: grant), "no inbox_tune: an older Mac")
        XCTAssertTrue(InboxTune.showsButton(heartbeat: Self.tuneHeartbeat(), grant: grant))
        XCTAssertFalse(InboxTune.showsButton(heartbeat: nil, grant: grant))
    }

    func testHiddenWithoutThisPhonesChatGrant() {
        XCTAssertFalse(InboxTune.showsButton(heartbeat: Self.tuneHeartbeat(), grant: ChatFixture.grant(chat: false, device: Self.phone)))
    }

    func testHiddenWithoutAGrantRecord() {
        XCTAssertFalse(InboxTune.showsButton(heartbeat: Self.tuneHeartbeat(), grant: nil))
        XCTAssertFalse(InboxTune.contentAllowed(grant: nil))
    }

    func testRevokeWhileOpenHidesTheContent() {
        XCTAssertTrue(InboxTune.contentAllowed(grant: ChatFixture.grant(chat: true, device: Self.phone)))
        XCTAssertFalse(InboxTune.contentAllowed(grant: ChatFixture.grant(chat: false, device: Self.phone)))
    }

    private static func tuneHeartbeat() -> HeartbeatPayload {
        HeartbeatPayload(
            updatedAt: ChatFixture.now, appVersion: "1.0", hubID: "hub", macName: "Acme Mac", flavor: .default,
            lastPublishAt: nil, lastRelayAt: nil, relayBacklog: 0, accounts: [],
            enabledAt: ChatFixture.now, ownerUser: "", sharing: .none, hubKind: nil,
            capabilities: HeartbeatCapabilities(chat: "on", inboxTune: "on")
        )
    }

    // MARK: - Ops the Tune kinds do not carry

    func testUnsupportedOpsSendNothing() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let (client, _, _) = try await openedScreen(center)
        let before = recorder.sent.count
        let ops: [ChatOperation] = [
            .turn(ChatTurnRequest(conversationID: 3, mode: .regenerate, messageID: 2, text: "", clientKey: "k1")),
            .turn(ChatTurnRequest(conversationID: 3, mode: .edit, messageID: 1, text: "x", clientKey: "k2")),
            .turn(ChatTurnRequest(conversationID: 3, mode: .retry, messageID: 2, text: "", clientKey: "k3")),
            .page(conversationID: 3, beforeMessageID: 5), .search(query: "x"), .read(conversationID: 3, messageID: 2),
            .branchSelect(messageID: 2), .manage(conversationID: 3, op: .rename, title: "x", projectID: nil),
            .entitySearch(query: "a", kinds: []), .skillsList, .attachDiscard(conversationID: 3, attachmentID: 1),
            .cancel(conversationID: 3, turnID: "hub-nobody")
        ]
        for op in ops {
            guard case let .refused(code, _) = try await client.send(op) else { return XCTFail("\(op) applied") }
            XCTAssertEqual(code, "unsupported", "\(op)")
        }
        XCTAssertEqual(recorder.sent.count, before, "nothing sent")
    }

    // MARK: - Remember marks

    private func rememberPart(_ outcome: String, fallback: String) -> ChatPart {
        ChatPart(kind: ChatPartKind.rememberMark,
                 payload: .object(["rule": .string("keep replies short"), "outcome": .string(outcome)]),
                 fallback: ChatPartFallback(text: fallback))
    }

    func testRememberMarkShows() {
        let part = rememberPart("added", fallback: "Remembered for all chats: keep replies short")
        XCTAssertEqual(ChatPartRegistry.rememberLine(part), "Remembering for all chats: keep replies short")
        XCTAssertFalse(part.fallback.actions.contains { $0.label.localizedCaseInsensitiveContains("undo") }, "no Undo on the phone")
    }

    func testRefusedRememberShowsItsLabel() {
        let part = rememberPart("too_long", fallback: "Instructions are full — 4000 characters")
        XCTAssertEqual(ChatPartRegistry.rememberLine(part), "Instructions are full — 4000 characters")
    }
}
