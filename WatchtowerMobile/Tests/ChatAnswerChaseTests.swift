import XCTest
@testable import WatchtowerMobile

/// The pull series after a chat request (session open speed spec, P2): its
/// schedule, one series per open of a screen and per hub, and what ends it.
/// Time is the sleeps the test releases; nothing waits on a clock.
@MainActor
final class ChatAnswerChaseTests: XCTestCase {
    private struct Refused: Error {}
    private struct Offline: Error {}

    private let chatA = SessionChatRoute(sessionID: 1, agentID: nil)
    private let chatB = SessionChatRoute(sessionID: 2, agentID: nil)

    /// A sleep the test releases. `time` is what the released sleeps add up to.
    @MainActor
    private final class HeldSleep {
        private(set) var intervals: [TimeInterval] = []
        private(set) var time: TimeInterval = 0
        private var held: (id: Int, continuation: CheckedContinuation<Void, Never>)?

        var isHeld: Bool { held != nil }

        func sleep(_ interval: TimeInterval) async {
            intervals.append(interval)
            let id = intervals.count
            await withTaskCancellationHandler {
                await withCheckedContinuation { held = (id, $0) }
            } onCancel: {
                Task { @MainActor in self.end(id) }
            }
        }

        func release() {
            guard let held else { return }
            time += intervals[held.id - 1]
            end(held.id)
        }

        private func end(_ id: Int) {
            guard let held, held.id == id else { return }
            self.held = nil
            held.continuation.resume()
        }
    }

    /// Records each pull with the time it began; with `holds` a pull stays in
    /// flight until `finish`, whatever happens to its task.
    @MainActor
    private final class Puller {
        var holds = false
        var failure: Error?
        private(set) var times: [TimeInterval] = []
        private(set) var mostAtOnce = 0
        private(set) var cancelled = 0
        private var running = 0
        private var held: [CheckedContinuation<Void, Never>] = []
        private let clock: HeldSleep

        init(clock: HeldSleep) { self.clock = clock }

        var isIdle: Bool { running == 0 }

        func pull() async throws {
            times.append(clock.time)
            running += 1
            mostAtOnce = max(mostAtOnce, running)
            defer { running -= 1 }
            if holds { await withCheckedContinuation { held.append($0) } }
            if Task.isCancelled { cancelled += 1 }
            if let failure { throw failure }
        }

        func finish() {
            let all = held
            held = []
            all.forEach { $0.resume() }
        }
    }

    @MainActor
    private final class Socket { var isLive = false }

    @MainActor
    private final class Bed {
        let sleep = HeldSleep()
        let socket = Socket()
        let puller: Puller
        let chase: ChatAnswerChase

        init() {
            let (sleep, socket, puller) = (sleep, socket, Puller(clock: sleep))
            self.puller = puller
            chase = ChatAnswerChase(
                pull: { try await puller.pull() },
                socketLive: { socket.isLive },
                isRefusal: { $0 is Refused },
                sleep: { await sleep.sleep($0) }
            )
        }

        /// The screen of `route` opened and its request went out.
        func open(_ route: SessionChatRoute) {
            chase.screenAppeared(route)
            chase.requestSent(route)
        }
    }

    private func poll(_ what: String, _ condition: () -> Bool) async {
        for _ in 0 ..< 10_000 where !condition() { await Task.yield() }
        XCTAssertTrue(condition(), what)
    }

    /// Lets everything that could still run do so.
    private func settle() async {
        for _ in 0 ..< 50 { await Task.yield() }
    }

    /// Releases `count` sleeps, each once the series waits in it.
    private func advance(_ bed: Bed, _ count: Int) async {
        for _ in 0 ..< count {
            await poll("the series sleeps") { bed.sleep.isHeld }
            bed.sleep.release()
            await settle()
        }
    }

    private func assertTimes(_ times: [TimeInterval], _ expected: [TimeInterval], line: UInt = #line) {
        XCTAssertEqual(times.count, expected.count, "\(times)", line: line)
        for (time, want) in zip(times, expected) { XCTAssertEqual(time, want, accuracy: 0.001, line: line) }
    }

    // MARK: - The schedule

