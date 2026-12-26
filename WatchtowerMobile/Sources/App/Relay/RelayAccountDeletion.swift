import Foundation
import Observation
import os
import WatchtowerHostedRelay
import WatchtowerSync

/// A Mac on the deletion's list: its relay device id and the name the owner knows it by.
struct RelayDeletionMac: Equatable, Sendable {
    let relayID: String
    let name: String
}

/// Every Mac on one read of the iCloud account (`RelayDeletionTowers.split`): the relay-only ones, the names of the
/// others, and the account that read gave (nil: not read, `.some(nil)`: none or unreadable), which the wipe hands to
/// its lapse so both count the same Macs (F6).
struct RelayDeletionSplit {
    let relayOnly: [RelayDeletionMac]
    let onICloud: [String]
    let account: String??
}

/// The Macs' side, implemented over LinkHost and LinkingViewModel.
@MainActor protocol RelayDeletionTowers: AnyObject {
    /// The Macs linked over the relay alone: on a relay route with no iCloud route this phone's iCloud account opens
    /// (one it cannot read opens none).
    func relayOnlyMacs() async -> [RelayDeletionMac]
    /// Every Mac, on one read of the iCloud account: the relay-only ones, and the names of the others (with an iCloud
    /// route, some of them on the relay now). The relay knows the others by no id the deletion uses: they are never
    /// told, never unlinked, they lapse. A Mac is in one list only.
    func split() async -> RelayDeletionSplit
    /// The Macs with one of `relayIDs` as their relay id, on whichever route they are now and however their iCloud route
    /// reads (the marker's confirmed and told Macs, H3).
    func macs(relayIDs: [String]) -> [RelayDeletionMac]
    /// The Mac's farewell over its relay route, kept until it is out; true only when the relay saved it. A Mac on
    /// iCloud now gets none: false.
    func sendFarewell(_ mac: RelayDeletionMac) async -> Bool
    /// The kept farewell to the relay Mac `relayID` goes unsent, whatever its row's route reads now.
    func dropFarewell(relayID: String)
    /// The Mac's local link goes, with no farewell; `freeSlot` also frees its slot the way an unlink does: the
    /// farewell's read pause (the removal kept first), then `remove_slot`, kept on failure.
    func unlink(_ mac: RelayDeletionMac, freeSlot: Bool) async
    /// Every Mac on the relay over an iCloud route goes back to iCloud: `lapseRelay` asks the Mac, and the saved route
    /// moves to iCloud at once (`relaySlotLostByDeletion`), its write naming `reason` (`deletedReason`, or `resetReason`
    /// for a reset). `account`: the iCloud account the wipe's own `split` read (F6), so the Macs moved are the ones that
    /// split counted as iCloud Macs; no other read (a confirmation's) changes it. false when a move with no session to
    /// make it was not saved: the wipe stays owed (C6).
    func lapseICloudMacs(reason: String, account: String??) async -> Bool
    /// The confirmed Relay links still finishing (`LinkStore.promoted`) stop and go, with no farewell and no slot
    /// freed: nothing resumes them into a new account.
    func dropLinksInProgress() async
    /// Kept farewells and slot removals.
    func dropPending()
}

