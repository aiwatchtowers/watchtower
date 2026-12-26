import Foundation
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
@MainActor
final class FreshStartClaim {
    /// A launch took the hooks: its session settles it.
    var launched = false
    /// The undo of hooks no launch took, under way or done.
    var restore: Task<Void, any Error>?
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

    /// Begins a Start fresh of row `id`; nil while another is not settled.
    func claimFreshStart(_ id: Int64) -> FreshStartClaim? {
        guard unsettledFreshStarts[id] == nil else { return nil }
        let claim = FreshStartClaim()
        unsettledFreshStarts[id] = claim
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
            return await stopLiveHostRuns(of: id, only: run)
        }, reclaim: hooks.reclaim, prepare: prepare, undo: hooks.undo, settled: settled)
    }

    /// `claimFreshStart` once the row's last one, whose run was just stopped,
    /// is settled; nil when it is not within `freshStartSettleWait`.
    func claimSettledFreshStart(_ id: Int64) async -> FreshStartClaim? {
        guard await freshStartsSettled([id], within: Self.freshStartSettleWait) else { return nil }
        return claimFreshStart(id)
    }

    func settleFreshStart(_ id: Int64, _ claim: FreshStartClaim) {
        if unsettledFreshStarts[id] === claim { unsettledFreshStarts[id] = nil }
    }

    /// Only the Start fresh itself starts a row it has not settled.
    func mayStart(_ id: Int64, fresh: Bool) -> Bool {
        guard let claim = unsettledFreshStarts[id] else { return true }
        return fresh && freshStartHooks[id]?.claim === claim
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

    /// Whether none of `ids` has an unsettled Start fresh, waited for.
    func freshStartsSettled(_ ids: Set<Int64>, within limit: Duration) async -> Bool {
        let deadline = ContinuousClock.now + limit
        while !ids.isDisjoint(with: unsettledFreshStarts.keys) {
            guard ContinuousClock.now < deadline else { return false }
            try? await Task.sleep(for: .milliseconds(20))
        }
        return true
    }
}
