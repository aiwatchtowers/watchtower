import Foundation
import XCTest
@testable import WatchtowerCore

/// The CLI side of a connect run's browser: argv, environment, answers.
final class ConnectBrowserCLITests: XCTestCase {
    private func result(_ json: String, exitCode: Int32 = 0) -> CLICapturedResult {
        CLICapturedResult(stdout: Data(json.utf8), exitCode: exitCode)
    }

    func testTheRunAndItsTokenGoByTheEnvironmentOnly() {
        XCTAssertEqual(ConnectBrowserCLI.grantArgs(service: "slack"), ["browser", "connect-grant", "--service", "slack"])
        XCTAssertEqual(ConnectBrowserCLI.hostsArgs(service: "slack"), ["browser", "connect-hosts", "--service", "slack"])
        XCTAssertEqual(ConnectBrowserCLI.grantEnvironment(run: 41, token: "run-token"),
                       ["WATCHTOWER_CONNECT_BROWSER": "41", "WATCHTOWER_CONNECT_TOKEN": "run-token"])
        XCTAssertEqual(ConnectBrowserCLI.seconds(ConnectBrowserCLI.hostsBudget), 5)
        XCTAssertEqual(ConnectBrowserCLI.seconds(ConnectBrowserCLI.grantBudget), 120)
    }

    func testStartInfo() throws {
        XCTAssertEqual(try ConnectBrowserCLI.startInfo(result(#"{"hosts":["api.slack.com"],"chrome":true}"#)),
                       ConnectStartInfo(hosts: ["api.slack.com"], chrome: true))
        XCTAssertEqual(try ConnectBrowserCLI.startInfo(result(#"{"hosts":null,"chrome":false}"#)),
                       ConnectStartInfo(hosts: [], chrome: false), "a nil Go slice")
        XCTAssertThrowsError(try ConnectBrowserCLI.startInfo(result("", exitCode: 1))) {
            XCTAssertEqual($0 as? ConnectBrowserCLI.Refused, ConnectBrowserCLI.Refused(exitCode: 1))
        }
        XCTAssertThrowsError(try ConnectBrowserCLI.startInfo(result("no JSON")))
    }

    func testGrantOutcome() throws {
        XCTAssertFalse(try ConnectBrowserCLI.grantOutcome(result(#"{"granted":true,"chrome_failed":false}"#)).chromeFailed)
        XCTAssertTrue(try ConnectBrowserCLI.grantOutcome(result(#"{"granted":true,"chrome_failed":true}"#)).chromeFailed)
        XCTAssertThrowsError(try ConnectBrowserCLI.grantOutcome(result(#"{"granted":false,"chrome_failed":false}"#)))
        for code: Int32 in [1, 2, 3] {
            // The answer of a failed command is not read.
            XCTAssertThrowsError(try ConnectBrowserCLI.grantOutcome(
                result(#"{"granted":true,"chrome_failed":false}"#, exitCode: code)), "\(code)")
        }
    }
}
