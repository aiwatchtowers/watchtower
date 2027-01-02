/// Why a merge waits for the owner when the project's setting alone would leave it to Watchman (`reason` on a merge
/// card): one copy of the words for the Mac's journal and the phone's merge cards.
public enum WatchmanMergeReason {
    /// The owner wrote in a session of the work after the review (Go's `db.OwnerMergeWrote`).
    public static let ownerWrote = "owner_wrote"

    /// The card's second sentence; nil (today's sentence) without a reason, or with one this app does not know.
    public static func sentence(_ reason: String, isTask: Bool, base: String) -> String? {
        guard reason == ownerWrote else { return nil }
        return isTask
            ? "You wrote after the review, so merging it into \(base) is yours:"
            : "You wrote after the review, so merging into \(base) is yours."
    }
}
