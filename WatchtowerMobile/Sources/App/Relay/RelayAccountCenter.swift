import Foundation
import Observation
import os
import WatchtowerHostedRelay
import WatchtowerSync

/// One hub's session as the center sees it: what a lapse asks of it, and whether it runs over the relay.
protocol RelayLapseTarget: AnyObject {
    @MainActor func lapseRelay() async
    @MainActor var isOnRelay: Bool { get }
    /// The entitlement came back: a lapse's kept request is withdrawn. No-op on a session with none.
    @MainActor func lapseEnded() async
    /// The Mac's relay device id while the session runs over the relay; nil otherwise.
    @MainActor var relayMacDeviceID: String? { get }
    /// An answered read shows the Mac in none of this phone's slots (relay client Phase 5).
    @MainActor func relaySlotLost() async
    /// Every answered account read, before anything else acts on it (relay client Phase 5, Task 17): a link the relay
    /// refuses clears its term's mark or sets its cause by what the read shows.
    @MainActor func relayAccountAnswered(paying: Bool, macs: [String]) async
    /// The relay account deletion's wipe (#3349): `relaySlotLost`, and the move to iCloud it makes takes `reason`
    /// (`RelayAccountDeletion.deletedReason`, or `resetReason` for a reset) as who switched it, in the same registry
    /// write, at the move's own time (G3). No move, no stamp: the row keeps its history (F4).
    @MainActor func relaySlotLostByDeletion(by reason: String) async
}

extension HubSession: RelayLapseTarget {
    var isOnRelay: Bool {
        if case .hostedRelay = route { return true }
        return false
    }
}

/// What the center needs of the process's relay session. Nothing here creates an identity but `account`, so the
/// center calls it only after `hasIdentity` or on an owner's press.
struct RelayAccountLink {
    /// The relay's origin, which the center's saved flags belong to; nil binds them to none.
    var origin: String?
    /// Whether this phone holds a `relay_auth` key. Reads the Keychain, creates nothing.
    var hasIdentity: @MainActor () throws -> Bool
    /// The relay account; builds the session and the identity on first use. nil while the relay is off.
    var account: @MainActor () throws -> HostedRelayAccount?
    /// `account` for the owner's Buy or Restore, the one use that creates a key after the account was deleted here;
    /// nil uses `account`.
    var pressAccount: (@MainActor () throws -> HostedRelayAccount?)?
    /// The session's account-level signals, for one reader; nil while the relay is off.
    var events: @MainActor () throws -> AsyncStream<HostedRelayEvent>?
    /// The marker of a pending account deletion; throws when the Keychain cannot say.
    var deletionMarker: @MainActor () throws -> RelayDeletionMarker? = { nil }
    /// Stores the marker; nil deletes it.
    var setDeletionMarker: @MainActor (RelayDeletionMarker?) throws -> Void = { _ in }
    /// Ends the session and removes the relay identity (`SharedRelaySession.wipe()`).
    var wipe: @MainActor () throws -> Void = {}
    /// Ends the session; the next use builds a new one (`SharedRelaySession.reset()`).
    var reset: @MainActor () -> Void = {}
    /// The relay device id of the key the session signs with now; nil with none. Builds nothing
    /// (`SharedRelaySession.speaker()`): a call's `ACCOUNT_DELETED` wipes only while its key is still this one.
    var speaker: @MainActor () -> String? = { nil }
    /// A deletion's wipe is owed to this relay (`SharedRelaySession.owesWipe`): nothing registers until it ran (C2).
    var owesWipe: @MainActor () -> Bool = { false }

    static func live(_ relay: SharedRelaySession) -> Self {
        Self(
            origin: relay.availability.origin?.string,
            hasIdentity: { try relay.hasIdentity() },
            account: { try relay.account() },
            pressAccount: { try relay.account(press: true) },
            events: { try relay.session()?.events },
            deletionMarker: { try relay.deletionMarker() },
            setDeletionMarker: { try relay.setDeletionMarker($0) },
            wipe: { try relay.wipe() },
            reset: { relay.reset() },
            speaker: { relay.speaker() },
            owesWipe: { relay.owesWipe() }
        )
    }

    /// Whether nothing may register with the relay now: a deletion is pending, its marker is unreadable, or its wipe
    /// is owed to this relay (`SharedRelaySession.registrationBlocked`).
    @MainActor
    func registrationBlocked() -> Bool {
        SharedRelaySession.registrationBlocked { try deletionMarker() } || owesWipe()
    }
}

/// The phone's Relay subscription: the relay's word on the account, and an owner's purchase or restore on its way
/// from Apple to the relay. Built only while the relay is available (`AppRoot.wireRelayAccount`). A current transaction
/// is finished only on an entitlement answer and comes from StoreKit each time, so a kill, an unreachable relay or a
/// refusal leaves the row in `Transaction.unfinished` for the next sweep. An expired or revoked row earns no entitlement;
/// `buy()` finishes it, as StoreKit answers a buy with an unfinished row instead of selling. Nothing here is persisted
/// but `wasPaying` and `claim`.
///
/// Only a press moves the subscription. The relay moves it on any fresh submit from the transaction's token's account or
/// the original one, and StoreKit hands a renewal to every phone on the Apple ID, so the automatic paths send by the claim.
@MainActor @Observable
final class RelayAccountCenter {
    enum Phase: Equatable {
        case checking
        /// No answer to show; `readNoAnswer` says why.
        case unknown
        /// None, or expired/revoked.
        case free(ended: Bool)
        case paying(grace: Bool, macs: [String])
        case moved

        /// This phone's own subscription ended or moved away: the only phases whose Mac lines say "your subscription
        /// ended". Paying, never subscribed (`free(ended: false)`), checking and unknown do not.
        var subscriptionEnded: Bool {
            switch self {
            case .free(ended: true), .moved: true
            case .free(ended: false), .paying, .checking, .unknown: false
            }
        }
    }

    enum PurchaseState: Equatable {
        case idle, loadingProduct, productFailed
        case ready(RelayProduct)
        case buying, confirming, pending
        /// Apple yes, the relay not reached.
        case boughtNotConfirmed
        /// No account id: nothing bought yet.
        case accountFailed
        /// A Restore that stopped at the account or did not reach the relay. No word about money: it may follow a real charge.
        case restoreFailed
        case restoring, noSubscriptionFound
        case refused, transferLimit, notImplemented, updateRequired
        /// The App Store call threw for a reason other than the owner's cancel. It says nothing about a charge.
        case storeFailed
        case done
    }

    enum UnconfirmedPurchase: Equatable {
        case confirming, notReached
        case refused, transferLimit, notImplemented, updateRequired
    }