/// Deletes the phone's relay account (Apple 5.1.1(v), #3349): the relay-only Macs are told first, then
/// `delete_account`, then the local wipe. A Keychain marker (`relay.deletePending`, written before anything leaves) keeps
/// a deletion across a kill or a reinstall; while it is set nothing registers (`registrationBlocked`) and only this
/// class sends the Macs' farewells. Every answer of the relay ends the deletion, done or refused; only a missing answer
/// keeps it waiting, for the next launch, foreground or **Try Again**.
///
/// The other writers of the same data: `RelayAccountCenter` (the paying flags, `relay.accountDeleted` cleared by a
/// paying answer), `LinkingViewModel` (links, kept farewells and slot removals: its launch resend skips relay farewells
/// while the marker is set) and `SharedRelaySession` (the identity). One run at a time here: a second trigger joins it.
@MainActor @Observable
final class RelayAccountDeletion {
    enum State: Equatable {
        case idle, deleting, waiting, notStarted
        /// The wipe stopped on this iPhone after the account's end was settled (a tower's move to iCloud not saved,
        /// C6): nothing waits for the relay, the next foreground finishes it here. `reset`: no relay confirmed a
        /// deletion, so nothing says one happened (F2).
        case finishing(reset: Bool)
        /// The account is gone; `untold` names the Macs that were not told (Mac display names). `reset`: only this
        /// iPhone's side went (an identity that never signs again); the relay erases the account's data 7 days after
        /// the subscription ends, and its account record stays.
        case deleted(untold: [String], reset: Bool = false)
        /// The relay refused, or did not confirm; `unlinked` names the told Macs this unlinked.
        case refused(unlinked: [String])
    }

    private(set) var state: State = .idle

    /// The Deleted card's "wasn't told" names, no ids; kept until the card was seen and left (`dismissDeleted`).
    static let untoldKey = "relay.deletedUntold"
    /// The Deleted card's `reset`, written and cleared with `untoldKey`.
    static let resetKey = "relay.deletionReset"
    /// Whether the wipe in progress is a reset's: written at the wipe's start, removed only once the identity went
    /// (`link.wipe()`). A wipe killed after the key went finishes as what it began (`keepsMarker`), whatever the card
    /// did meanwhile: `resetKey` is the card's and goes with it (F1).
    static let wipeIsResetKey = "relay.wipeIsReset"
    /// Set by the wipe after the relay confirmed the deletion; cleared by the first paying answer of a later account
    /// (`RelayAccountCenter`). Read off the main actor too: the relay session makes no new key unasked while it is set
    /// (`SharedRelaySession`, `wipedHere`).
    nonisolated static let accountDeletedKey = "relay.accountDeleted"
    /// Set by a reset's wipe (`dropCorruptIdentity`) in place of `accountDeletedKey`: no relay confirmed anything, so
    /// nothing says the account was deleted, but no new key is made unasked either. Cleared with `accountDeletedKey`.
    nonisolated static let accountResetKey = "relay.accountReset"
    /// The wipe's time, written and cleared with `accountDeletedKey`: a Mac's lapse move at or after it answers the
    /// deletion (`MacsModel.movedByDeletion`).
    static let accountDeletedAtKey = "relay.accountDeletedAt"
    /// The `switchedBy` the wipe stamps on each tower it moves off the relay, with the wipe's time (D4): the route line
    /// says the account was deleted for that tower only. A later move (the Mac's own, another phone's) replaces it.
    nonisolated static let deletedReason = "relay-account-deleted"
    /// The `switchedBy` a reset's wipe stamps in place of `deletedReason`: the route line says Relay was reset on this
    /// iPhone, never that the account was deleted.
    nonisolated static let resetReason = "relay-reset"
    /// The origin of the relay that confirmed the deletion while its marker could not be read (a locked Keychain): the
    /// next `resume()` on that relay wipes, marker or not, with no new call. A build on another relay drops it and wipes
    /// nothing, as with the marker's origin. Cleared by the wipe.
    /// While it names the relay this build talks to, nothing registers there (`SharedRelaySession.owesWipe`), so no
    /// Buy or Restore makes a key the owed wipe would then erase (C2).
    nonisolated static let wipeOwedKey = "relay.deletionWipeOwed"
    /// Set by a Refused; cleared by the probe's answer or a wipe.
    static let refusedKey = "relay.deletionRefused"
    /// Whether the account was wiped here (deleted or reset) and no later account paid: no new key unasked.
    nonisolated static func wipedHere(_ defaults: UserDefaults) -> Bool {
        defaults.bool(forKey: accountDeletedKey) || defaults.bool(forKey: accountResetKey)
    }

    /// The relay forgets a deleted phone after this long: `UNAUTHENTICATED` on an older marker means deleted.
    static let tombstoneLifetime: TimeInterval = 35 * 86_400

