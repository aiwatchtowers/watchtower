@testable import ChatUI
import ChatWire
import WatchtowerChatText
import WatchtowerKit
import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The demo Mac's chat engine (#3353): App Review's "Try the Demo" has no Mac, so the phone answers its own chat actions.
@MainActor
final class DemoChatHubTests: XCTestCase {
    private func feed(_ hub: DemoChatHub, _ id: Int64) throws -> ChatFeed {
        let conversation = try XCTUnwrap(hub.conversations[id])
        return try ChatFeed.decode(payload: try JSONSerialization.data(withJSONObject: DemoChatHub.feedPayload(conversation)))
    }

    private func list(_ record: CloudRecord) throws -> ChatList {
        try ChatList.decode(payload: record.payload)
    }

    /// The routing model of a conversation screen over the demo's list and one of its feeds.
    private func routing(_ hub: DemoChatHub, _ id: Int64) throws -> ChatRoutingModel {
        let center = ChatFixture.center(RecordingChatSender(), sleeper: TickSleeper())
        center.apply(ChatsSnapshot(list: try DemoSeed.Chat.list(now: Date())))
        let (conversation, composer) = center.conversation(ChatRoute(id: id))
        conversation.store.apply(.snapshot(try feed(hub, id)))
        return center.routing(composer)
    }

    private func picks(_ model: ChatRoutingModel) -> [ChatRoutingMenuItem.Pick] {
        model.titleMenu.flatMap { $0.items.map(\.pick) }
    }

    func testDemoOffersProvidersAndModels() throws {
        let hub = DemoChatHub(transport: InMemoryCloudTransport())
        let model = try routing(hub, DemoSeed.Chat.Feeds.notes)
        XCTAssertEqual(picks(model), [.automatic, .provider("claude"), .provider("codex"), .model(""), .model("opus"), .model("sonnet")])
        XCTAssertEqual(model.phoneLines, [])
        model.selectProvider("codex")
        XCTAssertEqual(picks(model).suffix(3), [.model(""), .model("gpt-5.6-sol"), .model("gpt-5.6-luna")])
        XCTAssertEqual(model.phoneLines, [], "the demo's Codex lacks nothing")
    }

    func testDemoPickReachesTheNextTurn() throws {
        let hub = DemoChatHub(transport: InMemoryCloudTransport())
        let id = DemoSeed.Chat.Feeds.notes
        let model = try routing(hub, id)
        model.selectProvider("codex")
        let params = ChatTurnParams(conversationID: id, mode: .send, text: "Shorter, please", routing: model.request)
        _ = try XCTUnwrap(hub.respond(kind: .chatTurn, params: try params.wireParams()))
        let after = try feed(hub, id)
        XCTAssertEqual(after.conversation.actualProvider, "codex")
        XCTAssertEqual(after.conversation.routing, ChatRouting(mode: "pinned", provider: "codex"))
        let reopened = try routing(hub, id)
        XCTAssertEqual(reopened.provider, "codex", "the chat keeps its pick")
        XCTAssertEqual(reopened.phoneLines, [])

        let auto = ChatTurnParams(conversationID: id, mode: .send, text: "Any provider", routing: ChatRouting(mode: "auto"))
        _ = try XCTUnwrap(hub.respond(kind: .chatTurn, params: try auto.wireParams()))
        XCTAssertEqual(try feed(hub, id).conversation.actualProvider, "claude", "automatic goes back to the preferred one")
    }

