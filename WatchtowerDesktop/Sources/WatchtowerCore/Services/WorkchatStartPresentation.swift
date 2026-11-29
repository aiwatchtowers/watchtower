import Foundation

/// A Workchat pane over a session that is not ready for it yet (#2465): a
/// new session may open in Workchat, and the owner may switch to it while
/// the terminal still loads. Until the agent reports itself through its
/// hooks the Workchat cannot tell whether it waits at a prompt only the
/// terminal shows — Claude Code's folder trust or login, anything before
/// the agent runs its first hook — so the pane says so and offers the
/// terminal. A false notice is fine; a hidden blocked prompt is not.
package enum WorkchatStartPresentation {
    package enum Phase: Equatable, Sendable {
        /// Nothing to add: the session is ready, or it ended.
        case none
        /// No run yet: the session is being placed and launched
        /// (`preparingSessions`, Starting… in the terminal).
        case starting
        /// The run is live but no hook of this run has reported: the
        /// agent may wait at a prompt in the terminal.
        case waitingInTerminal
    }

    package static let startingLine = "The session is starting…"
    package static let waitingNotice = "The terminal may be waiting for an answer before the agent starts."

    /// `preparing`: the session is still placed and launched. `live`: its
    /// run is up. `status`: its hook status (nil when not read yet). The
    /// agent is up once its hooks reported this run (`hooksReported`: a
    /// trusted hook state or the SessionStart mark — the facts
    /// `SessionControl.isIdle` lets a Workchat line go on), or once the feed
    /// shows an agent entry of this run (`agentSpokeThisRun`): past the
    /// trust and login prompts, in a folder whose hooks never report too. A
    /// status not read yet counts as not reported: the notice shows.
    package static func phase(
        preparing: Bool, live: Bool, status: SessionAgentStatus?, agentSpokeThisRun: Bool = false
    ) -> Phase {
        guard live else { return preparing ? .starting : .none }
        let up = status?.hooksReported == true || agentSpokeThisRun
        return up ? .none : .waitingInTerminal
    }

    /// Whether the Workchat keeps its 3 s feed follow going: the agent is
    /// busy, or the terminal may still wait — then the agent's first line
    /// of the run is read and ends the notice in a folder whose hooks never
    /// report. It stops once the agent is up and idle.
    package static func followsFeed(busy: Bool, phase: Phase) -> Bool {
        busy || phase == .waitingInTerminal
    }

    /// Whether `entries` hold an agent line dated at or after the run's
    /// start. No start known, or an undated line: no (the notice stays).
    package static func agentSpoke(in entries: [SessionFeedEntry], since runStart: Date?) -> Bool {
        guard let runStart else { return false }
        return entries.contains { $0.kind == "agent" && ($0.at.map { $0 >= runStart } ?? false) }
    }
}
