import Foundation

/// The process seam of the done notice's plaintext backups (spec §9):
/// `db plaintext-copies`, which reads file headers only and never opens the
/// database. Only Go deletes files.
package protocol PlaintextCopiesCLI: Sendable {
    /// `db plaintext-copies --json`; throws on spawn failure, timeout, a
    /// refusal line or undecodable output.
    func listCopies() async throws -> [PlaintextCopy]
    /// `db plaintext-copies --delete <names> --json`: its answer line on
    /// every outcome, refusals included; throws when there is no line.
    func deleteCopies(_ names: [String]) async throws -> PlaintextCopiesDeleteAnswer
}

extension ProcessEncryptionCLI: PlaintextCopiesCLI {
    package func listCopies() async throws -> [PlaintextCopy] {
        let output = try await runPlaintextCopies(["--json"])
        let stdout = Data(output.stdout.utf8)
        if let list = try? decodeLastJSONLine(PlaintextCopiesList.self, from: stdout) { return list.copies }
        let message = (try? decodeLastJSONLine(PlaintextCopiesDeleteAnswer.self, from: stdout))?.message
        throw Failure.copiesFailed(message ?? "db plaintext-copies exited \(output.exitCode): \(CLILog.detail(output.stderr))")
    }

    /// The names follow `--`, so a file name starting with "-" is never read
    /// as a flag.
    package func deleteCopies(_ names: [String]) async throws -> PlaintextCopiesDeleteAnswer {
        let output = try await runPlaintextCopies(["--delete", "--json", "--"] + names)
        do {
            return try decodeLastJSONLine(PlaintextCopiesDeleteAnswer.self, from: Data(output.stdout.utf8))
        } catch {
            throw Failure.copiesFailed("db plaintext-copies exited \(output.exitCode): \(CLILog.detail(output.stderr))")
        }
    }

    /// `db plaintext-copies <arguments>`, 60 s timeout: both calls only read
    /// headers or remove a few files.
    private func runPlaintextCopies(_ arguments: [String]) async throws -> ProcessOutput {
        let process = try makeProcess(["db", "plaintext-copies"] + arguments)
        process.environment = await Constants.resolvedEnvironmentAsync()
        let (output, timedOut) = await ProcessPipes.run(process, timeout: .seconds(60))
        if timedOut { throw Failure.copiesFailed("db plaintext-copies timed out after 60 s") }
        return output
    }
}
