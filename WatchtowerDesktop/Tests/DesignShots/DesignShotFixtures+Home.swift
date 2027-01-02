import SwiftUI
import GRDB
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport

/// Home on fixed sample data (#717, H2): Waiting for you from the mockup's
/// Inbox; Brief of the day from today's brief card (meetings, a conflict,
/// what is urgent), or before it, the meeting in progress, later today, the
/// targets due and tomorrow; two workbenches with sessions, an ask and the
/// coach proposal; Watchman's night; Numbers for today or the week; the links line. The
/// clock and the zone are fixed (Monday 2026-10-19 10:40 UTC), so the times
/// never move.
@MainActor
enum HomeShotFixtures {
    private static let calendar: Calendar = {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = TimeZone(identifier: "UTC") ?? .current
        return calendar
    }()

    private static let now = Date(timeIntervalSince1970: 1_792_406_400) // 2026-10-19 10:40 UTC

    /// `gettingReady`: a first run still preparing, as on a new install.
    /// `backgroundAI`: the paused card (#1886), with the AI features' cards
    /// left out of Getting ready as `GettingReadyPolicy` does.
    /// `inbox`: Waiting for you (H2, Inbox redesign Task 15); the mockup's
    /// six waiting rows by default. `brief`: Brief of the day (Task 16).
    static func home(
        gettingReady: Bool = false,
        purges: [AccountPurge] = [],
        learn: LearnSelection? = nil,
        backgroundAI: HomeBackgroundAICard? = nil,
        recoveryCard: RecoveryPhraseHomeCard? = nil,
        inbox: HomeInbox = .mockup,
        waitingView: HomeWaitingView = .new,
        dismiss: HomeDismissState = HomeDismissState(),
        workbenchHidden: Bool = false,
        brief: HomeBrief = .today,
        dayView: HomeDayView = .today,
        dayShot: DayShot = .week,
        numbersView: HomeNumbersView = .today,
        numbers: NumbersShot = .sample,
        workbenchFailed: Bool = false,
        watchman: WatchmanShot = .night,
        modules: ModulesShot? = nil
    ) -> AnyView {
        var zone = modules?.zone ?? (gettingReady ? Self.gettingReady : .hidden)
        if backgroundAI != nil, case let .shown(cards, rows) = zone {
            zone = .shown(cards: cards.filter { !$0.feature.usesBackgroundAI }, sourceRows: rows)
        }
        do {
            return AnyView(HomeContent(
                snapshot: try snapshot(
                    gettingReady: zone, brief: brief, watchman: watchman, workbenchHidden: workbenchHidden,
                    workbenchFailed: workbenchFailed, dayShot: dayShot, numbers: numbers),
                today: now, calendar: calendar,
                onLink: { _ in }, onHideGettingReady: {},
                switches: HomeSwitches(waiting: waitingView, day: dayView, numbers: numbersView),
                inbox: try inbox.state(), dismiss: dismiss, brief: try brief.state(),
                purges: purges, learn: learn,
                aiSpend: HomeAISpend(value: numbers == .zero ? "$0.00" : numbersView == .week ? "≥ $31.20" : "≥ $6.40",
                                     tooltip: LLMUsagePresentation.homeAISpendTooltip),
                backgroundAI: backgroundAI, modules: modules?.rows, moduleStore: modules?.store,
                showsWatchman: modules?.showsWatchman ?? true, recoveryCard: recoveryCard,
                unfoldsModules: modules?.isUnfolded ?? false))
        } catch {
            XCTFail("home shot fixture failed: \(error)")
            return AnyView(Text("fixture failed: \(String(describing: error))").foregroundStyle(.red))
        }
    }

    /// The "Not set up" card's values, with Getting ready as it stands beside it.
    struct ModulesShot {
        var zone = GettingReadyZone.hidden
        let rows: HomeModuleRows?
        let store: ModuleStateStore
        let showsWatchman: Bool
        var isUnfolded = false
    }

