import Foundation

/// Why a recovery verb did not succeed.
package enum RecoveryCLIError: Error, Equatable, Sendable {
    /// The CLI answered with its error line.
    case answer(RecoveryErrorAnswer)
    /// The CLI could not run, or ended without a result line: a sentence to
    /// show.
    case launch(String)

    /// The recovery command could not run because of `error` (O16, m9): its
    /// reason, the first line `CLIRunnerError.line` gives, wrapped in
    /// `DatabaseKeyCopy.recoveryCLIFailed(reason:)`. Every launch failure
    /// builds its sentence here, so one failure reads the same everywhere.
    package static func launchFailure(_ error: any Error) -> Self {
        .launch(DatabaseKeyCopy.recoveryCLIFailed(reason: CLIRunnerError.line(error)))
    }

    /// The sentence the sheet shows.
    package var message: String {
        switch self {
        case .answer(let answer): answer.message
        case .launch(let message): message
        }
    }
}

/// `watchtower db key recovery create|forget|unlock --json`, the only way the
/// Desktop acts on a recovery file: Go is the one writer and the one reader
/// of the secret (spec §5.8). The phrase reaches the CLI on its stdin, never
/// in argv or the environment. Throws `RecoveryCLIError`.
package protocol RecoveryCLI: Sendable {
    func create() async throws -> RecoveryCreateAnswer
    func forget() async throws -> RecoveryForgetAnswer
    func unlock(phrase: String) async throws -> RecoveryUnlockAnswer
}
