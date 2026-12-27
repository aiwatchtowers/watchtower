import Foundation

/// `watchtower db key recovery create --json`'s success line
/// (`cmd/db_key_recovery.go`). `phrase` is shown once and never stored.
package struct RecoveryCreateAnswer: Decodable, Equatable, Sendable {
    package let ok: Bool
    package let phrase: String
    /// RFC 3339 UTC.
    package let createdAt: String
    /// A recovery file was there before; its phrase no longer opens it.
    package let replaced: Bool

    package init(ok: Bool, phrase: String, createdAt: String, replaced: Bool) {
        self.ok = ok
        self.phrase = phrase
        self.createdAt = createdAt
        self.replaced = replaced
    }

    enum CodingKeys: String, CodingKey {
        case ok, phrase
        case createdAt = "created_at"
        case replaced
    }
}

/// `… recovery unlock --json`'s success line.
package struct RecoveryUnlockAnswer: Decodable, Equatable, Sendable {
    package let ok: Bool
    /// Another process (or an earlier run) unlocked first: nothing was done.
    package let alreadyUnlocked: Bool

    package init(ok: Bool, alreadyUnlocked: Bool) {
        self.ok = ok
        self.alreadyUnlocked = alreadyUnlocked
    }

    enum CodingKeys: String, CodingKey {
        case ok
        case alreadyUnlocked = "already_unlocked"
    }
}

/// `… recovery forget --json`'s success line.
package struct RecoveryForgetAnswer: Decodable, Equatable, Sendable {
    package let ok: Bool
    /// False when there was no file to remove.
    package let removed: Bool

    package init(ok: Bool, removed: Bool) {
        self.ok = ok
        self.removed = removed
    }
}

/// A recovery verb's refusal or failure code (`classifyRecoveryError`,
/// `cmd/db_key_recovery.go`, and the key codes of `cmd/dbkey_errors.go`).
package enum RecoveryErrorCode: String, Decodable, Equatable, Sendable, CaseIterable {
    case wrongPhrase = "wrong_phrase"
    case notAPhrase = "not_a_phrase"
    case recoveryMissing = "recovery_missing"
    case recoveryCorrupt = "recovery_corrupt"
    case otherKey = "other_key"
    case notNeeded = "not_needed"
    case busy
    case noTerminal = "no_terminal"
    case refusedUnderAgent = "refused_under_agent"
    case locked
    case keyMissing = "key_missing"
    case noEntitlement = "no_entitlement"
    case keychain
    case sidecarCorrupt = "sidecar_corrupt"
    /// Others can read or replace `dbkey.dev` (Go's
    /// `dbkey.ErrKeyFileExposed`).
    case keyFileExposed = "key_file_exposed"
    /// The key on this Mac loads but does not open the database: a phrase
    /// cannot help (Go's `dbkey.ErrLoadedKeyWrong`).
    case wrongKey = "wrong_key"
    case noKeySource = "no_key_source"
    case failed
    /// Any code this build does not know.
    case unknown

    package init(from decoder: Decoder) throws {
        let raw = try decoder.singleValueContainer().decode(String.self)
        self = Self(rawValue: raw) ?? .unknown
    }
}

/// A recovery verb's `{"ok":false,"error":"<code>","message":"…"}` line. The
/// message is the sentence to show; it never carries the phrase.
package struct RecoveryErrorAnswer: Decodable, Equatable, Sendable {
    package let ok: Bool
    package let error: RecoveryErrorCode
    package let message: String

    package init(error: RecoveryErrorCode, message: String) {
        ok = false
        self.error = error
        self.message = message
    }
}

/// Reads a recovery verb's result: the last non-empty stdout line, which is
/// the success line `T` or an error line. Anything else (no line, a line
/// that is neither) is `.launch` with stderr or the exit code, never a
/// success.
package enum RecoveryAnswerLine {
    package static func decode<T: Decodable>(
        _ type: T.Type, stdout: Data, exitCode: Int32, stderr: String
    ) -> Result<T, RecoveryCLIError> {
        let line = (String(bytes: stdout, encoding: .utf8) ?? "")
            .split(whereSeparator: \.isNewline)
            .last { !$0.trimmingCharacters(in: .whitespaces).isEmpty }
        let decoder = JSONDecoder()
        if let line {
            let data = Data(line.utf8)
            if let failure = try? decoder.decode(RecoveryErrorAnswer.self, from: data), !failure.ok {
                return .failure(.answer(failure))
            }
            if exitCode == 0, let answer = try? decoder.decode(T.self, from: data) {
                return .success(answer)
            }
        }
        let detail = stderr.trimmingCharacters(in: .whitespacesAndNewlines)
        return .failure(.launch(detail.isEmpty
            ? "Watchtower couldn't finish (exit code \(exitCode))."
            : "Watchtower couldn't finish: \(detail)"))
    }
}
