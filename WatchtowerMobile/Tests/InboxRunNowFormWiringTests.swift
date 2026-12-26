import WatchtowerInterface
import WatchtowerKit
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// Inbox Run Now with a start form (#2683, D7): a card whose automation has a form opens the sheet (with the
/// start-sessions grant), and its Run sends `run_now` with the values; one without sends as before; the tower's
/// refusal shows on the card. The sheet's Cancel only dismisses it: no code path sends, so it has no test here.
@MainActor
final class InboxRunNowFormWiringTests: XCTestCase {
    private let now = Date()
    private static let form = #"[{"default":"WT","key":"project","label":"Project","options":["OPS","WT"],"required":true,"type":"select"}]"#
    private static let project = StartFormField(key: "project", label: "Project", type: .select, options: ["OPS", "WT"],
                                                defaultValue: .string("WT"), required: true)

    private func inputs(startSessions: Bool = true, host: TowerHost = .mac) -> InboxInputs {
        InboxInputs(capability: "on", hubName: "Acme", grants: .all, now: now, host: host, startSessions: startSessions)
    }

    /// The demo feed with the roundup's automation carrying `inputs`.
    private func feed(inputs: String?) throws -> Feed {
        var feed = DemoSeed.Inbox.feed(now: now)
        let index = try XCTUnwrap(feed.cards.firstIndex { $0.id == DemoSeed.Inbox.roundup })
        XCTAssertNotNil(feed.cards[index].automation)
        feed.cards[index].automation?.inputs = try inputs.map { try RawJSON(data: Data($0.utf8)) }
        return feed
    }

    private func roundup(_ center: InboxCenter) throws -> InboxCardModel {
        let card = try XCTUnwrap(center.feed?.cards.first { $0.id == DemoSeed.Inbox.roundup })
        return InboxCardModel(card: card, platform: .phone, grants: .all, blocksReadable: InboxCardDocument.readable(card), now: now,
                              hidden: center.hidden)
    }

    private func detached(inputs form: String?) throws -> InboxCardModel {
        let center = InboxCenter.detached()
        center.showForTour(feed: try feed(inputs: form))
        return try roundup(center)
    }

    func testRunNowWithInputsOpensSheet() throws {
        XCTAssertEqual(InboxRunNow.route(try detached(inputs: Self.form), inputs: inputs()), .form([Self.project]))
    }

    /// Without the start-sessions grant the form does not open (the tower would refuse its values): Run Now says
    /// how to allow it, as the workbench's Automations do.
    func testRunNowWithInputsNeedsTheStartGrant() throws {
        let card = try detached(inputs: Self.form)
        XCTAssertEqual(InboxRunNow.route(card, inputs: inputs(startSessions: false)), .notAllowed)
        XCTAssertEqual(InboxRunNow.notAllowed(inputs(startSessions: false)), AutomationRunText.notAllowed(.mac))
        // Codex round 2: an unreadable grant says so, as the workbench's Automations do.
        var unread = inputs(startSessions: false)
        unread.grantProblem = GrantProblem.unreadable.text("")
        XCTAssertEqual(InboxRunNow.notAllowed(unread), GrantProblem.unreadable.text(""))
        // Round 3: the inputs take that line from the replica only while this phone has no grant.
        var replica = WorkbenchReplicaSnapshot()
        XCTAssertNil(InboxInputs.grantProblem(grant: nil, in: replica), "no problem recorded")
        replica.grantProblem = .unreadable
        XCTAssertEqual(InboxInputs.grantProblem(grant: nil, in: replica), GrantProblem.unreadable.text(""))
        let grant = DeviceGrant(deviceID: "device-a", hubID: "hub", name: "Phone", scope: .private, linked: true,
                                typingAllowed: false, startSessionsAllowed: false)
        XCTAssertNil(InboxInputs.grantProblem(grant: grant, in: replica), "a readable grant answers for itself")
        XCTAssertEqual(InboxRunNow.route(try detached(inputs: nil), inputs: inputs(startSessions: false)), .send,
                       "Run Now without a form is not gated, as before")
        XCTAssertTrue(AutomationRunText.notAllowed(.server(device: nil)).hasPrefix("Your tower has not allowed this phone"))
    }

