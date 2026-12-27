import Foundation
import GRDB
import WatchtowerCore

/// The database side of a Start fresh (`startFresh`): what its launch asks
/// of the row, and the undo of one that started nothing.
extension WorkbenchesViewModel {
    /// Start fresh's row hooks (#2965) for row `replaced` (as read before
    /// Start fresh wrote `fresh`, nil for Codex; `replacedTurns` is its
    /// `agent_turns` then, `replacedMark` its plugin mark, `replacedPrompt` its unsent first prompt): `reclaim` writes `fresh` back over the replaced
    /// id a winning run's hook stored, `undo` puts the replaced conversation
    /// back over `fresh`, both marks and the prompt included, only while the row was not
    /// launched since by anyone else: `launch_gen` still the token, which is
    /// `launchGen` (Start fresh's own launch) or, once `reclaim` relaunched
    /// this rollback's own retry, the generation that relaunch returned.
    ///
    /// `stillOwns` says whether the row still holds the token: only then is
    /// the run the host refused for older than Start fresh, and the retry
    /// may stop it.
    ///
    /// Writers of `launch_gen` and of the conversation id while the undo
    /// is pending, and who wins:
    /// - the Desktop's open and another Start fresh (`touch`, in the
    ///   transaction that reads the id they launch) and Go's reopen
    ///   (`UPDATE … launch_gen + 1 … RETURNING agent_session_id`): each
    ///   bumps the generation, so a later undo is refused; an undo that
    ///   committed first is the id that launch reads. An open of a row
    ///   whose pane this Desktop holds live (the retry's own pane among
    ///   them) only focuses it and keeps the generation. A newer launch
    ///   that the host refused Start fresh for is never stopped: the retry
    ///   checks `stillOwns` first and ends with no undo. The stop then
    ///   targets only the run the refusal named, never a run started since.
    ///   Residual, narrowed but not closed: a launch that bumps the
    ///   generation between the check and the stop finds the named run
    ///   still live, so the host gives it no run of its own; the named run
    ///   is still stopped, the reclaim refuses, and the retry ends with no
    ///   undo and no run. A wake's reopen
    ///   matches only the id its Admit judged (not marked deleting): a wake
    ///   that finds Start fresh's id instead stops with no bump, so the
    ///   undo still holds its token.
    /// - `reclaim` (this retry's relaunch after the winner stopped): writes
    ///   only while `launch_gen` is still the token, bumps it and hands the
    ///   new one to the undo, which still owns the row. A launch by anyone
    ///   else between Start fresh and the reclaim refuses it: the retry ends
    ///   with no undo, and the newer launch keeps the row.
    /// - the agent's SessionStart hooks (`SwitchTerminalAgentSessionID`,
    ///   `SetTerminalAgentSessionID`): store an id without a launch; the
    ///   undo's `agent_session_id IS fresh` refuses after another id.
    /// - the undo itself: once, since afterwards the id is no longer fresh.
    /// Within this app nothing else launches or resets the row before the
    /// undo is settled (`FreshStartClaim`), so the Desktop's writers above
    /// are another app instance's.
    /// An app crash with the undo pending loses the token (it lives in
    /// memory): no undo, the row stays on the fresh id. A quit runs it
    /// (`TerminalCenter.closeAll`, `detachAll`). A session host
    /// crash ends the retry's run; the undo is then decided as for a run
    /// that never started, under the same generation guard.
    static func freshStartHooks(
        _ dbPool: DatabasePool,
        replaced: TerminalSession,
        replacedTurns: String?,
        replacedMark: String? = nil,
        replacedPrompt: String? = nil,
        fresh: String?,
        launchGen: Int64
    ) -> TerminalCenter.FreshStartHooks {
        let token = FreshStartToken(launchGen)
        return .init(
            stillOwns: {
                do {
                    let held = token.launchGen
                    // A row marked deleting is not owned either: its reclaim
                    // would be refused, so its run is not stopped for it.
                    let gen = try await dbPool.read { db in
                        try Int64.fetchOne(db, sql: """
                            SELECT launch_gen FROM terminal_sessions WHERE id = ? AND delete_requested_at IS NULL
                            """, arguments: [replaced.id])
                    }
                    return gen == held
                } catch {
                    // Unproven, not lost: the retry says so and never stops a run on it.
                    NSLog("WorkbenchesViewModel: could not read session %lld's launch generation for Start fresh: %@",
                          replaced.id, error.localizedDescription)
                    throw error
                }
            },
            reclaim: {
                do {
                    let held = token.launchGen
                    let gen = try await dbPool.write { db in
                        try TerminalSessionQueries.reclaimFreshConversation(
                            db, id: replaced.id, fresh: fresh, winner: replaced.agentSessionID, launchGen: held
                        )
                    }
                    guard let gen else { return false }
                    token.launchGen = gen
                    return true
                } catch {
                    NSLog("WorkbenchesViewModel: could not take session %lld back for Start fresh: %@",
                          replaced.id, error.localizedDescription)
                    throw error
                }
            },
            undo: {
                do {
                    let gen = token.launchGen
                    try await dbPool.write { db in
                        try TerminalSessionQueries.restoreConversation(
                            db, id: replaced.id, replaced: fresh, launchGen: gen,
                            sessionID: replaced.agentSessionID, transcriptPath: replaced.transcriptPath,
                            agentTurns: replacedTurns, pluginMark: replacedMark, heldPrompt: replacedPrompt
                        )
                    }
                } catch {
                    // Once only: the pane says that it was not given back.
                    NSLog("WorkbenchesViewModel: could not restore session %lld's conversation: %@",
                          replaced.id, error.localizedDescription)
                    throw error
                }
            }
        )
    }

    /// The launch generation Start fresh's pending undo holds; `reclaim`
    /// moves it to its own retry's relaunch.
    @MainActor
    private final class FreshStartToken {
        var launchGen: Int64
        init(_ launchGen: Int64) { self.launchGen = launchGen }
    }
}
