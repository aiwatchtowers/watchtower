import Foundation
import GRDB
import WatchtowerCore

/// Where a launch stores a first prompt the session host must type, and how
/// it takes it back.
struct HeldPromptStore {
    /// Returns what the row held before.
    let hold: @MainActor (_ row: Int64, _ start: String, _ text: String) async throws -> String
    let takeBack: @MainActor (_ row: Int64, _ held: HeldPromptLaunch.Held) async throws -> Void
}

extension HeldPromptStore {
    init(_ dbPool: DatabasePool) {
        self.init(
            hold: { row, start, text in
                try await dbPool.write { try HeldPromptQueries.hold($0, id: row, start: start, text: text) }
            },
            takeBack: { row, held in
                _ = try await dbPool.write { try HeldPromptQueries.takeBack($0, id: row, text: held.text, before: held.before) }
            }
        )
    }
}

/// What the session host watches in a row's run, and the first prompt it
/// types there.
extension TerminalCenter {
    typealias LaunchArgsCall = (
        _ agent: AgentKind, _ workbenchID: Int64, _ session: AgentLaunchSession
    ) async throws -> AgentLaunchArgs

    /// The host's watch request for row `row`'s launch: its agent's kind
    /// when that agent's turns are read from its rollout or its hooks are a
    /// plugin of ours, with the workspace database; nil otherwise (Go
    /// `sessionstart.watchSpec`). A host without the plugin watch ignores it.
    func watchSpec(row: Int64) -> SessionHostWatchSpec? {
        guard !sessionHostDatabase.isEmpty, let agent = rows[row]?.kind.agent,
              AgentSessionCaps.of(agent).rolloutWatch || agent.row?.caps.hookPlugin == true else { return nil }
        return SessionHostWatchSpec(agent: agent.rawValue, database: sessionHostDatabase)
    }

    /// The live sessions the session host watches itself (each run's
    /// Launched or Attached reply said so): the app's bridge probe leaves
    /// them alone (spec §3.5, G5). A run the host could not watch (its
    /// store did not open, no database yet, an older host) stays the
    /// bridge's. A plugin watch never counts: the host answers `watched` only
    /// for a rollout it reads, and the bridge probes no hook-plugin agent.
    var hostWatchedIDs: Set<Int64> {
        liveIDs.filter { processes[$0]?.isHostWatched == true }
    }

    /// `HeldPromptLaunch.prepare` for `session`, over this app's store and
    /// the session host its launch goes to.
    func holdPrompt(
        _ session: TerminalSession,
        agent: AgentKind,
        args: AgentLaunchArgs,
        prompt: String?,
        mark: Result<String, any Error>
    ) async throws -> HeldPromptLaunch.Held? {
        let row = session.id
        return try await HeldPromptLaunch.prepare(
            agent: agent, args: args, prompt: prompt,
            mark: mark.get,
            hold: heldPrompts.map { store in { try await store.hold(row, $0, $1) } }
        ) {
            guard let host = await self.connectedSessionHost(), let features = host.connectedFeatures else {
                throw HeldPromptError.noHost(Self.noSessionHostReason)
            }
            return features.contains(SessionHostHello.pluginWatchFeature)
        }
    }

    /// A launch's first prompt; a blank one is none (Go `openingText`).
    static func firstPrompt(_ prompt: String?) -> String? {
        prompt?.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty == false ? prompt : nil
    }

    /// What a fresh launch of a hook-plugin agent reads before anything is
    /// written for it, in Go's order (`sessionstart.launch`): the row's run
    /// mark, then whether the session host already runs the row. A run that
    /// marked itself before is thus in the host's list, and one that marks
    /// itself later has another mark, which `hold` refuses. Returns the mark;
    /// nil when nothing may be launched: the live run is attached, or the
    /// row says why the host could not tell. `wanted`: the pane is still
    /// open; a closed one attaches nothing.
    ///
    /// Any other launch asks nothing: a relaunch was looked up by its caller
    /// (`WorkbenchesViewModel.liveHostRunGate`) and stores no prompt, and a
    /// Start fresh with no prompt has just stopped the row's runs, so one
    /// that came up since is the host's refusal to report, which stops it and
    /// goes once more (#2965).
    func lookBeforeLaunch(
        _ session: TerminalSession, agent: AgentKind, fresh: Bool, prompt: String?, wanted: () -> Bool
    ) async -> Result<String, any Error>? {
        let id = session.id
        guard fresh, agent.row?.caps.hookPlugin == true, prompt != nil || freshStartHooks[id] == nil else { return .success("") }
        let mark: Result<String, any Error> = prompt == nil ? .success("") : Result { try runMark?(id) ?? "" }
        switch await adoptLiveHostRun(session, wanted: wanted) {
        case .none:
            return mark
        case .shown:
            return nil
        case let .unknown(reason):
            if wanted() { refuseLaunch(session, reason: Self.unknownRunRefusal(reason)) }
            return nil
        case let .elsewhere(socket):
            if wanted() { refuseLaunch(session, reason: WorkbenchesViewModel.earlierHostRefusal(socket: socket)) }
            return nil
        }
    }

    /// Why a launch is refused when the host could not say whether its row runs.
    static func unknownRunRefusal(_ reason: String) -> String {
        "Could not ask the session host whether this session still runs, so nothing was started: \(reason)"
    }

    enum HoldBeforeStart {
        case start(HeldPromptLaunch.Held?)
        case refused(String)
    }

    /// `holdPrompt` for a launch, a failure as the row's text.
    func holdBeforeStart(
        _ session: TerminalSession,
        agent: AgentKind,
        args: AgentLaunchArgs,
        prompt: String?,
        mark: Result<String, any Error>
    ) async -> HoldBeforeStart {
        do {
            return .start(try await holdPrompt(session, agent: agent, args: args, prompt: prompt, mark: mark))
        } catch {
            return .refused(Self.holdRefusal(error))
        }
    }

    /// `run` did not take the held prompt: another run of the row came up in
    /// this app, or `start` refused, and then it waits for the next start.
    func settleHeldLaunch(_ id: Int64) async {
        if let left = heldLaunches.removeValue(forKey: id), states[id] == .running { await takeBack(left, row: id) }
    }

    /// The host refused the launch because the row already runs. A failure is
    /// logged: the text then stays, and the row's host types it.
    func takeBack(_ held: HeldPromptLaunch.Held, row: Int64) async {
        do {
            try await heldPrompts?.takeBack(row, held)
        } catch {
            NSLog("TerminalCenter: could not take session %lld's first prompt back: %@", row, error.localizedDescription)
        }
    }

    /// Why a launch whose prompt could not be held is refused.
    static func holdRefusal(_ error: any Error) -> String {
        error is HeldPromptError ? error.localizedDescription
            : "The first prompt could not be stored, so the session was not started: \(error.localizedDescription)"
    }
}
