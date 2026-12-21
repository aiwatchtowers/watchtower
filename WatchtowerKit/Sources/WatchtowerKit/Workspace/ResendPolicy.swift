import Foundation

/// What the phone does with a write refused `not_holder` (spec §6.4, plan Task 28; Go `api.CodeNotHolder`): the
/// hub it went to lost the lease, and a `not_holder` refusal writes nothing — no row, no ledger entry — so the
/// write is sent again, once, to the hub holding the lease now, as a new outbox row of that hub with that hub's own
/// next `action_seq` (`action_seq` counts per hub; the old one means nothing there).
///
/// `triedHubIDs` is the glue's durable fact, not memory: the hubs the write has gone to, read from the outbox rows
/// keyed by the original action id (the original row first, then its resend). So a crash between enqueueing the
/// resend and settling the original never sends it twice, and a refusal of the resend is matched to the same list.
///
/// A lease read that has no holder yet, or still names a hub already tried (a hand-back between release and take,
/// a read older than the refusal, an idle release nobody has retaken yet — the next hub to wake takes it), or a
/// zone read that failed (`.unavailable`: the refusal itself proves a lease exists) answers `.recheckLease`: the act
/// stays pending, the glue reads the lease again and decides again. The policy bounds that wait itself: past the
/// overlay's expiry (`AOHOverlayMatcher.expiry` after the tap) it answers `.settle`, so the act fails visibly, as
/// today. Only positive evidence of no workspace (a gone zone, a `removed/` record, a zone with no lease) settles
/// at once, as main does.
///
/// While the phone waits for an epoch's keybox the last lease it opened may name a hub that has lost the lease in
/// the new epoch, so the one resend is not spent on it: the act rechecks until the key opens the current lease.
public enum AOHResendPolicy {
    /// The tower's refusal code (`RefusalCode.notHolder` in the generated interface).
    public static let notHolderCode = "not_holder"

    public enum Decision: Equatable, Sendable {
        /// Enqueue the write again in this hub's outbox, with that hub's next `action_seq`.
        case resend(toHubID: String)
        /// Keep the act pending; read the lease again and decide again.
        case recheckLease
        /// Settle the original as today: its refusal shows, with Retry where today's row has one.
        case settle
    }

    /// `refusalCode`: the code the last hub in `triedHubIDs` refused the write with. `createdAt`: the tap.
    public static func decide(
        refusalCode: String, triedHubIDs: [String], workspace: AOHWorkspace, createdAt: Date, now: Date
    ) -> Decision {
        guard refusalCode == notHolderCode, triedHubIDs.count == 1,
              now < createdAt.addingTimeInterval(AOHOverlayMatcher.expiry)
        else { return .settle } // past the expiry the act has failed visibly: never resent after that
        if !workspace.isAwaitingZoneRead, case .singleHub = workspace.mode { return .settle }
        if workspace.isWaitingForKey { return .recheckLease }
        if let holder = workspace.holderHubID, !triedHubIDs.contains(holder) { return .resend(toHubID: holder) }
        return .recheckLease
    }
}
