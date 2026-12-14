import Foundation

/// Maps an embedded chat's failure (a thrown `ai query` error or the
/// provider's own `error` line) onto the main chat's error codes, so the row
/// renders the same card — a short hint by kind (`ChatErrorPresentation`)
/// over the real text, which is always kept.
package enum EmbeddedChatErrorClassifier {
    package struct Failure: Equatable, Sendable {
        package let code: ChatErrorCode?
        package let message: String
        /// Whether rerunning the turn can help — false for a local storage
        /// failure, where Retry would only repeat a costly AI turn.
        package let retryable: Bool

        package init(code: ChatErrorCode?, message: String, retryable: Bool = true) {
            self.code = code
            self.message = message
            self.retryable = retryable
        }
    }

    /// What a send refused by the Tune chat's turn lock says (reason
    /// `conversation_busy` on code `internal`: another device's turn holds
    /// the conversation); the owner's text goes back to the composer.
    package static let busySentence = "A reply is already running in this chat. Wait for it or stop it."
    package static let busyReason = "conversation_busy"

    /// A composed Retry refused because a newer reply is in the
    /// conversation (`--expect-reply`, checked under the turn lock): reason
    /// `stale_retry` on code `internal`. Nothing was written.
    package static let staleRetryReason = "stale_retry"
    package static let staleRetrySentence = "A newer reply is in this chat, so this Retry no longer applies."

    /// The same refusal for a Retry of a Watchman check-in's reply once a row follows it (#3048): handled alike.
    package static let checkinStaleReason = "checkin_stale"

    package static func isStaleRetry(_ error: Error) -> Bool {
        guard let failure = error as? ChatSessionError else { return false }
        return failure.code == .internalError
            && (failure.reason == staleRetryReason || failure.reason == checkinStaleReason)
    }

    /// A turn refused because a file of its draft is no longer attached
    /// (swept or discarded elsewhere): reason `attachment_missing` on code
    /// `internal`. Nothing was written (#3001).
    package static let attachmentMissingReason = "attachment_missing"

    package static func isAttachmentMissing(_ error: Error) -> Bool {
        guard let failure = error as? ChatSessionError else { return false }
        return failure.code == .internalError && failure.reason == attachmentMissingReason
    }

    /// A refusal because another turn holds the conversation: reason
    /// `conversation_busy` on code `internal` (no v2 code of its own).
    package static func isBusy(_ error: Error) -> Bool {
        guard let failure = error as? ChatSessionError else { return false }
        return failure.code == .internalError && failure.reason == busyReason
    }

    package static func classify(_ error: Error) -> Failure {
        if isBusy(error) {
            return Failure(code: .internalError, message: busySentence, retryable: true)
        }
        if let failure = error as? ChatSessionError {
            var code = ChatErrorCode(rawValue: failure.persistenceCode) ?? failure.code
            // `ai query --events v2` reports a refusal before the run (config,
            // tools) as `internal`: its text may still say what kind it is.
            if code == .internalError, let byText = classify(message: failure.message).code { code = byText }
            return Failure(code: code, message: failure.message,
                           retryable: failure.retryable && code != .quotaExhausted)
        }
        if let aiError = error as? WatchtowerAIError {
            switch aiError {
            case .cliNotFound, .launchFailed:
                return Failure(code: .providerUnavailable, message: aiError.localizedDescription)
            case let .exitCode(_, detail):
                // The description keeps the exit code next to the provider's text.
                return Failure(code: classify(message: detail).code, message: aiError.localizedDescription)
            case .badResponse, .testFailed:
                return classify(message: aiError.localizedDescription)
            }
        }
        return classify(message: error.localizedDescription)
    }

    /// The provider's own text (an `error` line, a stderr tail).
    package static func classify(message: String) -> Failure {
        let lowered = message.lowercased()
        let code: ChatErrorCode?
        if authPhrases.contains(where: lowered.contains) || containsWord("401", in: lowered) {
            code = .auth
        } else if lowered.contains("rate limit") || lowered.contains("rate_limit") || containsWord("429", in: lowered) {
            code = .rateLimit
        } else {
            code = nil
        }
        return Failure(code: code, message: message)
    }

    private static let authPhrases = [
        "not logged in", "please log in", "login required", "/login", "unauthorized",
        "invalid api key", "invalid x-api-key", "authentication failed", "authentication_error"
    ]

    /// `code` as a standalone number ("HTTP 429", "status: 401"), never as
    /// part of a longer one ("14290 tokens").
    private static func containsWord(_ code: String, in text: String) -> Bool {
        text.range(of: "(^|[^0-9])\(code)([^0-9]|$)", options: .regularExpression) != nil
    }
}
