import Foundation
import UserNotifications
import XCTest
@testable import WatchtowerDesktop
@testable import WatchtowerCore
import WatchtowerTestSupport

/// `NotificationDelegate.route` — the notification-response dispatch table, and the
/// `forwarded` gate that downgrades a response handed over by a deferring duplicate to
/// navigation only. `route` and `routeForwarded` are static `@MainActor` functions over
/// a plain `AppState`, so they are exercised directly.
///
/// Two links in the chain stay untestable here and are covered by inspection instead:
/// `WatchtowerApp.init`'s `forwardMode` wiring (constructing the app is a single-instance
/// decision with process-wide side effects) and the `didReceive` delegate branch
/// (`UNNotificationResponse` has no public initializer, so no test can synthesize one).
@MainActor
final class NotificationRouteTests: XCTestCase {

    // MARK: - Forwarded responses are navigation-only

    /// The load-bearing one: the forwarding bus is unauthenticated, so a "Join + Record"
    /// arriving over it must not arm a recording or open the conference link. It lands
    /// the user on the Calendar tab and nothing else.
    func testForwardedMeetingReminderNavigatesWithoutOpeningTheLink() async {
        let appState = AppState.isolated()
        var opened: [URL] = []

        await NotificationDelegate.route(
            actionID: NotificationService.joinRecordActionID,
            userInfo: [
                "type": "meeting_reminder",
                "conferenceUrl": "https://meet.google.com/abc-defg-hij",
                "eventId": "evt-1"
            ],
            appState: appState,
            forwarded: true
        ) { opened.append($0); return true }

        XCTAssertEqual(appState.selectedDestination, .calendar)
        XCTAssertTrue(opened.isEmpty, "a forwarded action-button response must never open a URL")
    }

    /// The negative control for the test above: the same input on the self-received path
    /// DOES reach `handleMeetingReminderAction` (and its conferenceUrl fallback), so the
    /// forwarded assertion is proving the gate, not an inert code path.
    func testSelfReceivedMeetingReminderStillReachesTheJoinHandler() async {
        var opened: [URL] = []

        await NotificationDelegate.route(
            actionID: NotificationService.joinRecordActionID,
            userInfo: [
                "type": "meeting_reminder",
                "conferenceUrl": "https://meet.google.com/abc-defg-hij"
            ],
            appState: nil,
            forwarded: false
        ) { opened.append($0); return true }

        XCTAssertEqual(opened, [URL(string: "https://meet.google.com/abc-defg-hij")])
    }

    /// A forwarded "Stop recording" click stops nothing: it takes the navigation branch
    /// instead of `stopAndProcess`. The recorder is untouched — this fresh center never
    /// started a capture, so `isCapturing` is a floor check that the forwarded path did
    /// not somehow arm one, not proof that an in-flight capture would survive (driving a
    /// real capture needs audio hardware and stays out of `swift test`).
    func testForwardedStopRecordingOnlyNavigates() async {
        let appState = AppState.isolated()

        await NotificationDelegate.route(
            actionID: NotificationService.stopRecordingActionID,
            userInfo: ["type": "meeting_stop_recording"],
            appState: appState,
            forwarded: true
        )

        XCTAssertEqual(appState.selectedDestination, .calendar)
        XCTAssertFalse(appState.meetingRecorderCenter.isCapturing)
    }

    /// The self-received counterpart: a plain tap on a stop-recording push navigates
    /// too, because it is not the Stop action id. The `forwarded` flag is not what
    /// makes this branch navigate — a non-action tap does the same thing either way,
    /// which is why the forwarded assertion above is about the action id, not the tap.
    func testSelfReceivedStopRecordingPlainTapNavigates() async {
        let appState = AppState.isolated()

        await NotificationDelegate.route(
            actionID: UNNotificationDefaultActionIdentifier,
            userInfo: ["type": "meeting_stop_recording"],
            appState: appState,
            forwarded: false
        )

        XCTAssertEqual(appState.selectedDestination, .calendar)
    }

