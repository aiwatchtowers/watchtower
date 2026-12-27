import Foundation

// MARK: - CLIRunnerProtocol

/// Abstraction for shelling out to the watchtower CLI binary.
/// Conforming types run `watchtower <args>` and return stdout as Data.
/// Throws `CLIRunnerError` on non-zero exit or launch failure.
package protocol CLIRunnerProtocol {
    /// Runs `watchtower <args>` and returns its stdout as Data.
    /// Throws on nonzero exit or launch failure.
    func run(args: [String]) async throws -> Data
    /// `run(args:)` that gives up after `timeout` seconds (the child is
    /// terminated and the call throws `nonZeroExit(code: -1, …)`). Runners
    /// that cannot enforce it fall back to `run(args:)`.
    func run(args: [String], timeout: TimeInterval) async throws -> Data
    /// `run(args:)` with `stdin` written to the child's standard input (a
    /// payload too large or too structured for argv, such as
    /// `workbench columns --set -`).
    func run(args: [String], stdin: Data) async throws -> Data
    /// Commands with a partial-result envelope need stdout even on exit 1/3.
    func capture(args: [String], timeout: TimeInterval) async throws -> CLICapturedResult
    /// `capture` with `stdin` written to the child's standard input (an
    /// owner's text read from `-`, such as `watchman instruct --text-file -`).
    func capture(args: [String], stdin: Data, timeout: TimeInterval) async throws -> CLICapturedResult
    /// The one entry for a command that calls a model (`ModelCommands`):
    /// `origin` says who started it and has no default, so every call site
    /// decides. The generic entries above refuse a model command
    /// (`CLIRunnerError.modelCommandNeedsOrigin`). `.background` marks the
    /// child `WATCHTOWER_AI_ORIGIN=background`, which the CLI gates on the
    /// owner's background-AI answer (#1886).
    func runModel(args: [String], origin: CLIOrigin, timeout: TimeInterval?, stdin: Data?) async throws -> Data
    /// `capture` for a model command (`runModel`'s origin rule): stdout and
    /// the exit code even when the command fails, for a reply envelope a
    /// failure still prints.
    func captureModel(args: [String], origin: CLIOrigin, timeout: TimeInterval) async throws -> CLICapturedResult
}

/// Who started a model command the Desktop launches. Background = started by
/// a timer, a sync cycle or an event; not by the owner's own gesture.
package enum CLIOrigin: Sendable, Equatable {
    case owner
    case background

    package static let environmentKey = "WATCHTOWER_AI_ORIGIN"

    /// `base` with this origin's marker: `.background` sets it, `.owner`
    /// removes one the app may have inherited.
    package func environment(_ base: [String: String]) -> [String: String] {
        var env = base
        env[Self.environmentKey] = self == .background ? "background" : nil
        return env
    }
}

package struct CLICapturedResult: Sendable {
    package let stdout: Data
    package let exitCode: Int32
    package let stderr: String

    package init(stdout: Data, exitCode: Int32, stderr: String = "") {
        self.stdout = stdout
        self.exitCode = exitCode
        self.stderr = stderr
    }
}

extension CLIRunnerProtocol {
    package func capture(args: [String], timeout: TimeInterval) async throws -> CLICapturedResult {
        do {
            let data = try await run(args: args, timeout: timeout)
            return CLICapturedResult(stdout: data, exitCode: 0)
        } catch let CLIRunnerError.nonZeroExit(code, stderr) {
            return CLICapturedResult(stdout: Data(), exitCode: code, stderr: stderr)
        }
    }
    package func run(args: [String], timeout: TimeInterval) async throws -> Data {
        try await run(args: args)
    }

    /// A runner that cannot feed stdin refuses rather than run the command
    /// without its input.
    package func run(args: [String], stdin: Data) async throws -> Data {
        throw CLIRunnerError.launchFailed(underlying: CocoaError(.featureUnsupported))
    }

    /// Through `run(args:stdin:)`: no timeout, and a failure keeps its exit
    /// code and stderr but not its stdout (`ProcessCLIRunner` keeps all
    /// three and enforces the timeout).
    package func capture(args: [String], stdin: Data, timeout: TimeInterval) async throws -> CLICapturedResult {
        do {
            let data = try await run(args: args, stdin: stdin)
            return CLICapturedResult(stdout: data, exitCode: 0)
        } catch let CLIRunnerError.nonZeroExit(code, stderr) {
            return CLICapturedResult(stdout: Data(), exitCode: code, stderr: stderr)
        }
    }