    /// Five features ready, five still preparing, one failed, and Jira to connect.
    private static let gettingReady: GettingReadyZone = {
        func card(_ feature: ReadinessFeature, _ title: String, _ readiness: Readiness) -> GettingReadyCard {
            GettingReadyCard(
                feature: feature, copy: FeatureCardCopy(title: title, whatItIs: "\(title) sentence."),
                readiness: readiness)
        }
        let cards = [
            card(.slackSync, "Slack sync", .scheduled(.nextCycle(minutes: 15))),
            card(.digests, "Digests", .preparing(detail: "Messages · 3/10 channels")),
            card(.streamDigests, "Stream digests", .scheduled(.inHours(5))),
            card(.tracks, "Tracks", .scheduled(.nextCycle(minutes: 15))),
            card(.peopleCards, "People cards", .scheduled(.nextCycle(minutes: 15))),
            card(.briefing, "Briefing", .ready),
            card(.dayPlan, "Day plan", .ready),
            card(.ideas, "Ideas", .ready),
            card(.inbox, "Inbox", .ready),
            card(.knowledgeIndex, "Knowledge search", .ready),
            card(.calendar, "Calendar", .error(message: "Calendar API returned 403: the token lacks the calendar.readonly scope"))
        ]
        return .shown(cards: cards, sourceRows: [GettingReadySourceRow(source: .jira, features: [.jira])])
    }()

    /// Watchman's block: last night's counts, a quiet night, off, or a failed read.
    enum WatchmanShot { case night, quiet, off, failed }

    /// Numbers' sample day, every count at zero, or the messages read failed
    /// (mockup `state-numbers-zero-and-failed.png`).
    enum NumbersShot { case sample, zero, messagesFailed }

    /// Day's sample week; the morning before today's brief (an all-day
    /// offsite, two meetings, one target due: `state-day-before-brief.png`);
    /// a day without meetings (`state-day-no-meetings.png`); a failed
    /// calendar read, which reads no events at all (`state-day-failed.png`).
    /// `.nothing`: a new install, no calendar and no target.
    enum DayShot { case week, beforeBrief, noMeetings, failed, nothing }

    private static func snapshot(
        gettingReady: GettingReadyZone,
        brief: HomeBrief,
        watchman: WatchmanShot,
        workbenchHidden: Bool = false,
        workbenchFailed: Bool = false,
        dayShot: DayShot = .week,
        numbers numbersShot: NumbersShot = .sample
    ) throws -> HomeSnapshot {
        let asks = try TestDatabase.create().write { db in
            let acme = try TestDatabase.insertWorkbench(db, name: "acme", folder: "/tmp/acme")
            XCTAssertEqual(acme, 1, "the sessions' workbench")
            let api = try TestDatabase.insertWorkbench(db, name: "acme-api", folder: "/tmp/acme-api")
            try TestDatabase.insertOwnerAsk(
                db, projectID: api, kind: "question", title: "Which date format for the export?",
                createdAt: AutomationDates.format(now.addingTimeInterval(-3 * 3600)))
            try TestDatabase.insertOwnerAsk(
                db, projectID: acme, kind: "review", title: "Review the export spec", docPath: "docs/export.md",
                createdAt: AutomationDates.format(now.addingTimeInterval(-9 * 24 * 3600)))
            return try OwnerAskQueries.openAsksAllWorkbenches(db)
        }
        var shownAsks = asks
        if workbenchHidden || workbenchFailed {
            shownAsks.rows = []
            shownAsks.unreadableIDs = []
        }
        // A failed asks read (mockup `state-workbench-failed.png`): the live
        // session ready to check still shows under the failure line.
        let sessions = workbenchHidden ? [] : workbenchFailed ? [session(3, "Rate limiter for the API", .readyToCheck)] : [
            session(1, "Fix the login redirect", .working),
            session(2, "Export invoices to CSV", .needsApproval),
            session(3, "Rate limiter for the API", .readyToCheck)
        ]
        var numbers = HomeNumbers()
        numbers.messagesToMe = 38
        numbers.messagesSent = 12
        numbers.meetings = 4
        numbers.meetingHours = 3.5
        numbers.workbenchCreated = 5
        numbers.workbenchDone = 3
        numbers.meetingsRecorded = 1
        var week = HomeNumbers()
        week.messagesToMe = 164
        week.messagesSent = 71
        week.meetings = 15
        week.meetingHours = 12
        week.workbenchCreated = 18
        week.workbenchDone = 11
        week.meetingsRecorded = 0
        switch numbersShot {
        case .sample: break
        case .zero:
            numbers = HomeNumbers()
            numbers.messagesToMe = 0
            numbers.messagesSent = 0
            numbers.meetings = 0
            numbers.meetingHours = 0
            numbers.workbenchCreated = 0
            numbers.workbenchDone = 0
            numbers.meetingsRecorded = 0
        case .messagesFailed:
            numbers.messagesToMe = nil
            numbers.messagesSent = nil
            numbers.failed = ["messagesToMe", "messagesSent"]
        }
        return HomeSnapshot(
            gettingReady: gettingReady, firstSync: nil,
            feed: feed(failed: brief == .readFailed ? [.calendar] : [], dayShot: dayShot),
            day: day(dayShot),
            workbenchSummary: HomeWorkbenchSummary.build(sessions: sessions, asks: shownAsks, now: now),
            coach: workbenchHidden || workbenchFailed ? nil : HomeCoachProposal(
                proposal: CoachProposalFixture.make(
                    id: 5, title: "Specs have no Non-goals section",
                    after: "Every spec has a Non-goals section: what the feature deliberately does not do."),
                targetWorkbench: 1),
            workbenchFailed: workbenchFailed,
            links: [
                HomeLinkRow(kind: .briefing, title: "Briefing", status: "ready 08:12", highlighted: false,
                            link: .briefing(id: 7)),
                HomeLinkRow(kind: .dayPlan, title: "Day plan", status: "2 of 6 done", highlighted: false,
                            link: .feature(.dayPlan)),
                HomeLinkRow(kind: .catchUp, title: "Catch-Up", status: "new recap", highlighted: true, link: .catchUp),
                HomeLinkRow(kind: .digests, title: "Digests", status: nil, highlighted: false, link: .feature(.digests))
            ],
            numbers: numbers,
            numbersWeek: week,
            watchman: watchman == .night
                ? WatchmanNightCounts(start: now.addingTimeInterval(-12 * 3600), decided: 4, unsure: 1, waiting: 0)
                : nil,
            watchmanOff: watchman == .off,
            watchmanFailed: watchman == .failed)
    }

