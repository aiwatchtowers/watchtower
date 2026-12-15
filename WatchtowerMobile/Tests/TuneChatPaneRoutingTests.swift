import ChatUI
import ChatWire
import WatchtowerKit
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// The Watchman goal chat's model pill on the phone (#3014 D-M5, ask #2574): Claude, Codex or Auto, from the record's
/// `models`, travelling with the next `tune_turn`. An older tower sends no `models`, so there is no pill.
@MainActor
final class TuneChatPaneRoutingTests: WatchmanBranchHarness {
    static let models: [ChatList.Model] = [
        .init(provider: "claude", model: "opus", displayName: "Claude", images: true, pdf: true),
        .init(provider: "codex", model: "gpt-x", displayName: "Codex", images: true, pdf: false)
    ]

    static let hubRefusal = "Only a Watchman chat picks its model, from Auto or a provider that runs tools."

    private func record(
        routing: ChatRouting? = ChatRouting(mode: "auto"),
        models: [ChatList.Model]? = models,
        running: Bool = false,
        messages: [ChatFeed.Message]? = nil
    ) -> TuneFeed {
        let base = messages.map { Self.record(messages: $0, running: running) } ?? Self.record(running: running)
        return TuneFeed(feed: base.feed, running: running, stoppable: running, turnID: base.turnID, startedBy: nil, proposals: [],
                        notice: nil, more: false, branches: true, routing: routing, models: models)
    }

    private func pinned(_ provider: String, _ model: String? = nil) -> ChatRouting {
        ChatRouting(mode: "pinned", provider: provider, model: model)
    }