    // No default `runModel(args:origin:timeout:stdin:)` here: every
    // production runner implements it. Test doubles get one from
    // `WatchtowerTestSupport` (`CLIRunnerTestDefaults.swift`).

    /// `runModel` with no timeout and no stdin.
    package func runModel(args: [String], origin: CLIOrigin) async throws -> Data {
        try await runModel(args: args, origin: origin, timeout: nil, stdin: nil)
    }

    /// Through `runModel`, so the origin is never dropped; a failure keeps
    /// its exit code and stderr but not its stdout (`ProcessCLIRunner` keeps
    /// all three).
    package func captureModel(args: [String], origin: CLIOrigin, timeout: TimeInterval) async throws -> CLICapturedResult {
        do {
            let data = try await runModel(args: args, origin: origin, timeout: timeout, stdin: nil)
            return CLICapturedResult(stdout: data, exitCode: 0)
        } catch let CLIRunnerError.nonZeroExit(code, stderr) {
            return CLICapturedResult(stdout: Data(), exitCode: code, stderr: stderr)
        }
    }
}

// MARK: - CLIRunnerError

package enum CLIRunnerError: LocalizedError {
    case binaryNotFound
    case launchFailed(underlying: Error)
    case nonZeroExit(code: Int32, stderr: String)
    /// A model command (its path) reached a generic entry: it launches only
    /// through `runModel(args:origin:…)`.
    case modelCommandNeedsOrigin(String)

    /// Go's `aiconsent.ErrPaused` text, as a refused CLI prints it.
    package static let backgroundAIPausedText = "Background AI is paused"

    /// The CLI refused a background model call because background AI is
    /// paused (`aiconsent.ErrPaused`): no model ran.
    package var isBackgroundAIPaused: Bool {
        if case let .nonZeroExit(_, stderr) = self { return stderr.contains(Self.backgroundAIPausedText) }
        return false
    }

    /// Go's reasons (`localonly.Reason`) why work kept on this Mac cannot run
    /// now, as the CLI prints them.
    package static let localWaitTexts = [
        "Local AI is turned off by your organization",
        "Local model's context is too small",
        "Local server gives no valid answer",
        "Local server is slow to answer",
        "Local server isn't running",
        "Model isn't installed",
        "Server or model isn't on this Mac",
        "The local model couldn't be loaded",
        "The local model is back. Try again.",
        "The local model is busy",
        "The local model takes no images",
        "Waiting for power",
        "Watchtower can't open the local model's lock file",
        "Watchtower's settings can't be read"
    ]

    /// The reason a command that needs the local model failed with: its last
    /// line, after any log lines, so an excerpt of stderr can miss it.
    package var localWaitReason: String? {
        guard case let .nonZeroExit(_, stderr) = self,
              let last = stderr.split(whereSeparator: \.isNewline).last.map(String.init) else { return nil }
        return Self.localWaitTexts.contains(last) ? last : nil
    }

    /// One line for an error line on screen: the first line the CLI wrote,
    /// else its exit code; for any other error, its description's first line.
    package static func line(_ error: Error) -> String {
        if let reason = (error as? Self)?.localWaitReason { return reason }
        guard case let Self.nonZeroExit(code, stderr) = error else {
            let text = error.localizedDescription
            return text.split(whereSeparator: \.isNewline).first.map(String.init) ?? text
        }
        return stderr.split(whereSeparator: \.isNewline).first.map(String.init)
            ?? (code == -1 ? "timed out" : "exit code \(code)")
    }

    /// Throws `modelCommandNeedsOrigin` when `args` run a model command.
    package static func refuseModelCommand(_ args: [String]) throws {
        if let path = ModelCommands.match(args) { throw modelCommandNeedsOrigin(path) }
    }

    package var errorDescription: String? {
        if let localWaitReason { return localWaitReason }
        switch self {
        case .binaryNotFound:
            return "watchtower binary not found. Make sure it is installed and in your PATH."
        case .launchFailed(let err):
            return "Failed to launch watchtower: \(err.localizedDescription)"
        case let .nonZeroExit(code, stderr):
            let detail = stderr.isEmpty ? "exit \(code)" : stderr.prefix(300).description
            return "watchtower exited with error: \(detail)"
        case .modelCommandNeedsOrigin(let path):
            return "watchtower \(path) calls a model and must be launched with an origin (runModel)"
        }
    }
}