    private enum Press { case buy, restore }

    /// What the term's check came to for one Mac (relay client Phase 5, Task 17, `termCheck`).
    enum TermAnswer: Equatable {
        /// Paying with this Mac in a slot: the mark is cleared, the link stays.
        case refusalOver
        /// Not paying, or this Mac in none of the slots, and nothing that holds the term.
        case refusalStands
        /// No answer (a failed read or a send that did not reach the relay), or a purchase that holds the term.
        case wait
    }

    /// What one `get_account_state` came to.
    private enum ReadOutcome {
        /// No answer.
        case failed
        /// An answer a newer read or a control overtook: nothing written.
        case superseded
        /// Written, no lapse.
        case kept
        /// Written, and the relay Macs were asked to lapse.
        case lapsed
    }

    /// What one `submit_transaction` came to. A refusal is a definite answer; anything else that is no entitlement,
    /// a raw error included, is no answer, with its reason for the press's line.
    private enum SubmitAnswer: Equatable {
        case entitled
        case refused(UnconfirmedPurchase)
        case noAnswer(RelayNoAnswer)
    }

    private(set) var phase: Phase = .checking
    /// Why the last account read left `phase` at `.unknown`. A press keeps its own reason: the read it ends with does not
    /// explain the press.
    private(set) var readNoAnswer: RelayNoAnswer = .unreachable
    /// Why the last press ended `.accountFailed`, `.restoreFailed` or `.boughtNotConfirmed`.
    private(set) var pressNoAnswer: RelayNoAnswer = .unreachable
    /// The last product a load found, for the frames with **Subscribe** that carry none of their own (S45, S57).
    private(set) var product: RelayProduct?
    /// What an owner's press is doing.
    private(set) var purchase: PurchaseState = .idle
    private(set) var updateRequired = false
    /// A current period Apple sold with no entitlement answer. Written only by the submit path; nil when no such row is left.
    private(set) var unconfirmed: UnconfirmedPurchase?
    /// This phone was seen paying and has not dismissed the loss (`relay.wasPaying`): the moved and ended banners.
    private(set) var wasPaying: Bool
    /// A current purchase this phone paid that the relay has not seen (relay client Phase 5, Task 17): not a renewal,
    /// sold to this phone's account, held back by the claim (`.movedAway`: only a press sends it). Recomputed from
    /// StoreKit on every pass and term check; a renewal never counts, as StoreKit hands it to every phone on the Apple ID.
    private(set) var heldPurchase = false

    /// What holds a refused link's term (`RelayBannerModel.termLine`): a held purchase, or a current row the relay refused
    /// for a reason not about the payment (`unconfirmed`, cleared once no such row is current).
    var termHold: RelayTermHold {
        if heldPurchase { return .held }
        switch unconfirmed {
        case .transferLimit, .notImplemented, .updateRequired: return .refusedRow
        case .confirming, .notReached, .refused, nil: return .none
        }
    }

    /// `TransportFollowerPolicy.lapseReason` on `.free` and `.moved`; nil while paying or unknown.
    var switchReason: String? {
        switch phase {
        case .free, .moved: TransportFollowerPolicy.lapseReason
        case .checking, .unknown, .paying: nil
        }
    }

    /// The pass (`synced`) running; nil once it ended. A test awaits it.
    @ObservationIgnored private(set) var passTask: Task<Void, Never>?

    /// This phone's claim to the subscription, persisted as `relay.holdsSubscription`. It decides what the sweep and
    /// `updates()` send; a press always sends.
    enum SubscriptionClaim: Equatable {
        /// Neither answer yet (the key is absent): only a row sold to this account, a first purchase killed before its submit.
        case unset
        /// After a paying read or an entitlement answer (true): any row.
        case holds
        /// After `moved` or `SUBSCRIPTION_MOVED` (false): none.
        case movedAway
    }

    @ObservationIgnored private(set) var claim: SubscriptionClaim

    static let wasPayingKey = "relay.wasPaying"
    static let holdsSubscriptionKey = "relay.holdsSubscription"
    /// The relay `wasPaying` and the claim were answered by (#3357).
    static let originKey = "relay.origin"
    private static let foregroundInterval: TimeInterval = 60
    nonisolated private static let logger = Logger(subsystem: "WatchtowerMobile", category: "RelayAccount")

    /// Hears the identity points and `.reachable(true)` (this center is the one reader of the session's events).
    @ObservationIgnored var pushRegistrar: RelayPushRegistrar?
    /// `ACCOUNT_DELETED` from a call here: the deletion's wipe (`RelayAccountDeletion.accountWasDeleted`).
    @ObservationIgnored var onAccountDeleted: (@MainActor () async -> Void)?
    @ObservationIgnored private let link: RelayAccountLink
    @ObservationIgnored private let store: any RelaySubscriptionStore
    @ObservationIgnored private let defaults: UserDefaults
    @ObservationIgnored private let now: @MainActor () -> Date
    @ObservationIgnored private let targets: @MainActor () -> [any RelayLapseTarget]

    /// The event loop, the updates task and the first pass have been started.
    @ObservationIgnored private var running = false
    /// `Transaction.updates` is read once per process, whatever number of accounts it sees.
    @ObservationIgnored private var listening = false
    /// When a pass last reached the relay: a pass that did not leaves the next foreground free to try.
    @ObservationIgnored private var lastPassAt: Date?
    /// The `lapseEnded()` calls still out, one per hub: none holds an answer, a loop or another hub.
    @ObservationIgnored private var lapseEnds: [Int: Task<Void, Never>] = [:]
    @ObservationIgnored private var nextLapseEnd = 0
    /// One flight per transaction id.
    @ObservationIgnored private var flights: [UInt64: Task<SubmitAnswer, Never>] = [:]
    /// Definitely refused in this process: the automatic paths do not send these again; a press reads past it.
    @ObservationIgnored private var refusedIDs: Set<UInt64> = []
    /// Answered with an entitlement and finished in this process.
    @ObservationIgnored private var settledIDs: Set<UInt64> = []
    /// The press `retryAccount()` repeats.
    @ObservationIgnored private var lastPress = Press.buy
    /// A Buy StoreKit answered as cancelled, until the next press. Apple can still finish that purchase (an interrupted
    /// one: a sign-in or a dialog after the payment sheet), and its row then comes through `Transaction.updates` or the
    /// sweep: the press's own, so it is confirmed as the press, past the read and the claim (`isLateRow`). The token is the
    /// account id, the same on every purchase, so the rows StoreKit held unfinished before the press are not its row.
    private struct CancelledBuy {
        let token: UUID
        let earlierRows: Set<UInt64>
    }

