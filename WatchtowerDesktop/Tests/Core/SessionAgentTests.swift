import WatchtowerTestSupport
import XCTest
@testable import WatchtowerCore

/// The Desktop's session adapter (`DataSessionAgent` over the agent
/// registry, the twin of Go's `internal/sessionagent`): each kind's wire
/// name, input profile, start command and transcript lookup, pinned to Go's
/// generated fixture.
final class SessionAgentTests: XCTestCase {
    private let id = "0e5c5d2a-1b3c-4d5e-8f90-a1b2c3d4e5f6"

    func testEveryKindHasItsOwnAdapter() {
        for kind in AgentKind.allCases {
            XCTAssertEqual(kind.session.kind, kind)
            XCTAssertEqual(kind.session.caps, AgentSessionCaps.of(kind))
        }
    }

    /// Every session row's adapter equals the generated fixture's facts.
    func testDecodedRegistryEqualsTheGeneratedFixture() throws {
        XCTAssertEqual(AgentKind.allCases.map(\.rawValue), AgentFixtures.sessionKinds)
        for kind in AgentKind.allCases {
            let row = try XCTUnwrap(AgentFixtures.row(kind.rawValue), kind.rawValue)
            let agent = kind.session
            XCTAssertEqual(kind.displayName, row.displayName, kind.rawValue)
            XCTAssertEqual(agent.wireAgent, row.wireAgent, kind.rawValue)
            XCTAssertEqual(agent.notFoundMessage, row.notFoundMessage, kind.rawValue)
            XCTAssertEqual(agent.notFoundReason, row.notFoundReason, kind.rawValue)
            XCTAssertEqual(agent.inputProfile.newline, row.newline, kind.rawValue)
            XCTAssertEqual(agent.setup.productName, row.productName, kind.rawValue)
            XCTAssertEqual(agent.setup.pathKey, row.pathKey, kind.rawValue)
            if let native = row.installNative {
                XCTAssertEqual(agent.setup.installCommand, native, kind.rawValue)
            } else {
                // No native installer: the Homebrew command the row's own message names.
                XCTAssertTrue(agent.setup.installCommand.hasPrefix("brew install "), kind.rawValue)
                XCTAssertTrue(row.notFoundMessage.contains("`\(agent.setup.installCommand)`"), kind.rawValue)
            }
            XCTAssertEqual(agent.setup.signInArguments, Array(row.loginArgv.dropFirst()), kind.rawValue)
            XCTAssertEqual(agent.setup.loginHelpArguments, Array(row.loginHelpArgv.dropFirst()), kind.rawValue)
            XCTAssertEqual(agent.setup.signInNote, row.loginNote, kind.rawValue)
            XCTAssertEqual(agent.setup.installDocsURL, row.docsURL, kind.rawValue)
            XCTAssertEqual(agent.setup.nativeRoots, row.nativeRoots, kind.rawValue)
            XCTAssertEqual(agent.setup.updates.count, row.updateKinds.count, kind.rawValue)
        }
    }

    /// Go's `Adapter.WireAgent` values, the Kit's `TerminalSessionState.Agent`.
    func testWireAgentAndInputProfile() {
        XCTAssertEqual(AgentKind.claude.session.wireAgent, "claude_code")
        XCTAssertEqual(AgentKind.codex.session.wireAgent, "codex_cli")
        XCTAssertNil(AgentKind.claude.session.inputProfile.newline)
        XCTAssertEqual(AgentKind.codex.session.inputProfile.newline, [0x0A], "Ctrl+J inserts a line break")
    }

