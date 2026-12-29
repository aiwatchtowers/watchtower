import Foundation
import os
import WatchtowerInterface
import WatchtowerKit
import WatchtowerSync

/// The phone's one workspace (AOH Task 31, UI spec §5): a tower and its always-on host, paired by their heartbeats'
/// `aoh_link`, shown as one hub that follows the lease. The Kit decides (`AOHWorkspace`, `AOHRefreshRoute`,
/// `AOHSliceSource`, `AOHResendPolicy`); this is the glue that reads the zone and points the screens.
///
/// Writers: `aohZone` / `aohZoneLink`: `refreshWorkspace` (main actor; two reads of the same zone share one relay
/// read, `AOHPeerZoneFetch`; a read whose pair changed or was forgotten while it ran writes nothing) and
/// `forgetWorkspace`. `aohRemembered` / `aohMemory`: `refreshWorkspace` (a pair, a removal, a removal undone by a
/// zone found again) and `forgetWorkspace` (a Forget). `aohKeys` (the ring, in memory and the Keychain):
/// `refreshWorkspace` (`take`, each whole read) and `forgetWorkspace` (`forget`), both on the main actor, so the
/// later one wins. The hosts write the zone; the phone never does.
///
/// Failure paths: the zone unreadable (relay off, refused, unreachable) keeps the last removals and serves from the
/// tower (`.unavailable`); the zone deleted mid-session removes the host: the tower shows alone, the Inbox and
/// refresh go to it, and the host's entry offers Forget; a relaunch reads the removal back from `aohMemory`.
extension AppEnvironment {
    private static let workspaceLogger = Logger(subsystem: "WatchtowerMobile", category: "AOHWorkspace")

    /// The pair the hubs' heartbeats name now, else the one remembered (after a removal the tower's heartbeat drops
    /// its link, and only the memory knows the host). nil while either hub has no session.
    var aohPair: AOHWorkspacePair? {
        let heartbeats = sessions.compactMapValues(\.heartbeat)
        let pair = AOHWorkspacePair.find(heartbeats) ?? aohRemembered?.pair
        guard let pair, sessions[pair.primaryHubID] != nil, sessions[pair.aohHubID] != nil else { return nil }
        return pair
    }

    /// The workspace model over the pair and the last zone read of its link; nil with no pair. A remembered removal
    /// reads as a gone zone whatever the last read said; another link's read is no read of this one.
    var aohWorkspace: AOHWorkspace? {
        guard let pair = aohPair else { return nil }
        let removed = aohRemembered.map { $0.removed && $0.pair == pair } ?? false
        let read = aohZoneLink == pair.workspaceLinkID ? aohZone : nil
        let zone: AOHPeerZoneView = removed ? .gone : read ?? .unavailable(removed: [])
        return AOHWorkspace(primaryHubID: pair.primaryHubID, aohHubID: pair.aohHubID, zone: zone)
    }

    /// The hub list's view of the workspace (`HubListModel.workspace`).
    var workspaceListing: AOHWorkspaceListing? {
        guard let workspace = aohWorkspace, let pair = aohPair else { return nil }
        return AOHWorkspaceListing(
            pair: pair, removed: workspace.isRemovedFromWorkspace(pair.aohHubID),
            aohHolds: workspace.holderHubID == pair.aohHubID
        )
    }

    /// The host holds the lease now: Chats hides New chat and says so (P7 (a)).
    var aohHolds: Bool {
        guard let workspace = aohWorkspace else { return false }
        return workspace.holderHubID == workspace.aohHubID
    }

    /// The line under the switcher chip (§5.1); nil with no workspace, after a removal, or nothing to say.
    func aohSwitcherLine(now: Date) -> AOHSwitcherLine? {
        guard let listing = workspaceListing, !listing.removed, listing.pair.contains(activeHubID ?? "") else {
            return nil
        }
        return AOHSwitcherLine.line(
            heartbeat: sessions[listing.pair.aohHubID]?.heartbeat, holds: listing.aohHolds, now: now
        )
    }

    /// The Inbox's status line (§5.2): the host copying the workspace again, else the lease of an epoch whose key
    /// has not reached the phone.
    var aohInboxStatusLine: String? {
        guard let listing = workspaceListing, !listing.removed, let workspace = aohWorkspace else { return nil }
        if sessions[listing.pair.aohHubID]?.heartbeat?.aohReason == "reseeding" { return TowerText.aohReseeding }
        return workspace.isWaitingForKey ? TowerText.aohWaitingForKey : nil
    }

