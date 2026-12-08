import SwiftUI
import AppKit
import GRDB
import UserNotifications
import WatchtowerCore
import ChatUI

/// Allows notifications to display as banners even when the app is in the foreground,
/// and handles notification click actions to navigate within the running app.
/// H5 fix: uses a static shared reference to AppState that is set once the SwiftUI-managed
/// state is available (in .onAppear), avoiding the stale-copy problem with @State in init().
class NotificationDelegate: NSObject, UNUserNotificationCenterDelegate {
    /// Set from the SwiftUI body once the real managed AppState is live.
    static var sharedAppState: AppState?

    /// True on a duplicate instance that lost the single-instance race: it routes
    /// nothing itself, it hands the response to the survivor and exits. Fixed at
    /// construction by the guard's verdict, never flipped afterwards.
    let forwardMode: Bool

    init(forwardMode: Bool) {
        self.forwardMode = forwardMode
        super.init()
    }

    func userNotificationCenter(
        _ center: UNUserNotificationCenter,
        willPresent notification: UNNotification,
        withCompletionHandler completionHandler: @escaping (UNNotificationPresentationOptions) -> Void
    ) {
        completionHandler([.banner, .sound])
    }

    func userNotificationCenter(
        _ center: UNUserNotificationCenter,
        didReceive response: UNNotificationResponse,
        withCompletionHandler completionHandler: @escaping () -> Void
    ) {
        let userInfo = response.notification.request.content.userInfo
        let actionID = response.actionIdentifier

        if forwardMode {
            let posted = NotificationForwarding.post(actionID: actionID, userInfo: userInfo)
            completionHandler()
            if posted {
                // "posted", not "delivered": the distributed-notification transport
                // gives no acknowledgement, so a survivor that never observes it is
                // indistinguishable from here.
                NSLog("NotificationDelegate: posted response for action %@ to the running instance; exiting", actionID)
            } else {
                NSLog("NotificationDelegate: could not forward response for action %@; exiting", actionID)
            }
            // The response is what this process was waiting for — no reason to sit
            // out the rest of the grace window, and no reason to stay on a failed
            // hand-off either: the survivor is already running.
            exit(0)
        }

        // Bring the running app to front
        NSApplication.shared.activate(ignoringOtherApps: true)

        Task { @MainActor in
            await Self.route(actionID: actionID, userInfo: userInfo, appState: Self.sharedAppState, forwarded: false)
        }

        completionHandler()
    }

    /// Survivor side of the forwarding bus: routes a response handed over by a
    /// duplicate that deferred to this instance. The sole caller of `route` with
    /// `forwarded: true` in the app, so the navigation-only policy is applied by
    /// construction rather than by each call site remembering the flag.
    @MainActor
    static func routeForwarded(_ response: ForwardedNotificationResponse, appState: AppState?) async {
        // Mirror the self-received path: the click was meant to surface the app.
        NSApplication.shared.activate(ignoringOtherApps: true)
        await route(
            actionID: response.actionID,
            userInfo: response.userInfo,
            appState: appState,
            forwarded: true
        )
    }