    func testDemoChatHasEveryPiece() throws {
        let hub = DemoChatHub(transport: InMemoryCloudTransport())
        let id = DemoSeed.Chat.Feeds.notes
        XCTAssertEqual(try DemoSeed.Chat.list(now: Date()).conversations.first { $0.id == id }?.title, "Release notes")
        let chat = try feed(hub, id)
        XCTAssertEqual(Set(chat.messages.map(\.role)), ["user", "assistant"])

        let versioned = try XCTUnwrap(chat.messages.first { $0.siblings.count == 2 }, "a reply with two versions")
        XCTAssertEqual(versioned.role, "assistant")
        XCTAssertEqual(versioned.siblings.ids.count, 2)
        XCTAssertTrue(versioned.siblings.ids.contains(versioned.id))

        let failed = try XCTUnwrap(chat.messages.first { $0.status == "error" }, "a failed reply")
        XCTAssertTrue(ChatMessageParts.parts(for: failed).contains { $0.kind == ChatPartKind.error })

        let parts = chat.messages.flatMap { ChatMessageParts.parts(for: $0) }
        let kinds = Set(parts.map(\.kind))
        XCTAssertTrue(kinds.isSuperset(of: ["steps", "question", "text", "artifact"]), "kinds: \(kinds)")
        let texts = try parts.filter { $0.kind == ChatPartKind.text }.compactMap { try $0.decodePayload(ChatTextPayload.self)?.text }
        let tables = texts.flatMap { MarkdownDocument.parse($0) }.compactMap { block in
            if case .table(let table) = block { table } else { nil }
        }
        let table = try XCTUnwrap(tables.first, "the reply parses to a table")
        XCTAssertGreaterThanOrEqual(table.header.count, 6, "more columns than a phone fits")
        XCTAssertEqual(table.rows.count, 3)
        XCTAssertTrue(table.rows.flatMap { $0 }.allSatisfy { !$0.isEmpty }, "every cell has its text")
        let links = try texts.flatMap { text in
            try AttributedString(markdown: text, options: .init(interpretedSyntax: .inlineOnlyPreservingWhitespace)).runs.compactMap(\.link)
        }
        XCTAssertTrue(links.contains(try XCTUnwrap(URL(string: "https://example.com/releases"))), "a link")
        XCTAssertTrue(texts.contains { $0.contains("```") }, "a code block")
        XCTAssertTrue(texts.contains { $0.split(separator: "\n", omittingEmptySubsequences: false).count >= 50 }, "a reply of 50 lines or more")

        let last = try XCTUnwrap(chat.messages.last)
        XCTAssertTrue(ChatMessageParts.parts(for: last).contains { $0.kind == ChatPartKind.question }, "the card waits for an answer")

        let edited = try XCTUnwrap(chat.messages.flatMap(\.editedArtifacts).first, "an edited artifact")
        XCTAssertEqual(chat.artifacts.first { $0.key == edited.key }?.version, edited.version)

        let settled = chat.messages.flatMap { message in
            ChatFeedLayout.fold(ChatMessageParts.parts(for: message), final: message.isFinal) { ChatAgentAction(payload: $0) }.settled
        }
        XCTAssertEqual(settled.map(\.action.status), ["failed"], "the failed action is inside Worked")
        let denied = try XCTUnwrap(chat.messages.first { $0.parts?.isEmpty == false }, "the reply with the engine's parts")
        XCTAssertEqual(denied.parts?.map(\.kind), ["text", "steps", "approval"], "the engine's part order")
        XCTAssertEqual(denied.parts?.map(\.fallback.text), [
            "The summary was not posted.", "Steps:\n- Post to #release (failed)", "Send a Slack message to #release — failed"
        ], "the engine's fallbacks")
        let action = try XCTUnwrap(settled.first?.action)
        let payload = try denied.parts?.last?.decodePayload(ChatApprovalPayload.self)
        XCTAssertEqual(payload?.title, "Send slack message", "the engine's title: the tool's name in words")
        XCTAssertFalse(action.reason.isEmpty, "the row keeps why it was proposed")
        XCTAssertEqual(action.reason, action.argString("reason"))
        XCTAssertEqual(action.argString("channel"), "#release")
        XCTAssertEqual(SlackSendProposal(action: action)?.target?.label, "#release")
        XCTAssertFalse(AgentActionCard.slackNeedsPick(action, editsSlack: false), "a failed post asks for no workspace")
        // The stored call went through Go's map (`tools.mergeJSON`), so its keys are in order.
        let args = try XCTUnwrap(payload?.argsDisplay)
        let keys = args.components(separatedBy: "\n").filter { $0.hasPrefix("  \"") }.map { $0.split(separator: "\"")[1] }
        XCTAssertEqual(keys, ["channel", "reason", "target", "text"])

        let release = try feed(hub, DemoSeed.Chat.Feeds.release)
        XCTAssertTrue(release.actions.contains { $0.status == "pending" }, "an open approval stays")
    }