    func testEightPullsThenStops() async {
        let bed = Bed()
        bed.open(chatA)
        XCTAssertTrue(bed.chase.isRunning)

        await advance(bed, 8)

        assertTimes(bed.puller.times, [0.3, 0.8, 1.3, 1.8, 2.3, 2.8, 3.3, 3.8])
        XCTAssertEqual(bed.sleep.intervals.reduce(0, +), 3.8, accuracy: 0.001)
        XCTAssertFalse(bed.chase.isRunning)
        XCTAssertFalse(bed.sleep.isHeld)
    }

    func testAnEarlyAttemptIsSkippedWithALiveSocket() async {
        let bed = Bed()
        bed.socket.isLive = true
        bed.open(chatA)

        await advance(bed, 3)

        assertTimes(bed.puller.times, [])
        XCTAssertTrue(bed.chase.isRunning)
    }

    func testLateAttemptsPullOverALiveSocket() async {
        let bed = Bed()
        bed.socket.isLive = true
        bed.open(chatA)

        await advance(bed, 8)

        assertTimes(bed.puller.times, [1.8, 2.3, 2.8, 3.3, 3.8])
        XCTAssertFalse(bed.chase.isRunning)
    }

    /// The socket is asked at each attempt, not once at the start.
    func testASocketLostMidSeriesBringsTheEarlyAttemptsBack() async {
        let bed = Bed()
        bed.socket.isLive = true
        bed.open(chatA)
        await advance(bed, 1)

        bed.socket.isLive = false
        await advance(bed, 1)

        assertTimes(bed.puller.times, [0.8])
    }

    /// A slow pull takes the attempts that fall inside it: no second pull
    /// beside it, and the later ones keep their times.
    func testASlowPullIsJoinedNotDoubled() async {
        let bed = Bed()
        bed.puller.holds = true
        bed.open(chatA)
        await advance(bed, 3)
        assertTimes(bed.puller.times, [0.3])

        bed.puller.finish()
        await settle()
        await advance(bed, 1)

        assertTimes(bed.puller.times, [0.3, 1.8])
        XCTAssertEqual(bed.puller.mostAtOnce, 1)
        bed.puller.finish()
    }

    // MARK: - One per open, one per hub

    func testASecondRequestRestartsNotDoubles() async {
        let bed = Bed()
        bed.puller.holds = true
        bed.open(chatA)
        await advance(bed, 1)
        assertTimes(bed.puller.times, [0.3])
        await poll("A's series waits for its second attempt") { bed.sleep.isHeld }

        bed.open(chatB)
        await poll("B's series sleeps") { bed.sleep.intervals.count == 3 && bed.sleep.isHeld }
        XCTAssertEqual(bed.sleep.intervals.last ?? 0, 0.3, accuracy: 0.001)

        // B's first attempt falls inside A's pull and joins it.
        await advance(bed, 1)
        assertTimes(bed.puller.times, [0.3])
        bed.puller.holds = false
        bed.puller.finish()
        await settle()
        await advance(bed, 7)

        XCTAssertEqual(bed.puller.times.count, 8)
        XCTAssertEqual(bed.puller.mostAtOnce, 1)
        XCTAssertFalse(bed.chase.isRunning)
    }

    func testARepeatRequestStartsNothing() async {
        let bed = Bed()
        bed.open(chatA)
        bed.chase.recordArrived(chatA)

        bed.chase.requestSent(chatA)

        XCTAssertFalse(bed.chase.isRunning)
        await settle()
        assertTimes(bed.puller.times, [])
    }

    /// The Mac did not answer the whole series: the 60 s repeat still starts
    /// no other one.
    func testARepeatRequestAfterAnUnansweredSeriesStartsNothing() async {
        let bed = Bed()
        bed.open(chatA)
        await advance(bed, 8)

        bed.chase.requestSent(chatA)

        XCTAssertFalse(bed.chase.isRunning)
        XCTAssertEqual(bed.puller.times.count, 8)
    }

