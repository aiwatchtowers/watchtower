import Foundation

/// What a tab's empty state says: what lands here, whose readiness line
/// shows, and the one thing to do now.
package struct EmptyStateCopy: Equatable, Sendable {
    /// SF Symbol, the tab's sidebar icon.
    package let icon: String
    /// "No briefings yet"
    package let title: String
    /// One sentence; `{hour}` is already filled in by `EmptyStateCopyTable.copy`.
    package let landsHere: String
    /// Whose readiness line shows; nil = none.
    package let feature: ReadinessFeature?
    package let primaryAction: EmptyStateAction?

    package init(
        icon: String, title: String, landsHere: String, feature: ReadinessFeature?, primaryAction: EmptyStateAction?
    ) {
        self.icon = icon
        self.title = title
        self.landsHere = landsHere
        self.feature = feature
        self.primaryAction = primaryAction
    }
}

/// A Getting ready card's text: the feature's name and what it makes.
package struct FeatureCardCopy: Equatable, Sendable {
    /// "Digests"
    package let title: String
    /// One sentence; any hour is already filled in.
    package let whatItIs: String

    package init(title: String, whatItIs: String) {
        self.title = title
        self.whatItIs = whatItIs
    }
}

package enum EmptyStateAction: Equatable, Sendable {
    /// Shown only when readiness is `.off`.
    case turnOn(featureID: String)
    /// Shown only when readiness is `.needsSource`.
    case connect(ReadinessSource)
    /// A Settings tab, e.g. "features" for the briefing and day plan hours,
    /// under the button's own label.
    case openSettings(tab: String, label: String)
    /// A built-in automation's card in Automations → Built in (by its
    /// built-in id), e.g. Morning brief for the briefing and day plan hour.
    case openBuiltin(id: String, label: String)
    /// The tab's own existing action (e.g. "Build a recap").
    case tabAction(label: String)
    /// Opens the background AI consent screen; shown only when readiness is
    /// `.backgroundAIPaused(managed: false)` (#1886).
    case allowBackgroundAI
}

