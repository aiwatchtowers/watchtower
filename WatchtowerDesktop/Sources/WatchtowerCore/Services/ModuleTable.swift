import Foundation

/// A module the owner can set up, remove and bring back (quiet start spec
/// §2.1). The raw value is `module_state.module_id`; the order is the order
/// of every list of modules.
package enum ModuleID: String, CaseIterable, Sendable {
    case workbench, watchman, meetings
    case catchUp = "catch-up"
    case digests, people, memory, statistics, tracks
    case morningBrief = "morning-brief"
    case ideaFinder = "idea-finder"
    case trackMyThreads = "track-my-threads"
}

/// Something a module reads, as the owner connects it.
package enum ModuleSource: CaseIterable, Sendable {
    case slack, mail, calendar, jira, linear

    /// The organization policy's sources that bring it (`PolicySourceMap`):
    /// Google covers Gmail and Google Calendar.
    var policySources: [String] {
        switch self {
        case .slack: ["slack"]
        case .mail: ["google", "imap"]
        case .calendar: ["google", "caldav"]
        case .jira: ["jira"]
        case .linear: ["linear"]
        }
    }

    /// Known limit: `ConnectedSources` does not tell Gmail from IMAP or
    /// Google Calendar from CalDAV, so while the policy allows one of the
    /// two, a connected account of the other still counts.
    package func isAllowed(by policy: ManagedPolicy) -> Bool {
        policySources.contains(where: policy.sourceAllowed)
    }

    /// Connected, and for Jira with a board chosen: without one nothing is
    /// synced (#572). Slack Live alone is no source: nothing is synced either.
    func isUsable(_ inputs: ReadinessInputs) -> Bool {
        switch self {
        case .slack: inputs.connected.slack
        case .mail: inputs.connected.mail
        case .calendar: inputs.connected.calendar
        case .jira: inputs.connected.jira && inputs.jiraBoardsSelected
        case .linear: inputs.connected.linear
        }
    }
}

package enum ModuleNeed: Equatable, Sendable {
    /// Any one of them is enough.
    case sources(Set<ModuleSource>)
    case folder
    case workbench
    case nothing
}

/// One part of a module. One part that is on and has its need is enough for
/// the module to work.
package struct ModulePart: Equatable, Sendable {
    /// The registry id of the part's own switch; nil when it has none.
    package let switchID: String?
    package let need: ModuleNeed
    /// The daemon runs it only while Slack Digests is on too (#575).
    package let readsSlackDigests: Bool

    init(_ switchID: String? = nil, need: ModuleNeed, readsSlackDigests: Bool = false) {
        self.switchID = switchID
        self.need = need
        self.readsSlackDigests = readsSlackDigests
    }
}

package struct ModuleRow: Identifiable, Equatable, Sendable {
    package let id: ModuleID
    package let name: String
    /// What it does, in one sentence.
    package let sentence: String
    package let parts: [ModulePart]
    /// Nothing is made until background AI is allowed (spec C31).
    package let needsAI: Bool
    /// `SidebarDestination.rawValue` of its tab (the enum lives in the app
    /// target); nil for a module without a tab.
    package let tab: String?

    /// The module's own switches, in the order they are turned off.
    package var switchIDs: [String] { parts.compactMap(\.switchID) }
}

/// The next thing the owner does to set a module up: where Try leads.
package enum ModuleStep: Equatable, Sendable {
    case turnOn([String])
    /// Any one of these sources would do.
    case connect(Set<ModuleSource>)
    /// Slack is Live only: the workspace's own app is needed.
    case connectFullSlack
    case chooseJiraBoards
    case allowBackgroundAI
    /// The module's own explanation (Workbench's folder, Watchman's workbench).
    case explain
}

extension ReadinessInputs {
    /// The fields `ModuleNeeds` reads are the same.
    package func isSameForModules(_ other: Self) -> Bool {
        disabledFeatureIDs == other.disabledFeatureIDs && connected == other.connected
            && jiraBoardsSelected == other.jiraBoardsSelected && slackLiveOnly == other.slackLiveOnly
            && backgroundAI == other.backgroundAI
    }
}

package enum ModuleGap: Equatable, Sendable {
    /// The organization's policy leaves nothing the module could work with (spec D30).
    case closed
    case step(ModuleStep)
}

