import Foundation

/// `EncryptionCLI` and `DatabaseRestoreCLI` over the real `watchtower`
/// binary (`ProcessCompactionCLI`'s pattern).
package struct ProcessEncryptionCLI: EncryptionCLI, DatabaseRestoreCLI {
    package enum Failure: Error, LocalizedError {
        case cliNotFound
        case timedOut
        case exited(Int32, detail: String)
        /// `db plaintext-copies` gave no answer line (`PlaintextCopiesCLI`).
        case copiesFailed(String)

        package var errorDescription: String? {
            switch self {
            case .cliNotFound: "the watchtower CLI was not found"
            case .timedOut: "db encrypt --check timed out after 30 s"
            case let .exited(status, detail): "db encrypt exited \(status): \(detail)"
            case let .copiesFailed(detail): detail
            }
        }
    }

    /// The phase line's name for the first export (cmd/db_encrypt.go).
    package static let encryptPhase = "encrypt"

    /// The `watchtower` binary; nil looks it up (`Constants.findCLIPath`) on
    /// every call. Tests pass a stub script.
    private let executablePath: String?
    /// How long a cancelled restore (a quit) has to exit on SIGTERM before
    /// SIGKILL.
    private let restoreKillGrace: Duration

    package init(executablePath: String? = nil, restoreKillGrace: Duration = DatabaseCompactionStep.quitGrace) {
        self.executablePath = executablePath
        self.restoreKillGrace = restoreKillGrace
    }

    /// Cancelling the calling task terminates the child (a quit during the
    /// check). A failing check prints a result line, whose `error` is the
    /// failure's detail when there is one.
    package func check() async throws -> EncryptionCheck {
        let process = try makeProcess(["db", "encrypt", "--check", "--json"])
        process.environment = await Constants.resolvedEnvironmentAsync()
        try Task.checkCancellation()
        let (output, timedOut) = await withTaskCancellationHandler {
            await ProcessPipes.run(process, timeout: .seconds(30))
        } onCancel: {
            if process.isRunning { process.terminate() }
        }
        try Task.checkCancellation()
        if timedOut { throw Failure.timedOut }
        let stdout = Data(output.stdout.utf8)
        guard output.exitCode == 0 else {
            let error = (try? decodeLastJSONLine(EncryptionRunOutput.self, from: stdout))?.error
            throw Failure.exited(output.exitCode, detail: error ?? CLILog.detail(output.stderr))
        }
        return try decodeLastJSONLine(EncryptionCheck.self, from: stdout)
    }

    package func startEncrypt(onPhase: @escaping @Sendable () -> Void) throws -> any CompactionChild {
        let process = try makeProcess(["db", "encrypt", "--if-due", "--json"])
        // `check()` ran first and resolved the login-shell environment, so
        // this never blocks the caller on the shell probe.
        process.environment = Constants.resolvedEnvironmentIfReady()
        return try ProcessLaunchStepChild(process) { name in
            if name == Self.encryptPhase { onPhase() }
        }
    }

    package func chatShutdown() async {
        await DaemonManager.chatShutdownBounded(cliPath: executablePath ?? DaemonManager.ownerCLIPath())
    }

    /// `db encrypt --restore-plaintext --json`, with no timeout: the restore
    /// reads the whole copy (`quick_check`), so it is never cut short by a
    /// clock. Cancelling the calling task (a quit) sends SIGTERM, then
    /// SIGKILL after `restoreKillGrace`, and returns once the child is gone:
    /// a restore cut short is resumed from its marker at the next launch
    /// (spec §6.3.1), and the cancellation throws. Every outcome prints its
    /// line (exit 0 restored; 1, 3, 5 and 6 a refusal); with no line the
    /// exit and stderr throw.
    package func restorePlaintext() async throws -> RestoreAnswer {
        let process = try makeProcess(["db", "encrypt", "--restore-plaintext", "--json"])
        process.environment = await Constants.resolvedEnvironmentAsync()
        try Task.checkCancellation()
        let grace = restoreKillGrace
        let output = await withTaskCancellationHandler {
            await ProcessPipes.run(process)
        } onCancel: {
            guard process.isRunning else { return }
            process.terminate()
            let pid = process.processIdentifier
            Task.detached {
                try? await Task.sleep(for: grace)
                if process.isRunning { Darwin.kill(pid, SIGKILL) }
            }
        }
        try Task.checkCancellation()
        do {
            return try decodeLastJSONLine(RestoreAnswer.self, from: Data(output.stdout.utf8))
        } catch {
            throw Failure.exited(output.exitCode, detail: CLILog.detail(output.stderr))
        }
    }

    func makeProcess(_ arguments: [String]) throws -> Process {
        guard let cliPath = executablePath ?? Constants.findCLIPath() else { throw Failure.cliNotFound }
        let process = Process()
        process.executableURL = URL(fileURLWithPath: cliPath)
        process.arguments = arguments
        return process
    }
}
