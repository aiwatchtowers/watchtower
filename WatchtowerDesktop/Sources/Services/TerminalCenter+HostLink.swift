import Foundation
import WatchtowerCore

/// A lost session host connection is not an exit (#1086): the owner's
/// Reconnect, a relaunch that attaches to a run the host still holds, and
/// the stop of a row's other live runs.
extension TerminalCenter {
    /// One host list covers the whole panel. A host timeout, older host or
    /// disconnected terminal leaves the hook-based presentation in place.
    func codexScreenReports() async -> [SessionHostSessionInfo] {
        guard let sessionHost, rowsForCodexScreen.contains(where: { processes[$0] is HostedTerminalSession }) else { return [] }
        return (try? await sessionHost.list()) ?? []
    }

    /// Recheck run identity when publishing. An earlier poll can finish after
    /// a restart, or the host can temporarily hold two runs of a row.
    func codexPermissionPrompts(in listed: [SessionHostSessionInfo]) -> [Int64: Bool] {
        let local = listed.filter { !$0.exited && $0.scope == sessionHostScope }
        let codexIDs = rowsForCodexScreen
        var prompts: [Int64: Bool] = [:]
        for (row, matches) in Dictionary(grouping: local, by: \.row) {
            guard codexIDs.contains(row), matches.count == 1, let info = matches.first,
                  let prompt = info.codexPermissionPrompt, let process = processes[row] as? HostedTerminalSession,
                  process.hostLink == .connected, process.key?.run == info.run,
                  process.launch > 0, process.launch == info.launch else { continue }
            prompts[row] = prompt
        }
        return prompts
    }

    /// What `adoptLiveHostRun` found.
    enum LiveHostRun: Equatable {
        /// There is no session host client to ask, or the host holds no
        /// live run of the row: a launch may go ahead.
        case none
        /// The row shows a run: a live one the host held, adopted now, or
        /// the one it already showed. Nothing is to be launched.
        case shown
        /// The host could not be reached or could not say (the reason):
        /// nothing is launched, so no second agent can start beside one
        /// still running.
        case unknown(String)
        /// The row's live run is in an earlier session host (the socket;
        /// #3134): not adopted — nothing is launched, and the owner stops
        /// it there or uses Start fresh.
        case elsewhere(String)
    }

    /// Before a relaunch of `session` (Restart, an open of a stopped
    /// session; #1086): the newest live run of the row the session host
    /// still holds in this workspace — one the pane lost and read as ended —
    /// is adopted, so no `--resume` starts a second agent on one
    /// transcript; any other live run of the row goes to `extraHostRuns`.
    /// A host that does not answer (even one only slow under load) is no
    /// answer: `.unknown`. With none there, a live run of the row in an
    /// earlier session host (#3134) is `.elsewhere`, one that does not
    /// answer `.unknown`. Only with no client at all and no such run may
    /// the launch go ahead (it then says why in its pane). An open stopped
    /// while the host listed (`holdsOpen`; the run is the close's), or a caller
    /// that no longer wants the row (`wanted`), adopts nothing.
    func adoptLiveHostRun(
        _ session: TerminalSession, turn: OpenTurn? = nil, wanted: () -> Bool = { true }
    ) async -> LiveHostRun {
        if states[session.id] == .running { return .shown }
        let patient = Self.waitsForHost(session)
        switch await liveHostRuns(of: session.id, patient: patient) {
        case .noClient:
            return await legacyHostRun(of: session.id, patient: patient)
        case let .unreachable(reason):
            return .unknown(reason)
        case let .listed(_, runs):
            if states[session.id] == .running { return .shown }
            guard holdsOpen(session.id, turn) else { return .none }
            guard wanted(), let newest = runs.first else {
                return await legacyHostRun(of: session.id, patient: patient)
            }
            adopt(session, info: newest)
            setExtraHostRuns(Array(runs.dropFirst()), row: session.id)
            return .shown
        }
    }

    /// `.elsewhere` when an earlier session host holds a live run of row
    /// `id`, `.unknown` when one that listens does not answer, else `.none`.
    private func legacyHostRun(of id: Int64, patient: Bool) async -> LiveHostRun {
        switch await legacyHostRuns(rows: [id], patient: patient) {
        case let .unreachable(reason):
            return .unknown(reason)
        case let .listed(runs):
            guard let run = runs.first else {
                earlierHostRows.remove(id)
                return .none
            }
            earlierHostRows.insert(id)
            return .elsewhere(run.host.socketPath)
        }
    }

