import Foundation
import WatchtowerCore

/// `watchtower db key recovery <verb> --json` through the CLI (spec §5.8):
/// Go writes and reads the secret, Swift only runs the verbs. For `unlock`
/// the phrase goes to the child's stdin (`--phrase-stdin`) with a newline,
/// and the pipe is closed; it is never in argv or the environment, and never
/// logged (`CLILog` logs flag names and the CLI's stderr, which never carries
/// the phrase). The result is the last stdout line (`RecoveryAnswerLine`).
struct RecoveryCLIRunner: RecoveryCLI {
    /// The unlock's derivation takes about a second; the rest is a wait for
    /// `dbkey.lock`, which the CLI bounds itself.
    static let timeout: TimeInterval = 60

    let binaryPath: String
    /// The child's environment.
    let environment: @Sendable () async -> [String: String]

    /// Over the installed CLI and the app's resolved environment; nil when
    /// no CLI is found.
    static func makeDefault() -> Self? {
        guard let path = Constants.findCLIPath() else { return nil }
        return Self(binaryPath: path) { await Constants.resolvedEnvironmentAsync() }
    }

    func create() async throws -> RecoveryCreateAnswer {
        try await run(verb: ["create"], stdin: nil)
    }

    func forget() async throws -> RecoveryForgetAnswer {
        try await run(verb: ["forget"], stdin: nil)
    }

    func unlock(phrase: String) async throws -> RecoveryUnlockAnswer {
        try await run(verb: ["unlock", "--phrase-stdin"], stdin: Data((phrase + "\n").utf8))
    }

    private func run<Answer: Decodable>(verb: [String], stdin: Data?) async throws -> Answer {
        let args = ["db", "key", "recovery"] + verb + ["--json"]
        let runner = ProcessCLIRunner(binaryPath: binaryPath)
        let env = await environment()
        let result: CLICapturedResult
        do {
            if let stdin {
                result = try await runner.capture(args: args, environment: env, stdin: stdin, timeout: Self.timeout)
            } else {
                result = try await runner.capture(args: args, environment: env, timeout: Self.timeout)
            }
        } catch {
            throw RecoveryCLIError.launch("Watchtower couldn't run its watchtower command: \(CLIRunnerError.line(error))")
        }
        let answer = RecoveryAnswerLine.decode(
            Answer.self, stdout: result.stdout, exitCode: result.exitCode, stderr: result.stderr
        )
        return try answer.get()
    }
}
