import Foundation
import os
@testable import WatchtowerHostedRelay
import WatchtowerHostedRelayTesting
import WatchtowerRelayProto
import XCTest

/// Live link R2: a socket request gets no more time than an HTTPS one (`HostedRelayConnection.requestTimeout`,
/// on the manual clock). Its expiry is a loss after the write (a read is resent over HTTPS, an upload is not
/// replayed), and it retires the socket, so the next op does not wait again.
final class HostedRelayRequestDeadlineTests: XCTestCase {
    private static let timeout = HostedRelayConnection.requestTimeout
    private var sessions: [(HostedRelaySession, SessionOwner)] = []

    override func tearDown() async throws {
        for (session, owner) in sessions { await session.detach(owner: ObjectIdentifier(owner)) }
        sessions = []
        try await super.tearDown()
    }

    /// The next unconditional op after a timed-out one goes out at once (over HTTPS, the socket retired),
    /// not after a second wait; the timed-out op itself is not replayed.
    func testTheNextOpAfterATimeoutDoesNotWaitAgain() async throws {
        let harness = try RelayClientHarness()
        let socket = ScriptedRelaySocket(requests: ["removeSlot": .silent])
        let session = await liveSession(harness, socket)

        let first = Task { try await session.send(RelayClientHarness.removeSlot) }
        await harness.clock.waitForSleeps(Self.timeout, count: 2)
        harness.clock.manual.advance(by: Self.timeout)
        let lost = await finish(first)
        XCTAssertEqual(lost?.error as? HostedRelayError, .unreachable)
        XCTAssertEqual(harness.http.requests("removeSlot").count, 0, "the timed-out op is not replayed")
        XCTAssertEqual(socket.closedWith, 1000, "the socket is retired")

        let next = Task { try await session.send(RelayClientHarness.removeSlot) }
        let answered = await finish(next)
        XCTAssertNotNil(answered?.value, "answered without moving the clock")
        XCTAssertEqual(harness.http.requests("removeSlot").count, 1, "over HTTPS")
    }

    /// An unanswered read is resent over HTTPS once its deadline passes.
    func testAnUnansweredReadIsResentOverHTTPS() async throws {
        let harness = try RelayClientHarness()
        var download = Relay_V1_Response()
        download.download = Relay_V1_Download()
        harness.http.script("getDownload", [.ok(download)])
        let session = await liveSession(harness, ScriptedRelaySocket(requests: ["getDownload": .silent]))

        let read = Task { try await session.getDownload(Relay_V1_GetDownload()) }
        await harness.clock.waitForSleeps(Self.timeout, count: 2)
        harness.clock.manual.advance(by: Self.timeout)

        let result = await finish(read)
        XCTAssertNotNil(result?.value)
        XCTAssertEqual(harness.http.requests("getDownload").count, 1)
    }

    /// An unanswered `create_upload` may have run: `.unreachable`, never replayed over HTTPS.
    func testAnUnansweredUploadIsNotReplayed() async throws {
        let harness = try RelayClientHarness()
        let session = await liveSession(harness, ScriptedRelaySocket(requests: ["createUpload": .silent]))

        let upload = Task { try await session.createUpload(Relay_V1_CreateUpload()) }
        await harness.clock.waitForSleeps(Self.timeout, count: 2)
        harness.clock.manual.advance(by: Self.timeout)

        let result = await finish(upload)
        XCTAssertEqual(result?.error as? HostedRelayError, .unreachable)
        XCTAssertEqual(harness.http.requests("createUpload").count, 0)
    }

    /// The deadline covers a write that never returns: it starts before the write.
    func testTheDeadlineCoversAWriteThatNeverReturns() async throws {
        let harness = try RelayClientHarness()
        let socket = ScriptedRelaySocket(hangsRequests: true)
        harness.sockets.script([.socket(socket)])
        let connection = await harness.client.connect(zones: [])
        let events = EventProbe(connection)
        let first = await events.next()
        XCTAssertEqual(first, .connected)

        let request = Task { try await connection.send(RelayClientHarness.removeSlot) }
        let timed = await bounded { harness.clock.sleeps(of: Self.timeout) >= 2 }
        guard timed else { return XCTFail("the request's deadline did not start while its write hangs") }
        await harness.clock.waitForSleeps(Self.timeout, count: 2)
        harness.clock.manual.advance(by: Self.timeout)

        let result = await finish(request)
        XCTAssertEqual(result?.error as? HostedRelayError, .unreachable)
        XCTAssertEqual(socket.closedWith, 1000)
        await connection.close()
    }