// MARK: - CLILog

/// Log lines for a CLI invocation, shared by `ProcessCLIRunner` and by the
/// ad-hoc `Process` wrappers that predate it (`CatchUpViewModel`), so a CLI
/// failure leaves the same trace whichever wrapper ran it.
///
/// House logging style is a plain tagged `print` — this codebase has no OSLog
/// facility and this is not the place to introduce one.
package enum CLILog {
    /// Longest stderr excerpt a log line carries — the same bound
    /// `CLIRunnerError.errorDescription` already applies to the same text, so a
    /// runaway child cannot flood the log.
    package static let stderrLimit = 300

    /// A log-safe rendering of an invocation: the leading subcommand path (at
    /// most two tokens) plus flag NAMES, never flag values.
    ///
    /// Secrets are kept off argv by contract (QC-03,
    /// `docs/inventory/quick-connections.md`), but ordinary arguments still
    /// carry free text — a feedback comment, a regen correction, a file path —
    /// which has no business in a log file.
    package static func label(_ args: [String]) -> String {
        let subcommand = args.prefix { !$0.hasPrefix("-") }.prefix(2)
        // `--flag=value` carries its value in the same token: keep the name only.
        let flags = args.filter { $0.hasPrefix("-") }
            .map { String($0.split(separator: "=", maxSplits: 1)[0]) }
        return (Array(subcommand) + flags).joined(separator: " ")
    }

    /// The bounded stderr excerpt a log line carries.
    package static func detail(_ stderr: String) -> String {
        let trimmed = stderr.trimmingCharacters(in: .whitespacesAndNewlines)
        return trimmed.count <= stderrLimit ? trimmed : String(trimmed.prefix(stderrLimit)) + "…"
    }

    /// Logs a CLI call that failed. The thrown error alone is not enough: every
    /// caller turns it into one line of UI text that the next reload replaces,
    /// so a crash leaves no trace to diagnose afterwards.
    package static func failure(args: [String], exitCode: Int32, stderr: String) {
        print("[CLI] \(label(args)) failed (exit \(exitCode)): \(detail(stderr))")
    }

    /// Logs a call that SUCCEEDED while writing to stderr — the degradation
    /// warnings of the exit-0 envelope family (`recap_ok`, `segments_ok`,
    /// `connections add`'s non-claude-provider notice). Dropping those on the
    /// floor is the gap the Swift conventions already name
    /// (`docs/review/review-rules.md`, "Go ↔ Swift dual-path contracts").
    /// Silent when the child wrote nothing.
    package static func warning(args: [String], stderr: String) {
        let text = detail(stderr)
        guard !text.isEmpty else { return }
        print("[CLI] \(label(args)) exited 0 with stderr: \(text)")
    }
}

// MARK: - ProcessCLIRunner