    func testDemoVersionSwitch() throws {
        let hub = DemoChatHub(transport: InMemoryCloudTransport())
        let id = DemoSeed.Chat.Feeds.notes
        let before = try feed(hub, id)
        let shown = try XCTUnwrap(before.messages.first { $0.siblings.count == 2 })
        let other = try XCTUnwrap(shown.siblings.ids.first { $0 != shown.id })

        let reply = try XCTUnwrap(hub.respond(kind: .chatBranchSelect, params: try ChatBranchSelectParams(messageID: other).wireParams()))
        XCTAssertEqual(reply.records.map(\.recordName), [ChatFeed.recordName(conversationID: id)])
        let after = try feed(hub, id)
        XCTAssertEqual(after.messages.count, before.messages.count)
        let switched = try XCTUnwrap(after.messages.first { $0.id == other })
        XCTAssertNotEqual(switched.text, shown.text)
        XCTAssertEqual(switched.siblings.ids, shown.siblings.ids)
        XCTAssertNotEqual(switched.siblings.index, shown.siblings.index)

        _ = try XCTUnwrap(hub.respond(kind: .chatBranchSelect, params: try ChatBranchSelectParams(messageID: shown.id).wireParams()))
        XCTAssertEqual(try feed(hub, id).messages, before.messages, "back to the first one shown")

        // As the real hub: a version that went is not_found, an id that names no message is bad params.
        let select = { (messageID: Int64) in
            try XCTUnwrap(hub.respond(kind: .chatBranchSelect, params: try ChatBranchSelectParams(messageID: messageID).wireParams()))
        }
        for (messageID, reason) in [(999_999, ActionReason.notFound), (-1, .invalidParams), (0, .invalidParams)] as [(Int64, ActionReason)] {
            let refusal = try select(messageID)
            XCTAssertTrue(refusal.refused, "version \(messageID)")
            XCTAssertEqual(refusal.reason, reason, "version \(messageID)")
        }
        XCTAssertEqual(try feed(hub, id).messages, before.messages, "a refusal changes nothing")
    }

    /// The seeded lines are the hub's own: the first line of the newest complete answer (`chatengine.chatListRows`).
    func testDemoListLinesComeFromTheAnswers() throws {
        let hub = DemoChatHub(transport: InMemoryCloudTransport())
        for entry in try DemoSeed.Chat.list(now: Date()).conversations {
            let answer = try feed(hub, entry.id).messages.last { $0.role == "assistant" && $0.status == "complete" }
            XCTAssertEqual(entry.lastLine, answer.map { DemoChatHub.lastLine($0.text) } ?? "", entry.title)
        }
    }

    /// The list's line is the hub's own: the last answer's first line of text, cut at 120 characters.
    func testDemoTurnAndStopSetTheHubsLastLine() throws {
        let hub = DemoChatHub(transport: InMemoryCloudTransport())
        let line = { (reply: DemoChatHub.Reply, id: Int64) in
            let record = try XCTUnwrap(reply.records.first { $0.recordName == ChatList.recordName })
            return try self.list(record).conversations.first { $0.id == id }?.lastLine
        }
        let turn = ChatTurnParams(conversationID: 2, mode: .send, text: "What is due?")
        let answered = try XCTUnwrap(hub.respond(kind: .chatTurn, params: try turn.wireParams()))
        XCTAssertEqual(try line(answered, 2), DemoChatHub.lastLine(DemoChatHub.demoAnswer))
        let release = DemoSeed.Chat.Feeds.release
        let cancel = ChatCancelParams(conversationID: release, turnID: "demo-turn-release")
        let stopped = try XCTUnwrap(hub.respond(kind: .chatCancel, params: try cancel.wireParams()))
        XCTAssertEqual(try line(stopped, release), DemoChatHub.stoppedAnswer)

        XCTAssertEqual(DemoChatHub.lastLine(DemoChatHub.demoAnswer).count, 120)
        XCTAssertTrue(DemoChatHub.lastLine(DemoChatHub.demoAnswer).hasSuffix("…"))
        XCTAssertEqual(DemoChatHub.lastLine("\n  Two people\nare left"), "Two people")
        XCTAssertEqual(DemoChatHub.lastLine("#### Q3 roadmap\n- Billing"), "Q3 roadmap", "a heading's marks are dropped")
    }