    /// The notification-response routing table. Shared by a response this instance
    /// received itself and one forwarded from a duplicate that deferred to it.
    ///
    /// `forwarded` marks the second case, and downgrades routing to navigation only:
    /// the forwarding bus is unauthenticated, so a response arriving on it may move the
    /// UI but must never arm an action (start or stop a recording, open a link) —
    /// navigation itself may still carry idempotent UI side effects, e.g.
    /// `navigateToDigest` marking the digest read. The gate is read here, in each
    /// action-bearing branch, before dispatch — `handleMeetingReminderAction` takes no
    /// `forwarded` flag of its own — so widening the wire payload cannot re-open it.
    ///
    /// The keys the FORWARDED branches read (`type`, `digestId`, `ideaId`, `trackId`, `transcriptID`,
    /// `projectId`, `pane`, `subjectId`, `askId`, `automationId`, `runId`) must stay in sync with
    /// `NotificationForwarding.routedKeys`, the allowlist of what crosses the boundary.
    /// The self-received branches legitimately read more (`eventId`, `conferenceUrl`):
    /// those keys are absent by design from the forwarded payload and must stay so.
    /// `openURL` is an injectable seam threaded through to the meeting handler (the
    /// `JoinMeetingAction` convention), so tests can prove the forwarded path never opens.
    @MainActor
    static func route(
        actionID: String,
        userInfo: [AnyHashable: Any],
        appState: AppState?,
        forwarded: Bool,
        openURL: (URL) -> Bool = { NSWorkspace.shared.open($0) }
    ) async {
        switch userInfo["type"] as? String {
        case "decision":
            // Decisions are ledger-sourced (see DigestWatcher) — the push
            // carries an ideaId, not a digestId.
            if let ideaID = userInfo["ideaId"] as? Int {
                appState?.navigateToDecision(ideaID)
            } else {
                appState?.selectedDestination = .digests
            }
        case "track", "track_update", "briefing", "task_overdue", "target_extract", "daily_summary", "update",
             "agent_action", "plan_usage":
            routeNavigation(userInfo["type"] as? String, userInfo: userInfo, appState: appState)
        case "account_purge":
            appState?.openAccountConnection(source: userInfo["source"] as? String ?? "")
        case "voice_label":
            if let id = userInfo["transcriptID"] as? Int64 ?? (userInfo["transcriptID"] as? NSNumber)?.int64Value {
                await appState?.voiceRegistryCenter.open(.queue(transcriptID: id))
            }
        case "project": // the workbench push; its pre-rename type (spec 2026-10-02 A1)
            routeWorkbench(userInfo, appState: appState)
        case AutomationRunNotifier.pushType:
            routeAutomationRun(userInfo, appState: appState)
        case "meeting_reminder":
            if forwarded {
                // Say it out loud rather than degrading in silence — the same
                // principle as the dropped-Stop-intent log below.
                NSLog(
                    "NotificationDelegate: forwarded action %@ downgraded to navigation (unauthenticated bus)",
                    actionID
                )
                appState?.selectedDestination = .calendar
            } else {
                await handleMeetingReminderAction(
                    actionID: actionID,
                    userInfo: userInfo,
                    appState: appState,
                    openURL: openURL
                )
            }
        case "meeting_stop_recording":
            if forwarded || actionID != NotificationService.stopRecordingActionID {
                if forwarded {
                    NSLog(
                        "NotificationDelegate: forwarded action %@ downgraded to navigation (unauthenticated bus)",
                        actionID
                    )
                }
                appState?.selectedDestination = .calendar
            } else if let appState {
                await appState.meetingRecorderCenter.stopAndProcess(config: .fromDefaults())
            } else {
                // appState not wired yet (tap raced app launch): never
                // drop an explicit Stop-recording intent silently.
                print("[MeetingReminder] stop-recording action dropped: appState unavailable")
            }
        default:
            break
        }
    }

    /// Pushes whose click only moves the UI — no `forwarded` gate needed.
    /// Split out of `route` to keep its complexity in bounds.
    @MainActor
    static func routeNavigation(_ type: String?, userInfo: [AnyHashable: Any] = [:], appState: AppState?) {
        switch type {
        case "track", "track_update":
            // The Inbox's Track my threads, on the updated track's card when the
            // push names it (an Int, restored as one when forwarded).
            if type == "track_update", let id = userInfo[NotificationForwarding.trackIDKey] as? Int {
                appState?.navigateToTrack(id)
            } else {
                appState?.openInbox(.legacy(.tracks))
            }
        case "briefing":
            // The morning briefing push: today's day card.
            appState?.navigateToDayPlan()
        case "task_overdue", "target_extract":
            appState?.selectedDestination = .targets
        case "daily_summary":
            appState?.selectedDestination = .digests
        case "agent_action":
            // A proposal from a workbench terminal: its card is in Inbox → Actions.
            appState?.selectedDestination = .inbox
        case "plan_usage":
            UserDefaults.standard.set(UsageView.Tab.plan.rawValue, forKey: UsageView.selectedTabKey)
            appState?.selectedDestination = .usage
        case "update":
            // An update push opens the Software Update window, where it installs.
            if let present = appState?.updateService.presentUpdateWindow {
                _ = present()
            } else {
                NSLog("NotificationDelegate: update push clicked before the update window opener was wired")
            }
        default:
            break
        }
    }

