import GRDB
import SwiftUI
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerInterface
import WatchtowerTestSupport
@testable import ChatUI

/// The one Inbox (C1) since its filters went (inbox builder B): today's day
/// card in the root, and the root's legacy lists — a custom track and an
/// extracted one, ideas and a decision, a message — each opened through the
/// view model's own route (`open(folder:select:)`), over one fixed moment
/// (2026-10-21 12:00 UTC) handed to the view model's clock and the list, so
/// Today, Earlier and the day labels never move with the real date.
@MainActor
enum OneInboxShotFixtures {
    private static var manager: DatabaseManager?
    private static var path: String?

    static func cleanUp() {
        manager = nil
        if let path { TestDatabase.cleanup(path: path) }
        path = nil
        UserDefaults().removePersistentDomain(forName: defaultsSuite)
    }

    private static let defaultsSuite = "OneInboxShotFixtures"
    nonisolated static let now = AutomationDates.parse("2026-10-21T12:00:00Z") ?? Date()
    private static var today: String { HomeFeedBuilder.dayString(now, calendar: .current) }
    private static let owner = Owner(
        id: "1:U001", source: .slack, slackUserID: "1:U001", email: "", jiraAccountID: "", displayName: "Me"
    )

    /// What a shot opens, and which rows its database holds.
    struct Scene {
        /// What the route opens; nil = the root with nothing open.
        var route: (Seeded) -> InboxRoute.Entry? = { _ in nil }
        var withToday = true
        var showsStopped = false
        /// The Inbox was cleared (the fresh start).
        var fresh: FreshStart?
        var dayRow: InboxDayPlanRow?
        var ideasRow: InboxIdeasRow?
        var aux: InboxAuxPane?
        /// A built-in's failed move to Automations (C2) in the database.
        var builtinNotice = false
        /// The custom track's watch (C3).
        var watch: WatchScene = .legacy
        /// A decision proposed from a chat, with its chat mention, opened.
        var chatDecision = false
        /// The card the route opens is marked read by the opening: the
        /// case whose step lists it read once that write landed.
        var opens: Opens?
    }

    /// What has news since the clearing (every other track and idea not
    /// stopped is Older), and whether the Older fold is open.
    struct FreshStart {
        var tracks: Set<Int64> = []
        var ideas: Set<Int64> = []
        var showsOlder = false
    }

    /// A route that marks its card read.
    enum Opens { case day, message }

    /// The custom track before the custom-tracks move (C1's controls), bound
    /// to a watch recipe (as shipped, or changed in the chat), or unbound
    /// after the move.
    enum WatchScene { case legacy, bound, edited, unbound }

