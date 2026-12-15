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

    /// The first `pass()` waits for `open()` (after signalling `waitStarted`),
    /// the rest go through; each returns its call number. It orders a test's
    /// steps without counting yields.
    private final class FirstHeld: @unchecked Sendable {
        private let started: AsyncStream<Void>
        private let startedOut: AsyncStream<Void>.Continuation
        private let release: AsyncStream<Void>
        private let releaseIn: AsyncStream<Void>.Continuation
        private let lock = NSLock()
        private var calls = 0

        init() {
            (started, startedOut) = AsyncStream.makeStream(of: Void.self)
            (release, releaseIn) = AsyncStream.makeStream(of: Void.self)
        }

        func pass() async -> Int {
            let call = lock.withLock {
                calls += 1
                return calls
            }
            if call == 1 {
                startedOut.yield()
                for await _ in release { break }
            }
            return call
        }

        func waitStarted() async { for await _ in started { break } }
        func open() { releaseIn.yield() }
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

    private func merge(_ id: Int64, workbench: Int64 = 1, name: String = "") -> WatchmanOwnerMerge {
        WatchmanOwnerMerge(itemID: id, sessionID: 62, targetID: 0, workbenchID: workbench, folder: "/repo/acme-web",
                           since: date("2026-11-17T02:00:00Z"),
                           card: .init(pr: 12, prURL: nil, base: "main", branch: "feature/billing", title: "Billing",
                                       hasCI: true, notLandedAt: nil),
                           ask: "", workbenchName: name)
    }

    /// Go's answer to a tap on a merge already settled elsewhere (watchman.merged's `changed`).
    private static let changed = TowerWriteError(
        "Couldn't tell Watchman about the merge: it is no longer waiting for you.", code: .changed)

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

    /// A real refusal (the item still waits after the reread) keeps the card
    /// and says why on the action line.
    func testMergedFailureKeepsCard() async {
        let still = snapshot(merges: [merge(50)])
        let vm = model(Replies([.success(still), .success(still)])) { _, _ in throw TowerSaid() }
        await vm.load()
        await vm.merged(itemID: 50, anyway: false)
        XCTAssertEqual(vm.actionError, "The Mac didn't confirm. Try again.")
        XCTAssertEqual(ids(vm.allWaiting), ["merge-50"])

        let refused = model(Replies([.success(still), .success(still)])) { _, _ in throw Self.changed }
        await refused.load()
        await refused.merged(itemID: 50, anyway: false)
        XCTAssertEqual(refused.actionError, Self.changed.sentence, "a refusal on a card that still waits shows")
        XCTAssertEqual(ids(refused.allWaiting), ["merge-50"])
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

    /// A workbench whose only merge has no night in the read is a scope
    /// option too, by the merge's workbench name.
    func testScopeOffersAMergeOnlyWorkbench() async {
        let item = WatchmanItem(id: 7, workbenchID: 1, workbenchName: "acme-web", sessionID: 3, state: "parked",
                                outcome: "parked", question: "Store the window per workbench?",
                                createdAt: date("2026-11-17T02:14:00Z"))
        let vm = model(Replies([.success(snapshot(nights: [night(waiting: [item])],
                                                  merges: [merge(50, workbench: 2, name: "acme-api")]))]))
        await vm.load()
        XCTAssertEqual(vm.scopeOptions.map(\.id), [2, 1])
        XCTAssertEqual(vm.scopeOptions.map(\.name), ["acme-api", "acme-web"])
        vm.pick(scope: 2)
        XCTAssertEqual(vm.scopeTitle, "acme-api")
        XCTAssertEqual(vm.merges.map(\.itemID), [50])
    }

    /// The scope's workbench leaves the read (its only merge settled): the
    /// scope ends, so the title and the filter agree on every workbench.
    func testScopeEndsWhenItsWorkbenchLeavesTheRead() async {
        let item = WatchmanItem(id: 7, workbenchID: 1, workbenchName: "acme-web", sessionID: 3, state: "parked",
                                outcome: "parked", question: "Store the window per workbench?",
                                createdAt: date("2026-11-17T02:14:00Z"))
        let nights = [night(waiting: [item])]
        let vm = model(Replies([.success(snapshot(nights: nights, merges: [merge(50, workbench: 2, name: "acme-api")])),
                                .success(snapshot(nights: nights, merges: []))]))
        await vm.load()
        vm.pick(scope: 2)
        XCTAssertEqual(vm.scopeTitle, "acme-api")
        await vm.load()
        XCTAssertNil(vm.scope)
        XCTAssertEqual(vm.scopeTitle, WatchmanJournalCopy.scopeAll)
        XCTAssertEqual(ids(vm.allWaiting), ["card-7"])
    }

    /// A failed press whose reread failed proves nothing: the line stays.
    func testMergedFailureWithFailedRereadKeepsLine() async {
        let vm = model(Replies([.success(snapshot(merges: [merge(50)])), .failure(ReadError.broken)])) { _, _ in
            throw Self.changed
        }
        await vm.load()
        await vm.merged(itemID: 50, anyway: false)
        XCTAssertEqual(vm.actionError, Self.changed.sentence)
    }

    /// The press's reread is superseded by a newer one that fails: the line
    /// stays (its stale "gone" answer is dropped); the next read that no
    /// longer lists the merge clears it.
    func testSupersededRereadKeepsLineUntilAReadDropsTheMerge() async {
        final class Calls: @unchecked Sendable { var count = 0 }
        let calls = Calls()
        let (started, startedOut) = AsyncStream.makeStream(of: Void.self)
        let (release, releaseIn) = AsyncStream.makeStream(of: Void.self)
        let waits = snapshot(merges: [merge(50)])
        let gone = snapshot(merges: [])
        var actions = WatchmanJournalViewModel.Actions.none
        actions.merged = { _, _ in throw Self.changed }
        let vm = WatchmanJournalViewModel(read: {
            calls.count += 1
            switch calls.count {
            case 1: return waits
            case 2:
                startedOut.yield()
                for await _ in release { break }
                return gone
            case 3: throw ReadError.broken
            default: return gone
            }
        }, now: { .distantPast }, calendar: calendar, actions: actions)
        await vm.load()
        let press = Task { await vm.merged(itemID: 50, anyway: false) }
        for await _ in started { break }
        await vm.load()
        releaseIn.yield()
        await press.value
        XCTAssertEqual(vm.actionError, Self.changed.sentence, "no read after the press applied")
        XCTAssertEqual(ids(vm.allWaiting), ["merge-50"])

        await vm.load()
        XCTAssertNil(vm.actionError, "a later read without the merge clears the line")
        XCTAssertEqual(vm.allWaiting.count, 0)
    }

    /// A feedback write fails after a merge press failed meanwhile: the
    /// write's line is the action line now, and a read that drops the merge
    /// does not clear it.
    func testFeedbackFailureOutlivesAMergeLineCleared() async {
        final class Calls: @unchecked Sendable { var count = 0 }
        struct WriteBroke: LocalizedError { var errorDescription: String? { "disk I/O error" } }
        let calls = Calls()
        let (started, startedOut) = AsyncStream.makeStream(of: Void.self)
        let (release, releaseIn) = AsyncStream.makeStream(of: Void.self)
        let nights = [night(waiting: [waiting(7)])]
        let waits = snapshot(nights: nights, merges: [merge(50)])
        let gone = snapshot(nights: nights, merges: [])
        var actions = WatchmanJournalViewModel.Actions.none
        actions.merged = { _, _ in throw Self.changed }
        actions.write = { _ in
            startedOut.yield()
            for await _ in release { break }
            throw WriteBroke()
        }
        let vm = WatchmanJournalViewModel(read: {
            calls.count += 1
            return calls.count <= 2 ? waits : gone
        }, now: { .distantPast }, calendar: calendar, actions: actions)
        await vm.load()
        let write = Task { await vm.markDone(7) }
        for await _ in started { break }
        await vm.merged(itemID: 50, anyway: false)
        XCTAssertEqual(vm.actionError, Self.changed.sentence, "the merge still waits: its line shows")
        releaseIn.yield()
        await write.value
        let saveLine = WatchmanJournalCopy.saveFailed("disk I/O error")
        XCTAssertEqual(vm.actionError, saveLine)

        await vm.load()
        XCTAssertEqual(ids(vm.allWaiting), ["card-7"])
        XCTAssertEqual(vm.actionError, saveLine, "the feedback failure stays after the merge leaves")
    }

    /// A read that applies while the request is in flight shows the card
    /// gone; the request then fails and its own reread fails: the merge is
    /// settled, so no line.
    func testReadDuringThePressCountsAsFresh() async {
        final class Calls: @unchecked Sendable { var count = 0 }
        let calls = Calls()
        let (started, startedOut) = AsyncStream.makeStream(of: Void.self)
        let (release, releaseIn) = AsyncStream.makeStream(of: Void.self)
        let waits = snapshot(merges: [merge(50)])
        let gone = snapshot(merges: [])
        var actions = WatchmanJournalViewModel.Actions.none
        actions.merged = { _, _ in
            startedOut.yield()
            for await _ in release { break }
            throw Self.changed
        }
        let vm = WatchmanJournalViewModel(read: {
            calls.count += 1
            switch calls.count {
            case 1: return waits
            case 2: return gone
            default: throw ReadError.broken
            }
        }, now: { .distantPast }, calendar: calendar, actions: actions)
        await vm.load()
        let press = Task { await vm.merged(itemID: 50, anyway: false) }
        for await _ in started { break }
        await vm.load()
        XCTAssertEqual(vm.allWaiting.count, 0)
        releaseIn.yield()
        await press.value
        XCTAssertNil(vm.actionError, "a read during the press already showed the merge settled")
    }

    /// The owner switches to another session's journal while a press is
    /// out: that session's read misses the merge only because it is out of
    /// scope, so when the request and its reread fail the line shows.
    func testReadUnderAnotherSessionIsNotFresh() async {
        let request = FirstHeld(), other = FirstHeld()
        let waits = snapshot(merges: [merge(50)])
        let gone = snapshot(merges: [])
        var actions = WatchmanJournalViewModel.Actions.none
        actions.merged = { _, _ in
            _ = await request.pass()
            throw Self.changed
        }
        let vm = WatchmanJournalViewModel(readSession: { session in
            guard session == 99 else { return waits }
            // 1: filter's own read (held, then stale); 2: ours; 3: the press's reread.
            if await other.pass() <= 2 { return gone }
            throw ReadError.broken
        }, now: { .distantPast }, calendar: calendar, actions: actions)
        await vm.load()
        let press = Task { await vm.merged(itemID: 50, anyway: false) }
        await request.waitStarted()
        vm.filter(session: .init(id: 99, title: "Session 99"))
        await other.waitStarted()
        await vm.load()
        request.open()
        await press.value
        XCTAssertEqual(vm.actionError, Self.changed.sentence, "a read for another session proves nothing")
        other.open()
    }

    /// Pressed under session 62, then the owner picks All: the request and
    /// its reread fail (the line shows), and the next All read — which
    /// covers session 62 — no longer lists the merge, so the line clears.
    func testAllReadCoversThePressSession() async {
        let request = FirstHeld(), s62 = FirstHeld(), all = FirstHeld()
        let waits = snapshot(merges: [merge(50)])
        let gone = snapshot(merges: [])
        var actions = WatchmanJournalViewModel.Actions.none
        actions.merged = { _, _ in
            _ = await request.pass()
            throw Self.changed
        }
        let vm = WatchmanJournalViewModel(readSession: { session in
            if session == 62 {
                _ = await s62.pass()
                return waits
            }
            // 1: filter's own All read (held, then stale); 2: the press's reread; 3: ours.
            switch await all.pass() {
            case 1: return waits
            case 2: throw ReadError.broken
            default: return gone
            }
        }, now: { .distantPast }, calendar: calendar, actions: actions)
        vm.filter(session: .init(id: 62, title: "Session 62"))
        await s62.waitStarted()
        await vm.load()
        XCTAssertEqual(ids(vm.allWaiting), ["merge-50"])
        let press = Task { await vm.merged(itemID: 50, anyway: false) }
        await request.waitStarted()
        vm.pick(scope: nil)
        await all.waitStarted()
        request.open()
        await press.value
        XCTAssertEqual(vm.actionError, Self.changed.sentence, "no read covering the press has applied yet")
        await vm.load()
        XCTAssertNil(vm.actionError, "an All read without the merge clears the line")
        s62.open()
        all.open()
    }

    /// Pressed under session 62, then the owner picks All: the request fails
    /// but the press's All reread — which covers session 62 — no longer lists
    /// the merge, so the tap stays quiet.
    func testAllRereadCoversThePress() async {
        let request = FirstHeld(), s62 = FirstHeld(), all = FirstHeld()
        let waits = snapshot(merges: [merge(50)])
        let gone = snapshot(merges: [])
        var actions = WatchmanJournalViewModel.Actions.none
        actions.merged = { _, _ in
            _ = await request.pass()
            throw Self.changed
        }
        let vm = WatchmanJournalViewModel(readSession: { session in
            if session == 62 {
                _ = await s62.pass()
                return waits
            }
            // 1: filter's own All read (held, then stale); 2: the press's reread.
            return await all.pass() == 1 ? waits : gone
        }, now: { .distantPast }, calendar: calendar, actions: actions)
        vm.filter(session: .init(id: 62, title: "Session 62"))
        await s62.waitStarted()
        await vm.load()
        let press = Task { await vm.merged(itemID: 50, anyway: false) }
        await request.waitStarted()
        vm.pick(scope: nil)
        await all.waitStarted()
        request.open()
        await press.value
        XCTAssertNil(vm.actionError, "an All reread without the merge shows it settled")
        s62.open()
        all.open()
    }

    /// Pressed under session 62, an All read still lists the merge, then the
    /// owner switches to session 63: the emptied snapshot is no read at all,
    /// so when the request and its reread fail the line shows.
    func testSwitchAfterACoveringReadKeepsTheLine() async {
        let request = FirstHeld(), s62 = FirstHeld(), all = FirstHeld(), s63 = FirstHeld()
        let waits = snapshot(merges: [merge(50)])
        var actions = WatchmanJournalViewModel.Actions.none
        actions.merged = { _, _ in
            _ = await request.pass()
            throw Self.changed
        }
        let vm = WatchmanJournalViewModel(readSession: { session in
            switch session {
            case 62:
                _ = await s62.pass()
                return waits
            case 63:
                // 1: filter's own read (held, then stale); 2: the press's reread.
                _ = await s63.pass()
                throw ReadError.broken
            default:
                // 1: filter's own All read (held, then stale); 2: ours.
                _ = await all.pass()
                return waits
            }
        }, now: { .distantPast }, calendar: calendar, actions: actions)
        vm.filter(session: .init(id: 62, title: "Session 62"))
        await s62.waitStarted()
        await vm.load()
        let press = Task { await vm.merged(itemID: 50, anyway: false) }
        await request.waitStarted()
        vm.pick(scope: nil)
        await all.waitStarted()
        await vm.load()
        XCTAssertEqual(ids(vm.allWaiting), ["merge-50"])
        vm.filter(session: .init(id: 63, title: "Session 63"))
        await s63.waitStarted()
        request.open()
        await press.value
        XCTAssertEqual(vm.actionError, Self.changed.sentence, "an emptied snapshot proves nothing")
        s62.open()
        all.open()
        s63.open()
    }

    /// Pressed under session 62: a later read under 62 that drops the merge
    /// clears the line.
    func testOwnSessionReadClearsTheLine() async {
        let s62 = FirstHeld()
        let waits = snapshot(merges: [merge(50)])
        let gone = snapshot(merges: [])
        var actions = WatchmanJournalViewModel.Actions.none
        actions.merged = { _, _ in throw Self.changed }
        let vm = WatchmanJournalViewModel(readSession: { _ in
            // 1: filter's own read (held, then stale); 2: ours; 3: the press's reread; 4: ours.
            await s62.pass() <= 3 ? waits : gone
        }, now: { .distantPast }, calendar: calendar, actions: actions)
        vm.filter(session: .init(id: 62, title: "Session 62"))
        await s62.waitStarted()
        await vm.load()
        await vm.merged(itemID: 50, anyway: false)
        XCTAssertEqual(vm.actionError, Self.changed.sentence)
        await vm.load()
        XCTAssertNil(vm.actionError, "a read under the press's session without the merge clears the line")
        s62.open()
    }

    /// Settled on the phone or by Go before the tap: Go refuses the late tap
    /// `changed`, the reread drops the card, and no error line shows.
    func testSettledElsewhereLeavesAndLateTapIsQuiet() async {
        let presses = Presses()
        let vm = model(Replies([.success(snapshot(merges: [merge(50)])), .success(snapshot(merges: []))])) { id, anyway in
            presses.calls.append((id, anyway))
            throw Self.changed
        }
        await vm.load()
        await vm.merged(itemID: 50, anyway: true)
        XCTAssertEqual(presses.calls.map(\.0), [50])
        XCTAssertEqual(presses.calls.map(\.1), [true])
        XCTAssertEqual(vm.allWaiting.count, 0)
        XCTAssertNil(vm.actionError)
    }
}
