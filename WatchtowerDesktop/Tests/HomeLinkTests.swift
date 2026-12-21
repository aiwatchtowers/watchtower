import AppKit
import SwiftUI
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore
import WatchtowerTestSupport

/// Every Home click lands on its tab or item through the existing navigation
/// helpers (`AppState.openHomeLink`), and the Calendar tab consumes the one
/// new deep link — a calendar event — exactly once.
@MainActor
final class HomeLinkTests: XCTestCase {
    private struct Landing: Equatable {
        var destination: SidebarDestination
        var targetID: Int?
        var workbenchRoute: WorkbenchRoute?
        var calendarEventID: String?
    }

    private func landing(_ appState: AppState) -> Landing {
        Landing(
            destination: appState.selectedDestination,
            targetID: appState.pendingTargetID,
            workbenchRoute: appState.pendingWorkbenchRoute,
            calendarEventID: appState.pendingCalendarEventID
        )
    }

    func testEveryLinkLandsOnItsTab() {
        let route = WorkbenchRoute(projectID: 3, pane: .board)
        let cases: [(HomeLink, Landing)] = [
            (.inbox, Landing(destination: .inbox)),
            (.automationRun(automationID: 1, runID: 2), Landing(destination: .automations)),
            (.calendarEvent(id: "evt-acme"), Landing(destination: .calendar, calendarEventID: "evt-acme")),
            // The brief's and the four Inbox features' cards (InboxRouteTests).
            (.briefing(id: 7), Landing(destination: .inbox)),
            (.targets, Landing(destination: .targets)),
            (.target(id: 11), Landing(destination: .targets, targetID: 11)),
            (.workbench(route), Landing(destination: .workbench, workbenchRoute: route)),
            (.workbenches, Landing(destination: .workbench)),
            (.catchUp, Landing(destination: .catchUp)),
            (.feature(.tracks), Landing(destination: .inbox)),
            (.feature(.dayPlan), Landing(destination: .inbox)),
            (.feature(.jira), Landing(destination: .connections)),
            (.turnOn(featureID: "slack-digests"), Landing(destination: .home))
        ]
        for (link, expected) in cases {
            let appState = AppState.isolated()
            appState.selectedDestination = .home
            appState.openHomeLink(link)
            XCTAssertEqual(landing(appState), expected, "\(link)")
        }
    }

    /// An automation note opens its Inbox card (with its buttons); before
    /// the Inbox exists it falls back to the run.
    func testInboxOutputOpensItsCardOrTheRun() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        // Digest's run 1 wrote output 1.
        let tower = try FeedCaseTransport.seeded("desktop_one_output_of_digest", pool: pool)
        let (output, automation, run): (Int64, Int64, Int64) = (1, 1, 1)
        let appState = AppState.isolated()
        appState.initActionStrip(dbPool: pool)
        await appState.actionStripViewModel?.follow(tower)
        appState.openHomeLink(.inboxOutput(id: output, automationID: automation, runID: run))
        XCTAssertEqual(appState.selectedDestination, .inbox)
        for _ in 0..<2000 where appState.actionStripViewModel?.selection == nil { await Task.yield() }
        XCTAssertEqual(appState.actionStripViewModel?.selection, .output(output))