    /// The survivor-side entry point applies the navigation-only policy itself: callers
    /// hand it a decoded response, not a `forwarded` flag they could forget to pass.
    /// Driven end to end over the wire codec, so a "Join + Record" push arrives stripped
    /// of its `conferenceUrl` and routes to the Calendar tab, arming nothing — `route`'s
    /// live `openURL` default is left in place here precisely because a regression would
    /// have to find a URL first, and the allowlist never ships one.
    func testRouteForwardedAppliesTheNavigationOnlyPolicy() async {
        let appState = AppState.isolated()
        let json = NotificationForwarding.encode(
            actionID: NotificationService.joinRecordActionID,
            userInfo: [
                "type": "meeting_reminder",
                "eventId": "evt-1",
                "conferenceUrl": "https://meet.google.com/abc-defg-hij"
            ]
        )
        guard let json, let response = NotificationForwarding.decode(json) else {
            return XCTFail("the response did not survive the wire codec")
        }

        await NotificationDelegate.routeForwarded(response, appState: appState)

        XCTAssertEqual(appState.selectedDestination, .calendar)
        XCTAssertFalse(appState.meetingRecorderCenter.isCapturing)
        XCTAssertNil(response.userInfo["conferenceUrl"], "the allowlist drops it before the wire")
    }

    /// A nil `appState` is the launch-race case on the forwarded path too: it must
    /// no-op rather than trap.
    func testRouteForwardedWithNilAppStateNeverCrashes() async {
        await NotificationDelegate.routeForwarded(
            ForwardedNotificationResponse(
                actionID: NotificationService.stopRecordingActionID,
                payload: ["type": "meeting_stop_recording"]
            ),
            appState: nil
        )
    }

    /// Tripwire over every push `type` the app emits, plus `task_overdue` (routed but
    /// no longer emitted by `NotificationService`). Each type is driven forwarded with
    /// every action id that arms something, and the `openURL` seam must stay untouched
    /// throughout. A future action-bearing push type that forgets the `forwarded` gate
    /// fails here rather than shipping a bus-triggerable action.
    ///
    /// Keep the list in sync with `NotificationService`'s `content.userInfo` sites.
    func testNoPushTypeArmsAnActionWhenForwarded() async {
        let pushTypes = [
            "decision", "track", "track_update", "task_overdue", "target_extract",
            "daily_summary", "voice_label", "meeting_reminder", "meeting_stop_recording",
            "test", "briefing", "board_config_changed", "meeting_transcript", "project", "update", "agent_action", "plan_usage",
            "automation_run", "automation_push", "account_purge", "mac_load", "local_sent"
        ]
        let actionIDs = [
            UNNotificationDefaultActionIdentifier,
            NotificationService.joinActionID,
            NotificationService.joinRecordActionID,
            NotificationService.stopRecordingActionID
        ]

        for type in pushTypes {
            for actionID in actionIDs {
                let appState = AppState.isolated()
                var opened: [URL] = []

                await NotificationDelegate.route(
                    actionID: actionID,
                    userInfo: [
                        "type": type,
                        "eventId": "evt-1",
                        "conferenceUrl": "https://meet.google.com/abc-defg-hij"
                    ],
                    appState: appState,
                    forwarded: true
                ) { opened.append($0); return true }

                XCTAssertTrue(opened.isEmpty, "\(type) / \(actionID) opened a URL on the forwarded path")
                XCTAssertFalse(
                    appState.meetingRecorderCenter.isCapturing,
                    "\(type) / \(actionID) armed a capture on the forwarded path"
                )
                if type == "meeting_stop_recording" || type == "meeting_reminder" {
                    XCTAssertEqual(appState.selectedDestination, .calendar, "\(type) / \(actionID)")
                }
            }
        }
    }

    // MARK: - Dispatch table

    /// An update push opens the Software Update window (where the update
    /// downloads and installs), self-received or forwarded alike: it is pure
    /// navigation, and Settings stays shut.
    func testUpdatePushOpensTheUpdateWindow() async {
        for forwarded in [false, true] {
            let appState = AppState.isolated()
            appState.settingsTab = .connections
            var presented = 0
            var settingsOpened = 0
            appState.updateService.presentUpdateWindow = { presented += 1; return true }
            appState.openSettingsWindow = { settingsOpened += 1 }
            await NotificationDelegate.route(
                actionID: UNNotificationDefaultActionIdentifier,
                userInfo: ["type": "update"],
                appState: appState,
                forwarded: forwarded
            )
            XCTAssertEqual(presented, 1, "forwarded: \(forwarded)")
            XCTAssertEqual(settingsOpened, 0, "forwarded: \(forwarded)")
            XCTAssertEqual(appState.settingsTab, .connections, "forwarded: \(forwarded)")
        }
    }