    /// The project deep link of a push (`NotificationService.sendWorkbenchNotice`).
    /// Ids arrive as Int64 when self-received and restored by
    /// `ForwardedNotificationResponse.userInfo` when forwarded; an NSNumber is
    /// accepted too (the `voice_label` precedent). Pure navigation either way,
    /// so it needs no `forwarded` gate of its own.
    @MainActor
    static func routeWorkbench(_ userInfo: [AnyHashable: Any], appState: AppState?) {
        if let route = workbenchRoute(userInfo) {
            appState?.navigateToWorkbench(route)
        } else {
            appState?.selectedDestination = .workbench
        }
    }

    /// An automation finish notice (spec §12.7): the run on its card, in a
    /// main window brought forward (the run may have been started from the
    /// tray with no window open). Pure navigation, so no `forwarded` gate;
    /// without both ids it opens the Automations tab.
    @MainActor
    static func routeAutomationRun(_ userInfo: [AnyHashable: Any], appState: AppState?) {
        appState?.bringMainWindowForward()
        if let target = automationRunTarget(userInfo) {
            appState?.openAutomationRun(automationID: target.automationID, runID: target.runID)
        } else {
            appState?.selectedDestination = .automations
        }
    }

    /// The run a finish notice names. Ids arrive as Int64 when self-received
    /// and restored by `ForwardedNotificationResponse.userInfo` when
    /// forwarded; an NSNumber is accepted too (the `voice_label` precedent).
    static func automationRunTarget(_ userInfo: [AnyHashable: Any]) -> (automationID: Int64, runID: Int64)? {
        func int64(_ key: String) -> Int64? {
            userInfo[key] as? Int64 ?? (userInfo[key] as? NSNumber)?.int64Value
        }
        guard let automationID = int64(NotificationForwarding.automationIDKey),
              let runID = int64(NotificationForwarding.runIDKey) else { return nil }
        return (automationID, runID)
    }

    static func workbenchRoute(_ userInfo: [AnyHashable: Any]) -> WorkbenchRoute? {
        func int64(_ key: String) -> Int64? {
            userInfo[key] as? Int64 ?? (userInfo[key] as? NSNumber)?.int64Value
        }
        guard let projectID = int64("projectId") else { return nil }
        let paneName = userInfo["pane"] as? String
        let pane = paneName.flatMap(WorkbenchPane.init(rawValue:)) ?? .board
        // A pane this build no longer has (`documents`, delivered before spec
        // 2026-10-03 Part 8) opens the board, without the subject it named there.
        let known = paneName == nil || paneName == pane.rawValue
        return WorkbenchRoute(projectID: projectID, pane: pane, subjectID: known ? int64("subjectId") : nil, askID: int64("askId"))
    }

    /// Pre-meeting push actions: Join / Join + Record route through the shared
    /// `JoinMeetingAction` ("Join + Record" forces recording regardless of the
    /// auto-record setting); a plain tap navigates to the Calendar tab.
    /// `openURL` is an injectable seam (the `JoinMeetingAction` convention);
    /// internal rather than private so tests can drive the fallback branches.
    /// It carries no default — `route` is the seam's entry point and owns the one.
    @MainActor
    static func handleMeetingReminderAction(
        actionID: String,
        userInfo: [AnyHashable: Any],
        appState: AppState?,
        openURL: (URL) -> Bool
    ) async {
        guard actionID == NotificationService.joinActionID
            || actionID == NotificationService.joinRecordActionID else {
            appState?.selectedDestination = .calendar
            return
        }

        var event: CalendarEvent?
        if let appState, let pool = appState.databaseManager?.dbPool,
           let eventID = userInfo["eventId"] as? String {
            do {
                event = try await pool.read { db in try CalendarQueries.fetchEvent(db, id: eventID) }
            } catch {
                // A DB error must not silently drop an explicit Join(+Record)
                // tap — log, then fall through to the conferenceUrl fallback.
                print("[MeetingReminder] action event fetch error: \(error.localizedDescription)")
            }
        }

        if let appState, let event {
            await JoinMeetingAction.join(
                event: event,
                center: appState.meetingRecorderCenter,
                forceRecord: actionID == NotificationService.joinRecordActionID,
                openURL: openURL
            )
        } else if let urlString = userInfo["conferenceUrl"] as? String,
                  let url = URL(string: urlString) {
            // Event vanished between push and tap — still open the link.
            // (URL(string:) already rejects the empty string.)
            _ = openURL(url)
        } else {
            // Nothing to join: make the tap do something visible instead of
            // silently nothing — land the user on the Calendar tab.
            appState?.selectedDestination = .calendar
        }
    }
}