    func testSheetSendsRunNowWithInput() async throws {
        let hub = FakeInboxHub(feed: try feed(inputs: Self.form))
        let center = try await startedInboxCenter(hub)
        let model = try roundup(center)
        guard case let .form(fields) = InboxRunNow.route(model, inputs: inputs()) else { return XCTFail("the sheet opens") }
        let sheet = StartFormSheetModel(name: "Weekly roundup", fields: fields)
        sheet.select(0, for: "project")

        let press = Task { await InboxRunNow.send(model, form: sheet, center: center) }
        try await poll({ hub.requests.count == 1 }, "Run Now queued")
        let request = try XCTUnwrap(hub.requests.first)
        XCTAssertEqual(request.verb, .runNow)
        XCTAssertEqual(request.params.input, try RawJSON(data: Data(#"{"project":"OPS"}"#.utf8)))
        XCTAssertEqual(request.params.contentHash, model.card.contentHash)
        hub.transport.settle(actionID: "act-1", .applied(result: nil))
        await press.value
    }

    func testRunNowWithoutInputsSendsAsToday() async throws {
        let hub = FakeInboxHub(feed: try feed(inputs: nil))
        let center = try await startedInboxCenter(hub)
        let model = try roundup(center)
        XCTAssertEqual(InboxRunNow.route(model, inputs: inputs()), .send)

        let press = Task { await InboxRunNow.send(model, form: nil, center: center) }
        try await poll({ hub.requests.count == 1 }, "Run Now queued")
        // The tap's press id is the center's (`InboxCenter.press`); the rest is the model's request as today.
        let pressID = try XCTUnwrap(hub.requests.first?.pressID)
        XCTAssertEqual(
            hub.requests.first,
            InboxPress.withPressID(model.request(.runNow, requestID: try XCTUnwrap(hub.requests.first?.requestID)), pressID)
        )
        XCTAssertNil(hub.requests.first?.params.input)
        hub.transport.settle(actionID: "act-1", .applied(result: nil))
        await press.value
    }

    /// A form this build cannot read never runs: Run Now says to update instead.
    func testUnreadableFormDoesNotRun() throws {
        XCTAssertEqual(InboxRunNow.route(try detached(inputs: #"[{"key":"when","label":"When","type":"date"}]"#), inputs: inputs()),
                       .unreadable)
    }

    /// The press's key carries the values' digest: a later Run Now with other values is another press, never
    /// answered by the earlier one's settlement; the same values (whatever their key order) are the same press.
    func testRunNowKeyCarriesTheInput() throws {
        let card = try detached(inputs: Self.form)
        let ops = try RawJSON(data: Data(#"{"days":7,"project":"OPS"}"#.utf8))
        let opsReordered = try RawJSON(data: Data(#"{"project":"OPS","days":7}"#.utf8))
        let wt = try RawJSON(data: Data(#"{"days":7,"project":"WT"}"#.utf8))
        let key = { (input: RawJSON?) in InboxPress.key(of: card.request(.runNow, requestID: "", input: input)) }
        XCTAssertNotEqual(key(ops), key(wt))
        XCTAssertEqual(key(ops), key(opsReordered))
        XCTAssertNotEqual(key(ops), key(nil))
        XCTAssertEqual(key(nil), InboxPress.key(of: card.request(.runNow, requestID: "")), "no form: the key as before")
        XCTAssertEqual(InboxPress.row(of: card.request(.runNow, requestID: "", input: ops)), card.id, "the card's row either way")
    }

    func testRefusalShownOnCard() async throws {
        let hub = FakeInboxHub(feed: try feed(inputs: Self.form))
        let center = try await startedInboxCenter(hub)
        let model = try roundup(center)
        let sheet = StartFormSheetModel(name: "Weekly roundup", fields: [Self.project])
        let sentence = "Couldn't run it now: Project must be one of WT"
        let press = Task { await InboxRunNow.send(model, form: sheet, center: center) }
        try await poll({ hub.requests.count == 1 }, "Run Now queued")
        hub.transport.settle(actionID: "act-1", .refused(code: .unsupported, sentence: sentence))
        await press.value
        XCTAssertEqual(InboxCardDetailView.refusal(center.rowState(model.id), barShown: true), sentence)
    }

    /// The card's other own presses (Done, Dismiss) show their refusal on the card too; Not delivered is the Retry
    /// bar's alone, never a second line.
    func testDoneAndDismissRefusalsShowOnceOnTheCard() async throws {
        for verb: ActVerb in [.done, .dismiss] {
            let hub = FakeInboxHub(feed: try feed(inputs: nil))
            let center = try await startedInboxCenter(hub)
            let model = try roundup(center)
            let press = Task { await center.press { model.request(verb, requestID: $0) } }
            try await poll({ hub.requests.count == 1 }, "\(verb) queued")
            hub.transport.settle(actionID: "act-1", .refused(code: .unsupported, sentence: "The card changed"))
            await press.value
            XCTAssertEqual(InboxCardDetailView.refusal(center.rowState(model.id), barShown: true), "The card changed", verb.rawValue)
        }
        let request = try detached(inputs: nil).request(.done, requestID: "r1")
        XCTAssertNil(InboxCardDetailView.refusal(.refused("Not delivered", .outbox(actionID: "a1", request)), barShown: true))
        // Codex round 2: a card without the Retry bar (pinned Waiting for me) keeps the explanation.
        XCTAssertEqual(InboxCardDetailView.refusal(.refused("Not delivered", .outbox(actionID: "a1", request)), barShown: false),
                       "Not delivered")
        XCTAssertEqual(InboxCardDetailView.refusal(.refused("Refused", .resend(request, dismiss: nil)), barShown: true), "Refused")
        XCTAssertNil(InboxCardDetailView.refusal(nil, barShown: false))
    }
}
