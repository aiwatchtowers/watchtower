import Foundation

/// One agent a launch menu offers (board #399, D1): its title, and whether
/// its CLI is there. A missing one stays listed, disabled, with a hint.
package struct AgentChoice: Identifiable, Equatable, Sendable {
    package let agent: AgentKind
    package let title: String
    package let isAvailable: Bool
    /// Why the entry is disabled; nil when it is available.
    package let hint: String?

    package var id: AgentKind { agent }
}

/// The per-launch agent choice of the Workbench tab: the New session menus
/// (header, pane, sessions panel, ⌘T switcher, the hand-off sheet) list every
/// agent; Work on It runs the default agent and its menu offers the others.
/// Standalone terminals are not covered: Codex needs a workbench.
package enum AgentChoicePresentation {
    /// "New Claude Code session", "New Codex session", in a fixed order; an
    /// agent whose provider the organization's policy forbids (#608) is not
    /// listed.
    package static func newSessionAgentChoices(
        policy: ManagedPolicy = .none, available: (AgentKind) -> Bool
    ) -> [AgentChoice] {
        AgentKind.allCases.filter { policy.providerAllowed($0.rawValue) }
            .map { choice($0, title: "New \($0.displayName) session", available: available($0)) }
    }

    /// Work on It's menu: "Work on It with …" for every agent but the
    /// default, which the button itself runs.
    package static func workOnOthers(
        defaultAgent: AgentKind, policy: ManagedPolicy = .none, available: (AgentKind) -> Bool
    ) -> [AgentChoice] {
        AgentKind.allCases.filter { $0 != defaultAgent && policy.providerAllowed($0.rawValue) }.map {
            choice($0, title: "Work on It with \($0.displayName)", available: available($0))
        }
    }

    /// Work on It's help: the agent of the session it opens, else the one it
    /// starts.
    package static func workOnHelp(existing: AgentKind?, defaultAgent: AgentKind) -> String {
        if let existing { return "Open the \(existing.displayName) session for this target" }
        return "Start a \(defaultAgent.displayName) session for this target"
    }

    /// Why an agent's entry is disabled: its row's config path key names
    /// where to point Watchtower at it.
    package static func notInstalledHint(_ agent: AgentKind) -> String {
        guard let key = agent.row?.setup.pathKey, !key.isEmpty else { return "\(agent.displayName) was not found." }
        return "\(agent.displayName) was not found. Install it, or set \(key) in Watchtower's config."
    }

    /// The agent the standalone terminal menu starts: the primary agent when
    /// it runs without a workbench, else the first that does (a
    /// `launch_via_cli` agent resolves each start through its workbench);
    /// nil when none does. Never the owner's configured default.
    package static var standaloneAgent: AgentKind? {
        let runsStandalone = { (agent: AgentKind) in agent.row?.caps.launchViaCLI == false }
        if runsStandalone(.primary) { return .primary }
        return AgentKind.allCases.first(where: runsStandalone)
    }

    /// Whether Settings → Workbench shows the default agent's CLI path field
    /// beside a local AI server (the cloud AI settings show both paths, a
    /// local server none): for an agent whose row saves its path under
    /// `codex_path`, the one key that field edits. Read from the row, never
    /// from which agent the registry calls the default.
    package static func showsWorkbenchPathField(_ agent: AgentKind) -> Bool {
        agent.row?.setup.pathKey == "codex_path"
    }

    /// Delete Session's confirmation: the agent's own record stays, in its
    /// row's words. A shell keeps the primary agent's wording it always had.
    package static func deleteSessionMessage(_ kind: TerminalSession.Kind) -> String {
        switch kind {
        case let .agent(agent): agent.row?.copy.delete ?? unsupportedDeleteMessage
        case .shell: AgentKind.primary.row?.copy.delete ?? unsupportedDeleteMessage
        case .unsupported: unsupportedDeleteMessage
        }
    }

    private static let unsupportedDeleteMessage = "It leaves the list. Its agent's own session record is kept."

    private static func choice(_ agent: AgentKind, title: String, available: Bool) -> AgentChoice {
        AgentChoice(
            agent: agent,
            title: available ? title : "\(title) (not installed)",
            isAvailable: available,
            hint: available ? nil : notInstalledHint(agent)
        )
    }
}
