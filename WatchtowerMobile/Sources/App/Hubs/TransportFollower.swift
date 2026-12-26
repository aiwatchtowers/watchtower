import Foundation
import os
import WatchtowerSync

/// What the transport follower needs from the app (`AppRoot`): the hub's row, its keys, the relay account, and the
/// route move itself.
@MainActor
protocol TransportFollowerHost: AnyObject {
    /// The hub's registry row's link; nil when it has none (a link being made, a hub being removed).
    func followerLink(hubID: String) -> LinkRecord?
    /// The newest epoch the Keychain holds for the hub; nil while it cannot be read (locked).
    func newestEpoch(hubID: String) -> UInt32?
    /// Whether this phone may use the relay to reach `link`'s Mac, asked at the switch: `.unknown` when the relay
    /// did not answer.
    func relayUse(for link: LinkRecord) async -> RelayUse
    /// This phone's iCloud account (its user record name), read now; nil when it cannot be read (signed out,
    /// restricted, the read failed).
    func iCloudAccount() async -> String?
    /// The keybox of a `transport_switched`, opened with the hub's session; nil when it does not open.
    func openSwitchKeybox(_ sealed: Data, hubID: String) async -> Keybox?
    /// Merges `keybox`'s epoch keys into the Keychain; false when they could not be stored.
    func mergeSwitchKeys(_ keybox: Keybox, hubID: String) async -> Bool
    /// This phone's offer for the hub, drawn and saved when it holds none (`HubSession.relayOffer`); nil when no ack
    /// would carry it or no link is stored. Throws while the Keychain is locked.
    func relayOffer(hubID: String) async throws -> Data?
    /// Erases the hub's two private ephemeral keys, stored pairs kept (`HubLinkKeys.clearingEphemeral`); false when the
    /// Keychain could not be written.
    func clearEphemeral(hubID: String) -> Bool
    /// Erases the hub's private ephemeral keys and every stored pair (`HubLinkKeys.droppingEphemeral`): an opened
    /// `hub_on_relay` proves the hub cleared them. false when the Keychain could not be written.
    func dropEphemeral(hubID: String) -> Bool
    /// The phone's relay key source is gone (a lapse, a lost slot, the hub's word that it runs without this phone):
    /// the feed's parked mark goes and the feed stops silently at a pending record (`HubSession.keySourceGone`).
    func relayKeySourceGone(hubID: String) async
    /// The marks that took the key source away are gone (a marker toward the relay cleared `macMoved`): the feed reads
    /// again unless another mark stands (`HubSession.keySourceBack`).
    func relayKeySourceBack(hubID: String) async
    /// Saves `link` on its registry row in one write; false when it was not written.
    func persistRoute(_ link: LinkRecord) -> Bool
    /// Puts the hub's session on its row's route once the session's current fetch ended.
    func moveSession(hubID: String)
}

