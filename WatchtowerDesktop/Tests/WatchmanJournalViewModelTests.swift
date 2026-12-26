import XCTest
import WatchtowerCore
@testable import WatchtowerDesktop

/// The morning journal's states (spec §10, §11a): loading, empty, error
/// with Retry, a night, busy, and the daemon-stopped line.
@MainActor
final class WatchmanJournalViewModelTests: XCTestCase {
    private enum ReadError: Error { case broken }

    /// A reader the test steers: each call takes the next reply.
    private final class Replies: @unchecked Sendable {
        var queue: [Result<WatchmanJournalViewModel.Snapshot, Error>]
        var calls = 0
        init(_ queue: [Result<WatchmanJournalViewModel.Snapshot, Error>]) { self.queue = queue }
        func next() throws -> WatchmanJournalViewModel.Snapshot {
            calls += 1
            return try queue.removeFirst().get()
        }
    }

    private let calendar: Calendar = {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = .gmt
        return calendar
    }()

    private func date(_ text: String) -> Date { AutomationDates.parse(text) ?? .distantPast }

    private func model(_ replies: Replies, now: String = "2026-11-17T09:00:00Z") -> WatchmanJournalViewModel {
        let now = date(now)
        return WatchmanJournalViewModel(read: { try replies.next() }, now: { now }, calendar: calendar)
    }

    private func night(decided: [WatchmanItem], pending: [WatchmanItem] = []) -> WatchmanNight {
        WatchmanNight(date: date("2026-11-16T12:00:00Z"), decided: decided, pending: pending, costUSD: 1.5)
    }

    private func item(
        _ id: Int64, question: String = "Store the window per workbench?", unsure: Bool = true, state: String = "done"
    ) -> WatchmanItem {
        WatchmanItem(id: id, workbenchName: "acme-api", sessionID: 3, state: state,
                     outcome: state == "done" ? "answered" : "", question: question, choice: "Per workbench",
                     rationale: "You split settings per workbench.", precedentIDs: [7], confidence: "low",
                     category: "design", unsure: unsure, createdAt: date("2026-11-17T02:14:00Z"))
    }

    /// A merge item with unsure = 0 is drawn as a card but counted sure, as Home counts it.
    func testSummaryCountsTheStoredUnsureFlag() async throws {
        let merge = WatchmanItem(id: 9, workbenchName: "acme-api", kind: "merge", state: "done", outcome: "merged",
                                 question: "Merge PR #12", choice: "PR #12 into main", unsure: false,
                                 createdAt: date("2026-11-17T02:14:00Z"))
        let vm = model(Replies([.success(.init(nights: [night(decided: [item(1), merge])], deciding: []))]),
                       now: "2026-11-17T13:00:00Z")
        await vm.load()
        let page = try XCTUnwrap(vm.page)
        XCTAssertEqual(page.decided.count, 2)
        XCTAssertEqual(page.decidedSummary, "1 unsure · 1 sure")
        XCTAssertNil(page.decided.first { $0.id == 9 }?.badge)
    }

    /// A read for session 61 still out when the owner picks session 62 is
    /// stale from that moment (filter moves the read token itself, before
    /// the new read starts): its late reply never lands, and the journal
    /// waits for session 62's.
    func testFilterDropsAReadStillOutForTheOldSession() async {
        let reads = SessionReads()
        let late = WatchmanJournalViewModel.Snapshot(nights: [night(decided: [item(1, question: "Session 61's")])],
                                                     deciding: [])
        let vm = WatchmanJournalViewModel(readSession: { try await reads.read($0) },
                                          now: { .distantPast }, calendar: calendar)
        vm.filter(session: .init(id: 61, title: "Session 61"))
        await reads.waitStarted(61)
        let slow = Task { await vm.load() }
        await reads.waitStarted(61)
        let slowToken = vm.readToken

        vm.filter(session: .init(id: 62, title: "Session 62"))
        XCTAssertGreaterThan(vm.readToken, slowToken, "the old read is stale before session 62's read starts")
        reads.answer(61, with: late)
        await slow.value
        XCTAssertEqual(vm.phase, .loading, "session 61's late reply did not apply")
        XCTAssertNil(vm.page)

        await reads.waitStarted(62)
        reads.answer(62, with: .init(nights: [], deciding: []))
        await vm.load()
        XCTAssertEqual(vm.phase, .empty)
    }