    /// Day's sample week (the mockup's): today two overlapping meetings in
    /// the afternoon, tomorrow two, three on Thursday, an all-day offsite on
    /// Friday. `.beforeBrief` moves the offsite to today with two morning
    /// meetings; `.noMeetings` clears today, the next meeting on Wednesday;
    /// `.failed` has no event at all, as `HomeFeedQueries` reads none when
    /// the calendar part fails.
    static func day(_ shot: DayShot = .week) -> HomeDay {
        func event(
            _ id: String,
            _ title: String,
            day: Int,
            _ hour: Int,
            _ minute: Int = 0,
            minutes: Double = 30,
            allDay: Bool = false
        ) -> CalendarEvent {
            let midnight = calendar.startOfDay(for: now).addingTimeInterval(Double(day) * 86400)
            let start = allDay ? midnight : midnight.addingTimeInterval(Double(hour * 3600 + minute * 60))
            let iso = ISO8601DateFormatter()
            return CalendarEvent(row: Row([
                "id": id, "title": title, "start_time": iso.string(from: start),
                "end_time": iso.string(from: start.addingTimeInterval(allDay ? 86400 : minutes * 60)),
                "attendees": "[]", "is_all_day": allDay ? 1 : 0
            ]))
        }
        var data = HomeFeedData()
        data.events = [
            event("sync", "acme 2.0 release sync", day: 0, 10),
            event("one", "1:1 with Colleague A", day: 0, 13, 30),
            event("contractor", "Contractor call", day: 0, 16, minutes: 60),
            event("budget", "Budget review", day: 0, 16, 30, minutes: 60),
            event("design", "Design review", day: 1, 9, minutes: 60),
            event("oneC", "1:1 with Colleague C", day: 1, 11, 30),
            event("release", "Release sync", day: 2, 9),
            event("designThu", "Design review", day: 3, 10, minutes: 60),
            event("vendor", "Vendor call", day: 3, 10, 30),
            event("sprint", "Sprint planning", day: 3, 14, minutes: 60)
        ]
        data.allDayEvents = [event("offsite", "Company offsite", day: 4, 0, allDay: true)]
        data.nextMeetingEvent = data.events.first { $0.id == "contractor" }
        switch shot {
        case .week: break
        case .beforeBrief:
            data.events = [
                event("release", "Release sync", day: 0, 9, minutes: 60),
                event("oneB", "1:1 with Colleague B", day: 0, 10, 30)
            ] + data.events.filter { $0.startDate >= calendar.startOfDay(for: now).addingTimeInterval(86400) }
            data.allDayEvents = [event("offsite", "Company offsite", day: 0, 0, allDay: true)]
            data.nextMeetingEvent = data.events.first { $0.id == "oneB" }
        case .noMeetings:
            data.events = data.events.filter { $0.startDate >= calendar.startOfDay(for: now).addingTimeInterval(2 * 86400) }
            data.nextMeetingEvent = data.events.first
        case .failed, .nothing:
            data.events = []
            data.allDayEvents = []
            data.nextMeetingEvent = nil
        }
        return HomeDayBuilder.day(data, now: now, calendar: calendar)
    }