/// Executes `TransportFollowerPolicy`'s commands for one hub (sim rules 12a, 13 and R32; relay client Phase 3 Task 11).
/// It hears the hub's `transport_switched` and `hub_on_relay` controls (from `RelayFeed`) and its transport marker
/// (from `ReplicaHydrator`); the policy decides, this class acts on the hub's session and registry row.
///
/// State: the route and the transport left are the registry row's (`LinkRecord.transport`, `leftTransport`, with
/// `switchedBy` and `switchedAt`); the newest epoch is the Keychain's. A move to the relay, or a `requestAnswered` naming
/// the relay, ends a pending upgrade from iCloud as `switched` (`LinkRecord.relayUpgrade`, Phase 3b Task 19); while one
/// waits, the policy takes a same-epoch `transport_switched{relay}` on iCloud as that move
/// (`FollowerState.relaySwitchRequested`). A move is made crash-safe by its order:
/// 1. the outbox stops writing (`holdFlushes`), then its unechoed actions are queued again for the new transport
///    (rule 13) or listed as Not delivered (R32);
/// 2. the new route is written to the row, in one registry write;
/// 3. the switch's keybox is merged; on iCloud the private ephemeral keys are erased right after it (relay client
///    Phase 5: the hub cleared this phone's offer when it left the relay; stored pairs stay for resends);
/// 4. only then is the control reported handled (the feed marks and deletes it), and the session is rebuilt on the
///    new route's own store once its fetch ended (`TransportFollowerHost.moveSession`): a new session on the same
///    replica, whose tokens reset at open (`ReplicaStore.adoptRoute`), so the outbox, controls, keys and the alert
///    watermark stay.
/// A kill before step 2 leaves the phone on its route with its actions queued there (sent again as written); after
/// it, the control read again answers `requestAnswered` (same epoch, same route) and changes nothing twice.
@MainActor
final class TransportFollower {
    let hubID: String
    private let outbox: ActionOutbox
    private weak var host: (any TransportFollowerHost)?
    private let now: @MainActor () -> Date
    /// Executes the policy's `requestSwitch` (a lapse's request toward iCloud): set by the hub's `TransportRequester`.
    var onRequestSwitch: (@MainActor (TransportKind, String) async -> Void)?
    /// Withdraws an open request toward iCloud once a move to iCloud left this phone behind (#2381): its queued row and
    /// its iCloud copy. Takes the request's control id; returns the record withdrawn once both are gone, nil otherwise.
    /// Set by the hub's `TransportRequester`.
    var onRequestLeftBehind: (@MainActor (String) async -> TransportRequestRecord?)?
    /// Called once a decision has ended `hubOnRelayAt` on the row (a later move, or the hub's answer for where it runs):
    /// the session forgets the `hub_on_relay` it read (`HubSession.forgetHubOnRelay`), set by `AppRoot.wire`.
    var onHubOnRelayEnded: (@MainActor () -> Void)?
    /// The opened keybox of each `transport_switched` being decided, by control id.
    private var keyboxes: [String: Keybox] = [:]
    /// The last decision started: each one waits for the one before (`handle(_:)`), so the feed, the hydrator and the
    /// side reader never interleave two decisions of this hub.
    private var lastDecision: Task<Bool, Never>?
    nonisolated private static let logger = Logger(subsystem: "WatchtowerMobile", category: "TransportFollower")

    init(hubID: String, outbox: ActionOutbox, host: any TransportFollowerHost, now: @escaping @MainActor () -> Date = Date.init) {
        self.hubID = hubID
        self.outbox = outbox
        self.host = host
        self.now = now
    }

    // MARK: - Inputs

    /// A `transport_switched` or `hub_on_relay` this session's feed read on `on`: true once decided (the feed marks it
    /// handled and deletes it), false to read it again later. A malformed one is decided as dropped.
    func handle(control: ControlPayload, on transport: TransportKind) async -> Bool {
        switch control.kind {
        case .hubOnRelay:
            return await handle(.hubOnRelay(controlID: control.id))
        case .transportSwitched:
            guard let raw = control.target, let target = TransportKind(rawValue: raw), let epoch = control.epoch,
                  let by = control.by, let at = control.at else {
                Self.logger.warning("transport_switched \(control.id, privacy: .public) malformed, dropped")
                return true
            }
            var opened = false
            if let text = control.keybox, let sealed = WireBytes.fromBase64URL(text),
               let keybox = await host?.openSwitchKeybox(sealed, hubID: hubID) {
                keyboxes[control.id] = keybox
                opened = true
            }
            defer { keyboxes[control.id] = nil }
            return await handle(.switched(
                target: target, epoch: epoch, by: by, at: at, keyboxOpened: opened, controlID: control.id, on: transport))
        default:
            return false
        }
    }

    /// The hub's transport marker read on `on`: true once decided.
    func handle(marker: TransportMarker, on transport: TransportKind) async -> Bool {
        await handle(.marker(target: marker.target, epoch: marker.epoch, by: marker.by, at: marker.at, on: transport))
    }