    func testLoadingThenEmpty() async {
        let replies = Replies([.success(.init(nights: [], deciding: []))])
        let vm = model(replies)
        XCTAssertEqual(vm.phase, .loading)
        XCTAssertEqual(vm.loadingText, "Reading the journal…")
        await vm.load()
        XCTAssertEqual(vm.phase, .empty)
        XCTAssertEqual(vm.emptyCopy.title, "No night yet")
        XCTAssertTrue(vm.emptyHint.contains("Use Watchman on a session strip"))
    }

    func testReadFailureShowsErrorAndRetryReloads() async {
        let replies = Replies([.failure(ReadError.broken), .success(.init(nights: [night(decided: [item(1)])], deciding: []))])
        let vm = model(replies)
        await vm.load()
        XCTAssertEqual(vm.phase, .failed)
        XCTAssertEqual(vm.readFailedText, "Couldn't read the journal. The decisions are stored; nothing was lost.")
        XCTAssertEqual(vm.retryTitle, "Retry")
        await vm.retry()
        XCTAssertEqual(replies.calls, 2)
        XCTAssertEqual(vm.phase, .journal)
        XCTAssertEqual(vm.page?.title, "Tonight")
    }

    /// A reread that fails while a night is on screen keeps the night.
    func testRereadFailureKeepsTheNight() async {
        let replies = Replies([.success(.init(nights: [night(decided: [item(1)])], deciding: [])),
                               .failure(ReadError.broken)])
        let vm = model(replies)
        await vm.load()
        await vm.load()
        XCTAssertEqual(vm.phase, .journal)
        XCTAssertEqual(vm.page?.decided.count, 1)
    }

    func testDecidingItemShowsBusyLine() async {
        let deciding = item(2, question: "Rename the Hold button?", state: "deciding")
        let replies = Replies([.success(.init(nights: [night(decided: [item(1)], pending: [deciding])],
                                              deciding: [deciding]))])
        let vm = model(replies)
        await vm.load()
        XCTAssertEqual(vm.page?.busyLine, "Deciding: Rename the Hold button?")
        XCTAssertEqual(vm.page?.span, "Since 02:14 · Watchman is on")
        XCTAssertEqual(vm.nightRows.first?.live, true)
        XCTAssertEqual(vm.nightRows.first?.line, "In progress · 1 decided so far")
    }

    func testDaemonStoppedLine() async {
        let replies = Replies([.success(.init(nights: [night(decided: [item(1)])], deciding: []))])
        let vm = model(replies)
        await vm.load()
        XCTAssertNil(vm.daemonLine, "unknown: no line")
        vm.daemon = .running
        XCTAssertNil(vm.daemonLine)
        vm.daemon = .stopped
        XCTAssertEqual(vm.daemonLine, "Watchman is not running — the daemon is stopped")
        XCTAssertEqual(vm.phase, .journal, "the last night stays below the line")
    }

    /// Phase 2 journals every decision unsure (D43): each decided card
    /// carries Unsure and there is no sure line.
    func testEveryPhase2DecisionShowsUnsure() async throws {
        let replies = Replies([.success(.init(nights: [night(decided: [item(1), item(2), item(3)])], deciding: []))])
        let vm = model(replies, now: "2026-11-17T13:00:00Z")
        await vm.load()
        let page = try XCTUnwrap(vm.page)
        XCTAssertEqual(page.title, "Night of 16 Nov")
        XCTAssertEqual(page.decided.count, 3)
        XCTAssertTrue(page.decided.allSatisfy { $0.badge == "Unsure" })
        XCTAssertTrue(page.sureLines.isEmpty)
        XCTAssertEqual(page.decidedSummary, "3 unsure")
        XCTAssertEqual(page.cost, "Cost $1.50")
        let card = try XCTUnwrap(page.decided.first)
        XCTAssertEqual(card.place, "acme-api · session 3 · 02:14")
        XCTAssertEqual(card.question, "Store the window per workbench?")
        XCTAssertEqual(card.choice, "Per workbench")
        XCTAssertEqual(card.meta, "confidence low · design")
        XCTAssertEqual(card.outcome, "Answered in the session")
    }