    /// The Day block alone on Week with Thursday expanded, at its content's height.
    static func dayWeekExpanded() -> AnyView {
        let day = Self.day()
        let thursday = day.week.days[3].date
        let ignore: (Date) -> Void = { _ in }
        return AnyView(HomeDayContent(
            day: day, feed: feed(failed: []), state: HomeBriefState(), view: .week, onView: { _ in },
            onLink: { _ in }, onOpenBrief: { _ in }, onRetry: { _ in }, calendar: calendar, expandedDay: thursday,
            onToggleDay: ignore)
            .frame(width: 400)
            .padding(Spacing.page))
    }

    private static func session(
        _ id: Int64, _ title: String, _ kind: SessionSwitcherPresentation.State.Kind
    ) -> SessionAgentStatus {
        SessionAgentStatus(
            sessionID: id, workbenchID: 1, workbenchName: "acme", title: title,
            state: SessionSwitcherPresentation.State(kind: kind, live: true), at: nil)
    }

    private static func feed(failed: Set<FeedSource>, dayShot: DayShot = .week) -> HomeFeed {
        func event(
            _ id: String,
            _ title: String,
            minutes: Double,
            length: Double = 30,
            chip: String = "Meeting",
            prep: Bool = false,
            isNext: Bool = false,
            ongoing: Bool = false
        ) -> FeedEvent {
            let start = now.addingTimeInterval(minutes * 60)
            return FeedEvent(id: .event(id), start: start, end: start.addingTimeInterval(length * 60), title: title,
                             chip: chip, prepReady: prep, isNext: isNext, isOngoing: ongoing,
                             link: .calendarEvent(id: id))
        }
        // A failed calendar read lists no event anywhere.
        let noEvents = dayShot == .failed || dayShot == .nothing
        return HomeFeed(
            ongoing: noEvents ? nil
                : event("standup", "acme daily standup", minutes: -10, length: 25, chip: "until 10:55", ongoing: true),
            laterToday: noEvents ? [] : [
                event("review", "Billing export review", minutes: 35, chip: "in 35 min", prep: true, isNext: true),
                event("design", "Design critique", minutes: 200, length: 60)
            ],
            due: dayShot == .nothing ? [] : dayShot == .beforeBrief ? [FeedDue(id: 4, title: "Q1 budget", overdue: false)] : [
                FeedDue(id: 4, title: "Q1 budget", overdue: false),
                FeedDue(id: 5, title: "Send the Q4 plan to Bob", overdue: true)
            ],
            dueTomorrow: [FeedDue(id: 6, title: "Release notes", overdue: false)],
            nextDay: noEvents ? nil : FeedDay(title: "Tomorrow", events: [
                event("sync", "acme weekly sync", minutes: 1340, length: 60),
                event("one", "1:1 with Bob", minutes: 1460)
            ]),
            failed: failed)
    }
}

/// The account purge notice (board #601): a revoked Slack workspace and a
/// removed Jira site on the lease.
extension HomeShotFixtures {
    static let purges: [AccountPurge] = [
        AccountPurge(id: 2, source: "slack", accountID: 1, accountLabel: "Acme",
                     dueAt: now.addingTimeInterval(60 * 3600)),
        AccountPurge(id: 1, source: "jira", accountID: 2, accountLabel: "acme.example.com", accountStatus: "removed",
                     accessOkAt: now.addingTimeInterval(-31 * 86400), reason: "lease",
                     dueAt: now.addingTimeInterval(70 * 3600))
    ]

    /// Settings → System → Privacy and the connection lines, in the grouped form they sit in.
    static func privacySettings() -> AnyView {
        AnyView(Form {
            PrivacySettingsContent(
                isOn: .constant(true), status: AccountPurgeStatus(enabled: true, enabledBy: "setting"), statusError: nil)
            Section("Slack Workspaces") {
                VStack(alignment: .leading, spacing: 3) {
                    Text("Acme")
                    AccountPurgeLine(text: AccountPurgeNoticePolicy.line(purges[0], zone: calendar.timeZone))
                }
                VStack(alignment: .leading, spacing: 3) {
                    Text("Acme Labs")
                    AccountPurgeLine(text: AccountPurgeNoticePolicy.purgedLine(nil), deleted: true)
                }
            }
        }
        .formStyle(.grouped))
    }
}

