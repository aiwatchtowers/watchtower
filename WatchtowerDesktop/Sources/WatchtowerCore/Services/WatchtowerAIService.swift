import Foundation

/// AI service that delegates to the bundled `watchtower ai query` CLI.
/// Replaces direct Claude/Codex subprocess invocations — the desktop app
/// no longer needs to know about AI provider binaries or their PATH.
package final class WatchtowerAIService: AIServiceProtocol, Sendable {
    /// `withPrompt(elsewhere:)`; nil for a turn with one prompt.
    package let promptElsewhere: String?

    package init(promptElsewhere: String? = nil) { self.promptElsewhere = promptElsewhere }

    package func withPrompt(elsewhere: String) -> any AIServiceProtocol { Self(promptElsewhere: elsewhere) }

    package func stream(
        prompt: String,
        systemPrompt: String?,
        sessionID: String?,
        dbPath: String?,
        model: String?,
        provider: String?,
        toolMode: ChatToolMode?
    ) -> AsyncThrowingStream<StreamEvent, Error> {
        stream(prompt: prompt, systemPrompt: systemPrompt, sessionID: sessionID, dbPath: dbPath,
               model: model, provider: provider, toolMode: toolMode, readFolder: nil,
               ownerInstructions: false, purpose: nil, readFolderAskID: nil,
               readFolderRoundID: nil)
    }

    // swiftlint:disable:next function_parameter_count
    package func stream(
        prompt: String,
        systemPrompt: String?,
        sessionID: String?,
        dbPath: String?,
        model: String?,
        provider: String?,
        toolMode: ChatToolMode?,
        readFolder: String?,
        ownerInstructions: Bool,
        purpose: String?,
        readFolderAskID: Int64?,
        readFolderRoundID: Int64?
    ) -> AsyncThrowingStream<StreamEvent, Error> {
        let processHandle = WatchtowerProcessHandle()
        return AsyncThrowingStream { continuation in
            continuation.onTermination = { @Sendable _ in
                processHandle.terminate()
            }
            Task {
                do {
                    try await self.run(
                        prompt: prompt,
                        systemPrompt: systemPrompt,
                        dbPath: dbPath,
                        model: model,
                        provider: provider,
                        toolMode: toolMode,
                        readFolder: readFolder,
                        ownerInstructions: ownerInstructions,
                        purpose: purpose,
                        readFolderAskID: readFolderAskID,
                        readFolderRoundID: readFolderRoundID,
                        processHandle: processHandle,
                        continuation: continuation
                    )
                } catch {
                    continuation.finish(throwing: error)
                }
            }
        }
    }

    // swiftlint:disable:next function_parameter_count
    package func stream(
        prompt: String,
        systemPrompt: String?,
        dbPath: String?,
        model: String?,
        provider: String?,
        toolMode: ChatToolMode?,
        readFolder: String?,
        ownerInstructions: Bool,
        purpose: String?,
        readFolderAskID: Int64?,
        readFolderRoundID: Int64?,
        persist: ChatQueryPersist
    ) -> AsyncThrowingStream<StreamEvent, Error> {
        let processHandle = WatchtowerProcessHandle()
        return AsyncThrowingStream { continuation in
            continuation.onTermination = { @Sendable _ in
                processHandle.terminate()
            }
            Task {
                do {
                    try await self.run(
                        prompt: prompt, systemPrompt: systemPrompt, dbPath: dbPath, model: model, provider: provider,
                        toolMode: toolMode, readFolder: readFolder, ownerInstructions: ownerInstructions,
                        purpose: purpose, readFolderAskID: readFolderAskID, readFolderRoundID: readFolderRoundID,
                        persist: persist, processHandle: processHandle, continuation: continuation
                    )
                } catch {
                    continuation.finish(throwing: error)
                }
            }
        }
    }

    package func stream(
        prompt: String,
        systemPrompt: String?,
        dbPath: String?,
        model: String?,
        provider: String?,
        connectArgs: [String],
        extraEnvironment: [String: String]
    ) -> AsyncThrowingStream<StreamEvent, Error> {
        let processHandle = WatchtowerProcessHandle()
        return AsyncThrowingStream { continuation in
            continuation.onTermination = { @Sendable _ in
                processHandle.terminate()
            }
            Task {
                do {
                    try await self.run(
                        prompt: prompt, systemPrompt: systemPrompt, dbPath: dbPath, model: model, provider: provider,
                        toolMode: nil, readFolder: nil, ownerInstructions: false, purpose: nil, readFolderAskID: nil,
                        readFolderRoundID: nil, connectArgs: connectArgs, extraEnvironment: extraEnvironment,
                        processHandle: processHandle, continuation: continuation
                    )
                } catch {
                    continuation.finish(throwing: error)
                }
            }
        }
    }

    /// Run a quick connectivity check via `watchtower ai test`.
    /// Returns (ok, provider, model, error).
    /// `provider` (nil: the configured one) is passed as `--provider`.
    package static func testConnection(provider override: String? = nil) async throws -> (ok: Bool, provider: String, model: String) {
        let cliPath = try findCLI()

        let process = Process()
        process.executableURL = URL(fileURLWithPath: cliPath)
        process.currentDirectoryURL = Constants.processWorkingDirectory()
        process.arguments = ["ai", "test"] + (override.map { ["--provider", $0] } ?? [])
        process.environment = Self.ownerEnvironment

        let output = await ProcessPipes.run(process)
        if output.exitCode == -1 {
            throw WatchtowerAIError.launchFailed(output.stderr)
        }
        let data = Data(output.stdout.utf8)
        guard let json = try? JSONSerialization.jsonObject(with: data) as? [String: Any] else {
            // A crash leaves no JSON: its stderr is the diagnostic.
            let detail = CLILog.detail(output.stderr)
            if output.exitCode != 0, !detail.isEmpty {
                throw WatchtowerAIError.exitCode(Int(output.exitCode), detail)
            }
            throw WatchtowerAIError.badResponse("Invalid JSON from watchtower ai test")
        }

        let ok = json["ok"] as? Bool ?? false
        let provider = json["provider"] as? String ?? "unknown"
        let model = json["model"] as? String ?? "unknown"

        if !ok {
            let errMsg = json["error"] as? String ?? "Unknown error"
            throw WatchtowerAIError.testFailed(errMsg, provider: provider, model: model)
        }

        if output.exitCode != 0 {
            throw WatchtowerAIError.exitCode(Int(output.exitCode), "watchtower ai test failed")
        }

        return (ok: true, provider: provider, model: model)
    }

    /// `ai test --json` for the onboarding check: never throws, a launch or
    /// parse failure is an answer (`ok: false`). `provider` / `cliPath` map to
    /// `--provider` / `--cli-path`; nil sends neither. `watchtower` overrides
    /// the CLI binary (tests).
    package static func testResult(
        provider: String?,
        cliPath: String?,
        watchtower: String? = nil
    ) async -> OnboardingAgentTestResult {
        guard let binary = watchtower ?? Constants.findCLIPath() else {
            return OnboardingAgentTestResult(ok: false, errorCode: "launch", error: "Watchtower CLI not found")
        }
        var args = ["ai", "test", "--json"]
        if let provider, !provider.isEmpty { args += ["--provider", provider] }
        if let cliPath, !cliPath.isEmpty { args += ["--cli-path", cliPath] }
        let process = Process()
        process.executableURL = URL(fileURLWithPath: binary)
        process.currentDirectoryURL = Constants.processWorkingDirectory()
        process.arguments = args
        process.environment = Self.ownerEnvironment
        let output = await ProcessPipes.run(process)
        return decodeTestResult(output)
    }

    /// The `ai test --json` object; a missing one is a launch failure (exit
    /// -1) or the CLI's own stderr.
    package static func decodeTestResult(_ output: ProcessOutput) -> OnboardingAgentTestResult {
        if output.exitCode == -1 {
            return OnboardingAgentTestResult(ok: false, errorCode: "launch", error: output.stderr)
        }
        guard let json = try? JSONSerialization.jsonObject(with: Data(output.stdout.utf8)) as? [String: Any] else {
            // No JSON object: Watchtower's own CLI refused or crashed before
            // it reached the agent (v0.28.0: `unknown flag: --json`).
            return OnboardingAgentTestResult(ok: false, errorCode: "cli", error: CLILog.detail(output.stderr))
        }
        let ok = json["ok"] as? Bool ?? false
        return OnboardingAgentTestResult(
            ok: ok,
            errorCode: json["error_code"] as? String,
            error: ok ? nil : (json["error"] as? String ?? "Unknown error")
        )
    }

    /// Go's own lookup of an agent executable (`ai which --json`). A fresh
    /// process per call, nothing cached. Only a clean `found:false` is
    /// `.notFound`; a CLI that could not answer (missing, crashed, an
    /// unreadable config) is `.failed`, never read as "not installed".
    package static func which(provider: String, watchtower: String? = nil) async -> AgentLookup {
        guard let binary = watchtower ?? Constants.findCLIPath() else { return .failed("Watchtower CLI not found") }
        let process = Process()
        process.executableURL = URL(fileURLWithPath: binary)
        process.currentDirectoryURL = Constants.processWorkingDirectory()
        process.arguments = ["ai", "which", "--provider", provider, "--json"]
        process.environment = Self.ownerEnvironment
        return decodeWhich(await ProcessPipes.run(process))
    }

    package static func decodeWhich(_ output: ProcessOutput) -> AgentLookup {
        guard output.exitCode == 0,
              let json = try? JSONSerialization.jsonObject(with: Data(output.stdout.utf8)) as? [String: Any],
              let found = json["found"] as? Bool else {
            let detail = CLILog.detail(output.stderr)
            return .failed(detail.isEmpty ? nil : detail)
        }
        guard found, let path = json["path"] as? String, !path.isEmpty else { return .notFound }
        return .found(path)
    }

    // MARK: - Private

    /// Build the `watchtower ai query` argument list. Pulled out of `run()` so
    /// the CLI-flag mapping (in particular `--provider`) can be unit tested
    /// without spawning a process. It never carries `--session-id`: no turn
    /// resumes a stored provider session (#604 G11), so a `sessionID` handed
    /// to `stream` is not sent.
    ///
    /// The argv carries ids and flags only: `--prompt-stdin` makes the CLI
    /// read the owner's message and the chat's system prompt from stdin
    /// (`stdinPayload`, board #566) — on argv any local process could read
    /// them through `ps`, and a long one would hit ARG_MAX. With no
    /// positional prompt, a message that starts with a dash needs no `--`
    /// separator either.
    ///
    /// `readFolder` adds `--read-folder DIR` (a workbench folder the CLI
    /// resolves, or refuses with exit 2); it never comes with a tool mode —
    /// the CLI refuses the pair. `ownerInstructions` adds the bare
    /// `--owner-instructions` flag (no content: the CLI reads the texts).
    /// `purpose` adds `--purpose P`, the usage ledger's tag for the run's
    /// calls (the CLI refuses a value it does not know). `readFolderAskID`
    /// adds `--read-folder-ask N` instead of `--read-folder`: the CLI reads
    /// the folder review ask N's reviewer read (a spec review thread).
    /// `readFolderRoundID` adds `--read-folder-round N`: the CLI reads the
    /// folder diff review round N was taken from (the branch-review
    /// reviewer). The CLI refuses any two of the three folder flags, so at
    /// most one is sent: `readFolder`, then `readFolderAskID`, then
    /// `readFolderRoundID`.
    ///
    /// `--events v2` makes the CLI speak the main chat's protocol (`ChatEvent`):
    /// tool calls as steps, the turn's usage, and no `reset` — text streamed
    /// before a tool call is never wiped (CHAT-02), on claude and codex alike.
    package static func buildArgs(
        dbPath: String?,
        model: String?,
        provider: String?,
        toolMode: ChatToolMode?,
        readFolder: String? = nil,
        ownerInstructions: Bool = false,
        purpose: String? = nil,
        readFolderAskID: Int64? = nil,
        readFolderRoundID: Int64? = nil,
        connectArgs: [String]? = nil
    ) -> [String] {
        var args = ["ai", "query", "--prompt-stdin", "--events", "v2"]
        if let connectArgs {
            args += connectArgs
        }

        if let dbPath, !dbPath.isEmpty {
            args += ["--db-path", dbPath]
        }
        if let model, !model.isEmpty {
            args += ["--model", model]
        }
        if let provider, !provider.isEmpty {
            args += ["--provider", provider]
        }
        if let toolMode {
            args += toolMode.cliArgs
        }
        if let readFolder, !readFolder.isEmpty {
            args += ["--read-folder", readFolder]
        } else if let readFolderAskID {
            args += ["--read-folder-ask", String(readFolderAskID)]
        } else if let readFolderRoundID {
            args += ["--read-folder-round", String(readFolderRoundID)]
        }
        if ownerInstructions {
            args.append("--owner-instructions")
        }
        if let purpose, !purpose.isEmpty {
            args += ["--purpose", purpose]
        }
        return args
    }

    /// `--persist`: the process saves the turn under its conversation and
    /// turn id (the owner text travels on stdin, never argv — CHAT-04).
    /// `compose` adds `--compose <surface>`: the CLI builds the system
    /// prompt and the turn's blocks itself, and refuses a system prompt on
    /// stdin (`cmd/ai_query_compose.go`).
    package static func persistArgs(_ persist: ChatQueryPersist) -> [String] {
        var args = ["--persist", "--conversation", String(persist.conversationID), "--turn", persist.turnID]
        if let compose = persist.compose, !compose.isEmpty {
            args += ["--compose", compose]
            if let expectReply = persist.expectReply { args += ["--expect-reply", String(expectReply)] }
            if let edit = persist.edit { args += ["--edit", String(edit)] }
            if let regenerate = persist.regenerate { args += ["--regenerate", String(regenerate)] }
            args += persist.composeArgs
        }
        for id in persist.attachmentIDs { args += ["--attachment", String(id)] }
        return args
    }

    /// The `--prompt-stdin` query object (`cmd/ai.go` `stdinQuery`).
    private struct StdinQuery: Encodable {
        let prompt: String
        let systemPrompt: String?
        let ownerText: String?
        let localPrompt: String?

        enum CodingKeys: String, CodingKey {
            case prompt
            case systemPrompt = "system_prompt"
            case ownerText = "owner_text"
            case localPrompt = "local_prompt"
        }
    }

    /// The bytes `run` writes to the CLI's stdin for `--prompt-stdin`: one
    /// JSON object `{"prompt": …, "system_prompt": …}`, the system prompt
    /// left out when there is none. With `promptElsewhere` that one is
    /// `prompt`, and the whole prompt goes apart from it, as `local_prompt`.
    package static func stdinPayload(
        prompt: String, systemPrompt: String?, ownerText: String? = nil, promptElsewhere: String? = nil
    ) -> Data {
        let system = systemPrompt.flatMap { $0.isEmpty ? nil : $0 }
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        // Strings never fail to encode.
        return (try? encoder.encode(StdinQuery(prompt: promptElsewhere ?? prompt, systemPrompt: system, ownerText: ownerText,
                                               localPrompt: promptElsewhere == nil ? nil : prompt))) ?? Data()
    }

    /// Writes `payload` to the CLI's stdin pipe and closes it. The write end
    /// ignores SIGPIPE, so a CLI that exits before reading (a cancelled chat,
    /// a refused flag, an early config error) makes the write fail with EPIPE
    /// instead of killing the app; that failure is dropped on purpose — the
    /// CLI's own exit status and stderr already report the run.
    package static func feedStdin(_ pipe: Pipe, payload: Data?) {
        let handle = pipe.fileHandleForWriting
        _ = fcntl(handle.fileDescriptor, F_SETNOSIGPIPE, 1)
        if let payload {
            try? handle.write(contentsOf: payload)
        }
        try? handle.close()
    }

    // swiftlint:disable:next function_parameter_count
    private func run(
        prompt: String,
        systemPrompt: String?,
        dbPath: String?,
        model: String?,
        provider: String?,
        toolMode: ChatToolMode?,
        readFolder: String?,
        ownerInstructions: Bool,
        purpose: String?,
        readFolderAskID: Int64?,
        readFolderRoundID: Int64?,
        persist: ChatQueryPersist? = nil,
        connectArgs: [String]? = nil,
        extraEnvironment: [String: String] = [:],
        processHandle: WatchtowerProcessHandle,
        continuation: AsyncThrowingStream<StreamEvent, Error>.Continuation
    ) async throws {
        let cliPath = try Self.findCLI()

        var args = Self.buildArgs(
            dbPath: dbPath,
            model: model,
            provider: provider,
            toolMode: toolMode,
            readFolder: readFolder,
            ownerInstructions: ownerInstructions,
            purpose: purpose,
            readFolderAskID: readFolderAskID,
            readFolderRoundID: readFolderRoundID,
            connectArgs: connectArgs
        )
        if let persist { args += Self.persistArgs(persist) }

        let process = Process()
        process.executableURL = URL(fileURLWithPath: cliPath)
        process.currentDirectoryURL = Constants.processWorkingDirectory()
        process.arguments = args
        process.environment = Self.environment(merging: extraEnvironment)

        let stdout = Pipe()
        let stderr = Pipe()
        process.standardOutput = stdout
        process.standardError = stderr
        let stdinPrompt = Self.stdinPayload(prompt: prompt, systemPrompt: systemPrompt, ownerText: persist?.ownerText,
                                            promptElsewhere: promptElsewhere)
        let stdin = Pipe()
        process.standardInput = stdin

        // A consumer that stopped before the launch (a timeout or Cancel
        // while the CLI was looked up) gets no process at all.
        guard try processHandle.launch(process) else { throw CancellationError() }

        // On a thread of its own (never the caller's actor or the concurrency
        // pool, see ProcessPipes): a prompt larger than the pipe buffer blocks
        // until the CLI reads it, which it does first thing in RunE.
        Thread.detachNewThread { Self.feedStdin(stdin, payload: stdinPrompt) }

        let stderrRead = ProcessPipes.drain(stderr)

        let handle = stdout.fileHandleForReading

        for await line in handle.ndjsonLines {
            if Task.isCancelled { break }
            if let event = Self.parseLine(line) {
                continuation.yield(event)
            }
        }

        let exitStatus = await ProcessPipes.offPool { () -> Int32 in
            process.waitUntilExit()
            return process.terminationStatus
        }

        if !Task.isCancelled && exitStatus != 0 {
            let stderrText = String(data: (await stderrRead.value).prefix(65536), encoding: .utf8) ?? ""
            let detail = stderrText.trimmingCharacters(in: .whitespacesAndNewlines)
            throw WatchtowerAIError.exitCode(
                Int(exitStatus),
                detail.isEmpty ? "watchtower ai query failed" : detail
            )
        }

        continuation.yield(.done)
        continuation.finish()
    }

    /// One `ai query --events v2` line as a stream event, decoded by the
    /// main chat's `ChatEvent.parse`; nil for a line that is not a v2 event
    /// or carries nothing an embedded chat keeps (`turn_start`, `turn_done`
    /// — the process's exit ends the stream —, `tool_wait`, which only the
    /// main chat's permission gate sends).
    package static func parseLine(_ line: String) -> StreamEvent? {
        guard let event = ChatEvent.parse(line) else { return nil }
        switch event {
        case let .sessionReady(_, provider, model, routing, _):
            return .routing(provider: provider, model: model, metadata: routing)
        case let .textDelta(_, text):
            return text.isEmpty ? nil : .text(text)
        case let .toolStart(start):
            return .toolStart(start)
        case let .toolEnd(end):
            return .toolEnd(end)
        case let .usage(usage):
            return .usage(usage)
        case let .error(error):
            return .failure(error)
        case let .started(started):
            return .started(ownerID: started.ownerMessageID > 0 ? started.ownerMessageID : nil,
                            assistantID: started.assistantMessageID)
        case let .saveError(_, message):
            return .saveError(message)
        case .turnStart, .turnDone, .toolWait, .exited, .refused, .turnSaved:
            return nil
        }
    }

    /// Find the watchtower CLI binary — bundled in .app or in PATH.
    private static func findCLI() throws -> String {
        if let path = Constants.findCLIPath() {
            return path
        }
        throw WatchtowerAIError.cliNotFound
    }
}