@main
struct WatchtowerApp: App {
    /// How long a deferring duplicate stays alive headless, waiting for the
    /// notification response that launched it.
    private static let duplicateGraceWindow: TimeInterval = 5

    @NSApplicationDelegateAdaptor(TrayAppDelegate.self) private var trayDelegate
    /// Seeded from `AppState.shared`, not a fresh instance: the app delegate
    /// bootstraps the same object before any window exists (a login launch
    /// never mounts one), and a singleton is what makes "the SwiftUI-managed
    /// state" and "the state the delegate initialized" provably identical.
    @State private var appState = AppState.shared
    /// Settings → Claude plan toggle for the menu bar text; absent = on.
    @AppStorage(PlanUsageCenter.menuBarKey) private var showPlanUsageInMenuBar = true
    /// Read here — not inside `TrayMenuView`, which has its own copy for the
    /// tray button — so the global hotkey's plain C callback (no SwiftUI
    /// environment of its own) has something to call through `AppState`.
    @Environment(\.openWindow) private var openWindow
    @Environment(\.openSettings) private var openSettings
    private let notificationDelegate: NotificationDelegate
    private let isDuplicate: Bool

    init() {
        // `appState`'s stored-property initializer runs BEFORE this guard, so it must
        // stay side-effect-free — a duplicate instance constructs it and then exits.
        // Heavy work belongs in `AppState.initialize()`.
        let survivor = SingleInstanceGuard.runningInstanceToDeferTo()
        isDuplicate = survivor != nil
        notificationDelegate = NotificationDelegate(forwardMode: isDuplicate)
        UNUserNotificationCenter.current().delegate = notificationDelegate

        if let survivor {
            // Duplicate: stay alive, headless, only long enough for the notification
            // response that launched this process to arrive and be forwarded. With no
            // response the grace window elapses and this degrades to activate-and-exit.
            //
            // Activate the survivor BEFORE dropping out of the activation model: a
            // `.prohibited` process may not donate activation.
            let activated = survivor.activate()
            NSApplication.shared.setActivationPolicy(.prohibited)
            // The duplicate deliberately does NOT call
            // `NotificationService.registerMeetingCategories()`: categories are
            // per-bundle-id state in the notification daemon, so registering here would
            // race the survivor's set — and `actionIdentifier` is delivered regardless.
            NSLog(
                "SingleInstanceGuard: duplicate instance, deferring to pid %d (activate: %@); exiting",
                survivor.processIdentifier,
                activated ? "ok" : "denied"
            )
            DispatchQueue.main.asyncAfter(deadline: .now() + Self.duplicateGraceWindow) { exit(0) }
            return
        }

        NSApplication.shared.setActivationPolicy(.regular)
        trayDelegate.managesLifecycle = true
        NSApplication.shared.activate(ignoringOtherApps: true)
        NotificationService.registerMeetingCategories()
        // Only the survivor listens: a duplicate must never route what it forwards.
        NotificationForwarding.observe { response in
            NSLog("NotificationForwarding: received forwarded response for action %@", response.actionID)
            Task { @MainActor in
                await NotificationDelegate.routeForwarded(
                    response,
                    appState: NotificationDelegate.sharedAppState
                )
            }
        }
    }