    @ObservationIgnored private var cancelledBuy: CancelledBuy?
    /// The read generation when the relay entitled a press, until an answer from a later read (or a move control) is
    /// applied (#1752). While set, the press shows S26 across a close and a reopen, never **Subscribe**: the row is
    /// finished, so nothing in `unconfirmed` holds a sale back. Its **Try Again** only checks the account (`recheck()`).
    /// The first later answer settles it: paying is done, free or moved stands (the price). Cleared there and by a new
    /// press's confirm only.
    /// Observed: the subscription screen shows S26 from it.
    private(set) var pendingEntitlementSince: Int?
    /// Passes `startPass()` joined instead of starting: a test waits on it.
    @ObservationIgnored private(set) var passJoins = 0
    /// Only the newest read writes: a slower older answer, or one a control overtook, is dropped.
    @ObservationIgnored private var readGeneration = 0
    /// The deletion's wipe is running (`accountWipeBegan` to `accountWasWiped`/`accountWipeStopped`): no read starts and
    /// none in flight writes, so an answer the old account gave before its deletion cannot clear the deleted-here flag
    /// the wipe has just set (#3349).
    @ObservationIgnored private var wiping = false
    /// When the last answered account read was applied: a slot check right after it reads nothing.
    @ObservationIgnored private var lastAnsweredAt: Date?
    /// The last answered account state (the term's check reads it after its pass).
    @ObservationIgnored private var lastAnswer: RelayAccountState?
    /// The relay refused a write for the entitlement (`syncThenLapse`) and no read has settled it yet: the newest read
    /// that finishes does. An answer settles it in `apply` (paying: nothing lapses; not paying: the Macs lapse there); a
    /// failure leaves the relay's word standing, so the Macs lapse (PR C final review M4).
    @ObservationIgnored private var lapseOwed = false
    /// One slot check at a time; a `synced()` pass running holds it back (its read is never superseded), and it runs
    /// once that pass ends (`slotCheckOwed`).
    @ObservationIgnored private var slotCheckRunning = false
    @ObservationIgnored private var syncedRunning = 0
    @ObservationIgnored private var slotCheckOwed = false
    /// How many relay events the loop has finished handling, in order: a test waits on it to know a handling ended (as
    /// on `lapseEndsFinished()`).
    @ObservationIgnored private(set) var handledEvents = 0
    /// How many `Transaction.updates` deliveries the listener has finished handling: a test waits on it.
    @ObservationIgnored private(set) var updatesHandled = 0
    /// How long an answered read stands for a slot check (relay client Phase 5, review M5).
    private static let slotCheckFresh: TimeInterval = 60

    init(
        link: RelayAccountLink,
        store: any RelaySubscriptionStore,
        defaults: UserDefaults,
        now: @escaping @MainActor () -> Date = { Date() },
        targets: @escaping @MainActor () -> [any RelayLapseTarget]
    ) {
        self.link = link
        self.store = store
        self.defaults = defaults
        self.now = now
        self.targets = targets
        // Another relay's flags (or an older build's, with no relay named) say nothing about this one's account: gone
        // before the origin is saved, so a kill in between clears again. Later answers and purchases write them anew.
        if let origin = link.origin, defaults.string(forKey: Self.originKey) != origin {
            defaults.removeObject(forKey: Self.wasPayingKey)
            defaults.removeObject(forKey: Self.holdsSubscriptionKey)
            defaults.set(origin, forKey: Self.originKey)
        }
        wasPaying = defaults.bool(forKey: Self.wasPayingKey)
        switch defaults.object(forKey: Self.holdsSubscriptionKey) as? Bool {
        case true?: claim = .holds
        case false?: claim = .movedAway
        case nil: claim = .unset
        }
    }

    /// Returns once the `lapseEnded()` calls started so far ended.
    func lapseEndsFinished() async {
        for task in Array(lapseEnds.values) { await task.value }
    }

    // MARK: - Starting

    /// The event loop and the updates task; nothing at all without an identity (no session, register, attestation, read
    /// or `Transaction` stream). The first sweep and read wait for `foreground()`: a push launch stays frugal, and a launch
    /// in the foreground runs them at once.
    func start() {
        guard !running else { return }
        do {
            guard try link.hasIdentity() else {
                phase = .free(ended: false)
                return
            }
            begin()
        } catch {
            // A locked Keychain: the next foreground looks again.
            Self.logger.error("relay account: identity unreadable: \(Self.code(error), privacy: .public)")
            readNoAnswer = .failed
            phase = .unknown
        }
    }

    /// Runs what `start()` held back, with its first pass: an owner's press or a link got here. Idempotent, and nothing
    /// while there still is no identity.
    func identityAppeared() {
        pushRegistrar?.identityMayExist()
        guard !running, (try? link.hasIdentity()) == true else { return }
        begin()
        startPass()
    }

    /// The app is active: a pass at most once a minute, the first at once. Returns the pass it started or joined.
    @discardableResult
    func foreground() -> Task<Void, Never>? {
        if !running { start() }
        guard running else { return nil }
        if let lastPassAt, abs(now().timeIntervalSince(lastPassAt)) < Self.foregroundInterval { return nil }
        return startPass()
    }

    private func begin() {
        running = true
        phase = .checking
        startEventLoop()
        guard !listening else { return }
        listening = true
        let updates = store.updates()
        Task { [weak self] in
            for await transaction in updates {
                await self?.update(transaction)
                self?.updatesHandled += 1
            }
        }
    }

    private func startEventLoop() {
        let events: AsyncStream<HostedRelayEvent>?
        do {
            events = try link.events()
        } catch {
            Self.logger.error("relay account: no event loop: \(Self.code(error), privacy: .public)")
            return
        }
        guard let events else { return }
        let speaker = link.speaker()
        Task { [weak self] in
            for await event in events {
                await self?.handle(event, speaker: speaker)
                self?.handledEvents += 1
            }
        }
    }

    /// One pass at a time from the foreground: a second activation joins it.
    @discardableResult
    private func startPass() -> Task<Void, Never> {
        if let passTask {
            passJoins += 1
            return passTask
        }
        let task = Task {
            await pass()
            passTask = nil
        }
        passTask = task
        return task
    }

    private func pass() async {
        await confirmLateRowIfAny()
        let outcome = await synced { await sweep(answered: $0) }
        if outcome != .failed { lastPassAt = now() }
        await refreshHeld()
    }

