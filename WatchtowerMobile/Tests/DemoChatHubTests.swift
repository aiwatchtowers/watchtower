import ChatWire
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
        XCTAssertNil(hub.respond(
            kind: .chatFeedRequest, params: try ChatFeedRequestParams(conversationID: 0, purpose: .prefetch).wireParams()),
            "the prefetch is left unanswered, as with a Mac that has nothing to prefetch")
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

    func testNewChatTakesItsTitleFromTheFirstQuestion() throws {
        let hub = DemoChatHub(transport: InMemoryCloudTransport())
        let created = try XCTUnwrap(hub.respond(kind: .chatNew, params: try ChatNewParams(clientKey: "k").wireParams()))
        guard case let .integer(id)? = created.result?["conversation_id"] else { return XCTFail("no conversation id") }
        let turn = ChatTurnParams(conversationID: id, mode: .send, messageID: nil, text: "Plan the offsite", attachmentIDs: [])
        let reply = try XCTUnwrap(hub.respond(kind: .chatTurn, params: try turn.wireParams()))
        XCTAssertEqual(try feed(hub, id).conversation.title, "Plan the offsite")
        let listRecord = try XCTUnwrap(reply.records.first { $0.recordName == ChatList.recordName })
        XCTAssertNotNil(listRecord)
    }

    func testApprovalsSettleTheReleaseChat() throws {
        let hub = DemoChatHub(transport: InMemoryCloudTransport())
        let release = DemoSeed.Chat.Feeds.release
        let approve = { (id: Int64) in
            try ChatActionAnswerParams(actionID: id, decision: .approve, argsSHA256: "demo-\(id)").wireParams()
        }
        _ = try XCTUnwrap(hub.respond(kind: .chatActionAnswer, params: try approve(31)))
        XCTAssertNotNil(try feed(hub, release).conversation.lease, "one approval still waits")
        let last = try XCTUnwrap(hub.respond(kind: .chatActionAnswer, params: try approve(32)))
        XCTAssertTrue(last.records.contains { $0.recordName == ChatList.recordName }, "the list stops showing the chat as waiting")
        let feed = try feed(hub, release)
        XCTAssertEqual(feed.actions.map(\.status), ["applied", "applied"])
        XCTAssertNil(feed.conversation.lease)
        XCTAssertEqual(feed.messages.last?.text, DemoChatHub.approvedAnswer)
        XCTAssertEqual(feed.messages.last?.status, "complete")
    }

    func testSearchWritesTheRecordTheQueryNames() throws {
        let hub = DemoChatHub(transport: InMemoryCloudTransport())
        let reply = try XCTUnwrap(hub.respond(kind: .chatSearch, params: try ChatSearchParams(query: "billing").wireParams()))
        XCTAssertEqual(reply.records.map(\.recordName), [ChatSearch.recordName(query: "billing")])
    }

    func testAKindTheDemoDoesNotKnowGetsNoAnswer() throws {
        let hub = DemoChatHub(transport: InMemoryCloudTransport())
        XCTAssertNil(hub.respond(kind: .askAnswer, params: [:]))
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
        try await poll({ center.snapshot.list != nil && env.workbenchReplica.snapshot.heartbeat != nil }, "the demo list")
        let client = center.client
        client.setGate(ChatsGateModel(ChatsGateInputs.current(env, shot: nil, center: center, now: Date())))

        var updates = client.feed(DemoSeed.Chat.Feeds.roadmap).makeAsyncIterator()
        let opened = await updates.next()
        XCTAssertNotNil(opened, "the chat opens")

        let echo = try await client.send(.turn(ChatTurnRequest(
            conversationID: DemoSeed.Chat.Feeds.roadmap, mode: .send, text: "What is due this week?", clientKey: "demo-1")))
        guard case .applied = echo else { return XCTFail("the turn was not answered: \(echo)") }
        try await poll({
            center.snapshot.feeds[DemoSeed.Chat.Feeds.roadmap]?.feed.messages.last?.text == DemoChatHub.demoAnswer
        }, "the demo answer reached the feed")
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