    /// The session whose Inbox the tab shows: the holder side of the workspace on screen (`AOHSliceSource`), else
    /// the hub on screen.
    var inboxSession: HubSession {
        let active = activeSession
        guard let workspace = aohWorkspace, aohPair?.contains(active.hubID) == true,
              let hub = AOHSliceSource.hubID(for: .inboxItem, in: workspace), let session = sessions[hub]
        else { return active }
        return session
    }

    // MARK: - Reading the zone

    /// Reads the zone once and folds it into `aohZone`; a removal is remembered, and a host on screen gives way to
    /// its tower. Called on pull to refresh and by `refreshWorkspaceHubs`.
    func refreshWorkspace() async {
        aohLastRead = aohNow()
        let heartbeats = sessions.compactMapValues(\.heartbeat)
        if let named = AOHWorkspacePair.find(heartbeats) {
            aohMemory.remember(named)
            aohRemembered = aohMemory.entry
        }
        guard let pair = aohPair else { return }
        // Before the zone is read, so before the lease can move the Inbox to the other hub.
        shareFreshStartClosed()
        // The host is never a hub of its own on screen (D4): its tower shows the workspace.
        if activeHubID == pair.aohHubID { activate(pair.primaryHubID) }
        let read = await aohZoneFetch.read(zone: pair.zone)
        // A Forget, or another link paired, while the read ran: this read is of a workspace no longer here.
        guard aohPair == pair else { return }
        // Read after the await: a read that finished meanwhile is the previous one; another link's view never is.
        // A zone read whole again says itself whether the host is removed: a removal carried only from an earlier
        // view (a NOT_FOUND, kept through a failed read) is not carried into a read with no `removed/` record of it.
        var previous = aohZoneLink == pair.workspaceLinkID ? aohZone : nil
        let readWhole: [AOHPeerZoneRecord]? = if case let .records(records) = read { records } else { nil }
        // The keyboxes first: a lease or a removal sealed under an epoch this read brings opens in the same read.
        if let readWhole { aohKeys.take(readWhole, pair: pair) }
        let removal = readWhole.map { removalRecord(in: $0, pair: pair) }
        if removal == AOHRemovalRecord.none,
           AOHPeerZoneReader.removals(of: previous, aohHubID: pair.aohHubID).contains(pair.aohHubID) {
            previous = nil
        }
        let view = AOHPeerZoneReader.view(
            read, ring: aohKeyRing(), removals: aohRemovalVerifier(pair), previous: previous, hubIDs: pair.hubIDs,
            aohHubID: pair.aohHubID, now: aohNow()
        )
        aohZone = view
        aohZoneLink = pair.workspaceLinkID
        let workspace = AOHWorkspace(primaryHubID: pair.primaryHubID, aohHubID: pair.aohHubID, zone: view)
        if workspace.isRemovedFromWorkspace(pair.aohHubID) {
            aohMemory.markRemoved(pair, confirmed: removal == .opened)
            aohRemembered = aohMemory.entry
            Self.workspaceLogger.info("the always-on host left the workspace")
        } else if removal == AOHRemovalRecord.none, aohRemembered?.removed == true, aohRemembered?.confirmed == false {
            // The zone is there again with no `removed/` record of the host the ring could open later: the NOT_FOUND
            // that removed it was not a deletion. A removal an opened record confirmed stays (`unmarkRemoved`).
            aohMemory.unmarkRemoved(pair)
            aohRemembered = aohMemory.entry
            Self.workspaceLogger.info("the always-on host's zone is back")
        }
        applyRoles()
    }

    /// The workspace keys of the pair's link (`AOHWorkspaceKeys`).
    func aohKeyRing() -> AOHWorkspaceKeyRing {
        guard let pair = aohPair else { return AOHWorkspaceKeyRing() }
        return aohKeys.ring(link: pair.workspaceLinkID)
    }

    /// The check a `removed/` record of the pair must pass (Task 35): signed by the primary's RelayAuth key for
    /// this link; nil when the phone does not know that key.
    func aohRemovalVerifier(_ pair: AOHWorkspacePair) -> AOHRemovalVerifier? {
        aohRelayAuthKey(pair.primaryHubID).map {
            AOHRemovalVerifier(workspaceLinkID: pair.workspaceLinkID, primaryRelayAuth: $0)
        }
    }

