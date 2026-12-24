import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

final class TerminalLaunchTests: XCTestCase {
    private let uuid = "3f2a1b4c-0000-4000-8000-000000000001"

    /// Claude Code's row is no `launch_via_cli` row: its start is built from
    /// the registry recipe with no `launch-args` resolution, and runs.
    func testClaudeStartsWithoutCLI() throws {
        XCTAssertEqual(AgentKind.claude.row?.caps.launchViaCLI, false)
        XCTAssertEqual(try XCTUnwrap(AgentFixtures.row("claude")).launchViaCLI, false)
        let l = TerminalLaunch.make(shell: "/bin/zsh", folder: "/tmp/acme", mode: .newClaude(uuid: uuid, prompt: nil), launchArgs: nil)
        XCTAssertEqual(l.args, ["-l", "-c", "exec claude --session-id \(uuid)"])
        let resume = TerminalLaunch.make(shell: "/bin/zsh", folder: "/tmp/acme", mode: .resumeClaude(uuid: uuid))
        XCTAssertEqual(resume.args, ["-l", "-c", "exec claude --resume \(uuid)"])
    }

    /// The prompt travels in the environment and the command names only the
    /// variable, so no prompt text is ever parsed by the shell.
    func testNewClaudeWithPromptPassesItThroughTheEnvironment() {
        let prompt = TerminalLaunch.workOnTargetPrompt(targetID: 42)
        let l = TerminalLaunch.make(shell: "/bin/zsh", folder: "/tmp/acme", mode: .newClaude(uuid: uuid, prompt: prompt))
        let command = "exec /bin/sh -c 'exec env -u WATCHTOWER_FIRST_PROMPT claude --session-id \(uuid) \"$WATCHTOWER_FIRST_PROMPT\"'"
        XCTAssertEqual(l.args, ["-l", "-c", command])
        XCTAssertEqual(l.environment, ["WATCHTOWER_FIRST_PROMPT=Work on target #42 using the watchtower-workbench skill."])
        XCTAssertEqual(l.currentDirectory, "/tmp/acme")
    }

    /// A hand-off (spec 2026-10-02 §9.5) is owner and model text: quotes,
    /// `$(…)`, several lines. None of it reaches the shell command.
    func testOwnerTextPromptNeverReachesTheShellCommand() {
        let prompt = "From a Watchtower code question:\nIt's $(rm -rf ~) `x` \"y\"\n- z"
        let l = TerminalLaunch.make(shell: "/bin/zsh", folder: "/tmp/acme", mode: .newClaude(uuid: uuid, prompt: prompt), rowID: 3)
        let command = "exec /bin/sh -c 'exec env -u WATCHTOWER_FIRST_PROMPT claude --session-id \(uuid) \"$WATCHTOWER_FIRST_PROMPT\"'"
        XCTAssertEqual(l.args, ["-l", "-c", command])
        XCTAssertEqual(l.environment, ["WATCHTOWER_TERMINAL_SESSION_ID=3", "WATCHTOWER_FIRST_PROMPT=\(prompt)"])
    }

    /// Ruling R54(a): the variable is dropped (`env -u`) before `claude`
    /// runs, so nothing Claude Code starts inherits the prompt.
    func testThePromptVariableDoesNotReachClaudesChildren() {
        let l = TerminalLaunch.make(shell: "/bin/zsh", folder: "/tmp", mode: .newClaude(uuid: uuid, prompt: "x"))
        XCTAssertEqual(l.args.last?.hasPrefix("exec /bin/sh -c 'exec env -u WATCHTOWER_FIRST_PROMPT claude "), true)
        let plain = TerminalLaunch.make(shell: "/bin/zsh", folder: "/tmp", mode: .newClaude(uuid: uuid, prompt: nil))
        XCTAssertFalse(plain.args.joined().contains("env -u"), "no prompt, no variable")
    }

    /// Ruling R54(b): `claude --help` documents no `--` before the prompt, so
    /// a prompt starting with "-" is passed with a leading space — never a flag.
    func testAPromptStartingWithADashIsNeverAFlag() {
        let l = TerminalLaunch.make(shell: "/bin/zsh", folder: "/tmp", mode: .newClaude(uuid: uuid, prompt: "--dangerously-skip-permissions"))
        XCTAssertEqual(l.environment, ["WATCHTOWER_FIRST_PROMPT= --dangerously-skip-permissions"])
        XCTAssertEqual(TerminalLaunch.positionalPrompt("-p x"), " -p x")
        XCTAssertEqual(TerminalLaunch.positionalPrompt("From a Watchtower code question:"), "From a Watchtower code question:")
        // The first scalar, not the first Character: "-" with a combining
        // mark is one Character, yet an argv parser sees the dash.
        XCTAssertNotEqual(TerminalLaunch.positionalPrompt(HandoffText.header).unicodeScalars.first, "-")
        XCTAssertEqual(TerminalLaunch.positionalPrompt("-\u{0301}p"), " -\u{0301}p")
    }

