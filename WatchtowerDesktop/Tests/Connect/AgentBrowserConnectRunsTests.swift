import Foundation
import WatchtowerCore
import XCTest
@testable import WatchtowerDesktop

/// Connect runs over a real browser host (no window, no page) and a recorded CLI.
@MainActor
final class AgentBrowserConnectRunsTests: XCTestCase {
    /// The commands the adapter ran, and what the CLI says.
    private final class Recorder: @unchecked Sendable {
        struct Call: Equatable {
            let args: [String]
            let environment: [String: String]
            let timeout: TimeInterval
        }

        private let lock = NSLock()
        private var recorded: [Call] = []
        private let answer: CLICapturedResult
        var calls: [Call] { lock.withLock { recorded } }

        init(_ json: String, exitCode: Int32 = 0) {
            answer = CLICapturedResult(stdout: Data(json.utf8), exitCode: exitCode)
        }

        func run(_ args: [String], _ environment: [String: String], _ timeout: TimeInterval) -> CLICapturedResult {
            lock.withLock { recorded.append(Call(args: args, environment: environment, timeout: timeout)) }
            return answer
        }
    }

    private func adapter(_ host: BrowserHost?, _ cli: Recorder = Recorder("{}")) -> AgentBrowserConnectRuns {
        AgentBrowserConnectRuns(host: { host }, capture: { cli.run($0, $1, $2) })
    }

    /// The host has one place for ended browsers: each end reaches its own run, once.
    func testEachEndReachesItsOwnRun() throws {
        let workspace = try BrowserWorkspace()
        let host = workspace.host()
        let runs = adapter(host)
        var ended: [Int64] = []
        for run: Int64 in [1, 2, 3] {
            runs.onEnded(run: run) { ended.append(run) }
            runs.register(run: run, token: "token-\(run)", agent: "Claude")
        }
        host.onConnectRunEnded?(2)
        XCTAssertEqual(ended, [2])
        host.onConnectRunEnded?(2)
        host.onConnectRunEnded?(9)
        XCTAssertEqual(ended, [2], "said once, and an unknown run reaches nobody")

        runs.end(run: 1)
        host.onConnectRunEnded?(1)
        XCTAssertEqual(ended, [2], "our own end is not reported back")
        host.onConnectRunEnded?(3)
        XCTAssertEqual(ended, [2, 3])
    }

    /// Each call changes the state of the run in the host itself.
    func testCallsReachTheHost() throws {
        let host = try BrowserWorkspace().host()
        let runs = adapter(host)
        XCTAssertFalse(host.connectRuns.isLive(1))
        runs.register(run: 1, token: "token-1", agent: "Claude")
        XCTAssertTrue(host.connectRuns.standing(of: 1, token: "token-1"), "live, with its own token")
        XCTAssertEqual(host.connectRuns.agent(of: 1), "Claude")
        XCTAssertFalse(host.connectRuns.isSealed(1))
        runs.seal(run: 1)
        XCTAssertTrue(host.connectRuns.isSealed(1))
        runs.unseal(run: 1)
        XCTAssertTrue(host.connectRuns.isLive(1))
        XCTAssertFalse(host.connectRuns.isSealed(1))
        runs.retire(run: 1)
        XCTAssertFalse(host.connectRuns.isLive(1))
    }

    /// The end reaches the host, and nobody hears of that run again.
    func testEndReachesTheHostAndDropsTheHandler() throws {
        let host = try BrowserWorkspace().host()
        let runs = adapter(host)
        var ended = 0
        runs.onEnded(run: 1) { ended += 1 }
        runs.register(run: 1, token: "token-1", agent: "Claude")
        XCTAssertTrue(host.connectRuns.isLive(1))
        runs.end(run: 1)
        XCTAssertFalse(host.connectRuns.isLive(1))
        host.onConnectRunEnded?(1)
        XCTAssertEqual(ended, 0)
    }

    /// The browser socket is not served: nothing to register, and the calls do nothing.
    func testNoHostIsHarmless() {
        let runs = adapter(nil)
        runs.onEnded(run: 1) { XCTFail("nobody can end it") }
        runs.register(run: 1, token: "token", agent: "Claude")
        runs.seal(run: 1)
        runs.unseal(run: 1)
        runs.retire(run: 1)
        runs.end(run: 1)
    }

    func testGrantHandsTheTokenByTheEnvironment() async throws {
        let cli = Recorder(#"{"granted":true,"chrome_failed":true}"#)
        let outcome = try await adapter(nil, cli).grant(run: 41, token: "run-token", service: "slack")
        XCTAssertTrue(outcome.chromeFailed)
        XCTAssertEqual(cli.calls, [.init(
            args: ["browser", "connect-grant", "--service", "slack"],
            environment: ["WATCHTOWER_CONNECT_BROWSER": "41", "WATCHTOWER_CONNECT_TOKEN": "run-token"], timeout: 120)])
    }

    func testRefusedGrantThrows() async {
        let runs = adapter(nil, Recorder("", exitCode: 3))
        do {
            _ = try await runs.grant(run: 41, token: "run-token", service: "slack")
            XCTFail("a refused grant is no browser")
        } catch {
            XCTAssertEqual((error as? ConnectBrowserCLI.Refused)?.exitCode, 3)
        }
    }

    func testHostsAskedWithoutTheRun() async throws {
        let cli = Recorder(#"{"hosts":["api.slack.com"],"chrome":false}"#)
        let info = try await adapter(nil, cli).hosts(service: "slack")
        XCTAssertEqual(info, ConnectStartInfo(hosts: ["api.slack.com"], chrome: false))
        XCTAssertEqual(cli.calls, [.init(args: ["browser", "connect-hosts", "--service", "slack"], environment: [:],
                                         timeout: 5)])
    }
}