    func testEveryListedChatHasAFeedThatDecodes() throws {
        let hub = DemoChatHub(transport: InMemoryCloudTransport())
        let list = try DemoSeed.Chat.list(now: Date())
        for entry in list.conversations {
            let feed = try feed(hub, entry.id)
            XCTAssertEqual(feed.conversation.title, entry.title)
            XCTAssertFalse(feed.messages.isEmpty, "chat \(entry.id) opens with its messages")
        }
        let release = try feed(hub, DemoSeed.Chat.Feeds.release)
        XCTAssertEqual(release.actions.map(\.status), ["pending", "pending"], "the release chat waits for two approvals")
        XCTAssertEqual(release.conversation.lease?.owner, "hub")
    }

    func testFeedRequestWritesTheChatsFeedRecord() throws {
        let hub = DemoChatHub(transport: InMemoryCloudTransport())
        let reply = try XCTUnwrap(hub.respond(
            kind: .chatFeedRequest, params: try ChatFeedRequestParams(conversationID: 3, purpose: .open).wireParams()))
        XCTAssertEqual(reply.records.map(\.recordName), [ChatFeed.recordName(conversationID: 3)])
        let prefetch = try XCTUnwrap(hub.respond(
            kind: .chatFeedRequest, params: try ChatFeedRequestParams(conversationID: 4, purpose: .prefetch).wireParams()))
        XCTAssertEqual(prefetch.records.map(\.recordName), [ChatFeed.recordName(conversationID: 4)], "a prefetch is answered too")
        let retry = try XCTUnwrap(hub.respond(
            kind: .chatFeedRequest, params: try ChatFeedRequestParams(conversationID: 0, purpose: .prefetch).wireParams()))
        XCTAssertEqual(retry.records.map(\.recordName), [ChatList.recordName], "conversation 0 asks for the list again")
    }

    func testTurnAppendsTheQuestionAndTheDemoAnswer() throws {
        let hub = DemoChatHub(transport: InMemoryCloudTransport())
        let params = ChatTurnParams(conversationID: 2, mode: .send, messageID: nil, text: "What is due this week?", attachmentIDs: [])
        let reply = try XCTUnwrap(hub.respond(kind: .chatTurn, params: try params.wireParams()))
        XCTAssertEqual(Set(reply.records.map(\.recordName)), [ChatFeed.recordName(conversationID: 2), ChatList.recordName])
        let feed = try feed(hub, 2)
        let user = try XCTUnwrap(feed.messages.dropLast().last)
        XCTAssertEqual(user.text, "What is due this week?")
        XCTAssertEqual(feed.messages.last?.text, DemoChatHub.demoAnswer)
        XCTAssertNil(feed.conversation.lease, "the answer is complete, the chat is free")
        XCTAssertEqual(reply.result?["user_message_id"], .integer(user.id))
        XCTAssertEqual(reply.result?["assistant_message_id"], .integer(try XCTUnwrap(feed.messages.last).id))
        let data = try JSONEncoder().encode(try XCTUnwrap(reply.result))
        let started = try ChatWireCoder.makeDecoder().decode(ChatTurnStarted.self, from: data)
        XCTAssertEqual(started.userMessageID, user.id, "the result reads as a Mac's turn result")
    }

    func testRegenerateReplacesTheLastAnswer() throws {
        let hub = DemoChatHub(transport: InMemoryCloudTransport())
        let before = try feed(hub, 2).messages.count
        let params = ChatTurnParams(conversationID: 2, mode: .regenerate, messageID: nil, text: "", attachmentIDs: [])
        _ = try XCTUnwrap(hub.respond(kind: .chatTurn, params: try params.wireParams()))
        let feed = try feed(hub, 2)
        XCTAssertEqual(feed.messages.count, before)
        XCTAssertEqual(feed.messages.last?.text, DemoChatHub.demoAnswer)
    }

    /// Regenerate on an earlier answer: that answer and everything after it go, the new one takes their place.
    func testRegenerateOfAnEarlierAnswerDropsWhatFollows() throws {
        let hub = DemoChatHub(transport: InMemoryCloudTransport())
        let send = ChatTurnParams(conversationID: 2, mode: .send, messageID: nil, text: "And next week?", attachmentIDs: [])
        _ = try XCTUnwrap(hub.respond(kind: .chatTurn, params: try send.wireParams()))
        let messages = try feed(hub, 2).messages
        let earlier = try XCTUnwrap(messages.dropLast(2).last { $0.role == "assistant" })
        let regenerate = ChatTurnParams(conversationID: 2, mode: .regenerate, messageID: earlier.id, text: "", attachmentIDs: [])
        _ = try XCTUnwrap(hub.respond(kind: .chatTurn, params: try regenerate.wireParams()))
        let after = try feed(hub, 2).messages
        XCTAssertEqual(after.count, messages.count - 2, "the later question and its answer are gone")
        XCTAssertFalse(after.contains { $0.text == "And next week?" })
        XCTAssertEqual(after.last?.text, DemoChatHub.demoAnswer)
    }

