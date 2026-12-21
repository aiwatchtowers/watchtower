import SwiftUI
import ViewInspector
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore

/// The Inbox's Watchman entry is the whole journal again (#3058): the merges
/// that wait for the owner first under Waiting for you, then the night's
/// waiting cards and its decisions.
@MainActor
final class ActionStripTests: XCTestCase {
    nonisolated private static func date(_ text: String) -> Date {
        ISO8601DateFormatter().date(from: text) ?? .distantPast
    }

    nonisolated private static func merge(_ card: WatchmanOwnerMerge.Card?) -> WatchmanOwnerMerge {
        WatchmanOwnerMerge(itemID: 50, sessionID: 62, targetID: 0, workbenchID: 1, folder: "/repo/acme-web",
                           since: date("2026-12-09T23:00:00Z"), card: card, ask: "")
    }

    func testJournalShowsMergeCardFirstAndDecisions() async throws {
        let night = Self.date("2026-12-09T12:00:00Z")
        let waiting = WatchmanItem(id: 31, workbenchID: 1, workbenchName: "acme-web", sessionID: 62, kind: "ask",
                                   state: "parked", outcome: "parked", question: "Ship the billing migration?",
                                   parkReason: "needs your call", createdAt: night)
        let decided = WatchmanItem(id: 30, workbenchID: 1, workbenchName: "acme-web", sessionID: 62, kind: "check",
                                   question: "Use EUR for the invoice total?", choice: "yes", createdAt: night)
        let card = WatchmanOwnerMerge.Card(pr: 12, prURL: "https://github.com/acme/acme-web/pull/12", base: "main",
                                           branch: "feature/billing", title: "Billing", hasCI: true, notLandedAt: nil)
        let model = WatchmanJournalViewModel(
            read: {
                .init(nights: [WatchmanNight(date: night, waiting: [waiting], decided: [decided])], deciding: [],
                      merges: [Self.merge(card)])
            },
            now: { Self.date("2026-12-10T09:00:00Z") })
        await model.load()
        XCTAssertEqual(model.allWaiting.map(\.id), ["merge-50", "card-31"])

        let view = WatchmanJournalContent(model: model, scrolls: false)
        let text = OrchestratorMergeCardText(Self.merge(card))
        XCTAssertNoThrow(try view.inspect().find(text: text.line))
        XCTAssertNoThrow(try view.inspect().find(text: WatchmanMergeCard.openPRTitle), "Open PR is a link")
        XCTAssertNoThrow(try view.inspect().find(button: WatchmanMergeCard.mergedTitle))
        XCTAssertNoThrow(try view.inspect().find(text: "Ship the billing migration?"))
        XCTAssertNoThrow(try view.inspect().find(text: "Use EUR for the invoice total?"),
                         "the twin's decisions are back in the Inbox")
    }

    /// The card's PR form: its line, Open PR as a link to the card's URL, I merged it.
    func testMergeCardOffersOpenPRAndIMergedIt() throws {
        let card = WatchmanOwnerMerge.Card(pr: 12, prURL: "https://github.com/acme/acme-web/pull/12", base: "main",
                                           branch: "feature/billing", title: "Billing", hasCI: true, notLandedAt: nil)
        let model = WatchmanJournalViewModel { .init(nights: [], deciding: []) }
        let view = WatchmanMergeCard(model: model, merge: Self.merge(card))
        XCTAssertNoThrow(try view.inspect().find(text: "PR #12 is approved and green. Merging into main is yours on this project."))
        XCTAssertEqual(try view.inspect().find(ViewType.Link.self).url().absoluteString,
                       "https://github.com/acme/acme-web/pull/12")
        XCTAssertNoThrow(try view.inspect().find(button: WatchmanMergeCard.mergedTitle))
    }

    func testMergeWithoutNightStillShows() async throws {
        let model = WatchmanJournalViewModel(
            read: { .init(nights: [], deciding: [], merges: [Self.merge(nil)]) },
            now: { Self.date("2026-12-10T09:00:00Z") })
        await model.load()
        XCTAssertEqual(model.phase, .journal)
        let text = OrchestratorMergeCardText(Self.merge(nil))
        XCTAssertNoThrow(try WatchmanJournalContent(model: model, scrolls: false).inspect().find(text: text.line))
    }

    /// A night with nothing waiting says so under the night, as before #3058.
    func testNothingWaitingLineShows() async throws {
        let night = Self.date("2026-12-09T12:00:00Z")
        let decided = WatchmanItem(id: 30, workbenchID: 1, workbenchName: "acme-web", sessionID: 62, kind: "check",
                                   question: "Use EUR for the invoice total?", choice: "yes", createdAt: night)
        let model = WatchmanJournalViewModel(
            read: { .init(nights: [WatchmanNight(date: night, waiting: [], decided: [decided])], deciding: []) },
            now: { Self.date("2026-12-10T09:00:00Z") })
        await model.load()
        let view = WatchmanJournalContent(model: model, scrolls: false)
        XCTAssertEqual(WatchmanJournalCopy.nothingWaiting, "Nothing waits for you.", "the pre-#3058 line, kept")
        XCTAssertNoThrow(try view.inspect().find(text: WatchmanJournalCopy.nothingWaiting))

        let waits = WatchmanJournalViewModel(
            read: { .init(nights: [], deciding: [], merges: [Self.merge(nil)]) },
            now: { Self.date("2026-12-10T09:00:00Z") })
        await waits.load()
        XCTAssertThrowsError(try WatchmanJournalContent(model: waits, scrolls: false).inspect()
            .find(text: WatchmanJournalCopy.nothingWaiting))
        // The newest night has nothing waiting, an older one does: no line.
        let older = WatchmanItem(id: 31, workbenchID: 1, workbenchName: "acme-web", sessionID: 62, kind: "ask",
                                 state: "parked", outcome: "parked", question: "Ship the billing migration?",
                                 parkReason: "needs your call", createdAt: Self.date("2026-12-08T12:00:00Z"))
        let mixed = WatchmanJournalViewModel(
            read: {
                .init(nights: [WatchmanNight(date: night, waiting: [], decided: [decided]),
                               WatchmanNight(date: Self.date("2026-12-08T12:00:00Z"), waiting: [older], decided: [])],
                      deciding: [])
            },
            now: { Self.date("2026-12-10T09:00:00Z") })
        await mixed.load()
        XCTAssertThrowsError(try WatchmanJournalContent(model: mixed, scrolls: false).inspect()
            .find(text: WatchmanJournalCopy.nothingWaiting), "something waits on an older night")
    }