    /// One input through the policy, its commands executed: true once decided (a control's `markHandled`, or a
    /// marker's decision), false when the policy leaves it for later or a step could not be done. Decisions of this
    /// hub run one at a time, in call order. `stampedBy`: who switched, written by a move to iCloud this input makes in
    /// place of the policy's (the relay account deletion's, #3349), at the move's own time; nothing when no move is
    /// written.
    func handle(_ input: FollowerInput, by stampedBy: String? = nil) async -> Bool {
        let previous = lastDecision
        let decision = Task {
            _ = await previous?.value
            return await self.decide(input, stampedBy: stampedBy)
        }
        lastDecision = decision
        return await decision.value
    }

    /// Whose iCloud account the phone is on, read only for a Relay-made link's move to CloudKit (#2381).
    private enum Account {
        case unread, owner, another
    }

    private func decide(_ input: FollowerInput, account: Account = .unread, stampedBy: String?) async -> Bool {
        guard let host, let asked = host.followerLink(hubID: hubID) else { return false }
        let canUseRelay = await relayUse(input, asked, host)
        // Read again after the relay call: the row may have moved meanwhile.
        guard let link = host.followerLink(hubID: hubID) else { return false }
        guard let epoch = host.newestEpoch(hubID: hubID) else {
            Self.logger.notice("transport input waits for the Keychain")
            return false
        }
        let state = FollowerState(
            route: link.transport ?? .cloudKit, newestEpoch: epoch, canUseRelay: canUseRelay,
            leftTransport: link.leftTransport, relaySwitchRequested: Self.upgradeRequested(link),
            hasOtherRoute: link.offersCloudKit && account != .another, macMovedEpoch: link.macMoved)
        let (next, decided) = TransportFollowerPolicy.decide(input, state: state, now: now())
        var commands = decided
        if account == .unread, Self.ownerAccountDecides(input, state: state, commands: commands, link: link) {
            guard let read = await host.iCloudAccount() else {
                Self.logger.notice("a move to iCloud waits for the phone's iCloud account")
                return false
            }
            // Decided again on the row as it stands after the read.
            return await decide(input, account: read == link.ownerName ? .owner : .another, stampedBy: stampedBy)
        }
        // A move to iCloud ends a move marked before (while the phone was on another account, say), which parks the feed.
        if link.macMoved != nil, Self.movesToCloudKit(commands), !commands.contains(.clearMoved) { commands.append(.clearMoved) }
        guard !commands.isEmpty else {
            Self.logger.notice("transport input left for a later pass")
            return false
        }
        return await execute(
            commands, next: next, link: link, input: input, canUseRelay: canUseRelay, stampedBy: stampedBy, host: host
        )
    }

    /// A link made over a Relay pairing slot (no `userRecordName`) reaches its Mac's iCloud only on the Mac owner's
    /// Apple ID (#2381). When the policy would move it to CloudKit only because the hub offers CloudKit, the phone's
    /// account decides: another account would open its own private database and lose the tower, so the link is left
    /// behind as one with no other route (a move marked, S59; a lost slot's term); an account that cannot be read
    /// decides nothing yet, and the input is handed again (the feed's next cycle, the hydrator's next pass, the next
    /// slot check). Also asked when a switch's keybox did not open: another account is left behind without it, while
    /// the owner still needs it to follow. A code with no owner (a Mac already on Relay issues one) cannot tell, and
    /// follows as before.
    private static func ownerAccountDecides(
        _ input: FollowerInput, state: FollowerState, commands: [FollowerCommand], link: LinkRecord
    ) -> Bool {
        guard link.userRecordName.isEmpty, !link.ownerName.isEmpty, state.hasOtherRoute else { return false }
        var without = state
        without.hasOtherRoute = false
        let alone = TransportFollowerPolicy.decide(input, state: without, now: .distantPast).commands
        if movesToCloudKit(commands) { return !movesToCloudKit(alone) }
        // Left behind without the keybox: the move marked now, or already marked (a marker read first), when the
        // control is only handled.
        guard commands.isEmpty, !alone.isEmpty else { return false }
        return alone.allSatisfy { command in
            switch command {
            case .withdrawUnechoed, .markMoved, .markHandled: return true
            default: return false
            }
        }
    }