    /// Picking a workbench keeps only its items; the menu names every workbench seen.
    func testScopeKeepsOneWorkbench() async {
        var other = item(2, question: "Other workbench")
        other.workbenchID = 2
        other.workbenchName = "acme-web"
        let replies = Replies([.success(.init(nights: [night(decided: [item(1), other])], deciding: []))])
        let vm = model(replies)
        await vm.load()
        XCTAssertEqual(vm.scopeTitle, "All workbenches")
        XCTAssertEqual(vm.scopeOptions.map(\.name), ["acme-api", "acme-web"])
        vm.scope = 2
        XCTAssertEqual(vm.scopeTitle, "acme-web")
        XCTAssertEqual(vm.page?.decided.map(\.question), ["Other workbench"])
    }

    /// The busy line shows while anything is deciding, whatever night is open.
    func testBusyLineOnAnOlderNight() async {
        let deciding = item(9, question: "Rename the Hold button?", state: "deciding")
        let replies = Replies([.success(.init(nights: [night(decided: [item(1)])], deciding: [deciding]))])
        let vm = model(replies, now: "2026-11-18T09:00:00Z")
        await vm.load()
        XCTAssertEqual(vm.page?.title, "Night of 16 Nov")
        XCTAssertEqual(vm.page?.busyLine, "Deciding: Rename the Hold button?")
    }

    /// Questions waiting for learning (tuning spec §3): the count of the
    /// workbenches in scope at the least learned one's percent; the paused
    /// line while background AI is paused; a deciding item still wins.
    func testWaitingForLearningBusyLine() async {
        let queued = item(2, question: "Which store?", state: "queued")
        let snapshot = WatchmanJournalViewModel.Snapshot(
            nights: [night(decided: [item(1)], pending: [queued])], deciding: [], waitingForLearning: [1: 2, 2: 1])
        let vm = model(Replies([.success(snapshot)]))
        await vm.load()
        XCTAssertEqual(vm.page?.busyLine, "Waiting for learning: 3 questions", "no status read yet: no percent")
        vm.learningPercents = [2: 71]
        XCTAssertEqual(vm.page?.busyLine, "Waiting for learning (71%): 3 questions",
                       "an unknown percent does not pull the least to 0")
        vm.learningPercents = [1: 42, 2: 71]
        XCTAssertEqual(vm.page?.busyLine, "Waiting for learning (42%): 3 questions")
        vm.scope = 1
        XCTAssertEqual(vm.page?.busyLine, "Waiting for learning (42%): 2 questions")
        vm.scope = nil
        vm.backgroundAIPaused = true
        XCTAssertEqual(vm.page?.busyLine, "Waiting for learning — background AI is paused")
        vm.backgroundAIPaused = false

        let deciding = item(3, question: "Rename the Hold button?", state: "deciding")
        vm.apply(.success(.init(nights: snapshot.nights, deciding: [deciding], waitingForLearning: [1: 2])))
        XCTAssertEqual(vm.page?.busyLine, "Deciding: Rename the Hold button?")
        vm.apply(.success(.init(nights: snapshot.nights, deciding: [], waitingForLearning: [:])))
        XCTAssertNil(vm.page?.busyLine, "nothing waits: no line")
    }

    /// Paused with nothing waiting: no line at all.
    func testPausedWithNothingWaitingHasNoLine() async {
        let vm = model(Replies([.success(.init(nights: [night(decided: [item(1)])], deciding: []))]))
        await vm.load()
        vm.backgroundAIPaused = true
        XCTAssertNil(vm.page?.busyLine)
    }

    /// Owner-first and superseded items are lines under Decided, never counted.
    func testOwnerFirstLines() async throws {
        var owner = item(5, question: "Use a sheet?")
        owner.outcome = "owner_first"
        var withdrawn = item(6, question: "Keep the old export?")
        withdrawn.outcome = "superseded"
        let night = WatchmanNight(date: date("2026-11-16T12:00:00Z"), ownerFirst: [owner, withdrawn], decided: [item(1)])
        let replies = Replies([.success(.init(nights: [night], deciding: []))])
        let vm = model(replies)
        await vm.load()
        let page = try XCTUnwrap(vm.page)
        XCTAssertEqual(page.decidedCount, 1)
        XCTAssertEqual(page.ownerFirst.map(\.title), ["Use a sheet?", "Keep the old export?"])
        XCTAssertEqual(page.ownerFirst.map(\.note), ["the owner answered first", "The ask was withdrawn before the answer"])
        XCTAssertEqual(page.ownerFirst.map(\.icon), [nil, WatchmanJournalViewModel.supersededIcon],
                       "a superseded line has its own symbol")
    }