    /// Board #361: the variable is read by `/bin/sh`, so a login shell
    /// with another `$VAR` syntax still hands the prompt over as one
    /// argument. Runs the command under `/bin/csh` — which refuses a
    /// multi-line `"$VAR"` ("Unmatched '"'.") — with a stub `claude` that
    /// prints its arguments; bounded, and reaped on timeout.
    func testThePromptReachesClaudeAsOneArgumentUnderCsh() throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("wt-launch-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let stub = dir.appendingPathComponent("claude")
        try "#!/bin/sh\nprintf '%s\\n' \"$#\" \"$3\"\nenv | grep -c WATCHTOWER_FIRST_PROMPT\n".write(to: stub, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: stub.path)
        let prompt = "It's $(echo x) \"y\"\n- z"
        let l = TerminalLaunch.make(shell: "/bin/csh", folder: dir.path, mode: .newClaude(uuid: uuid, prompt: prompt))
        let process = Process()
        process.executableURL = URL(fileURLWithPath: l.executable)
        process.arguments = l.args.filter { $0 != "-l" }  // csh takes -l only alone
        process.currentDirectoryURL = dir
        var env = ["PATH": "\(dir.path):/usr/bin:/bin"]
        for entry in l.environment {
            let parts = entry.split(separator: "=", maxSplits: 1).map(String.init)
            env[parts[0]] = parts[1]
        }
        process.environment = env
        let out = Pipe()
        process.standardOutput = out
        let exited = DispatchSemaphore(value: 0)
        process.terminationHandler = { _ in exited.signal() }
        try process.run()
        if exited.wait(timeout: .now() + 10) == .timedOut {
            process.terminate()
            process.waitUntilExit()
            XCTFail("the launch did not finish")
        }
        let printed = String(bytes: out.fileHandleForReading.readDataToEndOfFile(), encoding: .utf8)
        XCTAssertEqual(printed, "3\n\(prompt)\n0\n", "--session-id, the id, then the prompt whole; the variable dropped")
    }

    func testNewClaudeWithoutPrompt() {
        let l = TerminalLaunch.make(shell: "/bin/bash", folder: "/tmp/acme dir", mode: .newClaude(uuid: uuid, prompt: nil))
        XCTAssertEqual(l.executable, "/bin/bash")
        XCTAssertEqual(l.args, ["-l", "-c", "exec claude --session-id \(uuid)"])
        XCTAssertEqual(l.currentDirectory, "/tmp/acme dir")
    }

    func testResume() {
        let l = TerminalLaunch.make(shell: nil, folder: "/tmp/acme", mode: .resumeClaude(uuid: uuid))
        XCTAssertEqual(l.executable, "/bin/zsh")
        XCTAssertEqual(l.args.last, "exec claude --resume \(uuid)")
    }

    /// A claude launch names its row for the project's SessionStart hook
    /// (board #160); a shell runs no hook and gets nothing.
    func testClaudeLaunchCarriesTheRowIDInItsEnvironment() {
        let env = ["\(TerminalLaunch.sessionRowEnv)=7"]
        XCTAssertEqual(TerminalLaunch.sessionRowEnv, "WATCHTOWER_TERMINAL_SESSION_ID", "Go terminalSessionEnv")
        XCTAssertEqual(TerminalLaunch.make(shell: nil, folder: "/tmp", mode: .newClaude(uuid: uuid, prompt: nil), rowID: 7).environment, env)
        XCTAssertEqual(TerminalLaunch.make(shell: nil, folder: "/tmp", mode: .resumeClaude(uuid: uuid), rowID: 7).environment, env)
        XCTAssertEqual(TerminalLaunch.make(shell: nil, folder: "/tmp", mode: .shell, rowID: 7).environment, [])
        XCTAssertEqual(TerminalLaunch.make(shell: nil, folder: "/tmp", mode: .resumeClaude(uuid: uuid)).environment, [])
    }

    func testShellIsPlainLoginShell() {
        XCTAssertEqual(TerminalLaunch.make(shell: "/bin/bash", folder: "/tmp", mode: .shell).args, ["-l"])
    }