    private var rootContent: some View {
        // The recorder pills, the extract pill and the meeting banner over
        // every screen, the pills floating where the owner left them (#397).
        RecordingIndicatorHost { NavigationRoot() }
            .frame(minWidth: 800, minHeight: 600)
            // "Run Automation…" (⌃⌘R) over every destination, never per tab.
            .modifier(RunAutomationPaletteHost(appState: appState))
            // Help → Report a Problem…'s one sheet (#1527).
            .modifier(ReportProblemSheetHost(appState: appState))
            // Hand to Watchman's arm sheet, from a strip, a target panel or the tray.
            .modifier(WatchmanArmSheetHost(center: appState.watchmanCenter))
            .background(OpaqueWindowBackground())
            // `.environment` must wrap the overlay too: the overlay attaches as a
            // sibling outside any environment applied deeper on NavigationRoot, so
            // injecting here (outermost) is what lets RecordingIndicatorView's
            // @Environment(AppState.self) resolve instead of trapping on launch.
            .environment(appState)
            // Same outermost placement, same reason: link surfaces live
            // inside the overlays too (the recording indicator's panel,
            // the meeting banner), so the scheme gate has to wrap them.
            // It also opens in-app screen links (`watchtower-nav://`) from
            // AI Chat and its ⌘/ popup.
            .environment(\.openURL, appState.mainWindowOpenURL)
            // Screen links render only for the screens visible right now.
            .environment(\.markdownNavScreens, appState.visibleHelpScreenIDs)
            .environment(\.dictationCenter, appState.dictationCenter)
            .onAppear {
                // Both lines are duplicates of the delegate's launch bootstrap
                // (same singleton, `initialize()` latched by `isInitializing`).
                // Kept so a window mounting is enough on its own — the app is
                // never left uninitialized because a delegate callback moved.
                NotificationDelegate.sharedAppState = appState
                appState.initialize()
                appState.openQuickCapture = { openWindow(id: QuickCaptureView.sceneID) }
                appState.openVoicesWindow = { openWindow(id: VoicesWindowView.sceneID) }
                appState.openMainWindow = { openWindow(id: TrayAppDelegate.mainWindowSceneID) }
                appState.openSettingsWindow = {
                    // Accessory (tray-only) mode needs a menu bar for Settings.
                    ActivationPolicyDecision.becomeRegularAndActivate()
                    openSettings()
                }
                appState.voiceRegistryCenter.openWindow = {
                    ActivationPolicyDecision.becomeRegularAndActivate()
                    appState.openVoicesWindow?()
                }
                appState.updateService.presentUpdateWindow = {
                    UpdateAvailableView.present(
                        windows: NSApp.windows,
                        activate: ActivationPolicyDecision.becomeRegularAndActivate
                    ) {
                        openWindow(id: UpdateAvailableView.sceneID)
                    }
                }
            }
            .onOpenURL { url in
                // Handle watchtower-auth:// callback — just bring app to front
                if url.scheme == "watchtower-auth" {
                    NSApplication.shared.activate(ignoringOtherApps: true)
                }
            }
            // Claim external URL events for the EXISTING window — without
            // this, WindowGroup spawns a brand-new window per open-URL.
            .handlesExternalEvents(preferring: ["*"], allowing: ["*"])
    }

    /// Template (auto-tinted) tray icon — the app-icon tower glyph, rendered
    /// monochrome by scripts/generate-menubar-icon.swift. Falls back to the
    /// old SF Symbol when the processed resource is missing.
    private static let trayIcon: NSImage = {
        if let url = AppBundle.resources.url(forResource: "menubar-icon", withExtension: "png"),
           let img = NSImage(contentsOf: url) {
            img.isTemplate = true
            img.size = NSSize(width: 18, height: 18)
            return img
        }
        return NSImage(systemSymbolName: "binoculars", accessibilityDescription: "Watchtower") ?? NSImage()
    }()