    /// An account purge notice (board #601) opens the Connections tab on
    /// the account's source, self-received or forwarded alike.
    func testAccountPurgePushOpensTheConnection() async {
        for forwarded in [false, true] {
            let appState = AppState.isolated()
            appState.selectedDestination = .home
            var opened = 0
            appState.openSettingsWindow = { opened += 1 }
            await NotificationDelegate.route(
                actionID: UNNotificationDefaultActionIdentifier,
                userInfo: ["type": "account_purge", "source": "jira"],
                appState: appState,
                forwarded: forwarded
            )
            XCTAssertEqual(appState.selectedDestination, .connections, "forwarded: \(forwarded)")
            XCTAssertEqual(appState.selectedConnection, .jira, "forwarded: \(forwarded)")
            XCTAssertEqual(opened, 0, "the Settings window stays shut, forwarded: \(forwarded)")
        }
    }

    /// The notice's target surfaces a main window: one opens when none is
    /// visible (only Settings or the tray), and the app is activated.
    func testAccountPurgeOpensAMainWindow() {
        let appState = AppState.isolated()
        var opened = 0
        var activated = 0
        appState.openMainWindow = { opened += 1 }
        appState.openAccountConnection(source: "slack", windows: []) { activated += 1 }
        XCTAssertEqual(opened, 1)
        XCTAssertEqual(activated, 1)
        XCTAssertEqual(appState.selectedDestination, .connections)
        XCTAssertEqual(appState.selectedConnection, .slack)
    }

    /// A decision push carries an idea id (decisions are ledger-sourced, not tied to a
    /// single digest — see DigestWatcher) and opens the Decisions segment on that entry;
    /// without one it can only land on the Digests tab.
    func testDecisionRoutesToLedgerEntry() async {
        let withID = AppState.isolated()
        await NotificationDelegate.route(
            actionID: UNNotificationDefaultActionIdentifier,
            userInfo: ["type": "decision", "ideaId": 4242],
            appState: withID,
            forwarded: true
        )
        XCTAssertEqual(withID.selectedDestination, .digests)
        XCTAssertEqual(withID.pendingDecisionID, 4242)
        XCTAssertNil(withID.pendingDigestID)

        let withoutID = AppState.isolated()
        await NotificationDelegate.route(
            actionID: UNNotificationDefaultActionIdentifier,
            userInfo: ["type": "decision"],
            appState: withoutID,
            forwarded: true
        )
        XCTAssertEqual(withoutID.selectedDestination, .digests)
        XCTAssertNil(withoutID.pendingDecisionID)
    }

    /// A click on the notice about ticked data opens Settings on System, where
    /// its AI part is, self-received or forwarded alike.
    func testLocalSentPushOpensSystemSettings() async {
        let center = RecordingNotificationCenter()
        NotificationService(routes: TestNotificationRoutes().store, center: center)
            .sendLocalSentNotice(sources: [.slack], reason: "server_down")
        for forwarded in [false, true] {
            let appState = AppState.isolated()
            appState.settingsTab = .connections
            var opened = 0
            appState.openSettingsWindow = { opened += 1 }
            await NotificationDelegate.route(
                actionID: UNNotificationDefaultActionIdentifier,
                userInfo: center.requests.first?.content.userInfo ?? [:],
                appState: appState,
                forwarded: forwarded
            )
            XCTAssertEqual(appState.settingsTab, .system, "forwarded: \(forwarded)")
            XCTAssertEqual(opened, 1, "forwarded: \(forwarded)")
        }
    }