    func testFirstRunKeepsTheSetupPrompt() {
        let prompt = TerminalLaunch.firstRunPrompt
        let l = TerminalLaunch.make(shell: "/bin/zsh", folder: "/tmp/acme", mode: .newClaude(uuid: uuid, prompt: prompt))
        XCTAssertEqual(l.environment, ["\(TerminalLaunch.firstPromptEnv)=\(prompt)"])
    }

    func testSessionIDValidation() {
        XCTAssertTrue(TerminalLaunch.isValidSessionID(uuid))
        XCTAssertFalse(TerminalLaunch.isValidSessionID("3F2A1B4C-0000-4000-8000-000000000001"))
        XCTAssertFalse(TerminalLaunch.isValidSessionID("x; rm -rf ~"))
        XCTAssertFalse(TerminalLaunch.isValidSessionID("\(uuid)\n"))
        XCTAssertFalse(TerminalLaunch.isValidSessionID(""))
    }

    private func finding(_ id: Int, _ kind: String) throws -> WorkbenchDriftFinding {
        let json = #"{"target_id":\#(id),"title":"t","kind":"\#(kind)","detail":"d","fix":"f"}"#
        return try JSONDecoder().decode(WorkbenchDriftFinding.self, from: Data(json.utf8))
    }

    func testDriftFixPromptNamesTheCheckAndEveryFinding() throws {
        let prompt = TerminalLaunch.driftFixPrompt(
            workbenchID: 7, findings: [try finding(561, "merged_but_open"), try finding(9, "stale")]
        )
        XCTAssertEqual(
            prompt,
            "Fix the board drift using the watchtower-workbench skill: run `watchtower workbench check --workbench 7`, "
                + "then update the board as each finding says. Findings now: #561 merged, still open; #9 no movement."
        )
    }

    func testDriftFixPromptWithOneFindingKeepsTheShapeAndALongListIsCapped() throws {
        let one = TerminalLaunch.driftFixPrompt(workbenchID: 1, findings: [try finding(3, "branch_missing")])
        XCTAssertTrue(one.hasSuffix("Findings now: #3 branch missing."), one)
        let many = try (1...25).map { try finding($0, "stale") }
        let capped = TerminalLaunch.driftFixPrompt(workbenchID: 1, findings: many)
        XCTAssertTrue(capped.hasSuffix("; and 5 more."), capped)
        XCTAssertFalse(capped.contains("#21 "))
    }

    func testFixedPromptsHoldNoQuote() throws {
        XCTAssertFalse(TerminalLaunch.firstRunPrompt.contains("'"))
        XCTAssertFalse(TerminalLaunch.workOnTargetPrompt(targetID: 9_223_372_036_854_775_807).contains("'"))
        XCTAssertFalse(TerminalLaunch.workOnGroupPrompt(targetID: 9_223_372_036_854_775_807).contains("'"))
        let kinds = ["merged_but_open", "done_but_unmerged", "branch_missing", "pr_closed_unmerged", "stale"]
        let findings = try kinds.map { try finding(Int(Int32.max), $0) }
        XCTAssertFalse(TerminalLaunch.driftFixPrompt(workbenchID: 9_223_372_036_854_775_807, findings: findings).contains("'"))
    }

    /// Board #476: the group wording goes only to a skill that knows it; any
    /// other gets the target wording.
    func testWorkOnPromptSendsTheGroupWordingOnlyToASkillThatKnowsIt() {
        let target = TerminalLaunch.workOnTargetPrompt(targetID: 7)
        let group = TerminalLaunch.workOnGroupPrompt(targetID: 7)
        for (isGroup, knows, want) in [(true, true, group), (true, false, target), (false, true, target), (false, false, target)] {
            XCTAssertEqual(
                TerminalLaunch.workOnPrompt(targetID: 7, isGroup: isGroup, skillKnowsGroups: knows),
                want, "isGroup=\(isGroup) skillKnowsGroups=\(knows)"
            )
        }
    }

