import GRDB

/// A kind of data a sidebar tab needs before it has anything to show.
package enum SidebarSource: Sendable {
    /// Slack or mail (Gmail, IMAP/Outlook) — what Statistics is built from,
    /// and one of the sources Inbox and Catch-Up accept.
    case messages
    /// A Google account with Calendar, or a CalDAV/ICS calendar.
    case calendar
    case jira
    /// A Linear workspace: one of the sources Catch-Up accepts.
    case linear
    /// Slack Live is on (screens spec §2.2): Catch-Up and Statistics stay
    /// visible with Live alone and show `Readiness.needsFullSlack`.
    case slackLive
}

/// Which sources are connected, read from the account tables.
package struct ConnectedSources: Equatable, Sendable {
    package var slack: Bool
    package var mail: Bool
    package var calendar: Bool
    package var jira: Bool
    package var linear: Bool
    /// Slack Live is on: each provider's newest probe batch, any `ok`
    /// (SLACKMODE-01). Not a messages source: nothing is synced.
    package var slackLive: Bool

    package init(
        slack: Bool = false,
        mail: Bool = false,
        calendar: Bool = false,
        jira: Bool = false,
        linear: Bool = false,
        slackLive: Bool = false
    ) {
        self.slack = slack
        self.mail = mail
        self.calendar = calendar
        self.jira = jira
        self.linear = linear
        self.slackLive = slackLive
    }

    package static let none = Self()
    /// Fail-open default until the first read: every tab visible.
    package static let all = Self(slack: true, mail: true, calendar: true, jira: true, linear: true, slackLive: true)

    package func provides(_ source: SidebarSource) -> Bool {
        switch source {
        case .messages: slack || mail
        case .calendar: calendar
        case .jira: jira
        case .linear: linear
        case .slackLive: slackLive
        }
    }

    /// Reads the account tables. Removed and purged Slack/Jira/Linear accounts
    /// don't count (a purged account's data is gone, ask #491);
    /// Google, IMAP and calendar accounts are deleted on removal. A paused
    /// account (`enabled = 0`, not removed) counts as connected on purpose:
    /// its synced data is still there to show — unlike
    /// `SlackAccountQueries.hasConnectedAccount`, which counts only enabled
    /// accounts. Slack Live reads `slack_live_status` (no table yet: off).
    package static func fetch(_ db: Database) throws -> Self {
        func any(_ sql: String) throws -> Bool {
            try Bool.fetchOne(db, sql: "SELECT EXISTS(\(sql))") ?? false
        }
        return Self(
            slack: try any("SELECT 1 FROM slack_accounts WHERE status NOT IN ('removed', 'purged')"),
            mail: try any("SELECT 1 FROM google_accounts WHERE gmail_enabled = 1")
                || any("SELECT 1 FROM email_accounts"),
            calendar: try any("SELECT 1 FROM google_accounts WHERE calendar_enabled = 1")
                || any("SELECT 1 FROM calendar_accounts"),
            jira: try any("SELECT 1 FROM jira_accounts WHERE status NOT IN ('removed', 'purged')"),
            linear: try any("SELECT 1 FROM linear_accounts WHERE status NOT IN ('removed', 'purged')"),
            slackLive: try ReadinessQueries.slackLiveVerdicts(db).contains("ok")
        )
    }
}

/// The sidebar's visibility rule, pure: a tab shows when its feature rule
/// AND its source rule both hold.
package enum SidebarVisibility {
    /// `requiredFeatures`: visible iff ANY is enabled (nil = no feature
    /// gate). `requiredSources`: visible iff ANY is connected (nil = no
    /// source gate).
    package static func isVisible(
        requiredFeatures: [String]?,
        requiredSources: [SidebarSource]?,
        disabledFeatures: Set<String>,
        connected: ConnectedSources
    ) -> Bool {
        let featuresHold = requiredFeatures.map { $0.contains { !disabledFeatures.contains($0) } } ?? true
        let sourcesHold = requiredSources.map { $0.contains { connected.provides($0) } } ?? true
        return featuresHold && sourcesHold
    }

    /// Why `isVisible` says no; nil when the tab shows. A failing feature
    /// gate speaks first: `.policy` when every failing required feature is
    /// among `policyDisabledFeatures` (turned off by the organization),
    /// else `.settings`. Then a failing source gate: `.notConnected` with
    /// the tab's required sources.
    package static func hiddenReason(
        requiredFeatures: [String]?,
        requiredSources: [SidebarSource]?,
        disabledFeatures: Set<String>,
        policyDisabledFeatures: Set<String>,
        connected: ConnectedSources
    ) -> SidebarHiddenReason? {
        if let requiredFeatures, !requiredFeatures.contains(where: { !disabledFeatures.contains($0) }) {
            return requiredFeatures.allSatisfy(policyDisabledFeatures.contains) ? .policy : .settings
        }
        if let requiredSources, !requiredSources.contains(where: connected.provides) {
            return .notConnected(requiredSources)
        }
        return nil
    }
}

/// Why a sidebar tab is hidden; the welcome tour shows `text` on a dimmed
/// module in place of its Open button.
package enum SidebarHiddenReason: Equatable, Sendable {
    case policy
    case settings
    /// The owner removed the tab's module.
    case removed
    case notConnected([SidebarSource])

    package var text: String {
        switch self {
        case .policy: "Turned off by your organization."
        case .settings: "Turned off in Settings → Features."
        case .removed: "You removed it. Bring it back in Settings → Features."
        case let .notConnected(sources):
            "Shows up once you connect \(Self.connectList(sources))."
        }
    }

    /// "A", "A or B", "A, B or C"; more than three names (Catch-Up takes
    /// every source) read as any source. Slack Live beside Slack adds
    /// nothing, so it is left out there.
    private static func connectList(_ sources: [SidebarSource]) -> String {
        let named = sources.contains(.messages) ? sources.filter { $0 != .slackLive } : sources
        let names = named.flatMap(\.connectNames)
        guard let last = names.last else { return "a source" }
        guard names.count <= 3 else { return "any source" }
        return names.count == 1 ? last : names.dropLast().joined(separator: ", ") + " or " + last
    }
}

extension SidebarSource {
    /// The source as the hidden reason names it.
    fileprivate var connectNames: [String] {
        switch self {
        case .messages: ["Slack", "mail"]
        case .calendar: ["a calendar"]
        case .jira: ["Jira"]
        case .linear: ["Linear"]
        case .slackLive: ["Slack Live"]
        }
    }
}