extension WatchtowerAIService {
    /// The app's environment for the `ai query` / `ai test` children: each
    /// serves the owner's own chat turn or connection test (#1886), so an
    /// inherited background marker never reaches them, nor an agent marker
    /// of the shell the app was started from (the CLI refuses an owner's
    /// chat turn under one, AGENT-07).
    static var ownerEnvironment: [String: String] {
        ownerEnvironment(from: Constants.appEnvironment())
    }

    static func ownerEnvironment(from base: [String: String]) -> [String: String] {
        CLIOrigin.owner.environment(Constants.withoutAgentMarkers(base))
    }

    /// `ownerEnvironment` with `extra` over it: one child's own entries
    /// (a connect run's socket and token).
    static func environment(
        merging extra: [String: String],
        base: [String: String] = Constants.appEnvironment()
    ) -> [String: String] {
        ownerEnvironment(from: base).merging(extra) { _, run in run }
    }
}

// MARK: - Process Handle

/// The `ai query` child of one stream. `terminate()` is sticky: one that
/// lands before `launch` (the consumer stopped while the CLI was looked up)
/// keeps the process from starting at all, and one that lands while it is
/// starting stops it as soon as it runs, so nothing runs on unread. The lock
/// guards the flag and the process only; `run()` and `terminate()` of the
/// child are called outside it, so a cancel never waits on a launch.
final class WatchtowerProcessHandle: @unchecked Sendable {
    private var process: Process?
    private var terminated = false
    private let lock = NSLock()

    /// Runs `process` unless the handle was terminated first; false then.
    func launch(_ process: Process) throws -> Bool {
        guard !lock.withLock({ terminated }) else { return false }
        try process.run()
        let stoppedMeanwhile = lock.withLock {
            self.process = process
            return terminated
        }
        if stoppedMeanwhile, process.isRunning { process.terminate() }
        return true
    }

    func terminate() {
        let running = lock.withLock {
            terminated = true
            return process
        }
        if let running, running.isRunning { running.terminate() }
    }
}

// MARK: - Errors

package enum WatchtowerAIError: LocalizedError {
    case cliNotFound
    case launchFailed(String)
    case exitCode(Int, String)
    case badResponse(String)
    case testFailed(String, provider: String, model: String)

    package var errorDescription: String? {
        switch self {
        case .cliNotFound:
            "Watchtower CLI not found in app bundle"
        case let .launchFailed(detail):
            "Couldn't start the Watchtower CLI: \(detail)"
        case let .exitCode(code, detail):
            "AI query failed (exit \(code)): \(detail)"
        case let .badResponse(detail):
            "Bad AI response: \(detail)"
        case let .testFailed(error, provider, model):
            "AI test failed (\(provider)/\(model)): \(error)"
        }
    }
}