    private static func movesToCloudKit(_ commands: [FollowerCommand]) -> Bool {
        commands.contains { command in
            if case .moveRoute(to: .cloudKit, _, _, _) = command { return true }
            return false
        }
    }

    /// An upgrade's `transport_switch{relay}` waits for its answer (relay client Phase 3b Task 19): the policy then
    /// takes a same-epoch `transport_switched{relay}` on iCloud as the move (`FollowerState.relaySwitchRequested`).
    private static func upgradeRequested(_ link: LinkRecord) -> Bool {
        guard let upgrade = link.relayUpgrade else { return false }
        return upgrade.isPending && upgrade.step == .requested
    }

    /// Asked only when the input could lead to the relay (the policy reads it nowhere else).
    private func relayUse(_ input: FollowerInput, _ link: LinkRecord, _ host: any TransportFollowerHost) async -> RelayUse {
        switch input {
        case .switched(target: .relay, _, _, _, _, _, _), .marker(target: .relay, _, _, _, _), .hubOnRelay:
            return await host.relayUse(for: link)
        default:
            return .unknown
        }
    }

    // MARK: - Commands

    /// What one decision asks for, gathered so it runs in the crash-safe order.
    private struct Plan {
        var merge = false
        var move: (to: TransportKind, by: String, at: Date)?
        var resend = false
        var ack: UInt32?
        var listUndelivered = false
        var handled = false
        var decided = false
        var answered = false
        var requestSwitch: (target: TransportKind, reason: String)?
        var withdraw = false
        var dropEphemeral = false
        var refused: RelayRefusal?
        /// A relay-only link read its Mac's move to iCloud in this epoch (S59).
        var moved: UInt32?
        var clearsMoved = false

        /// Relay client Phase 5's commands: withdraw, drop the keys, start the term, mark or clear a move.
        mutating func takeReaderStatus(_ command: FollowerCommand) {
            switch command {
            case .withdrawUnechoed: withdraw = true
            case .dropEphemeral: dropEphemeral = true
            case .markRefused(let cause): refused = cause
            case .markMoved(let epoch): moved = epoch
            case .clearMoved: clearsMoved = true
            default: break
            }
        }
    }

    /// The move with `stampedBy` as who switched it, for a move to iCloud, at the move's own time (G3): the deletion's
    /// reason rides the move's own write, so no move writes none (#3349, F4).
    private static func stamped(
        _ move: (to: TransportKind, by: String, at: Date)?, _ stampedBy: String?
    ) -> (to: TransportKind, by: String, at: Date)? {
        guard let move, let stampedBy, move.to == .cloudKit else { return move }
        return (move.to, stampedBy, move.at)
    }

    /// The commands gathered into one plan.
    private static func plan(_ commands: [FollowerCommand]) -> Plan {
        var plan = Plan()
        for command in commands {
            switch command {
            case .mergeKeybox: plan.merge = true
            case .requestAnswered:
                logger.notice("the hub answered on the transport the phone is on")
                plan.answered = true
            case let .moveRoute(to, _, by, at): plan.move = (to, by, at)
            case .resendUnechoedOnNewTransport: plan.resend = true
            case .sendEpochAck(let epoch): plan.ack = epoch
            case .listUnechoedAsUndelivered: plan.listUndelivered = true
            case .drainMailbox(let kind): logger.notice("the \(kind.rawValue, privacy: .public) mailbox is left to drain")
            case .pollOtherMailbox: break
            case let .requestSwitch(target, reason):
                plan.requestSwitch = (target, reason)
                plan.decided = true
            case .markHandled: plan.handled = true
            case .ignore: plan.decided = true
            case .withdrawUnechoed, .dropEphemeral, .markRefused, .markMoved, .clearMoved: plan.takeReaderStatus(command)
            }
        }
        return plan
    }

