import Foundation
import os
import Testing
import WatchtowerCore
@testable import WatchtowerDesktop

/// Serves `https://update-stub.invalid/<key>` from a canned behaviour, in
/// chunks on a timer, so the downloader's delegate, watchdog and
/// cancellation run against a real `URLSession` without a network.
private final class UpdateStubProtocol: URLProtocol, @unchecked Sendable {
    /// Answers `status`, then `body` in `chunks` pieces `interval` apart;
    /// `announceLength` sends a Content-Length; `beforeChunk` runs just
    /// before each piece is handed over.
    struct Answer {
        var status = 200
        var body: Data
        var chunks = 1
        var interval: Duration = .zero
        var announceLength = true
        var beforeChunk: @Sendable () -> Void = {}
    }

    enum Behavior {
        case answer(Answer)
        /// Never answers; `onStart` runs once the transfer has reached the server.
        case silent(onStart: @Sendable () -> Void = {})
    }

    static let host = "update-stub.invalid"
    private static let behaviors = OSAllocatedUnfairLock<[String: Behavior]>(initialState: [:])

    /// A request for a fresh key serving `behavior`; `unregister` drops it.
    static func register(_ behavior: Behavior) -> (URLRequest, unregister: () -> Void) {
        let key = UUID().uuidString
        behaviors.withLock { $0[key] = behavior }
        let url = URL(string: "https://\(host)/\(key)") ?? URL(fileURLWithPath: "/")
        return (URLRequest(url: url), { behaviors.withLock { $0[key] = nil } })
    }

    private let stopped = OSAllocatedUnfairLock(initialState: false)

    override static func canInit(with request: URLRequest) -> Bool { request.url?.host == host }
    override static func canonicalRequest(for request: URLRequest) -> URLRequest { request }

    override func startLoading() {
        guard let url = request.url,
              let behavior = Self.behaviors.withLock({ $0[String(url.path.dropFirst())] }) else {
            client?.urlProtocol(self, didFailWithError: URLError(.fileDoesNotExist))
            return
        }
        let answer: Answer
        switch behavior {
        case .silent(let onStart):
            onStart()
            return
        case .answer(let canned):
            answer = canned
        }
        let (body, chunks, interval) = (answer.body, answer.chunks, answer.interval)
        let beforeChunk = answer.beforeChunk
        let headers = answer.announceLength ? ["Content-Length": "\(body.count)"] : [:]
        guard let response = HTTPURLResponse(
            url: url, statusCode: answer.status, httpVersion: "HTTP/1.1", headerFields: headers
        ) else {
            client?.urlProtocol(self, didFailWithError: URLError(.badServerResponse))
            return
        }
        client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
        let size = max(1, (body.count + chunks - 1) / chunks)
        let pieces = stride(from: 0, to: body.count, by: size).map { body.subdata(in: $0..<min($0 + size, body.count)) }
        let step = Double(interval.components.attoseconds) / 1e18 + Double(interval.components.seconds)
        DispatchQueue.global().async { [self] in
            send(pieces, from: 0, interval: step, beforeChunk: beforeChunk)
        }
    }

    // A real response delivers its chunks in order. Schedule the next one
    // only after delivery so a busy executor cannot reorder the callbacks.
    private func send(_ pieces: [Data], from index: Int, interval: Double, beforeChunk: @escaping @Sendable () -> Void) {
        guard !stopped.withLock({ $0 }) else { return }
        if index < pieces.count {
            beforeChunk()
            client?.urlProtocol(self, didLoad: pieces[index])
        }
        let next = index + 1
        if next < pieces.count {
            DispatchQueue.global().asyncAfter(deadline: .now() + interval) { [self] in
                send(pieces, from: next, interval: interval, beforeChunk: beforeChunk)
            }
        } else {
            client?.urlProtocolDidFinishLoading(self)
        }
    }

    override func stopLoading() {
        stopped.withLock { $0 = true }
    }
}

/// The trickle test's clock: it moves only when the stub serves a piece and
/// counts its reads, so the stub can hold a piece until the watchdog has looked.
private struct FakeClock {
    var now: SuspendingClock.Instant
    var pieces = 0
    var reads = 0
    var waiter: (semaphore: DispatchSemaphore, reads: Int)?

    mutating func read() -> SuspendingClock.Instant {
        reads += 1
        if let waiter, reads >= waiter.reads {
            waiter.semaphore.signal()
            self.waiter = nil
        }
        return now
    }
}

@MainActor
private final class Reports {
    var items: [UpdateDownloadProgress] = []
}

@Suite("UpdateDownloader", .timeLimit(.minutes(1)))
@MainActor
struct UpdateDownloaderTests {
    private let body = Data((0..<4_000).map { UInt8($0 % 251) })

    /// The real configuration (its backstop well past every test's stall
    /// limit) on the stub protocol.
    private func configuration() -> URLSessionConfiguration {
        let configuration = UpdateDownloader.configuration(stallLimit: .seconds(30))
        configuration.protocolClasses = [UpdateStubProtocol.self]
        return configuration
    }

    private func destination() -> (URL, cleanup: () -> Void) {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("update-downloader-\(UUID().uuidString)", isDirectory: true)
        try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        return (dir.appendingPathComponent("update.zip"), { try? FileManager.default.removeItem(at: dir) })
    }