    /// The prompts name the current skill and stay one line without control
    /// characters.
    func testPromptsNameTheWorkbenchSkill() {
        // The skill's "Working a target" / "Working a group" sections key on the
        // "Work on target #" / "Work on group #" prefixes: keep them in step with
        // internal/devpack/workbench_skill_tools_test.go TestWorkbenchSkill_ExplainsBothWorkOnPrompts.
        XCTAssertEqual(TerminalLaunch.firstRunPrompt,
                       "Set up this Watchtower workbench using the watchtower-workbench skill.")
        XCTAssertEqual(TerminalLaunch.workOnTargetPrompt(targetID: 7),
                       "Work on target #7 using the watchtower-workbench skill.")
        XCTAssertEqual(TerminalLaunch.workOnGroupPrompt(targetID: 7),
                       "Work on group #7 using the watchtower-workbench skill.")
        // `integrate status`'s group_prompt looks for this prefix in the
        // installed skill (Go `groupPromptMarker`, internal/devpack/workbench.go).
        XCTAssertTrue(TerminalLaunch.workOnGroupPrompt(targetID: 7).hasPrefix("Work on group #"))
        XCTAssertEqual(TerminalLaunch.workOnPrompt(targetID: 7, isGroup: true, skillKnowsGroups: true),
                       TerminalLaunch.workOnGroupPrompt(targetID: 7))
        XCTAssertEqual(TerminalLaunch.workOnPrompt(targetID: 7, isGroup: false, skillKnowsGroups: true),
                       TerminalLaunch.workOnTargetPrompt(targetID: 7))
        for prompt in [
            TerminalLaunch.firstRunPrompt,
            TerminalLaunch.workOnTargetPrompt(targetID: 7),
            TerminalLaunch.workOnGroupPrompt(targetID: 7)
        ] {
            XCTAssertFalse(prompt.unicodeScalars.contains { CharacterSet.controlCharacters.contains($0) || CharacterSet.newlines.contains($0) })
        }
    }

    func testMissingOrRelativeShellFallsBackToZsh() {
        XCTAssertEqual(TerminalLaunch.make(shell: nil, folder: "/tmp", mode: .shell).executable, "/bin/zsh")
        XCTAssertEqual(TerminalLaunch.make(shell: "", folder: "/tmp", mode: .shell).executable, "/bin/zsh")
        XCTAssertEqual(TerminalLaunch.make(shell: "zsh", folder: "/tmp", mode: .shell).executable, "/bin/zsh")
    }

    func testExitMessageNamesAMissingClaudeForCommandNotFound() {
        XCTAssertTrue(TerminalLaunch.exitMessage(code: 127, agent: .claude).contains("not found on your login-shell PATH"))
        XCTAssertEqual(TerminalLaunch.exitMessage(code: 1, agent: .claude), "Claude Code exited (code 1).")
        XCTAssertEqual(TerminalLaunch.exitMessage(code: nil, agent: .claude), "Claude Code exited.")
    }

    /// A run that ended without the record of its start says so, whatever its
    /// code; a recorded run's 119 is its own exit.
    func testExitMessageOfALaunchThatWasNotRecorded() throws {
        let preparing = try XCTUnwrap(AgentKind.allCases.first { $0.row?.caps.preparesSession == true })
        for code in [119, 1, nil] as [Int32?] {
            XCTAssertEqual(TerminalLaunch.exitMessage(code: code, agent: preparing, recorded: false),
                           "\(preparing.displayName) did not start: Watchtower could not record the session's launch. Start it again.")
        }
        XCTAssertEqual(TerminalLaunch.exitMessage(code: 119, agent: preparing), "\(preparing.displayName) exited (code 119).")
        XCTAssertEqual(TerminalLaunch.exitMessage(code: 119, agent: .claude), "Claude Code exited (code 119).")
    }

    /// A shell (no agent) never reads as Claude Code when it exits (A7b).
    func testExitMessageOfAShellNamesNoAgent() {
        XCTAssertEqual(TerminalLaunch.exitMessage(code: 1, agent: nil), "The session exited (code 1).")
        XCTAssertEqual(TerminalLaunch.exitMessage(code: nil, agent: nil), "The session exited.")
        XCTAssertEqual(TerminalLaunch.exitMessage(code: 127, agent: nil), "The shell found no command to run (code 127).")
    }
}

// MARK: - Worktree setup command (session worktrees, Task 10)

final class TerminalLaunchSetupTests: XCTestCase {
    private let uuid = "3f2a1b4c-0000-4000-8000-000000000001"
    private let owner = "npm install && echo 'it''s' $(id)"

    func testSetupRunsBeforeANewClaudeStart() throws {
        let l = TerminalLaunch.make(shell: "/bin/zsh", folder: "/w", mode: .newClaude(uuid: uuid, prompt: nil), rowID: 5, setup: owner)
        let script = try XCTUnwrap(l.args.last)
        XCTAssertTrue(script.hasPrefix(TerminalLaunch.setupPrefix + "exec claude --session-id \(uuid)"), script)
        XCTAssertEqual(l.environment, ["WATCHTOWER_TERMINAL_SESSION_ID=5", "WATCHTOWER_WORKTREE_SETUP=\(owner)"])
        XCTAssertFalse(script.contains("npm"), "owner text never reaches the login shell")
        XCTAssertEqual(script.filter { $0 == "'" }.count, 2, "only the literal's own pair")
        XCTAssertFalse(TerminalLaunch.setupPrefix.contains("\\"))
        XCTAssertLessThan(try XCTUnwrap(script.range(of: "eval")).lowerBound, try XCTUnwrap(script.range(of: "exec claude")).lowerBound)
    }