    /// The navigation-only types, forwarded and self-received alike: same table, same
    /// destination — the gate touches only the action-bearing branches.
    func testNavigationTypesRouteToTheirTab() async {
        let cases: [(type: String, destination: SidebarDestination)] = [
            ("track", .inbox),
            ("track_update", .inbox),
            ("briefing", .inbox),
            ("task_overdue", .targets),
            ("target_extract", .targets),
            ("daily_summary", .digests),
            ("agent_action", .inbox),
            ("plan_usage", .usage)
        ]
        let defaults = UserDefaults.standard
        let savedTab = defaults.object(forKey: UsageView.selectedTabKey)
        defer {
            if let savedTab { defaults.set(savedTab, forKey: UsageView.selectedTabKey) } else {
                defaults.removeObject(forKey: UsageView.selectedTabKey)
            }
        }

        for forwarded in [true, false] {
            for (type, destination) in cases {
                defaults.set(UsageView.Tab.progress.rawValue, forKey: UsageView.selectedTabKey)
                let appState = AppState.isolated()
                await NotificationDelegate.route(
                    actionID: UNNotificationDefaultActionIdentifier,
                    userInfo: ["type": type],
                    appState: appState,
                    forwarded: forwarded
                )
                XCTAssertEqual(
                    appState.selectedDestination,
                    destination,
                    "type \(type) (forwarded: \(forwarded))"
                )
                if type == "plan_usage" {
                    XCTAssertEqual(
                        defaults.string(forKey: UsageView.selectedTabKey),
                        UsageView.Tab.plan.rawValue
                    )
                }
            }
        }
    }

    /// The track and briefing pushes open Inbox cards (C1): `track` the
    /// Tracks filter, `track_update` with a `trackId` that track's card (also
    /// after the forwarding round trip), `briefing` today's day card.
    func testTrackAndBriefingPushesOpenInboxCards() async throws {
        let (pool, path) = try TestDatabase.createPool()
        defer { TestDatabase.cleanup(path: path) }
        // Track 7 exists: a route selects only a listed card. An owner, so
        // the root lists today's day card (OWNER-02).
        let tower = try FeedCaseTransport.seeded("desktop_notification_track_and_owner", pool: pool)
        let savedFolder = UserDefaults.standard.object(forKey: ActionStripViewModel.folderKey)
        defer { UserDefaults.standard.set(savedFolder, forKey: ActionStripViewModel.folderKey) }
        // The app's today is the case's (Go built its feed at that moment).
        let caseNow = try XCTUnwrap(AutomationDates.parse("2026-11-16T12:00:00Z"))
        AppState.inboxNow = { caseNow }
        defer { AppState.inboxNow = { Date() } }
        let today = AppState.inboxToday()
        let forwardedUpdate = try XCTUnwrap(
            NotificationForwarding.encode(actionID: UNNotificationDefaultActionIdentifier,
                                          userInfo: ["type": "track_update", "trackId": 7])
                .flatMap(NotificationForwarding.decode)
        ).userInfo
        // The legacy list open, the root's entry selected, the card open.
        let cases: [([AnyHashable: Any], InboxLegacyList?, String, InboxSelection?)] = [
            (["type": "track"], .tracks, "tracks", nil),
            (["type": "track_update", "trackId": 7], .tracks, "tracks", .track(7)),
            (forwardedUpdate, .tracks, "tracks", .track(7)),
            (["type": "briefing"], nil, "day:\(today)", .day(today))
        ]
        for (userInfo, list, entry, selection) in cases {
            UserDefaults.standard.removeObject(forKey: ActionStripViewModel.folderKey)
            let appState = AppState.isolated()
            appState.initActionStrip(dbPool: pool)
            await appState.actionStripViewModel?.follow(tower)
            await NotificationDelegate.route(
                actionID: UNNotificationDefaultActionIdentifier, userInfo: userInfo, appState: appState, forwarded: true)
            let vm = try XCTUnwrap(appState.actionStripViewModel)
            let deadline = Date().addingTimeInterval(5)
            while Date() < deadline, vm.entrySelection != entry || vm.selection != selection {
                try await Task.sleep(for: .milliseconds(10))
            }
            XCTAssertEqual(appState.selectedDestination, .inbox, "\(userInfo)")
            XCTAssertEqual(vm.legacyList, list, "\(userInfo)")
            XCTAssertEqual(vm.entrySelection, entry, "\(userInfo)")
            XCTAssertEqual(vm.selection, selection, "\(userInfo)")
        }
    }