    /// Stops every live run the host holds for row `id` but the one the row
    /// shows running (the pane's Stop under "Another run…", a close, Start
    /// fresh; #1086), each by its pid as just listed — hang-up, kill after
    /// the grace — then forgets it; the row's other runs stay in
    /// `extraHostRuns` until those stops are done. Returns why it could not,
    /// with the row's other runs kept; nil when nothing live is left beside
    /// the shown run. `session`: the
    /// row, for a caller that already let go of it (Start fresh), so it stays
    /// known to its workbench and the live-agent checks while its runs stop.
    /// Cancelled before the host's list arrives, it signals nothing and
    /// returns `stopCancelledReason`; cancelled later, each stop leaves its
    /// run alone from then on (`stopStray`), and it returns that reason too,
    /// the runs still tracked. A run that outlives its kill stays tracked
    /// and gives `stopSurvivedReason`. `only`: stop just that run (Start fresh's
    /// retry, the run the host's refusal named); the row's others stay
    /// live and tracked, and an earlier host is left alone.
    ///
    /// Without `only`, the row's live runs in an earlier session host
    /// (#3134) stop too, alongside, by their pid, and are forgotten there.
    /// The earlier hosts are listed first: one that listens but does not
    /// answer stops nothing (its reason is returned); its bar goes only once
    /// it no longer lists a live run of the row.
    ///
    /// `patient`: a host slow to answer gets a launch's time, not a request's.
    /// Only a stop a launch waits for asks for it (Start fresh, its retry); a
    /// close, a delete and a quit do not wait for a dead host.
    func stopLiveHostRuns(
        of id: Int64, session: TerminalSession? = nil, only: String? = nil, patient: Bool = false
    ) async -> String? {
        var earlier: [LegacyHostRun] = []
        if only == nil {
            switch await legacyHostRuns(rows: [id], patient: patient) {
            case let .unreachable(reason):
                NSLog("TerminalCenter: could not stop session %lld's runs in an earlier session host: %@", id, reason)
                return reason
            case let .listed(runs):
                earlier = runs
            }
        }
        let host: SessionHostClient?
        let runs: [SessionHostSessionInfo]
        switch await liveHostRuns(of: id, patient: patient) {
        case .noClient:
            (host, runs) = (nil, [])
        case let .unreachable(reason):
            NSLog("TerminalCenter: could not stop session %lld's other runs: %@", id, reason)
            return reason
        case let .listed(listedBy, listed):
            (host, runs) = (listedBy, listed)
        }
        // A caller cancelled while the hosts listed (Start fresh's retry
        // under Keep Sessions and Quit) signals nothing.
        if Task.isCancelled, host != nil || !earlier.isEmpty { return Self.stopCancelledReason }
        // Tracked while they stop, so a quit meanwhile waits for them.
        if !runs.isEmpty { setExtraHostRuns(runs, row: id, session: session) }
        let stopping = only.map { run in runs.filter { $0.run == run } } ?? runs
        let left = await withTaskGroup(of: SessionHostSessionInfo?.self) { group in
            if let host {
                for info in stopping {
                    group.addTask { @MainActor in await self.stopStray(info, host: host) ? nil : info }
                }
            }
            for run in earlier {
                group.addTask { @MainActor in _ = await self.stopStray(run.info, host: run.host); return nil }
            }
            return await group.reduce(into: [SessionHostSessionInfo]()) { left, info in
                if let info { left.append(info) }
            }
        }
        // Only now: until the kills are done the runs stay tracked, so
        // a quit meanwhile (`closeAll`) still waits for them. A run a
        // cancel left alone stays tracked: it is still live.
        setExtraHostRuns(runs.filter { run in
            left.contains { $0.run == run.run } || !stopping.contains { $0.run == run.run }
        }, row: id, session: session)
        let earlierLeft = only == nil ? await earlierRunStillLive(of: id, patient: patient) : nil
        if left.isEmpty, earlierLeft == nil { return nil }
        if Task.isCancelled { return Self.stopCancelledReason }
        return left.isEmpty ? earlierLeft : Self.stopSurvivedReason
    }

    /// After `stopLiveHostRuns`' earlier-host stops (#3134): why a run of
    /// row `id` may still live there, else nil with the bar gone. Asked
    /// again even when nothing stopped there: a stop that did not take, or
    /// a run an older client started there meanwhile, keeps the bar and says
    /// so (no listening earlier host: only a file check).
    private func earlierRunStillLive(of id: Int64, patient: Bool) async -> String? {
        var left: String?
        switch await legacyHostRuns(rows: [id], patient: patient) {
        case let .unreachable(reason): left = reason
        case let .listed(runs) where !runs.isEmpty: left = "its run in the earlier session host is still running"
        case .listed: break
        }
        if left == nil { earlierHostRows.remove(id) }
        return left
    }

