import os
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// The Mac's load over its real tower client (mac load spec §5, "Failures"):
/// what it asks, and what an absent, silent or other daemon leads to.
@MainActor
final class MacLoadConnectionTests: XCTestCase {
    /// A daemon at the other end of the transport.
    private final class Tower: TowerTransport {
        enum Kind {
            case answers, silent, otherVersion
        }

        private let kind: Kind
        private struct Seen {
            var requests: [Request] = []
            var waiters: [(count: Int, wake: CheckedContinuation<Void, Never>)] = []
        }

        private let seen = OSAllocatedUnfairLock(uncheckedState: Seen())

        init(_ kind: Kind) { self.kind = kind }

        var requests: [Request] { seen.withLock { $0.requests } }
        var commands: [String] { requests.map(\.command) }

        /// Returns once the daemon was asked `count` times.
        func asked(_ count: Int) async {
            await withCheckedContinuation { wake in
                let isThere = seen.withLockUnchecked { seen in
                    if seen.requests.count >= count { return true }
                    seen.waiters.append((count, wake))
                    return false
                }
                if isThere { wake.resume() }
            }
        }

        func call(_ request: Request) async throws -> Response {
            let woken = seen.withLockUnchecked { seen in
                seen.requests.append(request)
                let woken = seen.waiters.filter { $0.count <= seen.requests.count }
                seen.waiters.removeAll { $0.count <= seen.requests.count }
                return woken
            }
            woken.forEach { $0.wake.resume() }
            if kind == .silent { try await Task.sleep(for: .seconds(3_600)) } // until it is cancelled
            switch request.command {
            case "tower.hello":
                let version = kind == .otherVersion ? "another" : InterfaceVersion.current
                return try ok(request, HelloResponse(interfaceVersion: version, build: "test", syncPaused: false, noSync: false))
            case "mac_load.get":
                return try ok(request, MacLoadState(enabled: true, at: "2026-12-27T10:00:00Z", cpuPercent: 34))
            case "mac_load.history":
                return try ok(request, MacLoadHistory(
                    enabled: true, start: "2026-12-20T10:00:00Z", end: "2026-12-27T10:00:00Z", stepSeconds: 3_360,
                    points: [MacLoadPoint(at: "2026-12-27T09:00:00Z", cpuPercent: 30)]))
            default:
                return Response(id: request.id, status: .refused)
            }
        }

        func watch(_ request: Request) -> AsyncThrowingStream<ChangedEvent, Error> {
            AsyncThrowingStream { $0.finish(throwing: TowerTransportError.down) }
        }

        private func ok(_ request: Request, _ value: some Encodable) throws -> Response {
            Response(id: request.id, status: .ok, result: try RawJSON(data: JSONEncoder().encode(value)))
        }
    }

    private let clock = TowerTestClock()

    /// Returns when `condition` holds, looked at now and after each change of
    /// the model it reads. The client and the stub work off the main actor,
    /// so no number of turns here bounds them: this waits for the change
    /// itself, however loaded the machine is. A test therefore waits for any
    /// end of a read and asserts which one it was, so a wrong answer fails.
    /// It is used only for a state every end of a read reaches (an answer,
    /// a refusal, or the model's answer limit on the test clock), never for
    /// one a failed read leaves as it was. There is no timer on it: tests
    /// here do not wait on real time.
    private func changes(until condition: () -> Bool) async {
        while !condition() {
            await withCheckedContinuation { continuation in
                withObservationTracking {
                    _ = condition()
                } onChange: {
                    // Before the change; this actor goes on after it.
                    continuation.resume()
                }
            }
        }
    }

    func testItAsksForTheNumbersAndThePickedPeriod() async throws {
        let tower = Tower(.answers)
        let model = MacLoadModel.over(tower, clock: clock)
        model.period = .week
        model.appear(.tab)
        defer { model.disappear(.tab) }
        await changes { model.live != .waiting }
        XCTAssertEqual(model.live.trayState?.cpuPercent, 34)
        guard model.live.trayState != nil else { return } // no charts are read then
        await changes { model.charts != .waiting || model.historyFailed }
        if case .data(let data) = model.charts {
            XCTAssertEqual(data.period, .week)
        } else {
            XCTFail("no charts of the week")
        }
        await tower.asked(4) // the hour, for the tiles: asked for, whatever comes of it
        XCTAssertEqual(tower.commands, ["tower.hello", "mac_load.get", "mac_load.history", "mac_load.history"])
        // The two are on their way together, in either order.
        let asked = tower.requests.suffix(2).map(\.params)
        for period in ["week", "hour"] {
            XCTAssertTrue(asked.contains(try RawJSON(data: Data(#"{"period":"\#(period)"}"#.utf8))), period)
        }
    }

    /// The bar's own request, and nothing else.
    func testTheBarAsksForTheNumbersOnly() async {
        let tower = Tower(.answers)
        let model = MacLoadModel.over(tower, clock: clock)
        model.appear(.bar)
        await changes { model.live != .waiting }
        XCTAssertEqual(model.barLine?.cpu.text, "34%")
        await clock.waitForSleeper(at: .seconds(5)) // the bar's own pace
        model.disappear(.bar)
        XCTAssertEqual(tower.commands, ["tower.hello", "mac_load.get"])
    }

    /// The daemon is stopped, or it accepts and never answers.
    func testAnAbsentAndASilentSocketAreNoAnswer() async {
        let absent = SocketTransport(workspace: NSTemporaryDirectory() + "macload-none-\(UUID().uuidString)")
        for (name, transport) in [("absent", absent), ("silent", Tower(.silent))] as [(String, any TowerTransport)] {
            let clock = TowerTestClock()
            let model = MacLoadModel.over(transport, clock: clock)
            model.appear(.tab)
            await clock.waitForSleeper(at: MacLoadModel.answerLimit)
            XCTAssertEqual(model.live, .waiting, name)
            clock.advance(by: MacLoadModel.answerLimit)
            await changes { model.live != .waiting }
            XCTAssertEqual(model.live, .noAnswer, name)
            XCTAssertEqual(model.charts, .waiting, name)
            model.disappear(.tab)
        }
    }

    /// A read made every 2 s must not restart the daemon: another version is
    /// no answer at once, after one hello.
    func testAnotherVersionIsNoAnswerAndAsksForNoRestart() async {
        let tower = Tower(.otherVersion)
        let model = MacLoadModel.over(tower, clock: clock)
        model.appear(.tab)
        defer { model.disappear(.tab) }
        await changes { model.live != .waiting }
        XCTAssertEqual(model.live, .noAnswer)
        XCTAssertEqual(tower.commands, ["tower.hello"])
    }
}
