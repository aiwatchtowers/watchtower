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
/// agent that can start (`AgentKind.launchable`); Work on It runs the default agent and its menu offers the others.
/// Standalone terminals are not covered: Codex needs a workbench.
package enum AgentChoicePresentation {
    /// "New Claude Code session", "New Codex session", in a fixed order; an
    /// agent whose provider the organization's policy forbids (#608) is not
    /// listed.
    package static func newSessionAgentChoices(
        policy: ManagedPolicy = .none, available: (AgentKind) -> Bool
    ) -> [AgentChoice] {
        AgentKind.launchable.filter { policy.providerAllowed($0.rawValue) }
            .map { choice($0, title: "New \($0.displayName) session", available: available($0)) }
    }

    /// Work on It's menu: "Work on It with …" for every agent but the
    /// default, which the button itself runs.
    package static func workOnOthers(
        defaultAgent: AgentKind, policy: ManagedPolicy = .none, available: (AgentKind) -> Bool
    ) -> [AgentChoice] {
        AgentKind.launchable.filter { $0 != defaultAgent && policy.providerAllowed($0.rawValue) }.map {
            choice($0, title: "Work on It with \($0.displayName)", available: available($0))
        }
    }

    /// Work on It's help: the agent of the session it opens, else the one it
    /// starts.
    package static func workOnHelp(existing: AgentKind?, defaultAgent: AgentKind) -> String {
        if let existing { return "Open the \(existing.displayName) session for this target" }
        return "Start a \(defaultAgent.displayName) session for this target"
    }

    /// Why an agent's entry is disabled: `agents.<id>.path`, the key every
    /// writer writes (`AgentPathConfig.key(for:)`), names where to point
    /// Watchtower at it — not the row's `path_key`, which an older CLI may
    /// spell as a legacy key. An agent whose row has no path setting gets no
    /// key.
    package static func notInstalledHint(_ agent: AgentKind) -> String {
        guard agent.row?.setup.pathKey.isEmpty == false else { return "\(agent.displayName) was not found." }
        let key = AgentPathConfig.key(for: agent.rawValue)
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

    /// The CLI path field Settings → Workbench shows for the default agent
    /// when the AI settings do not show it
    /// (`ConfigService.workbenchPathField`): any session agent but the
    /// primary whose row has a path setting gets one, for the row's id
    /// (`ConfigService.agentPath(_:)`, saved to `agents.<id>.path`) and
    /// labelled with its name. The same rows `ConfigService` reads paths for.
    package struct PathField: Equatable, Sendable {
        package let id: String
        package let label: String
    }

    @MainActor
    package static func workbenchPathField(_ agent: AgentKind) -> PathField? {
        guard agent != .primary, let row = agent.row, !row.setup.pathKey.isEmpty else { return nil }
        return PathField(id: row.id, label: ProviderSettingsCopy.path(named: row.displayName))
    }

    /// Settings' Default Agent choices: every agent that can start, plus the
    /// configured value when it is none of them, so the picker shows it
    /// ("unknown agent <id>", or a pending agent's name with
    /// `AgentKind.launchRefusal` below) instead of an empty selection. One
    /// the organization's policy forbids is left out the same way.
    package static func defaultAgentChoices(
        current: AgentKind, allowed: (String) -> Bool = { _ in true }
    ) -> [AgentKind] {
        let offered = AgentKind.launchable.filter { allowed($0.rawValue) }
        return offered.contains(current) ? offered : offered + [current]
    }

    /// A start refused because the configured default agent is one this
    /// version has no row for: never run as another agent.
    package static func unknownDefaultAgentRefusal(_ agent: AgentKind) -> String {
        "The default agent \"\(agent.rawValue)\" is unknown to this version of Watchtower. "
            + "Pick another in Settings → System → Workbench."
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
