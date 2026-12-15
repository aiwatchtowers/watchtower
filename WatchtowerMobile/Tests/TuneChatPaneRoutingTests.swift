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

    /// While a turn is in flight the control takes no pick; one the composer carries (a pick made before) goes with the
    /// next turn only, never with the turn that was already on its way.
    func testPickMadeWhileATurnIsInFlightGoesWithTheNextTurn() async throws {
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

    /// The hub stored the pick (the record reports it): the composer lets go, so the pill shows the record and a pick
    /// made on the Mac meanwhile is not overridden by this phone's old one.
    func testSettledPickIsLetGoAndTheRecordShows() async throws {
        let center = ChatFixture.center(recorder, sleeper: sleeper)
        let made = try await openedWatchman(center, record())
        made.routing.selectProvider("codex")
        XCTAssertEqual(made.composer.routing, pinned("codex"))
        publish(center, record(routing: pinned("codex")))
        try await pollBounded({ made.composer.routing == nil }, "the pick is settled")
        XCTAssertEqual(made.routing.provider, "codex")
        publish(center, record(routing: pinned("claude")))
        try await pollBounded({ made.routing.provider == "claude" }, "the Mac's pick shows")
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
