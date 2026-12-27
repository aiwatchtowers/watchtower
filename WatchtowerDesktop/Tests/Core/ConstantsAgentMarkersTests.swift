import XCTest
@testable import WatchtowerCore

/// The app's resolved environment drops every marker of an AI agent's shell
/// (Go `agentEnvMarkers`, cmd/actions.go): launched from Claude Code, Codex
/// or a workbench terminal, the app's own `watchtower actions approve` would
/// otherwise be refused as if an agent ran it (AGENT-07).
final class ConstantsAgentMarkersTests: XCTestCase {
    func testEveryAgentMarkerIsDropped() {
        let env = [
            "PATH": "/usr/bin", "HOME": "/Users/example",
            "CLAUDECODE": "1", "CODEX_THREAD_ID": "t-1", "CODEX_SANDBOX": "seatbelt",
            "COPILOT_CLI": "1", "OPENCODE_SESSION_ID": "ses_x",
            "WATCHTOWER_TERMINAL_SESSION_ID": "42", "WATCHTOWER_AUTOMATION_RUN_ID": "7"
        ]
        XCTAssertEqual(Constants.withoutAgentMarkers(env), ["PATH": "/usr/bin", "HOME": "/Users/example"])
    }

    /// Children start in another folder than the app, and an empty variable is
    /// an unset one to Go.
    func testAChildGetsTheAppsConfigFile() {
        let name = Constants.configPathEnv
        XCTAssertEqual(Constants.configFileNamed(in: [name: "other.yaml"], folder: "/data"), "/data/other.yaml")
        XCTAssertEqual(Constants.configFileNamed(in: [name: "/x/other.yaml"], folder: "/data"), "/x/other.yaml")
        XCTAssertNil(Constants.configFileNamed(in: [name: ""]))
        XCTAssertNil(Constants.configFileNamed(in: [:]))
        XCTAssertEqual(Constants.appEnvironment([name: "other.yaml"])[name],
                       FileManager.default.currentDirectoryPath + "/other.yaml")
        XCTAssertNil(Constants.appEnvironment([name: ""])[name])
    }

    func testMarkersMatchTheGoListAndTheTerminalVariable() {
        XCTAssertEqual(
            Constants.agentEnvMarkers,
            [
                "CLAUDECODE", "CODEX_THREAD_ID", "CODEX_SANDBOX", "COPILOT_CLI", "OPENCODE_SESSION_ID",
                "WATCHTOWER_TERMINAL_SESSION_ID", "WATCHTOWER_AUTOMATION_RUN_ID"
            ]
        )
        XCTAssertTrue(Constants.agentEnvMarkers.contains(TerminalLaunch.sessionRowEnv))
    }
}
