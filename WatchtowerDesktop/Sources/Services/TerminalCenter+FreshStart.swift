import Foundation
import os
import WatchtowerCore

/// One Start fresh of a row, from the press until it is settled (#3664).
///
/// Start fresh replaces the row's conversation before its launch is known to
/// work, so the row is not at rest until one of two things is known:
/// - its run started: the new conversation stays;
/// - nothing started: the replaced one comes back, unless a launch that is
///   newer took the row (`launch_gen`, checked by the undo itself).
///
/// It is settled once. Until then no other start, reopen or Start fresh of
/// the row writes to it or launches it (`TerminalCenter.mayStart`,
/// `freshStartBlocks`). Who settles it: the view model while no launch took
/// its hooks (`WorkbenchesViewModel.startFresh`), and the hosted session that
/// took them after that (`HostedTerminalSession.settleFresh`). An app that
/// ends without a quit loses it, with the undo.
///
/// A close, a delete or a quit cancels it, from the press until its Launch
/// goes out (`TerminalCenter.cancelBeforeLaunch`): every step after an await
/// asks `cancelled` before it writes the row or launches, so a cancelled one
/// does neither and what it wrote is undone.
@MainActor
final class FreshStartClaim {
    private nonisolated let cancelFlag = OSAllocatedUnfairLock(initialState: false)
    /// Read inside the write of the row too, on the database's queue.
    nonisolated var cancelled: Bool { cancelFlag.withLock { $0 } }
    /// The press has begun the write that replaces the row's conversation: a
    /// quit waits for its undo. One cancelled before that never writes.
    var wrote = false
    /// A launch took the hooks: its session settles it.
    var launched = false
    /// The undo of hooks no launch took, under way or done.
    var restore: Task<Void, any Error>?

    func cancel() { cancelFlag.withLock { $0 = true } }
}

extension TerminalCenter {
    /// Start fresh's row hooks (#2965), taken by the row's next hosted
    /// launch: refused because another run older than Start fresh holds the
    /// row (`stillOwns`), that launch stops the run, `reclaim`s the
    /// conversation and goes once more. When nothing started, the `undo`
    /// runs (`HostedTerminalSession.FreshStart`). An entry no launch took is
    /// given back (`giveBackFreshStart`).
    struct FreshStartHooks {
        let stillOwns: @MainActor () async throws -> Bool
        let reclaim: @MainActor () async throws -> Bool
        let undo: @MainActor () async throws -> Void
        /// The Start fresh these are of; nil only where a test sets them.
        var claim: FreshStartClaim?
    }

    /// How long a quit waits for undos under way; a host that does not answer
    /// about a launch that went out must not hold it.
    static let freshStartQuitWait: Duration = .seconds(2)
    /// How long a new Start fresh waits for the one whose run it stopped:
    /// longer than a run let go of is looked up (`settleWait`).
    static let freshStartSettleWait: Duration = HostedTerminalSession.settleWait + .seconds(3)

    /// Whether a press of Start fresh on row `id` counts: not while an earlier
    /// one still waits for its launch, or another press already waits.
    func takesFreshStart(_ id: Int64) -> Bool {
        guard nextFreshStarts[id] == nil else { return false }
        return unsettledFreshStarts[id].map { $0.launched || $0.cancelled } ?? true
    }

    /// Begins a Start fresh of row `id` (`takesFreshStart`): it has the row at
    /// once, or as soon as the last one is settled (`waitForFreshStart`).
    func beginFreshStart(_ id: Int64) -> FreshStartClaim {
        let claim = FreshStartClaim()
        if unsettledFreshStarts[id] == nil {
            unsettledFreshStarts[id] = claim
        } else {
            nextFreshStarts[id] = claim
        }
        return claim
    }

    /// A launch took `hooks`: `process` settles their Start fresh from here on.
    func hand(
        _ hooks: FreshStartHooks,
        to process: any TerminalSessionProcess,
        of id: Int64,
        prepare: (@MainActor () async throws -> TerminalLaunch)?
    ) {
        let claim = hooks.claim
        claim?.launched = true
        let settled: @MainActor () -> Void = { [weak self] in
            if let claim { self?.settleFreshStart(id, claim) }
        }
        // A process of this app's own has started by now.
        guard let hosted = process as? HostedTerminalSession else { return settled() }
        hosted.freshStart = .init(stillOwns: hooks.stillOwns, stopLive: { [weak self] run in
            guard let self else { return Self.stopCancelledReason }
            return await stopLiveHostRuns(of: id, only: run, patient: Self.waitsForHost(rows[id]))
        }, reclaim: hooks.reclaim, prepare: prepare, undo: hooks.undo, settled: settled)
    }