    /// A caller that sends again the moment its request timed out is refused before the write (`.notSent`,
    /// so the session goes over HTTPS), never written to the retired socket.
    func testASendRightAfterATimeoutIsNotSent() async throws {
        let harness = try RelayClientHarness()
        harness.sockets.script([.socket(ScriptedRelaySocket(requests: ["removeSlot": .silent]))])
        let connection = await harness.client.connect(zones: [])
        let events = EventProbe(connection)
        let first = await events.next()
        XCTAssertEqual(first, .connected)

        let both = Task { () -> [HostedRelayConnection.SocketLoss?] in
            try Task.checkCancellation()
            var losses: [HostedRelayConnection.SocketLoss?] = []
            for _ in 0..<2 {
                do {
                    _ = try await connection.request(RelayClientHarness.removeSlot)
                    losses.append(nil)
                } catch {
                    losses.append(error as? HostedRelayConnection.SocketLoss)
                }
            }
            return losses
        }
        await harness.clock.waitForSleeps(Self.timeout, count: 2)
        harness.clock.manual.advance(by: Self.timeout)

        let result = await finish(both)
        XCTAssertEqual(result?.value, [.lost, .notSent])
        await connection.close()
    }

    /// Retiring an older socket fails only its own requests: one written to the newer socket keeps waiting.
    func testANewerSocketsRequestSurvivesAnOlderDetach() async throws {
        let harness = try RelayClientHarness()
        let old = ScriptedRelaySocket()
        let newer = ScriptedRelaySocket(requests: ["removeSlot": .silent])
        harness.sockets.script([.socket(old), .socket(newer)])
        let connection = await harness.client.connect(zones: [])
        let events = EventProbe(connection)
        let connected = await events.next()
        XCTAssertEqual(connected, .connected)
        let oldGeneration = try XCTUnwrap(connection.liveGeneration)
        old.closeFromServer(1006)
        let delay = await harness.clock.waitForSleep { $0 < .seconds(10) }
        harness.clock.manual.advance(by: delay)
        await spin { connection.liveGeneration.map { $0 > oldGeneration } == true }

        let request = Task { try await connection.request(RelayClientHarness.removeSlot) }
        await spin { newer.sent.contains { if case .request = $0.kind { return true } else { return false } } }
        connection.detach(oldGeneration)

        let failedEarly = await finishes(request)
        XCTAssertFalse(failedEarly, "the newer socket's request still waits")
        await connection.close()
    }

    /// A caller cancelled while its frame's write is in flight cancels the write: nothing is written.
    func testACancelledCallerDoesNotGetItsFrameWritten() async throws {
        let harness = try RelayClientHarness()
        let socket = ScriptedRelaySocket(hangsRequests: true)
        harness.sockets.script([.socket(socket)])
        let connection = await harness.client.connect(zones: [])
        let events = EventProbe(connection)
        let first = await events.next()
        XCTAssertEqual(first, .connected)

        let request = Task { try await connection.send(RelayClientHarness.removeSlot) }
        await spin { socket.hangingWrites == 1 }
        request.cancel()

        let cancelled = await bounded { socket.cancelledWrites == 1 }
        XCTAssertTrue(cancelled, "the write was cancelled with its caller")
        XCTAssertFalse(socket.sent.contains { if case .request = $0.kind { return true } else { return false } }, "no frame written")
        await connection.close()
    }

    // MARK: - A read asked over HTTPS too

    /// HTTPS answers a read that waits on a silent socket: the read returns at once, and its socket request keeps its
    /// deadline, which retires the socket without another resend.
    func testAnHTTPSAnswerLeavesTheSilentSocketItsDeadline() async throws {
        let harness = try RelayClientHarness()
        let socket = ScriptedRelaySocket(requests: ["getDownload": .silent])
        let (read, overHTTPS, connection) = try await waitingRead(harness, socket, over: [.ok(Self.download)])
        overHTTPS.fire()

        let result = await finish(read)
        XCTAssertNotNil(result?.value)
        XCTAssertNil(socket.closedWith)
        XCTAssertEqual(connection.pendingRequests, 1, "the socket still owes its answer")

        await harness.clock.waitForSleeps(Self.timeout, count: 2)
        harness.clock.manual.advance(by: Self.timeout)
        await socket.waitUntilClosedByClient()
        XCTAssertEqual(connection.pendingRequests, 0)
        XCTAssertEqual(harness.http.requests("getDownload").count, 1, "the timed-out request is not sent again")
    }

