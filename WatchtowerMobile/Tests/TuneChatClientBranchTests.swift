import ChatUI
import ChatWire
import SwiftUI
import WatchtowerKit
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The Watchman goal chat on a phone opened over the relay, its record published by the tests (#3014 D8b).
@MainActor
class WatchmanBranchHarness: XCTestCase {
    var sleeper: TickSleeper!
    var recorder: RecordingChatSender!
    static let phone = "PHONE-0000-4000-8000-000000000001"
    static let chat: Int64 = 9
    /// The hub's refusal of a turn or a select made off the shown branch (`tuneFormStaleMessage`).
    static let staleLine = "This chat changed meanwhile, so this no longer applies — check the chat and try again"

    override func setUp() async throws {
        sleeper = TickSleeper()
        recorder = RecordingChatSender()
    }

    override func tearDown() async throws {
        sleeper.cancelAll()
    }

    func applied(_ index: Int, _ kind: ActionKind, _ result: [String: JSONValue] = [:]) -> ActionRequestPayload {
        var echo = ActionRequestPayload(id: RecordingChatSender.actionID(index), kind: kind, entityID: nil, createdAt: ChatFixture.now)
        echo.status = .applied
        echo.result = result
        return echo
    }

    func refuse(_ center: ChatsCenter, _ index: Int, _ reason: ActionReason?, _ message: String) {
        var snapshot = center.snapshot
        snapshot.failures[RecordingChatSender.actionID(index)] = ChatActionFailure(reason: reason, message: message)
        center.apply(snapshot)
    }

    nonisolated static func inputs(mac: MacReachability = .online) -> ChatsGateInputs {
        ChatFixture.inputs(heartbeat: nil, grant: ChatFixture.grant(chat: true, device: phone), mac: mac)
    }

    /// The goal chat's shown branch: owner message 1, its reply 2 (one of two: 2 and 3).
    nonisolated static func messages(replyStatus: String = "complete", errorCode: String? = nil) -> [ChatFeed.Message] {
        [
            ChatFixture.message(1, "user", "How far?"),
            ChatFixture.message(2, "assistant", "Two criteria left", status: replyStatus, errorCode: errorCode,
                                siblings: .init(index: 1, count: 2, ids: [2, 3]))
        ]
    }

    nonisolated static func record(
        branches: Bool = true,
        messages: [ChatFeed.Message] = messages(),
        running: Bool = false,
        runningMessageID: Int64? = nil,
        notes: Set<Int64> = [],
        more: Bool = false,
        taken: [TuneFeed.Taken]? = nil,
        checking: Bool = false
    ) -> TuneFeed {
        TuneFeed(
            feed: ChatFeed(conversation: .init(id: chat, title: "Goal"), messages: messages),
            running: running, stoppable: running && !checking, turnID: running && !checking ? "hub-K" : nil, startedBy: nil,
            proposals: [], notice: nil, more: more, branches: branches, runningMessageID: runningMessageID, notes: notes,
            taken: taken, checking: checking
        )
    }

    func publish(_ center: ChatsCenter, _ tune: TuneFeed) {
        var snapshot = center.snapshot
        snapshot.tuneFeeds[Self.chat] = tune
        center.apply(snapshot)
    }

    /// A session's Watchman chat on screen on chat 9, its record published.
    func openedWatchman(_ center: ChatsCenter, _ tune: TuneFeed = record()) async throws -> InboxTuneSession {
        let made = center.watchmanChat(sessionID: 412, targetID: 318, deviceID: Self.phone)
        made.setVisible(true)
        made.follow(Self.inputs())
        addTeardownBlock { @MainActor in made.setVisible(false) }
        let started = { self.recorder.sent.firstIndex { $0.kind == .watchmanChatStart } }
        try await pollBounded({ started() != nil }, "watchman_chat_start sent")
        center.receiveApplied(applied(try XCTUnwrap(started()) + 1, .watchmanChatStart, ["conversation_id": .integer(Self.chat)]))
        try await pollBounded({ made.conversation.conversationID == Self.chat && made.conversation.reachability == .connected }, "on chat 9")
        publish(center, tune)
        let count = tune.feed.messages.count
        try await pollBounded({ made.conversation.messages.count == count }, "the record shows")
        return made
    }

    /// The Tune chat on screen on chat 9, its record published.
    func openedTune(_ center: ChatsCenter, _ tune: TuneFeed) async throws -> InboxTuneSession {
        let session = center.tuneSession(folderID: 7, deviceID: Self.phone)
        session.setVisible(true)
        session.follow(Self.tuneInputs)
        addTeardownBlock { @MainActor in session.setVisible(false) }
        let started = { self.recorder.sent.firstIndex { $0.kind == .tuneStart } }
        try await pollBounded({ started() != nil }, "tune_start sent")
        let index = try XCTUnwrap(started()) + 1
        center.receiveApplied(applied(index, .tuneStart, ["conversation_id": .integer(Self.chat)]))
        try await pollBounded { session.conversation.conversationID == Self.chat && session.conversation.reachability == .connected }
        publish(center, tune)
        try await pollBounded({ session.conversation.messages.count == tune.feed.messages.count }, "the record shows")
        return session
    }

    static var tuneInputs: ChatsGateInputs {
        ChatFixture.inputs(heartbeat: tuneHeartbeat, grant: ChatFixture.grant(chat: true, device: phone))
    }

    private static let tuneHeartbeat = HeartbeatPayload(
        updatedAt: ChatFixture.now, appVersion: "1.0", hubID: "hub", macName: "Acme Mac", flavor: .default,
        lastPublishAt: nil, lastRelayAt: nil, relayBacklog: 0, accounts: [],
        enabledAt: ChatFixture.now, ownerUser: "", sharing: .none, hubKind: nil,
        capabilities: HeartbeatCapabilities(chat: "on", inboxTune: "on")
    )

    func sentIndex(_ kind: ActionKind) throws -> Int {
        try XCTUnwrap(recorder.sent.lastIndex { $0.kind == kind }) + 1
    }

    func finished<T: Sendable>(_ task: Task<T, Never>) async throws -> T {
        let box = BranchResultBox<T>()
        Task { @MainActor in box.value = await task.value }
        try await pollBounded({ box.value != nil }, "the task finished")
        return try XCTUnwrap(box.value)
    }
}

@MainActor
final class BranchResultBox<T> {
    var value: T?
}

/// The goal chat's edit, regenerate, retry and branch select on the wire: modes, message ids, keys, refusals.
@MainActor
final class TuneChatClientBranchTests: WatchmanBranchHarness {
    func testEditSendsModeAndMessageID() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        made.composer.beginEditing(try XCTUnwrap(made.conversation.messages.first))
        made.composer.draft = "How far now?"
        let send = Task { await made.composer.send() }
        try await pollBounded({ (try? self.recorder.params(TuneTurnParams.self).count) == 1 }, "tune_turn sent")
        let turn = try XCTUnwrap(try recorder.params(TuneTurnParams.self).first)
        XCTAssertEqual(turn.turnMode, .edit)
        XCTAssertEqual(turn.messageID, 1)
        XCTAssertEqual(turn.text, "How far now?")
        XCTAssertEqual(turn.conversationID, Self.chat)
        center.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(4)]))
        let sent = try await finished(send)
        XCTAssertTrue(sent)
        XCTAssertNil(made.composer.editing, "the edit is done")
    }

    func testRegenerateSendsModeNoTextNoFiles() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        XCTAssertNil(center.attach(data: Data("notes".utf8), fileName: "notes.md", conversation: Self.chat))
        let regenerate = Task { await made.conversation.regenerate(2) }
        try await pollBounded({ (try? self.recorder.params(TuneTurnParams.self).count) == 1 }, "tune_turn sent")
        let sent = try XCTUnwrap(recorder.sent.first { $0.kind == .tuneTurn })
        let turn = try TuneTurnParams(wireParams: sent.params)
        XCTAssertEqual(turn.turnMode, .regenerate)
        XCTAssertEqual(turn.messageID, 2)
        XCTAssertEqual(turn.text, "")
        XCTAssertNil(sent.params["attachment_ids"], "a regenerate carries no files")
        XCTAssertEqual(center.drafts.draft(Self.chat).attachments.map(\.name), ["notes.md"], "the staged pill stays for the next send")
        center.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(1)]))
        _ = try await finished(regenerate)
        XCTAssertNil(made.conversation.notice)
    }

    /// A retry is the tower's regenerate of the failed reply.
    func testRetryGoesAsRegenerate() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center, Self.record(messages: Self.messages(replyStatus: "error", errorCode: "internal")))
        let retry = Task { await made.conversation.retry(2) }
        try await pollBounded({ (try? self.recorder.params(TuneTurnParams.self).count) == 1 }, "tune_turn sent")
        let turn = try XCTUnwrap(try recorder.params(TuneTurnParams.self).first)
        XCTAssertEqual(turn.mode, "regenerate")
        XCTAssertEqual(turn.messageID, 2)
        center.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(1)]))
        _ = try await finished(retry)
    }

    func testBranchSelectUsesTuneBranchSelect() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        let select = Task { await made.conversation.selectBranch(3) }
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneBranchSelect } }, "tune_branch_select sent")
        XCTAssertEqual(try recorder.params(TuneBranchSelectParams.self), [TuneBranchSelectParams(conversationID: Self.chat, messageID: 3)])
        center.receiveApplied(applied(try sentIndex(.tuneBranchSelect), .tuneBranchSelect))
        _ = try await finished(select)
        XCTAssertNil(made.conversation.notice)
    }

    /// A Mac turn committed first (or the Mac switched the branch): the hub refuses the later turn with `conflict`
    /// and its sentence, which shows under the field, never swallowed.
    func testStaleConflictShowsAVisibleLine() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        let regenerate = Task { await made.conversation.regenerate(2) }
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneTurn } }, "tune_turn sent")
        refuse(center, try sentIndex(.tuneTurn), .conflict, Self.staleLine)
        _ = try await finished(regenerate)
        XCTAssertEqual(made.conversation.notice, Self.staleLine)
        XCTAssertEqual(made.composer.line, Self.staleLine)
    }

    /// The same for a branch select made off a branch the Mac moved meanwhile.
    func testStaleBranchSelectShowsAVisibleLine() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        let select = Task { await made.conversation.selectBranch(3) }
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneBranchSelect } }, "tune_branch_select sent")
        refuse(center, try sentIndex(.tuneBranchSelect), .conflict, Self.staleLine)
        _ = try await finished(select)
        XCTAssertEqual(made.composer.line, Self.staleLine)
    }

    /// Failure part-way: the tower refuses the edit; the text comes back in the field, still editing message 1.
    func testEditRefusedRestoresEditing() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        made.composer.beginEditing(try XCTUnwrap(made.conversation.messages.first))
        made.composer.draft = "How far now?"
        let send = Task { await made.composer.send() }
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneTurn } }, "tune_turn sent")
        refuse(center, try sentIndex(.tuneTurn), .writeFailed, "Your Mac couldn't start this reply")
        let sent = try await finished(send)
        XCTAssertFalse(sent)
        XCTAssertEqual(made.composer.draft, "How far now?")
        XCTAssertEqual(made.composer.editing, 1, "still the edit of message 1")
        XCTAssertEqual(made.composer.line, "Your Mac couldn't start this reply")
    }

    /// Host closed: with the Mac away nothing goes, and the refusal says so.
    func testOfflineRefusesWithoutSending() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        made.follow(Self.inputs(mac: .asleep(lastSeen: ChatFixture.now)))
        let client = made.client
        let regenerate = try await client.send(.turn(ChatTurnRequest(conversationID: Self.chat, mode: .regenerate, messageID: 2,
                                                                     text: "", clientKey: "k")))
        guard case let .refused(code, _) = regenerate else { return XCTFail("refused expected") }
        XCTAssertEqual(code, "unreachable")
        let select = try await client.send(.branchSelect(messageID: 3))
        guard case let .refused(selectCode, _) = select else { return XCTFail("refused expected") }
        XCTAssertEqual(selectCode, "unreachable")
        XCTAssertFalse(recorder.sent.contains { $0.kind == .tuneTurn || $0.kind == .tuneBranchSelect })
    }

    /// An older tower's record has no `branches`: edit, regenerate, retry and a select answer "unsupported" and send
    /// nothing, whatever `siblings` the record carries.
    func testOldTowerWithoutBranchesAnswersUnsupported() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center, Self.record(branches: false))
        let client = made.client
        for mode in [ChatTurnMode.edit, .regenerate, .retry] {
            let echo = try await client.send(.turn(ChatTurnRequest(conversationID: Self.chat, mode: mode, messageID: 2,
                                                                   text: "x", clientKey: "k-\(mode)")))
            guard case let .refused(code, _) = echo else { return XCTFail("\(mode): refused expected") }
            XCTAssertEqual(code, "unsupported", "\(mode)")
        }
        let select = try await client.send(.branchSelect(messageID: 3))
        guard case let .refused(code, _) = select else { return XCTFail("refused expected") }
        XCTAssertEqual(code, "unsupported")
        XCTAssertFalse(recorder.sent.contains { $0.kind == .tuneTurn || $0.kind == .tuneBranchSelect })
    }

    /// Lost answer and restart: an edit kept in `chat_outgoing` keeps its mode, message and key; the outbox resends the
    /// params it holds (the same three, so the hub answers the repeated key with its first turn), and a relaunch that
    /// finds the turn still queued waits for it by its key.
    func testOutboxResendKeepsModeMessageAndKey() async throws {
        let copy = try ChatOfflineCopy(path: nil)
        let sleeper: TickSleeper = sleeper
        let first = ChatsCenter(sender: recorder.sender, copy: copy, now: { ChatFixture.now }, sleep: { try await sleeper.sleep($0) })
        let made = try await openedWatchman(first)
        made.composer.beginEditing(try XCTUnwrap(made.conversation.messages.first))
        made.composer.draft = "How far now?"
        let send = Task { await made.composer.send() }
        try await pollBounded({ (try? copy.outgoing().sends.first?.turnActionID) != nil }, "kept")
        let kept = try XCTUnwrap(try copy.outgoing().sends.first)
        XCTAssertEqual(kept.mode, "edit")
        XCTAssertEqual(kept.messageID, 1)
        let sent = try XCTUnwrap(recorder.sent.first { $0.kind == .tuneTurn })
        let wire = try TuneTurnParams(wireParams: sent.params)
        XCTAssertEqual(wire.clientKey, kept.clientKey)
        XCTAssertEqual(wire.turnMode, .edit)
        XCTAssertEqual(wire.messageID, 1)
        let turn = try XCTUnwrap(kept.turnActionID)

        // Killed. The next launch finds the same turn still in the outbox, its params as first sent.
        let second = ChatsCenter(sender: RecordingChatSender().sender, copy: copy, now: { ChatFixture.now },
                                 sleep: { try await sleeper.sleep($0) })
        var queued = ChatsSnapshot()
        queued.queued = [turn: QueuedChatAction(kind: .tuneTurn, params: sent.params)]
        second.apply(queued)
        let pending = try XCTUnwrap(second.sending.pending[Self.chat], "waits for the queued turn")
        XCTAssertEqual(pending.mode, .edit)
        XCTAssertEqual(pending.clientKey, kept.clientKey)
        XCTAssertEqual(try copy.outgoing().sends.map(\.mode), ["edit"])

        // Applied: the kept send goes, nothing is resent twice.
        var done = ChatsSnapshot()
        done.queued = [:]
        second.apply(done)
        XCTAssertTrue(try copy.outgoing().sends.isEmpty)
        first.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(4)]))
        _ = try await finished(send)
    }

    /// With `branches`, the live reply is the one the hub names (`running_message_id`), not the newest assistant row;
    /// none is named, none is live.
    func testRunningMessageIDOnlyWithBranches() {
        let messages = Self.messages(replyStatus: "partial")
        let named = TuneChatClient.chatFeed(Self.record(messages: messages, running: true, runningMessageID: 3), deviceID: Self.phone)
        XCTAssertNotEqual(named.messages.last?.status, ChatMessageStatus.pending, "reply 2 is not the one being written")
        let unnamed = TuneChatClient.chatFeed(Self.record(messages: messages, running: true, runningMessageID: nil), deviceID: Self.phone)
        XCTAssertNotEqual(unnamed.messages.last?.status, ChatMessageStatus.pending)
        let own = TuneChatClient.chatFeed(Self.record(messages: messages, running: true, runningMessageID: 2), deviceID: Self.phone)
        XCTAssertEqual(own.messages.last?.status, ChatMessageStatus.pending)
        // An older tower: the newest partial reply is live while running, as before.
        let old = TuneChatClient.chatFeed(Self.record(branches: false, messages: messages, running: true, runningMessageID: 3),
                                          deviceID: Self.phone)
        XCTAssertEqual(old.messages.last?.status, ChatMessageStatus.pending)
    }

    /// A reply the phone restates (its own siblings, live or stopped) keeps its edit cards.
    func testARestatedReplyKeepsItsEditedArtifacts() {
        let edited = ChatFeed.EditedArtifact(key: "q4", kind: "document", title: "Q4 plan", version: 4, passages: 2)
        let messages = [ChatFeed.Message(id: 2, role: "assistant", text: "Changed it.", status: ChatMessageStatus.partial,
                                         createdAt: ChatFixture.now, editedArtifacts: [edited])]
        for (branches, running) in [(false, false), (false, true), (true, false), (true, true)] {
            let shown = TuneChatClient.chatFeed(Self.record(branches: branches, messages: messages, running: running, runningMessageID: 2),
                                                deviceID: Self.phone)
            XCTAssertEqual(shown.messages.first?.editedArtifacts, [edited], "branches \(branches), running \(running)")
        }
    }
}

