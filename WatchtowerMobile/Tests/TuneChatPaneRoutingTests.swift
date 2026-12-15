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
        running: Bool = false
    ) -> TuneFeed {
        let base = Self.record(running: running)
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

    /// A lost answer and a relaunch: the outbox keeps the send's params, so the resend repeats the routing the first
    /// try carried (the hub answers `already` for the same key).
    func testOutboxResendRepeatsTheRouting() async throws {
        let copy = try ChatOfflineCopy(path: nil)
        let sleeper: TickSleeper = sleeper
        let first = ChatsCenter(sender: recorder.sender, copy: copy, now: { ChatFixture.now }, sleep: { try await sleeper.sleep($0) })
        let made = try await openedWatchman(first, record())
        made.routing.selectProvider("codex")
        made.composer.draft = "Use the other model"
        let send = Task { await made.composer.send() }
        try await pollBounded({ (try? copy.outgoing().sends.first?.turnActionID) != nil }, "kept")
        let kept = try XCTUnwrap(try copy.outgoing().sends.first)
        let sent = try XCTUnwrap(recorder.sent.first { $0.kind == .tuneTurn })
        let wire = try TuneTurnParams(wireParams: sent.params)
        XCTAssertEqual(wire.routing, pinned("codex"))

        // Killed. The next launch finds it still queued with the same params: the routing is still on them.
        let second = ChatsCenter(sender: RecordingChatSender().sender, copy: copy, now: { ChatFixture.now },
                                 sleep: { try await sleeper.sleep($0) })
        var queued = ChatsSnapshot()
        queued.queued = [try XCTUnwrap(kept.turnActionID): QueuedChatAction(kind: .tuneTurn, params: sent.params)]
        second.apply(queued)
        let queuedWire = try TuneTurnParams(wireParams: try XCTUnwrap(queued.queued.values.first).params)
        XCTAssertEqual(queuedWire.routing, pinned("codex"))
        XCTAssertEqual(queuedWire.clientKey, kept.clientKey)
        first.receiveApplied(applied(try sentIndex(.tuneTurn), .tuneTurn, ["owner_message_id": .integer(4)]))
        _ = try await finished(send)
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