    /// The account read, then what the automatic paths may send, sent. The read goes first on every claim, so a phone that
    /// missed a move, reinstalled or offline, learns of it before it can take the subscription back: a move stops there; a
    /// failed read sends nothing (`send(false)`: it says nothing about a move, and the next pass sends); an answer of no
    /// entitlement waits behind the send, so an unsent renewal lapses no Mac. A send is followed by a new read.
    private func synced(_ send: (_ answered: Bool) async -> Bool) async -> ReadOutcome {
        syncedRunning += 1
        defer {
            syncedRunning -= 1
            if syncedRunning == 0, slotCheckOwed {
                slotCheckOwed = false
                Task { await slotCheck(fresh: false) }
            }
        }
        readGeneration += 1
        let generation = readGeneration
        guard let state = await fetchedState(generation: generation) else {
            _ = await send(false)
            return .failed
        }
        guard generation == readGeneration else { return .superseded }
        if state.moved { return await apply(state) }
        if state.paying { _ = await apply(state) }
        if await send(true) { return await read() }
        guard generation == readGeneration else { return .superseded }
        return state.paying ? .kept : await apply(state)
    }

    // MARK: - The owner's presses

    private var pressRunning: Bool {
        switch purchase {
        case .buying, .confirming, .restoring: true
        default: false
        }
    }

    /// Resets a finished press's state. A running press stays, and so does `.pending` until an approval arrives.
    func screenClosed() {
        switch purchase {
        case .done, .noSubscriptionFound, .accountFailed, .restoreFailed, .refused, .transferLimit, .notImplemented, .updateRequired,
             .boughtNotConfirmed, .productFailed, .storeFailed:
            // An entitlement no later answer settled shows S26 again, whatever a later press ended on (#1752).
            purchase = pendingEntitlementSince != nil ? .boughtNotConfirmed : .idle
        default:
            break
        }
    }

    /// Writes only from a state with no press result in it: a Restore that ended before the screen opened stays.
    func loadProduct() async {
        switch purchase {
        case .idle, .loadingProduct, .productFailed, .ready: break
        default: return
        }
        purchase = .loadingProduct
        var found: RelayProduct?
        do {
            found = try await store.product()
        } catch {
            Self.logger.error("relay account: no product: \(Self.code(error), privacy: .public)")
        }
        if let found { product = found }
        guard purchase == .loadingProduct else { return }
        purchase = found.map(PurchaseState.ready) ?? .productFailed
    }

    /// S22's **Retry**, and **Load the Price** on S45 and S57 with no price, where `loadProduct()` alone would leave the result standing. The press
    /// replaces the result. A running press stays: `screenClosed()` and `loadProduct()` both leave it.
    func reloadProduct() async {
        screenClosed()
        await loadProduct()
    }

    /// `accountID` (the press is the first use) → `finish` on the expired and revoked rows → the App Store → `submit` →
    /// `finish` on an entitlement → the read. StoreKit answers a buy with a row it holds unfinished, with no payment
    /// sheet, so a dead row left there would come back on every press and be refused.
    func buy() async {
        guard !pressRunning else { return }
        lastPress = .buy
        cancelledBuy = nil
        purchase = .buying
        guard let token = await pressAccountID() else { return }
        let held = await store.unfinished()
        for row in held where !isCurrent(row) { await store.finish(row) }
        let earlierRows = Set(held.map(\.id))
        do {
            switch try await store.purchase(accountToken: token) {
            case .purchased(let transaction):
                purchase = .confirming
                await confirm([transaction], tracksCharge: true)
            case .pending:
                purchase = .pending
            case .cancelled:
                cancelledBuy = CancelledBuy(token: token, earlierRows: earlierRows)
                purchase = product.map(PurchaseState.ready) ?? .idle
            case .unverified:
                purchase = .refused
            }
        } catch {
            Self.logger.error("relay account: purchase failed: \(Self.code(error), privacy: .public)")
            purchase = .storeFailed
        }
    }

    /// A first use too: nothing is asked of Apple when the account fails. The restored transaction keeps its original
    /// account's token and the relay moves it. Exempt from the refused set: the same id can come back with a new signature.
    /// The owner's cancel returns to the state before the press, with no message.
    func restore() async {
        guard !pressRunning else { return }
        let prior = purchase
        let wasPending = pendingEntitlementSince != nil
        lastPress = .restore
        cancelledBuy = nil
        purchase = .restoring
        guard await pressAccountID() != nil else { return }
        do {
            guard let transaction = try await store.restore(), !transaction.revoked else {
                purchase = .noSubscriptionFound
                return
            }
            await confirm([transaction], tracksCharge: false)
        } catch RelayStoreError.cancelled {
            // A load does not write during a press, so S21 would stay with none running; and the account just answered, so
            // S46 and S46b would no longer be true, and S46's **Try Again** would now run a restore. `.idle`: the open screen loads.
            let stale = prior == .loadingProduct || prior == .accountFailed || prior == .restoreFailed
            purchase = stale ? product.map(PurchaseState.ready) ?? .idle : prior
            // An S26 an answer settled during the prompt ends on that answer (#1752).
            if wasPending, pendingEntitlementSince == nil { endEntitled() }
        } catch {
            Self.logger.error("relay account: restore failed: \(Self.code(error), privacy: .public)")
            purchase = .storeFailed
        }
    }

    /// **Try Again** on S46 and S46b: the press that stopped, run again. A failed Restore never becomes a purchase.
    func retryAccount() async {
        guard purchase == .accountFailed || purchase == .restoreFailed else { return }
        switch lastPress {
        case .buy: await buy()
        case .restore: await restore()
        }
    }

    /// **Try Again**: what StoreKit holds now, sent past the refused set.
    func retryConfirm() async {
        guard !pressRunning, running else { return }
        purchase = .confirming
        if pendingEntitlementSince != nil {
            await recheck()
            endEntitled()
            return
        }
        let rows = await currentRows()
        recomputeUnconfirmed(current: rows)
        guard !rows.isEmpty else {
            await read()
            purchase = Self.isPaying(phase) ? .done : product.map(PurchaseState.ready) ?? .idle
            return
        }
        await confirm(rows, tracksCharge: true)
    }

    /// The row of a Buy StoreKit called cancelled, come after all (`cancelledBuy`): its token, not a renewal, and not a row
    /// StoreKit held before the press, nor one refused in this launch (as in `update()`). Not while another press runs.
    private func isLateRow(_ row: RelayTransaction) -> Bool {
        guard let cancelledBuy, !pressRunning, !row.isRenewal, isCurrent(row), !refusedIDs.contains(row.id) else { return false }
        return row.appAccountToken == cancelledBuy.token && !cancelledBuy.earlierRows.contains(row.id)
    }