extension HomeShotFixtures {
    /// Settings → System → Privacy under a sample configuration profile.
    static func organizationPolicy() -> AnyView {
        let policy = ManagedPolicy.normalize([
            "AllowedSources": ["slack", "jira"],
            "MobileSync": "workbench_only",
            "AllowedQuickConnections": ["https://mcp.example.com/"],
            "AllowAutomationShell": false,
            "AllowedAIProviders": ["claude"],
            "PurgeRevokedData": true,
            "AllowAtlassianAPIToken": false,
            "AllowOwnGoogleProject": true,
            "AllowCloudWhenLocalUnavailable": false,
            "RetentionDays": 90
        ])
        return AnyView(Form {
            PrivacySettingsContent(
                isOn: .constant(true), status: AccountPurgeStatus(enabled: true, enabledBy: "policy"), statusError: nil)
            OrganizationPolicySection(policy: policy)
        }
        .formStyle(.grouped))
    }
}

extension HomeShotFixtures {
    /// The Connections tab on Jira, forbidden by a sample profile: the
    /// row's lock, the notice and the locked Add button.
    @MainActor static func connectionsBlocked() -> AnyView {
        let appState = AppState { ["AllowedSources": ["slack", "google"]] }
        appState.managedPolicy.refresh()
        appState.selectedConnection = .jira
        appState.sharedConfig = ConfigService(configPath: NSTemporaryDirectory() + "watchtower-shots-config.yaml")
        return AnyView(ConnectionsTabView().environment(appState))
    }

    /// The Connections overview (#899): a Slack workspace with an expired
    /// token (its banner), healthy Google and Jira, nothing else connected.
    @MainActor static func connectionsOverview() -> AnyView {
        func summary(_ service: ConnectionService, _ accounts: [ConnectionAccountState]) -> ConnectionSummary {
            ConnectionSummary(service: service, accounts: accounts, blocked: false)
        }
        let summaries = ConnectionService.services.map { service -> ConnectionSummary in
            switch service {
            case .slack:
                summary(.slack, [
                    ConnectionAccountState(name: "acme", isOK: false, status: "revoked", error: "token expired"),
                    ConnectionAccountState(name: "acme-labs", isOK: true, status: "ok", error: "")
                ])
            case .google:
                summary(.google, [ConnectionAccountState(name: "owner@example.com", isOK: true, status: "ok", error: "")])
            case .jira:
                summary(.jira, [ConnectionAccountState(name: "acme.atlassian.net", isOK: true, status: "ok", error: "")])
            case .quickConnections:
                summary(.quickConnections, [ConnectionAccountState(name: "notion", isOK: true, status: "ok", error: "")])
            default:
                summary(service, [])
            }
        }
        return AnyView(ConnectionsOverviewContent(summaries: summaries) { _ in })
    }
}

/// Home's Waiting for you states (Home switches mockup `weekday.png`,
/// `switched.png`, `state-all-clear-with-older.png`).
extension HomeShotFixtures {
    enum HomeInbox {
        /// Six New rows: five shown, "1 more new ›"; the first approval with
        /// its record, so it offers Approve; 120 older under Older.
        case mockup
        /// Nothing New; 120 older.
        case allClear
        /// Nothing waits at all (mockup `state-all-clear.png`).
        case empty
        case readFailed
        /// Twenty New rows: as many as Day's floor holds when Workbench hides (D15).
        case manyNew

        /// The mockup's six New rows, five older approvals listed (8 to 40
        /// days old) and 120 older in all.
        static func mockupFeed(new: Bool = true) throws -> Feed {
            var cards = new ? try InboxListFeeds.mockup().cards : []
            cards += try [8, 12, 21, 33, 40].enumerated().map { index, days in
                var card = try InboxListFeeds.olderApproval("a\(20 + index)", title: "Create target “Old plan \(index + 1)”")
                card.stamp = ISO8601DateFormatter().string(from: InboxListFeeds.now.addingTimeInterval(-Double(days) * 86400))
                return card
            }
            return withOlder(InboxListFeeds.counted(InboxListFeeds.feed(cards: cards)), total: 120)
        }