    var body: some Scene {
        WindowGroup(id: TrayAppDelegate.mainWindowSceneID) {
            // A duplicate is headless for its grace window: no UI to flash, and no
            // `AppState.initialize()` running a second time against the shared database.
            if isDuplicate {
                EmptyView()
            } else {
                rootContent
            }
        }
        .defaultSize(width: 1200, height: 800)
        // Cmd+Q routes through requestQuit: with a sheet presented anywhere,
        // the stock termination is vetoed by SwiftUI's scene layer before the
        // app delegate is consulted, leaving the app unquittable until the
        // popup is dismissed by hand (see TrayAppDelegate.requestQuit).
        .commands {
            CommandGroup(replacing: .appInfo) {
                Button("About Watchtower") { AboutPanel.show() }
            }
            CommandGroup(replacing: .appTermination) {
                Button("Quit Watchtower") {
                    TrayAppDelegate.requestQuit()
                }
                .keyboardShortcut("q", modifiers: .command)
            }
            // Spec §12.7, owner ruling 2026-10-15: its own key equivalent,
            // the same on every tab and window (⌘K stays Go to… / Search Chats).
            CommandGroup(after: .newItem) {
                if RunAutomationCommand.isAvailable(hasCenter: appState.quickRunCenter != nil) {
                    Button(RunAutomationCommand.title) { appState.showRunAutomationPalette() }
                        .keyboardShortcut(KeyEquivalent(RunAutomationCommand.key),
                                          modifiers: RunAutomationCommand.modifiers)
                }
            }
            // Issue #288: the workbench page's chords, before Navigate.
            WorkbenchCommands(appState: appState)
            // #711: ⌃` Show Terminal / Show Workchat, in the View menu.
            WorkchatCommands()
            // View → Back (⌘[) and Go to Item (⌘1…⌘9): the Workbench page's
            // and the Chats tab's, one set (spec 2026-10-26 §4, §5.4).
            ItemShortcutCommands()
            // Only while a workbench window is key (spec §10, ruling R36):
            // `keyWorkbench` is the workbench on screen while its window (or
            // its Open Quickly panel) is key. Inside Monaco these chords reach
            // the menu because the page drops its own.
            CommandMenu("Navigate") {
                let navigation = appState.codeNavigationCenter
                let shown = appState.openQuicklyCenter.keyWorkbench
                let shownRoot = appState.openQuicklyCenter.keyRoot
                Button("Open Quickly…") { appState.openQuicklyCenter.present(scope: .all) }
                    .keyboardShortcut("o", modifiers: [.command, .shift])
                    .disabled(shown == nil)
                Button("Find in Workbench…") { appState.openQuicklyCenter.present(scope: .text) }
                    .keyboardShortcut("f", modifiers: [.command, .shift])
                    .disabled(shown == nil)
                Divider()
                Button("Go to Definition") {
                    if let shownRoot { Task { await navigation.goToDefinitionAtCursor(root: shownRoot) } }
                }
                .keyboardShortcut("j", modifiers: [.control, .command])
                .disabled(shown == nil)
                Button("Show All Usages") {
                    let usages = appState.codeUsagesCenter
                    if let shownRoot { Task { await usages.showUsagesAtCursor(root: shownRoot) } }
                }
                .keyboardShortcut("u", modifiers: [.shift, .command])
                .disabled(shown == nil)
                // ⌘I typed in the editor never reaches here: the page
                // consumes it and posts `askAI` itself.
                Button("Ask AI") {
                    let questions = appState.codeQuestionCenter
                    if let shown { Task { await questions.askAIFromMenu(project: shown) } }
                }
                .keyboardShortcut("i", modifiers: .command)
                .disabled(shown == nil)
                Button("File Symbols…") { if let shownRoot { navigation.showFileSymbols(root: shownRoot) } }
                    .keyboardShortcut("6", modifiers: .control)
                    .disabled(shown == nil)
                Button("Back") { if let shownRoot { navigation.goBack(root: shownRoot) } }
                    .keyboardShortcut(.leftArrow, modifiers: [.control, .command])
                    .disabled(!navigation.canGoBack(root: shownRoot))
                Button("Forward") { if let shownRoot { navigation.goForward(root: shownRoot) } }
                    .keyboardShortcut(.rightArrow, modifiers: [.control, .command])
                    .disabled(!navigation.canGoForward(root: shownRoot))
            }
            HelpCommands(appState: appState)
        }

        Window("Keyboard Shortcuts", id: KeyboardShortcutsView.sceneID) {
            KeyboardShortcutsView()
                .environment(appState)
        }
        .defaultSize(width: 620, height: 720)

        Window("Logs", id: "logs") {
            LogsSettings()
                .environment(appState)
                .environment(\.openURL, AllowedURLSchemes.openURLAction)
                .environment(\.dictationCenter, appState.dictationCenter)
        }
        .defaultSize(width: 900, height: 600)

        // Self-injects both environments — the per-scene trap: a scene's
        // content tree gets none of `rootContent`'s environment for free, so
        // every auxiliary scene in this file repeats the same two lines.
        Window("Quick Capture", id: QuickCaptureView.sceneID) {
            QuickCaptureView()
                .environment(appState)
                .environment(\.dictationCenter, appState.dictationCenter)
        }
        .windowResizability(.contentSize)
        .defaultPosition(.topTrailing)

        Window("Voices", id: VoicesWindowView.sceneID) {
            VoicesWindowView()
                .environment(appState)
        }
        .defaultSize(width: 640, height: 720)

        Window("Software Update", id: UpdateAvailableView.sceneID) {
            UpdateAvailableView()
                .environment(appState)
        }
        .windowResizability(.contentSize)

        Settings {
            SettingsView()
                .environment(appState)
                .background(SettingsWindowAccessor())
                .environment(\.openURL, AllowedURLSchemes.openURLAction)
                .environment(\.dictationCenter, appState.dictationCenter)
        }

        MenuBarExtra(isInserted: .constant(!isDuplicate)) {
            TrayMenuView()
                .environment(appState)
                .environment(\.dictationCenter, appState.dictationCenter)
        } label: {
            let usageText = appState.planUsageCenter?.menuBarLabel(showText: showPlanUsageInMenuBar)
            HStack(spacing: 4) {
                Image(nsImage: Self.trayIcon)
                if let usageText {
                    Text(usageText).monospacedDigit()
                }
            }
            .accessibilityLabel(usageText.map { "Watchtower, \($0)" } ?? "Watchtower")
            // The tray label is always mounted — window-independent — so
            // a login launch that never mounts `rootContent` still wires
            // the ⌃⌥D hotkey / tray "New Voice Idea" opener. Idempotent
            // with rootContent's own assignment.
            .onAppear {
                appState.openQuickCapture = { openWindow(id: QuickCaptureView.sceneID) }
                appState.openVoicesWindow = { openWindow(id: VoicesWindowView.sceneID) }
                appState.openMainWindow = { openWindow(id: TrayAppDelegate.mainWindowSceneID) }
                appState.openSettingsWindow = {
                    ActivationPolicyDecision.becomeRegularAndActivate()
                    openSettings()
                }
                appState.voiceRegistryCenter.openWindow = {
                    ActivationPolicyDecision.becomeRegularAndActivate()
                    appState.openVoicesWindow?()
                }
                appState.updateService.presentUpdateWindow = {
                    UpdateAvailableView.present(
                        windows: NSApp.windows,
                        activate: ActivationPolicyDecision.becomeRegularAndActivate
                    ) {
                        openWindow(id: UpdateAvailableView.sceneID)
                    }
                }
            }
        }.menuBarExtraStyle(.window)
    }
}