    /// Stopped commands are lines under Decided with what became of them, never counted.
    func testCommandLines() async throws {
        var allowed = item(5, question: "unreadable — Bash: make deploy")
        allowed.kind = "guard"
        allowed.choice = "allow"
        let night = WatchmanNight(date: date("2026-11-16T12:00:00Z"), decided: [item(1)], commands: [allowed])
        let vm = model(Replies([.success(.init(nights: [night], deciding: []))]))
        await vm.load()
        let page = try XCTUnwrap(vm.page)
        XCTAssertEqual(page.decidedCount, 1)
        XCTAssertEqual(page.decided.map(\.id), [1])
        XCTAssertEqual(page.commands.map(\.title), ["unreadable — Bash: make deploy"])
        XCTAssertEqual(page.commands.map(\.note), ["Command allowed once"])
    }

    /// A night with commands alone is listed by their number and never opens by itself: the last night that
    /// counts stays on screen. With no other night it is the one shown.
    func testCommandsAloneDoNotOpenANewNight() async {
        var refused = item(5, question: "unreadable — Bash: make deploy")
        refused.kind = "guard"
        refused.choice = "deny"
        var open = item(6, question: "unreadable — Bash: make clean", state: "queued")
        open.kind = "guard"
        let commands = WatchmanNight(date: date("2026-11-17T12:00:00Z"), commands: [refused], pending: [open])
        let vm = model(Replies([.success(.init(nights: [commands, night(decided: [item(1)])], deciding: [])),
                                .success(.init(nights: [commands], deciding: []))]), now: "2026-11-17T15:00:00Z")
        await vm.load()
        XCTAssertEqual(vm.nightRows.map(\.line), ["2 commands", "1 decided · 1 unsure"])
        XCTAssertEqual(vm.nightRows.map(\.selected), [false, true])
        XCTAssertEqual(vm.page?.decidedCount, 1)
        vm.selectedNight = commands.date
        XCTAssertEqual(vm.page?.commands.map(\.id), [5], "the owner can still open it")
        vm.selectedNight = nil
        await vm.load()
        XCTAssertEqual(vm.page?.commands.map(\.id), [5])
    }

    /// While on screen the journal rereads on every tick (the daemon writes
    /// from another process); once the pane's task ends, it stops.
    func testWatchRereadsOnTickUntilCancelled() async {
        let ticker = ManualTick()
        let snapshot = WatchmanJournalViewModel.Snapshot(nights: [night(decided: [item(1)])], deciding: [])
        let reads = Counter()
        let now = date("2026-11-17T09:00:00Z")
        let tick: @Sendable (Duration) async -> Void = { _ in await ticker.wait() }
        let read: @Sendable () async throws -> WatchmanJournalViewModel.Snapshot = { await reads.bump(); return snapshot }
        let vm = WatchmanJournalViewModel(read: read, now: { now }, calendar: calendar, tick: tick)
        let task = Task { await vm.watch() }
        await until { ticker.waiting == 1 }
        XCTAssertEqual(reads.value, 1)
        ticker.fire()
        await until { reads.value == 2 && ticker.waiting == 1 }
        ticker.fire()
        await until { reads.value == 3 && ticker.waiting == 1 }
        task.cancel()
        ticker.fire()
        await task.value
        XCTAssertEqual(reads.value, 3, "no read after the pane left")
    }

