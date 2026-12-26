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
            guard let host = await self.connectedSessionHost() else { throw HeldPromptError.noHost(Self.noSessionHostReason) }
            return host.watchesPlugins
        }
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