    /// The same start commands as Go's `TestSessionAgent_LaunchCommand`.
    func testLaunchCommand() {
        let prompt = "-fix it"
        let claude = AgentKind.claude.session
        XCTAssertEqual(claude.launchCommand(AgentStart(sessionID: id, prompt: nil, resume: false, launchArgs: nil)),
                       AgentLaunchCommand(command: "exec claude --session-id \(id)", runs: true))
        XCTAssertEqual(
            claude.launchCommand(AgentStart(sessionID: id, prompt: prompt, resume: false, launchArgs: nil)),
            AgentLaunchCommand(
                command: "exec /bin/sh -c 'exec env -u WATCHTOWER_FIRST_PROMPT claude --session-id \(id) "
                    + "\"$WATCHTOWER_FIRST_PROMPT\"'",
                prompt: " -fix it", runs: true
            )
        )
        XCTAssertEqual(claude.launchCommand(AgentStart(sessionID: id, prompt: nil, resume: true, launchArgs: nil)),
                       AgentLaunchCommand(command: "exec claude --resume \(id)", runs: true))

        let codex = AgentKind.codex.session
        XCTAssertEqual(codex.launchCommand(AgentStart(sessionID: nil, prompt: prompt, resume: false, launchArgs: nil)),
                       AgentLaunchCommand(command: "exit 127", prompt: prompt, runs: false))
        let args = AgentLaunchArgs(binary: "/opt/codex", pathPrepend: "/opt/node", args: ["-c", "a='b'"])
        XCTAssertEqual(
            codex.launchCommand(AgentStart(sessionID: nil, prompt: prompt, resume: false, launchArgs: args)),
            AgentLaunchCommand(
                command: #"exec /bin/sh -c 'eval "$WATCHTOWER_CODEX_COMMAND"'"#,
                environment: [#"WATCHTOWER_CODEX_COMMAND=PATH='/opt/node':"$PATH" exec env -u WATCHTOWER_FIRST_PROMPT "#
                    + #"-u WATCHTOWER_CODEX_COMMAND '/opt/codex' '-c' 'a='\''b'\''' -- "$WATCHTOWER_FIRST_PROMPT""#],
                prompt: prompt, runs: true
            )
        )
        let bare = AgentLaunchArgs(binary: "codex", pathPrepend: "", args: [])
        XCTAssertEqual(
            codex.launchCommand(AgentStart(sessionID: id, prompt: nil, resume: true, launchArgs: bare)),
            AgentLaunchCommand(
                command: #"exec /bin/sh -c 'eval "$WATCHTOWER_CODEX_COMMAND"'"#,
                environment: ["WATCHTOWER_CODEX_COMMAND=exec env -u WATCHTOWER_FIRST_PROMPT -u WATCHTOWER_CODEX_COMMAND "
                    + "'codex' resume '\(id)'"],
                runs: true
            )
        )
    }

    /// The id goes into a shell command: exactly the row's format, else a
    /// lowercase canonical UUID.
    func testSessionIDFormat() {
        let own = AgentKind.opencode.session
        let sample = "ses_0123456789abcdefABCDEFxyzZ"
        XCTAssertTrue(own.isValidSessionID(sample))
        let short = String(sample.dropLast())
        let upper: String = "SES_" + String(sample.dropFirst(4))
        let combining: String = String(sample.dropLast(2)) + "a\u{0301}"
        let refused: [String] = [id, "", "ses_", short, sample + "0", upper, sample + "\n", short + "'", short + "é", combining]
        for bad in refused {
            XCTAssertFalse(own.isValidSessionID(bad), bad)
        }
        let minted = Set((0..<50).map { _ in own.newSessionID() })
        XCTAssertEqual(minted.count, 50)
        XCTAssertTrue(minted.allSatisfy(own.isValidSessionID))
        for agent in [AgentKind.claude, .codex, AgentKind(registryID: "newagent")] {
            XCTAssertTrue(agent.session.isValidSessionID(id))
            XCTAssertTrue(TerminalLaunch.isValidSessionID(agent.session.newSessionID()))
            XCTAssertFalse(agent.session.isValidSessionID(sample))
        }
    }

    /// An adapter calls only its own lookup, with what its agent reads.
    func testTranscriptLookupIsTheAdaptersOwn() throws {
        let mark = { "run-1" }
        var calls: [String] = []
        let home = URL(fileURLWithPath: "/Users/example/.codex")
        let lookups = AgentTranscriptLookups(
            sessionFile: { calls.append("claude \($0)"); return true },
            rollout: { calls.append("codex \($0) \($1 ?? "-") \($2?.path ?? "-")"); return false },
            sessionState: { calls.append("copilot \($0) \($1 ?? "-") \($2?.path ?? "-")"); return true }
        )
        let copilot = AgentKind(registryID: "copilot").session
        XCTAssertTrue(try AgentKind.claude.session.transcriptExists(id: id, storedPath: "/x", home: home, in: lookups))
        XCTAssertFalse(try AgentKind.codex.session.transcriptExists(id: id, storedPath: "/r.jsonl", home: home, in: lookups))
        // No lookup: nothing is asked, and its false says "not known".
        XCTAssertFalse(try AgentKind.opencode.session.transcriptExists(id: id, storedPath: "/r", home: home, in: lookups))
        XCTAssertTrue(AgentKind.claude.session.looksUpTranscripts)
        XCTAssertTrue(AgentKind.codex.session.looksUpTranscripts)
        XCTAssertTrue(copilot.looksUpTranscripts)
        XCTAssertFalse(AgentKind.opencode.session.looksUpTranscripts)
        XCTAssertFalse(AgentKind(registryID: "newagent").session.looksUpTranscripts)
        XCTAssertTrue(try copilot.transcriptExists(id: id, storedPath: nil, home: home, in: lookups))
        XCTAssertEqual(calls, ["claude \(id)", "codex \(id) /r.jsonl /Users/example/.codex", "copilot \(id) - /Users/example/.codex"])
    }

    /// The phone's reason for a start whose binary is missing (the Kit's
    /// `ActionReason` raw values; Go `Adapter.NotFoundReason`).
    func testNotFoundReason() {
        XCTAssertEqual(AgentKind.claude.session.notFoundReason, "claude_not_found")
        XCTAssertEqual(AgentKind.codex.session.notFoundReason, "codex_not_found")
        XCTAssertEqual(AgentKind(registryID: "copilot").session.notFoundReason, "copilot_not_found")
    }

    func testTranscriptHome() {
        XCTAssertNil(AgentKind.claude.session.transcriptHome(environment: ["CODEX_HOME": "/x"]))
        XCTAssertEqual(AgentKind.codex.session.transcriptHome(environment: ["CODEX_HOME": "/x/codex"])?.path, "/x/codex")
        let copilot = AgentKind(registryID: "copilot").session
        XCTAssertEqual(copilot.transcriptHome(environment: ["COPILOT_HOME": "/x/cp", "CODEX_HOME": "/x/codex"])?.path, "/x/cp")
        XCTAssertEqual(copilot.transcriptHome(environment: ["COPILOT_HOME": "rel"])?.lastPathComponent, ".copilot",
                       "a relative home is ignored")
    }

    /// A "stored_path" lookup reads the stored path alone, needs no home, and
    /// takes a file it could not look at as there.
    func testStoredPathLookup() throws {
        let agy = AgentKind.agy.session
        let lookups = AgentTranscriptLookups(
            sessionFile: { _ in XCTFail("not its lookup"); return true },
            rollout: { _, _, _ in XCTFail("not its lookup"); return true },
            sessionState: { _, _, _ in XCTFail("not its lookup"); return true }
        )
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent("wt stored \(UUID().uuidString)")
        let closed = folder.appendingPathComponent("closed")
        try FileManager.default.createDirectory(at: closed, withIntermediateDirectories: true)
        defer {
            try? FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: closed.path)
            try? FileManager.default.removeItem(at: folder)
        }
        let file = folder.appendingPathComponent("t.jsonl")
        try Data("{}".utf8).write(to: file)
        try FileManager.default.setAttributes([.posixPermissions: 0], ofItemAtPath: closed.path)

        func exists(_ path: String?) throws -> Bool { try agy.transcriptExists(id: id, storedPath: path, home: nil, in: lookups) }
        XCTAssertTrue(try exists(file.path))
        XCTAssertTrue(try exists(closed.appendingPathComponent("t.jsonl").path), "it could not be looked at")
        XCTAssertFalse(try exists(folder.appendingPathComponent("gone.jsonl").path))
        XCTAssertFalse(try exists(file.appendingPathComponent("t.jsonl").path), "below a file nothing is there")
        XCTAssertFalse(try exists(nil))
        XCTAssertFalse(try exists(""))
        XCTAssertTrue(agy.looksUpTranscripts)
        XCTAssertNil(agy.transcriptHome(environment: ["HOME": "/x"]))
        for kind in AgentKind.allCases { XCTAssertEqual(kind.session.looksUpStoredPathAlone, kind == .agy, kind.rawValue) }
    }