/// The per-tab copy (first-run spec §1.5). UI text is English only.
package enum EmptyStateCopyTable {
    /// Keyed by `SidebarDestination.rawValue` (SidebarDestination lives in the
    /// Desktop target; Workbench's persisted raw value is "projects"), plus
    /// the Inbox legacy lists' own keys (`InboxLegacyList.emptyCopyKey`) and the
    /// Inbox folders' (`InboxFolderListContent.emptyCopyKey`); `folderTitle`
    /// fills an owner folder's `{folder}`.
    package static func copy(
        for destinationRawValue: String, briefingHour: Int, folderTitle: String = ""
    ) -> EmptyStateCopy? {
        guard let row = rows[destinationRawValue] else { return nil }
        if destinationRawValue == "inboxFolder" {
            return EmptyStateCopy(
                icon: row.icon, title: row.title.replacingOccurrences(of: "{folder}", with: folderTitle),
                landsHere: row.landsHere, feature: row.feature, primaryAction: row.primaryAction)
        }
        // The day plan is made with the brief, after the briefing hour
        // (`day_plan.hour` is retired).
        guard ["briefings", "dayPlan"].contains(destinationRawValue) else { return row }
        let hour = briefingHour
        return EmptyStateCopy(
            icon: row.icon,
            title: row.title,
            landsHere: row.landsHere.replacingOccurrences(of: "{hour}", with: String(format: "%02d:00", hour)),
            feature: row.feature,
            primaryAction: row.primaryAction
        )
    }

    /// Raw values with intentionally no shared empty state (usage,
    /// mcpServer, chat keep theirs; home is never empty; connections always
    /// shows a card per service).
    package static let exempt: Set<String> = ["usage", "mcpServer", "chat", "home", "connections"]

    private static func jira(_ icon: String, _ title: String, _ landsHere: String) -> EmptyStateCopy {
        EmptyStateCopy(icon: icon, title: title, landsHere: landsHere, feature: .jira, primaryAction: .connect(.jira))
    }

    private static let rows: [String: EmptyStateCopy] = [
        "catchUp": EmptyStateCopy(
            icon: "tray.and.arrow.down", title: "No recap yet",
            landsHere: "A recap of what you missed while away, built from Slack, mail, Jira and the calendar.",
            feature: .digests, primaryAction: .tabAction(label: "Build a recap")),
        "briefings": EmptyStateCopy(
            icon: "sun.max", title: "No briefings yet",
            landsHere: "A morning briefing: meetings, what needs you, what changed. Generated once a day at or after {hour}.",
            feature: .briefing, primaryAction: .openBuiltin(id: "morning-brief", label: "Change the hour")),
        "dayPlan": EmptyStateCopy(
            icon: "calendar.day.timeline.left", title: "No day plan yet",
            landsHere: "Your day in time blocks, from the calendar, targets and the briefing. Once a day at or after {hour}.",
            feature: .dayPlan, primaryAction: .openBuiltin(id: "morning-brief", label: "Change the hour")),
        // The Inbox's root folder (inbox builder B); the button is the list
        // header's "+" (New Automation, Inbox redesign).
        "inbox": EmptyStateCopy(
            icon: "tray", title: "Your Inbox is empty",
            landsHere: "Automations put what they make here.",
            feature: .inbox, primaryAction: .tabAction(label: "New Automation…")),
        // An owner folder of the Inbox menu; `{folder}` is its title.
        "inboxFolder": EmptyStateCopy(
            icon: "folder", title: "Nothing in {folder} yet",
            landsHere: "Move an automation here from its ⋯ menu, or make a new one.",
            feature: nil, primaryAction: .tabAction(label: "New Automation…")),
        // Needs approval: the title says it all.
        "inboxApprovals": EmptyStateCopy(
            icon: "checkmark.circle", title: "Nothing waits for your approval", landsHere: "",
            feature: nil, primaryAction: nil),
        // The Inbox's Watchman entry before its first night (C1, `WatchmanJournalCopy.emptyCopyKey`).
        "inboxWatchman": EmptyStateCopy(
            icon: WatchmanStyle.icon, title: "No night yet",
            landsHere: "When you hand a session to Watchman and leave, the decisions it takes for you land here: "
                + "what was asked, what it chose, why, and how sure it was.",
            feature: nil, primaryAction: nil),
        // The Inbox's Messages legacy list (`InboxLegacyList.emptyCopyKey`).
        "inboxMessages": EmptyStateCopy(
            icon: "bubble.left.and.bubble.right", title: "No messages waiting",
            landsHere: "Mentions, DMs, thread replies, mail and Jira or Linear items that need you.",
            feature: .inbox, primaryAction: nil),
        "ideas": EmptyStateCopy(
            icon: "lightbulb", title: "No ideas yet",
            landsHere: "Ideas and decisions picked up from conversations, every ~6 h.",
            feature: .ideas, primaryAction: nil),
        "calendar": EmptyStateCopy(
            icon: "calendar", title: "No meetings yet",
            landsHere: "Today's meetings with prep.",
            feature: .calendar, primaryAction: .connect(.calendar)),
        "targets": EmptyStateCopy(
            icon: "scope", title: "No targets yet",
            landsHere: "Your tasks — from you, from Slack reactions, from meetings.",
            feature: nil, primaryAction: .tabAction(label: "New target")),
        "tracks": EmptyStateCopy(
            icon: "binoculars", title: "No tracks yet",
            landsHere: "Ongoing topics Watchtower follows across channels.",
            feature: .tracks, primaryAction: nil),
        "projects": EmptyStateCopy(
            icon: "folder.badge.gearshape", title: "No workbenches yet",
            landsHere: "Boards bound to a folder, where Claude Code or Codex works.",
            feature: nil, primaryAction: .tabAction(label: "Add a folder")),
        "automations": EmptyStateCopy(
            icon: "gearshape.2", title: "No automations yet",
            landsHere: "Recipes the assistant runs for you on a schedule, on an event or at a click.",
            feature: nil, primaryAction: .tabAction(label: "New automation")),
        "digests": EmptyStateCopy(
            icon: "doc.text.magnifyingglass", title: "No digests yet",
            landsHere: "Per-channel summaries after each sync.",
            feature: .digests, primaryAction: nil),
        "people": EmptyStateCopy(
            icon: "person.2", title: "No people cards yet",
            landsHere: "A card per colleague: role, what they work on, how to reach them. First cards after the first digests.",
            feature: .peopleCards, primaryAction: nil),
        "memory": EmptyStateCopy(
            icon: "archivebox", title: "Nothing remembered yet",
            landsHere: "What the assistant remembers about your work.",
            feature: .memory, primaryAction: .turnOn(featureID: "memory")),
        "workload": jira("gauge.with.dots.needle.33percent", "No workload yet", "Jira views: who carries how much work."),
        // Blockers read Jira and Linear (`tracker_issues`); its view folds the
        // two readiness lines into one (`FeatureReadiness.trackerReadiness`).
        "blockers": jira("exclamationmark.triangle", "No blockers yet", "Jira and Linear views: what is blocked and by what."),
        "projectMap": jira("map", "No project map yet", "Jira views: how the projects and their epics fit together."),
        "releases": jira("shippingbox", "No releases yet", "Jira views: upcoming releases and what is in them."),
        // The workbench's Clean Up screen with nothing that can go (board #1107).
        "workbenchCleanup": EmptyStateCopy(
            icon: "checkmark", title: "Nothing to clean up",
            landsHere: "The repository has no other worktree or branch that can go.",
            feature: nil, primaryAction: nil),
        "statistics": EmptyStateCopy(
            icon: "chart.bar.xaxis", title: "No activity yet",
            landsHere: "Activity across channels.",
            feature: .slackSync, primaryAction: nil)
    ]
}