    private func execute(
        _ commands: [FollowerCommand],
        next: FollowerState,
        link: LinkRecord,
        input: FollowerInput,
        canUseRelay: RelayUse,
        stampedBy: String?,
        host: any TransportFollowerHost
    ) async -> Bool {
        let plan = Self.plan(commands)
        let moves = plan.move.map { $0.to != (link.transport ?? .cloudKit) } ?? false
        if let move = plan.move, let refusal = Self.refusal(move.to, link: link) {
            // Before anything moves: the outbox is neither held nor emptied, and the control stays.
            Self.logger.error("\(refusal, privacy: .public)")
            return false
        }
        guard await moveOutbox(plan, moves: moves) else { return false }
        await keySource(input, plan, host: host)
        let effects = RequestEffects(plan: plan, moves: moves, endedRequest: await requestLeftBehind(plan, link: link))
        if let move = Self.stamped(plan.move, stampedBy), !persist(move, next: next, effects: effects, host: host) {
            // Nothing moved: the session goes on on its route, so its outbox writes there again.
            if moves { await outbox.releaseFlushes() }
            return false
        }
        if plan.move == nil, !persistRequestState(effects, host: host) { return false }
        hubOnRelayEnded(effects)
        if plan.merge {
            guard case let .switched(_, _, _, _, _, controlID, _) = input, let keybox = keyboxes[controlID],
                  await host.mergeSwitchKeys(keybox, hubID: hubID) else { return false }
        }
        // After the merge, so a kill before it keeps the keys the keybox may be sealed to. A pass read again after a
        // failed clear answers `requestAnswered` on iCloud and clears then.
        guard eraseKeys(plan, next: next, input: input, host: host) else { return false }
        if let ack = plan.ack, let newest = host.newestEpoch(hubID: hubID), newest >= ack {
            await acknowledge(ack, offering: next.route == .relay, host: host)
        }
        if moves {
            Self.logger.notice("the hub moved to \(next.route.rawValue, privacy: .public) in epoch \(next.newestEpoch, privacy: .public)")
        }
        // Whenever the policy moved the route, not only when this pass changed the row: a pass that persisted the move
        // and then failed (a keybox merge, say) left the session on the old route, and the next pass finds the row
        // already moved. The host skips a session already on the row's route.
        if plan.move != nil {
            host.moveSession(hubID: hubID)
        }
        if plan.answered, case .switched(.relay, _, _, _, _, _, _) = input, !upgradeAnswered(host: host) { return false }
        if let ask = plan.requestSwitch { await onRequestSwitch?(ask.target, ask.reason) }
        if plan.clearsMoved { await host.relayKeySourceBack(hubID: hubID) }
        if case .marker = input { return true }
        return plan.handled || plan.decided
    }

    /// Once the row no longer holds `hubOnRelayAt`, the session forgets the `hub_on_relay` it read.
    private func hubOnRelayEnded(_ effects: RequestEffects) {
        guard effects.clearsHubOnRelay else { return }
        onHubOnRelayEnded?()
    }

    /// The hub answered a pending upgrade's request that it runs on the relay, where the phone already is (relay client
    /// Phase 3b Task 19): the upgrade ends as `switched`. An answer naming iCloud is no switch and leaves it waiting. false when the row could not be written (the control is read again).
    private func upgradeAnswered(host: any TransportFollowerHost) -> Bool {
        guard var link = host.followerLink(hubID: hubID), var upgrade = link.relayUpgrade, upgrade.isPending,
              upgrade.step == .requested else { return true }
        upgrade.step = .switched
        link.relayUpgrade = upgrade
        return host.persistRoute(link)
    }

    /// Step 1: on a move the outbox stops writing; unechoed actions go back to the queue for the new transport, or
    /// to Not delivered. false when the replica could not be written.
    private func moveOutbox(_ plan: Plan, moves: Bool) async -> Bool {
        do {
            // Before anything is listed: a withdrawn action can never be applied, so its Retry cannot run it twice.
            if plan.withdraw { try await outbox.withdrawUnechoed() }
            if moves { await outbox.holdFlushes() }
            if plan.resend, let target = plan.move?.to { try await outbox.resendUnechoed(onNewTransport: target) }
            if plan.listUndelivered { try await outbox.listUnechoedAsUndelivered(reason: .hubOnRelay) }
            return true
        } catch {
            Self.logger.error("outbox not moved: \(String(describing: error), privacy: .public)")
            // The route is not written either: the session goes on where it is.
            if moves { await outbox.releaseFlushes() }
            return false
        }
    }

