import Foundation

/// The line about the Inbox's one-time clearing (quiet start spec §1.5,
/// screens 8 and 13), on top of the Inbox in every setup state: that it will
/// come and why its last try failed, then that it was done, until closed.
/// The Mac and the phone each keep their own `closedAt`.
public struct InboxFreshStartNotice: Equatable, Sendable {
    /// "The Inbox starts fresh in this version"; nil before the clearing.
    public let title: String?
    public let text: String
    /// Why the last try failed, and when the next one comes.
    public let failure: String?
    /// The moment to keep as `closedAt` when the owner closes the line; nil:
    /// it cannot be closed, the clearing is still to come.
    public let closes: Int64?

    public init(title: String?, text: String, failure: String?, closes: Int64?) {
        self.title = title
        self.text = text
        self.failure = failure
        self.closes = closes
    }

    /// The line for `setup`; nil when there is nothing to say. `closedAt` is
    /// the `fresh_start_at` this device closed it for, 0 for none: a later
    /// clearing (a restored backup) shows it again.
    public static func line(setup: FeedSetup, closedAt: Int64) -> Self? {
        switch setup.freshStart {
        case "pending":
            return Self(
                title: nil, text: TowerText.freshStartComing,
                failure: reason(setup.freshStartError).map(TowerText.freshStartFailed), closes: nil
            )
        case "done":
            guard setup.freshStartAt != closedAt else { return nil }
            return Self(
                title: TowerText.freshStartDoneTitle, text: TowerText.freshStartDoneText, failure: nil, closes: setup.freshStartAt
            )
        default:
            return nil
        }
    }

    /// The stored reason without its own full stop: the sentence adds one.
    private static func reason(_ error: String) -> String? {
        var text = error.trimmingCharacters(in: .whitespacesAndNewlines)
        while text.hasSuffix(".") { text.removeLast() }
        return text.isEmpty ? nil : text
    }
}