    private static func watchJSON(templateShaped: Bool) -> Data {
        Data(#"""
            {"watch":{"track_id":1,"instruction":"Tell me when finance decides on the acme refund",
             "template_shaped":\#(templateShaped)}}
            """#.utf8)
    }

    /// The ids the cases' seed writes.
    struct Seeded {
        let customTrack = 1
        let launchTrack = 2
        let stoppedTrack = 3
        let proposedIdea = 1
        let decision = 2
        let message = 2
        /// The decision a chat proposed (`desktop_shot_one_inbox_chat_decision`).
        let chatDecision = 4
    }

    // MARK: - Shots

    static func dayCard() async -> AnyView { await inbox(Scene(route: { _ in .card(.day(today)) }, opens: .day)) }
    static func dayCardRegenerate() async -> AnyView {
        await inbox(Scene(route: { _ in .card(.day(today)) }, dayRow: .regenerate, opens: .day))
    }
    static func dayCardEmpty() async -> AnyView {
        await inbox(Scene(route: { _ in .card(.day(today)) }, withToday: false))
    }
    static func trackCard() async -> AnyView { await inbox(Scene { .card(.track($0.customTrack)) }) }
    static func trackCard(_ watch: WatchScene) async -> AnyView {
        await inbox(Scene(route: { .card(.track($0.customTrack)) }, watch: watch))
    }
    static func tracksStopped() async -> AnyView {
        await inbox(Scene(route: { .card(.track($0.stoppedTrack)) }, showsStopped: true))
    }
    /// Right after the clearing: Stopped and Older, both closed.
    static func freshTracks() async -> AnyView {
        await inbox(Scene(route: { _ in .legacy(.tracks) }, fresh: FreshStart()))
    }
    /// Later one track has news; Older is open, its rows unmarked.
    static func freshTracksOpen() async -> AnyView {
        await inbox(Scene(route: { _ in .legacy(.tracks) }, fresh: FreshStart(tracks: [2], showsOlder: true)))
    }
    static func freshIdeas() async -> AnyView {
        await inbox(Scene(route: { _ in .legacy(.ideas) }, fresh: FreshStart(ideas: [1])))
    }
    static func ideaCard() async -> AnyView { await inbox(Scene { .card(.idea($0.proposedIdea)) }) }
    static func decisionCard() async -> AnyView { await inbox(Scene { .card(.idea($0.decision)) }) }
    static func chatDecisionCard() async -> AnyView { await inbox(Scene(chatDecision: true)) }
    static func ideasNew() async -> AnyView {
        await inbox(Scene(route: { .card(.idea($0.proposedIdea)) }, ideasRow: .newIdea))
    }
    static func messageCard() async -> AnyView { await inbox(Scene(route: { .card(.message($0.message)) }, opens: .message)) }
    static func cheatSheet() async -> AnyView { await inbox(Scene(aux: .reactionCommands)) }
    static func builtinNotice() async -> AnyView {
        await inbox(Scene(route: { _ in .card(.builtinNotice("morning-brief")) }, builtinNotice: true))
    }

    /// Today's day card alone at the reading pane's narrowest (420 pt).
    static func dayCardNarrow() -> AnyView {
        do {
            let manager = try freshDatabase()
            _ = try InboxShotFeed.seeded("desktop_shot_one_inbox_default", manager.dbPool)
            let card = try XCTUnwrap(manager.dbPool.read { db in
                try BriefingQueries.fetchDayCards(db, limit: 1).first
            })
            let plan = DayPlanViewModel(databasePool: manager.dbPool, cliRunner: FakeCLIRunner(), tower: manager.fakeTower)
            // In the reading pane's column, which scrolls and pads the card.
            return AnyView(InboxCardColumn { dayPane(card, manager: manager, plan: plan, row: nil) }
                .frame(width: 420)
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
                .environment(AppState())
                .detailBackground())
        } catch {
            return failure(error)
        }
    }

    /// Today's page on the day of the clearing: the brief went with it, the
    /// plan stayed (`withPlan`) or the day had none.
    static func freshDay(withPlan: Bool) -> AnyView {
        do {
            let manager = try freshDatabase()
            _ = try InboxShotFeed.seeded("desktop_shot_one_inbox_default", manager.dbPool)
            try manager.dbPool.write { db in
                try db.execute(sql: "UPDATE day_plans SET briefing_id = NULL")
                try db.execute(sql: "DELETE FROM briefings")
                if !withPlan { try db.execute(sql: "DELETE FROM day_plans") }
            }
            let seeded = try manager.dbPool.read { db in try BriefingQueries.fetchDayCards(db, limit: 1).first }
            let empty = InboxDayCard(date: today, briefing: nil, plan: nil, planDone: 0, planTotal: 0, stamp: now)
            let plan = DayPlanViewModel(databasePool: manager.dbPool, cliRunner: FakeCLIRunner(), tower: manager.fakeTower)
            var pane = dayPane(withPlan ? try XCTUnwrap(seeded) : empty, manager: manager, plan: plan, row: nil)
            pane.emptyState = EmptyStateContext(
                readiness: { $0 == .briefing ? .scheduled(.at(hour: 8, tomorrow: true)) : .ready }, briefingHour: 8)
            return AnyView(InboxCardColumn { pane }
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
                .environment(AppState())
                .detailBackground())
        } catch {
            return failure(error)
        }
    }

    /// The fresh start's screens (`docs/design/mockups/quiet-start-fresh-start`
    /// 1–4; 5 is `inbox-card-gone`, 7 `home-day-next-brief`).
    private static let freshStartShots: [DesignShot] = [
        DesignShot(name: "inbox-fresh-tracks", prepare: { await freshTracks() }, size: NSSize(width: 1180, height: 720)),
        DesignShot(name: "inbox-fresh-tracks-older-open", prepare: { await freshTracksOpen() },
                   size: NSSize(width: 1180, height: 720)),
        DesignShot(name: "inbox-fresh-ideas", prepare: { await freshIdeas() }, size: NSSize(width: 1180, height: 720)),
        DesignShot(name: "inbox-fresh-day-plan-only", size: NSSize(width: 640, height: 560)) { freshDay(withPlan: true) },
        DesignShot(name: "inbox-fresh-day-empty", size: NSSize(width: 640, height: 420)) { freshDay(withPlan: false) }
    ]

    /// The Morning brief card alone with the short brief of Go's shared case
    /// `name` (`short_brief_cases.json`), over the shot database's own day.
    static func shortBrief(_ name: String) -> AnyView {
        do {
            let manager = try freshDatabase()
            _ = try InboxShotFeed.seeded("desktop_shot_one_inbox_default", manager.dbPool)
            let card = try XCTUnwrap(manager.dbPool.read { db in
                try BriefingQueries.fetchDayCards(db, limit: 1).first
            })
            let short = try XCTUnwrap(ShortBriefCases.short(name))
            let plan = DayPlanViewModel(databasePool: manager.dbPool, cliRunner: FakeCLIRunner(), tower: manager.fakeTower)
            var pane = dayPane(card, manager: manager, plan: plan, row: nil)
            pane.short = short
            pane.restOpen = .constant(short.restOpen)
            pane.timeZone = .gmt
            return AnyView(InboxCardColumn { pane }
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
                .environment(AppState())
                .detailBackground())
        } catch {
            return failure(error)
        }
    }

    /// The short brief's states (mockup short-brief §1–§4), then a long line
    /// at the pane's narrowest.
    static let shortBriefShots: [DesignShot] = [
        ("lines", "screen 3: an answer, a ticket and the meeting"),
        ("nothing-urgent", "nothing waits, every account knows the owner"),
        ("nothing-due", "messages after Waiting for me's failed run, and an approval"),
        ("rest-open", "a high-priority item is left")
    ].map { state, name in
        DesignShot(name: "inbox-short-brief-\(state)", size: NSSize(width: 640, height: 420)) { shortBrief(name) }
    } + [
        DesignShot(name: "inbox-short-brief-narrow", size: NSSize(width: 420, height: 420)) {
            shortBrief("screen 3: an answer, a ticket and the meeting")
        }
    ]

    static let paneShots: [DesignShot] = shortBriefShots + freshStartShots

    // MARK: - The Inbox

    private static func inbox(_ scene: Scene) async -> AnyView {
        do {
            let manager = try freshDatabase()
            var tower = try InboxShotFeed.seeded(caseName(scene), manager.dbPool)
            if let fresh = scene.fresh {
                tower = FeedCaseTransport(serving: cleared(tower.fixture.expect, news: fresh), pool: manager.dbPool)
            }
            let seeded = Seeded()
            let defaults = UserDefaults(suiteName: defaultsSuite) ?? .standard
            defaults.removePersistentDomain(forName: defaultsSuite)
            let clock = now
            // Labeled: a trailing closure would bind to `automationsWake`.
            // swiftlint:disable trailing_closure
            let vm = ActionStripViewModel(dbPool: manager.dbPool, cliRunner: FakeCLIRunner(),
                                          defaults: defaults, clock: { clock })
            // swiftlint:enable trailing_closure
            vm.showsStopped = scene.showsStopped
            await InboxShotFeed.listed(vm, tower) {
                await vm.open(folder: nil, select: scene.chatDecision ? .card(.idea(seeded.chatDecision)) : scene.route(seeded))
            }
            // After the route: opening another list closes the fold.
            vm.showsOlder = scene.fresh?.showsOlder == true
            let plan = DayPlanViewModel(databasePool: manager.dbPool, cliRunner: FakeCLIRunner(), tower: manager.fakeTower)
            let ideas = IdeasViewModel(dbManager: manager, cliRunner: FakeCLIRunner())
            let appState = AppState()
            appState.databaseManager = manager
            appState.embeddedChats.dbPool = manager.dbPool
            appState.trackActionRunnerOverride = FakeCLIRunner(stdout: watchJSON(templateShaped: scene.watch != .edited))
            return AnyView(ActionStripActionsView(
                vm: vm, cheatSheetRows: cheatSheetRows, feature: .on(lastCheck: nil),
                isEnabling: false, featureError: nil, onEnable: {}, onOpenSettings: {}, onOpen: { _ in },
                dayPane: { card in
                    var pane = dayPane(card, manager: manager, plan: plan, row: scene.dayRow)
                    pane.short = vm.shortBrief(of: card.date)
                    pane.restOpen = .constant(vm.isBriefRestOpen(card.date))
                    return pane
                },
                ideas: ideas,
                ideaPane: { idea in
                    var pane = InboxIdeaPane(idea: idea, ideas: ideas, allIdeas: vm.feed.ideas)
                    pane.now = clock // a fixed moment: the ages never move with the real date
                    return pane
                },
                onRetryBuiltin: { _ in },
                tracks: TracksViewModel(dbManager: manager, tower: manager.fakeTower),
                trackControls: RecordingCustomTrackControls(),
                now: now,
                aux: scene.aux,
                ideasRow: scene.ideasRow
            )
            .environment(appState)
            .environment(\.markdownNavScreens, ["home"])
            .environment(\.inboxCardNavScreens, ["home"])
            .detailBackground())
        } catch {
            return failure(error)
        }
    }

    /// `feed` as Go sends it after a clearing: every track and idea without
    /// news is `older`, unmarked, dated before the clearing and after the
    /// rest, and its card counts the others only.
    private static func cleared(_ feed: Feed, news: FreshStart) -> Feed {
        var feed = feed
        feed.cards = feed.cards.map { card in
            guard var legacy = card.legacy, legacy.kind == .tracks || legacy.kind == .ideas else { return card }
            let kept = legacy.kind == .tracks ? news.tracks : news.ideas
            legacy.items = legacy.items.map { item in
                guard !item.stopped, !kept.contains(item.id) else { return item }
                var old = item
                old.older = true
                old.unread = false
                old.stamp = String(format: "2026-10-%02dT09:00:00Z", 13 - Int(item.id))
                return old
            }
            legacy.items = legacy.items.filter { !$0.older } + legacy.items.filter(\.older)
            let count = legacy.items.filter { $0.unread && !$0.stopped }.count
            var card = card
            card.legacy = legacy
            card.unread = count > 0
            card.preview = count == 0 ? "" : legacy.kind == .tracks ? "\(count) unread" : "\(count) to judge"
            if count == 0 { card.group = .earlier }
            return card
        }
        return feed
    }

    /// The Go desktop case holding `scene`'s database: the owner, today's
    /// and yesterday's day cards (today's only `withToday`), three tracks,
    /// three ideas, two messages and an automation card; the custom track
    /// bound to a watch recipe or moved, a built-in's failed move, a decision
    /// a chat proposed, as the scene asks. Every time is set, never the real clock.
    private static func caseName(_ scene: Scene) -> String {
        "desktop_shot_one_inbox_" + {
            if scene.chatDecision { return "chat_decision" }
            if scene.opens == .day { return "day_opened" }
            if scene.opens == .message { return "message_opened" }
            if scene.builtinNotice { return "builtin_notice" }
            if scene.watch == .unbound { return "watch_unbound" }
            if scene.watch != .legacy { return "watch_bound" }
            return scene.withToday ? "default" : "no_today"
        }()
    }

    private static func dayPane(
        _ card: InboxDayCard, manager: DatabaseManager, plan: DayPlanViewModel, row: InboxDayPlanRow?
    ) -> InboxDayPane {
        var pane = InboxDayPane(card: card, today: today, plan: plan, owner: owner,
                                onCommand: { _ in }, onOpenSource: { _ in })
        pane.briefing = BriefingViewModel(dbManager: manager, cliRunner: FakeCLIRunner())
        pane.emptyState = EmptyStateContext(readiness: { _ in .ready }, briefingHour: 8)
        pane.initialRow = row
        return pane
    }

    private static var cheatSheetRows: [ReactionCheatSheet.Row] {
        let mappings = [("white_check_mark", "create_target"), ("eyes", "create_track"), ("bulb", "create_idea"),
                        ("alarm_clock", "remind_me")]
            .map { ReactionCommandMapping(row: ["emoji": $0.0, "tool": $0.1, "enabled": true]) }
        return ReactionCheatSheet.rows(mappings: mappings, trustByTool: ["remind_me": "execute"])
    }

    // MARK: - The database

    private static func freshDatabase() throws -> DatabaseManager {
        cleanUp()
        let (created, createdPath) = try TestDatabase.createDatabaseManager()
        manager = created
        path = createdPath
        return created
    }

    private static func failure(_ error: Error) -> AnyView {
        XCTFail("one inbox shot fixture failed: \(error)")
        return AnyView(Text("fixture failed: \(String(describing: error))").foregroundStyle(.red))
    }
}