/// Makes the Settings window appear on the same fullscreen Space as the main window.
struct SettingsWindowAccessor: NSViewRepresentable {
    func makeNSView(context: Context) -> SettingsWindowView { SettingsWindowView() }
    func updateNSView(_ nsView: SettingsWindowView, context: Context) {}
}

class SettingsWindowView: NSView {
    override func viewDidMoveToWindow() {
        super.viewDidMoveToWindow()
        guard let window else { return }
        window.collectionBehavior.insert(.canJoinAllSpaces)
        window.level = .floating
        // Reset to normal level after a brief delay so the window doesn't stay always-on-top
        DispatchQueue.main.asyncAfter(deadline: .now() + 0.5) { [weak window] in
            window?.level = .normal
            window?.collectionBehavior.remove(.canJoinAllSpaces)
            window?.collectionBehavior.insert(.fullScreenAuxiliary)
        }
    }
}

/// Inserts an opaque NSView that fills the entire window behind all SwiftUI content.
struct OpaqueWindowBackground: NSViewRepresentable {
    func makeNSView(context: Context) -> OpaqueBackgroundView {
        let view = OpaqueBackgroundView()
        return view
    }

    func updateNSView(_ nsView: OpaqueBackgroundView, context: Context) {}
}

class OpaqueBackgroundView: NSView {
    override func viewDidMoveToWindow() {
        super.viewDidMoveToWindow()
        guard let window else { return }

        // Persist window frame (position + size) across launches. The name is
        // also the mount-time half of `TrayAppDelegate.isMainWindow`.
        //
        // This synchronous stamp alone is NOT enough: SwiftUI's scene bridge
        // sets its own autosave name derived from the content view's MANGLED
        // TYPE NAME ("NSWindow Frame SwiftUI.(unknown context at $…).
        // SceneBridgeReader<…>-1-AppWindow-1"), overriding ours after mount —
        // and that key changes with every code change, so after a rebuild the
        // saved frame is orphaned and the window opens at defaultSize. The
        // deferred re-stamp lands after the bridge's: restore whatever was
        // saved under the STABLE name, then keep saving under it.
        window.setFrameAutosaveName(TrayAppDelegate.mainWindowAutosaveName)
        DispatchQueue.main.async { [weak window] in
            guard let window else { return }
            window.setFrameUsingName(TrayAppDelegate.mainWindowAutosaveName)
            window.setFrameAutosaveName(TrayAppDelegate.mainWindowAutosaveName)
        }

        window.isOpaque = true
        window.backgroundColor = .windowBackgroundColor

        // Insert an opaque layer behind the entire content view hierarchy
        if let contentView = window.contentView {
            contentView.wantsLayer = true

            // Add opaque background layer at the bottom of the layer stack
            let bgLayer = CALayer()
            bgLayer.backgroundColor = NSColor.windowBackgroundColor.cgColor
            bgLayer.zPosition = -1000
            bgLayer.frame = contentView.bounds
            bgLayer.autoresizingMask = [.layerWidthSizable, .layerHeightSizable]
            contentView.layer?.insertSublayer(bgLayer, at: 0)

            // Also set layer itself opaque
            contentView.layer?.isOpaque = true
            contentView.layer?.backgroundColor = NSColor.windowBackgroundColor.cgColor
        }
    }
}

