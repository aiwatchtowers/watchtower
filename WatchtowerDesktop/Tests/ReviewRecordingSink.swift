import WatchtowerCore
@testable import WatchtowerDesktop

/// Records the review lines `ReviewChangesModel` hands to the session and
/// answers each with `result`.
@MainActor
final class ReviewRecordingSink: ReviewLineSink {
    struct Line: Equatable {
        let text: String
        let key: SessionLineDelivery.LineKey
        let sessionID: Int64
    }

    var lines: [Line] = []
    var result: SessionLineDelivery.Delivery = .submitted
    /// What the session's lines left typed say in place of "press Return".
    var look: String?
    func lookFirst(_ sessionID: Int64) -> String? { look }
    /// The last line's later tries (a held line's retry).
    private(set) var onRetry: (@MainActor (SessionLineDelivery.Delivery) -> Void)?

    func deliverReviewLine(
        _ line: String,
        key: SessionLineDelivery.LineKey,
        sessionID: Int64,
        onRetry: @escaping @MainActor (SessionLineDelivery.Delivery) -> Void
    ) async -> SessionLineDelivery.Delivery {
        lines.append(Line(text: line, key: key, sessionID: sessionID))
        self.onRetry = onRetry
        return result
    }
}
