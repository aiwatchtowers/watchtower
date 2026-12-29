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
        private let seen = OSAllocatedUnfairLock<[Request]>(initialState: [])

        init(_ kind: Kind) { self.kind = kind }

        var requests: [Request] { seen.withLock { $0 } }
        var commands: [String] { requests.map(\.command) }

        func call(_ request: Request) async throws -> Response {
            seen.withLock { $0.append(request) }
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

    /// The client and the stub answer off the main actor, on the shared
    /// thread pool, so each turn goes through that pool and back. A condition
    /// that never comes fails after a number of turns, not after a time.
    private func settle(_ message: String, line: UInt = #line, _ condition: () -> Bool) async {
        for _ in 0..<20_000 {
            if condition() { return }
            await Task.detached { await Task.yield() }.value
        }
        XCTFail("never: \(message)", line: line)
    }

    func testItAsksForTheNumbersAndThePickedPeriod() async throws {
        let tower = Tower(.answers)
        let model = MacLoadModel.over(tower, clock: clock)
        model.period = .week
        model.appear(.tab)
        defer { model.disappear(.tab) }
        await settle("the week's charts") {
            if case .data(let data) = model.charts { data.period == .week } else { false }
        }
        await settle("the hour for the tiles") { model.lastHour != nil }
        XCTAssertEqual(model.live.trayState?.cpuPercent, 34)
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
        await settle("the numbers") { model.barLine?.cpu.text == "34%" }
        await settle("the bar's own pace") { clock.hasSleeper(at: .seconds(5)) }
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
            await settle("\(name): the read waits") { clock.hasSleeper(at: MacLoadModel.answerLimit) }
            XCTAssertEqual(model.live, .waiting, name)
            clock.advance(by: MacLoadModel.answerLimit)
            await settle("\(name): no answer") { model.live == .noAnswer }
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
        await settle("no answer") { model.live == .noAnswer }
        XCTAssertEqual(tower.commands, ["tower.hello"])
    }
}
