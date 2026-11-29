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
    package static let showTerminal = "Show Terminal"

    /// `preparing`: the session is still placed and launched. `live`: its
    /// run is up. `status`: its hook status (nil when not read yet). The
    /// agent has reported this run once a hook state of the run is trusted
    /// (`at`) or the SessionStart hook marked the run (`runMarked`) — the
    /// two facts `SessionControl.isIdle` lets a Workchat line go on, so the
    /// notice leaves exactly when a held line may be delivered. A status not
    /// read yet counts as not reported: the notice shows.
    package static func phase(preparing: Bool, live: Bool, status: SessionAgentStatus?) -> Phase {
        guard live else { return preparing ? .starting : .none }
        let reported = status.map { $0.at != nil || $0.runMarked } ?? false
        return reported ? .none : .waitingInTerminal
    }
}