    // MARK: - A covered session's first prompt (Go `TestLaunch_CoveredPromptWaits`)

    /// What one `HeldPromptLaunch.prepare` did, in order.
    @MainActor
    private func prepare(
        hook: Bool = true,
        hold: Bool = true,
        prompt: String? = "Work.",
        stores: Result<String, any Error>? = .success("Before."),
        watches: Bool = true
    ) async throws -> (result: Result<HeldPromptLaunch.Held?, any Error>, calls: [String]) {
        let agent = try XCTUnwrap(AgentKind.allCases.first { ($0.row?.caps.hookPlugin == true) == hook })
        let args = AgentLaunchArgs(binary: "/opt/acme/agent", pathPrepend: "", args: [], holdPrompt: hold)
        let mark = { "run-1" }
        var calls: [String] = []
        var store: ((String, String) async throws -> String)?
        if let stores {
            store = { start, text in
                calls.append("store \(start) \(text)")
                return try stores.get()
            }
        }
        do {
            let held = try await HeldPromptLaunch.prepare(
                agent: agent, args: args, prompt: prompt, mark: mark, hold: store
            ) {
                calls.append("host")
                return watches
            }
            return (.success(held), calls)
        } catch { return (.failure(error), calls) }
    }

    @MainActor
    func testACoveredFirstPromptIsStoredThenTheHostIsAsked() async throws {
        var done = try await prepare()
        XCTAssertEqual(try done.result.get(), .init(text: "Work.", before: "Before."))
        XCTAssertEqual(done.calls, ["store run-1 Work.", "host"])

        done = try await prepare(prompt: nil)
        XCTAssertNil(try done.result.get(), "a restart leaves the row's own prompt")
        XCTAssertEqual(done.calls, ["host"])
    }