    /// The older chat's repeat does not take the series from the newest one.
    func testARepeatOfTheOlderChatLeavesTheSeries() async {
        let bed = Bed()
        bed.open(chatA)
        bed.open(chatB)

        bed.chase.requestSent(chatA)
        bed.chase.screenClosed(chatA)

        XCTAssertTrue(bed.chase.isRunning)
        bed.chase.screenClosed(chatB)
        XCTAssertFalse(bed.chase.isRunning)
    }

    func testARecordBeforeTheRequestLeavesNothingToChase() {
        let bed = Bed()
        bed.chase.screenAppeared(chatA)
        bed.chase.recordArrived(chatA)

        bed.chase.requestSent(chatA)

        XCTAssertFalse(bed.chase.isRunning)
    }

    func testARequestWithoutAScreenStartsNothing() {
        let bed = Bed()
        bed.chase.requestSent(chatA)
        XCTAssertFalse(bed.chase.isRunning)
    }

    func testAReopenedChatStartsANewSeries() async {
        let bed = Bed()
        bed.open(chatA)
        bed.chase.recordArrived(chatA)
        bed.chase.screenClosed(chatA)

        bed.open(chatA)

        XCTAssertTrue(bed.chase.isRunning)
        bed.chase.stop()
    }

    // MARK: - What ends it

    private func assertStops(_ stop: (Bed) -> Void, line: UInt = #line) async {
        let bed = Bed()
        bed.open(chatA)
        await advance(bed, 2)
        XCTAssertEqual(bed.puller.times.count, 2, line: line)
        await poll("the series sleeps") { bed.sleep.isHeld }

        stop(bed)

        XCTAssertFalse(bed.chase.isRunning, line: line)
        await poll("the sleep ends with the series") { !bed.sleep.isHeld }
        await settle()
        XCTAssertEqual(bed.puller.times.count, 2, line: line)
        XCTAssertEqual(bed.sleep.intervals.count, 3, line: line)
    }

    func testStopsWhenTheRecordArrives() async {
        await assertStops { $0.chase.recordArrived(self.chatA) }
    }

    func testStopsWhenTheChatCloses() async {
        await assertStops { $0.chase.screenClosed(self.chatA) }
    }

    /// Leaving the app also cancels the pull in flight.
    func testStopsWhenTheAppLeaves() async {
        await assertStops { $0.chase.stop() }

        let bed = Bed()
        bed.puller.holds = true
        bed.open(chatA)
        await advance(bed, 1)
        bed.chase.stop()
        bed.puller.finish()
        await poll("the pull ended") { bed.puller.isIdle }
        XCTAssertEqual(bed.puller.cancelled, 1)
    }

    /// A request that leaves the outbox as the session stops starts nothing.
    func testStopsWhenTheSessionStops() async {
        await assertStops { $0.chase.stop() }

        let bed = Bed()
        bed.chase.screenAppeared(chatA)
        bed.chase.stop()
        bed.chase.requestSent(chatA)
        XCTAssertFalse(bed.chase.isRunning)
    }

    func testARefusedPullEndsTheSeries() async {
        let bed = Bed()
        bed.puller.failure = Refused()
        bed.open(chatA)

        await advance(bed, 1)

        await poll("the refusal ends the series") { !bed.chase.isRunning }
        await settle()
        assertTimes(bed.puller.times, [0.3])
        XCTAssertFalse(bed.sleep.isHeld)
    }

    func testAFailedPullGoesOnToTheNextAttempt() async {
        let bed = Bed()
        bed.puller.failure = Offline()
        bed.open(chatA)

        await advance(bed, 8)

        XCTAssertEqual(bed.puller.times.count, 8)
    }

    func testAnotherChatsRecordDoesNotStopTheSeries() async {
        let bed = Bed()
        bed.open(chatA)
        await advance(bed, 1)
        bed.open(chatB)

        bed.chase.recordArrived(chatA)

        XCTAssertTrue(bed.chase.isRunning)
        await poll("B's series sleeps") { bed.sleep.intervals.count == 3 && bed.sleep.isHeld }
        await advance(bed, 1)
        XCTAssertEqual(bed.puller.times.count, 2)
        bed.chase.recordArrived(chatB)
        XCTAssertFalse(bed.chase.isRunning)
    }
}