    @ObservationIgnored weak var center: RelayAccountCenter?
    @ObservationIgnored var pushRegistrar: RelayPushRegistrar?
    @ObservationIgnored private let link: RelayAccountLink
    @ObservationIgnored private let towers: any RelayDeletionTowers
    @ObservationIgnored private let defaults: UserDefaults
    @ObservationIgnored private let now: @MainActor () -> Date
    /// The run in progress: a second trigger joins it.
    @ObservationIgnored private var flight: Task<Void, Never>?
    /// Triggers that joined a run in flight (a test waits on it).
    @ObservationIgnored private(set) var joins = 0
    /// The probe after a Refused ran in this process.
    @ObservationIgnored private var probed = false
    nonisolated private static let logger = Logger(subsystem: "WatchtowerMobile", category: "RelayDeletion")

    init(
        link: RelayAccountLink,
        towers: any RelayDeletionTowers,
        defaults: UserDefaults,
        now: @escaping @MainActor () -> Date = { Date() }
    ) {
        self.link = link
        self.towers = towers
        self.defaults = defaults
        self.now = now
        if let untold = defaults.stringArray(forKey: Self.untoldKey) {
            state = .deleted(untold: untold, reset: defaults.bool(forKey: Self.resetKey))
        }
    }

    /// Whether `error` is the relay's word that this phone's account was deleted, to a registration too.
    nonisolated static func meansDeleted(_ error: any Error) -> Bool {
        if case HostedRelayError.server(code: .accountDeleted, _) = (error as? RelayRegistrationFailed)?.cause ?? error { return true }
        return false
    }

    // MARK: - Triggers

    /// Delete in the confirmation on screen. `confirmed`: the relay ids it listed as unlinked (`confirmationMacs`), the
    /// only Macs this deletion tells. A marker already set keeps its own.
    func start(confirmed: [String]) async {
        await run { await self.press(confirmed: confirmed) }
    }

    /// **Try Again** with a marker set: the deletion goes on with the marker's Macs. With none set it starts nothing:
    /// a new run needs the owner's confirmation first (`tryAgainAsks`, H1). A wipe owed to this relay wins: it runs
    /// the resume's owed-wipe path, with no call and no farewell (K2).
    func retry() async {
        await run {
            if self.owesWipeHere {
                await self.resumeMarker()
            } else {
                await self.press(confirmed: nil)
            }
        }
    }

    /// Try Again finds no marker (Refused, not started): it opens the confirmation (D2) instead of a run, so no Mac is
    /// told on a read the owner did not see (H1). A wipe owed to this relay never asks: the relay already deleted the
    /// account, so Try Again only finishes the wipe (K2). An unreadable marker counts as set: the run reports what it
    /// finds.
    var tryAgainAsks: Bool {
        guard !owesWipeHere else { return false }
        do {
            return try link.deletionMarker() == nil
        } catch {
            return false
        }
    }

    /// `ACCOUNT_DELETED` was seen under a locked Keychain on the relay this build talks to (`wipeAfterDeleted`).
    private var owesWipeHere: Bool {
        guard let owed = defaults.string(forKey: Self.wipeOwedKey), let origin = link.origin else { return false }
        return owed == origin
    }

    /// Launch and foreground: a set marker goes on; after a Refused the account is probed once.
    func resume() async {
        await run { await self.resumeMarker() }
    }

    /// `ACCOUNT_DELETED` from any other call, marker or not: the wipe, after a run in progress.
    func accountWasDeleted() async {
        if let flight { await flight.value }
        if case .deleted = state, (try? link.hasIdentity()) == false { return }
        await run { await self.wipeAfterDeleted() }
    }

    /// When the wipe ran here, while no later account paid (`accountDeletedKey`); nil otherwise. A move it made reads
    /// "your Relay account was deleted" (D4, `MacsModel.movedByDeletion`). The time is written first; a flag with
    /// none reads as the earliest time, every lapse move then the deletion's.
    var accountDeletedAt: Date? {
        guard defaults.bool(forKey: Self.accountDeletedKey) else { return nil }
        return defaults.object(forKey: Self.accountDeletedAtKey) as? Date ?? .distantPast
    }