    func testEditReplacesTheQuestionAndWhatFollows() throws {
        let hub = DemoChatHub(transport: InMemoryCloudTransport())
        let question = try XCTUnwrap(try feed(hub, 2).messages.last { $0.role == "user" })
        let edit = ChatTurnParams(conversationID: 2, mode: .edit, messageID: question.id, text: "Only Q3, please", attachmentIDs: [])
        _ = try XCTUnwrap(hub.respond(kind: .chatTurn, params: try edit.wireParams()))
        let messages = try feed(hub, 2).messages
        XCTAssertFalse(messages.contains { $0.id == question.id })
        XCTAssertEqual(messages.dropLast().last?.text, "Only Q3, please")
        XCTAssertEqual(messages.last?.text, DemoChatHub.demoAnswer)
    }

    func testNewChatKeepsTheProjectItWasStartedIn() throws {
        let hub = DemoChatHub(transport: InMemoryCloudTransport())
        let params = ChatNewParams(clientKey: "k", projectID: DemoSeed.Chat.projectID)
        let created = try XCTUnwrap(hub.respond(kind: .chatNew, params: try params.wireParams()))
        let newest = try XCTUnwrap(try list(try XCTUnwrap(created.records.last)).conversations.first)
        XCTAssertEqual(newest.project?.name, DemoSeed.Chat.projectName, "the list files it under the project")
        XCTAssertEqual(try feed(hub, newest.id).conversation.project?.id, DemoSeed.Chat.projectID, "the open chat names it too")
    }

    func testNewChatKeepsTheRoutingItWasStartedWith() throws {
        for (routing, provider, model) in [
            (ChatRouting(mode: "pinned", provider: "codex", model: "gpt-5.6-sol"), "codex", "gpt-5.6-sol"),
            (ChatRouting(mode: "auto"), "claude", "")
        ] {
            let hub = DemoChatHub(transport: InMemoryCloudTransport())
            let created = try XCTUnwrap(hub.respond(kind: .chatNew, params: try ChatNewParams(clientKey: "k", routing: routing).wireParams()))
            guard case let .integer(id)? = created.result?["conversation_id"] else { return XCTFail("no conversation id") }
            let shown = try feed(hub, id).conversation
            XCTAssertEqual(shown.routing.mode, routing.mode)
            XCTAssertEqual(shown.routing.provider, routing.provider)
            XCTAssertEqual(shown.routing.model, routing.model)
            XCTAssertEqual(shown.actualProvider, provider)
            XCTAssertEqual(shown.actualModel, model)
        }
    }

    func testNewChatTakesItsTitleFromTheFirstQuestion() throws {
        let hub = DemoChatHub(transport: InMemoryCloudTransport())
        let created = try XCTUnwrap(hub.respond(kind: .chatNew, params: try ChatNewParams(clientKey: "k").wireParams()))
        guard case let .integer(id)? = created.result?["conversation_id"] else { return XCTFail("no conversation id") }
        let turn = ChatTurnParams(conversationID: id, mode: .send, messageID: nil, text: "Plan the offsite", attachmentIDs: [])
        let reply = try XCTUnwrap(hub.respond(kind: .chatTurn, params: try turn.wireParams()))
        XCTAssertEqual(try feed(hub, id).conversation.title, "Plan the offsite")
        let listRecord = try XCTUnwrap(reply.records.first { $0.recordName == ChatList.recordName })
        let entry = try list(listRecord).conversations.first { $0.id == id }
        XCTAssertEqual(entry?.title, "Plan the offsite", "the list shows the new title too")
    }