    /// The cancelled Buy goes on as a press with its late row: **Confirming with Relay…**, then the press's answer.
    private func confirmLateRow(_ row: RelayTransaction) async {
        Self.logger.notice("relay account: a cancelled purchase came through after all")
        cancelledBuy = nil
        purchase = .confirming
        await confirm([row], tracksCharge: true)
    }

    /// A pass looks for the late row first, before its read: a move the read would learn of never holds back a press.
    private func confirmLateRowIfAny() async {
        guard cancelledBuy != nil, let row = await currentRows().first(where: isLateRow) else { return }
        await confirmLateRow(row)
    }

    /// The account id for a press, the state written on a failure.
    private func pressAccountID() async -> UUID? {
        // A deletion is pending (or cannot be ruled out): no new account for a purchase.
        guard !link.registrationBlocked() else {
            failPress(.failed)
            return nil
        }
        var speaker: String?
        do {
            guard let account = try (link.pressAccount ?? link.account)() else {
                failPress(.failed)
                return nil
            }
            speaker = link.speaker()
            let id = try await account.accountID()
            identityAppeared()
            return id
        } catch RelaySubmitRefusal.updateRequired {
            purchase = .updateRequired
        } catch {
            Self.logger.error("relay account: no account id: \(Self.code(error), privacy: .public)")
            failPress(RelayNoAnswer(error))
            await wipeIfDeleted(error, speaker: speaker)
        }
        return nil
    }

    /// S46 only for a Buy, where nothing can have been charged yet. A Restore can follow a real charge: S46b, no word about money.
    private func failPress(_ reason: RelayNoAnswer) {
        pressNoAnswer = reason
        purchase = lastPress == .buy ? .accountFailed : .restoreFailed
    }

    /// Submits for a press and ends it: on an entitlement once the read has answered too; else the state says why.
    /// `tracksCharge` false is a restore: Apple's row is not in `Transaction.unfinished`, as the old phone finished it, so
    /// nothing would re-send it and "turns on as soon as Watchtower reaches it" would be false. A relay it did not reach is
    /// S46b, whose **Try Again** runs the restore again (a move's `UNAVAILABLE`: the read says paying).
    private func confirm(_ transactions: [RelayTransaction], tracksCharge: Bool) async {
        pendingEntitlementSince = nil
        var outcome = SubmitAnswer.noAnswer(.failed)
        for transaction in transactions {
            let answer = await submit(transaction, byPress: true, tracksCharge: tracksCharge)
            if answer == .entitled || outcome != .entitled { outcome = answer }
        }
        switch outcome {
        case .entitled:
            // `take` marked the entitlement when the answer came, before the finish: an answer since then settled it.
            await read()
            endEntitled()
        case .refused(let refusal):
            purchase = Self.pressState(refusal)
            await read()
        case .noAnswer(let reason):
            pressNoAnswer = reason
            purchase = tracksCharge ? .boughtNotConfirmed : .restoreFailed
            await read()
            if purchase == .restoreFailed, Self.isPaying(phase) { purchase = .done }
        }
    }

    /// A press the relay entitled, after its check: S26 while no later answer came (`pendingEntitlementSince`), else the
    /// answer's frame.
    private func endEntitled() {
        if pendingEntitlementSince != nil {
            purchase = .boughtNotConfirmed
        } else {
            purchase = Self.isPaying(phase) ? .done : product.map(PurchaseState.ready) ?? .idle
        }
    }

    /// An answer from read `generation` was applied: the first one later than the relay's entitlement settles it.
    private func answered(generation: Int) {
        guard let since = pendingEntitlementSince, generation > since else { return }
        pendingEntitlementSince = nil
        if purchase == .boughtNotConfirmed {
            purchase = Self.isPaying(phase) ? .done : product.map(PurchaseState.ready) ?? .idle
        }
    }

    private static func pressState(_ refusal: UnconfirmedPurchase) -> PurchaseState {
        switch refusal {
        case .transferLimit: .transferLimit
        case .notImplemented: .notImplemented
        case .updateRequired: .updateRequired
        case .refused, .confirming, .notReached: .refused
        }
    }

    // MARK: - The account

    /// `get_account_state`. Without an identity nothing runs: a read would create one.
    func refresh() async {
        guard running else { return }
        await read()
    }

    /// **Retry** on "Couldn't check" and on the card's unknown state (#1752): the startup check again when it could not
    /// read the identity (never creating one), then the foreground's pass at once, joined if running. A read alone would
    /// apply an old period's answer before the renewal StoreKit holds is sent: a sale offered, Macs lapsed.
    func recheck() async {
        if !running { start() }
        guard running else { return }
        let joined = passTask != nil
        await startPass().value
        // A joined pass may have read before the press: one more pass when its read gave no answer.
        if joined, phase == .unknown { await startPass().value }
    }

    /// A failed read is `.unknown`, never free: no paying phone is sent back to iCloud on a network failure.
    @discardableResult
    private func read() async -> ReadOutcome {
        readGeneration += 1
        let generation = readGeneration
        guard let state = await fetchedState(generation: generation) else { return .failed }
        guard generation == readGeneration else { return .superseded }
        return await apply(state)
    }

    /// nil: no answer, and `.unknown` unless a newer read took over.
    private func fetchedState(generation: Int) async -> RelayAccountState? {
        var speaker: String?
        do {
            // A read registers a phone with no account id: none while a deletion is pending, and none after this
            // phone's account was wiped (a wiped account stays gone until Buy or Restore, whose own account id comes
            // first).
            guard !wipedHere, !wiping else { return nil }
            guard !link.registrationBlocked(), let account = try link.account() else {
                readNoAnswer = .failed
                phase = .unknown
                return nil
            }
            speaker = link.speaker()
            return try await account.state()
        } catch {
            Self.logger.notice("relay account: read failed: \(Self.code(error), privacy: .public)")
            if await wipeIfDeleted(error, speaker: speaker) { return nil }
            if generation == readGeneration {
                readNoAnswer = RelayNoAnswer(error)
                phase = .unknown
                await lapseIfOwed()
            }
            return nil
        }
    }

    /// The newest read failed: an owed lapse goes on the relay's word.
    private func lapseIfOwed() async {
        guard lapseOwed else { return }
        lapseOwed = false
        await lapseRelayMacs()
    }