    /// A reset's wipe ran here, while no later account paid (`accountResetKey`): a move it made reads "Relay was reset
    /// on this iPhone" (F3); once an account pays, the plain route name.
    var accountReset: Bool { defaults.bool(forKey: Self.accountResetKey) }

    /// The confirmation's Macs (D2), on one read of the iCloud account: the ones on the relay alone are unlinked (by
    /// name, and their relay ids for `start(confirmed:)`), the ones with iCloud stay. Only the unlinked ones are told;
    /// the wipe reads again, and a Mac it unlinks that was not told is named on Deleted (F1, G1).
    func confirmationMacs() async -> (unlinked: [String], onICloud: [String], unlinkedIDs: [String]) {
        let split = await towers.split()
        return (split.relayOnly.map(\.name), split.onICloud, split.relayOnly.map(\.relayID))
    }

    /// The Deleted card itself was on screen in this process (E5); a relaunch shows it again until it is seen.
    @ObservationIgnored private(set) var deletedSeen = false

    /// The card is on screen: a Deleted state now counts as seen (`cardScreenLeft`).
    func deletedCardShown() {
        if case .deleted = state { deletedSeen = true }
    }

    /// The owner left the screen the card is on (not a push from it): a Deleted message seen there ends. One never on
    /// screen (the card scrolled out of sight, another screen) stays.
    func cardScreenLeft() {
        guard deletedSeen else { return }
        dismissDeleted()
    }

    /// The card was seen and left, or Buy or Restore was pressed.
    func dismissDeleted() {
        deletedSeen = false
        defaults.removeObject(forKey: Self.untoldKey)
        defaults.removeObject(forKey: Self.resetKey)
        if case .deleted = state { state = .idle }
    }

    /// One run at a time: a call while one runs waits for it and starts nothing.
    private func run(_ body: @escaping @MainActor () async -> Void) async {
        if let flight {
            joins += 1
            await flight.value
            return
        }
        let task = Task { await body() }
        flight = task
        await task.value
        flight = nil
    }

    // MARK: - Steps (spec §4.2)

    /// Step 1: the marker before anything leaves, with the confirmed Macs in it; a set one is resumed instead. With no
    /// identity there is no account to delete: no marker is written, nothing is sent. With no marker and nothing
    /// confirmed (`retry`) nothing starts and the state stays.
    private func press(confirmed: [String]?) async {
        let marker: RelayDeletionMarker
        do {
            if let set = try link.deletionMarker() {
                state = .deleting
                guard await keepsMarker(set) else { return }
                marker = set
            } else {
                guard let confirmed else {
                    Self.logger.notice("relay deletion: Try Again with no marker, nothing confirmed: not started")
                    return
                }
                state = .deleting
                guard let origin = link.origin, try link.hasIdentity() else {
                    state = .notStarted
                    return
                }
                marker = RelayDeletionMarker(pressedAt: now(), origin: origin, toldMacs: [], confirmedUnlinked: confirmed)
                try link.setDeletionMarker(marker)
            }
        } catch KeyStoreError.corrupt {
            // The Macs the owner just confirmed are the ones this deletion tells, as with a readable marker (M2); Try
            // Again confirmed none.
            await rewriteCorruptMarker(confirmed: confirmed ?? [])
            return
        } catch {
            Self.logger.error("relay deletion not started: the marker was not saved")
            state = .notStarted
            return
        }
        await delete(marker)
    }

