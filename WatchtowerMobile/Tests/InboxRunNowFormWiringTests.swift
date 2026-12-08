import WatchtowerInterface
import WatchtowerKit
@testable import WatchtowerSync
import XCTest
@testable import WatchtowerMobile

/// Inbox Run Now with a start form (#2683, D7): a card whose automation has a form opens the sheet, and its Run sends
/// `run_now` with the values; one without sends as before; Cancel sends nothing; the tower's refusal shows on the card.
@MainActor
final class InboxRunNowFormWiringTests: XCTestCase {
    private let now = Date()
    private static let form = #"[{"default":"WT","key":"project","label":"Project","options":["OPS","WT"],"required":true,"type":"select"}]"#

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

    func testRunNowWithInputsOpensSheet() throws {
        let center = InboxCenter.detached()
        center.showForTour(feed: try feed(inputs: Self.form))
        let model = try roundup(center)
        XCTAssertEqual(StartFormRoute(card: model.card), .form([
            StartFormField(key: "project", label: "Project", type: .select, options: ["OPS", "WT"], defaultValue: .string("WT"), required: true)
        ]))
    }

    func testSheetSendsRunNowWithInput() async throws {
        let hub = FakeInboxHub(feed: try feed(inputs: Self.form))
        let center = try await startedInboxCenter(hub)
        let model = try roundup(center)
        guard case let .form(fields) = StartFormRoute(card: model.card) else { return XCTFail("the sheet opens") }
        let sheet = StartFormSheetModel(name: "Weekly roundup", fields: fields)
        sheet.setText("OPS", for: "project")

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
        XCTAssertEqual(StartFormRoute(card: model.card), .send)

        let press = Task { await InboxRunNow.send(model, form: nil, center: center) }
        try await poll({ hub.requests.count == 1 }, "Run Now queued")
        XCTAssertEqual(hub.requests.first, model.request(.runNow, requestID: try XCTUnwrap(hub.requests.first?.requestID)))
        XCTAssertNil(hub.requests.first?.params.input)
        hub.transport.settle(actionID: "act-1", .applied(result: nil))
        await press.value
    }

    /// Opening the sheet sends nothing; only its Run does.
    func testCancelSendsNothing() async throws {
        let hub = FakeInboxHub(feed: try feed(inputs: Self.form))
        let center = try await startedInboxCenter(hub)
        let model = try roundup(center)
        guard case let .form(fields) = StartFormRoute(card: model.card) else { return XCTFail("the sheet opens") }
        _ = StartFormSheetModel(name: "Weekly roundup", fields: fields)
        XCTAssertTrue(hub.requests.isEmpty)
        XCTAssertNil(center.rowState(model.id))
    }

    /// A form this build cannot read never runs: Run Now says to update instead.
    func testUnreadableFormDoesNotRun() throws {
        let center = InboxCenter.detached()
        center.showForTour(feed: try feed(inputs: #"[{"key":"when","label":"When","type":"date"}]"#))
        XCTAssertEqual(StartFormRoute(card: try roundup(center).card), .unreadable)
    }

    func testRefusalShownOnCard() async throws {
        let hub = FakeInboxHub(feed: try feed(inputs: Self.form))
        let center = try await startedInboxCenter(hub)
        let model = try roundup(center)
        let sheet = StartFormSheetModel(name: "Weekly roundup", fields: [
            StartFormField(key: "project", label: "Project", type: .select, options: ["OPS", "WT"], defaultValue: .string("WT"), required: true)
        ])
        let sentence = "Couldn't run it now: Project must be one of WT"
        let press = Task { await InboxRunNow.send(model, form: sheet, center: center) }
        try await poll({ hub.requests.count == 1 }, "Run Now queued")
        hub.transport.settle(actionID: "act-1", .refused(code: .unsupported, sentence: sentence))
        await press.value
        XCTAssertEqual(InboxCardDetailView.refusal(center.rowState(model.id)), sentence)
    }
}