        let early = AppState.isolated()
        early.selectedDestination = .home
        early.openHomeLink(.inboxOutput(id: output, automationID: automation, runID: run))
        XCTAssertEqual(early.selectedDestination, .automations)
    }

    func testAskLinkCarriesTheRoute() {
        let appState = AppState.isolated()
        let route = WorkbenchRoute.forAsk(projectID: 2, sessionID: nil, askID: 9)
        appState.openHomeLink(.workbench(route))
        XCTAssertEqual(appState.pendingWorkbenchRoute, route)
        XCTAssertEqual(appState.pendingWorkbenchRoute?.pane, .board, "no live session → the board")
        XCTAssertEqual(appState.selectedDestination, .workbench)
    }

    /// #575: a card's Turn on goes through the empty states' Turn on
    /// (`features enable` + one restart), not a tab.
    func testTurnOnRunsTheEmptyStateTurnOn() async {
        let row = """
            {"id":"slack-digests","title":"Slack Digests","description":"d","tagline":"t","benefits":[],"icon":"i",\
            "state":"disabled","core":false,"parent":"","config_key":"digest.enabled",\
            "cost":"heavy","feeds_into":[],"sub_toggles":[]}
            """
        let runner = FakeCLIRunner(stdout: Data("{\"features\":[\(row)]}".utf8))
        let appState = AppState.isolated(featuresRunner: runner)
        appState.selectedDestination = .home
        appState.openHomeLink(.turnOn(featureID: "slack-digests"))
        for _ in 0..<2000 where !runner.invocations.contains(["features", "enable", "slack-digests"]) {
            await Task.yield()
        }
        XCTAssertTrue(runner.invocations.contains(["features", "enable", "slack-digests"]))
        XCTAssertEqual(appState.selectedDestination, .home)
    }

    /// An app on Home with workbenches acme-web (the latest session) and
    /// acme-api; `seed` false leaves the database empty.
    private func appOnHome(seed: Bool = true) async throws -> (app: AppState, web: Int64, api: Int64) {
        let (pool, path) = try TestDatabase.createPool()
        addTeardownBlock { TestDatabase.cleanup(path: path) }
        var ids: (web: Int64, api: Int64) = (0, 0)
        if seed {
            ids = try await pool.write { db in
                let api = try TestDatabase.insertWorkbench(db, name: "acme-api", folder: "/tmp/acme-api")
                let web = try TestDatabase.insertWorkbench(db, name: "acme-web", folder: "/tmp/acme-web")
                for (id, active) in [(api, "2026-12-01T10:00:00Z"), (web, "2026-12-09T10:00:00Z")] {
                    try db.execute(
                        sql: """
                            INSERT INTO terminal_sessions (project_id, kind, title, folder_path, last_active_at)
                            VALUES (?, 'shell', 'Invoice PDF', '/tmp/acme', ?)
                            """,
                        arguments: [id, active])
                }
                return (web, api)
            }
        }
        let appState = AppState.isolated()
        appState.initWorkbenches(
            dbPool: pool, cliRunner: FakeCLIRunner(), notifier: RecordingWorkbenchNotifier(),
            sessionNotifier: RecordingSessionNotifier())
        addTeardownBlock { @MainActor in
            appState.workbenchesViewModel?.stop()
            appState.workbenchNotificationCenter?.stop()
        }
        appState.selectedDestination = .home
        return (appState, ids.web, ids.api)
    }

    /// Watchman's Turn On takes the `.watchman` route (Board with Project setup) of the workbench used last:
    /// the one opened in this run, else the one with the latest session.
    func testTurnOnOpensTheMostRecentWorkbenchsWatchman() async throws {
        let (appState, web, api) = try await appOnHome()
        await appState.turnOnWatchman()
        XCTAssertEqual(landing(appState), Landing(
            destination: .workbench, workbenchRoute: WorkbenchRoute(projectID: web, pane: .watchman)))

        appState.workbenchesViewModel?.selectedWorkbenchID = api
        appState.selectedDestination = .home
        appState.openHomeLink(.watchmanTurnOn)
        for _ in 0..<2000 where appState.selectedDestination == .home { await Task.yield() }
        XCTAssertEqual(landing(appState), Landing(
            destination: .workbench, workbenchRoute: WorkbenchRoute(projectID: api, pane: .watchman)))
    }

    func testTurnOnWithoutWorkbenchOpensWorkbenches() async throws {
        let (appState, _, _) = try await appOnHome(seed: false)
        await appState.turnOnWatchman()
        XCTAssertEqual(landing(appState), Landing(destination: .workbench))

        let early = AppState.isolated()
        early.selectedDestination = .home
        await early.turnOnWatchman()
        XCTAssertEqual(landing(early), Landing(destination: .workbench), "before the Workbench tab exists")
    }

    /// Connect opens the Connections tab on the source; a source naming
    /// several opens the overview. Settings stays shut.
    func testConnectOpensConnections() {
        let cases: [(ReadinessSource, ConnectionService?)] = [
            (.calendar, .calendar), (.slack, .slack), (.linear, .linear), (.jira, .jira), (.jiraOrMail, nil), (.anySource, nil)
        ]
        for (source, service) in cases {
            let appState = AppState.isolated()
            appState.selectedDestination = .home
            appState.selectedConnection = .quickConnections
            var opened = 0
            appState.openSettingsWindow = { opened += 1 }
            appState.openHomeLink(.connect(source))
            XCTAssertEqual(appState.selectedDestination, .connections, "\(source)")
            XCTAssertEqual(appState.selectedConnection, service, "\(source)")
            XCTAssertEqual(opened, 0, "\(source)")
        }
    }

    /// Jira connected with no board picked (#572), and the Jira card's Open:
    /// Connections → Jira, where the board switches are.
    func testJiraOpensConnectionsOnJira() {
        for link in [HomeLink.connect(.jiraBoards), .feature(.jira)] {
            let appState = AppState.isolated()
            appState.selectedDestination = .home
            appState.openHomeLink(link)
            XCTAssertEqual(appState.selectedDestination, .connections, "\(link)")
            XCTAssertEqual(appState.selectedConnection, .jira, "\(link)")
        }
    }

    /// Linear's card opens Connections → Linear.
    func testLinearOpensConnectionsOnLinear() {
        let appState = AppState.isolated()
        appState.selectedDestination = .home
        appState.openHomeLink(.feature(.linear))
        XCTAssertEqual(appState.selectedDestination, .connections)
        XCTAssertEqual(appState.selectedConnection, .linear)
    }

    /// Each feature opens a tab — or an Inbox entry — whose empty state is
    /// about that feature (or its sibling: stream digests on Digests,
    /// the day plan on the day card, which speaks for the brief); Knowledge
    /// search opens AI Chat, which keeps its own empty state, and Jira and
    /// Linear their Connections page, which has none.
    func testEveryFeatureHasADestination() throws {
        let siblings: [ReadinessFeature: ReadinessFeature] = [.streamDigests: .digests, .dayPlan: .briefing]
        for feature in ReadinessFeature.allCases {
            let key: String
            if let route = InboxRoute.forFeature(feature, today: "2026-10-22") {
                // The day card speaks for the brief; a legacy entry for its list.
                key = if case let .legacy(list)? = route.entry { list.emptyCopyKey } else { "briefings" }
            } else {
                key = try XCTUnwrap(AppState.homeDestination(for: feature), "\(feature)").rawValue
            }
            guard let copy = EmptyStateCopyTable.copy(for: key, briefingHour: 8),
                  let copyFeature = copy.feature else {
                // The three whose screen has no feature empty state.
                let exempt: [ReadinessFeature: SidebarDestination] = [
                    .knowledgeIndex: .chat, .jira: .connections, .linear: .connections
                ]
                XCTAssertEqual(exempt[feature]?.rawValue, key, "\(feature) → \(key) has no empty state")
                continue
            }
            XCTAssertEqual(copyFeature, siblings[feature] ?? feature, "\(feature) → \(key)")
        }
    }

    func testCalendarPendingEventIsConsumedOnce() async throws {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        defer { TestDatabase.cleanup(path: path) }
        let start = Date().addingTimeInterval(3600)
        let iso = ISO8601DateFormatter()
        let title = "Acme roadmap sync"
        try await manager.dbPool.write { db in
            try TestDatabase.insertCalendarAccount(db)
            try TestDatabase.insertCalendarEvent(
                db, id: "evt-acme", title: title,
                startTime: iso.string(from: start), endTime: iso.string(from: start.addingTimeInterval(1800)))
        }
        let appState = AppState.isolated()
        appState.databaseManager = manager
        appState.initCalendar(dbPool: manager.dbPool)
        defer { appState.calendarViewModel?.stopObserving() }
        appState.initCalendarAccounts(dbPool: manager.dbPool)
        await appState.calendarAccountsViewModel?.refreshAsync()

        let probe = ViewRenderProbe(size: NSSize(width: 1000, height: 600))
        let aqua = try XCTUnwrap(NSAppearance(named: .aqua))
        let listOnly = try probe.render(CalendarEventsView().environment(appState), aqua)

        appState.navigateToCalendarEvent("evt-acme")
        let linked = try probe.render(CalendarEventsView().environment(appState), aqua)

        XCTAssertNil(appState.pendingCalendarEventID, "consumed by the Calendar tab")
        // The selected meeting opens its detail pane on the right, where the
        // list alone paints only its own rows.
        var changed = 0
        for x in stride(from: 700, to: 1000, by: 10) {
            for y in stride(from: 0, to: 600, by: 10)
            where try probe.pixel(listOnly, x: x, y: y) != probe.pixel(linked, x: x, y: y) {
                changed += 1
            }
        }
        XCTAssertGreaterThan(changed, 20, "the detail pane is open")
    }
}
