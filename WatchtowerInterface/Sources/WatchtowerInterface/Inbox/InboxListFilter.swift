/// What the Inbox list shows, as the "Inbox ⌄" / "All ▾" menu picks it
/// (Inbox redesign plan P1, P2). A card in a hidden folder (or under one) is
/// never listed, whatever the filter.
public enum InboxListFilter: Hashable, Sendable {
    /// The root's cards plus every waiting card of every shown folder (P1):
    /// the waiting group then equals the badge. A settled approval stays in
    /// Needs approval.
    case all
    /// The Needs approval folder's cards.
    case needsApproval
    /// Waiting for me's cards and the Messages stand-in, in any shown folder
    /// (P2). Not a folder.
    case waitingForMe
    /// One drawn folder's cards (a folder deeper than three levels is listed
    /// in its level-3 ancestor).
    case folder(Int64)
}
