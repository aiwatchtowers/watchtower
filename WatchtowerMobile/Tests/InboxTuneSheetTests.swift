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

    /// The hub serving Tune to this phone, allowed chat.
    nonisolated private static func inputs(
        mac: MacReachability = .online,
        grant: DeviceGrant? = ChatFixture.grant(chat: true, device: phone),
        heartbeat: HeartbeatPayload? = tuneHeartbeat()
    ) -> ChatsGateInputs {
        ChatFixture.inputs(heartbeat: heartbeat, grant: grant, mac: mac)
    }

    /// A Tune sheet's session over the center, on screen, following `inputs`.
    private func session(_ center: ChatsCenter, inputs: ChatsGateInputs = inputs()) -> InboxTuneSession {
        let session = center.tuneSession(folderID: 7, deviceID: Self.phone)
        session.setVisible(true)
        session.follow(inputs)
        addTeardownBlock { @MainActor in session.setVisible(false) }
        return session
    }

    /// A sheet on Tune chat 3: its `tune_start` answered.
    private func openedSession(_ center: ChatsCenter) async throws -> InboxTuneSession {
        let made = session(center)
        let before = recorder.sent.count
        let started = { self.recorder.sent.indices.last { $0 >= before && self.recorder.sent[$0].kind == .tuneStart } }
        try await pollBounded({ started() != nil }, "tune_start sent")
        center.receiveApplied(applied(try XCTUnwrap(started()) + 1, .tuneStart, ["conversation_id": .integer(3)]))
        try await pollBounded({ made.conversation.conversationID == 3 && made.conversation.reachability == .connected }, "on chat 3")
        try await pollBounded({ made.client.repeating == [3] && self.recorder.sent.dropFirst(before).contains { $0.kind == .tuneFeedRequest } },
                              "watching the record")
        return made
    }

    private func openedScreen(_ center: ChatsCenter) async throws -> (TuneChatClient, ChatConversationModel, ChatComposerModel) {
        let made = try await openedSession(center)
        return (made.client, made.conversation, made.composer)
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
        let made = session(center)
        let conversation = made.conversation
        try await pollBounded({ ((try? self.recorder.params(TuneStartParams.self)) ?? []).count == 1 }, "the sheet asks for its chat")
        let start = try XCTUnwrap(try recorder.params(TuneStartParams.self).first)
        XCTAssertEqual(start.folderID, 7, "the open folder's id")
        XCTAssertFalse(start.new, "reuses the newest Tune chat")
        made.follow(Self.inputs())
        XCTAssertEqual(try recorder.params(TuneStartParams.self).count, 1, "one start while it is on its way")
        center.receiveApplied(applied(1, .tuneStart, ["conversation_id": .integer(3)]))
        try await pollBounded({ conversation.conversationID == 3 }, "on the chat")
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

    /// A chat's built-in call held in a Tune turn draws the shared card (#2595): Allow always is `inbox.act` approve
    /// with `always`; without the `permissions` grant it says Approve on the Mac and sends nothing.
    func testBuiltinCallDrawsSharedCard() async throws {
        var feed = feedWithApproval(tool: BuiltinCallProposal.tool)
        let index = try XCTUnwrap(feed.cards.firstIndex { $0.id == DemoSeed.Inbox.slackProposal })
        feed.cards[index].approval?.argsDisplay = #"{"tool":"Bash","input":{"command":"git log -5"},"cwd":"/work/acme","#
            + #""always_label":"Allow always “git log”","reason":"runs a command"}"#
        feed.cards[index].approval?.argsComplete = true
        let hub = FakeInboxHub(feed: feed)
        let inbox = try await startedInboxCenter(hub)
        let proposal = TuneFeed.Proposal(actionID: 101, tool: BuiltinCallProposal.tool, status: "pending", messageID: 2)
        guard case let .card(card)? = InboxTuneProposals.rows([proposal], inbox: inbox).first else { return XCTFail("its card") }
        let action = ChatAgentAction(inboxCard: card)
        XCTAssertEqual(AgentActionCard.builtinButtons(for: action, proposal: BuiltinCallProposal(action: action), canAlways: true),
                       [.deny, .allowAlways("Allow always “git log”"), .allow])

        let older = InboxApprovalCard.services(center: inbox, card: card, grants: .all, hubAway: false, hubName: "Acme Mac", now: now)
        XCTAssertNil(older.approveAlways, "a hub without builtin_always is offered Allow and Deny only")

        let noGrant = Grants(permissions: false, typing: true)
        let off = InboxApprovalCard.services(center: inbox, card: card, grants: noGrant, hubAway: false, hubName: "Acme Mac", now: now,
                                             builtinAlways: true)
        XCTAssertEqual(off.state?(action)?.approveNote, "Approve on the Mac")
        off.approveAlways?(action)
        for _ in 0..<50 { await Task.yield() }
        XCTAssertTrue(hub.requests.isEmpty, "nothing goes without the grant")

        let services = InboxApprovalCard.services(center: inbox, card: card, grants: .all, hubAway: false, hubName: "Acme Mac", now: now,
                                                  builtinAlways: true)
        let always = try XCTUnwrap(services.approveAlways, "the shared card offers Allow always")
        always(action)
        try await pollBounded({ hub.requests.count == 1 }, "inbox.act sent")
        let sent = try XCTUnwrap(hub.requests.first)
        XCTAssertEqual(sent.params.approvalVerb, .approve)
        XCTAssertEqual(sent.params.always, true)
        XCTAssertEqual(TuneText.tool(BuiltinCallProposal.tool), "Built-in call")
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

    /// A Watchman chat's proposal the phone's Inbox does not hold yet (#2985: its `inbox_card` record lags the
    /// `tune_feed` one) is the card the proposal carries: Approve is `inbox.act` on its `a<id>`; once decided it is
    /// the status line in the owner's words.
    func testWatchmanProposalNotInTheInboxApprovesFromItsCard() async throws {
        var feed = feedWithApproval(tool: "watchman_instruction_set")
        let index = try XCTUnwrap(feed.cards.firstIndex { $0.id == DemoSeed.Inbox.slackProposal })
        var carried = feed.cards.remove(at: index)
        carried.approval?.title = "Change the instruction"
        let json = try XCTUnwrap(String(data: try JSONEncoder().encode(carried), encoding: .utf8))
        let hub = FakeInboxHub(feed: feed)
        let inbox = try await startedInboxCenter(hub)
        let proposal = TuneFeed.Proposal(actionID: 101, tool: "watchman_instruction_set", status: "pending", messageID: 2, card: json)
        XCTAssertNil(inbox.approvalCard(actionID: 101), "the Inbox has no card for it")
        guard case let .card(card)? = InboxTuneProposals.rows([proposal], inbox: inbox).first else {
            return XCTFail("the carried card")
        }
        XCTAssertEqual(card.approval?.title, "Change the instruction")
        let services = InboxApprovalCard.services(center: inbox, card: card, grants: .all, hubAway: false, hubName: "Acme Mac", now: now)
        let action = ChatAgentAction(inboxCard: card)
        XCTAssertEqual(services.state?(action)?.canAnswer, true)
        services.decide(action, .approve(patch: nil))
        try await pollBounded({ hub.requests.count == 1 }, "inbox.act sent")
        XCTAssertEqual(hub.requests.first?.target, "a101")
        XCTAssertEqual(hub.requests.first?.params.approvalVerb, .approve)
        XCTAssertEqual(hub.requests.first?.params.argsSHA256, carried.approval?.argsSHA256, "pinned by the args the owner saw")
        hub.transport.settle(actionID: "act-1", .applied(result: nil))
        try await pollBounded({ inbox.decidedHere.contains("a101") }, "the ok lands")
        hub.publish(feed)
        inbox.cardsPublished()
        await inbox.reload()
        XCTAssertFalse(inbox.hidden.isHidden("a101"), "the Inbox's hide forgot the row its feed leaves out")
        XCTAssertEqual(InboxTuneProposals.rows([proposal], inbox: inbox),
                       [.status("Change the instruction · Awaiting your approval")],
                       "decided here: the stale card never comes back while the chat's record still says pending")

        let decided = TuneFeed.Proposal(actionID: 101, tool: "watchman_instruction_set", status: "applied", messageID: 2, card: json)
        XCTAssertEqual(InboxTuneProposals.rows([decided], inbox: inbox), [.status("Change the instruction · Done")],
                       "a decided proposal never draws a stale card")
        let broken = TuneFeed.Proposal(actionID: 101, tool: "watchman_instruction_set", status: "pending", messageID: 2, card: "{")
        XCTAssertEqual(InboxTuneProposals.rows([broken], inbox: inbox), [.status("Change the instruction · Awaiting your approval")])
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
        let sent = try await finished(send)
        XCTAssertFalse(sent)
        XCTAssertEqual(composer.draft, "Why is this card in Needs reply?", "the text stays")
        XCTAssertEqual(composer.line, "This chat is already answering. Wait for it or stop it.", "the hub's own reason")
    }

    func testFailedStartKeepsTheText() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let (_, _, composer) = try await openedScreen(center)
        let send = try await sendTurn(center, composer, "Move the noisy channel")
        refuse(center, try turnIndex(), .writeFailed, "Your Mac couldn't start this reply")
        let sent = try await finished(send)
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
        let sent = try await finished(send)
        XCTAssertTrue(sent)
        XCTAssertEqual(composer.draft, "")
    }

    /// The applied `tune_turn` names the owner's message: the bubble waits for that row, so an older identical row
    /// (the echo came before the feed) does not take it, and Stop stays the record's.
    func testTheTuneBubbleWaitsForTheOwnerMessageTheEchoNamed() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let (_, conversation, composer) = try await openedScreen(center)
        let send = try await sendTurn(center, composer, "Hi")
        center.receiveApplied(applied(try turnIndex(), .tuneTurn, [
            "conversation_id": .integer(3), "turn_id": .string("hub-k"), "owner_message_id": .integer(7), "already": .bool(false)
        ]))
        let sent = try await finished(send)
        XCTAssertTrue(sent)
        XCTAssertEqual(composer.provisional?.userMessageID, 7)
        XCTAssertNil(conversation.runningTurnID, "the echo's turn id is not kept: Stop comes from the record")
        publish(center, 3, Self.tune(messages: [ChatFixture.message(3, "user", "Hi")]))
        try await pollBounded({ conversation.messages.count == 1 }, "the older row is in the feed")
        XCTAssertNotNil(composer.provisional, "an older row of the same words is not this send's")
        publish(center, 3, Self.tune(messages: [ChatFixture.message(3, "user", "Hi"), ChatFixture.message(7, "user", "Hi")]))
        try await pollBounded({ composer.provisional == nil }, "its own row takes the bubble")
    }

    func testOfflineHoldsSendAndKeepsTheText() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedSession(center)
        made.follow(Self.inputs(mac: .asleep(lastSeen: ChatFixture.now)))
        XCTAssertEqual(made.composer.hold, "Waiting for your Mac…", "the sheet's gate holds Send")
        made.composer.draft = "Keep this"
        let sent = await made.composer.send()
        XCTAssertFalse(sent)
        XCTAssertEqual(made.composer.draft, "Keep this")
        XCTAssertFalse(recorder.sent.contains { $0.kind == .tuneTurn }, "nothing queued while the Mac is away")
        made.follow(Self.inputs())
        XCTAssertNil(made.composer.hold, "back: Send is free again")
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
        try await finished(stop)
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

    func testRevokeWhileOpenHidesTheContent() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedSession(center)
        publish(center, 3, Self.tune(messages: [ChatFixture.message(1, "user", "Hi")]))
        try await pollBounded({ made.conversation.messages.count == 1 }, "the chat shows")
        made.follow(Self.inputs(grant: ChatFixture.grant(chat: false, device: Self.phone)))
        XCTAssertEqual(made.content, .blocked(title: ChatsGateModel.notAllowedTitle, line: ChatText.macAllowLine))
        XCTAssertTrue(made.conversation.messages.isEmpty, "nothing of the chat stays")
        made.follow(Self.inputs())
        XCTAssertEqual(made.content, .chat, "allowed again")
        try await pollBounded({ made.conversation.messages.count == 1 }, "the chat is back")
    }

    func testChatOffWhileOpenShowsTheChatOffState() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedSession(center)
        publish(center, 3, Self.tune(messages: [ChatFixture.message(1, "user", "Hi")]))
        try await pollBounded({ made.conversation.messages.count == 1 }, "the chat shows")
        // The policy turned chat off: the heartbeat offers no chat and no Tune.
        made.follow(Self.inputs(heartbeat: ChatFixture.heartbeat(chat: "off", reason: .policy)))
        guard case let .blocked(title, _) = made.content else { return XCTFail("still the chat") }
        XCTAssertEqual(title, ChatsGateModel.policyTitle)
        XCTAssertTrue(made.conversation.messages.isEmpty)
        // Chat on, but this Mac no longer serves Tune.
        made.follow(Self.inputs(heartbeat: ChatFixture.heartbeat()))
        XCTAssertEqual(made.content, .blocked(title: ChatsGateModel.unavailableTitle, line: ChatText.unavailableLine(.mac)))
    }

    func testTuneShowsOnAnEmptyInboxAndKeepsItsFolder() {
        let root = DemoSeed.Inbox.folder(DemoSeed.Inbox.rootID, .root, "Inbox", parent: nil, position: 0, count: 0)
        let empty = Feed(v: 1, builtAt: "", folders: [root], cards: [])
        XCTAssertEqual(InboxTune.buttonFolderID(feed: empty, filter: .all), DemoSeed.Inbox.rootID, "an empty Inbox is where Tune helps")
        XCTAssertNil(InboxTune.buttonFolderID(feed: nil, filter: .all), "not before the first read")
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = center.tuneSession(folderID: 4, deviceID: Self.phone)
        made.follow(Self.inputs())
        XCTAssertEqual(made.folderID, 4)
        XCTAssertEqual(made.client.folderID, 4, "the session keeps the folder it opened on")
    }

    nonisolated private static func tuneHeartbeat() -> HeartbeatPayload {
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

    private static let tuneFixture = URL(fileURLWithPath: #filePath)
        .deletingLastPathComponent() // Tests
        .deletingLastPathComponent() // WatchtowerMobile
        .deletingLastPathComponent()
        .appendingPathComponent("WatchtowerKit/Tests/Fixtures/chat/tune.json")

    /// The fixture's `tune_feed`, its remember outcome and line replaced (`outcome` nil keeps the fixture's).
    private func fixtureFeed(outcome: String? = nil, line: String? = nil) throws -> TuneFeed {
        var json = try String(contentsOf: Self.tuneFixture, encoding: .utf8)
        if let outcome { json = json.replacingOccurrences(of: #""outcome": "added""#, with: #""outcome": "\#(outcome)""#) }
        if let line { json = json.replacingOccurrences(of: "Remembered for all chats: keep replies short", with: line) }
        let object = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(json.utf8)) as? [String: Any])
        return try TuneFeed.decode(payload: try JSONSerialization.data(withJSONObject: try XCTUnwrap(object["tune_feed"])))
    }

    /// The owner message's remember mark as the sheet's feed draws it.
    private func drawnMark(_ tune: TuneFeed) throws -> (part: ChatPart, view: String) {
        let feed = TuneChatClient.chatFeed(tune, deviceID: Self.phone)
        let owner = try XCTUnwrap(feed.messages.first { $0.role == "user" })
        let part = try XCTUnwrap(owner.resolvedParts.first { $0.kind == ChatPartKind.rememberMark })
        let view = ChatPartRegistry.viewType(for: part, context: ChatPartContext(message: owner))
        return (part, String(describing: view))
    }

    func testRememberMarkShows() throws {
        let (part, view) = try drawnMark(try fixtureFeed())
        XCTAssertEqual(view, "RememberMarkPartView", "the shared mark, not its fallback")
        XCTAssertEqual(part.payload, .object(["rule": .string("keep replies short"), "outcome": .string("added")]))
        XCTAssertTrue(part.fallback.actions.isEmpty, "no Undo or other action on the phone")
    }

    func testRefusedRememberShowsItsLabel() throws {
        let (part, view) = try drawnMark(try fixtureFeed(outcome: "too_long", line: "Instructions are full — 4000 characters"))
        XCTAssertEqual(view, "RememberMarkPartView")
        XCTAssertEqual(part.fallback.text, "Instructions are full — 4000 characters", "the sentence the mark shows for a refusal")
    }

    // MARK: - Round 1

    /// A task's value, failing (never hanging) when it does not finish.
    private func finished<T: Sendable>(_ task: Task<T, Never>) async throws -> T {
        let box = ResultBox<T>()
        Task { @MainActor in box.value = await task.value }
        try await pollBounded({ box.value != nil }, "the task finished")
        return try XCTUnwrap(box.value)
    }

    /// Ends every sleep once the `count`th sleep of `interval` has parked.
    private func tick(after interval: Duration, count: Int) async throws {
        try await pollBounded({ self.sleeper.requested.filter { $0 == interval }.count >= count }, "parked on \(interval)")
        sleeper.tick()
    }

    private func feedRequests() -> Int {
        recorder.sent.filter { $0.kind == .tuneFeedRequest }.count
    }

    func testTheFeedIsAskedAgainEveryMinute() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedSession(center)
        XCTAssertEqual(made.client.repeating, [3])
        let asked = feedRequests()
        try await tick(after: .seconds(60), count: 1)
        try await pollBounded({ self.feedRequests() == asked + 1 }, "asked again after the minute")
        XCTAssertTrue(sleeper.requested.contains(.seconds(60)))
    }

    func testClosingTheSheetStopsReRequests() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedSession(center)
        made.setVisible(false)
        try await pollBounded({ made.client.repeating.isEmpty }, "the repeat ends with the sheet")
        let asked = feedRequests()
        for _ in 0..<3 {
            sleeper.tick()
            for _ in 0..<20 { await Task.yield() }
        }
        XCTAssertEqual(feedRequests(), asked, "a closed sheet asks for nothing")
    }

    func testAFreedClientLeavesNoTimer() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        weak var freed: TuneChatClient?
        do {
            let made = center.tuneSession(folderID: 7, deviceID: Self.phone)
            freed = made.client
            made.setVisible(true)
            made.follow(Self.inputs())
            made.conversation.adopt(3)
            try await pollBounded({ made.client.repeating == [3] }, "repeating")
        }
        for _ in 0..<3 {
            sleeper.tick()
            for _ in 0..<20 { await Task.yield() }
        }
        let asked = feedRequests()
        sleeper.tick()
        for _ in 0..<20 { await Task.yield() }
        XCTAssertEqual(feedRequests(), asked, "nothing asks for the feed once the sheet's client is gone")
        XCTAssertNil(freed, "the client is freed")
        XCTAssertEqual(sleeper.waitingCount, 0, "no timer is left parked")
    }

    func testNotFoundEndsTheFeedAndAStaleRecordDoesNotBringItBack() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedSession(center)
        publish(center, 3, Self.tune(messages: [ChatFixture.message(1, "user", "Hi")]))
        try await pollBounded({ made.conversation.messages.count == 1 }, "shown")
        let request = try XCTUnwrap(recorder.sent.lastIndex { $0.kind == .tuneFeedRequest }) + 1
        refuse(center, request, .notFound, "This chat no longer exists on your Mac")
        try await pollBounded({ made.conversation.isGone }, "gone")
        // Another snapshot with the same stale record: still gone.
        refuse(center, 999, .writeFailed, "unrelated")
        for _ in 0..<20 { await Task.yield() }
        XCTAssertTrue(made.conversation.isGone, "the stale record does not bring it back")
        publish(center, 3, Self.tune(messages: [ChatFixture.message(1, "user", "Hi"), ChatFixture.message(2, "assistant", "Back")]))
        try await pollBounded({ !made.conversation.isGone }, "a newer record does")
    }

    func testALostEchoResendsWithTheSameKey() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let (_, _, composer) = try await openedScreen(center)
        let send = try await sendTurn(center, composer, "Hi")
        // The start's own wait was the first; the turn's is the second.
        try await tick(after: ChatSendCoordinator.echoPatience, count: 2)
        try await pollBounded({ ((try? self.recorder.params(TuneTurnParams.self)) ?? []).count == 2 }, "sent again")
        let turns = try recorder.params(TuneTurnParams.self)
        XCTAssertEqual(turns[0].clientKey, turns[1].clientKey, "the hub answers the same key with the first turn")
        let second = try XCTUnwrap(recorder.sent.lastIndex { $0.kind == .tuneTurn }) + 1
        center.receiveApplied(applied(second, .tuneTurn, ["conversation_id": .integer(3), "already": .bool(true)]))
        let sent = try await finished(send)
        XCTAssertTrue(sent)
    }

    func testASendIsKeptUntilApplied() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let (_, _, composer) = try await openedScreen(center)
        let send = try await sendTurn(center, composer, "Keep me")
        try await pollBounded({ (try? center.copy.outgoing().sends.first?.turnActionID) != nil }, "kept with its action")
        let kept = try XCTUnwrap(try center.copy.outgoing().sends.first)
        XCTAssertEqual(kept.text, "Keep me")
        XCTAssertEqual(kept.conversationID, 3)
        XCTAssertEqual(kept.tune, true)
        center.receiveApplied(applied(try turnIndex(), .tuneTurn, ["conversation_id": .integer(3), "already": .bool(false)]))
        _ = try await finished(send)
        XCTAssertTrue(try center.copy.outgoing().sends.isEmpty, "applied: nothing kept")
    }

    func testAKilledSendComesBackAsTheTuneDraftWithItsRefusal() async throws {
        let copy = try ChatOfflineCopy(path: nil)
        let sleeper: TickSleeper = sleeper
        let first = ChatsCenter(sender: recorder.sender, copy: copy, now: { ChatFixture.now }, sleep: { try await sleeper.sleep($0) })
        let (_, _, composer) = try await openedScreen(first)
        let firstSend = try await sendTurn(first, composer, "Move the noisy channel")
        let turn = RecordingChatSender.actionID(try turnIndex())
        try await pollBounded({ (try? copy.outgoing().sends.first?.turnActionID) == turn }, "kept")

        // Killed; the next launch reads the kept send and hears the hub refused it.
        let again = RecordingChatSender()
        let second = ChatsCenter(sender: again.sender, copy: copy, now: { ChatFixture.now }, sleep: { try await sleeper.sleep($0) })
        var refused = ChatsSnapshot()
        refused.failures = [turn: ChatActionFailure(reason: .conversationBusy, message: "This chat is already answering. Wait for it or stop it.")]
        second.apply(refused)
        XCTAssertEqual(second.drafts.draft(3).text, "Move the noisy channel")
        XCTAssertTrue(try copy.outgoing().sends.isEmpty)

        let reopened = second.tuneSession(folderID: 7, deviceID: Self.phone)
        reopened.setVisible(true)
        addTeardownBlock { @MainActor in reopened.setVisible(false) }
        reopened.follow(Self.inputs())
        try await pollBounded({ again.sent.contains { $0.kind == .tuneStart } }, "tune_start")
        second.receiveApplied(applied(1, .tuneStart, ["conversation_id": .integer(3)]))
        try await pollBounded({ reopened.conversation.conversationID == 3 }, "on the chat")
        XCTAssertEqual(reopened.composer.draft, "Move the noisy channel", "the text is back in the Tune composer")
        XCTAssertEqual(reopened.notice, "This chat is already answering. Wait for it or stop it.")
        reopened.composer.draft = "Move the noisy channel now"
        reopened.keepDraft()
        XCTAssertNil(reopened.notice, "the next edit clears the reason")
        // The killed run's own send: its refusal ends it.
        first.apply(refused)
        _ = try await finished(firstSend)
    }

    func testDecidedOnThisPhoneLeavesTheStrip() async throws {
        let hub = FakeInboxHub(feed: feedWithApproval(tool: "propose_inbox_route"))
        let inbox = try await startedInboxCenter(hub)
        guard case let .card(card)? = InboxTuneProposals.rows([Self.routeProposal], inbox: inbox).first else { return XCTFail("its card") }
        let services = InboxApprovalCard.services(center: inbox, card: card, grants: .all, hubAway: false, hubName: "Acme Mac", now: now)
        services.decide(ChatAgentAction(inboxCard: card), .approve(patch: nil))
        try await pollBounded({ hub.requests.count == 1 }, "sent")
        hub.transport.settle(actionID: "act-1", .applied(result: nil))
        try await pollBounded({ InboxTuneProposals.rows([Self.routeProposal], inbox: inbox).first != .card(card) }, "decided")
        XCTAssertEqual(InboxTuneProposals.rows([Self.routeProposal], inbox: inbox), [.status("Route rule · Awaiting your approval")],
                       "never offered live again; the record's status until it moves")
    }

    func testALiveReplyStreamsAndAStoppedOneSaysStopped() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedSession(center)
        // The embedded writer's reply row is `partial` from its first row.
        let live = [ChatFixture.message(1, "user", "Hi"), ChatFixture.message(2, "assistant", "Wor", status: "partial")]
        publish(center, 3, Self.tune(messages: live, running: true))
        try await pollBounded({ made.conversation.messages.count == 2 }, "shown")
        XCTAssertEqual(made.conversation.messages.last?.status, ChatMessageStatus.pending, "live while the lock is held")
        XCTAssertTrue(made.conversation.isTurnRunning)
        XCTAssertFalse(made.conversation.messages.last?.resolvedParts.contains { $0.kind == TuneChatClient.stoppedKind } ?? true)

        publish(center, 3, Self.tune(messages: live))
        try await pollBounded({ made.conversation.messages.last?.status == ChatMessageStatus.partial }, "stopped")
        XCTAssertFalse(made.conversation.isTurnRunning)
        let stopped = try XCTUnwrap(made.conversation.messages.last?.resolvedParts.last)
        XCTAssertEqual(stopped.kind, TuneChatClient.stoppedKind)
        XCTAssertEqual(stopped.fallback.text, "Stopped")
        let blank = [ChatFixture.message(1, "user", "Hi"), ChatFixture.message(2, "assistant", "", status: "partial")]
        publish(center, 3, Self.tune(messages: blank))
        try await pollBounded({ made.conversation.messages.last?.text.isEmpty == true }, "blank stop")
        let parts = try XCTUnwrap(made.conversation.messages.last).resolvedParts
        XCTAssertEqual(parts.map(\.kind).last, TuneChatClient.stoppedKind, "a stopped reply never shows blank")
        let message = try XCTUnwrap(made.conversation.messages.last)
        XCTAssertEqual(String(describing: ChatPartRegistry.viewType(for: stopped, context: ChatPartContext(message: message))),
                       "FallbackPartView")
    }

    func testCopyAndArtifactsWork() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = session(center)
        var copied: [String] = []
        let context = made.feedContext(openURL: { _ in }, copy: { copied.append($0) })
        context.rowActions.copy("a row")
        context.partActions.copy("a part")
        XCTAssertEqual(copied, ["a row", "a part"])
        XCTAssertNil(context.rowActions.quote, "no quoting")
        XCTAssertFalse(context.rowActions.allowsEdit || context.rowActions.allowsRegenerate)
        let artifact = ChatArtifactContent(key: "k", kind: "markdown", title: "Rules", content: "x")
        context.partActions.openArtifact(artifact)
        XCTAssertEqual(made.artifact, artifact, "the viewer opens")
    }

    func testForeignTurnShowsNoDeadStop() {
        XCTAssertTrue(InboxTuneSession.fieldConfig.stopOnlyWhenActive)
        XCTAssertEqual(InboxTuneSession.fieldConfig.chipsKey, "phone.tune", "the Tune field keeps its chips (#2833 D8)")
        XCTAssertEqual(InboxTuneSession.fieldConfig.placeholder, "Tell me what to change…")
        XCTAssertEqual(ComposerButtonMode.resolve(isStreaming: true, sendWhileStreaming: false, canSend: false, canStop: false,
                                                  stopOnlyWhenActive: InboxTuneSession.fieldConfig.stopOnlyWhenActive),
                       .sendButton(active: false))
    }

    // MARK: - Round 2

    /// The view's draft wiring: the composer's text kept with the chat, as the sheet's `onChange` does.
    private func type(_ session: InboxTuneSession, _ text: String) {
        session.composer.draft = text
        session.keepDraft()
    }

    func testReopenAfterAnInFlightSendHoldsAndNeverDuplicates() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let first = try await openedSession(center)
        type(first, "Hi")
        let send = Task { await first.composer.send() }
        try await pollBounded({ ((try? self.recorder.params(TuneTurnParams.self)) ?? []).count == 1 }, "sent")
        let turn = try turnIndex()
        first.setVisible(false)

        let second = try await openedSession(center)
        XCTAssertEqual(second.composer.hold, "Waiting for your Mac…", "the send on its way holds the reopened sheet")
        XCTAssertFalse(second.composer.canSend)
        let resent = try await finished(Task { await second.composer.send() })
        XCTAssertFalse(resent)
        XCTAssertEqual(try recorder.params(TuneTurnParams.self).count, 1, "never sent twice")

        center.receiveApplied(applied(turn, .tuneTurn, ["conversation_id": .integer(3), "already": .bool(false)]))
        _ = try await finished(send)
        try await pollBounded({ second.composer.hold == nil }, "applied: Send is free")
        XCTAssertEqual(center.drafts.draft(3).text, "", "the applied text leaves the kept draft")
        XCTAssertEqual(second.composer.draft, "", "no stale copy of the sent text")
    }

    func testARelaunchWithAQueuedSendThenARefusalMergesTheText() async throws {
        let copy = try ChatOfflineCopy(path: nil)
        let sleeper: TickSleeper = sleeper
        let first = ChatsCenter(sender: recorder.sender, copy: copy, now: { ChatFixture.now }, sleep: { try await sleeper.sleep($0) })
        let opened = try await openedSession(first)
        type(opened, "Move the noisy channel")
        let firstSend = Task { await opened.composer.send() }
        try await pollBounded({ (try? copy.outgoing().sends.first?.turnActionID) != nil }, "kept")
        let kept = try XCTUnwrap(try copy.outgoing().sends.first)
        let turn = try XCTUnwrap(kept.turnActionID)

        // Killed. The next launch opens the sheet before the replica says anything.
        let again = RecordingChatSender()
        let second = ChatsCenter(sender: again.sender, copy: copy, now: { ChatFixture.now }, sleep: { try await sleeper.sleep($0) })
        let reopened = second.tuneSession(folderID: 7, deviceID: Self.phone)
        reopened.setVisible(true)
        addTeardownBlock { @MainActor in reopened.setVisible(false) }
        reopened.follow(Self.inputs())
        try await pollBounded({ again.sent.contains { $0.kind == .tuneStart } }, "tune_start")
        second.receiveApplied(applied(1, .tuneStart, ["conversation_id": .integer(3)]))
        try await pollBounded({ reopened.conversation.conversationID == 3 }, "on the chat")

        var queued = ChatsSnapshot()
        queued.queued = [turn: QueuedChatAction(kind: .tuneTurn, params: try TuneTurnParams(
            conversationID: 3, text: "Move the noisy channel", clientKey: kept.clientKey).wireParams())]
        second.apply(queued)
        XCTAssertEqual(reopened.composer.hold, "Waiting for your Mac…", "still on its way")
        type(reopened, "also the bots")

        var refused = queued
        refused.queued = [:]
        refused.failures = [turn: ChatActionFailure(reason: .conversationBusy, message: "This chat is already answering. Wait for it or stop it.")]
        second.apply(refused)
        XCTAssertEqual(reopened.composer.draft, "Move the noisy channel\n\nalso the bots", "the refused text comes back beside what was typed")
        XCTAssertEqual(reopened.notice, "This chat is already answering. Wait for it or stop it.")
        XCTAssertNil(reopened.composer.hold, "Send is free again")
        // The killed run's own send: its refusal ends it (the app is gone; the task must still finish).
        var gone = ChatsSnapshot()
        gone.failures = [turn: ChatActionFailure(reason: .conversationBusy, message: "busy")]
        first.apply(gone)
        _ = try await finished(firstSend)
    }

    func testSendWaitsForTheChatAndAKillDuringTheStartLosesNothingSent() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = session(center)
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneStart } }, "starting")
        try await pollBounded({ made.conversation.reachability == .connected }, "connected")
        type(made, "Hi")
        XCTAssertNotNil(made.composer.hold, "Send waits until the chat is open")
        let early = try await finished(Task { await made.composer.send() })
        XCTAssertFalse(early)
        XCTAssertFalse(recorder.sent.contains { $0.kind == .tuneTurn })
        XCTAssertTrue(try center.copy.outgoing().sends.isEmpty, "nothing is on its way, so a kill now loses nothing sent")
        XCTAssertEqual(made.composer.draft, "Hi")
        center.receiveApplied(applied(1, .tuneStart, ["conversation_id": .integer(3)]))
        try await pollBounded({ made.composer.hold == nil }, "open: Send is free")
    }

    func testTwoIdenticalTextSendsRecoverByTheirKeys() async throws {
        let copy = try ChatOfflineCopy(path: nil)
        for key in ["k1", "k2"] {
            try copy.saveOutgoing(ChatOutgoingSend(
                clientKey: key, conversationID: 3, mode: "send", messageID: nil, text: "Again", draftText: "Again", quotes: [],
                files: [], createdAt: ChatFixture.now, tune: true
            ))
        }
        let sleeper: TickSleeper = sleeper
        let center = ChatsCenter(sender: recorder.sender, copy: copy, now: { ChatFixture.now }, sleep: { try await sleeper.sleep($0) })
        var queued = ChatsSnapshot()
        queued.queued = ["q2": QueuedChatAction(kind: .tuneTurn, params: try TuneTurnParams(
            conversationID: 3, text: "Again", clientKey: "k2").wireParams())]
        center.apply(queued)
        let rows = try copy.outgoing().sends
        XCTAssertEqual(rows.map(\.clientKey), ["k2"], "k1 never reached the outbox: its text is given back, once")
        XCTAssertEqual(rows.first?.turnActionID, "q2", "the queued turn is k2's, by its key")
        XCTAssertEqual(center.drafts.draft(3).text, "Again")
    }

    func testRevokeClosesTheArtifactViewer() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedSession(center)
        made.artifact = ChatArtifactContent(key: "k", kind: "markdown", title: "Rules", content: "x")
        made.follow(Self.inputs(grant: ChatFixture.grant(chat: false, device: Self.phone)))
        XCTAssertNil(made.artifact, "nothing of the chat stays on screen")
    }

    func testAStoppedReplyIsNotLiveBeforeTheNewTurnsRows() async throws {
        // The lock is held for a new turn whose rows are not written yet: the newest reply is the older, stopped one.
        let messages = [
            ChatFixture.message(1, "user", "Hi"), ChatFixture.message(2, "assistant", "Wor", status: "partial"),
            ChatFixture.message(3, "user", "Again")
        ]
        let feed = TuneChatClient.chatFeed(Self.tune(messages: messages, running: true), deviceID: Self.phone)
        let older = try XCTUnwrap(feed.messages.first { $0.id == 2 })
        XCTAssertEqual(older.status, ChatMessageStatus.partial, "not streaming")
        XCTAssertEqual(older.resolvedParts.last?.kind, TuneChatClient.stoppedKind)
    }

    func testNotFoundStopsTheRepeats() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedSession(center)
        let request = try XCTUnwrap(recorder.sent.lastIndex { $0.kind == .tuneFeedRequest }) + 1
        refuse(center, request, .notFound, "This chat no longer exists on your Mac")
        try await pollBounded({ made.conversation.isGone }, "gone")
        XCTAssertTrue(made.client.repeating.isEmpty, "a gone chat is not asked for again")
        let asked = feedRequests()
        sleeper.tick()
        for _ in 0..<20 { await Task.yield() }
        XCTAssertEqual(feedRequests(), asked)
    }

    // MARK: - Round 3

    func testTextTypedBeforeTheChatOpensIsKept() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = session(center)
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneStart } }, "starting")
        made.composer.draft = "Hi"
        center.receiveApplied(applied(1, .tuneStart, ["conversation_id": .integer(3)]))
        try await pollBounded({ made.conversation.conversationID == 3 }, "on the chat")
        XCTAssertEqual(made.composer.draft, "Hi", "what was typed while it opened stays")
        XCTAssertEqual(center.drafts.draft(3).text, "Hi", "and is kept with the chat")
    }

    func testARefusedStartSaysWhyAndSendRetriesIt() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = session(center)
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneStart } }, "starting")
        made.composer.draft = "Hi"
        refuse(center, 1, .notSupported, "Chat is off on your Mac")
        try await pollBounded({ made.composer.line == "Chat is off on your Mac" }, "the reason shows")
        XCTAssertNil(made.composer.hold, "Send is the retry")
        made.send()
        try await pollBounded({ self.recorder.sent.filter { $0.kind == .tuneStart }.count == 2 }, "the start goes again")
        XCTAssertEqual(made.composer.hold, "Opening the chat on your Mac…", "held again while it opens")
        XCTAssertEqual(made.composer.draft, "Hi", "the field is untouched")
        let second = try XCTUnwrap(recorder.sent.lastIndex { $0.kind == .tuneStart }) + 1
        center.receiveApplied(applied(second, .tuneStart, ["conversation_id": .integer(3)]))
        try await pollBounded({ made.conversation.conversationID == 3 && made.composer.hold == nil }, "open")
        for _ in 0..<50 { await Task.yield() }
        XCTAssertFalse(recorder.sent.contains { $0.kind == .tuneTurn }, "Send only opened the chat: the turn waits for the next Send")
        XCTAssertEqual(made.composer.draft, "Hi")
        XCTAssertEqual(center.drafts.draft(3).text, "Hi", "kept with the chat before anything is sent")
    }

    func testANewStartIsNotTakenForTheFailedOne() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = session(center)
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneStart } }, "starting")
        refuse(center, 1, .writeFailed, "Your Mac couldn't open the chat")
        try await pollBounded({ made.composer.hold == nil }, "failed")
        // The gate moves (the Mac came back): the session starts again on its own.
        made.follow(Self.inputs(mac: .asleep(lastSeen: ChatFixture.now)))
        made.follow(Self.inputs())
        try await pollBounded({ self.recorder.sent.filter { $0.kind == .tuneStart }.count == 2 }, "started again")
        XCTAssertEqual(made.composer.hold, "Opening the chat on your Mac…", "a new start holds Send again")
    }

    func testAKeptAndATypedDraftMergeWhenTheChatOpens() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        center.keepDraft(3, text: "Earlier words", quotes: [])
        let made = session(center)
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneStart } }, "starting")
        made.composer.draft = "Hi"
        center.receiveApplied(applied(1, .tuneStart, ["conversation_id": .integer(3)]))
        try await pollBounded({ made.conversation.conversationID == 3 }, "on the chat")
        XCTAssertEqual(made.composer.draft, "Earlier words\n\nHi")
        XCTAssertEqual(center.drafts.draft(3).text, "Earlier words\n\nHi")
    }

    func testABlockedSheetsSendSettlesTheKeptDraft() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedSession(center)
        type(made, "Hi")
        let send = Task { await made.composer.send() }
        try await pollBounded({ ((try? self.recorder.params(TuneTurnParams.self)) ?? []).count == 1 }, "sent")
        made.follow(Self.inputs(grant: ChatFixture.grant(chat: false, device: Self.phone)))
        center.receiveApplied(applied(try turnIndex(), .tuneTurn, ["conversation_id": .integer(3), "already": .bool(false)]))
        _ = try await finished(send)
        XCTAssertEqual(center.drafts.draft(3).text, "", "the blocked sheet shows no composer: the kept copy is settled")
    }

    func testACardAnswerWaitsForTheHoldWithNoNoticeOrField() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let first = try await openedSession(center)
        type(first, "Hi")
        let send = Task { await first.composer.send() }
        try await pollBounded({ ((try? self.recorder.params(TuneTurnParams.self)) ?? []).count == 1 }, "sent")
        first.setVisible(false)
        let second = try await openedSession(center)
        second.composer.draft = ""
        second.feedContext(openURL: { _ in }, copy: { _ in }).partActions.sendFixedText("Yes")
        for _ in 0..<50 { await Task.yield() }
        XCTAssertEqual(try recorder.params(TuneTurnParams.self).count, 1, "nothing sent while held")
        XCTAssertNil(second.composer.notice, "no notice for an answer never tried")
        XCTAssertEqual(second.composer.draft, "", "and no text dropped into the field")
        center.receiveApplied(applied(try turnIndex(), .tuneTurn, ["conversation_id": .integer(3), "already": .bool(false)]))
        _ = try await finished(send)
    }

    func testARefusedCardAnswerGoesIntoAnEmptyField() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedSession(center)
        made.feedContext(openURL: { _ in }, copy: { _ in }).partActions.sendFixedText("Yes")
        try await pollBounded({ ((try? self.recorder.params(TuneTurnParams.self)) ?? []).count == 1 }, "tried")
        refuse(center, try turnIndex(), .conversationBusy, "This chat is already answering. Wait for it or stop it.")
        try await pollBounded({ made.composer.draft == "Yes" }, "the answer is kept in the field")
        XCTAssertEqual(made.composer.line, "This chat is already answering. Wait for it or stop it.")
    }

    func testTypingDuringAnInFlightTuneSendKeepsAllOfIt() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedSession(center)
        type(made, "Hi")
        let send = Task { await made.composer.send() }
        try await pollBounded({ ((try? self.recorder.params(TuneTurnParams.self)) ?? []).count == 1 }, "sent")
        type(made, "Hi Hi again")
        center.receiveApplied(applied(try turnIndex(), .tuneTurn, ["conversation_id": .integer(3), "already": .bool(false)]))
        _ = try await finished(send)
        XCTAssertEqual(made.composer.draft, "Hi again", "only the sent text leaves")
    }

    func testAFixedAnswerLeavesTheTuneDraft() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedSession(center)
        type(made, "Yes, and also the budget")
        let answer = Task { await made.composer.sendFixed("Yes") }
        try await pollBounded({ ((try? self.recorder.params(TuneTurnParams.self)) ?? []).count == 1 }, "answered")
        center.receiveApplied(applied(try turnIndex(), .tuneTurn, ["conversation_id": .integer(3), "already": .bool(false)]))
        _ = try await finished(answer)
        XCTAssertEqual(made.composer.draft, "Yes, and also the budget")
        XCTAssertEqual(center.drafts.draft(3).text, "Yes, and also the budget")
    }

    func testAFixedAnswerWaitsForAPendingTurn() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let first = try await openedSession(center)
        type(first, "Hi")
        let firstSend = Task { await first.composer.send() }
        try await pollBounded({ ((try? self.recorder.params(TuneTurnParams.self)) ?? []).count == 1 }, "sent")
        first.setVisible(false)
        let second = try await openedSession(center)
        let answer = Task { await second.composer.sendFixed("Yes") }
        _ = try await finished(answer)
        XCTAssertEqual(try recorder.params(TuneTurnParams.self).count, 1, "no second turn while the first is on its way")
        center.receiveApplied(applied(try turnIndex(), .tuneTurn, ["conversation_id": .integer(3), "already": .bool(false)]))
        _ = try await finished(firstSend)
    }

    // MARK: - Send while the answer runs

    private func tuneTurns() -> [TuneTurnParams] {
        (try? recorder.params(TuneTurnParams.self)) ?? []
    }

    private static let running = [ChatFixture.message(1, "user", "Go"), ChatFixture.message(2, "assistant", "Wor", status: "pending")]
    private static let answered = [ChatFixture.message(1, "user", "Go"), ChatFixture.message(2, "assistant", "Done.")]

    /// A reply runs on Tune chat 3 and `text` is queued behind it (nothing sent).
    private func queueDuringReply(_ center: ChatsCenter, _ made: InboxTuneSession, _ text: String) async throws {
        publish(center, 3, Self.tune(messages: Self.running, running: true))
        try await pollBounded({ made.conversation.isTurnRunning }, "answering")
        type(made, text)
        let sent = await made.composer.send()
        XCTAssertFalse(sent, "queued, not sent")
        XCTAssertEqual(made.composer.queued.map(\.preview), [text])
        XCTAssertTrue(tuneTurns().isEmpty, "nothing goes while the reply runs")
    }

    /// A queued Tune turn applied after the sheet hid never settles the Tune kept draft: its text left the field when
    /// it was queued, so newer text that happens to start with it stays whole.
    func testAQueuedTuneTurnAppliedAfterTheSheetHidLeavesTheKeptDraft() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedSession(center)
        try await queueDuringReply(center, made, "Hi")
        publish(center, 3, Self.tune(messages: Self.answered))
        try await pollBounded({ self.tuneTurns().count == 1 }, "the queued message went")
        made.setVisible(false)
        center.keepDraft(3, text: "Hi and more", quotes: [])
        center.receiveApplied(applied(try turnIndex(), .tuneTurn, ["conversation_id": .integer(3), "already": .bool(false)]))
        try await pollBounded({ made.composer.queued.isEmpty && !made.composer.isSending }, "applied")
        XCTAssertEqual(center.drafts.draft(3).text, "Hi and more", "a queued turn takes nothing out of the kept draft")
    }

    /// Closing the sheet during a reply leaves the chat: the queued message goes back into the field and the kept
    /// draft, the reopened sheet shows it, and the closed sheet's composer sends nothing when the reply ends.
    func testClosingTheSheetDuringAReplyKeepsTheQueuedMessage() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let first = try await openedSession(center)
        try await queueDuringReply(center, first, "Also this")
        first.setVisible(false)
        XCTAssertTrue(first.composer.queued.isEmpty, "the queue went back to the field")
        XCTAssertEqual(center.drafts.draft(3).text, "Also this", "kept with the chat")

        let second = try await openedSession(center)
        XCTAssertEqual(second.composer.draft, "Also this", "back in the reopened sheet's field")
        publish(center, 3, Self.tune(messages: Self.answered))
        for _ in 0..<50 { await Task.yield() }
        XCTAssertTrue(tuneTurns().isEmpty, "the closed sheet sends nothing on its own")

        let send = Task { await second.composer.send() }
        try await pollBounded({ self.tuneTurns().count == 1 }, "sent from the reopened sheet")
        center.receiveApplied(applied(try turnIndex(), .tuneTurn, ["conversation_id": .integer(3), "already": .bool(false)]))
        _ = try await finished(send)
        XCTAssertEqual(tuneTurns().map(\.text), ["Also this"], "sent once")
    }

    /// A queued message on its way when the sheet closed, refused, comes back into the kept draft ahead of what was
    /// typed; the reopened sheet shows it.
    func testAQueuedMessageRefusedAfterTheSheetClosedComesBackToTheKeptDraft() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let first = try await openedSession(center)
        try await queueDuringReply(center, first, "Also this")
        publish(center, 3, Self.tune(messages: Self.answered))
        try await pollBounded({ self.tuneTurns().count == 1 }, "the queued message went")
        type(first, "And that")
        first.setVisible(false)
        refuse(center, try turnIndex(), .conversationBusy, "This chat is already answering. Wait for it or stop it.")
        try await pollBounded({ center.drafts.draft(3).text == "Also this\n\nAnd that" }, "back ahead of the typed text")

        let second = try await openedSession(center)
        XCTAssertEqual(second.composer.draft, "Also this\n\nAnd that")
        XCTAssertEqual(tuneTurns().count, 1, "nothing sent again")
    }

    /// A Send applied after its sheet closed, with a reopened sheet showing the kept draft that starts with the sent
    /// text again: the text leaves once (the coordinator's settle, which the open sheet follows).
    func testASendAppliedAfterTheSheetClosedLeavesTheReopenedFieldOnce() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let first = try await openedSession(center)
        type(first, "Hi")
        let send = Task { await first.composer.send() }
        try await pollBounded({ self.tuneTurns().count == 1 }, "sent")
        type(first, "Hi Hi again")
        first.setVisible(false)
        let second = try await openedSession(center)
        XCTAssertEqual(second.composer.draft, "Hi Hi again")
        center.receiveApplied(applied(try turnIndex(), .tuneTurn, ["conversation_id": .integer(3), "already": .bool(false)]))
        _ = try await finished(send)
        XCTAssertEqual(center.drafts.draft(3).text, "Hi again")
        XCTAssertEqual(second.composer.draft, "Hi again", "the sent text leaves the field once")
    }

    /// The sheet goes blocked (chat access revoked) while its Send is on its way, with text typed after it: the
    /// coordinator settles the kept draft (no composer on screen) and the hidden composer settles its own field, so
    /// the field must not also follow the settle; closing the sheet then keeps "Hi again", never "again".
    func testABlockedSheetsSendLeavesTheFieldAndTheKeptDraftOnce() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedSession(center)
        type(made, "Hi")
        let send = Task { await made.composer.send() }
        try await pollBounded({ self.tuneTurns().count == 1 }, "sent")
        type(made, "Hi Hi again")
        made.follow(Self.inputs(grant: ChatFixture.grant(chat: false, device: Self.phone)))
        center.receiveApplied(applied(try turnIndex(), .tuneTurn, ["conversation_id": .integer(3), "already": .bool(false)]))
        _ = try await finished(send)
        XCTAssertEqual(center.drafts.draft(3).text, "Hi again", "the coordinator settles the kept draft once")
        XCTAssertEqual(made.composer.draft, "Hi again", "the composer settles its own field once")
        made.setVisible(false)
        XCTAssertEqual(center.drafts.draft(3).text, "Hi again", "closing keeps what was typed after the send")
    }
}

/// A task's result, set on the main actor (`finished`).
@MainActor
private final class ResultBox<T> {
    var value: T?
}
