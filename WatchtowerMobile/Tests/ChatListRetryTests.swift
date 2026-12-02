import ChatWire
import WatchtowerKit
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// "Couldn't load chats" → Retry (iPhone chat mockup 1h): the phone asks the hub to publish `chat_list` again with
/// `chat_feed_request` for conversation 0, which watches nothing.
@MainActor
final class ChatListRetryTests: XCTestCase {
    func testRetrySendsAFeedRequestForConversationZero() async throws {
        let recorder = RecordingChatSender()
        let center = ChatsCenter(sender: recorder.sender) { _ in }
        let queued = await center.retryList()
        XCTAssertTrue(queued)
        XCTAssertEqual(recorder.sent.map(\.kind), [.chatFeedRequest])
        let params = try ChatFeedRequestParams(wireParams: try XCTUnwrap(recorder.sent.first).params)
        XCTAssertEqual(params.conversationID, 0)
        XCTAssertEqual(params.purpose, .prefetch, "never counts as the phone looking at a chat")
    }

    func testARetryThatCannotBeQueuedSaysSo() async {
        let recorder = RecordingChatSender()
        recorder.fails = true
        let center = ChatsCenter(sender: recorder.sender) { _ in }
        let queued = await center.retryList()
        XCTAssertFalse(queued)
    }

    /// The queued request goes through the outbox with no entity, as every chat action.
    func testTheAppSenderQueuesThroughTheOutboxWithoutAnEntity() async throws {
        let sleeper = TickSleeper()
        let sleep: @Sendable (Duration) async throws -> Void = { try await sleeper.sleep($0) }
        let session = try HubSession(
            transport: InMemoryCloudTransport(), replicaPath: try makeReplicaPath(), backend: .inMemoryDemo,
            defaults: try makeDefaults(), recordingsDirectory: try makeRecordingsDirectory(), sleep: sleep
        )
        addTeardownBlock { @MainActor in sleeper.cancelAll() }
        closeAtTeardown(session)
        try await session.chats.sender(ChatFeedRequestParams(conversationID: 0, purpose: .prefetch))
        let pending = try session.store.pendingActions().filter { $0.action.kind == .chatFeedRequest }
        XCTAssertEqual(pending.count, 1)
        XCTAssertNil(pending.first?.entityRecordName)
        let params = try ChatFeedRequestParams(wireParams: try XCTUnwrap(pending.first).action.params)
        XCTAssertEqual(params.conversationID, 0)
    }

    /// A chat action refused for the grant puts the gate on "not allowed"; the next one that goes clears it.
    func testTheNewestChatRefusalIsTheGatesRefusal() {
        func action(_ id: String, _ kind: ActionKind, at seconds: TimeInterval) -> ActionRequestPayload {
            ActionRequestPayload(
                id: id, kind: kind, entityID: nil, params: [:], createdAt: ChatFixture.now.addingTimeInterval(seconds), deviceID: "phone"
            )
        }
        let refused = PendingAction(
            id: "a", action: action("a", .chatSearch, at: 0), entityRecordName: nil, createdAt: ChatFixture.now, state: .failed,
            errorMessage: "This phone may not use chat", reason: .deviceNotAllowed, result: nil, echoStatus: nil,
            actionSeq: nil, epoch: nil, delivery: nil, undeliveredReason: nil
        )
        XCTAssertEqual(ChatsSnapshot.refusal(in: [refused]), "This phone may not use chat")
        let later = PendingAction(
            id: "b", action: action("b", .chatFeedRequest, at: 5), entityRecordName: nil, createdAt: ChatFixture.now.addingTimeInterval(5),
            state: .pending, errorMessage: nil, reason: nil, result: nil, echoStatus: nil,
            actionSeq: nil, epoch: nil, delivery: nil, undeliveredReason: nil
        )
        XCTAssertNil(ChatsSnapshot.refusal(in: [refused, later]))
        let otherKind = PendingAction(
            id: "c", action: action("c", .sessionInput, at: 9), entityRecordName: nil, createdAt: ChatFixture.now.addingTimeInterval(9),
            state: .failed, errorMessage: "typing", reason: .deviceNotAllowed, result: nil, echoStatus: nil,
            actionSeq: nil, epoch: nil, delivery: nil, undeliveredReason: nil
        )
        XCTAssertEqual(ChatsSnapshot.refusal(in: [refused, otherKind]), "This phone may not use chat", "other kinds do not count")
    }

    /// #2574: an applied row leaves the outbox, so the old refusal stays the newest chat row; a chat action made
    /// after it that the hub applied clears it (with no grant record to decide), an older one does not.
    func testAChatActionAppliedAfterTheRefusalClearsIt() {
        let center = ChatsCenter(sender: RecordingChatSender().sender) { _ in }
        let refusedAt = ChatFixture.now
        center.apply(ChatsSnapshot(refusal: "This phone may not use chat", refusalAt: refusedAt))
        XCTAssertEqual(center.refusal, "This phone may not use chat")
        func applied(_ id: String, at seconds: TimeInterval) -> ActionRequestPayload {
            var action = ActionRequestPayload(
                id: id, kind: .chatFeedRequest, entityID: nil, createdAt: refusedAt.addingTimeInterval(seconds), deviceID: "phone"
            )
            action.status = .applied
            return action
        }
        center.receiveApplied(applied("older", at: -5))
        XCTAssertEqual(center.refusal, "This phone may not use chat", "an action made before the refusal proves nothing")
        center.receiveApplied(applied("newer", at: 5))
        XCTAssertNil(center.refusal)
        let gate = ChatsGateModel(ChatFixture.inputs(grant: nil, refusal: center.refusal))
        XCTAssertNotEqual(gate.state, .notAllowed)
        // A later refusal shows again.
        center.apply(ChatsSnapshot(refusal: "This phone may not use chat", refusalAt: refusedAt.addingTimeInterval(9)))
        XCTAssertEqual(center.refusal, "This phone may not use chat")
    }

    /// #2570: a chat action's echo without a message reads as its reason, never as the outbox's "(no message)"
    /// placeholder; another reason leaves the chat's own line ("Couldn't send that").
    func testAChatFailureWithoutAMessageReadsAsItsReason() {
        func failed(_ id: String, _ reason: ActionReason) -> PendingAction {
            let action = ActionRequestPayload(
                id: id, kind: .chatSearch, entityID: nil, params: [:], createdAt: ChatFixture.now, deviceID: "phone"
            )
            return PendingAction(
                id: id, action: action, entityRecordName: nil, createdAt: ChatFixture.now, state: .failed,
                errorMessage: ActionOutbox.noMessageFallback, reason: reason, result: nil, echoStatus: nil,
                actionSeq: nil, epoch: nil, delivery: nil, undeliveredReason: nil
            )
        }
        let failures = ChatsSnapshot.failures(in: [failed("a", .expired), failed("b", .notFound)])
        XCTAssertEqual(failures["a"], ChatActionFailure(reason: .expired, message: "Your tower did not get this in time — send it again"))
        XCTAssertEqual(failures["b"], ChatActionFailure(reason: .notFound, message: ""))
        XCTAssertEqual(RelayChatClient.refusal(.notFound, ""), .refused(code: "not_found", message: ChatSendCoordinator.couldNotSend))
    }
}