    private func apply(_ state: RelayAccountState) async -> ReadOutcome {
        let generation = readGeneration
        lapseOwed = false
        let previous = phase
        lastAnsweredAt = now()
        lastAnswer = state
        for target in targets() {
            await target.relayAccountAnswered(paying: state.paying && !state.moved, macs: state.macs)
        }
        // A newer read, or the account's wipe, came during those awaits: this answer writes no flag.
        guard generation == readGeneration else { return .superseded }
        if state.moved {
            movedAway(generation: generation)
        } else if state.paying {
            phase = .paying(grace: state.entitlement == .grace, macs: state.macs)
            defaults.removeObject(forKey: RelayAccountDeletion.accountDeletedKey)
            defaults.removeObject(forKey: RelayAccountDeletion.accountDeletedAtKey)
            defaults.removeObject(forKey: RelayAccountDeletion.accountResetKey)
            write(.holds)
            markPaying()
            answered(generation: generation)
            settle()
            if !Self.isPaying(previous) { endLapses() }
            return .kept
        } else {
            phase = .free(ended: state.entitlement == .expired || state.entitlement == .revoked)
            answered(generation: generation)
        }
        endDone()
        await lapseRelayMacs()
        return .lapsed
    }

    /// The entitlement came back: each hub's kept lapse request is withdrawn on its own, which can mean an iCloud call,
    /// so it holds neither this answer, a press, a loop nor another hub.
    private func endLapses() {
        for target in targets() {
            let key = nextLapseEnd
            nextLapseEnd += 1
            lapseEnds[key] = Task {
                await target.lapseEnded()
                lapseEnds[key] = nil
            }
        }
    }

    private static func isPaying(_ phase: Phase) -> Bool {
        if case .paying = phase { return true }
        return false
    }

    private func markPaying() {
        guard !wasPaying else { return }
        wasPaying = true
        defaults.set(true, forKey: Self.wasPayingKey)
    }

    /// The deletion's wipe starts: a read in flight is dropped before it writes, and no new one starts until the wipe
    /// ends. The wipe sets the deleted-here flag first and then awaits the towers; a paying answer landing there would
    /// clear it, and a relaunch would then make a new relay key unasked.
    func accountWipeBegan() {
        readGeneration += 1
        wiping = true
    }

    /// The wipe stopped at a Keychain error: reads go on (the relay's `ACCOUNT_DELETED` brings the wipe back).
    func accountWipeStopped() {
        wiping = false
    }

    /// The deletion wiped the account: a free phone with no claim, so a later renewal is not sent to a new account
    /// (`renewalAfterDeletionIsNotClaimed`). Nothing held back counts any more.
    /// The loop stops with the old session; the next identity begins a new one.
    func accountWasWiped() {
        // A read in flight lands on a wiped account: it is dropped before it writes (`read`, `synced`, `apply`).
        readGeneration += 1
        wiping = false
        running = false
        lastPassAt = nil
        phase = .free(ended: false)
        clearWasPaying()
        write(.movedAway)
        unconfirmed = nil
        lastAnswer = nil
        // The S26 latch and a press's outcome belonged to the wiped account; a press still running settles its own.
        pendingEntitlementSince = nil
        if !pressRunning, purchase != .loadingProduct { purchase = product.map(PurchaseState.ready) ?? .idle }
    }

    /// This phone's relay account was deleted or reset here and no identity was made since (#3349): the automatic paths (a pass, a
    /// StoreKit update, a slot check) read and claim nothing, as none may make a new identity unasked. Only Buy or
    /// Restore makes one. A phone that never had an account is not held back: its first read registers it, as before.
    private var wipedHere: Bool {
        RelayAccountDeletion.wipedHere(defaults) && (try? link.hasIdentity()) != true
    }

    /// The relay said the account is gone: the deletion wipes it, while `speaker` (the key the call was signed with) is
    /// still the session's. An answer of an older key (wiped since, a Restore's new key in its place) wipes nothing.
    /// True for the relay's word, wiped or not.
    @discardableResult
    private func wipeIfDeleted(_ error: any Error, speaker: String?) async -> Bool {
        guard RelayAccountDeletion.meansDeleted(error) else { return false }
        guard speaker == link.speaker() else {
            Self.logger.notice("relay account: ACCOUNT_DELETED for an older key, ignored")
            return true
        }
        await onAccountDeleted?()
        return true
    }

    /// The moved or ended banner's **OK**.
    func clearWasPaying() {
        wasPaying = false
        defaults.removeObject(forKey: Self.wasPayingKey)
    }

    /// A held-back row counts for nothing from here on: nothing will send it by itself, so no `unconfirmed` stays to promise
    /// that. A press's own screen keeps its **Try Again**.
    private func movedAway(generation: Int) {
        phase = .moved
        write(.movedAway)
        unconfirmed = nil
        answered(generation: generation)
        endDone()
    }

    /// A Done screen follows a later answer of no entitlement: it no longer says Relay is on.
    private func endDone() {
        if purchase == .done { purchase = product.map(PurchaseState.ready) ?? .idle }
    }

    private func write(_ newClaim: SubscriptionClaim) {
        guard claim != newClaim else { return }
        claim = newClaim
        defaults.set(newClaim == .holds, forKey: Self.holdsSubscriptionKey)
    }

    /// Each hub's call can take seconds: a paying answer meanwhile leaves the rest where they are (`endLapses` ran already,
    /// and nothing would clear a record written after it).
    private func lapseRelayMacs() async {
        for target in targets() where target.isOnRelay {
            guard !Self.isPaying(phase) else { return }
            await target.lapseRelay()
        }
    }

    /// An entitlement answer settles the screen. A running press ends on the same answer by itself.
    private func settle() {
        switch purchase {
        case .pending, .boughtNotConfirmed, .refused, .transferLimit, .notImplemented, .updateRequired, .noSubscriptionFound,
             .storeFailed:
            purchase = .done
        default:
            break
        }
    }

    // MARK: - Events

    private func handle(_ event: HostedRelayEvent, speaker: String?) async {
        switch event {
        case .accountDeleted:
            await wipeIfDeleted(HostedRelayError.server(code: .accountDeleted, retryAfter: nil), speaker: speaker)
        case .control(.entitlementExpired, _), .entitlementInactive:
            await syncThenLapse()
        case .control(.subscriptionMoved, _):
            readGeneration += 1
            lapseOwed = false // the lapse below settles it
            movedAway(generation: readGeneration)
            await lapseRelayMacs()
        case .control(.slotRemoved, _):
            await slotCheck(fresh: true)
        case .forbidden:
            await slotCheck(fresh: false)
        case .unsupportedVersion, .attestation(.updateRequired):
            updateRequired = true
        case .attestation(.notSupported):
            readNoAnswer = .attestation
            phase = .unknown
        case .reachable(true):
            updateRequired = false
            pushRegistrar?.reachable()
            await pass()
        case .control, .attestation(.retryLater), .reachable(false):
            break
        }
    }