/// Production implementation that launches the `watchtower` binary via `Process`.
package struct ProcessCLIRunner: CLIRunnerProtocol {
    /// Absolute path to the watchtower binary.
    package let binaryPath: String
    /// Where a failed run is logged: `CLILog.failure`, unless the caller logs
    /// its own failures (`quiet()`).
    private let logFailure: @Sendable (_ args: [String], _ exitCode: Int32, _ stderr: String) -> Void
    /// Where a run that ended well with words on stderr is logged.
    private let logWarning: @Sendable (_ args: [String], _ stderr: String) -> Void

    package init(
        binaryPath: String,
        logWarning: @escaping @Sendable (_ args: [String], _ stderr: String) -> Void
            = { CLILog.warning(args: $0, stderr: $1) },
        logFailure: @escaping @Sendable (_ args: [String], _ exitCode: Int32, _ stderr: String) -> Void
            = { CLILog.failure(args: $0, exitCode: $1, stderr: $2) }
    ) {
        self.binaryPath = binaryPath
        self.logWarning = logWarning
        self.logFailure = logFailure
    }

    /// This runner without the `CLILog` failure line, for a caller that logs
    /// its own failure once (a section re-reading every few seconds).
    package func quiet() -> Self {
        Self(binaryPath: binaryPath, logWarning: logWarning) { _, _, _ in }
    }

    /// This runner with `note` in its log lines in place of what the CLI
    /// wrote, for a call whose stderr may hold a name that must stay out of
    /// the log. The error it throws still carries the CLI's words.
    package func logging(only note: String) -> Self {
        Self(
            binaryPath: binaryPath,
            logWarning: { [logWarning] args, stderr in logWarning(args, stderr.isEmpty ? "" : note) },
            logFailure: { [logFailure] args, code, _ in logFailure(args, code, note) })
    }

    /// Creates a runner resolving the binary via `Constants.findCLIPath()`.
    /// Returns nil when the binary cannot be found.
    package static func makeDefault() -> Self? {
        guard let path = Constants.findCLIPath() else { return nil }
        return Self(binaryPath: path)
    }

    package func run(args: [String]) async throws -> Data {
        try await run(args: args, stdin: nil, timeout: nil)
    }

    package func run(args: [String], stdin: Data) async throws -> Data {
        try await run(args: args, stdin: stdin, timeout: nil)
    }

    package func runModel(
        args: [String], origin: CLIOrigin, timeout: TimeInterval?, stdin: Data?
    ) async throws -> Data {
        let environment = origin.environment(await Constants.resolvedEnvironmentAsync())
        return try await launch(args: args, environment: environment, stdin: stdin, timeout: timeout)
    }

    /// `run(args:)` with the child's whole environment given: a caller that
    /// must keep a variable of the app's own environment from the child
    /// (session cleanup drops `WATCHTOWER_TERMINAL_SESSION_ID`) passes the
    /// environment it built. `stdin`, when given, is written to the child's
    /// standard input and closed (`ProcessPipes.feed`).
    package func run(args: [String], environment: [String: String], stdin: Data? = nil) async throws -> Data {
        try CLIRunnerError.refuseModelCommand(args)
        return try await launch(args: args, environment: environment, stdin: stdin, timeout: nil)
    }

    package func run(args: [String], timeout: TimeInterval) async throws -> Data {
        try await run(args: args, stdin: nil, timeout: timeout)
    }

    package func capture(args: [String], timeout: TimeInterval) async throws -> CLICapturedResult {
        try CLIRunnerError.refuseModelCommand(args)
        return try await capture(
            args: args, environment: await Constants.resolvedEnvironmentAsync(), stdin: nil, timeout: timeout)
    }

    package func capture(args: [String], stdin: Data, timeout: TimeInterval) async throws -> CLICapturedResult {
        try CLIRunnerError.refuseModelCommand(args)
        return try await capture(
            args: args, environment: await Constants.resolvedEnvironmentAsync(), stdin: stdin, timeout: timeout)
    }

    package func captureModel(
        args: [String], origin: CLIOrigin, timeout: TimeInterval
    ) async throws -> CLICapturedResult {
        let environment = origin.environment(await Constants.resolvedEnvironmentAsync())
        return try await capture(args: args, environment: environment, stdin: nil, timeout: timeout)
    }

    package func capture(
        args: [String], environment: [String: String], timeout: TimeInterval
    ) async throws -> CLICapturedResult {
        try CLIRunnerError.refuseModelCommand(args)
        return try await capture(args: args, environment: environment, stdin: nil, timeout: timeout)
    }

    /// `capture` with the child's whole environment and `stdin` given: a
    /// secret on stdin (`RecoveryCLIRunner`'s phrase) with the environment
    /// the caller built. Never for a model command.
    package func capture(
        args: [String], environment: [String: String], stdin: Data, timeout: TimeInterval
    ) async throws -> CLICapturedResult {
        try CLIRunnerError.refuseModelCommand(args)
        return try await capture(
            args: args, environment: environment, stdin: Optional(stdin), timeout: Optional(timeout))
    }

    /// The generic entries' shared path: a model command is refused before
    /// the environment is resolved or a process built.
    private func run(args: [String], stdin: Data?, timeout: TimeInterval?) async throws -> Data {
        try CLIRunnerError.refuseModelCommand(args)
        return try await launch(
            args: args, environment: await Constants.resolvedEnvironmentAsync(), stdin: stdin, timeout: timeout)
    }

    /// The one launch path, unguarded (callers check): `stdin` fed and closed
    /// when given, the child terminated after `timeout` seconds when given.
    private func launch(
        args: [String], environment: [String: String], stdin: Data?, timeout: TimeInterval?
    ) async throws -> Data {
        let result = try await capture(args: args, environment: environment, stdin: stdin, timeout: timeout)
        if result.exitCode != 0 {
            throw CLIRunnerError.nonZeroExit(code: result.exitCode, stderr: result.stderr)
        }
        return result.stdout
    }

    private func capture(
        args: [String], environment: [String: String], stdin: Data?, timeout: TimeInterval?
    ) async throws -> CLICapturedResult {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: binaryPath)
        process.arguments = args
        process.environment = environment
        process.currentDirectoryURL = Constants.processWorkingDirectory()

        let stdoutPipe = Pipe()
        let stderrPipe = Pipe()
        process.standardOutput = stdoutPipe
        process.standardError = stderrPipe
        let stdinPipe = stdin.map { _ in Pipe() }
        if let stdinPipe { process.standardInput = stdinPipe }

        do {
            try process.run()
            // A command the Desktop starts is the owner's (AGENT-07, board
            // #568): its owner-only gesture is confirmed without a window.
            // Registered before the drains below start: the AGENT-07 guard
            // (`processRunnerRegistersOwnerLaunch`) relies on that order.
            OwnerConfirmGrants.shared.register(args, pid: process.processIdentifier)
        } catch {
            // The binary store mid-replace, or a copy that lost its exec bit:
            // ~30 call sites turn this into one line of UI and nothing else.
            logFailure(args, -1, error.localizedDescription)
            throw CLIRunnerError.launchFailed(underlying: error)
        }

        // Terminate the subprocess if the awaiting Task is cancelled (the user
        // pressed Cancel in the extraction capsule). `readDataToEndOfFile` /
        // `waitUntilExit` run on threads of their own (never the main actor, never the
        // Swift-concurrency pool — see `ProcessPipes`); terminate() from the
        // cancel handler unblocks both reads.
        //
        // SB3: stdout and stderr MUST be drained concurrently, not
        // sequentially. A child that fills the stderr pipe (macOS's default
        // pipe buffer is 64 KiB) before it finishes writing stdout blocks on
        // the write syscall until something reads stderr — if we're still
        // parked in `readDataToEndOfFile()` on stdout at that point, both
        // sides wait forever.
        let deadline = timeout.map { RunDeadline(process: process, after: $0) }
        defer { deadline?.cancel() }
        return try await withTaskCancellationHandler {
            let stdoutRead = ProcessPipes.drain(stdoutPipe)
            let stderrRead = ProcessPipes.drain(stderrPipe)
            if let stdin, let stdinPipe { ProcessPipes.feed(stdinPipe, stdin) }
            let stdoutData = await stdoutRead.value
            let stderrData = await stderrRead.value
            await ProcessPipes.offPool { process.waitUntilExit() }
            OwnerConfirmGrants.shared.revoke(pid: process.processIdentifier)

            if Task.isCancelled {
                throw CancellationError()
            }
            if let deadline, deadline.fired, process.terminationReason == .uncaughtSignal {
                let note = "timed out after \(Int(timeout ?? 0)) s"
                logFailure(args, -1, note)
                throw CLIRunnerError.nonZeroExit(code: -1, stderr: note)
            }
            let exitCode = process.terminationStatus
            let stderr = String(data: stderrData, encoding: .utf8)?
                .trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
            if exitCode != 0 {
                logFailure(args, exitCode, stderr)
            } else {
                logWarning(args, stderr)
            }
            // Exit 0 with stderr is a warning the child wanted heard; without
            // this it was read off the pipe and dropped on the floor.
            return CLICapturedResult(stdout: stdoutData, exitCode: exitCode, stderr: stderr)
        } onCancel: {
            process.terminate()
        }
    }
}

/// Terminates a child that outlives its deadline and remembers it did.
private final class RunDeadline: @unchecked Sendable {
    private let lock = NSLock()
    private var didFire = false
    private var task: Task<Void, Never>?

    init(process: Process, after seconds: TimeInterval) {
        task = Task { [weak self] in
            try? await Task.sleep(nanoseconds: UInt64(max(0, seconds) * 1_000_000_000))
            guard !Task.isCancelled, let self else { return }
            lock.lock()
            didFire = true
            lock.unlock()
            process.terminate()
        }
    }

    var fired: Bool {
        lock.lock()
        defer { lock.unlock() }
        return didFire
    }

    func cancel() { task?.cancel() }
}