    /// The host's `removed/` record in a whole read: opened and signed by the primary for this link and host (the
    /// removal is confirmed); sealed under an epoch the ring lacks yet, or opened while the phone does not know
    /// the primary's RelayAuth key (it may check later: the removal stays pending); or none. A record that does not
    /// open for any other reason (tampered, malformed: forged or foreign) or whose signature does not check (any
    /// zone member can seal one, codex #9) is ignored, logged without content.
    func removalRecord(in records: [AOHPeerZoneRecord], pair: AOHWorkspacePair) -> AOHRemovalRecord {
        let name = AOHPeerZoneReader.removedPrefix + pair.aohHostID
        guard let record = records.first(where: { $0.name == name }) else { return .none }
        let plain: Data
        do {
            plain = try AOHPeerRecord.open(name: record.name, sealed: record.sealed, ring: aohKeyRing())
        } catch AOHPeerRecordError.unknownEpoch {
            return .pending
        } catch {
            Self.workspaceLogger.error("the host's removed/ record does not open; ignored")
            return .none
        }
        guard let verifier = aohRemovalVerifier(pair) else {
            Self.workspaceLogger.info("the host's removed/ record waits for the primary's relay key")
            return .pending
        }
        guard verifier.accepts(name: record.name, plain: plain) else {
            Self.workspaceLogger.error("the host's removed/ record is not the primary's signed removal; ignored")
            return .none
        }
        return .opened
    }

    /// The zone's pace: a hub of the workspace fetched (`HubSession.onFetched`, wired by `AppRoot`) re-reads the
    /// zone when the last read is `workspaceReadEvery` old, so the lease follows the feed's cadence, not only pull.
    static let workspaceReadEvery: TimeInterval = 60

    func workspaceFetched(hubID: String) {
        guard aohPair?.contains(hubID) == true || AOHWorkspacePair.find(sessions.compactMapValues(\.heartbeat)) != nil
        else { return }
        if let last = aohLastRead, aohNow().timeIntervalSince(last) < Self.workspaceReadEvery { return }
        aohLastRead = aohNow()
        Task { await refreshWorkspace() }
    }

    /// Pull to refresh in a workspace: the zone first, then the hub the route names and the hub on screen.
    func refreshWorkspaceHubs(_ trigger: FetchTrigger, active: HubSession) async -> Bool {
        await refreshWorkspace()
        // At once, as `refreshAll`: an asleep tower never holds up the holder's fetch.
        let targets = workspaceRefreshHubs(active: active.hubID).compactMap { sessions[$0] }
        return await withTaskGroup(of: Bool.self) { group in
            for session in targets {
                group.addTask { await session.refresh(trigger) }
            }
            var fetched = false
            for await ok in group where ok { fetched = true }
            return fetched
        }
    }

    /// The hubs a pull fetches: the one on screen and the one the route names (`AOHRefreshRoute`), as the last
    /// zone read left the workspace.
    func workspaceRefreshHubs(active: String) -> [String] {
        var hubs = [active]
        if let workspace = aohWorkspace {
            switch AOHRefreshRoute(workspace) {
            case let .tower(hub), let .wake(hub), let .mailbox(hub), let .asToday(hub):
                // Phase 1 has no wake signal: a host released idle is fetched as it is (its replica).
                if !hubs.contains(hub) { hubs.append(hub) }
            }
        }
        return hubs
    }

    /// A Forget (or any removal) of a hub of the remembered workspace ends it on this phone: the memory and the
    /// last read go. A host linked again later pairs afresh from its heartbeats.
    func forgetWorkspace(hubID: String) {
        guard let entry = aohRemembered, entry.pair.contains(hubID) else { return }
        aohMemory.clear()
        aohRemembered = nil
        aohZone = nil
        aohZoneLink = nil
        aohKeys.forget()
    }

    /// The pair shows one replicated Inbox, so its clearing line is closed on both hubs or on neither: `at`, just
    /// closed on one of them, else the later of what the two keep (a line closed before the phone knew the pair).
    /// Each hub keeps its own copy, so a Forget of one deletes that one's and leaves the other's. A host removed from
    /// the workspace shares nothing any more.
    func shareFreshStartClosed(_ at: Int64? = nil) {
        guard let pair = aohPair, aohRemembered.map({ $0.removed && $0.pair == pair }) != true else { return }
        let centers = [pair.primaryHubID, pair.aohHubID].compactMap { sessions[$0]?.inbox }
        guard let closed = at ?? centers.map(\.freshStartClosedAt).max(), closed != 0 else { return }
        for center in centers { center.keepFreshStartClosed(closed) }
    }

    // MARK: - not_holder

