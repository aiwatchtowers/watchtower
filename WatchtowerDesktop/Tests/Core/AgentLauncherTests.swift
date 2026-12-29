import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// The start command of an agent with a session flag that mints its own id.
/// Go twin: `TestLaunchRecipe_EmptyOptionalPairDropped` (internal/sessionagent).
final class AgentLauncherTests: XCTestCase {
    private let id = "00000000-0000-4000-8000-000000000033"
    private let args = AgentLaunchArgs(
        binary: "/opt/example/agy", pathPrepend: "", args: ["--mode", "accept-edits"], sessionFlag: "-r", promptFlag: "-i"
    )

    private func script(_ id: String?, prompt: String? = nil, resume: Bool = false) throws -> String {
        let command = AgentKind.agy.session.launchCommand(AgentStart(sessionID: id, prompt: prompt, resume: resume, launchArgs: args))
        XCTAssertTrue(command.runs)
        return try XCTUnwrap(command.environment.first)
    }

    /// Without an id there is no `-r ''`: agy would read the empty value as a conversation.
    func testEmptyOptionalPairDropped() throws {
        for id in [nil, ""] as [String?] {
            XCTAssertTrue(try script(id).hasSuffix(" '/opt/example/agy' '--mode' 'accept-edits'"))
            let prompted = try script(id, prompt: "-fix it")
            let env = TerminalLaunch.firstPromptEnv
            XCTAssertTrue(
                prompted.hasSuffix(" '/opt/example/agy' '--mode' 'accept-edits' '-i' \"${\(env):+$\(env) }\""), prompted
            )
        }
        XCTAssertTrue(try script(id, resume: true).hasSuffix(" 'accept-edits' '-r' '\(id)'"))
    }
}
