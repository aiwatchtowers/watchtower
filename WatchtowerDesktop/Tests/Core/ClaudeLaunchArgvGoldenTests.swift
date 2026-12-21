import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// Claude Code's start, built from the registry recipe, is byte-equal to the
/// commands the hand-written adapter made (Go's
/// `TestSessionAgent_LaunchCommand`), from the shared registry and from the
/// bundled row alone.
final class ClaudeLaunchArgvGoldenTests: XCTestCase {
    private let id = "0e5c5d2a-1b3c-4d5e-8f90-a1b2c3d4e5f6"

    private var agents: [any SessionAgent] {
        [AgentKind.claude.session,
         DataSessionAgent(kind: .claude, row: AgentRegistry.bundled.rows.first { $0.id == "claude" })]
    }

    func testNewSession() {
        for agent in agents {
            XCTAssertEqual(agent.launchCommand(AgentStart(sessionID: id, prompt: nil, resume: false, launchArgs: nil)),
                           AgentLaunchCommand(command: "exec claude --session-id \(id)", runs: true))
        }
    }

    func testNewSessionWithAPrompt() {
        for agent in agents {
            XCTAssertEqual(
                agent.launchCommand(AgentStart(sessionID: id, prompt: "-fix it", resume: false, launchArgs: nil)),
                AgentLaunchCommand(
                    command: "exec /bin/sh -c 'exec env -u WATCHTOWER_FIRST_PROMPT claude --session-id \(id) "
                        + "\"$WATCHTOWER_FIRST_PROMPT\"'",
                    prompt: " -fix it", runs: true
                )
            )
        }
    }

    func testResume() {
        for agent in agents {
            XCTAssertEqual(agent.launchCommand(AgentStart(sessionID: id, prompt: nil, resume: true, launchArgs: nil)),
                           AgentLaunchCommand(command: "exec claude --resume \(id)", runs: true))
            XCTAssertEqual(agent.launchCommand(AgentStart(sessionID: id, prompt: "ignored", resume: true, launchArgs: nil)),
                           AgentLaunchCommand(command: "exec claude --resume \(id)", runs: true))
        }
    }

    /// A recipe word with a shell character is single-quoted; a plain one is not.
    func testShellWord() {
        XCTAssertEqual(DataSessionAgent.shellWord("--session-id"), "--session-id")
        XCTAssertEqual(DataSessionAgent.shellWord("/opt/my agent"), "'/opt/my agent'")
        XCTAssertEqual(DataSessionAgent.shellWord("a'b"), #"'a'\''b'"#)
        XCTAssertEqual(DataSessionAgent.shellWord(""), "''")
    }
}