    /// Stop on the release chat: its approvals end unanswered, the answer says nothing was done, the list stops
    /// showing it as waiting.
    func testStopSettlesTheWaitingReleaseChat() throws {
        let hub = DemoChatHub(transport: InMemoryCloudTransport())
        let release = DemoSeed.Chat.Feeds.release
        let cancel = try ChatCancelParams(conversationID: release, turnID: "demo-turn-release").wireParams()
        let reply = try XCTUnwrap(hub.respond(kind: .chatCancel, params: cancel))
        let listRecord = try XCTUnwrap(reply.records.first { $0.recordName == ChatList.recordName })
        let entry = try XCTUnwrap(try list(listRecord).conversations.first { $0.id == release })
        XCTAssertNotEqual(entry.state, .waiting)
        let feed = try feed(hub, release)
        XCTAssertEqual(feed.actions.map(\.status), ["rejected", "rejected"])
        XCTAssertNil(feed.conversation.lease)
        XCTAssertEqual(feed.messages.last?.text, DemoChatHub.stoppedAnswer)
    }

    func testPinRenameAndDeleteChangeTheList() throws {
        let hub = DemoChatHub(transport: InMemoryCloudTransport())
        let manage = { (op: ChatManageOp, title: String?) in
            try XCTUnwrap(hub.respond(kind: .chatManage, params: try ChatManageParams(conversationID: 3, op: op, title: title).wireParams()))
        }
        let pinned = try list(try XCTUnwrap(try manage(.pin, nil).records.first))
        XCTAssertEqual(pinned.conversations.first { $0.id == 3 }?.pinned, true)
        let renamed = try manage(.rename, "Invoices")
        XCTAssertEqual(try list(try XCTUnwrap(renamed.records.last)).conversations.first { $0.id == 3 }?.title, "Invoices")
        XCTAssertEqual(try feed(hub, 3).conversation.title, "Invoices")
        let deletion = try manage(.delete, nil)
        XCTAssertEqual(deletion.deleted, [ChatFeed.recordName(conversationID: 3)], "its feed goes too")
        let deleted = try list(try XCTUnwrap(deletion.records.first))
        XCTAssertFalse(deleted.conversations.contains { $0.id == 3 })
        XCTAssertNil(hub.conversations[3])
    }

    func testReadClearsTheAnsweringMark() throws {
        let hub = DemoChatHub(transport: InMemoryCloudTransport())
        let reply = try XCTUnwrap(hub.respond(kind: .chatRead, params: try ChatReadParams(conversationID: 2, messageID: 0).wireParams()))
        let entry = try XCTUnwrap(try list(try XCTUnwrap(reply.records.first)).conversations.first { $0.id == 2 })
        XCTAssertEqual(entry.state, .read)
        XCTAssertNil(entry.leaseOwner, "the roadmap chat no longer shows as answering once read")
    }

    func testSearchWritesTheRecordTheQueryNames() throws {
        let hub = DemoChatHub(transport: InMemoryCloudTransport())
        let reply = try XCTUnwrap(hub.respond(kind: .chatSearch, params: try ChatSearchParams(query: "billing").wireParams()))
        let record = try XCTUnwrap(reply.records.first)
        XCTAssertEqual(record.recordName, ChatSearch.recordName(query: "billing"))
        let search = try ChatSearch.decode(payload: record.payload)
        XCTAssertTrue(search.hits.contains { $0.conversationID == 3 }, "the billing chat")
        XCTAssertFalse(search.hits.contains { $0.conversationID == DemoSeed.Chat.Feeds.meeting }, "a chat without the word")
    }

    /// Failure: a turn for a chat the demo does not have (a search cached by an earlier launch) is refused, so the
    /// text goes back to the composer instead of vanishing.
    func testATurnForAnUnknownChatIsRefused() throws {
        let hub = DemoChatHub(transport: InMemoryCloudTransport())
        let turn = ChatTurnParams(conversationID: 99_999, mode: .send, messageID: nil, text: "Hello?", attachmentIDs: [])
        XCTAssertEqual(hub.respond(kind: .chatTurn, params: try turn.wireParams())?.refused, true)
        XCTAssertEqual(hub.respond(kind: .chatTurn, params: ["conversation_id": .string("x")])?.refused, true, "params it cannot read")
    }

    func testAKindTheDemoDoesNotKnowGetsNoAnswer() throws {
        let hub = DemoChatHub(transport: InMemoryCloudTransport())
        XCTAssertNil(hub.respond(kind: .askAnswer, params: [:]))
        for kind in [ActionKind.tuneStart, .tuneTurn, .watchmanChatStart, .tuneBranchSelect] {
            XCTAssertEqual(hub.respond(kind: kind, params: [:])?.refused, true, "\(kind): refused at once, never left waiting")
        }
    }