    /// Whether the host holds a live run of row `id` beside the one it shows
    /// running, asked now (one List). A host that cannot be asked counts as
    /// holding one: a caller then leaves the row alone rather than clean up
    /// beside a run it could not see. No client: false. A live run in an
    /// earlier session host (#3134), or one that does not answer, counts too.
    func hasLiveHostRuns(of id: Int64) async -> Bool {
        switch await liveHostRuns(of: id) {
        case .unreachable: return true
        case let .listed(_, runs) where !runs.isEmpty: return true
        case .noClient, .listed: break
        }
        switch await legacyHostRuns(rows: [id]) {
        case .unreachable: return true
        case let .listed(runs): return !runs.isEmpty
        }
    }

    static let stopCancelledReason = "the stop was cancelled"
    /// A run outlived its hang-up and kill (`stopStray`): still live, still tracked.
    static let stopSurvivedReason = "a run is still alive after the kill"

    /// The owner's Reconnect on a disconnected session (#1086).
    func reconnect(sessionID: Int64) {
        (process(for: sessionID) as? HostedTerminalSession)?.reconnectNow()
    }

    /// A live run in an earlier session host (#3134), with the host.
    struct LegacyHostRun {
        let host: SessionHostClient
        let info: SessionHostSessionInfo
    }

    enum LegacyHostRuns {
        /// An earlier host listens but does not answer: the reason, naming
        /// its socket.
        case unreachable(String)
        /// This workspace's live runs of the asked rows, newest first.
        case listed([LegacyHostRun])
    }

    /// This workspace's live runs in the earlier session hosts
    /// (`legacySessionHosts`; #3134, owner ask #2687) of `rows` (nil: of
    /// every row). A socket with no file, or one nothing listens on, is no
    /// host — so is one that stops listening while asked (it went away).
    /// One that listens but does not connect, list or answer within the
    /// client's bounds is `.unreachable`: a caller then starts nothing.
    /// `patient`: for a launch that waits for the host (`waitsForHost`).
    func legacyHostRuns(rows: Set<Int64>? = nil, patient: Bool = false) async -> LegacyHostRuns {
        var found: [LegacyHostRun] = []
        for host in legacySessionHosts where legacyHostListens(host.socketPath) {
            let listed: [SessionHostSessionInfo]
            do {
                if patient {
                    listed = try await host.answerForLaunch(listing: true).sessions
                } else {
                    guard await host.ensureRunning() else { throw SessionHostError.disconnected }
                    listed = try await host.list()
                }
            } catch {
                if !legacyHostListens(host.socketPath) { continue }
                NSLog("TerminalCenter: the earlier session host at %@ does not answer: %@",
                      host.socketPath, String(describing: error))
                return .unreachable("the earlier session host at \(host.socketPath) does not answer: \(error.localizedDescription)")
            }
            let scope = sessionHostScope
            found += listed
                .filter { !$0.exited && $0.scope == scope && (rows?.contains($0.row) ?? true) }
                .map { LegacyHostRun(host: host, info: $0) }
        }
        return .listed(found.sorted { $0.info.startedAtMs > $1.info.startedAtMs })
    }

    private enum HostRuns {
        case noClient
        case unreachable(String)
        /// This workspace's live runs of the row, newest first, without the
        /// one the row shows running.
        case listed(SessionHostClient, [SessionHostSessionInfo])
    }

    private func liveHostRuns(of id: Int64, patient: Bool = false) async -> HostRuns {
        guard let client = sessionHost ?? sessionHostClient else { return .noClient }
        let host: SessionHostClient
        let listed: [SessionHostSessionInfo]
        do {
            if patient {
                listed = try await hostAnswerForLaunch(listing: true).sessions
                host = client
            } else {
                guard let connected = await connectedSessionHost() else {
                    return .unreachable(HostedTerminalSession.hostNotRunningReason)
                }
                host = connected
                listed = try await host.list()
            }
        } catch {
            NSLog("TerminalCenter: could not list the session host's runs for session %lld: %@",
                  id, String(describing: error))
            return .unreachable(error.localizedDescription)
        }
        let scope = sessionHostScope
        let shown = states[id] == .running ? (process(for: id) as? HostedTerminalSession)?.key : nil
        let runs = listed
            .filter { $0.row == id && !$0.exited && ($0.scope.isEmpty || $0.scope == scope) }
            .filter { SessionHostAttachRequest(row: $0.row, run: $0.run) != shown }
            .sorted { $0.startedAtMs > $1.startedAtMs }
        return .listed(host, runs)
    }
}