/// The tray's "Run automation ▸" alerts (spec §12.7): app-modal, since the
/// tray has no window to put a sheet on (ruling R-P3-16). Closures, so a
/// test can answer them.
struct TrayAutomationAlerts {
    /// "Run “<name>”?" with **Run** / **Cancel**; true for **Run**.
    var confirmRun: @MainActor (QuickRunRow) -> Bool
    /// A refusal (the CLI's message, the feature switched off).
    var showRefusal: @MainActor (String) -> Void

    @MainActor static var live: Self {
        Self(
            confirmRun: { row in
                NSApp.activate(ignoringOtherApps: true)
                let alert = NSAlert()
                alert.messageText = "Run “\(row.name)”?"
                alert.informativeText = [row.descriptionLead, "You'll get a notice when it ends."]
                    .filter { !$0.isEmpty }
                    .joined(separator: "\n\n")
                alert.addButton(withTitle: "Run")
                alert.addButton(withTitle: "Cancel")
                return alert.runModal() == .alertFirstButtonReturn
            },
            showRefusal: { message in
                NSApp.activate(ignoringOtherApps: true)
                let alert = NSAlert()
                alert.alertStyle = .warning
                alert.messageText = "The automation did not run"
                alert.informativeText = message
                alert.addButton(withTitle: "OK")
                alert.runModal()
            }
        )
    }
}