    /// The socket answers after HTTPS did: the answer is dropped, nothing waits any more, and the socket stays.
    func testALateSocketAnswerAfterTheHTTPSOneLeavesNothingPending() async throws {
        let harness = try RelayClientHarness()
        let socket = ScriptedRelaySocket(requests: ["getDownload": .held])
        let (read, overHTTPS, connection) = try await waitingRead(harness, socket, over: [.ok(Self.download)])
        overHTTPS.fire()
        let result = await finish(read)
        XCTAssertNotNil(result?.value)

        await answerHeld(socket)

        let settled = await bounded { connection.pendingRequests == 0 }
        XCTAssertTrue(settled)
        await harness.clock.waitForSleeps(Self.timeout, count: 1)
        XCTAssertNil(socket.closedWith)
    }

    /// The socket answers `UNAVAILABLE` after HTTPS answered the read: nobody waits, so it is not asked again.
    func testALateUnavailableAfterTheHTTPSAnswerIsNotRetried() async throws {
        let harness = try RelayClientHarness()
        let socket = ScriptedRelaySocket(requests: ["getDownload": .held])
        let (read, overHTTPS, connection) = try await waitingRead(harness, socket, over: [.ok(Self.download)])
        overHTTPS.fire()
        let result = await finish(read)
        XCTAssertNotNil(result?.value)

        await answerHeld(socket, as: .unavailable)

        let settled = await bounded { connection.pendingRequests == 0 }
        XCTAssertTrue(settled)
        let retrying = await bounded { harness.clock.sleeps(of: Self.firstRetry) > 0 }
        XCTAssertFalse(retrying)
        XCTAssertEqual(downloadsAsked(socket), 1)
    }

    /// HTTPS answers the read while its socket request waits to retry an `UNAVAILABLE`: the retry is not sent.
    func testAnHTTPSAnswerDuringTheRetryDelayEndsTheRetries() async throws {
        let harness = try RelayClientHarness()
        let socket = ScriptedRelaySocket(requests: ["getDownload": .held])
        let (read, overHTTPS, _) = try await waitingRead(harness, socket, over: [.ok(Self.download)])
        await answerHeld(socket, as: .unavailable)
        await harness.clock.waitForSleeps(Self.firstRetry, count: 1)
        overHTTPS.fire()
        let result = await finish(read)
        XCTAssertNotNil(result?.value)

        harness.clock.manual.advance(by: Self.firstRetry)

        let asked = await bounded { downloadsAsked(socket) > 1 }
        XCTAssertFalse(asked)
    }

    /// A read nobody answered over HTTPS still retries its socket's `UNAVAILABLE`.
    func testAnUnavailableReadStillWaitedForIsRetriedOnTheSocket() async throws {
        let harness = try RelayClientHarness()
        let socket = ScriptedRelaySocket(requests: ["getDownload": .held])
        let (read, _, _) = try await waitingRead(harness, socket, over: [])
        defer { read.cancel() }
        await answerHeld(socket, as: .unavailable)
        await harness.clock.waitForSleeps(Self.firstRetry, count: 1)

        harness.clock.manual.advance(by: Self.firstRetry)

        let asked = await bounded { downloadsAsked(socket) == 2 }
        XCTAssertTrue(asked)
    }

    /// A read cancelled by its caller cancels its socket request: that says nothing about the socket.
    func testACancelledReadCancelsItsSocketRequest() async throws {
        let harness = try RelayClientHarness()
        let socket = ScriptedRelaySocket(requests: ["getDownload": .silent])
        let (read, _, connection) = try await waitingRead(harness, socket, over: [])

        read.cancel()

        let result = await finish(read)
        XCTAssertTrue(result?.error is CancellationError)
        let settled = await bounded { connection.pendingRequests == 0 }
        XCTAssertTrue(settled)
        XCTAssertNil(socket.closedWith)
    }

