import Foundation
import WatchtowerCore

/// The agents' transcripts as the center finds them: whether a row's stored
/// session has one, and whether a relaunch resumes it.
extension TerminalCenter {
    /// Each agent's transcript lookup over this center's seams.
    private var transcriptLookups: AgentTranscriptLookups {
        AgentTranscriptLookups(sessionFile: transcriptExists, rollout: rolloutExists, sessionState: sessionStateExists)
    }

    /// Whether the agent has a transcript for the row's stored session id,
    /// through its session adapter: Claude Code's under `~/.claude`, Codex's
    /// rollout under its home in the app's environment. No id, no transcript.
    /// A lookup that failed, or an agent without one, reads as none here, so
    /// it decides only what a wrong "none" does not harm (an AI title, and
    /// `--session-id` or `--resume` with the same id); whether there is a
    /// conversation is `hasConversation`'s answer. A relaunch of an agent that
    /// mints its own id is decided by the view model with `resumesStoredID`,
    /// which passes the answer.
    func hasTranscript(_ session: TerminalSession) -> Bool {
        guard let id = session.agentSessionID, let agent = session.kind.agent?.session else { return false }
        let home = agent.transcriptHome(environment: Constants.resolvedEnvironmentIfReady())
        return (try? agent.transcriptExists(id: id, storedPath: session.transcriptPath, home: home, in: transcriptLookups))
            ?? false
    }

    /// Whether the title poll may ask the CLI for the row's title: its agent
    /// has a transcript here, or has no lookup and reported a turn in this
    /// run (`reportedState`), so the CLI, which reads the agent's own record,
    /// may find the owner's words.
    func mayHaveOwnerText(_ session: TerminalSession, reportedState: Bool) -> Bool {
        guard let id = session.agentSessionID, let agent = session.kind.agent?.session else { return false }
        guard !agent.looksUpTranscripts else { return hasTranscript(session) }
        return agent.isValidSessionID(id) && reportedState
    }

    /// Whether the row of an agent whose id the app chooses
    /// (`AgentSessionCaps.appSessionID`) has a conversation to go back to. An
    /// agent with a transcript lookup answers with it, and a lookup that
    /// failed throws. One without (`SessionAgent.looksUpTranscripts` false)
    /// has one whenever its stored id is valid: its start takes the same id
    /// either way, so the agent itself opens the conversation or begins it.
    func hasConversation(_ session: TerminalSession) throws -> Bool {
        guard let id = session.agentSessionID, let agent = session.kind.agent?.session, agent.caps.appSessionID else { return false }
        guard agent.looksUpTranscripts else { return agent.isValidSessionID(id) }
        let home = agent.transcriptHome(environment: Constants.resolvedEnvironmentIfReady())
        return try agent.transcriptExists(id: id, storedPath: session.transcriptPath, home: home, in: transcriptLookups)
    }

    /// Whether relaunching (not fresh) the row of an agent that mints its own
    /// session id (`AgentSessionCaps.appSessionID` false: Codex) resumes its
    /// stored id: a valid id whose transcript exists — at its stored path, or
    /// under `home` (the login shell's, resolved by the caller; nil checks the
    /// stored path alone). Throws when the agent's transcript folder could not
    /// be listed, so the caller does not drop the id on it.
    func resumesStoredID(_ session: TerminalSession, home: URL?) throws -> Bool {
        guard let agent = session.kind.agent?.session, !agent.caps.appSessionID,
              let id = session.agentSessionID, agent.isValidSessionID(id) else {
            return false
        }
        return try agent.transcriptExists(id: id, storedPath: session.transcriptPath, home: home, in: transcriptLookups)
    }
}

extension TerminalCenter {
    /// The path with symlinks resolved; a path that does not exist (any
    /// more) only standardized.
    static func resolvedPath(_ path: String) -> String {
        let standard = URL(fileURLWithPath: path).standardizedFileURL.path
        guard let resolved = realpath(standard, nil) else { return standard }
        defer { free(resolved) }
        return String(cString: resolved)
    }
}