    private func resumeMarker() async {
        let marker: RelayDeletionMarker?
        do {
            marker = try link.deletionMarker()
        } catch KeyStoreError.corrupt {
            if owesWipeHere {
                await wipe(marker: nil)
            } else {
                await rewriteCorruptMarker(confirmed: [])
            }
            return
        } catch {
            // A locked Keychain: the next foreground looks again; nothing registers meanwhile.
            Self.logger.notice("relay deletion marker unreadable: waiting")
            return
        }
        // The relay already confirmed the deletion: the wipe, on the marker's told list if there is one, no call.
        if let owed = defaults.string(forKey: Self.wipeOwedKey) {
            guard owed == link.origin else {
                Self.logger.notice("relay deletion: a wipe owed to another relay, dropped")
                defaults.removeObject(forKey: Self.wipeOwedKey)
                return await resumeOnTheRelay(marker)
            }
            await wipe(marker: marker)
            return
        }
        await resumeOnTheRelay(marker)
    }

    /// The resume with no wipe owed on this relay: a Refused's probe, or the marker's call.
    private func resumeOnTheRelay(_ marker: RelayDeletionMarker?) async {
        guard let marker else {
            await probeAfterRefused()
            return
        }
        state = .deleting
        guard await keepsMarker(marker) else { return }
        await delete(marker)
    }

    /// False when the marker ended here: another relay's (dropped, nothing sent) or one whose key is gone (the relay
    /// had confirmed, or the key was a reset's: the wipe finishes with no call, before anything makes a new key, as the
    /// wipe it finishes began: `wipeIsResetKey` is written before the key goes, M1, F1).
    private func keepsMarker(_ marker: RelayDeletionMarker) async -> Bool {
        guard marker.origin == link.origin else {
            Self.logger.notice("relay deletion marker of another relay: dropped")
            do {
                try link.setDeletionMarker(nil)
                state = .idle
            } catch {
                state = .waiting
            }
            return false
        }
        do {
            guard try link.hasIdentity() else {
                await wipe(marker: marker, reset: defaults.bool(forKey: Self.wipeIsResetKey))
                return false
            }
        } catch KeyStoreError.corrupt {
            await dropCorruptIdentity(marker)
            return false
        } catch {
            state = .waiting
            return false
        }
        return true
    }

    /// A `relay_auth` key or account id that does not parse never signs again: the local wipe, on the marker's told
    /// list. The relay's account is not deleted: its data goes 7 days after the subscription ends (`reset`).
    private func dropCorruptIdentity(_ marker: RelayDeletionMarker) async {
        Self.logger.error("relay identity unreadable for good: wiped locally")
        await wipe(marker: marker, reset: true)
    }

    /// A marker that does not parse names no Macs and no relay, while the key may still sign: it is written again as
    /// a fresh marker on this relay with no Macs told and the press's `confirmed`, as a new one would get (none on a
    /// resume or Try Again: nobody confirmed anything), and the call goes with the kept key. Only the relay's answer wipes; no
    /// answer keeps the key. A marker not written again starts nothing.
    private func rewriteCorruptMarker(confirmed: [String]) async {
        Self.logger.error("relay deletion marker unreadable: written again with no Macs told, the confirmed ones kept")
        state = .deleting
        guard let origin = link.origin else {
            state = .notStarted
            return
        }
        let marker = RelayDeletionMarker(pressedAt: now(), origin: origin, toldMacs: [], confirmedUnlinked: confirmed)
        do {
            try link.setDeletionMarker(marker)
        } catch {
            Self.logger.error("relay deletion not started: the marker was not written again")
            state = .notStarted
            return
        }
        guard await keepsMarker(marker) else { return }
        await delete(marker)
    }

    /// The wipe for an `ACCOUNT_DELETED`, on the marker's told list. A marker that cannot be read now (a locked
    /// Keychain) touches nothing: no names, no links; the next foreground or `ACCOUNT_DELETED` does it, nothing
    /// registering meanwhile (`registrationBlocked`). A marker that never reads names no Macs: the wipe, on none.
    private func wipeAfterDeleted() async {
        let marker: RelayDeletionMarker?
        do {
            marker = try link.deletionMarker()
        } catch KeyStoreError.corrupt {
            await wipe(marker: nil)
            return
        } catch {
            // The relay's word is kept before anything else: the marker may be gone by the time the Keychain opens.
            Self.logger.notice("relay account deleted, its marker unreadable: the wipe is owed")
            // No origin (a relay that is off) never matches one, so nothing would be wiped on its word.
            defaults.set(link.origin ?? "", forKey: Self.wipeOwedKey)
            state = .waiting
            return
        }
        await wipe(marker: marker)
    }