/// What a module still needs, from its own row (spec C34), not from the
/// readiness of one feature. Whether the module already made something is not
/// read here: a used module is never asked about (`ModuleStateStore`).
package enum ModuleNeeds {
    /// nil: everything is there and the module is getting ready.
    package static func evaluate(_ row: ModuleRow, _ inputs: ReadinessInputs, policy: ManagedPolicy) -> ModuleGap? {
        if row.needsAI, aiForbidden(inputs, policy) { return .closed }
        let parts = row.parts.compactMap { allowedPart($0, policy) }
        guard let first = parts.first else { return .closed }
        if first.need == .folder || first.need == .workbench { return .step(.explain) }

        func isOn(_ part: ModulePart) -> Bool {
            part.switchID.map { !inputs.disabledFeatureIDs.contains($0) } ?? true
        }
        let on = parts.filter(isOn)
        let digestsOff = inputs.disabledFeatureIDs.contains(ModuleTable.slackDigestsID)
        let works = on.contains { hasSource($0, inputs) && !($0.readsSlackDigests && digestsOff) }
        let aiReady = !row.needsAI || inputs.backgroundAI.isAllowed
        if works { return aiReady ? nil : .step(.allowBackgroundAI) }

        // The switch: of parts with one need (Morning brief) all of them, of
        // parts with different needs (Digests) the first one allowed.
        let off = parts.filter { $0.need == first.need && !isOn($0) }.compactMap(\.switchID)
        if !off.isEmpty { return .step(.turnOn(off)) }
        if !on.contains(where: { hasSource($0, inputs) }) { return .step(sourceStep(on, inputs)) }
        return .step(.turnOn([ModuleTable.slackDigestsID]))
    }

    private static func aiForbidden(_ inputs: ReadinessInputs, _ policy: ManagedPolicy) -> Bool {
        policy.allowBackgroundAI == false
            || (!inputs.backgroundAI.isAllowed && inputs.backgroundAI.reason == .organization)
    }

    /// The part with only the sources the policy allows; nil when none is left.
    private static func allowedPart(_ part: ModulePart, _ policy: ManagedPolicy) -> ModulePart? {
        guard case .sources(let sources) = part.need else { return part }
        let allowed = sources.filter { $0.isAllowed(by: policy) }
        guard !allowed.isEmpty else { return nil }
        return ModulePart(part.switchID, need: .sources(allowed), readsSlackDigests: part.readsSlackDigests)
    }

    private static func sources(_ part: ModulePart) -> Set<ModuleSource> {
        if case .sources(let sources) = part.need { return sources }
        return []
    }

    private static func hasSource(_ part: ModulePart, _ inputs: ReadinessInputs) -> Bool {
        guard case .sources(let sources) = part.need else { return true }
        return sources.contains { $0.isUsable(inputs) }
    }

    /// No part that is on has a source: Jira that waits for its boards comes
    /// first (it is connected already), then the first part's own sources.
    private static func sourceStep(_ on: [ModulePart], _ inputs: ReadinessInputs) -> ModuleStep {
        if inputs.connected.jira, on.contains(where: { sources($0).contains(.jira) }) { return .chooseJiraBoards }
        let wanted = on.first.map(sources) ?? []
        return inputs.slackLiveOnly && wanted.contains(.slack) ? .connectFullSlack : .connect(wanted)
    }
}

/// One row per module (spec §2.2's table). Inbox, Home, Targets, Connections
/// and Automations have none: they cannot be removed.
package enum ModuleTable {
    package static let slackDigestsID = "slack-digests"

    package static let rows: [ModuleRow] = [
        ModuleRow(
            id: .workbench, name: "Workbench",
            sentence: "Coding agents work in a folder you choose, on a board you can see.",
            parts: [ModulePart(need: .folder)], needsAI: false, tab: "projects"),
        ModuleRow(
            id: .watchman, name: "Watchman",
            sentence: "Answers agents for you while you are away. Needs a workbench.",
            parts: [ModulePart(need: .workbench)], needsAI: false, tab: nil),
        ModuleRow(
            id: .meetings, name: "Meetings", sentence: tabSentence("calendar"),
            parts: [ModulePart(need: .sources([.calendar]))], needsAI: false, tab: "calendar"),
        ModuleRow(
            id: .catchUp, name: "Catch Up", sentence: tabSentence("catchUp"),
            parts: [ModulePart(need: anySource)], needsAI: false, tab: "catchUp"),
        ModuleRow(
            id: .digests, name: "Digests", sentence: tabSentence("digests"),
            parts: [
                ModulePart(slackDigestsID, need: .sources([.slack])),
                ModulePart("stream-digests", need: .sources([.mail, .jira, .linear]))
            ],
            needsAI: true, tab: "digests"),
        ModuleRow(
            id: .people, name: "People", sentence: tabSentence("people"),
            parts: [ModulePart("people-cards", need: .sources([.slack]), readsSlackDigests: true)],
            needsAI: true, tab: "people"),
        ModuleRow(
            id: .memory, name: "Memory", sentence: tabSentence("memory"),
            parts: [ModulePart("memory", need: anySource)], needsAI: true, tab: "memory"),
        ModuleRow(
            id: .statistics, name: "Statistics", sentence: tabSentence("statistics"),
            parts: [ModulePart(need: .sources([.slack]))], needsAI: false, tab: "statistics"),
        ModuleRow(
            id: .tracks, name: "Tracks", sentence: tabSentence("tracks"),
            parts: [ModulePart("tracks", need: .sources([.slack]), readsSlackDigests: true)], needsAI: true, tab: nil),
        ModuleRow(
            id: .morningBrief, name: "Morning brief",
            sentence: "A morning briefing: meetings, what needs you, what changed.",
            parts: [ModulePart("briefing", need: anySource), ModulePart("day-plan", need: anySource)],
            needsAI: true, tab: nil),
        ModuleRow(
            id: .ideaFinder, name: "Idea finder",
            sentence: "Collects ideas and decisions from your conversations.",
            parts: [ModulePart("ideas", need: .nothing)], needsAI: true, tab: nil),
        ModuleRow(
            id: .trackMyThreads, name: "Track my threads",
            sentence: "Finds Slack threads that involve you and keeps a track of each.",
            parts: [ModulePart("tracks", need: .sources([.slack]), readsSlackDigests: true)], needsAI: true, tab: nil)
    ]

    package static func row(_ id: ModuleID) -> ModuleRow {
        // `testEveryModuleHasARow` holds the table complete.
        rows.first { $0.id == id } ?? rows[0]
    }

    /// The module behind a tab (`SidebarDestination.rawValue`); nil for a tab
    /// that is no module.
    package static func row(tab: String) -> ModuleRow? { rows.first { $0.tab == tab } }

    private static let anySource = ModuleNeed.sources(Set(ModuleSource.allCases))

    /// The tab's own sentence, so a module says the same thing everywhere.
    private static func tabSentence(_ copyKey: String) -> String {
        EmptyStateCopyTable.copy(for: copyKey, briefingHour: 8)?.landsHere ?? ""
    }
}
