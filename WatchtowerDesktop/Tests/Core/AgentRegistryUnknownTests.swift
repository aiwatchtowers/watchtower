import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// Spec P1: an id no session row has is "unknown agent <id>", never
/// launched and never Claude Code.
final class AgentRegistryUnknownTests: XCTestCase {
    private let unknown = AgentKind(registryID: "gemini")

    func testAnUnknownIdIsNoAgentKind() {
        XCTAssertNil(AgentKind(rawValue: "gemini"))
        XCTAssertNil(AgentKind(rawValue: "ollama"), "a row without a session is no agent kind")
        XCTAssertFalse(unknown.isKnown)
        XCTAssertFalse(AgentKind.allCases.contains(unknown))
    }

    func testItIsLabelledUnknownAgent() {
        XCTAssertEqual(unknown.displayName, "unknown agent gemini")
        XCTAssertEqual(unknown.session.notFoundMessage, "unknown agent gemini")
        XCTAssertNotEqual(unknown.displayName, AgentKind.claude.displayName)
    }

    func testItIsNeverLaunched() {
        let session = unknown.session
        for start in [
            AgentStart(sessionID: "0e5c5d2a-1b3c-4d5e-8f90-a1b2c3d4e5f6", prompt: "hi", resume: false, launchArgs: nil),
            AgentStart(sessionID: "0e5c5d2a-1b3c-4d5e-8f90-a1b2c3d4e5f6", prompt: nil, resume: true, launchArgs: nil),
            AgentStart(sessionID: nil, prompt: nil, resume: false,
                       launchArgs: AgentLaunchArgs(binary: "/usr/bin/true", pathPrepend: "", args: []))
        ] {
            let command = session.launchCommand(start)
            XCTAssertFalse(command.runs)
            XCTAssertEqual(command.command, "exit 127")
            XCTAssertFalse(command.command.contains("claude"))
        }
        XCTAssertEqual(session.caps, .none)
        XCTAssertEqual(session.wireAgent, "")
        XCTAssertEqual(session.inputProfile, .unidentified)
        XCTAssertFalse(session.reportsTerminalPermissionPrompt)
        XCTAssertNil(session.transcriptHome(environment: ["CODEX_HOME": "/x"]))
    }

    func testTheMakeOfAnUnknownAgentRunsNothing() {
        let launch = TerminalLaunch.make(shell: "/bin/zsh", folder: "/tmp/acme",
                                         mode: .newAgent(unknown, sessionID: nil, prompt: nil))
        XCTAssertFalse(launch.args.joined(separator: " ").contains("claude"))
    }

    func testTheRefusalListsTheRegistrysKinds() {
        XCTAssertEqual(
            AgentKind.unsupportedRefusal("gemini"),
            "agent kind \"gemini\" is not supported by this version (claude, codex, opencode, agy or copilot)"
        )
        XCTAssertEqual(AgentKind.sqlKinds, "('claude','codex','opencode','agy','copilot')")
    }
}