    /// Wires a session's Inbox to resend its `not_holder` refusals (`InboxCenter.resendNotHolder`) and to share its
    /// closed clearing line with the workspace's other hub.
    func wireWorkspace(_ session: HubSession) {
        let hubID = session.hubID
        session.inbox.freshStartLineClosed = { [weak self] at in
            guard let self, aohPair?.contains(hubID) == true else { return }
            shareFreshStartClosed(at)
        }
        session.inbox.pressClock = { [weak self] in self?.aohNow() ?? Date() }
        session.inbox.resendNotHolder = { [weak self] request, pressedAt in
            await self?.resendNotHolder(from: hubID, request, createdAt: pressedAt) ?? false
        }
        session.inbox.queuedPressDropped = { [weak self] in self?.queuedPressDropped(from: hubID) ?? false }
        session.inbox.pressApplied = { [weak self] pressID in self?.pressApplied(from: hubID, pressID) }
    }

    /// A press queued for `hubID` it refused `not_holder` and the holder did not take (`InboxCenter.reroute`): the
    /// Inbox on screen, when it is another hub's, says so and the refusal leaves `hubID`'s row (true); when it is
    /// `hubID`'s own, its row shows the refusal with Retry (false).
    func queuedPressDropped(from hubID: String) -> Bool {
        let shown = inboxSession
        guard shown.hubID != hubID else { return false }
        shown.inbox.noteQueuedPressDropped(hub: sessions[hubID]?.hubName ?? "")
        return true
    }

    /// A press `hubID` refused `not_holder`: sent once to the hub holding the lease now (`AOHResendPolicy`). A lease
    /// read with no holder yet, or naming `hubID` still, is read again after `aohRecheckPause` until the policy says
    /// resend or settle (its bound is the overlay's expiry after `createdAt`, the tap). The refusal wrote nothing on
    /// `hubID`, so the resend is the only write; an app killed before it leaves the press refused here, with Retry.
    /// The holder gets it only when its feed shows the same card as drawn (`InboxCenter.carries`) and its row is
    /// free (`press` sends); otherwise the refusal settles here, so a press is never dropped or sent to another card.
    /// An approval never goes (`carries`): the holder's `a<id>` is always another action, so its refusal stays here.
    /// The resend carries the tap's `press_id` and goes only while both hubs announce `press_ids` (`pressIDsGate`):
    /// a hub that does not dedupe by it could apply the press twice, so the refusal settles here (skew); a heartbeat
    /// not read yet (a cold launch) is waited for as a lease is, within the same bound.
    /// Every way out unsent goes through one check: while a resend of the press may already have gone
    /// (`resendMayHaveGone`), the refusal stays with its same-id Retry, so nothing invites a new press under a new id.
    func resendNotHolder(
        from hubID: String, _ request: @escaping @Sendable (String) -> ActRequest, createdAt: Date
    ) async -> Bool {
        // The refusal stays on `hubID` with its Retry (`InboxCenter.keepRefusal`) when the gate stopped the resend: a
        // hub without `press_ids`, a heartbeat waited for until the press's time ran out, or a resend that may have
        // gone already.
        let keep = { [weak self] in
            if let pressID = request("").pressID { self?.sessions[hubID]?.inbox.keepRefusal(pressID) }
        }
        let sent = await sendOn(from: hubID, request, createdAt: createdAt, keep: keep)
        if !sent, resendMayHaveGone(request("").pressID, from: hubID) { keep() }
        return sent
    }

    /// `resendNotHolder`'s decision and send; false when nothing was sent.
    private func sendOn(
        from hubID: String, _ request: @escaping @Sendable (String) -> ActRequest, createdAt: Date, keep: () -> Void
    ) async -> Bool {
        guard aohWorkspace != nil, aohPair?.contains(hubID) == true else { return false }
        if expiredBeforeResend(createdAt, keep: keep) { return false }
        var waitingForHeartbeat = false
        while true {
            guard let workspace = aohWorkspace, aohPair?.contains(hubID) == true else { return false }
            switch AOHResendPolicy.decide(
                refusalCode: AOHResendPolicy.notHolderCode, triedHubIDs: [hubID], workspace: workspace,
                createdAt: createdAt, now: aohNow()
            ) {
            case .settle:
                // The press's time ran out on a pair whose `press_ids` support is not confirmed (a skew, a heartbeat
                // not read yet), whether this pass waited for a heartbeat or for the lease: the refusal stays with its
                // Retry, as `expiredBeforeResend`. A removal (settled at once) is dropped visibly, as main does.
                let expired = aohNow() >= createdAt.addingTimeInterval(AOHOverlayMatcher.expiry)
                if waitingForHeartbeat || (expired && pressIDsGate() != .on) { keep() }
                return false
            case let .resend(toHubID: holder):
                switch pressIDsGate() {
                case .on:
                    guard let session = sessions[holder], session.inbox.carries(request("")) else { return false }
                    return await session.inbox.press(request, isResend: true)
                case .skew:
                    keep()
                    return false
                case .notKnownYet:
                    waitingForHeartbeat = true
                    do {
                        try await aohRecheckPause()
                    } catch {
                        return false
                    }
                    await refreshWorkspace()
                }
            case .recheckLease:
                waitingForHeartbeat = false
                do {
                    try await aohRecheckPause()
                } catch {
                    return false
                }
                await refreshWorkspace()
            }
        }
    }