    /// Queued in the replica: on a move, the new session's outbox writes it on the new transport. On the relay it
    /// carries this phone's offer, saved before the ack is queued (relay client Phase 5); on iCloud none. An offer
    /// that cannot be drawn (locked) queues no ack: the new session's boot sends it with the offer.
    private func acknowledge(_ epoch: UInt32, offering: Bool, host: any TransportFollowerHost) async {
        do {
            let nextKX: Data?
            if offering {
                guard let offer = try await host.relayOffer(hubID: hubID) else { return }
                nextKX = offer
            } else {
                nextKX = nil
            }
            try await outbox.enqueueEpochAck(epoch: epoch, nextKX: nextKX)
        } catch {
            Self.logger.warning("epoch_ack not queued: \(String(describing: error), privacy: .public)")
        }
    }

    /// After the merge, so a kill before it keeps the keys the keybox may be sealed to: an opened `hub_on_relay` drops
    /// every relay key (the hub cleared them before it wrote the notice); a follow to iCloud erases the private keys,
    /// stored pairs kept; a lost slot erases nothing. false when the Keychain could not be written.
    private func eraseKeys(_ plan: Plan, next: FollowerState, input: FollowerInput, host: any TransportFollowerHost) -> Bool {
        if plan.dropEphemeral { return host.dropEphemeral(hubID: hubID) }
        guard next.route == .cloudKit, plan.move != nil || plan.answered || plan.merge, !Self.keepsKeys(input) else { return true }
        return host.clearEphemeral(hubID: hubID)
    }

    /// A lapse, a lost slot or the hub's word that it runs without this phone ends its relay key source.
    private func keySource(_ input: FollowerInput, _ plan: Plan, host: any TransportFollowerHost) async {
        if Self.endsKeySource(input, plan) { await host.relayKeySourceGone(hubID: hubID) }
    }

    /// A lost slot erases no key, even when the phone moves to iCloud for it: the hub may not have acted yet, and a slot
    /// given back meanwhile must still open a keybox sealed to the offer (F17). Its `hub_on_relay` drops them later.
    private static func keepsKeys(_ input: FollowerInput) -> Bool {
        if case .slotLost = input { return true }
        return false
    }

    /// A lapse, a lost slot or the hub's word that it runs without this phone ends its relay key source.
    private static func endsKeySource(_ input: FollowerInput, _ plan: Plan) -> Bool {
        switch input {
        case .relayLapsed, .slotLost: true
        default: plan.listUndelivered || plan.moved != nil
        }
    }

    /// Why the link cannot take `target`, or nil: a move to the relay needs the Mac's relay id (`relayUse` is `.no`
    /// without it, so the policy never asks); a move to CloudKit needs a hub that offers it (a relay-only hub's
    /// CloudKit zones do not exist, and a missing zone would end the link).
    private static func refusal(_ target: TransportKind, link: LinkRecord) -> String? {
        switch target {
        case .relay:
            return link.relayMacDeviceID == nil ? "a move to the relay without the tower's relay id, refused" : nil
        case .cloudKit:
            guard let offered = link.hubTransports, !offered.contains(TransportKind.cloudKit.rawValue) else { return nil }
            return "a move to CloudKit for a hub that offers only the relay, refused"
        }
    }