    /// Steps 2–4.
    private func delete(_ start: RelayDeletionMarker) async {
        state = .deleting
        let marker = await tellMacs(start)
        switch await deleteAnswer(marker) {
        case .deleted:
            await wipe(marker: marker)
        case .refused:
            await refuse(marker)
        case .noAnswer:
            state = .waiting
        case .unusable:
            await dropCorruptIdentity(marker)
        }
    }

    /// Step 2: each Mac the confirmation listed as unlinked (the marker's `confirmedUnlinked`, still on its relay route)
    /// and not told yet gets its farewell, in parallel; no other Mac is ever told (G1). Each one out is written to the
    /// marker as it lands (a kill before that write counts as not told). A marker with no confirmed set (an earlier
    /// build's) tells the relay-only Macs read now. Returns the marker as stored.
    private func tellMacs(_ start: RelayDeletionMarker) async -> RelayDeletionMarker {
        var marker = start
        let listed: [RelayDeletionMac]
        if let confirmed = start.confirmedUnlinked {
            listed = towers.macs(relayIDs: confirmed)
        } else {
            listed = await towers.relayOnlyMacs()
        }
        let owed = listed.filter { !start.toldMacs.contains($0.relayID) }
        guard !owed.isEmpty else { return marker }
        let towers = towers
        await withTaskGroup(of: (String, Bool).self) { group in
            for mac in owed {
                group.addTask { @MainActor in (mac.relayID, await towers.sendFarewell(mac)) }
            }
            for await (relayID, sent) in group where sent {
                var next = marker
                next.toldMacs.append(relayID)
                do {
                    try link.setDeletionMarker(next)
                    marker = next
                } catch {
                    Self.logger.error("relay deletion: a told Mac not written to the marker")
                }
            }
        }
        return marker
    }

    private enum Answer {
        /// `unusable`: the identity does not parse (`KeyStoreError.corrupt`); no call can ever be signed.
        case deleted, refused, noAnswer, unusable
    }

    /// Steps 3–4: `delete_account`; any error that confirms nothing is sent once more at once.
    private func deleteAnswer(_ marker: RelayDeletionMarker) async -> Answer {
        var repeated = false
        while true {
            do {
                guard let account = try link.account() else { return .noAnswer }
                try await account.deleteAccount()
                return .deleted
            } catch {
                switch Self.kind(of: error) {
                case .deleted:
                    return .deleted
                case .forbidden:
                    return .refused
                case .noAnswer:
                    return .noAnswer
                case .corrupt:
                    return .unusable
                case .unauthenticated:
                    // The phone is known: an error that confirms nothing, as below.
                    if let answer = await unknownPhone(marker) { return answer }
                    if repeated { return .refused }
                    repeated = true
                case .notConfirmed:
                    if repeated { return .refused }
                    repeated = true
                }
            }
        }
    }

    /// `UNAUTHENTICATED` after the client's own login again: only the login challenge says whether the relay knows this
    /// phone. A deleted one answers `ACCOUNT_DELETED`; an unknown one is deleted only on a marker older than the relay
    /// keeps a deletion's tombstone. nil: the relay knows the phone.
    private func unknownPhone(_ marker: RelayDeletionMarker) async -> Answer? {
        do {
            guard let account = try link.account() else { return .noAnswer }
            try await account.probe()
            return nil
        } catch {
            switch Self.kind(of: error) {
            case .deleted:
                return .deleted
            case .unauthenticated:
                return now().timeIntervalSince(marker.pressedAt) >= Self.tombstoneLifetime ? .deleted : .refused
            case .noAnswer:
                return .noAnswer
            case .corrupt:
                return .unusable
            case .forbidden, .notConfirmed:
                // The probe decides only `UNAUTHENTICATED`. Anything else confirms nothing, and the call it follows was
                // already repeated or answered `UNAUTHENTICATED` twice: not confirmed, so Refused, with no repeat here.
                return .refused
            }
        }
    }

