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

    /// Records each pull with the time it began; with `holds` a pull stays in
    /// flight until `finish`, whatever happens to its task.
    @MainActor
    private final class Puller {
        var holds = false
        var failure: Error?
        /// What the released sleeps add up to.
        var now: TimeInterval = 0
        private(set) var times: [TimeInterval] = []
        private(set) var mostAtOnce = 0
        private(set) var cancelled = 0
        private var running = 0
        private var held: [CheckedContinuation<Void, Never>] = []

        var isIdle: Bool { running == 0 }

        func pull() async throws {
            times.append(now)
            running += 1
            mostAtOnce = max(mostAtOnce, running)
            defer { running -= 1 }
            if holds { await withCheckedContinuation { held.append($0) } }
            if Task.isCancelled { cancelled += 1 }
            if let failure { throw failure }
        }

        /// Ends the pull in flight; the ones after it are not held.
        func finish(failure: Error? = nil) {
            holds = false
            self.failure = failure
            let all = held
            held = []
            all.forEach { $0.resume() }
        }
    }

    @MainActor
    private final class Socket { var isLive = false }

    @MainActor
    private final class Bed {
        let sleeper = TickSleeper()
        let socket = Socket()
        let puller = Puller()
        let chase: ChatAnswerChase

        init() { chase = Self.makeChase(sleeper, socket, puller) }

        static func makeChase(_ sleeper: TickSleeper, _ socket: Socket, _ puller: Puller) -> ChatAnswerChase {
            ChatAnswerChase(
                pull: { try await puller.pull() },
                socketLive: { socket.isLive },
                isRefusal: { $0 is Refused },
                sleep: { try? await sleeper.sleep(.seconds($0)) }
            )
        }

        /// The screen of `route` opened and its request went out.
        func open(_ route: SessionChatRoute) {
            chase.screenAppeared(route)
            chase.requestSent(route)
        }
    }

    /// Lets everything that could still run do so, before a check that
    /// something did not happen.
    private func settle() async {
        for _ in 0 ..< 200 { await Task.yield() }
    }

    /// Releases the next `count` sleeps. With `pulls` each brings a pull, which
    /// ends before the next sleep is released unless the puller holds it.
    private func advance(_ bed: Bed, _ count: Int, pulls: Bool = true, line: UInt = #line) async throws {
        for _ in 0 ..< count {
            try await pollBounded({ bed.sleeper.waitingCount == 1 }, "the series sleeps", line: line)
            let sleeps = bed.sleeper.requested.count
            let pulled = bed.puller.times.count
            bed.puller.now += (bed.sleeper.requested.last ?? .zero) / .seconds(1)
            bed.sleeper.tick()
            try await pollBounded(
                { bed.sleeper.requested.count > sleeps || !bed.chase.isRunning }, "the series goes on", line: line)
            if pulls {
                try await pollBounded(
                    { bed.puller.times.count > pulled && (bed.puller.holds || bed.puller.isIdle) }, "a pull", line: line)
            }
        }
    }

    /// Waits until a series that replaced another sleeps, alone.
    private func waitForSleep(_ bed: Bed, number: Int, line: UInt = #line) async throws {
        try await pollBounded(
            { bed.sleeper.requested.count == number && bed.sleeper.waitingCount == 1 }, "the new series sleeps", line: line)
    }

    private func assertTimes(_ times: [TimeInterval], _ expected: [TimeInterval], line: UInt = #line) {
        XCTAssertEqual(times.count, expected.count, "\(times)", line: line)
        for (time, want) in zip(times, expected) { XCTAssertEqual(time, want, accuracy: 0.001, line: line) }
    }

    // MARK: - The schedule

    func testEightPullsThenStops() async throws {
        let bed = Bed()
        bed.open(chatA)
        XCTAssertTrue(bed.chase.isRunning)

        try await advance(bed, 8)

        assertTimes(bed.puller.times, [0.3, 0.8, 1.3, 1.8, 2.3, 2.8, 3.3, 3.8])
        XCTAssertEqual(bed.sleeper.requested.reduce(.zero, +) / .seconds(1), 3.8, accuracy: 0.001)
        XCTAssertFalse(bed.chase.isRunning)
        await settle()
        XCTAssertEqual(bed.puller.times.count, 8)
        XCTAssertEqual(bed.sleeper.waitingCount, 0)
    }

    func testAnEarlyAttemptIsSkippedWithALiveSocket() async throws {
        let bed = Bed()
        bed.socket.isLive = true
        bed.open(chatA)

        try await advance(bed, 3, pulls: false)

        await settle()
        assertTimes(bed.puller.times, [])
        XCTAssertTrue(bed.chase.isRunning)
        bed.chase.stop()
    }

    func testLateAttemptsPullOverALiveSocket() async throws {
        let bed = Bed()
        bed.socket.isLive = true
        bed.open(chatA)

        try await advance(bed, 3, pulls: false)
        try await advance(bed, 5)

        assertTimes(bed.puller.times, [1.8, 2.3, 2.8, 3.3, 3.8])
        XCTAssertFalse(bed.chase.isRunning)
    }

    /// The socket is asked at each attempt, not once at the start.
    func testASocketLostMidSeriesBringsTheEarlyAttemptsBack() async throws {
        let bed = Bed()
        bed.socket.isLive = true
        bed.open(chatA)
        try await advance(bed, 1, pulls: false)

        bed.socket.isLive = false
        try await advance(bed, 1)

        assertTimes(bed.puller.times, [0.8])
        bed.chase.stop()
    }

    // MARK: - A slow pull

    /// The attempts inside a slow pull start none beside it; together they
    /// bring one pull when it ends, and the later ones keep their times.
    func testASlowPullIsJoinedNotDoubled() async throws {
        let bed = Bed()
        bed.puller.holds = true
        bed.open(chatA)
        try await advance(bed, 1)
        try await advance(bed, 2, pulls: false)
        assertTimes(bed.puller.times, [0.3])

        bed.puller.finish()
        try await pollBounded({ bed.puller.times.count == 2 && bed.puller.isIdle }, "the pull owed")
        await settle()
        try await advance(bed, 1)

        assertTimes(bed.puller.times, [0.3, 1.3, 1.8])
        XCTAssertEqual(bed.puller.mostAtOnce, 1)
        bed.chase.stop()
    }

    /// A bed whose first pull is held past the eighth attempt.
    private func bedWithAPullOutlastingTheSeries() async throws -> Bed {
        let bed = Bed()
        bed.puller.holds = true
        addTeardownBlock { @MainActor in
            bed.chase.stop()
            bed.puller.finish()
            bed.sleeper.cancelAll()
        }
        bed.open(chatA)
        try await advance(bed, 1)
        try await advance(bed, 7, pulls: false)
        XCTAssertFalse(bed.chase.isRunning)
        assertTimes(bed.puller.times, [0.3])
        return bed
    }

    func testANewerChatsRequestClearsThePullTheOlderSeriesOwed() async throws {
        let bed = try await bedWithAPullOutlastingTheSeries()

        bed.open(chatB)
        try await pollBounded({ bed.sleeper.waitingCount == 1 }, "the new series sleeps")
        bed.puller.finish()
        await settle()
        assertTimes(bed.puller.times, [0.3])

        try await advance(bed, 1)
        XCTAssertEqual(bed.puller.times.count, 2, "the newer series keeps its own schedule")
        bed.chase.stop()
    }

    func testAnOwedPullThatSwallowsAttemptsOwesAnother() async throws {
        let bed = Bed()
        bed.puller.holds = true
        addTeardownBlock { @MainActor in
            bed.chase.stop()
            bed.puller.finish()
            bed.sleeper.cancelAll()
        }
        bed.open(chatA)
        try await advance(bed, 1)
        try await advance(bed, 1, pulls: false)

        bed.puller.finish()
        bed.puller.holds = true
        try await pollBounded({ bed.puller.times.count == 2 }, "the pull owed")
        try await advance(bed, 1, pulls: false)
        XCTAssertEqual(bed.puller.times.count, 2)

        bed.puller.finish()
        try await pollBounded({ bed.puller.times.count == 3 && bed.puller.isIdle }, "the pull the owed one owed")
        XCTAssertEqual(bed.puller.mostAtOnce, 1)
    }

    func testAPullOutlastingTheSeriesIsFollowedByOnePull() async throws {
        let bed = try await bedWithAPullOutlastingTheSeries()

        bed.puller.finish()

        try await pollBounded({ bed.puller.times.count == 2 && bed.puller.isIdle }, "the pull owed")
        await settle()
        assertTimes(bed.puller.times, [0.3, 3.8])
        XCTAssertEqual(bed.puller.mostAtOnce, 1)
    }

    func testAPullOutlastingTheSeriesOwesNothingOnceTheChatIsDone() async throws {
        let ends: [(String, (ChatAnswerChase) -> Void)] = [
            ("record", { $0.recordArrived(self.chatA) }),
            ("close", { $0.screenClosed(self.chatA) }),
            ("stop", { $0.stop() })
        ]
        for (name, end) in ends {
            let bed = try await bedWithAPullOutlastingTheSeries()

            end(bed.chase)
            bed.puller.finish()

            try await pollBounded({ bed.puller.isIdle }, "the pull ended")
            await settle()
            XCTAssertEqual(bed.puller.times.count, 1, name)
        }
    }

    func testAPullOutlastingTheSeriesOwesNothingOnceRefused() async throws {
        let bed = try await bedWithAPullOutlastingTheSeries()

        bed.puller.finish(failure: Refused())

        try await pollBounded({ bed.puller.isIdle }, "the pull ended")
        await settle()
        XCTAssertEqual(bed.puller.times.count, 1)
    }

    func testTheSeriesIsOverWithTheEighthPullInFlight() async throws {
        let bed = Bed()
        bed.open(chatA)
        try await advance(bed, 7)
        bed.puller.holds = true

        try await advance(bed, 1)

        XCTAssertFalse(bed.puller.isIdle)
        XCTAssertFalse(bed.chase.isRunning)
        bed.puller.finish()
        try await pollBounded({ bed.puller.isIdle }, "the pull ended")
        await settle()
        XCTAssertEqual(bed.puller.times.count, 8)
    }

    // MARK: - One per open, one per hub

    func testASecondRequestRestartsNotDoubles() async throws {
        let bed = Bed()
        bed.puller.holds = true
        bed.open(chatA)
        try await advance(bed, 1)
        try await waitForSleep(bed, number: 2)

        bed.open(chatB)
        try await waitForSleep(bed, number: 3)
        XCTAssertEqual((bed.sleeper.requested.last ?? .zero) / .seconds(1), 0.3, accuracy: 0.001)

        // B's first attempt falls inside A's pull: it runs when that one ends.
        try await advance(bed, 1, pulls: false)
        assertTimes(bed.puller.times, [0.3])
        bed.puller.finish()
        try await pollBounded({ bed.puller.times.count == 2 && bed.puller.isIdle }, "the pull owed")
        try await advance(bed, 7)

        XCTAssertEqual(bed.puller.times.count, 9)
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
    func testARepeatRequestAfterAnUnansweredSeriesStartsNothing() async throws {
        let bed = Bed()
        bed.open(chatA)
        try await advance(bed, 8)

        bed.chase.requestSent(chatA)

        XCTAssertFalse(bed.chase.isRunning)
        XCTAssertEqual(bed.puller.times.count, 8)
    }

    /// The older chat's repeat does not take the series from the newest one.
    func testARepeatOfTheOlderChatLeavesTheSeries() {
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

    func testAReopenedChatStartsANewSeries() {
        let bed = Bed()
        bed.open(chatA)
        bed.chase.recordArrived(chatA)
        bed.chase.screenClosed(chatA)

        bed.open(chatA)

        XCTAssertTrue(bed.chase.isRunning)
        bed.chase.stop()
    }

    // MARK: - What ends it

    /// A series that pulled twice is ended by `end`: no sleep, no pull after it.
    private func assertEnds(_ end: (ChatAnswerChase) -> Void, line: UInt = #line) async throws {
        let bed = Bed()
        bed.open(chatA)
        try await advance(bed, 2, line: line)
        try await waitForSleep(bed, number: 3, line: line)

        end(bed.chase)

        XCTAssertFalse(bed.chase.isRunning, line: line)
        try await pollBounded({ bed.sleeper.waitingCount == 0 }, "the sleep ends with the series", line: line)
        await settle()
        XCTAssertEqual(bed.puller.times.count, 2, line: line)
        XCTAssertEqual(bed.sleeper.requested.count, 3, line: line)
    }

    func testStopsWhenTheRecordArrives() async throws {
        try await assertEnds { $0.recordArrived(self.chatA) }
    }

    func testStopsWhenTheChatCloses() async throws {
        try await assertEnds { $0.screenClosed(self.chatA) }
    }

    /// The series ends and the pull in flight is cancelled.
    func testStopsWhenTheAppLeaves() async throws {
        try await assertEnds { $0.stop() }

        let bed = Bed()
        bed.puller.holds = true
        bed.open(chatA)
        try await advance(bed, 1)
        bed.chase.stop()
        bed.puller.finish()
        try await pollBounded({ bed.puller.isIdle }, "the pull ended")
        XCTAssertEqual(bed.puller.cancelled, 1)
    }

    /// `stop` ends the running series for good, but a chat whose request was
    /// still queued gets its series when the request goes out after the
    /// return: no screen appears again then.
    func testStopsWhenTheSessionStops() async throws {
        let bed = Bed()
        bed.open(chatA)
        try await waitForSleep(bed, number: 1)
        bed.chase.screenAppeared(chatB)

        bed.chase.stop()

        bed.chase.requestSent(chatA)
        XCTAssertFalse(bed.chase.isRunning)
        try await pollBounded({ bed.sleeper.waitingCount == 0 }, "A's sleep ends")
        bed.chase.requestSent(chatB)
        XCTAssertTrue(bed.chase.isRunning)
        try await waitForSleep(bed, number: 2)
        try await advance(bed, 8)
        XCTAssertEqual(bed.puller.times.count, 8)
    }

    /// A bed where `stop` cancelled chat A's pull, which has not ended yet, and
    /// chat B's series started after it.
    private func bedWithACancelledPullUnwinding() async throws -> Bed {
        let bed = Bed()
        bed.puller.holds = true
        bed.open(chatA)
        try await advance(bed, 1)
        try await waitForSleep(bed, number: 2)
        bed.chase.stop()
        try await pollBounded({ bed.sleeper.waitingCount == 0 }, "A's sleep ends")
        bed.open(chatB)
        try await waitForSleep(bed, number: 3)
        return bed
    }

    func testACancelledPullsLateRefusalLeavesTheNextSeries() async throws {
        let bed = try await bedWithACancelledPullUnwinding()

        bed.puller.finish(failure: Refused())
        try await pollBounded({ bed.puller.isIdle }, "the cancelled pull ended")
        await settle()

        XCTAssertTrue(bed.chase.isRunning)
        bed.puller.failure = nil
        try await advance(bed, 8)
        XCTAssertEqual(bed.puller.times.count, 9)
    }

    func testACancelledPullDoesNotSwallowTheNextSeriesAttempts() async throws {
        let bed = try await bedWithACancelledPullUnwinding()
        try await advance(bed, 8, pulls: false)
        XCTAssertEqual(bed.puller.times.count, 1)

        bed.puller.finish()

        try await pollBounded({ bed.puller.times.count == 2 && bed.puller.isIdle }, "B's pull")
        XCTAssertEqual(bed.puller.mostAtOnce, 1)
    }

    func testARefusedPullEndsTheSeries() async throws {
        let bed = Bed()
        bed.puller.failure = Refused()
        bed.open(chatA)

        try await advance(bed, 1)

        try await pollBounded({ !bed.chase.isRunning }, "the refusal ends the series")
        try await pollBounded({ bed.sleeper.waitingCount == 0 }, "the sleep ends with the series")
        await settle()
        assertTimes(bed.puller.times, [0.3])
    }

    /// The relay refuses the hub, not one chat.
    func testARefusalOfTheOlderChatsPullEndsTheNewestSeries() async throws {
        let bed = Bed()
        bed.puller.holds = true
        bed.open(chatA)
        try await advance(bed, 1)
        try await waitForSleep(bed, number: 2)
        bed.open(chatB)
        try await waitForSleep(bed, number: 3)
        try await advance(bed, 1, pulls: false)
        XCTAssertTrue(bed.chase.isRunning)

        bed.puller.finish(failure: Refused())

        try await pollBounded({ !bed.chase.isRunning }, "the refusal ends B's series")
        await settle()
        XCTAssertEqual(bed.puller.times.count, 1)
    }

    func testAFailedPullGoesOnToTheNextAttempt() async throws {
        let bed = Bed()
        bed.puller.failure = Offline()
        bed.open(chatA)

        try await advance(bed, 8)

        XCTAssertEqual(bed.puller.times.count, 8)
    }

    func testAnotherChatsRecordDoesNotStopTheSeries() async throws {
        let bed = Bed()
        bed.open(chatA)
        try await advance(bed, 1)
        try await waitForSleep(bed, number: 2)
        bed.open(chatB)

        bed.chase.recordArrived(chatA)

        XCTAssertTrue(bed.chase.isRunning)
        try await waitForSleep(bed, number: 3)
        try await advance(bed, 1)
        XCTAssertEqual(bed.puller.times.count, 2)
        bed.chase.recordArrived(chatB)
        XCTAssertFalse(bed.chase.isRunning)
    }

    /// The series does not keep its owner: a chase dropped mid-series goes,
    /// and the sleep that ends later brings no pull.
    func testADroppedChaseIsReleased() async throws {
        let (sleeper, puller) = (TickSleeper(), Puller())
        var chase: ChatAnswerChase? = Bed.makeChase(sleeper, Socket(), puller)
        let dropped = { [weak chase] in chase }
        chase?.screenAppeared(chatA)
        chase?.requestSent(chatA)
        try await pollBounded({ sleeper.waitingCount == 1 }, "the series sleeps")

        chase = nil
        sleeper.tick()

        try await pollBounded({ dropped() == nil }, "the chase is released")
        await settle()
        XCTAssertEqual(puller.times.count, 0)
        XCTAssertEqual(sleeper.requested.count, 1)
    }
}
