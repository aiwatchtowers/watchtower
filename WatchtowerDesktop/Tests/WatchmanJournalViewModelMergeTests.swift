import XCTest
import WatchtowerCore
@testable import WatchtowerDesktop

/// The merges that wait for the owner in the Inbox journal (#3058): read with
/// the nights, listed first under Waiting for you, settled through
/// `watchman.merged`.
@MainActor
final class WatchmanJournalViewModelMergeTests: XCTestCase {
    private enum ReadError: Error { case broken }
    private struct TowerSaid: LocalizedError {
        var errorDescription: String? { "The Mac didn't confirm. Try again." }
    }

    /// A reader the test steers: each call takes the next reply.
    private final class Replies: @unchecked Sendable {
        var queue: [Result<WatchmanJournalViewModel.Snapshot, Error>]
        init(_ queue: [Result<WatchmanJournalViewModel.Snapshot, Error>]) { self.queue = queue }
        func next() throws -> WatchmanJournalViewModel.Snapshot { try queue.removeFirst().get() }
    }

    /// What `merged` was called with.
    private final class Presses: @unchecked Sendable {
        var calls: [(Int64, Bool)] = []
    }

    private let calendar: Calendar = {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = .gmt
        return calendar
    }()

    private func date(_ text: String) -> Date { AutomationDates.parse(text) ?? .distantPast }

    private func model(
        _ replies: Replies, merged: @escaping @Sendable (Int64, Bool) async throws -> Void = { _, _ in }
    ) -> WatchmanJournalViewModel {
        var actions = WatchmanJournalViewModel.Actions.none
        actions.merged = merged
        let now = date("2026-11-17T09:00:00Z")
        return WatchmanJournalViewModel(read: { try replies.next() }, now: { now }, calendar: calendar,
                                        actions: actions)
    }

    private func merge(_ id: Int64, workbench: Int64 = 1) -> WatchmanOwnerMerge {
        WatchmanOwnerMerge(itemID: id, sessionID: 62, targetID: 0, workbenchID: workbench, folder: "/repo/acme-web",
                           since: date("2026-11-17T02:00:00Z"),
                           card: .init(pr: 12, prURL: nil, base: "main", branch: "feature/billing", title: "Billing",
                                       hasCI: true, notLandedAt: nil),
                           ask: "")
    }

    private func waiting(_ id: Int64) -> WatchmanItem {
        WatchmanItem(id: id, workbenchName: "acme-web", sessionID: 3, state: "parked", outcome: "parked",
                     question: "Store the window per workbench?", category: "design", parkReason: "needs your call",
                     createdAt: date("2026-11-17T02:14:00Z"))
    }

    private func night(waiting: [WatchmanItem]) -> WatchmanNight {
        WatchmanNight(date: date("2026-11-16T12:00:00Z"), waiting: waiting, decided: [], costUSD: 0)
    }

    private func snapshot(nights: [WatchmanNight] = [], merges: [WatchmanOwnerMerge]) -> WatchmanJournalViewModel.Snapshot {
        var snapshot = WatchmanJournalViewModel.Snapshot(nights: nights, deciding: [])
        snapshot.merges = merges
        return snapshot
    }

    private func ids(_ entries: [WatchmanJournalViewModel.WaitingEntry]) -> [String] {
        entries.map {
            switch $0 {
            case .merge(let merge): "merge-\(merge.itemID)"
            case .card(let card): "card-\(card.id)"
            }
        }
    }

    /// The merges come with the night's read: a failed read shows Retry, and no merge card.
    func testMergeReadFailureShowsRetry() async {
        let vm = model(Replies([.failure(ReadError.broken)]))
        await vm.load()
        XCTAssertEqual(vm.phase, .failed)
        XCTAssertEqual(vm.merges, [])
        XCTAssertEqual(vm.allWaiting.count, 0)
    }

    /// A tower failure keeps the card and says why on the card's line.
    func testMergedFailureKeepsCard() async {
        let still = snapshot(merges: [merge(50)])
        let vm = model(Replies([.success(still), .success(still)])) { _, _ in throw TowerSaid() }
        await vm.load()
        await vm.merged(itemID: 50, anyway: false)
        XCTAssertEqual(vm.actionError, "The Mac didn't confirm. Try again.")
        XCTAssertEqual(ids(vm.allWaiting), ["merge-50"])
    }

    /// Merges first, then the nights' Waiting for you cards; a night-less
    /// journal with a merge is a journal, not the empty state.
    func testMergesListedFirst() async {
        let vm = model(Replies([.success(snapshot(nights: [night(waiting: [waiting(7)])], merges: [merge(50)]))]))
        await vm.load()
        XCTAssertEqual(ids(vm.allWaiting), ["merge-50", "card-7"])

        let alone = model(Replies([.success(snapshot(merges: [merge(51)]))]))
        await alone.load()
        XCTAssertEqual(alone.phase, .journal)
        XCTAssertEqual(alone.merges.map(\.itemID), [51])
    }

    /// The scope menu narrows the merges as it narrows the nights.
    func testScopeNarrowsMerges() async {
        let vm = model(Replies([.success(snapshot(merges: [merge(50, workbench: 1), merge(51, workbench: 2)]))]))
        await vm.load()
        vm.scope = 2
        XCTAssertEqual(vm.merges.map(\.itemID), [51])
    }

    /// Settled on the phone or by Go before the tap: the tower says nothing
    /// is wrong, the reread drops the card, and no error line shows.
    func testSettledElsewhereLeavesAndLateTapIsQuiet() async {
        let presses = Presses()
        let vm = model(Replies([.success(snapshot(merges: [merge(50)])), .success(snapshot(merges: []))])) { id, anyway in
            presses.calls.append((id, anyway))
        }
        await vm.load()
        await vm.merged(itemID: 50, anyway: true)
        XCTAssertEqual(presses.calls.map(\.0), [50])
        XCTAssertEqual(presses.calls.map(\.1), [true])
        XCTAssertEqual(vm.allWaiting.count, 0)
        XCTAssertNil(vm.actionError)
    }
}