    func testReadFailureOffersRetryAndActionErrorShows() async throws {
        struct ReadError: Error {}
        let failed = WatchmanJournalViewModel { throw ReadError() }
        await failed.load()
        let view = WatchmanJournalContent(model: failed, scrolls: false)
        XCTAssertNoThrow(try view.inspect().find(text: failed.readFailedText))
        XCTAssertNoThrow(try view.inspect().find(button: failed.retryTitle))

        // Mark done that could not be saved says so in the journal.
        struct WriteError: Error {}
        var actions = WatchmanJournalViewModel.Actions.none
        actions.write = { _ in throw WriteError() }
        let refused = WatchmanJournalViewModel(read: { .init(nights: [], deciding: []) }, actions: actions)
        await refused.load()
        await refused.markDone(31)
        let error = try XCTUnwrap(refused.actionError)
        XCTAssertNoThrow(try WatchmanJournalContent(model: refused, scrolls: false).inspect().find(text: error))
    }

    private struct MacSaidNo: LocalizedError {
        var errorDescription: String? { "The Mac didn't confirm. Try again." }
    }

    /// Two merges on two workbenches, each press failing: the journal with every workbench.
    private func twoWorkbenches() async -> WatchmanJournalViewModel {
        let web = WatchmanOwnerMerge(itemID: 50, sessionID: 62, targetID: 0, workbenchID: 1, folder: "/repo/acme-web",
                                     since: Self.date("2026-12-09T23:00:00Z"), card: nil, ask: "",
                                     workbenchName: "acme-web")
        let api = WatchmanOwnerMerge(itemID: 51, sessionID: 63, targetID: 0, workbenchID: 2, folder: "/repo/acme-api",
                                     since: Self.date("2026-12-09T23:30:00Z"), card: nil, ask: "",
                                     workbenchName: "acme-api")
        var actions = WatchmanJournalViewModel.Actions.none
        actions.merged = { _, _ in throw MacSaidNo() }
        let model = WatchmanJournalViewModel(read: { .init(nights: [], deciding: [], merges: [web, api]) },
                                             now: { Self.date("2026-12-10T09:00:00Z") }, actions: actions)
        await model.load()
        return model
    }

    /// With every workbench in the journal a merge card names its workbench
    /// on a meta line; narrowed to one workbench, the scope names it.
    func testMergeCardNamesItsWorkbenchOnlyUnfiltered() async throws {
        let model = await twoWorkbenches()
        let api = try XCTUnwrap(model.merges.first { $0.itemID == 51 })
        XCTAssertNoThrow(try WatchmanMergeCard(model: model, merge: api).inspect().find(text: "acme-api"))
        let unnamed = WatchmanOwnerMerge(itemID: 52, sessionID: 64, targetID: 0, workbenchID: 7, folder: "/repo/x",
                                         since: Self.date("2026-12-09T23:00:00Z"), card: nil, ask: "")
        XCTAssertEqual(WatchmanMergeCard.workbenchLine(unnamed), "#7", "a nameless workbench reads as the scope menu names it")

        model.pick(scope: 2)
        XCTAssertThrowsError(try WatchmanMergeCard(model: model, merge: api).inspect().find(text: "acme-api"))
        model.pick(scope: nil)
        model.filter(session: .init(id: 63, title: "Billing session"))
        XCTAssertFalse(model.mergesNameTheirWorkbench, "a session's Journal names its session already")
    }

    /// A failed merge press shows on that merge's card only, never on the
    /// journal's line; out of scope it shows nowhere, back in scope it is there again.
    func testMergeErrorStaysOnItsCardAndFollowsTheScope() async throws {
        let model = await twoWorkbenches()
        await model.merged(itemID: 50, anyway: false)
        let line = "The Mac didn't confirm. Try again."
        XCTAssertNil(model.journalActionError, "the journal's line leaves a merge failure to its card")
        let web = try XCTUnwrap(model.merges.first { $0.itemID == 50 })
        let api = try XCTUnwrap(model.merges.first { $0.itemID == 51 })
        XCTAssertNoThrow(try WatchmanMergeCard(model: model, merge: web).inspect().find(text: line))
        XCTAssertThrowsError(try WatchmanMergeCard(model: model, merge: api).inspect().find(text: line),
                             "another merge's card says nothing")
        XCTAssertNoThrow(try WatchmanJournalContent(model: model, scrolls: false).inspect().find(text: line))

        model.pick(scope: 2)
        XCTAssertThrowsError(try WatchmanJournalContent(model: model, scrolls: false).inspect().find(text: line),
                             "the failed merge is out of scope: its line is too")
        model.pick(scope: 1)
        XCTAssertNoThrow(try WatchmanJournalContent(model: model, scrolls: false).inspect().find(text: line))
    }
}