    /// Whether `claim` has the row, once the last Start fresh, whose run was
    /// just stopped, is settled; false when that is not within
    /// `freshStartSettleWait`, or `claim` was cancelled meanwhile.
    func waitForFreshStart(_ id: Int64, _ claim: FreshStartClaim) async -> Bool {
        let deadline = ContinuousClock.now + Self.freshStartSettleWait
        while !claim.cancelled, unsettledFreshStarts[id] !== claim {
            guard ContinuousClock.now < deadline else { return false }
            try? await Task.sleep(for: .milliseconds(20))
        }
        return !claim.cancelled
    }

    /// The row goes to the press that waited for it, if any.
    func settleFreshStart(_ id: Int64, _ claim: FreshStartClaim) {
        if nextFreshStarts[id] === claim { nextFreshStarts[id] = nil }
        guard unsettledFreshStarts[id] === claim else { return }
        unsettledFreshStarts[id] = nextFreshStarts.removeValue(forKey: id)
    }

    /// Only the Start fresh that has the row starts it, and only while it is
    /// not cancelled; any other start (no `claim`) waits until none is left.
    func mayStart(_ id: Int64, claim: FreshStartClaim?) -> Bool {
        guard let claim else { return unsettledFreshStarts[id] == nil }
        return unsettledFreshStarts[id] === claim && !claim.cancelled
    }

    /// A close, a delete or a quit of row `id`, before its first await: its
    /// Start fresh is cancelled, given back when it had replaced the row's
    /// conversation, and a launch whose Launch has not gone out never sends
    /// it. `press`: the Start fresh that closes the row's last run.
    func cancelBeforeLaunch(_ id: Int64, by press: FreshStartClaim? = nil) {
        for claim in [nextFreshStarts[id], unsettledFreshStarts[id]] where claim !== press { claim?.cancel() }
        if unsettledFreshStarts[id] !== press { giveBackFreshStart(id) }
        (process(for: id) as? HostedTerminalSession)?.cancelUnsentLaunch()
    }

    /// The pane's launch has not reached the host yet: it still starts it, or
    /// waits for its answer.
    func launchIsUnsent(_ id: Int64) -> Bool {
        (process(for: id) as? HostedTerminalSession)?.launchUnsent ?? false
    }

    /// Ends a launch that is still unsent: its caller stops waiting for it.
    func giveUpUnsentLaunch(_ id: Int64) {
        (process(for: id) as? HostedTerminalSession)?.giveUpUnsentLaunch()
    }

    /// Row `id` is an unsettled Start fresh's, with no pane to focus: a
    /// reopen may neither write to it nor launch it.
    func freshStartBlocks(_ id: Int64) -> Bool {
        unsettledFreshStarts[id] != nil && states[id] != .running
    }

    /// Runs the undo of a Start fresh no launch took: it can take none from
    /// here on. Nothing when a launch has it.
    func giveBackFreshStart(_ id: Int64) {
        guard let hooks = freshStartHooks[id], let claim = hooks.claim else { return }
        freshStartHooks[id] = nil
        // Settled with the undo, not with the launch it gave up: a quit does
        // not wait for `launch-args`.
        claim.restore = Task {
            defer { settleFreshStart(id, claim) }
            try await hooks.undo()
        }
    }

    /// The end of the caller's part of Start fresh `claim`: settles it unless
    /// a launch has it. Returns whether the row was given back; throws when
    /// that failed.
    func endFreshStart(_ id: Int64, _ claim: FreshStartClaim) async throws -> Bool {
        if claim.launched { return false }
        if freshStartHooks[id]?.claim === claim { giveBackFreshStart(id) }
        defer { settleFreshStart(id, claim) }
        guard let restore = claim.restore else { return false }
        try await restore.value
        return true
    }

    /// Waits for the undos of `ids`, at most `limit`. A Start fresh cancelled
    /// before its write has none: its press ends by itself.
    func freshStartsSettled(_ ids: Set<Int64>, within limit: Duration) async {
        let deadline = ContinuousClock.now + limit
        while unsettledFreshStarts.contains(where: { ids.contains($0) && ($1.wrote || !$1.cancelled) }) {
            guard ContinuousClock.now < deadline else { return }
            try? await Task.sleep(for: .milliseconds(20))
        }
    }
}