    /// A project push opens its project on the pane the notice named — pure
    /// navigation, so the forwarded path routes it the same way.
    func testProjectPushOpensItsPane() async {
        for forwarded in [true, false] {
            let appState = AppState.isolated()
            await NotificationDelegate.route(
                actionID: UNNotificationDefaultActionIdentifier,
                userInfo: ["type": "project", "projectId": Int64(3), "pane": "board", "subjectId": Int64(8)],
                appState: appState,
                forwarded: forwarded
            )
            XCTAssertEqual(appState.selectedDestination, .workbench, "forwarded: \(forwarded)")
            XCTAssertEqual(appState.pendingWorkbenchRoute, WorkbenchRoute(projectID: 3, pane: .board, subjectID: 8))
        }
    }

    /// A push delivered before the Documents pane was removed (spec
    /// 2026-10-03 Part 8) opens the board, without the document id as a
    /// target id.
    func testAPushNamingTheRemovedDocumentsPaneOpensTheBoard() {
        let route = NotificationDelegate.workbenchRoute(
            ["type": "project", "projectId": Int64(3), "pane": "documents", "subjectId": Int64(8)])
        XCTAssertEqual(route, WorkbenchRoute(projectID: 3, pane: .board))
    }

    /// A task that needs the owner: the push names the task, through the forwarding bus too.
    func testATaskPushCarriesItsTaskAcrossForwarding() throws {
        let route = WorkbenchRoute(projectID: 3, pane: .task, subjectID: 8)
        let request = NotificationService.workbenchRequest(WorkbenchNotice(
            kind: .taskNeedsYou, projectID: 3, title: "Trial run needs you:", body: "Delete trial-export?", route: route,
            identifier: "project-3-taskNeedsYou-8"))
        let info = request.content.userInfo
        XCTAssertEqual(NotificationDelegate.workbenchRoute(info), route)
        let json = try XCTUnwrap(NotificationForwarding.encode(actionID: UNNotificationDefaultActionIdentifier, userInfo: info))
        XCTAssertEqual(NotificationDelegate.workbenchRoute(try XCTUnwrap(NotificationForwarding.decode(json)).userInfo), route)
    }

    /// An ask's push carries the ask, through the forwarding bus too, so a
    /// click can open it.
    func testAnAskPushCarriesItsAskAcrossForwarding() async throws {
        let info: [AnyHashable: Any] = ["type": "project", "projectId": Int64(3), "pane": "terminal",
                                        "subjectId": Int64(12), "askId": Int64(40)]
        let expected = WorkbenchRoute(projectID: 3, pane: .terminal, subjectID: 12, askID: 40)
        XCTAssertEqual(NotificationDelegate.workbenchRoute(info), expected)
        let json = try XCTUnwrap(NotificationForwarding.encode(actionID: UNNotificationDefaultActionIdentifier, userInfo: info))
        let forwarded = try XCTUnwrap(NotificationForwarding.decode(json))
        XCTAssertEqual(NotificationDelegate.workbenchRoute(forwarded.userInfo), expected)
    }

    /// A session notice (board #312) routes to the terminal pane with the
    /// session as the subject, so the reveal opens that session.
    func testSessionNoticeRoutesToItsSession() async {
        for forwarded in [true, false] {
            let appState = AppState()
            await NotificationDelegate.route(
                actionID: UNNotificationDefaultActionIdentifier,
                userInfo: NotificationService.sessionAgentUserInfo(
                    .init(sessionID: 12, workbenchID: 3, title: "Release work is waiting for you", body: "acme",
                          kind: .agentSessionStopped)
                ),
                appState: appState,
                forwarded: forwarded
            )
            XCTAssertEqual(appState.selectedDestination, .workbench, "forwarded: \(forwarded)")
            XCTAssertEqual(appState.pendingWorkbenchRoute, WorkbenchRoute(projectID: 3, pane: .terminal, subjectID: 12))
        }
    }

    func testSessionNoticePayloadSurvivesForwarding() throws {
        let json = try XCTUnwrap(NotificationForwarding.encode(
            actionID: UNNotificationDefaultActionIdentifier,
            userInfo: NotificationService.sessionAgentUserInfo(
                .init(sessionID: 12, workbenchID: 3, title: "t", body: "b", kind: .agentSessionStopped)
            )
        ))
        let info = try XCTUnwrap(NotificationForwarding.decode(json)).userInfo
        XCTAssertEqual(info["type"] as? String, "project")
        XCTAssertEqual(info["projectId"] as? Int64, 3)
        XCTAssertEqual(info["pane"] as? String, "terminal")
        XCTAssertEqual(info["subjectId"] as? Int64, 12)
    }

