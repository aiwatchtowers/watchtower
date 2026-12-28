import Foundation
import os
import WatchtowerSync

private let pendingSwitchLogger = Logger(subsystem: "WatchtowerMobile", category: "PendingSwitch")

/// The wait between two looks for the hub's answer while a switch of transport is pending (`HubSession.pendingSwitch`).
@MainActor
final class PendingSwitchTimer {
    private var task: Task<Void, Never>?
    /// A test's own wait, in place of the session's: the session has other waits as long as this one.
    var sleep: (@Sendable (Duration) async throws -> Void)?

    var isRunning: Bool { task != nil }

    /// Runs `tick` after each `SessionCadence.pendingSwitchInterval` of `sleep`, until it returns false or `stop()`.
    /// One already running goes on as it is.
    func start(sleep: @escaping @Sendable (Duration) async throws -> Void, tick: @escaping @MainActor () -> Bool) {
        guard task == nil else { return }
        let sleep = self.sleep ?? sleep
        task = Task { [weak self] in
            while true {
                do {
                    try await sleep(SessionCadence.pendingSwitchInterval)
                } catch {
                    break
                }
                // `stop()` already forgot this task, and may have been followed by another start.
                guard !Task.isCancelled else { return }
                guard tick() else { break }
            }
            if !Task.isCancelled { self?.task = nil }
        }
    }

    func stop() {
        task?.cancel()
        task = nil
    }
}

/// A switch of the hub's transport this phone asked for: the upgrade to the relay and the request toward iCloud.
extension HubSession {
    /// Upgrades this iCloud link to the relay (steps 0–5 of Task 19): resumable, each step persisted on the hub's
    /// `LinkRecord` before the next. A definite refusal ends it and is kept there for Phase 4's screen. A session with
    /// no upgrade wired (the demo) cannot upgrade.
    func upgradeToRelay() async -> RelayUpgradeOutcome {
        guard let relayUpgrader else { return .refused(.relayOff) }
        return await relayUpgrader.upgrade()
    }

    /// Asks the Mac to move this phone to iCloud: from route `.relay` only (toward the relay the owner goes through
    /// `upgradeToRelay()`; on an iCloud route the Mac is already there and nothing is written). The record is written
    /// first, then the same control id goes through the outbox and, sealed, into the iCloud mailbox; a pass retries
    /// what is missing. `reason` is the hub's own word for a move that spares its other phones; a **Try Again** passes
    /// the record's. A session with no request wired (the demo) cannot ask.
    func requestTransport(reason: String?) async -> TransportRequestOutcome {
        guard let transportRequester else { return .refused(.unavailable) }
        return await transportRequester.request(reason: reason)
    }

    /// Starts or stops `pendingSwitch`: it runs while the app is active and the hub's answer is awaited, on the row's own
    /// word (an upgrade at `.requested`, an open request toward iCloud). A fetch that fails or never returns starts no
    /// `resumeAfterFetch()`, so without it a phone on a silent iCloud would never read the answer on the relay. Called when
    /// the app becomes active or leaves, when the two are wired, and when a request is filed; an answer ends it at the
    /// next tick. A row that cannot be read says nothing about the request: the timer goes on and that tick is skipped.
    func pendingSwitchChanged() {
        guard isActive, !stopped, awaitsSwitchAnswer() != false else { return pendingSwitch.stop() }
        pendingSwitch.start(sleep: sleep) { [weak self] in
            guard let self, let awaits = awaitsSwitchAnswer() else { return self != nil }
            guard awaits else { return false }
            relayUpgrader?.resumeOnTimer()
            transportRequester?.resumeOnTimer()
            return true
        }
    }

    /// nil when the registry could not be read.
    private func awaitsSwitchAnswer() -> Bool? { // swiftlint:disable:this discouraged_optional_boolean
        let link: LinkRecord?
        do {
            link = try readLinkOnRow.map { try $0() } ?? linkOnRow?()
        } catch {
            pendingSwitchLogger.error("hub row unreadable at a pending switch: \(error.localizedDescription, privacy: .public)")
            return nil
        }
        guard let link else { return false }
        if let upgrade = link.relayUpgrade, upgrade.isPending, upgrade.step == .requested { return true }
        return link.transportRequest?.isOpen == true
    }

    /// `waitForFetches()` for a route move whose row already names another route. A fetch that hangs on iCloud would
    /// hold the session on the route the hub left, so past `SessionCadence.routeMoveFetchGrace` the old transport is
    /// stopped, which ends the engine's fetch with an error. Returns only once the fetches ended, whichever way: the
    /// caller closes the replica they write into. A fetch that ignores the stop still holds the move. A relay's calls
    /// have their own time limits and are never stopped here. true when the transport was stopped: this session fetches
    /// nothing more.
    func endFetchesForRouteMove() async -> Bool {
        guard case .cloudKit? = route else {
            await waitForFetches()
            return false
        }
        let grace = Task { [sleep = routeMoveSleep ?? sleep, liveTransport] in
            do {
                try await sleep(SessionCadence.routeMoveFetchGrace)
            } catch {
                return false
            }
            guard !Task.isCancelled else { return false }
            pendingSwitchLogger.notice("route move: a fetch still runs on iCloud; its transport is stopped")
            await liveTransport?.stop()
            return true
        }
        await waitForFetches()
        grace.cancel()
        // A stop under way ends before the shutdown's own.
        return await grace.value
    }
}