    /// Not covered, an older CLI (no field), an agent with no plugin: as today.
    @MainActor
    func testAnUncoveredFirstPromptStaysAnArgument() async throws {
        for (hook, hold) in [(true, false), (false, true)] {
            let done = try await prepare(hook: hook, hold: hold, stores: nil, watches: false)
            XCTAssertNil(try done.result.get())
            XCTAssertEqual(done.calls, [])
        }
        let old = try JSONDecoder().decode(AgentLaunchArgs.self, from: Data(#"{"binary":"/a","path_prepend":"","args":[]}"#.utf8))
        XCTAssertFalse(old.holdPrompt)
        let new = try JSONDecoder().decode(
            AgentLaunchArgs.self, from: Data(#"{"binary":"/a","path_prepend":"","args":[],"hold_prompt":true}"#.utf8)
        )
        XCTAssertTrue(new.holdPrompt)
    }

    /// Each refusal: no prompt goes as an argument, nothing is started.
    @MainActor
    func testACoveredLaunchIsRefused() async throws {
        func refusal(_ done: (result: Result<HeldPromptLaunch.Held?, any Error>, calls: [String])) -> String? {
            guard case let .failure(error) = done.result else { return nil }
            return error.localizedDescription
        }
        let outdated = "Restart Watchtower's terminal host, then start the session."
        var done = try await prepare(watches: false)
        XCTAssertEqual(refusal(done), outdated)
        XCTAssertEqual(done.calls, ["store run-1 Work.", "host"], "the prompt waits on the row for the next start")
        done = try await prepare(prompt: nil, watches: false)
        XCTAssertEqual(refusal(done), outdated, "a restart as well")
        done = try await prepare(stores: .failure(HeldPromptError.otherRun))
        XCTAssertEqual(refusal(done), "This session is already running.")
        XCTAssertEqual(done.calls, ["store run-1 Work."])
        done = try await prepare(stores: .failure(HeldPromptError.notStored))
        XCTAssertEqual(done.calls, ["store run-1 Work."])
        XCTAssertNotNil(refusal(done))
        done = try await prepare(stores: nil)
        XCTAssertNotNil(refusal(done), "no store")
        XCTAssertEqual(done.calls, [])
    }
}