    @Test("a transfer that gets no bytes is cancelled by the watchdog and throws Stalled")
    func silentTransferStalls() async throws {
        let (request, unregister) = UpdateStubProtocol.register(.silent())
        defer { unregister() }
        let (file, cleanup) = destination()
        defer { cleanup() }
        // Only the watchdog throws Stalled (the session's own timeout is a URLError), so no clock is needed: one
        // would also count the wait for a main actor shared with the whole run.
        await #expect(throws: UpdateDownloader.Stalled.self) {
            try await UpdateDownloader.download(
                request, to: file, configuration: configuration(),
                stallLimit: .milliseconds(300), watchdogTick: .milliseconds(50)
            ) { _ in }
        }
    }

    @Test("a slow transfer that keeps delivering bytes is never cancelled")
    func tricklingTransferCompletes() async throws {
        // The stall is measured on a clock that moves 15 ms per piece served
        // and stands still in between, so a runner that freezes the process
        // for seconds cannot fake a silence: forty pieces are 0.6 s of
        // transfer under a 0.5 s stall limit, and only the bytes keep it alive.
        // A false stall would need the delegate 34 pieces behind the stub. The
        // last piece waits for three more clock reads (no piece is recorded
        // meanwhile, so they are the watchdog's): the watchdog must look past
        // the first 0.5 s, which a deadline on the whole transfer would fail.
        let clock = OSAllocatedUnfairLock(initialState: FakeClock(now: .now))
        let tick: @Sendable () -> Void = {
            let hold: DispatchSemaphore? = clock.withLock { fake in
                fake.now = fake.now.advanced(by: .milliseconds(15))
                fake.pieces += 1
                guard fake.pieces == 40 else { return nil }
                fake.waiter = (DispatchSemaphore(value: 0), fake.reads + 3)
                return fake.waiter?.semaphore
            }
            hold?.wait()
        }
        let (request, unregister) = UpdateStubProtocol.register(
            .answer(.init(body: body, chunks: 40, interval: .milliseconds(10), beforeChunk: tick))
        )
        defer { unregister() }
        let (file, cleanup) = destination()
        defer { cleanup() }
        let final = try await UpdateDownloader.download(
            request, to: file, configuration: configuration(),
            stallLimit: .milliseconds(500), watchdogTick: .milliseconds(10),
            now: { clock.withLock { $0.read() } },
            onProgress: { _ in }
        )
        #expect(try Data(contentsOf: file) == body)
        #expect(final.received == Int64(body.count))
    }

    @Test("a non-2xx answer throws Refused and leaves nothing at the destination")
    func refusedRemovesTheDestination() async throws {
        let (request, unregister) = UpdateStubProtocol.register(
            .answer(.init(status: 404, body: Data("Not Found".utf8)))
        )
        defer { unregister() }
        let (file, cleanup) = destination()
        defer { cleanup() }
        do {
            try await UpdateDownloader.download(request, to: file, configuration: configuration()) { _ in }
            Issue.record("expected Refused")
        } catch let refused as UpdateDownloader.Refused {
            #expect(refused.status == 404)
        }
        #expect(!FileManager.default.fileExists(atPath: file.path))
    }

    @Test("success replaces an existing file, reports progress and returns the final counts")
    func successReplacesTheFileAndReportsProgress() async throws {
        let (request, unregister) = UpdateStubProtocol.register(
            .answer(.init(body: body, chunks: 4, interval: .milliseconds(20)))
        )
        defer { unregister() }
        let (file, cleanup) = destination()
        defer { cleanup() }
        try Data("stale".utf8).write(to: file)
        let reports = Reports()
        let final = try await UpdateDownloader.download(request, to: file, configuration: configuration()) {
            reports.items.append($0)
        }
        #expect(try Data(contentsOf: file) == body)
        #expect(final.received == Int64(body.count))
        #expect(final.expected == Int64(body.count))
        // The reports hop to the main actor; give them a bounded moment.
        for _ in 0..<200 where reports.items.last?.received != Int64(body.count) {
            try await Task.sleep(for: .milliseconds(10))
        }
        #expect(reports.items.first.map { $0.received > 0 } == true)
        #expect(reports.items.last?.received == Int64(body.count), "the last byte always publishes")
    }

    @Test("an unknown size still downloads, with expected <= 0")
    func unknownSizeDownloads() async throws {
        let (request, unregister) = UpdateStubProtocol.register(
            .answer(.init(body: body, chunks: 2, interval: .milliseconds(10), announceLength: false))
        )
        defer { unregister() }
        let (file, cleanup) = destination()
        defer { cleanup() }
        let final = try await UpdateDownloader.download(request, to: file, configuration: configuration()) { _ in }
        #expect(try Data(contentsOf: file) == body)
        #expect(final.expected <= 0)
    }

    @Test("an already-cancelled caller returns at once")
    func alreadyCancelledCallerReturns() async throws {
        let (request, unregister) = UpdateStubProtocol.register(.silent())
        defer { unregister() }
        let (file, cleanup) = destination()
        defer { cleanup() }
        let config = configuration()
        let task = Task {
            withUnsafeCurrentTask { $0?.cancel() }
            try await UpdateDownloader.download(request, to: file, configuration: config) { _ in }
        }
        let result = await task.result
        #expect(throws: CancellationError.self) { try result.get() }
    }

    @Test("cancelling the caller mid-transfer cancels the transfer, never a stall")
    func cancelMidTransferReturns() async throws {
        let (reached, reachedServer) = AsyncStream<Void>.makeStream()
        let (request, unregister) = UpdateStubProtocol.register(.silent { reachedServer.yield() })
        defer { unregister() }
        let (file, cleanup) = destination()
        defer { cleanup() }
        let config = configuration()
        let task = Task {
            try await UpdateDownloader.download(request, to: file, configuration: config) { _ in }
        }
        var arrivals = reached.makeAsyncIterator()
        _ = await arrivals.next()
        task.cancel()
        let result = await task.result
        // The transfer's own cancellation: the watchdog throws Stalled, the session's timeout is `.timedOut`.
        let error = #expect(throws: URLError.self) { try result.get() }
        #expect(error?.code == .cancelled)
    }
}