    /// A `FORBIDDEN` or `SLOT_REMOVED` (relay client Phase 5, ask #1081): the account is read, and a relay-route
    /// hub whose Mac is in none of this phone's slots while it pays hears `relaySlotLost()`. A failed read does
    /// nothing and waits for the next event; a Mac still in a slot (a hub that has not named this phone a reader
    /// yet) does nothing; a phone not paying is the lapse's (`apply`).
    ///
    /// Coalesced (review M5): every refused read of a slot-less phone says `FORBIDDEN`, so one check runs at a time,
    /// an answered read younger than `slotCheckFresh` is used as it stands (the phase's Macs), and a `synced()` pass
    /// running is never superseded: the check runs once it ends.
    /// `fresh` (`SLOT_REMOVED`, a real change): always a new read, as before this check existed.
    private func slotCheck(fresh: Bool) async {
        guard !slotCheckRunning else { return }
        guard syncedRunning == 0 else {
            slotCheckOwed = true
            return
        }
        slotCheckRunning = true
        defer { slotCheckRunning = false }
        guard let macs = await slottedMacs(fresh: fresh) else { return }
        for target in targets() where target.isOnRelay {
            guard let mac = target.relayMacDeviceID, !macs.contains(mac) else { continue }
            await target.relaySlotLost()
        }
    }

    /// The Macs in this phone's slots while it pays (nil: not paying, moved, or no answer): from an answered read
    /// younger than `slotCheckFresh`, else from a new one.
    private func slottedMacs(fresh: Bool) async -> [String]? {
        if !fresh, let at = lastAnsweredAt, abs(now().timeIntervalSince(at)) < Self.slotCheckFresh {
            guard case .paying(_, let macs) = phase else { return nil }
            return macs
        }
        readGeneration += 1
        let generation = readGeneration
        guard let state = await fetchedState(generation: generation), generation == readGeneration else { return nil }
        _ = await apply(state)
        guard state.paying, !state.moved else { return nil }
        return state.macs
    }

    /// The relay said the entitlement ended. A renewal Apple sold and the relay has not seen goes before any lapse (past the
    /// refused ids), so the billing boundary sends no Mac back, unless the read says the subscription moved. The read corrects
    /// the phase: if it answers paying, its answer is the newer one and no Mac goes back to iCloud. A failed read leaves the
    /// relay's word standing.
    private func syncThenLapse() async {
        lapseOwed = true
        let outcome = await synced { await sweep(answered: $0) }
        // A newer read took over: the newest read that finishes settles `lapseOwed` (review M3; PR C final review M4).
        guard outcome != .superseded, lapseOwed else { return }
        lapseOwed = false
        if outcome != .lapsed, !Self.isPaying(phase) { await lapseRelayMacs() }
    }

    // MARK: - The term (relay client Phase 5, Task 17)

    /// The term's check for the Mac `mac`, run by `HubSession.runTerm` in the foreground once a refused link is past its
    /// date. In the order `synced` uses on a refusal: read, send, read again. Every current row the claim allows is sent,
    /// past the refused set, so only this send's answer counts; one the claim holds back is never sent. Then the last
    /// answered read decides (`apply` has already cleared or set each link's mark):
    /// - paying with `mac` in a slot: `.refusalOver`;
    /// - a failed read, a superseded one, or a send that did not reach the relay: `.wait`, with no cap;
    /// - not paying while `purchaseHolds` (a needs-Relay link) and a held purchase, or a row this send got refused with
    ///   `transferLimit`, `notImplemented` or `updateRequired`, is current: `.wait`;
    /// - else `.refusalStands`.
    /// `purchaseHolds` is asked after the read (review I1): the read itself can turn a `.slot` mark into `.lapse`, and the
    /// hold follows the cause the row has then (ask #1100).
    func termCheck(mac: String, purchaseHolds: @MainActor () -> Bool) async -> TermAnswer {
        guard running else { return .wait }
        var sent = TermSend()
        let outcome = await synced { answered in
            guard answered else { return false }
            sent = await termSend()
            return sent.sent
        }
        let heldKnown = await refreshHeld()
        guard !sent.unreachable, outcome != .failed, outcome != .superseded, let state = lastAnswer else { return .wait }
        let paying = state.paying && !state.moved
        if paying, state.macs.contains(mac) { return .refusalOver }
        // An account id that could not be read leaves a held purchase unknown: nothing ends on it.
        if !paying, sent.refusedRow || heldPurchase || !heldKnown, purchaseHolds() { return .wait }
        return .refusalStands
    }

    /// What the term's send came to.
    private struct TermSend {
        var sent = false
        var unreachable = false
        /// A row refused for a reason not about the payment, in this send.
        var refusedRow = false
    }

    private func termSend() async -> TermSend {
        let rows = await currentRows()
        recomputeUnconfirmed(current: rows)
        var result = TermSend()
        for row in rows {
            guard await claimAllows(row) else { continue }
            result.sent = true
            switch await submit(row, byPress: false, tracksCharge: true) {
            case .entitled, .refused(.refused), .refused(.confirming), .refused(.notReached): break
            case .noAnswer: result.unreachable = true
            case .refused(.transferLimit), .refused(.notImplemented), .refused(.updateRequired): result.refusedRow = true
            }
        }
        return result
    }

    /// `heldPurchase` from what StoreKit holds now. Only a moved-away claim can hold a row back from this phone's own
    /// account, so with any other claim nothing is asked of StoreKit. false when this phone's account id could not be
    /// read: `heldPurchase` then keeps its last value.
    @discardableResult
    private func refreshHeld() async -> Bool {
        guard claim == .movedAway else {
            heldPurchase = false
            return true
        }
        let rows = await currentRows().filter { !$0.isRenewal && $0.appAccountToken != nil }
        guard !rows.isEmpty else {
            heldPurchase = false
            return true
        }
        guard let own = await ownAccountID() else { return false }
        heldPurchase = rows.contains { $0.appAccountToken == own }
        return true
    }

    // MARK: - The submit path

    private func isCurrent(_ transaction: RelayTransaction) -> Bool {
        !transaction.revoked && transaction.expiresAt > now()
    }

    /// The rows that still count: current, and not answered in this process.
    private func currentRows() async -> [RelayTransaction] {
        await store.unfinished().filter { isCurrent($0) && !settledIDs.contains($0.id) }
    }

    /// StoreKit is the truth after a restart: a state with no row behind it goes, so **Subscribe** returns when the paid
    /// period ends. A renewal never holds `.confirming` or `.notReached`.
    private func recomputeUnconfirmed(current: [RelayTransaction]) {
        switch unconfirmed {
        case nil:
            break
        case .confirming, .notReached:
            if !current.contains(where: { !$0.isRenewal }) { unconfirmed = nil }
        case .refused, .transferLimit, .notImplemented, .updateRequired:
            if !current.contains(where: { refusedIDs.contains($0.id) }) { unconfirmed = nil }
        }
    }