    /// Past the press's time before its resend even began (a relaunch replaying a row, or a press that sat in the
    /// outbox and is refused only now): nothing is sent (true). While the pair's `press_ids` support is not confirmed
    /// (a skew, no heartbeat yet) the refusal stays with its Retry (`keep`), as it did when the row was kept; on a
    /// confirmed pair it is dropped visibly as main does (`InboxCenter.reroute`), unless a resend of it may have gone
    /// (`resendNotHolder`'s check).
    private func expiredBeforeResend(_ createdAt: Date, keep: () -> Void) -> Bool {
        guard aohNow() >= createdAt.addingTimeInterval(AOHOverlayMatcher.expiry) else { return false }
        if pressIDsGate() != .on { keep() }
        return true
    }

    /// Whether a resend of `pressID` from `hubID` may have reached another hub: another session's replica (read from
    /// its store, so a relaunch sees it before that hub's Inbox observes it) holds an `inbox_act` row of the press — a
    /// resend is the only way the press gets there, and its row stays until that hub's applied echo (whose
    /// `pressApplied` drops this refusal), or failed. A store that cannot be read, or the pair's other hub with no
    /// session: it may have. The pair is read from the heartbeats or the memory without `aohPair`'s both-sessions
    /// rule, so a holder whose session is not open this launch (its outbox unread) still counts.
    private func resendMayHaveGone(_ pressID: String?, from hubID: String) -> Bool {
        guard let pressID else { return true }
        if let pair = AOHWorkspacePair.find(sessions.compactMapValues(\.heartbeat)) ?? aohRemembered?.pair,
           pair.contains(hubID),
           sessions[hubID == pair.primaryHubID ? pair.aohHubID : pair.primaryHubID] == nil { return true }
        return sessions.contains { id, session in
            guard id != hubID else { return false }
            guard let rows = try? session.store.pendingActions() else { return true }
            return rows.contains { $0.action.kind == .inboxAct && InboxPress.request(of: $0)?.pressID == pressID }
        }
    }
}

/// Whether both hubs of the workspace dedupe Inbox presses by `press_id` (shared press key spec §4.3), read from the
/// heartbeats the phone has (`WorkbenchReplicaModel`).
enum PressIDsGate: Equatable {
    /// Both announce `press_ids`: a `not_holder` press may go to the other hub.
    case on
    /// A hub's heartbeat lacks it (an older build): no resend, the refusal stays with its Retry.
    case skew
    /// A heartbeat not read yet: wait, as for a lease recheck.
    case notKnownYet
}

extension AppEnvironment {
    /// A heartbeat read without `press_ids` wins over one not read yet: the skew is known, waiting cannot clear it.
    func pressIDsGate() -> PressIDsGate {
        guard let pair = aohPair else { return .notKnownYet }
        let beats = [pair.primaryHubID, pair.aohHubID].map { sessions[$0]?.workbenchReplica.snapshot.heartbeat }
        if beats.contains(where: { $0 != nil && $0?.capabilities?.pressIDsOn != true }) { return .skew }
        return beats.contains { $0 == nil } ? .notKnownYet : .on
    }

    /// A press applied on `hubID`: the other hub of its workspace drops its kept refusal of it (spec §5 case 2).
    func pressApplied(from hubID: String, _ pressID: String) {
        guard let pair = aohPair, pair.contains(hubID) else { return }
        let other = hubID == pair.primaryHubID ? pair.aohHubID : pair.primaryHubID
        sessions[other]?.inbox.forgetPress(pressID)
    }
}

/// The always-on host's `removed/` record in a whole zone read (`AppEnvironment.removalRecord`).
enum AOHRemovalRecord: Equatable {
    case none
    case pending
    case opened
}