    /// What the relay says over HTTPS is the read's, although the socket is still waited on.
    func testAnHTTPSRefusalFailsAReadThatWaitsOnTheSocket() async throws {
        let refusals: [(ScriptedRelayHTTP.Answer, HostedRelayError)] = [
            (.error(.rateLimited, retryAfter: 7), .server(code: .rateLimited, retryAfter: 7)),
            (.error(.unsupportedVersion), .unsupportedVersion)
        ]
        for (answer, expected) in refusals {
            let harness = try RelayClientHarness()
            let socket = ScriptedRelaySocket(requests: ["getDownload": .silent])
            let (read, overHTTPS, _) = try await waitingRead(harness, socket, over: [answer])
            overHTTPS.fire()

            let result = await finish(read)
            XCTAssertEqual(result?.error as? HostedRelayError, expected)
        }
    }

    /// An HTTPS request that got no answer leaves the read to the socket.
    func testAnHTTPSFailureLeavesTheReadToTheSocket() async throws {
        let harness = try RelayClientHarness()
        let socket = ScriptedRelaySocket(requests: ["getDownload": .held])
        let (read, overHTTPS, _) = try await waitingRead(harness, socket, over: [.failure(URLError(.timedOut))])
        overHTTPS.fire()
        await spin { harness.http.requests("getDownload").count == 1 }

        // The watcher of `finishes` runs long enough for the failure to reach the read.
        let failedEarly = await finishes(read)
        XCTAssertFalse(failedEarly)
        await answerHeld(socket)

        // The scripted socket answers any op with `Ok`, no `Download`: the error says that the answer was the socket's.
        let result = await finish(read)
        XCTAssertEqual(result?.error as? HostedRelayError, .undecodable(status: 200))
    }

    /// The socket drops while the HTTPS request the read asked for is unanswered: the socket request's own fallback
    /// waits for that request, it does not make a second one.
    func testASocketLostAfterTheReadWentOverHTTPSAsksHTTPSOnce() async throws {
        let harness = try RelayClientHarness()
        harness.http.gate("getDownload")
        let socket = ScriptedRelaySocket(requests: ["getDownload": .silent])
        let (read, overHTTPS, connection) = try await waitingRead(harness, socket, over: [.ok(Self.download)])
        overHTTPS.fire()
        await harness.http.waitForGated(1)

        await loseSocket(socket, connection, harness)
        harness.http.release()

        let result = await finish(read)
        XCTAssertNotNil(result?.value)
        XCTAssertEqual(harness.http.requests("getDownload").count, 1)
    }

    /// The relay refuses that one HTTPS request after the socket dropped: the read fails with the refusal.
    func testARefusalOfTheOneHTTPSRequestAfterASocketLossFailsTheRead() async throws {
        let harness = try RelayClientHarness()
        harness.http.gate("getDownload")
        let socket = ScriptedRelaySocket(requests: ["getDownload": .silent])
        let (read, overHTTPS, connection) = try await waitingRead(
            harness, socket, over: [.error(.rateLimited, retryAfter: 7)]
        )
        overHTTPS.fire()
        await harness.http.waitForGated(1)

        await loseSocket(socket, connection, harness)
        harness.http.release()

        let result = await finish(read)
        XCTAssertEqual(result?.error as? HostedRelayError, .server(code: .rateLimited, retryAfter: 7))
        XCTAssertEqual(harness.http.requests("getDownload").count, 1)
    }

    /// The HTTPS request the read asked for failed with no answer of the relay, and the socket drops later: the
    /// socket request's fallback asks HTTPS again, and that answer is the read's.
    func testASocketLostAfterTheHTTPSRequestFailedAsksHTTPSAgain() async throws {
        let harness = try RelayClientHarness()
        let socket = ScriptedRelaySocket(requests: ["getDownload": .silent])
        let (read, overHTTPS, _) = try await waitingRead(
            harness, socket, over: [.failure(URLError(.timedOut)), .ok(Self.download)]
        )
        overHTTPS.fire()
        await spin { harness.http.requests("getDownload").count == 1 }
        let failedEarly = await finishes(read)
        XCTAssertFalse(failedEarly)

        socket.closeFromServer(1006)

        let result = await finish(read)
        XCTAssertNotNil(result?.value)
        XCTAssertEqual(harness.http.requests("getDownload").count, 2)
    }

    // MARK: - Helpers

    /// Drops `socket` under its unanswered request and gives the request's fallback the time to ask HTTPS again.
    private func loseSocket(
        _ socket: ScriptedRelaySocket,
        _ connection: HostedRelayConnection,
        _ harness: RelayClientHarness,
        file: StaticString = #filePath,
        line: UInt = #line
    ) async {
        socket.closeFromServer(1006)
        let lost = await bounded { connection.pendingRequests == 0 }
        XCTAssertTrue(lost, "the socket's request ended with its socket", file: file, line: line)
        let askedAgain = await bounded { harness.http.gatedCount > 1 }
        XCTAssertFalse(askedAgain, "a second HTTPS request for the one read", file: file, line: line)
    }