extension EmptyStateCopyTable {
    /// The Getting ready card text per tracked feature. Where a tab's row shows
    /// this feature, `whatItIs` IS that row's `landsHere` (hour filled in); the
    /// five features with no tab row of their own (slackSync, streamDigests,
    /// knowledgeIndex, jira, linear) and the Inbox, whose root's empty state
    /// speaks of automations only, have their own sentence here.
    package static func featureCard(_ feature: ReadinessFeature, briefingHour: Int) -> FeatureCardCopy {
        let title = cardTitle(feature)
        let tab: String
        switch feature {
        case .slackSync:
            return FeatureCardCopy(
                title: title,
                whatItIs: "Your Slack channels and messages, synced so everything else has something to read.")
        case .streamDigests:
            return FeatureCardCopy(title: title, whatItIs: "Summaries of what moved in Jira and mail.")
        case .knowledgeIndex:
            return FeatureCardCopy(
                title: title,
                whatItIs: "A search index over your messages, documents and notes for the assistant.")
        case .jira:
            return FeatureCardCopy(title: title, whatItIs: "Your Jira boards, issues and releases.")
        case .linear:
            return FeatureCardCopy(title: title, whatItIs: "Your Linear issues, cycles and projects.")
        case .digests: tab = "digests"
        case .tracks: tab = "tracks"
        case .peopleCards: tab = "people"
        case .briefing: tab = "briefings"
        case .dayPlan: tab = "dayPlan"
        case .ideas: tab = "ideas"
        case .memory: tab = "memory"
        case .inbox:
            // The Inbox's empty root speaks of automations; the feature card
            // keeps what the Inbox holds.
            return FeatureCardCopy(
                title: title, whatItIs: "Your day, messages, tracks, ideas and automation cards that need you.")
        case .calendar: tab = "calendar"
        }
        // Every tab above has a row in `rows`.
        let landsHere = copy(for: tab, briefingHour: briefingHour)?.landsHere ?? ""
        return FeatureCardCopy(title: title, whatItIs: landsHere)
    }

    private static func cardTitle(_ feature: ReadinessFeature) -> String {
        switch feature {
        case .slackSync: "Slack sync"
        case .digests: "Digests"
        case .streamDigests: "Stream digests"
        case .tracks: "Tracks"
        case .peopleCards: "People cards"
        case .briefing: "Briefing"
        case .dayPlan: "Day plan"
        case .ideas: "Ideas"
        case .memory: "Memory"
        case .inbox: "Inbox"
        case .knowledgeIndex: "Knowledge search"
        case .calendar: "Calendar"
        case .jira: "Jira"
        case .linear: "Linear"
        }
    }
}