    func testSetupWithAPromptKeepsTheExistingCommand() throws {
        let plain = TerminalLaunch.make(shell: "/bin/zsh", folder: "/w", mode: .newClaude(uuid: uuid, prompt: "hi"))
        let l = TerminalLaunch.make(shell: "/bin/zsh", folder: "/w", mode: .newClaude(uuid: uuid, prompt: "hi"), setup: "make")
        XCTAssertEqual(l.args.last, TerminalLaunch.setupPrefix + (plain.args.last ?? ""))
        XCTAssertEqual(l.environment, plain.environment + ["WATCHTOWER_WORKTREE_SETUP=make"])
    }

    func testSetupNeverRunsOnResumeOrShell() {
        for mode in [TerminalLaunch.Mode.resumeClaude(uuid: uuid), .shell] {
            let l = TerminalLaunch.make(shell: "/bin/zsh", folder: "/w", mode: mode, setup: "npm install")
            XCTAssertEqual(l, TerminalLaunch.make(shell: "/bin/zsh", folder: "/w", mode: mode))
        }
    }

    func testBlankSetupChangesNothing() {
        let a = TerminalLaunch.make(shell: "/bin/zsh", folder: "/w", mode: .newClaude(uuid: uuid, prompt: nil), rowID: 1)
        XCTAssertEqual(a, TerminalLaunch.make(shell: "/bin/zsh", folder: "/w", mode: .newClaude(uuid: uuid, prompt: nil), rowID: 1, setup: "  \n"))
        XCTAssertEqual(a, TerminalLaunch.make(shell: "/bin/zsh", folder: "/w", mode: .newClaude(uuid: uuid, prompt: nil), rowID: 1, setup: nil))
    }

    func testNewCodexStartRunsSetupAndResumeDoesNot() throws {
        let codex = AgentLaunchArgs(binary: "codex", pathPrepend: "", args: [])
        let new = TerminalLaunch.make(shell: "/bin/zsh", folder: "/w", mode: .newAgent(.codex, sessionID: nil, prompt: nil),
                                      launchArgs: codex, setup: owner)
        XCTAssertEqual(new.args.last, TerminalLaunch.setupPrefix + TerminalLaunch.agentCommandLauncher)
        XCTAssertTrue(new.environment.contains("WATCHTOWER_WORKTREE_SETUP=\(owner)"))
        XCTAssertTrue(new.environment.contains { $0.hasPrefix("WATCHTOWER_CODEX_COMMAND=") })
        let resume = TerminalLaunch.make(shell: "/bin/zsh", folder: "/w", mode: .resumeAgent(.codex, sessionID: uuid),
                                         launchArgs: codex, setup: owner)
        XCTAssertEqual(resume.args.last, TerminalLaunch.agentCommandLauncher)
        XCTAssertFalse(resume.environment.contains { $0.hasPrefix("WATCHTOWER_WORKTREE_SETUP=") })
    }

    /// Runs the prefix for real: a failing setup is reported and the agent
    /// (here `echo started`) still starts.
    func testAFailingSetupIsReportedAndTheAgentStillStarts() throws {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: "/bin/sh")
        process.arguments = ["-c", TerminalLaunch.setupPrefix + "exec echo started"]
        process.environment = ["WATCHTOWER_WORKTREE_SETUP": "exit 3"]
        let pipe = Pipe()
        process.standardOutput = pipe
        let exited = DispatchSemaphore(value: 0)
        process.terminationHandler = { _ in exited.signal() }
        try process.run()
        if exited.wait(timeout: .now() + 10) == .timedOut {
            process.terminate()
            process.waitUntilExit()
            XCTFail("the launch did not finish")
        }
        let out = String(bytes: pipe.fileHandleForReading.readDataToEndOfFile(), encoding: .utf8) ?? ""
        XCTAssertTrue(out.contains("running the worktree setup command"), out)
        XCTAssertTrue(out.contains("the worktree setup command failed (exit 3); starting the agent anyway."), out)
        XCTAssertTrue(out.hasSuffix("started\n"), out)
    }
}