    /// The row takes the route, who switched and when, and the transport left, in one write (`refusal` checked
    /// first). Applied to the row as it stands now, not the one read before the move's awaits: a newer write meanwhile
    /// (an answered account read clearing `relayRefused`, the term's `termReadAt`) is kept, as the writers table
    /// says the newest event wins. No row left (unlinked meanwhile): nothing moves.
    private func persist(
        _ move: (to: TransportKind, by: String, at: Date),
        next: FollowerState,
        effects: RequestEffects,
        host: any TransportFollowerHost
    ) -> Bool {
        guard let link = host.followerLink(hubID: hubID) else { return false }
        var moved = link
        switch move.to {
        case .relay:
            guard let mac = link.relayMacDeviceID else { return false }
            moved.setRelay(mac: mac)
            moved.leftTransport = next.leftTransport
            // An upgrade under way (or refused meanwhile) ends here: the hub is on the relay with this phone.
            if var upgrade = moved.relayUpgrade, upgrade.step != .switched {
                upgrade.step = .switched
                upgrade.refusal = nil
                upgrade.retryAt = nil
                moved.relayUpgrade = upgrade
            }
        case .cloudKit:
            moved.setCloudKit(left: next.leftTransport)
        }
        if !move.by.isEmpty {
            moved.switchedBy = move.by
            moved.switchedAt = move.at
        }
        effects.apply(to: &moved, at: now())
        guard moved != link else { return true }
        return host.persistRoute(moved)
    }

    /// What a decision does to this phone's request toward iCloud and to `hubOnRelayAt` (relay client Phase 4
    /// Task 5), written with the move when there is one.
    private struct RequestEffects {
        /// The request is over: the hub moved (so the route is no longer the one it was made on), answered with the
        /// transport it runs on, or stays on the relay without this phone.
        let clearsRequest: Bool
        /// The request a move to iCloud left behind (S59, #2381) and that was withdrawn: cleared while the row still
        /// holds it.
        let endedRequest: TransportRequestRecord?
        /// The hub stays on the relay for another paying phone (`hub_on_relay`, or a move to the relay this phone
        /// cannot follow): only `withoutHub` lists the unechoed actions as Not delivered.
        let setsHubOnRelay: Bool
        /// A later move, or the hub's answer for where it runs, ends that.
        let clearsHubOnRelay: Bool
        /// A relay-only link the relay refuses starts its term, once (`LinkRecord.relayRefused`).
        let refused: RelayRefusal?
        /// A move to iCloud this relay-only link cannot follow (S59), or a marker that says the Mac is back.
        let moved: UInt32?
        let clearsMoved: Bool

        init(plan: Plan, moves: Bool, endedRequest: TransportRequestRecord?) {
            self.endedRequest = endedRequest
            refused = plan.refused
            moved = plan.moved
            clearsMoved = plan.clearsMoved
            let routeMoved = plan.move != nil
            setsHubOnRelay = plan.listUndelivered
            clearsRequest = moves || plan.answered || plan.listUndelivered
            // A newer-epoch move or marker toward the route the phone is already on (an iCloud phone, the Mac back on
            // iCloud) moves nothing but still ends it.
            clearsHubOnRelay = !plan.listUndelivered && (routeMoved || plan.answered)
        }

        func apply(to link: inout LinkRecord, at date: Date) {
            if let refused, link.relayRefused == nil { link.relayRefused = RelayRefusedRecord(since: date, cause: refused) }
            if let moved, moved > (link.macMoved ?? 0) { link.macMoved = moved }
            if clearsMoved { link.macMoved = nil }
            if clearsRequest || (endedRequest != nil && link.transportRequest == endedRequest) { link.transportRequest = nil }
            if setsHubOnRelay {
                link.hubOnRelayAt = date
            } else if clearsHubOnRelay {
                link.hubOnRelayAt = nil
            }
        }
    }

    /// The open request a move to iCloud left behind (#2381), once withdrawn (queued row, iCloud copy); nil when none
    /// is open or it could not be withdrawn (it then stays, and ends by the day limit).
    private func requestLeftBehind(_ plan: Plan, link: LinkRecord) async -> TransportRequestRecord? {
        guard plan.moved != nil, let request = link.transportRequest else { return nil }
        return await onRequestLeftBehind?(request.controlID)
    }

    /// The request and `hubOnRelayAt` of a decision that moves nothing, on the row as it stands now (the request
    /// pass may have written it meanwhile). false when the row could not be written.
    private func persistRequestState(_ effects: RequestEffects, host: any TransportFollowerHost) -> Bool {
        guard var fresh = host.followerLink(hubID: hubID) else { return true }
        let before = fresh
        effects.apply(to: &fresh, at: now())
        guard fresh != before else { return true }
        return host.persistRoute(fresh)
    }
}