    func testPillFromTheFeedModels() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center, record())
        XCTAssertTrue(made.routing.showsPill)
        XCTAssertEqual(made.routing.catalog?.providers.map(\.id), ["claude", "codex"])
        XCTAssertEqual(made.routing.catalog?.providers.map(\.displayName), ["Claude", "Codex"])
        XCTAssertTrue(made.routing.automatic, "no pick in the record is Auto")
        let labels = made.routing.menu.flatMap(\.items).map(\.label)
        XCTAssertTrue(labels.contains("Only Claude") && labels.contains("Only Codex"), "\(labels)")
    }

    func testOldTowerFeedHasNoPill() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center, record(routing: nil, models: nil))
        XCTAssertFalse(made.routing.showsPill)
    }

    func testPickTravelsWithTheNextTurn() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center, record())
        made.routing.selectProvider("codex")
        made.composer.draft = "Use the other model"
        let send = Task { await made.composer.send() }
        try await pollBounded({ (try? self.recorder.params(TuneTurnParams.self).count) == 1 }, "tune_turn sent")
        let turn = try XCTUnwrap(try recorder.params(TuneTurnParams.self).first)
        XCTAssertEqual(turn.routing, pinned("codex"))
        let wire = try XCTUnwrap(recorder.sent.first { $0.kind == .tuneTurn }).params["routing"]
        XCTAssertEqual(wire, .object(["mode": .string("pinned"), "provider": .string("codex")]))
        center.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(4)]))
        _ = try await finished(send)
    }

    /// Auto is a pick too: a chat pinned to Codex goes back to the global setting with `auto`.
    func testAutoPickGoesAsAuto() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center, record(routing: pinned("codex")))
        XCTAssertFalse(made.routing.automatic)
        made.routing.selectAutomatic()
        made.composer.draft = "Back to the default"
        let send = Task { await made.composer.send() }
        try await pollBounded({ (try? self.recorder.params(TuneTurnParams.self).count) == 1 }, "tune_turn sent")
        XCTAssertEqual(try recorder.params(TuneTurnParams.self).first?.routing, ChatRouting(mode: "auto"))
        center.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(4)]))
        _ = try await finished(send)
    }

    /// While a send is on its way the control takes no pick (D6, as the work chat). This sets the composer's carried
    /// pick directly, as a pick made before the send would have: it goes with the next turn only, never with the turn
    /// that was already on its way.
    func testACarriedPickGoesWithTheNextTurnNotTheOneOnItsWay() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center, record())
        made.composer.draft = "First"
        let first = Task { await made.composer.send() }
        try await pollBounded({ (try? self.recorder.params(TuneTurnParams.self).count) == 1 }, "first turn sent")
        made.routing.selectProvider("codex")
        XCTAssertNil(made.composer.routing, "the control is off while a send is on its way")
        made.composer.routing = pinned("codex")
        center.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(4)]))
        _ = try await finished(first)
        made.composer.draft = "Second"
        let second = Task { await made.composer.send() }
        try await pollBounded({ (try? self.recorder.params(TuneTurnParams.self).count) == 2 }, "second turn sent")
        let turns = try recorder.params(TuneTurnParams.self)
        XCTAssertNil(turns[0].routing, "the turn already on its way kept its own")
        XCTAssertEqual(turns[1].routing, pinned("codex"))
        center.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(5)]))
        _ = try await finished(second)
    }

    /// The hub confirmed the turn that carried the pick: the composer lets it go, so the pill shows the record.
    func testConfirmedPickIsLetGoAndTheRecordShows() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center, record())
        made.routing.selectProvider("codex")
        made.composer.draft = "Use the other model"
        let send = Task { await made.composer.send() }
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneTurn } }, "tune_turn sent")
        XCTAssertEqual(made.composer.routing, pinned("codex"), "carried until the hub confirms")
        center.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(4)]))
        _ = try await finished(send)
        XCTAssertNil(made.composer.routing)
        publish(center, record(routing: pinned("codex")))
        try await pollBounded({ made.routing.provider == "codex" }, "the record's pick shows")
    }

    /// The Mac changed the model between the phone's pick and the record: the phone's pick went with its confirmed
    /// turn and is gone, so the next turn never resends it over the Mac's.
    func testMacPickInBetweenIsNotOverriddenByTheNextTurn() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center, record())
        made.routing.selectProvider("codex")
        made.composer.draft = "First"
        let first = Task { await made.composer.send() }
        try await pollBounded({ (try? self.recorder.params(TuneTurnParams.self).count) == 1 }, "first turn sent")
        center.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(4)]))
        _ = try await finished(first)
        publish(center, record(routing: pinned("claude")))
        try await pollBounded({ made.routing.provider == "claude" }, "the Mac's pick shows")
        made.composer.draft = "Second"
        let second = Task { await made.composer.send() }
        try await pollBounded({ (try? self.recorder.params(TuneTurnParams.self).count) == 2 }, "second turn sent")
        let turns = try recorder.params(TuneTurnParams.self)
        XCTAssertEqual(turns[0].routing, pinned("codex"))
        XCTAssertNil(turns[1].routing, "nothing of this phone's old pick")
        center.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(5)]))
        _ = try await finished(second)
    }

    /// A Regenerate (and so a Retry) carries the pending pick as a send does.
    func testRegenerateCarriesThePendingPick() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center, record())
        made.routing.selectProvider("codex")
        let regenerate = Task { await made.conversation.regenerate(2) }
        try await pollBounded({ (try? self.recorder.params(TuneTurnParams.self).count) == 1 }, "tune_turn sent")
        let turn = try XCTUnwrap(try recorder.params(TuneTurnParams.self).first)
        XCTAssertEqual(turn.turnMode, .regenerate)
        XCTAssertEqual(turn.routing, pinned("codex"))
        center.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(1)]))
        _ = try await finished(regenerate)
        XCTAssertNil(made.composer.routing, "confirmed, so let go")
    }

    /// A send sent again after a refusal repeats the routing: the pick stayed carried.
    func testASendRepeatedAfterARefusalRepeatsTheRouting() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center, record())
        made.routing.selectProvider("codex")
        made.composer.draft = "Use the other model"
        let first = Task { await made.composer.send() }
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneTurn } }, "tune_turn sent")
        refuse(center, try sentIndex(.tuneTurn), .writeFailed, "Your Mac couldn't start this reply")
        let sent = try await finished(first)
        XCTAssertFalse(sent)
        let again = Task { await made.composer.send() }
        try await pollBounded({ (try? self.recorder.params(TuneTurnParams.self).count) == 2 }, "sent again")
        let turns = try recorder.params(TuneTurnParams.self)
        XCTAssertEqual(turns.map(\.routing), [pinned("codex"), pinned("codex")])
        XCTAssertEqual(turns[1].text, "Use the other model")
        center.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(4)]))
        _ = try await finished(again)
    }

    /// A lost answer and a relaunch: the send's params are kept by the real outbox; a fresh outbox on the same store
    /// (the next launch, on a new transport) writes them again, and the action the hub receives still carries the
    /// routing, the client key and the text of the first try.
    func testOutboxResendRepeatsTheRouting() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center, record())
        made.routing.selectProvider("codex")
        made.composer.draft = "Use the other model"
        let send = Task { await made.composer.send() }
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneTurn } }, "tune_turn sent")
        let sent = try XCTUnwrap(recorder.sent.first { $0.kind == .tuneTurn })
        let firstKey = try TuneTurnParams(wireParams: sent.params).clientKey

        let store = try makePoolStore()
        try store.enableOrderedActions()
        let before = ActionOutbox(transport: try TestPhone.transport(), store: store, deviceID: DemoSeed.device.deviceID)
        try await before.enqueue(kind: .tuneTurn, entityRecordName: nil, params: sent.params)
        await before.drain()
        // Killed. The next launch has a fresh outbox on the same store and a new transport: nothing reached it yet.
        let wire = InMemoryCloudTransport()
        let relaunched = ActionOutbox(transport: try TestPhone.transport(over: wire), store: store, deviceID: DemoSeed.device.deviceID)
        let rowsBack = try await relaunched.resendUnechoed(onNewTransport: .relay)
        XCTAssertEqual(rowsBack, 1)
        _ = try await relaunched.flush()
        let onWire = try await TestPhone.hub(over: wire).changes(in: .relay, since: nil).changed
        let actions = onWire.filter { $0.kind == RelayRecordKind.action.rawValue }
        let received = try actions.map { try RelayCoder.makeDecoder().decode(ActionRequestPayload.self, from: $0.payload) }
        let replayed = try TuneTurnParams(wireParams: try XCTUnwrap(received.first { $0.kind == .tuneTurn }).params)
        XCTAssertEqual(replayed.routing, pinned("codex"))
        XCTAssertEqual(replayed.clientKey, firstKey)
        XCTAssertEqual(replayed.text, "Use the other model")
        center.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(4)]))
        _ = try await finished(send)
    }

    /// The hub stores the pick before it spawns the turn, so a busy answer left it stored: the pick is settled (the
    /// composer lets it go, the pill shows it), the text stays, and a Mac change after it is never overridden by the
    /// next turn.
    func testBusyAnswerSettlesThePickTheHubStored() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center, record())
        made.routing.selectProvider("codex")
        made.composer.draft = "Use the other model"
        let first = Task { await made.composer.send() }
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneTurn } }, "tune_turn sent")
        refuse(center, try sentIndex(.tuneTurn), .conversationBusy, "This chat is already answering. Wait for it or stop it.")
        let sent = try await finished(first)
        XCTAssertFalse(sent)
        XCTAssertEqual(made.composer.draft, "Use the other model", "the owner's words stay")
        XCTAssertNil(made.composer.routing, "the hub holds the pick")
        try await pollBounded({ made.routing.provider == "codex" }, "the stored pick shows")
        publish(center, record(routing: pinned("claude")))
        try await pollBounded({ made.routing.provider == "claude" }, "the Mac's change shows")
        let second = Task { await made.composer.send() }
        try await pollBounded({ (try? self.recorder.params(TuneTurnParams.self).count) == 2 }, "second turn sent")
        XCTAssertNil(try recorder.params(TuneTurnParams.self)[1].routing, "nothing of this phone's old pick over the Mac's")
        center.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(4)]))
        _ = try await finished(second)
    }

    /// A refusal that does not say whether the pick was written (a failed spawn looks like a refused precheck) keeps
    /// the pick carried; only the busy answer settles it.
    func testAWriteFailedAnswerKeepsThePickCarried() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center, record())
        made.routing.selectProvider("codex")
        made.composer.draft = "Use the other model"
        let first = Task { await made.composer.send() }
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneTurn } }, "tune_turn sent")
        refuse(center, try sentIndex(.tuneTurn), .writeFailed, "Your Mac couldn't start this reply")
        _ = try await finished(first)
        XCTAssertEqual(made.composer.routing, pinned("codex"))
    }

    /// The pill keeps the confirmed choice until the first record after the answer, whatever its routing (the Mac
    /// switching back to the old model shows too), and never flashes back before it.
    func testPillKeepsTheConfirmedPickUntilTheFirstRecordAfterTheAnswer() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center, record())
        made.routing.selectProvider("codex")
        made.composer.draft = "Use the other model"
        let send = Task { await made.composer.send() }
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneTurn } }, "tune_turn sent")
        center.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(4)]))
        _ = try await finished(send)
        XCTAssertNil(made.composer.routing)
        try await pollBounded({ made.routing.provider == "codex" }, "the confirmed pick shows")
        for _ in 0..<50 { await Task.yield() }
        XCTAssertEqual(made.routing.provider, "codex", "no flash back before a record")
        // The first record after the answer is the truth, here the Mac's switch back to Auto.
        publish(center, record(routing: ChatRouting(mode: "auto"), running: true))
        try await pollBounded({ made.routing.automatic }, "the record shows")
    }

    /// The Mac changed the model before the answer arrived: the phone's confirmed pick shows only until the next
    /// record, which is the Mac's.
    func testMacChangeBeforeTheAnswerShowsWithTheNextRecord() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center, record())
        made.routing.selectProvider("codex")
        made.composer.draft = "Use the other model"
        let send = Task { await made.composer.send() }
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneTurn } }, "tune_turn sent")
        publish(center, record(routing: pinned("claude")))
        center.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(4)]))
        _ = try await finished(send)
        try await pollBounded({ made.routing.provider == "codex" }, "the confirmed pick shows after the answer")
        publish(center, record(routing: pinned("claude"), running: true))
        try await pollBounded({ made.routing.provider == "claude" }, "the next record shows")
    }

    /// Codex, then Auto: the later confirmed pick replaces the earlier hold, so the pill shows Auto while the record
    /// has not moved.
    func testANewerConfirmedPickReplacesTheEarlierHold() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center, record())
        made.routing.selectProvider("codex")
        made.composer.draft = "One"
        let first = Task { await made.composer.send() }
        try await pollBounded({ (try? self.recorder.params(TuneTurnParams.self).count) == 1 }, "first sent")
        center.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(4)]))
        _ = try await finished(first)
        try await pollBounded({ made.routing.provider == "codex" }, "codex held")
        made.routing.selectAutomatic()
        made.composer.draft = "Two"
        let second = Task { await made.composer.send() }
        try await pollBounded({ (try? self.recorder.params(TuneTurnParams.self).count) == 2 }, "second sent")
        center.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(5)]))
        _ = try await finished(second)
        try await pollBounded({ made.routing.automatic }, "Auto shows, not the old Codex hold")
    }

    /// A question card's answer (a send with no draft) takes the composer's pending pick as a typed send does.
    func testAQuestionCardAnswerCarriesThePendingPick() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center, record())
        made.routing.selectProvider("codex")
        let answer = Task { await made.composer.sendFixed("Yes, go on") }
        try await pollBounded({ (try? self.recorder.params(TuneTurnParams.self).count) == 1 }, "tune_turn sent")
        let turn = try XCTUnwrap(try recorder.params(TuneTurnParams.self).first)
        XCTAssertEqual(turn.text, "Yes, go on")
        XCTAssertEqual(turn.routing, pinned("codex"))
        center.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(4)]))
        _ = await answer.value
        XCTAssertNil(made.composer.routing)
    }

    /// A chat deleted on the Mac stays gone when the answer of the last turn arrives late.
    func testALateAnswerDoesNotBringADeletedChatBack() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center, record())
        made.routing.selectProvider("codex")
        made.composer.draft = "Use the other model"
        let send = Task { await made.composer.send() }
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneTurn } }, "tune_turn sent")
        let request = try XCTUnwrap(recorder.sent.lastIndex { $0.kind == .tuneFeedRequest }) + 1
        refuse(center, request, .notFound, "This chat no longer exists on your Mac")
        try await pollBounded({ made.conversation.isGone }, "gone")
        center.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(4)]))
        _ = try await finished(send)
        for _ in 0..<50 { await Task.yield() }
        XCTAssertTrue(made.conversation.isGone, "the late answer does not revive it")
    }

    /// Only Retry and Regenerate take the composer's pick as their own: a message queued before the pick does not
    /// carry it, and its ack does not use the pick up.
    func testAPickMadeWhileAMessageIsQueuedIsNotAttachedToIt() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let working = [ChatFixture.message(1, "user", "Go"), ChatFixture.message(2, "assistant", "Wor", status: "pending")]
        let done = [ChatFixture.message(1, "user", "Go"), ChatFixture.message(2, "assistant", "Done.")]
        let made = try await openedWatchman(center, record(running: true, messages: working))
        try await pollBounded({ made.conversation.isTurnRunning }, "answering")
        made.composer.draft = "Also this"
        let queued = await made.composer.send()
        XCTAssertFalse(queued, "queued, not sent")
        // The pill is off while a turn runs; this is the pick the owner made once it was back (set as it would be).
        made.composer.routing = pinned("codex")
        publish(center, record(messages: done))
        try await pollBounded({ (try? self.recorder.params(TuneTurnParams.self).count) == 1 }, "the queued message went")
        XCTAssertNil(try recorder.params(TuneTurnParams.self)[0].routing, "not this message's pick")
        center.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(4)]))
        try await pollBounded({ made.composer.queued.isEmpty && !made.composer.isSending }, "applied")
        XCTAssertEqual(made.composer.routing, pinned("codex"), "its ack did not use the pick up")
    }

    /// CHAT-01: the hub refuses the routing; the owner's words stay in the field, the pick stays carried and the
    /// refusal shows.
    func testRefusedRoutingKeepsTheTextAndShowsTheError() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center, record())
        made.routing.selectProvider("codex")
        made.composer.draft = "Use the other model"
        let send = Task { await made.composer.send() }
        try await pollBounded({ self.recorder.sent.contains { $0.kind == .tuneTurn } }, "tune_turn sent")
        refuse(center, try sentIndex(.tuneTurn), .invalidParams, Self.hubRefusal)
        let sent = try await finished(send)
        XCTAssertFalse(sent)
        XCTAssertEqual(made.composer.draft, "Use the other model")
        XCTAssertEqual(made.composer.line, Self.hubRefusal)
        XCTAssertEqual(made.composer.routing, pinned("codex"), "the pick is still the owner's")
    }

    /// A relaunch shows the pick the record reports, with nothing carried by the composer.
    func testRelaunchShowsThePickTheFeedReports() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center, record(routing: pinned("codex", "gpt-x")))
        XCTAssertNil(made.composer.routing)
        XCTAssertFalse(made.routing.automatic)
        XCTAssertEqual(made.routing.provider, "codex")
        XCTAssertEqual(made.routing.model, "gpt-x")
    }
}