    /// Failure: the demo hub's save fails — the action is echoed failed, so the send shows "Couldn't send" instead of
    /// waiting forever.
    func testAFailedSaveEchoesTheActionFailed() async throws {
        let store = try TestPhone.replica()
        let outbox = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: DemoSeed.device.deviceID)
        let hub = DemoChatHub(transport: FailingSaves())
        let params = try ChatFeedRequestParams(conversationID: 1, purpose: .open).wireParams()
        let id = try await outbox.enqueue(kind: .chatFeedRequest, entityRecordName: nil, params: params)
        await hub.answer(id: id, kind: .chatFeedRequest, params: params, outbox: outbox) {}
        let row = try XCTUnwrap(try store.pendingActions().first { $0.id == id })
        XCTAssertEqual(row.state, .failed)
        XCTAssertEqual(row.errorMessage, ChatSendCoordinator.couldNotSend)

        // A turn whose save fails leaves the hub as it was: the phone never saw it.
        let before = try feed(hub, 2).messages.count
        let turn = try ChatTurnParams(conversationID: 2, mode: .send, messageID: nil, text: "Lost?", attachmentIDs: []).wireParams()
        let turnID = try await outbox.enqueue(kind: .chatTurn, entityRecordName: nil, params: turn)
        await hub.answer(id: turnID, kind: .chatTurn, params: turn, outbox: outbox) {}
        XCTAssertEqual(try feed(hub, 2).messages.count, before)
        XCTAssertEqual(try XCTUnwrap(try store.pendingActions().first { $0.id == turnID }).state, .failed)
    }

    /// The whole demo path: the demo session's chats open a feed and answer a turn with no Mac.
    func testDemoSessionOpensAChatAndAnswersATurn() async throws {
        let defaults = try makeDefaults()
        let env = AppEnvironment(backend: .inMemoryDemo, defaults: defaults)
        for hub in DemoSeed.hubs {
            let session = try HubSession(
                transport: InMemoryCloudTransport(), replicaPath: try makeReplicaPath(), backend: .inMemoryDemo, hubID: hub.hubID,
                defaults: defaults, recordingsDirectory: try makeRecordingsDirectory()
            )
            addTeardownBlock { @MainActor in session.stop() }
            env.add(session)
        }
        env.activate(DemoSeed.primary.hubID)
        _ = try AppRoot.demo(env, defaults: defaults)
        XCTAssertNotNil(env.activeSession.demoChats, "the demo session answers its chats")
        let center = env.activeSession.chats
        try await poll({ center.snapshot.list != nil && env.workbenchReplica.snapshot.heartbeat != nil
            && !env.workbenchReplica.snapshot.grants.isEmpty }, "the demo list")
        XCTAssertFalse(center.prefetches, "the demo writes no feed nobody asked for")
        let client = center.client
        let inputs = ChatsGateInputs.current(env, shot: nil, center: center, now: Date())
        client.setGate(ChatsGateModel(inputs))

        // The failed post's card offers no decision here: it says where the retry is, so the demo has none to answer.
        let notes = try feed(try XCTUnwrap(env.activeSession.demoChats), DemoSeed.Chat.Feeds.notes)
        let approval = try XCTUnwrap(notes.messages.flatMap { $0.parts ?? [] }.first { $0.kind == ChatPartKind.approval })
        let card = ChatApprovalCardModel(
            payload: try XCTUnwrap(try approval.decodePayload(ChatApprovalPayload.self)),
            permissions: try XCTUnwrap(inputs.grant).permissionsAllowed, online: true, inFlight: false, failure: nil, host: inputs.host,
            retryDismiss: inputs.heartbeat?.capabilities?.chatRetryAndDismiss == true
        )
        XCTAssertEqual(card.settledNote, ChatText.retryElsewhere(.mac))
        XCTAssertFalse(card.canAnswer)

        let roadmap = DemoSeed.Chat.Feeds.roadmap
        let reader = Task { @MainActor in
            for await _ in client.feed(roadmap) {}
        }
        addTeardownBlock { reader.cancel() }
        try await pollBounded({ center.snapshot.feeds[roadmap] != nil }, "the chat opens")

        // A file staged in the draft goes with the turn: the demo takes the upload at once.
        XCTAssertNil(center.attach(data: Data("notes".utf8), fileName: "notes.md", conversation: roadmap))
        let echo = try await client.send(.turn(ChatTurnRequest(
            conversationID: roadmap, mode: .send, text: "What is due this week?", clientKey: "demo-1",
            draft: ChatTurnDraft(text: "What is due this week?"))))
        guard case .applied = echo else { return XCTFail("the turn was not answered: \(echo)") }
        try await pollBounded({
            center.snapshot.feeds[roadmap]?.feed.messages.last?.text == DemoChatHub.demoAnswer
        }, "the demo answer reached the feed")
        let question = try XCTUnwrap(center.snapshot.feeds[roadmap]?.feed.messages.last { $0.role == "user" })
        XCTAssertEqual(question.attachments.map(\.name), ["notes.md"], "the staged file went with the turn and shows as a pill")

        // A deleted chat takes its feed record along, so a stale search hit ends as gone.
        let hub = try XCTUnwrap(env.activeSession.demoChats)
        _ = try await hub.sender(outbox: env.activeSession.outbox)(ChatManageParams(conversationID: roadmap, op: .delete))
        try await pollBounded({ center.snapshot.feeds[roadmap] == nil }, "the deleted chat's feed is gone")
    }

    /// A regenerate or an edit whose message went meanwhile is refused; the chat stays as it was.
    func testATurnOnAMessageThatWentIsRefused() throws {
        let hub = DemoChatHub(transport: InMemoryCloudTransport())
        let before = try XCTUnwrap(hub.conversations[2]).messages.map(\.id)
        for mode in [ChatTurnMode.regenerate, .retry, .continue, .edit] {
            let turn = ChatTurnParams(conversationID: 2, mode: mode, messageID: 999_999, text: "Again", attachmentIDs: [])
            let reply = try XCTUnwrap(hub.respond(kind: .chatTurn, params: try turn.wireParams()))
            XCTAssertEqual(reply.reason, .notFound, "\(mode)")
            XCTAssertEqual(hub.conversations[2]?.messages.map(\.id), before, "\(mode)")
        }
    }

    /// A chat the owner named "New chat" keeps that name after its first question.
    func testARenameToNewChatIsKept() throws {
        let hub = DemoChatHub(transport: InMemoryCloudTransport())
        let created = try XCTUnwrap(hub.respond(kind: .chatNew, params: try ChatNewParams(clientKey: "k").wireParams()))
        guard case let .integer(id)? = created.result?["conversation_id"] else { return XCTFail("no conversation id") }
        let rename = ChatManageParams(conversationID: id, op: .rename, title: "New chat")
        XCTAssertFalse(try XCTUnwrap(hub.respond(kind: .chatManage, params: try rename.wireParams())).refused)
        let turn = ChatTurnParams(conversationID: id, mode: .send, messageID: nil, text: "Plan the offsite", attachmentIDs: [])
        XCTAssertFalse(try XCTUnwrap(hub.respond(kind: .chatTurn, params: try turn.wireParams())).refused)
        XCTAssertEqual(hub.conversations[id]?.messages.first?.text, "Plan the offsite", "the first question was taken")
        XCTAssertEqual(hub.conversations[id]?.title, "New chat")
    }

    /// A chat the demo does not have (a stale hit, a deleted chat) is refused not_found: the screen says it is gone at once.
    func testAFeedForAChatTheDemoDoesNotHaveIsGone() throws {
        let hub = DemoChatHub(transport: InMemoryCloudTransport())
        let open = try ChatFeedRequestParams(conversationID: 999_999, purpose: .open).wireParams()
        let reply = try XCTUnwrap(hub.respond(kind: .chatFeedRequest, params: open))
        XCTAssertTrue(reply.refused)
        XCTAssertEqual(reply.reason, .notFound)
    }
}

/// A transport whose saves always fail.
private actor FailingSaves: CloudSyncTransport {
    struct SaveFailed: Error {}

    func save(_ records: [CloudRecord]) async throws { throw SaveFailed() }
    func delete(recordNames: [String], in zone: CloudZoneID) async throws {}
    func changes(in zone: CloudZoneID, since token: CloudChangeToken?) async throws -> CloudChangeBatch {
        CloudChangeBatch(changed: [], deletedRecordNames: [], newToken: CloudChangeToken(value: 0))
    }
}
