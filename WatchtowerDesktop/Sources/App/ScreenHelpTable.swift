import WatchtowerCore

/// One ready question of a tab's "?" card (quiet start spec §4.1).
struct ScreenQuestion: Equatable {
    enum Action {
        /// The words go to the help chat; without the provider's tool the guide section opens.
        case ask
        /// The Inbox opens its cheat sheet, with or without AI.
        case reactionCheatSheet
    }

    let text: String
    /// The section of the guide that answers it.
    let guide: GuideSection
    let action: Action
}

/// What the "?" card says about a tab: its title and one to three questions.
struct ScreenHelp {
    let title: String
    let questions: [ScreenQuestion]
}

/// The questions of every tab. No `default`: a new tab does not build without its own. The table is the owner's
/// (spec §4.1): neither a question nor its section changes without them; a section that stops answering is mended.
enum ScreenHelpTable {
    static func help(for destination: SidebarDestination) -> ScreenHelp {
        ScreenHelp(title: "About \(destination.title)", questions: destination.helpQuestions)
    }
}

private extension SidebarDestination {
    var helpQuestions: [ScreenQuestion] {
        switch self {
        case .home:
            [
                ask("What is on this page?", "features/home.md", "how-it-works"),
                ask("What is Waiting for you?", "features/home.md", "waiting-for-you"),
                ask("What should I try first?", "start/first-week.md")
            ]
        case .chat:
            [
                ask("What can I ask here?", "features/ai-chat.md", "why-use-it"),
                ask("Where do the answers come from?", "features/ai-chat.md", "how-it-works"),
                ask("What can it change for me?", "features/ai-chat-actions.md")
            ]
        case .catchUp:
            [
                ask("What is a recap made from?", "features/catch-up.md", "how-it-works"),
                ask("How do I build one?", "features/catch-up.md", "build-a-recap")
            ]
        case .inbox:
            [
                ask("What waits for me here, and what doesn't?", "features/inbox.md", "what-waits-and-what-doesnt"),
                ask("How do I get fewer cards here?", "features/inbox-tune.md", "using-it"),
                question("Which reactions are commands?", "features/inbox.md", "reaction-commands", .reactionCheatSheet)
            ]
        case .calendar:
            [
                ask("Where do these meetings come from?", "features/calendar-and-meeting-prep.md", "where-events-come-from"),
                ask("How do I record a meeting?", "features/meeting-recording.md", "using-it"),
                ask("What does Prepare do?", "features/calendar-and-meeting-prep.md", "what-prepare-reads")
            ]
        case .targets:
            [
                ask("What is a target for?", "features/targets.md", "why-use-it"),
                ask("How do I split a target into steps?", "features/targets.md", "how-it-works"),
                ask("What can the assistant do with it?", "features/targets.md", "how-it-works")
            ]
        case .workbench:
            [
                ask("What is a workbench for?", "features/workbench/README.md", "why-use-it"),
                ask("How do I start one?", "features/workbench/README.md", "using-it"),
                ask("An agent asked me something. Where do I answer?", "features/workbench/asks.md", "find-your-asks")
            ]
        case .automations:
            [
                ask("What can I automate?", "features/automations-recipes.md", "the-templates"),
                ask("How do I make one?", "features/automations.md", "make-one"),
                ask("Can it send or change things without asking me?", "features/automations-safety.md", "what-a-run-can-write")
            ]
        case .digests:
            [
                ask("What gets a digest, and when?", "features/digests.md", "how-it-works"),
                ask("How do I leave a channel out?", "features/statistics.md", "how-it-works")
            ]
        case .people:
            [
                ask("Who gets a card?", "features/people.md", "how-it-works"),
                ask("How do I stop a card for someone?", "features/people.md", "using-it")
            ]
        case .memory:
            [
                ask("What does it remember?", "features/memory.md", "how-it-works"),
                ask("How do I correct it?", "features/memory.md", "using-it")
            ]
        case .statistics:
            [
                ask("What does Mute for AI do?", "features/statistics.md", "how-it-works"),
                ask("How do I stop syncing a channel?", "features/statistics.md", "using-it")
            ]
        case .connections:
            [
                ask("What does each source give me?", "concepts/sources-and-accounts.md", "what-each-source-gives"),
                ask("What happens if I remove an account?", "concepts/sources-and-accounts.md", "what-removing-an-account-does"),
                ask("What leaves my Mac?", "concepts/privacy.md")
            ]
        case .usage:
            [
                ask("What do these numbers mean?", "concepts/ai-providers-and-cost.md", "where-to-see-usage"),
                ask("How do I spend less on AI?", "concepts/ai-providers-and-cost.md", "what-drives-cost")
            ]
        case .mcpServer:
            [
                ask("What is the MCP server for?", "features/claude-code-integration.md", "why-use-it"),
                ask("How do I connect Cursor or Codex?", "features/claude-code-integration.md", "install-for-another-client"),
                ask("Can it change my data?", "features/claude-code-integration.md", "let-your-agent-organise-your-targets")
            ]
        case .notifications:
            [
                ask("How do I turn one kind off?", "features/notifications.md", "choose-where-each-kind-goes"),
                ask("How do I silence everything for a while?", "features/notifications.md", "pause-or-quiet-your-notifications")
            ]
        }
    }

    func ask(_ text: String, _ path: String, _ anchor: String? = nil) -> ScreenQuestion {
        question(text, path, anchor, .ask)
    }

    func question(_ text: String, _ path: String, _ anchor: String?, _ action: ScreenQuestion.Action) -> ScreenQuestion {
        ScreenQuestion(text: text, guide: GuideSection(path: path, anchor: anchor), action: action)
    }
}