    private enum ErrorKind {
        case deleted, forbidden, unauthenticated, noAnswer, notConfirmed, corrupt
    }

    private static func kind(of error: any Error) -> ErrorKind {
        switch error {
        case HostedRelayError.server(code: .accountDeleted, _): .deleted
        case HostedRelayError.server(code: .forbidden, _): .forbidden
        case HostedRelayError.server(code: .unauthenticated, _): .unauthenticated
        case KeyStoreError.corrupt: .corrupt
        case HostedRelayError.unreachable, HostedRelayError.server(code: .unavailable, _), is CancellationError,
             is RelayRegistrationBlocked, is KeyStoreError: .noAnswer
        default: .notConfirmed
        }
    }

    /// Step 4's Refused: every farewell this deletion may have kept goes first (nothing may send them once the marker
    /// is gone): the confirmed Macs', the told ones' and the relay-only ones', by relay id whatever their route reads
    /// now (H2), but only for a Mac that still has a link row. A Mac the owner unlinked by hand meanwhile has none, and
    /// its farewell is the hand unlink's own, so it stays (K1). Then the marker, then each told Mac is unlinked and its
    /// slot freed. The told ones are the marker's, by id, on whichever route they are now (F2, H3): a Mac that was told
    /// dropped this phone.
    private func refuse(_ marker: RelayDeletionMarker) async {
        let told = towers.macs(relayIDs: marker.toldMacs)
        let named = Set(marker.toldMacs).union(marker.confirmedUnlinked ?? [])
        var kept = Set(towers.macs(relayIDs: named.sorted()).map(\.relayID))
        for mac in await towers.relayOnlyMacs() { kept.insert(mac.relayID) }
        for relayID in kept.sorted() {
            towers.dropFarewell(relayID: relayID)
        }
        do {
            try link.setDeletionMarker(nil)
        } catch {
            // Kept: the next launch sends the call again.
            Self.logger.error("relay deletion refused, the marker not removed")
            state = .waiting
            return
        }
        defaults.set(true, forKey: Self.refusedKey)
        probed = true
        for mac in told {
            await towers.unlink(mac, freeSlot: true)
        }
        state = .refused(unlinked: told.map(\.name))
    }

    /// After a Refused, once per launch: the login challenge. `ACCOUNT_DELETED` is the wipe; any other answer clears
    /// the flag; no answer keeps it for the next launch.
    private func probeAfterRefused() async {
        guard defaults.bool(forKey: Self.refusedKey), !probed else { return }
        probed = true
        do {
            guard let account = try link.account() else { return }
            try await account.probe()
            defaults.removeObject(forKey: Self.refusedKey)
        } catch {
            switch Self.kind(of: error) {
            case .deleted:
                await wipe(marker: nil)
            case .noAnswer:
                probed = false
            case .forbidden, .unauthenticated, .notConfirmed, .corrupt:
                defaults.removeObject(forKey: Self.refusedKey)
            }
        }
    }