        /// `feed` with its Needs approval folder counting `total` older rows.
        private static func withOlder(_ feed: Feed, total: Int) -> Feed {
            var feed = feed
            feed.folders = feed.folders.map { folder in
                var folder = folder
                guard folder.kind == .approvals else { return folder }
                let extra = total - folder.waitingOlder
                folder.waiting += extra
                folder.count += extra
                folder.waitingOlder = total
                return folder
            }
            return feed
        }

        @MainActor
        func state() throws -> HomeWaitingState {
            switch self {
            case .manyNew:
                let cards = try (1...20).map { index in
                    var card = try InboxListFeeds.approval("a\(index)", title: "Create target “Follow-up \(index)”")
                    card.stamp = ISO8601DateFormatter().string(from: InboxListFeeds.now.addingTimeInterval(-Double(index) * 900))
                    return card
                }
                return HomeWaitingState(waiting: HomeWaitingModel(
                    feed: InboxListFeeds.counted(InboxListFeeds.feed(cards: cards)), records: [:], now: InboxListFeeds.now,
                    calendar: HomeShotFixtures.calendar))
            case .mockup:
                // a1's record: a plain proposal the row may approve (§6).
                // "Save “Weekly mail roundup”" is a `save_automation`, which
                // never offers Approve in a row (STRIP-03): Review, as the app
                // shows it (a deviation from §6, recorded for the owner).
                let records = try TestDatabase.create().write { db in
                    try TestDatabase.insertAgentAction(db, argsJSON: #"{"title":"Upgrade SDK to 4.2"}"#)
                    return try AgentActionQueries.fetch(db, ids: [1])
                }
                return HomeWaitingState(waiting: HomeWaitingModel(
                    feed: try Self.mockupFeed(), records: Dictionary(records.map { ($0.id, $0) }) { first, _ in first },
                    now: InboxListFeeds.now, calendar: HomeShotFixtures.calendar))
            case .allClear:
                return HomeWaitingState(waiting: HomeWaitingModel(
                    feed: try Self.mockupFeed(new: false), records: [:], now: InboxListFeeds.now, calendar: HomeShotFixtures.calendar))
            case .empty:
                return HomeWaitingState(waiting: HomeWaitingModel(
                    feed: InboxListFeeds.counted(InboxListFeeds.feed(cards: [])), records: [:], now: InboxListFeeds.now,
                    calendar: HomeShotFixtures.calendar))
            case .readFailed:
                return HomeWaitingState(readFailed: true)
            }
        }
    }
}

/// Home's Brief of the day states (mockup `final.html` §6).
extension HomeShotFixtures {
    enum HomeBrief: Equatable {
        /// Today's brief: three meetings (one a conflict), two urgent items.
        case today
        /// Before today's brief: the readiness line, then the calendar and the targets.
        case before
        /// Today's brief was made and the Inbox cleared after it.
        case madeAndGone
        /// Morning brief is off.
        case off
        /// The Inbox and the calendar reads failed.
        case readFailed

        @MainActor
        func state() throws -> HomeBriefState {
            switch self {
            case .today:
                let card = try InboxListFeeds.todaysBrief(
                    date: "2026-10-19", dayTitle: "3 meetings · 2 urgent",
                    meetings: [
                        ("acme 2.0 release sync", "2026-10-19T10:00:00Z", "2026-10-19T11:00:00Z"),
                        ("1:1 with colleague A", "2026-10-19T13:30:00Z", "2026-10-19T14:00:00Z"),
                        ("Contractor call", "2026-10-19T13:45:00Z", "2026-10-19T14:30:00Z")
                    ],
                    attention: [("acme 2.0 release review", "high"), ("Q1 budget", "high")])
                return HomeBriefState(brief: HomeBriefOfTheDay(
                    feed: InboxListFeeds.feed(cards: [card]), now: now, calendar: calendar))
            case .before:
                return HomeBriefState(readiness: HomeDayZoneView.readinessLine(.ready, briefingHour: 8))
            case .madeAndGone:
                return HomeBriefState(readiness: HomeDayZoneView.readinessLine(
                    .scheduled(.at(hour: 8, tomorrow: true)), briefingHour: 8, madeToday: true))
            case .off:
                return HomeBriefState(readiness: HomeDayZoneView.readinessLine(.off, briefingHour: 8))
            case .readFailed:
                return HomeBriefState(briefFailed: true, readiness: HomeDayZoneView.readinessLine(.ready, briefingHour: 8))
            }
        }
    }
}