    /// `Transaction.unfinished` submitted, past the refused ones and those the claim holds back, which stay unfinished and set
    /// no `unconfirmed`. With no answer from the relay nothing is sent, and a charge this phone may send is said as not reached.
    /// Writes no `purchase` but the settling rule. Returns whether anything was sent.
    private func sweep(answered: Bool) async -> Bool {
        // While a deletion is pending nothing goes to the relay; the rows stay unfinished for after it.
        guard !link.registrationBlocked() else { return false }
        let rows = await currentRows()
        recomputeUnconfirmed(current: rows)
        var sent = false
        for row in rows {
            if refusedIDs.contains(row.id) {
                if row.isRenewal { Self.logger.notice("relay account: refused renewal held until the next launch") }
                continue
            }
            guard await claimAllows(row) else { continue }
            guard answered else {
                if !row.isRenewal, unconfirmed == nil { unconfirmed = .notReached }
                continue
            }
            _ = await submit(row, byPress: false, tracksCharge: true)
            sent = true
        }
        return sent
    }

    /// The claim's rule for the automatic paths.
    private func claimAllows(_ row: RelayTransaction) async -> Bool {
        switch claim {
        case .holds:
            return true
        case .movedAway:
            return false
        case .unset:
            guard let token = row.appAccountToken else { return false }
            return await ownAccountID() == token
        }
    }

    /// Kept in the Keychain once known, so no call for a phone that has registered. nil holds the row back: no press.
    private func ownAccountID() async -> UUID? {
        guard !wipedHere, !link.registrationBlocked() else { return nil }
        var speaker: String?
        do {
            guard let account = try link.account() else { return nil }
            speaker = link.speaker()
            return try await account.accountID()
        } catch {
            Self.logger.notice("relay account: no account id for a row: \(Self.code(error), privacy: .public)")
            await wipeIfDeleted(error, speaker: speaker)
            return nil
        }
    }

    /// One `Transaction.updates` delivery. A revoked row is not sent and clears at once; the read decides the phase.
    private func update(_ transaction: RelayTransaction) async {
        if transaction.revoked {
            unconfirmed = nil
            await read()
            return
        }
        guard isCurrent(transaction), !refusedIDs.contains(transaction.id), !settledIDs.contains(transaction.id) else { return }
        if isLateRow(transaction) {
            await confirmLateRow(transaction)
            return
        }
        // Ask to Buy approved in the process that pressed Buy: the press's own row, past the read and the claim.
        // It ends as a press does: S26 while an entitlement no later answer settled (#1752).
        if purchase == .pending, !transaction.isRenewal, let token = transaction.appAccountToken, await ownAccountID() == token,
           purchase == .pending {
            purchase = .confirming
            await confirm([transaction], tracksCharge: true)
            return
        }
        _ = await synced { answered in
            guard answered, await claimAllows(transaction) else { return false }
            _ = await submit(transaction, byPress: false, tracksCharge: true)
            return true
        }
    }

    /// One flight per transaction id: a second caller joins. A press that joined a flight ending in a refusal sends its
    /// own JWS once, which can carry a newer signature.
    private func submit(_ transaction: RelayTransaction, byPress: Bool, tracksCharge: Bool) async -> SubmitAnswer {
        if let flight = flights[transaction.id] {
            let answer = await flight.value
            // A press that joined an automatic flight: its entitlement is marked as its own would have been (#1752).
            if byPress, answer == .entitled, pendingEntitlementSince == nil { pendingEntitlementSince = readGeneration }
            guard byPress, case .refused = answer else { return answer }
            if let next = flights[transaction.id] { return await next.value }
        }
        return await fly(transaction, byPress: byPress, tracksCharge: tracksCharge).value
    }

    private func fly(_ transaction: RelayTransaction, byPress: Bool, tracksCharge: Bool) -> Task<SubmitAnswer, Never> {
        let counts = isCurrent(transaction)
        let tracks = counts && tracksCharge && !transaction.isRenewal
        if tracks, unconfirmed == nil { unconfirmed = .confirming }
        let flight = Task { [self] in
            let answer = await send(transaction)
            flights[transaction.id] = nil
            await take(answer, for: transaction, byPress: byPress, counts: counts, tracksCharge: tracks)
            return answer
        }
        flights[transaction.id] = flight
        return flight
    }

    private func send(_ transaction: RelayTransaction) async -> SubmitAnswer {
        guard !link.registrationBlocked(), !wipedHere else { return .noAnswer(.failed) }
        var speaker: String?
        do {
            guard let account = try link.account() else { return .noAnswer(.failed) }
            speaker = link.speaker()
            switch try await account.submit(jws: transaction.jws) {
            case .active, .grace: return .entitled
            case .none, .expired, .revoked: return .refused(.refused)
            }
        } catch let refusal as RelaySubmitRefusal {
            Self.logger.notice("relay account: submit: \(String(describing: refusal), privacy: .public)")
            switch refusal {
            case .invalidTransaction: return .refused(.refused)
            case .transferLimit: return .refused(.transferLimit)
            case .notImplemented: return .refused(.notImplemented)
            case .updateRequired: return .refused(.updateRequired)
            case .unreachable, .attestationBackoff: return .noAnswer(RelayNoAnswer(refusal))
            }
        } catch {
            Self.logger.notice("relay account: submit failed: \(Self.code(error), privacy: .public)")
            await wipeIfDeleted(error, speaker: speaker)
            return .noAnswer(RelayNoAnswer(error))
        }
    }

    private func take(
        _ answer: SubmitAnswer, for transaction: RelayTransaction, byPress: Bool, counts: Bool, tracksCharge: Bool
    ) async {
        switch answer {
        case .entitled:
            // A press's entitlement, marked when it came (`pendingEntitlementSince`): any answer applied from here on is later.
            if byPress { pendingEntitlementSince = readGeneration }
            refusedIDs.remove(transaction.id)
            unconfirmed = nil
            write(.holds)
            settle()
            if settledIDs.insert(transaction.id).inserted { await store.finish(transaction) }
        case .refused(let refusal):
            refusedIDs.insert(transaction.id)
            if counts { unconfirmed = refusal }
        case .noAnswer:
            if tracksCharge { unconfirmed = .notReached }
        }
    }

    /// An error's type for logs: never a JWS, an id or a relay message.
    nonisolated private static func code(_ error: any Error) -> String {
        String(describing: type(of: error))
    }
}