    func testProjectKeysSurviveForwarding() throws {
        let json = try XCTUnwrap(NotificationForwarding.encode(
            actionID: UNNotificationDefaultActionIdentifier,
            userInfo: ["type": "project", "projectId": Int64(3), "pane": "board", "subjectId": Int64(8)]
        ))
        let info = try XCTUnwrap(NotificationForwarding.decode(json)).userInfo
        XCTAssertEqual(info["projectId"] as? Int64, 3)
        XCTAssertEqual(info["subjectId"] as? Int64, 8)
        XCTAssertEqual(info["pane"] as? String, "board")
    }

    /// A voice-label push opens the Voices window queue scoped to the transcript it
    /// named — pure navigation (it loads/selects, it never labels anything by itself),
    /// so unlike Join/Stop it is not downgraded on the forwarded path either.
    func testVoiceLabelOpensTheQueueForItsTranscript() async {
        for forwarded in [true, false] {
            let appState = AppState.isolated()
            await NotificationDelegate.route(
                actionID: UNNotificationDefaultActionIdentifier,
                userInfo: ["type": "voice_label", "transcriptID": Int64(5)],
                appState: appState,
                forwarded: forwarded
            )
            XCTAssertEqual(appState.voiceRegistryCenter.mode, .queue(transcriptID: 5), "forwarded: \(forwarded)")
        }
    }

    /// A malformed/racy payload with no transcript id must not crash and must leave
    /// the queue unscoped rather than guessing.
    func testVoiceLabelWithoutTranscriptIDIsANoop() async {
        let appState = AppState.isolated()
        await NotificationDelegate.route(
            actionID: UNNotificationDefaultActionIdentifier,
            userInfo: ["type": "voice_label"],
            appState: appState,
            forwarded: false
        )
        XCTAssertEqual(appState.voiceRegistryCenter.mode, .queue(transcriptID: nil))
    }

    /// An unknown or absent type is not an error — routing falls through and leaves the
    /// UI where the user left it.
    func testUnknownTypeLeavesNavigationAlone() async {
        let appState = AppState.isolated()
        let initial = appState.selectedDestination

        await NotificationDelegate.route(
            actionID: UNNotificationDefaultActionIdentifier,
            userInfo: ["type": "no_such_push_type"],
            appState: appState,
            forwarded: true
        )
        await NotificationDelegate.route(
            actionID: UNNotificationDefaultActionIdentifier,
            userInfo: [:],
            appState: appState,
            forwarded: true
        )

        XCTAssertEqual(appState.selectedDestination, initial)
    }

    // MARK: - Degenerate input

    /// A tap can race app launch, leaving `sharedAppState` nil: every branch must
    /// no-op instead of trapping on the optional.
    func testNilAppStateNeverCrashes() async {
        let payloads: [[AnyHashable: Any]] = [
            ["type": "decision", "ideaId": 1],
            ["type": "decision"],
            ["type": "track_update"],
            ["type": "daily_summary"],
            ["type": "voice_label", "transcriptID": Int64(5)],
            ["type": "meeting_reminder"],
            ["type": "meeting_stop_recording"],
            [:]
        ]

        for payload in payloads {
            for forwarded in [true, false] {
                await NotificationDelegate.route(
                    actionID: NotificationService.stopRecordingActionID,
                    userInfo: payload,
                    appState: nil,
                    forwarded: forwarded
                ) { _ in true }
            }
        }
    }

    // MARK: - Coupling