    private static let firstRetry = HostedRelayClient.unavailableFirstDelay

    /// Releases the one answer `socket` withholds, once it holds it: the frame counts as sent a moment earlier.
    private func answerHeld(_ socket: ScriptedRelaySocket, as code: Relay_V1_ErrorCode? = nil) async {
        await spin { socket.heldAnswers == 1 }
        socket.releaseHeldAnswers(as: code)
    }

    /// The `getDownload` frames written to `socket`.
    private func downloadsAsked(_ socket: ScriptedRelaySocket) -> Int {
        socket.sent.filter { if case .getDownload = $0.request.op { return true } else { return false } }.count
    }

    private static var download: Relay_V1_Response {
        var response = Relay_V1_Response()
        response.download = Relay_V1_Download()
        return response
    }

    /// A `getDownload` whose frame is on `socket` and unanswered; firing the latch asks it over HTTPS too, which
    /// answers `over`.
    private func waitingRead(
        _ harness: RelayClientHarness, _ socket: ScriptedRelaySocket, over answers: [ScriptedRelayHTTP.Answer]
    ) async throws -> (read: Task<Relay_V1_Download, any Error>, overHTTPS: Latch, connection: HostedRelayConnection) {
        harness.http.script("getDownload", answers)
        let session = await liveSession(harness, socket)
        let live = await session.connection
        let connection = try XCTUnwrap(live)
        let overHTTPS = Latch()
        let read = Task { try await session.getDownload(Relay_V1_GetDownload(), overHTTPS: overHTTPS) }
        await spin { self.downloadsAsked(socket) == 1 }
        return (read, overHTTPS, connection)
    }

    /// Whether `task` ends within a bounded number of yields.
    private func finishes<T: Sendable>(_ task: Task<T, any Error>) async -> Bool {
        let done = OSAllocatedUnfairLock(initialState: false)
        let watcher = Task {
            _ = await task.result
            done.withLock { $0 = true }
        }
        let ended = await bounded { done.withLock { $0 } }
        if !ended { watcher.cancel() }
        return ended
    }

    /// A session on `harness` whose socket is `socket`, live and settled: the post-connect account read
    /// answered (its deadline gone) and only the ping's 30 s sleep waiting.
    private func liveSession(_ harness: RelayClientHarness, _ socket: ScriptedRelaySocket) async -> HostedRelaySession {
        harness.sockets.script([.socket(socket)])
        let session = HostedRelaySession(client: harness.client)
        let owner = SessionOwner()
        sessions.append((session, owner))
        await session.attach(owner: ObjectIdentifier(owner), zones: []) { _ in }
        // The ping's sleep and the account read's deadline were both asked for; then only the ping waits.
        await spin { harness.clock.sleeps(of: Self.timeout) >= 2 }
        await harness.clock.waitForSleeps(Self.timeout, count: 1)
        return session
    }

    /// Whether `condition` holds within a bounded number of yields (no wall clock).
    private func bounded(_ condition: () -> Bool) async -> Bool {
        for _ in 0..<Self.yieldBound {
            if condition() { return true }
            await Task.yield()
        }
        return condition()
    }

    /// `task`'s result within a bounded number of yields; a test failure (and the task cancelled) past it.
    private func finish<T: Sendable>(
        _ task: Task<T, any Error>, file: StaticString = #filePath, line: UInt = #line
    ) async -> Outcome<T>? {
        let box = OSAllocatedUnfairLock<Outcome<T>?>(initialState: nil)
        let watcher = Task {
            let result = await task.result
            box.withLock { $0 = Outcome(result) }
        }
        let done = await bounded { box.withLock { $0 } != nil }
        guard done else {
            XCTFail("did not finish without moving the clock", file: file, line: line)
            task.cancel()
            watcher.cancel()
            return nil
        }
        return box.withLock { $0 }
    }

    private static let yieldBound = 50_000

    /// A task's result, as plain fields.
    struct Outcome<T: Sendable>: Sendable {
        let value: T?
        let error: (any Error)?

        init(_ result: Result<T, any Error>) {
            switch result {
            case .success(let value): (self.value, self.error) = (value, nil)
            case .failure(let error): (self.value, self.error) = (nil, error)
            }
        }
    }
}
