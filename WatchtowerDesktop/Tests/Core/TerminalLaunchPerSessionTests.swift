import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// The launch of an agent started per session (`AgentRow.perSessionLaunch`),
/// byte for byte as Go's `LaunchCommand` (internal/harness/copilot/launch.go)
/// writes it, and run with a stand-in binary: the real one never starts here.
final class TerminalLaunchPerSessionTests: XCTestCase {
    private let id = "00000000-0000-4000-8000-000000000031"
    private let agent = AgentKind(registryID: "copilot")
    private let unset = "exec env -u WATCHTOWER_FIRST_PROMPT -u WATCHTOWER_CODEX_COMMAND "
        + "WATCHTOWER_FOREIGN_HOOK_ROW=\"$WATCHTOWER_TERMINAL_SESSION_ID\" "

    private func args(_ binary: String = "/opt/ac'me/bin/copilot", pathPrepend: String = "", env: [String] = []) -> AgentLaunchArgs {
        AgentLaunchArgs(binary: binary, pathPrepend: pathPrepend, args: ["--allow-tool", "shell(git:*)"], env: env)
    }

    private func script(_ mode: TerminalLaunch.Mode, _ args: AgentLaunchArgs) -> String? {
        let launch = TerminalLaunch.make(shell: "/bin/zsh", folder: "/tmp/acme", mode: mode, rowID: 9, launchArgs: args)
        XCTAssertEqual(launch.args.last, #"exec /bin/sh -c 'eval "$WATCHTOWER_CODEX_COMMAND"'"#)
        let prefix = "WATCHTOWER_CODEX_COMMAND="
        return launch.environment.first { $0.hasPrefix(prefix) }.map { String($0.dropFirst(prefix.count)) }
    }

    /// Only the agent the CLI launches under an id the app chose goes this way.
    func testOnlyPerSessionAgentsTakeThisPath() {
        XCTAssertEqual(AgentKind.allCases.filter { $0.row?.perSessionLaunch == true }, [agent])
    }

    func testTheScriptIsGosByteForByte() {
        XCTAssertEqual(script(.newAgent(agent, sessionID: id, prompt: nil), args()),
                       unset + #"'/opt/ac'\''me/bin/copilot' '--session-id' '\#(id)' '--allow-tool' 'shell(git:*)'"#)
        XCTAssertEqual(script(.newAgent(agent, sessionID: id, prompt: "-x"), args("/b/copilot", pathPrepend: "/opt/a b")),
                       #"PATH='/opt/a b':"$PATH" "# + unset
                           + #"'/b/copilot' '--session-id' '\#(id)' '--allow-tool' 'shell(git:*)' "--interactive=$WATCHTOWER_FIRST_PROMPT""#)
        XCTAssertEqual(script(.resumeAgent(agent, sessionID: id), args("/b/copilot")),
                       unset + "'/b/copilot' '--resume' '\(id)' '--allow-tool' 'shell(git:*)'", "a resume sends no prompt")
        XCTAssertEqual(script(.resumeAgent(agent, sessionID: id), args("/b/copilot", env: ["COPILOT_HOME=/a b/ac'me", "B=\"$X\""])),
                       unset + #"'COPILOT_HOME=/a b/ac'\''me' 'B="$X"' '/b/copilot' '--resume' '\#(id)' '--allow-tool' 'shell(git:*)'"#)
    }

    /// The environment of the answer is also the host's, for the feed.
    func testTheAnswersEnvironmentIsTheLaunchsToo() {
        let launch = TerminalLaunch.make(shell: "/bin/zsh", folder: "/tmp/acme", mode: .resumeAgent(agent, sessionID: id), rowID: 9,
                                         launchArgs: args(env: ["COPILOT_HOME=/a b"]))
        XCTAssertTrue(launch.environment.contains("COPILOT_HOME=/a b"))
    }

    /// Without an answer from `launch-args` nothing runs: the pane says the
    /// agent was not found.
    func testWithoutLaunchArgsNothingRuns() {
        let launch = TerminalLaunch.make(shell: "/bin/zsh", folder: "/tmp/acme", mode: .newAgent(agent, sessionID: id, prompt: nil))
        XCTAssertEqual(launch.args.last, "exit 127")
    }

    /// Run for real over a stand-in: the prompt arrives whole as one
    /// argument, the hook marker is the row, the launch variables are gone.
    func testAStandInGetsItsArgumentsAndTheRowMarker() throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("wt per session \(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let stub = dir.appendingPathComponent("copilot")
        try ("#!/bin/sh\nprintf '%s\\0' \"$COPILOT_HOME\" \"$WATCHTOWER_FOREIGN_HOOK_ROW\" "
            + "\"$WATCHTOWER_FIRST_PROMPT$WATCHTOWER_CODEX_COMMAND\" \"$@\"\n")
            .write(to: stub, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: stub.path)
        let home = "/a b/\"$HOME\" 'q'"
        let prompt = "--allow-all \"$HOME\" `id`\nsecond 'line'"
        let launch = TerminalLaunch.make(shell: "/bin/sh", folder: dir.path, mode: .newAgent(agent, sessionID: id, prompt: prompt),
                                         rowID: 42, launchArgs: args(stub.path, env: ["COPILOT_HOME=\(home)"]))
        let process = Process()
        process.executableURL = URL(fileURLWithPath: launch.executable)
        // In place of a login profile that sets the agent's home itself.
        process.arguments = launch.args.filter { $0 != "-l" }.map { $0.hasPrefix("exec ") ? "export COPILOT_HOME=/profile; \($0)" : $0 }
        var env = ["PATH": "/usr/bin:/bin"]
        for entry in launch.environment {
            let parts = entry.split(separator: "=", maxSplits: 1, omittingEmptySubsequences: false).map(String.init)
            env[parts[0]] = parts[1]
        }
        process.environment = env
        let out = Pipe()
        process.standardOutput = out
        try process.run()
        addTeardownBlock {
            if process.isRunning { process.terminate() }
            process.waitUntilExit()
        }
        let words = try XCTUnwrap(String(bytes: out.fileHandleForReading.readDataToEndOfFile(), encoding: .utf8))
            .split(separator: "\0", omittingEmptySubsequences: false).dropLast().map(String.init)
        process.waitUntilExit()
        let first = "--interactive=" + (env["WATCHTOWER_FIRST_PROMPT"] ?? "")
        XCTAssertEqual(words, [home, "42", "", "--session-id", id, "--allow-tool", "shell(git:*)", first])
        XCTAssertTrue(env["WATCHTOWER_FIRST_PROMPT"]?.hasSuffix(prompt) == true)
    }

    func testTheSessionFlags() {
        XCTAssertEqual(AgentLaunchSession(sessionID: id, rowID: 7).arguments, ["--session", id, "--row", "7"])
        XCTAssertEqual(AgentLaunchSession(sessionID: id, rowID: 7, automationRunID: 3).arguments,
                       ["--session", id, "--row", "7", "--automation-run", "3"], "a run the owner started")
        XCTAssertEqual(AgentLaunchSession(sessionID: id, rowID: 7, automationRunID: 3, isBackground: true).arguments,
                       ["--session", id, "--row", "7", "--automation-run", "3", "--origin", "background"])
    }

    func testEverythingAfterTheArgumentsIsOptional() throws {
        let bare = try JSONDecoder().decode(AgentLaunchArgs.self, from: Data(#"{"binary":"/b","path_prepend":"","args":[]}"#.utf8))
        XCTAssertEqual(bare, AgentLaunchArgs(binary: "/b", pathPrepend: "", args: []), "an older CLI's answer")
        let told = try JSONDecoder().decode(
            AgentLaunchArgs.self,
            from: Data(#"{"binary":"/b","path_prepend":"","args":[],"env":["A=b c"],"never_ran":true,"notice":"No hooks."}"#.utf8))
        XCTAssertEqual(told, AgentLaunchArgs(binary: "/b", pathPrepend: "", args: [], notice: "No hooks.", env: ["A=b c"], neverRan: true))
    }
}