    /// The wire allowlist and what forwarded routing reads are one decision in two
    /// files. Every key here is a pure navigation argument (`digestId`/`ideaId`/
    /// `transcriptID`/the project route) — widening either side without the
    /// other is the failure this pins — the payload must never regrow keys only an
    /// armed action would use.
    func testForwardedAllowlistMatchesWhatForwardedRoutingReads() {
        XCTAssertEqual(
            NotificationForwarding.routedKeys,
            [
                "type", NotificationForwarding.digestIDKey, NotificationForwarding.ideaIDKey,
                NotificationForwarding.trackIDKey, NotificationForwarding.transcriptIDKey, NotificationForwarding.workbenchIDKey,
                NotificationForwarding.workbenchSubjectIDKey, NotificationForwarding.workbenchPaneKey,
                NotificationForwarding.workbenchAskIDKey, NotificationForwarding.automationIDKey,
                NotificationForwarding.runIDKey, NotificationForwarding.recipePathKey, NotificationForwarding.pushPlaceKey
            ]
        )
        XCTAssertEqual(NotificationForwarding.digestIDKey, "digestId")
        XCTAssertEqual(NotificationForwarding.ideaIDKey, "ideaId")
        XCTAssertEqual(NotificationForwarding.trackIDKey, "trackId")
        XCTAssertEqual(NotificationForwarding.transcriptIDKey, "transcriptID")
        XCTAssertEqual(NotificationForwarding.workbenchIDKey, "projectId")
        XCTAssertEqual(NotificationForwarding.workbenchSubjectIDKey, "subjectId")
        XCTAssertEqual(NotificationForwarding.workbenchPaneKey, "pane")
        XCTAssertEqual(NotificationForwarding.workbenchAskIDKey, "askId")
        XCTAssertEqual(NotificationForwarding.automationIDKey, "automationId")
        XCTAssertEqual(NotificationForwarding.runIDKey, "runId")
        XCTAssertEqual(NotificationForwarding.recipePathKey, "recipePath")
        XCTAssertEqual(NotificationForwarding.pushPlaceKey, "place")
    }

    /// The wire codec itself: a voice-label push's transcript id survives encode →
    /// decode as the `Int64` the queue-scoping read expects, not a bare string.
    func testTranscriptIDSurvivesTheWireCodec() throws {
        let json = NotificationForwarding.encode(
            actionID: UNNotificationDefaultActionIdentifier,
            userInfo: ["type": "voice_label", "transcriptID": Int64(5)]
        )
        let response = try XCTUnwrap(json.flatMap(NotificationForwarding.decode))
        XCTAssertEqual(response.userInfo["transcriptID"] as? Int64, 5)
    }

    // MARK: - Automation finish notice (spec §12.7)

    /// A click names the run it opens and lands on the Automations tab. That
    /// `openAutomationRun` then selects the card with the run expanded is
    /// `SidebarAutomationsVisibilityTests`' (a booted app here would leave
    /// background reads running past this test's database).
    func testAutomationRunNoticeOpensTheRun() async throws {
        let info = AutomationRunNotifier.userInfo(automationID: 4, runID: 9)
        let target = try XCTUnwrap(NotificationDelegate.automationRunTarget(info))
        XCTAssertEqual(target.automationID, 4)
        XCTAssertEqual(target.runID, 9)
        let appState = AppState.isolated()
        appState.selectedDestination = .catchUp
        await NotificationDelegate.route(actionID: UNNotificationDefaultActionIdentifier, userInfo: info,
                                         appState: appState, forwarded: false)
        XCTAssertEqual(appState.selectedDestination, .automations)
    }

    /// Over the forwarding bus the notice still only navigates: the ids come
    /// back as Int64 and name the same run; the branch has no action to arm.
    func testForwardedAutomationRunNoticeIsNavigationOnly() async throws {
        let json = try XCTUnwrap(NotificationForwarding.encode(
            actionID: UNNotificationDefaultActionIdentifier,
            userInfo: AutomationRunNotifier.userInfo(automationID: 4, runID: 9)
        ))
        let response = try XCTUnwrap(NotificationForwarding.decode(json))
        let target = try XCTUnwrap(NotificationDelegate.automationRunTarget(response.userInfo))
        XCTAssertEqual(target.automationID, 4)
        XCTAssertEqual(target.runID, 9)
        let appState = AppState.isolated()
        await NotificationDelegate.routeForwarded(response, appState: appState)
        XCTAssertEqual(appState.selectedDestination, .automations)
        // Without both ids it lands on the tab.
        XCTAssertNil(NotificationDelegate.automationRunTarget(["type": "automation_run", "automationId": Int64(4)]))
        appState.selectedDestination = .catchUp
        await NotificationDelegate.route(actionID: UNNotificationDefaultActionIdentifier,
                                         userInfo: ["type": "automation_run", "automationId": Int64(4)],
                                         appState: appState, forwarded: true)
        XCTAssertEqual(appState.selectedDestination, .automations)
    }
}