    /// Step 5. Every relay-only Mac still linked goes, and every Mac the marker lists as told whatever its route reads
    /// now (it dropped this phone, G2); the ones not told (no marker: none) are named, saved before anything else. A
    /// Mac the confirmation listed as staying is never told, so one unlinked here is named. The deletion's time is the
    /// press (the marker's `pressedAt`; no marker: now), so a Mac that followed the lapse before this wipe reads as
    /// moved by the deletion (F3). Then the iCloud Macs lapse (their moves name the deletion, at the move's own time,
    /// G3), the paying flags go, the kept farewells and slot removals go, and the session and the identity (the marker
    /// last). A Keychain error there keeps the marker: the next foreground finishes it. The relay's word is kept too
    /// (`wipeOwedKey`: before the cleanup with no marker, at either stop with one; cleared once the wipe is done). `reset`: no relay confirmed it
    /// (`dropCorruptIdentity`): `accountResetKey` and `resetReason` in place of the deletion's flag and stamp, so nothing
    /// says the account was deleted (I1). A tower move with no session that was not saved stops the wipe before the
    /// identity goes: the marker stays (and a confirmed deletion's wipe is owed, so the resume makes no call), and the
    /// resume moves it again (C6). A Keychain error stops it the same way: owed, so the resume makes no call.
    private func wipe(marker: RelayDeletionMarker?, reset: Bool = false) async {
        center?.accountWipeBegan()
        defaults.set(reset, forKey: Self.wipeIsResetKey)
        if marker == nil, let origin = link.origin { defaults.set(origin, forKey: Self.wipeOwedKey) }
        let told = Set(marker?.toldMacs ?? [])
        let split = await towers.split()
        let relayOnly = split.relayOnly
        let macs = relayOnly + towers.macs(relayIDs: marker?.toldMacs ?? []).filter { toldMac in
            !relayOnly.contains { $0.relayID == toldMac.relayID }
        }
        // Each untold Mac once: within this wipe by relay id, so two Macs of one name are two names. Only names are
        // saved (spec §4.2 step 5, no ids), so a repeated wipe matches by name: each saved name stands for one Mac of
        // that name. Its limit: a Mac first seen by a repeat, named like one still on the card, is not named again.
        var names = defaults.stringArray(forKey: Self.untoldKey) ?? []
        var saved = names
        var seen = Set<String>()
        for mac in macs where !told.contains(mac.relayID) && seen.insert(mac.relayID).inserted {
            if let named = saved.firstIndex(of: mac.name) {
                saved.remove(at: named)
            } else {
                names.append(mac.name)
            }
        }
        defaults.set(names, forKey: Self.untoldKey)
        defaults.set(reset, forKey: Self.resetKey)
        // One flag for the last word on the account: a reset after an earlier deletion (a later account never paid)
        // drops that deletion's flag and time, so the reset's moves never read as the deletion's; and back (P2).
        if reset {
            defaults.removeObject(forKey: Self.accountDeletedKey)
            defaults.removeObject(forKey: Self.accountDeletedAtKey)
            defaults.set(true, forKey: Self.accountResetKey)
        } else {
            defaults.removeObject(forKey: Self.accountResetKey)
            let at = marker?.pressedAt ?? now()
            defaults.set(at, forKey: Self.accountDeletedAtKey)
            defaults.set(true, forKey: Self.accountDeletedKey)
        }
        for mac in macs {
            await towers.unlink(mac, freeSlot: false)
        }
        let moved = await towers.lapseICloudMacs(reason: reset ? Self.resetReason : Self.deletedReason, account: split.account)
        defaults.removeObject(forKey: RelayAccountCenter.wasPayingKey)
        defaults.set(false, forKey: RelayAccountCenter.holdsSubscriptionKey)
        defaults.removeObject(forKey: Self.refusedKey)
        await towers.dropLinksInProgress()
        towers.dropPending()
        guard moved else {
            Self.logger.error("relay deletion: a tower's move to iCloud not saved, the wipe kept for the next foreground")
            if !reset, let origin = link.origin { defaults.set(origin, forKey: Self.wipeOwedKey) }
            center?.accountWipeStopped()
            state = .finishing(reset: reset)
            return
        }
        do {
            try link.wipe()
        } catch {
            Self.logger.error("relay deletion: the wipe stopped at a Keychain error, kept for the next foreground")
            if !reset, let origin = link.origin { defaults.set(origin, forKey: Self.wipeOwedKey) }
            center?.accountWipeStopped()
            state = .finishing(reset: reset)
            return
        }
        defaults.removeObject(forKey: Self.wipeOwedKey)
        defaults.removeObject(forKey: Self.wipeIsResetKey)
        pushRegistrar?.forgetSent()
        center?.accountWasWiped()
        state = .deleted(untold: names, reset: reset)
    }
}
