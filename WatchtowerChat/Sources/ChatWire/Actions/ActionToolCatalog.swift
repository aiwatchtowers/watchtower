import Foundation

/// What an agent-actions tool means to the owner: a human title, one line on
/// what it does, and where its result lands.
public struct ReactionToolInfo: Equatable, Sendable {
    public let title: String
    public let summary: String
    public let destination: String
    /// An `External` or `AlwaysAsk` tool (Go `internal/tools`) — `SetTrust`
    /// refuses `execute` for it, so it lands behind Approve whatever
    /// `tool_trust` says.
    public let alwaysAsks: Bool

    public init(title: String, summary: String, destination: String, alwaysAsks: Bool) {
        self.title = title
        self.summary = summary
        self.destination = destination
        self.alwaysAsks = alwaysAsks
    }
}

/// The ONE tool id → human name mapping: the Inbox cheat sheet, the agent-
/// action card title (on the Mac and the iPhone) and the Settings
/// reaction-dictionary editor all read it, so a tool never goes by two names.
/// An unknown tool id is shown as itself. `WatchtowerCore`'s
/// `ReactionToolCatalog` reads it and adds the reaction wording.
public enum ActionToolCatalog {
    private static let entries: [String: ReactionToolInfo] = [
        "create_target": ReactionToolInfo(
            title: "Create a target",
            summary: "Turns the message into a target",
            destination: "Targets",
            alwaysAsks: false
        ),
        "create_jira_issue": ReactionToolInfo(
            title: "Create a Jira issue",
            summary: "Drafts a Jira issue from the message",
            destination: "Jira",
            alwaysAsks: true
        ),
        // On the reaction surface too (Linear plan 2, lane 3): a mapping may
        // name it to always draft in Linear.
        "create_linear_issue": ReactionToolInfo(
            title: "Create a Linear issue",
            summary: "Drafts a Linear issue",
            destination: "Linear",
            alwaysAsks: true
        ),
        "create_track": ReactionToolInfo(
            title: "Track this",
            summary: "Starts a track following the topic",
            destination: "Tracks",
            alwaysAsks: false
        ),
        "create_idea": ReactionToolInfo(
            title: "Save as idea",
            summary: "Captures the message as an idea",
            destination: "Ideas",
            alwaysAsks: false
        ),
        "artifact_edit": ReactionToolInfo(
            title: "Update artifact",
            summary: "Changes passages of an artifact in the chat",
            destination: "Chat",
            alwaysAsks: false
        ),
        "remind_me": ReactionToolInfo(
            title: "Remind me",
            summary: "Resurfaces the message later (tomorrow 09:00 unless the message names a time)",
            destination: "Inbox",
            alwaysAsks: false
        ),
        "brief_context": ReactionToolInfo(
            title: "Brief me",
            summary: "Summarises the message's thread: what it's about, who's involved, what's decided, what you're asked",
            destination: "Inbox",
            alwaysAsks: false
        ),
        // Not a reaction tool (main AI Chat only), but its proposals render
        // on the same agent-action card, so it gets its human name here too.
        "connect_jira_board": ReactionToolInfo(
            title: "Connect a Jira board",
            summary: "Starts watching a Jira board",
            destination: "Jira",
            alwaysAsks: true
        ),
        // Main AI Chat only, not a reaction tool. Local, but `AlwaysAsk` in
        // Go: a bulk dismiss always lands behind Approve.
        "dismiss_tracks": ReactionToolInfo(
            title: "Dismiss tracks",
            summary: "Dismisses tracks in bulk (reversible from the Tracks tab)",
            destination: "Tracks",
            alwaysAsks: true
        ),
        // Chat-only Jira issue writes (spec 2026-09-26 §8) — External, so they
        // always land behind Approve; not in ReactionDictionaryTools.all.
        "add_jira_comment": ReactionToolInfo(
            title: "Comment on a Jira issue",
            summary: "Posts a comment on an existing issue",
            destination: "Jira",
            alwaysAsks: true
        ),
        "transition_jira_issue": ReactionToolInfo(
            title: "Move a Jira issue",
            summary: "Moves an existing issue to another status",
            destination: "Jira",
            alwaysAsks: true
        ),
        "assign_jira_issue": ReactionToolInfo(
            title: "Assign a Jira issue",
            summary: "Sets an existing issue's assignee",
            destination: "Jira",
            alwaysAsks: true
        ),
        "update_jira_issue": ReactionToolInfo(
            title: "Update a Jira issue",
            summary: "Edits an existing issue's summary, priority, labels or due date",
            destination: "Jira",
            alwaysAsks: true
        ),
        // The Linear twins of the Jira writes (#694) — External, so always
        // behind Approve; for approval-card titles, not the reaction dictionary.
        "add_linear_comment": ReactionToolInfo(
            title: "Comment on a Linear issue",
            summary: "Posts a comment on an existing issue",
            destination: "Linear",
            alwaysAsks: true
        ),
        "transition_linear_issue": ReactionToolInfo(
            title: "Move a Linear issue",
            summary: "Moves an existing issue to another workflow state",
            destination: "Linear",
            alwaysAsks: true
        ),
        "assign_linear_issue": ReactionToolInfo(
            title: "Assign a Linear issue",
            summary: "Sets an existing issue's assignee",
            destination: "Linear",
            alwaysAsks: true
        ),
        "update_linear_issue": ReactionToolInfo(
            title: "Update a Linear issue",
            summary: "Edits an existing issue's title, priority, labels, due date or estimate",
            destination: "Linear",
            alwaysAsks: true
        ),
        // Chat-only Confluence page edit (spec 2026-09-30 §6) — External.
        "edit_confluence_page": ReactionToolInfo(
            title: "Edit a Confluence page",
            summary: "Changes text or a section of an existing Confluence page",
            destination: "Confluence",
            alwaysAsks: true
        ),
        // Main chat + workbench sessions (spec 2026-10-02) — External: always
        // behind Approve, the owner may edit the text first.
        "send_slack_message": ReactionToolInfo(
            title: "Send to Slack",
            summary: "Sends a message as you to a channel, a thread or a person",
            destination: "Slack",
            alwaysAsks: true
        ),
        // The agent browser's cards (#3215): filed by Watchtower, answered on their own card.
        BrowserCardProposal.grantTool: ReactionToolInfo(
            title: "Open sites in the agent's browser",
            summary: "Lets the agent open the named sites in its own browser",
            destination: "Browser",
            alwaysAsks: true
        ),
        BrowserCardProposal.signinTool: ReactionToolInfo(
            title: "Sign in in the agent's browser",
            summary: "Waits for you to sign in to a site in the browser panel",
            destination: "Browser",
            alwaysAsks: true
        ),
        // The full chats and `watchtower mcp --targets` (personal target hierarchy) — local but AlwaysAsk: a chat's or an
        // external agent's change to the owner's targets is written only after Approve. Go `inboxfeed.toolTitles` names them.
        "create_personal_targets": ReactionToolInfo(
            title: "Create targets",
            summary: "Creates personal targets, and may move existing ones under them",
            destination: "Targets",
            alwaysAsks: true
        ),
        "update_personal_target": ReactionToolInfo(
            title: "Update a target",
            summary: "Renames, moves or changes a personal target",
            destination: "Targets",
            alwaysAsks: true
        ),
        "delete_personal_target": ReactionToolInfo(
            title: "Delete a target",
            summary: "Deletes a personal target; its sub-targets move to the top level",
            destination: "Targets",
            alwaysAsks: true
        ),
        // The inbox Tune chat only (FOLDER-02) — local but AlwaysAsk: a
        // route is written only after the owner's Approve.
        "propose_inbox_route": ReactionToolInfo(
            title: "Move to a folder",
            summary: "Sends an automation's Inbox cards, its open past ones included, to a folder",
            destination: "Inbox",
            alwaysAsks: true
        ),
        // The Watchman chat only (watchman mode D16), AlwaysAsk.
        "watchman_goal_set": ReactionToolInfo(
            title: "Change the goal",
            summary: "Replaces the goal and the criteria Watchman works to",
            destination: "Watchman",
            alwaysAsks: true
        ),
        "watchman_instruction_set": ReactionToolInfo(
            title: "Change the instruction",
            summary: "Replaces your instruction to Watchman for a target or a session",
            destination: "Watchman",
            alwaysAsks: true
        ),
        "watchman_agent_line": ReactionToolInfo(
            title: "Send a line to the agent",
            summary: "Types one line into a session's agent",
            destination: "Watchman",
            alwaysAsks: true
        ),
        // The Watchman goal chat's close of one of its sessions (spec 2026-12-13-watchman-chat-session-control §7).
        "close_session": ReactionToolInfo(
            title: "Close a session",
            summary: "Stops a session, removes its worktree and branch when nothing unmerged is lost, and deletes it",
            destination: "Watchman",
            alwaysAsks: false
        ),
        // The Watchman goal chat's note to the sessions under its goal (spec 2026-12-29-watchman-manager §1.4).
        "watchman_channel_post": ReactionToolInfo(
            title: "Post in a channel",
            summary: "Leaves a note in a task's channel for the sessions that work on it",
            destination: "Watchman",
            alwaysAsks: false
        ),
        // A decision the owner made in the Watchman goal chat (spec 2026-12-29-watchman-manager §5.7).
        "watchman_decision_record": ReactionToolInfo(
            title: "Record your decision",
            summary: "Writes a decision you made in the chat to the decisions, with your own words",
            destination: "Watchman",
            alwaysAsks: false
        ),
        // The tasks one criterion of the goal waits for (spec 2026-12-29-watchman-manager §5.6).
        "watchman_criterion_tasks": ReactionToolInfo(
            title: "Set a criterion's tasks",
            summary: "Says which tasks deliver one of the goal's criteria",
            destination: "Watchman",
            alwaysAsks: false
        ),
        // The stored connector-call name keeps its own copy, found by name
        // (the Mac's stored rows) and by class alike (spec 2026-10-16 D5).
        ConnectorCallProposal.tool: ReactionToolInfo(
            title: "Use a claude.ai connector",
            summary: "Runs a write through one of your claude.ai connectors once you approve it",
            destination: "claude.ai",
            alwaysAsks: true
        )
    ]

    /// A connector call of a tool with no entry of its own — External, AlwaysAsk, applied by the chat session
    /// itself once approved. Cards reach it by class (`info(for action:)`), not by the tool's name; the copy names
    /// no assistant.
    public static let connectorCallInfo = ReactionToolInfo(
        title: "Use a connector",
        summary: "Runs a write through one of your assistant's connectors once you approve it",
        destination: "Connector",
        alwaysAsks: true
    )

    public static func info(for tool: String) -> ReactionToolInfo? {
        entries[tool]
    }

    public static func title(for tool: String) -> String {
        entries[tool]?.title ?? tool
    }

    /// The action's entry: the tool's own, else for a connector call by class or registry name
    /// (`ConnectorCallProposal.isConnectorCall`) the neutral connector entry.
    public static func info(for action: ChatAgentAction) -> ReactionToolInfo? {
        entries[action.tool] ?? (ConnectorCallProposal.isConnectorCall(action) ? connectorCallInfo : nil)
    }

    public static func title(for action: ChatAgentAction) -> String {
        info(for: action)?.title ?? action.tool
    }
}