/// The goal chat's row controls follow the record's `branches` only; the Inbox Tune sheet keeps none.
@MainActor
final class InboxTuneSessionBranchTests: WatchmanBranchHarness {
    func testWatchmanFeedWithBranchesShowsControls() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center)
        let context = made.feedContext(openURL: { _ in }, copy: { _ in })
        XCTAssertTrue(context.rowActions.allowsEdit)
        XCTAssertTrue(context.rowActions.allowsRegenerate)
        XCTAssertEqual(made.conversation.messages.last?.siblings.count, 2, "the switcher shows")
        context.rowActions.edit(try XCTUnwrap(made.conversation.messages.first))
        XCTAssertEqual(made.composer.editing, 1)
        XCTAssertEqual(made.composer.draft, "How far?")
    }

    /// An older tower: no `branches`, so its siblings are dropped (no switcher) and edit/regenerate stay off.
    func testOldTowerFeedHidesBranchControls() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center, Self.record(branches: false))
        let context = made.feedContext(openURL: { _ in }, copy: { _ in })
        XCTAssertFalse(context.rowActions.allowsEdit || context.rowActions.allowsRegenerate)
        XCTAssertEqual(made.conversation.messages.last?.siblings.count, 1, "no switcher")
        XCTAssertFalse(context.partActions.canRetry?(2) ?? true, "no retry")
        XCTAssertNotNil(context.rowActions.quote, "quoting stays")
    }

    func testInboxTuneStaysWithoutEdit() {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = center.tuneSession(folderID: 7, deviceID: Self.phone)
        let context = made.feedContext(openURL: { _ in }, copy: { _ in })
        XCTAssertFalse(context.rowActions.allowsEdit || context.rowActions.allowsRegenerate)
        XCTAssertFalse(context.partActions.canRetry?(2) ?? true)
    }

    /// Retry only on the chat's newest failed reply (the Mac's rule): not on an older one, not while a turn runs.
    func testRetryOnlyOnTheNewestFailedReply() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        var messages = Self.messages(replyStatus: "error", errorCode: "internal")
        let made = try await openedWatchman(center, Self.record(messages: messages))
        var context = made.feedContext(openURL: { _ in }, copy: { _ in })
        XCTAssertTrue(context.partActions.canRetry?(2) ?? false, "the newest failed reply")
        XCTAssertFalse(context.partActions.canRetry?(1) ?? true, "an owner message")

        messages += [ChatFixture.message(5, "user", "And now?"), ChatFixture.message(6, "assistant", "Done")]
        publish(center, Self.record(messages: messages))
        try await pollBounded({ made.conversation.messages.count == 4 }, "newer messages")
        context = made.feedContext(openURL: { _ in }, copy: { _ in })
        XCTAssertFalse(context.partActions.canRetry?(2) ?? true, "an older failed reply")

        // A new turn runs: its reply 7 (in the record) is being written after the failed reply 2.
        let running = Self.messages(replyStatus: "error", errorCode: "internal")
            + [ChatFixture.message(6, "user", "Try again"), ChatFixture.message(7, "assistant", "", status: "partial")]
        publish(center, Self.record(messages: running, running: true, runningMessageID: 7))
        try await pollBounded({ made.conversation.isTurnRunning }, "a turn runs")
        context = made.feedContext(openURL: { _ in }, copy: { _ in })
        XCTAssertFalse(context.partActions.canRetry?(2) ?? true, "not while a turn runs")
    }
}