    /// The daemon line follows the daemon while the journal is open (final
    /// review D-1): the status is reread with the journal at the start and
    /// on every tick, and no more once the pane left.
    func testWatchRereadsTheStatusOnTick() async {
        let ticker = ManualTick()
        let snapshot = WatchmanJournalViewModel.Snapshot(nights: [night(decided: [item(1)])], deciding: [])
        let statusReads = Counter()
        let now = date("2026-11-17T09:00:00Z")
        let tick: @Sendable (Duration) async -> Void = { _ in await ticker.wait() }
        let vm = WatchmanJournalViewModel(read: { snapshot }, now: { now }, calendar: calendar, tick: tick)
        let task = Task { await vm.watch { statusReads.bump() } }
        await until { ticker.waiting == 1 }
        XCTAssertEqual(statusReads.value, 1, "read when the journal opens")
        ticker.fire()
        await until { statusReads.value == 2 && ticker.waiting == 1 }
        task.cancel()
        ticker.fire()
        await task.value
        XCTAssertEqual(statusReads.value, 2, "no read after the pane left")
    }

    /// The model never keeps the status callback (fix wave 2): it captures
    /// the app state, which holds the model, so a stored one is a retain
    /// cycle. Once the pane's task ends, what the callback captured goes.
    func testWatchDoesNotKeepTheStatusCallback() async {
        let ticker = ManualTick()
        let snapshot = WatchmanJournalViewModel.Snapshot(nights: [], deciding: [])
        let tick: @Sendable (Duration) async -> Void = { _ in await ticker.wait() }
        let vm = WatchmanJournalViewModel(read: { snapshot }, calendar: calendar, tick: tick)
        var owner: StatusOwner? = StatusOwner()
        weak var weakOwner = owner
        let task = Task { [owner] in await vm.watch { owner?.reads += 1 } }
        await until { ticker.waiting == 1 }
        owner = nil
        task.cancel()
        ticker.fire()
        await task.value
        XCTAssertNil(weakOwner, "the model kept the callback")
        withExtendedLifetime(vm) {}
    }

    /// Yields until `done` holds (no wall-clock wait).
    private func until(_ done: () -> Bool) async {
        for _ in 0..<10_000 where !done() { await Task.yield() }
        XCTAssertTrue(done())
    }
}

/// A reader the test steers per session: each read reports that it started,
/// then waits until the test answers its session; a session answered once
/// answers every later read at once.
private final class SessionReads: @unchecked Sendable {
    private let lock = NSLock()
    private var answers: [Int64: WatchmanJournalViewModel.Snapshot] = [:]
    private var held: [Int64: [CheckedContinuation<WatchmanJournalViewModel.Snapshot, Never>]] = [:]
    private var started: [Int64: AsyncStream<Void>.Continuation] = [:]
    private var streams: [Int64: AsyncStream<Void>] = [:]

    private func stream(_ session: Int64) -> (AsyncStream<Void>, AsyncStream<Void>.Continuation) {
        lock.withLock {
            if let out = streams[session], let input = started[session] { return (out, input) }
            let (out, input) = AsyncStream.makeStream(of: Void.self)
            streams[session] = out
            started[session] = input
            return (out, input)
        }
    }

    func read(_ session: Int64?) async throws -> WatchmanJournalViewModel.Snapshot {
        let id = session ?? 0
        stream(id).1.yield()
        return await withCheckedContinuation { cont in
            let ready: WatchmanJournalViewModel.Snapshot? = lock.withLock {
                if let answer = answers[id] { return answer }
                held[id, default: []].append(cont)
                return nil
            }
            if let ready { cont.resume(returning: ready) }
        }
    }

    /// Waits for the next read of session to start.
    func waitStarted(_ session: Int64) async {
        for await _ in stream(session).0 { break }
    }

    func answer(_ session: Int64, with snapshot: WatchmanJournalViewModel.Snapshot) {
        let waiting = lock.withLock {
            answers[session] = snapshot
            return held.removeValue(forKey: session) ?? []
        }
        waiting.forEach { $0.resume(returning: snapshot) }
    }
}

@MainActor
private final class StatusOwner {
    var reads = 0
}

@MainActor
private final class Counter {
    private(set) var value = 0
    func bump() { value += 1 }
}

/// A tick the test fires by hand.
@MainActor
private final class ManualTick {
    private var waiters: [CheckedContinuation<Void, Never>] = []
    var waiting: Int { waiters.count }
    func wait() async { await withCheckedContinuation { waiters.append($0) } }
    func fire() {
        let all = waiters
        waiters = []
        all.forEach { $0.resume() }
    }
}
