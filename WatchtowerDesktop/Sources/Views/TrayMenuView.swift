import SwiftUI
import AppKit
import WatchtowerCore
import WatchtowerInterface

/// Menu-bar tray content: status line + the only actions the tray offers
/// (open the desktop window, open Settings, quit Watchtower completely —
/// daemon included).
struct TrayMenuView: View {
    @Environment(\.openWindow) private var openWindow
    @Environment(\.openSettings) private var openSettings
    @Environment(\.dismiss) private var dismiss
    @Environment(AppState.self) private var appState
    @AppStorage(PlanUsageCenter.menuBarKey) private var showInMenuBar = true

    var body: some View {
        TrayPopupContent(model: PlansPopupPresentation(screen: plansScreen), showInMenuBar: $showInMenuBar,
                         macLoad: macLoad,
                         openMacLoad: { appState.openMacLoadFromTray(closePopup: { dismiss() }, showWindow: openMainWindow) },
                         openPlans: openPlans,
                         refresh: { provider in Task { await appState.planUsageCenter?.refresh(provider) } },
                         refreshAll: { Task { await appState.planUsageCenter?.refresh() } }, actions: {
            applicationActions
        })
        .macLoadViewer(.tray, of: macLoad)
        // Refresh the existing app action state when the status item opens.
        .onAppear {
            appState.daemonManager.checkStatus()
            appState.quickRunCenter?.reload()
            // The Watchman line reads the arming as it is now.
            Task { await appState.watchmanCenter?.reread() }
            Task { await appState.refreshSyncPaused() }
        }
    }

    private var applicationActions: some View {
        TrayMenuContent(
            isRunning: appState.daemonManager.isRunning,
            syncPaused: appState.syncPaused,
            syncProgress: appState.daemonManager.syncProgress,
            daemonError: appState.daemonManager.errorMessage,
            cliStoreError: appState.cliStoreError,
            voicesPendingCount: appState.voiceRegistryCenter.pendingCount,
            backfillLine: appState.planUsageCenter?.backfillLine,
            modelDownloads: appState.transcriptionModelProvisioner.downloads,
            retryModelDownloadAction: { key in appState.transcriptionModelProvisioner.retry(key) },
            planUsageAction: openPlans,
            planUsageRefresh: { provider in
                Task { await appState.planUsageCenter?.refresh(provider) }
            },
            updateVersion: appState.updateService.isUpdateAvailable
                ? appState.updateService.availableVersion : nil,
            updateAction: {
                // The closure becomes regular and activates, like Settings… below.
                _ = appState.updateService.presentUpdateWindow?()
            },
            syncNowAction: {
                Task { await appState.syncNowFromTray() }
            },
            syncPauseError: appState.syncPauseError,
            pauseAction: {
                Task { await appState.pauseSync() }
            },
            resumeAction: {
                Task { await appState.resumeSync() }
            },
            compactionInProgress: appState.databaseCompactionInProgress,
            runAutomationSections: appState.trayRunAutomationSections(),
            runAutomationAction: { id in
                Task { await appState.runAutomationFromTray(id) }
            },
            openAutomationsAction: { appState.openAutomationsFromTray() },
            watchman: appState.watchmanCenter.map { center in
                TrayWatchmanSection(
                    statusLine: center.armingReadError.map(WatchmanArmingCopy.statusReadFailed)
                        ?? WatchmanArmingCopy.trayStatus(center.lastStatus, armings: center.armings),
                    notes: center.armNotices[.allRunning]?.components(separatedBy: "\n") ?? [],
                    busy: center.armingHere.contains(.allRunning)
                ) {
                    // A first time or a warning: the arm sheet, in the main window.
                    Task { if await center.handAllRunning() { openMainWindow() } }
                }
            },
            quickCaptureAction: {
                // Same "become regular" move as Open Watchtower: the Quick
                // Capture window is a real window and needs a Dock icon /
                // activation to actually come to the front.
                ActivationPolicyDecision.becomeRegularAndActivate()
                appState.openQuickCapture?()
            },
            voicesAction: {
                Task { await appState.voiceRegistryCenter.open(.queue(transcriptID: nil)) }
            },
            reviewVoicesAction: {
                Task { await appState.voiceRegistryCenter.open(.review) }
            },
            trainVoicesAction: {
                Task { await appState.voiceRegistryCenter.open(.train) }
            },
            openAction: { openMainWindow() },
            settingsAction: {
                // The policy watcher recomputes only on window CLOSE, so an
                // accessory-mode app must become regular here or Settings
                // opens with no menu bar. The login-launch close grace is NOT
                // ended: it targets the main window, which the user did not
                // ask for.
                ActivationPolicyDecision.becomeRegularAndActivate()
                openSettings()
            }
        )
    }

    /// Opening from the tray is a deliberate "become regular" move — it must
    /// win over a still-armed login-launch close observer (see
    /// `TrayAppDelegate.endLoginLaunchClosing`), or a window opened right
    /// after a login launch gets closed out from under the user.
    private func openMainWindow() {
        (NSApp.delegate as? TrayAppDelegate)?.endLoginLaunchClosing()
        ActivationPolicyDecision.becomeRegularAndActivate()
        openWindow(id: TrayAppDelegate.mainWindowSceneID)
    }

    private var macLoad: MacLoadModel? { appState.sharedConfig.savedMacLoadEnabled ? appState.macLoad : nil }

    private var plansScreen: PlansScreenPresentation {
        appState.planUsageCenter?.screenPresentation ??
            PlansScreenPresentation(statuses: [:], refreshing: Set(PlanUsageProvider.allCases), now: .now)
    }

    private func openPlans() {
        (NSApp.delegate as? TrayAppDelegate)?.endLoginLaunchClosing()
        ActivationPolicyDecision.becomeRegularAndActivate()
        openWindow(id: TrayAppDelegate.mainWindowSceneID)
        appState.selectedDestination = .usage
        UserDefaults.standard.set(UsageView.Tab.plan.rawValue, forKey: UsageView.selectedTabKey)
    }
}

/// The tray's actual rendering, split out from `TrayMenuView` so it takes no
/// `@Environment(AppState.self)` — ViewInspector (0.10.3, this repo) cannot
/// resolve that without a real render pass and crashes uncatchably when it
/// tries. Same shape as `RecordingIndicatorView`/`RecordingJobPill`: the
/// environment-wired view stays thin, the content it renders is a plain,
/// testable view.
struct TrayMenuContent: View {
    let isRunning: Bool
    /// The owner's pause (`sync.paused`): the status line reads "Sync
    /// paused" and Pause Sync becomes Resume Sync.
    var syncPaused = false
    let syncProgress: SyncProgress?
    let daemonError: String?
    let cliStoreError: String?
    let voicesPendingCount: Int
    /// "Loading history: N of M days" while a first-run backfill loads; nil hides it.
    var backfillLine: String?
    /// Transcription-model downloads, running or failed (#744).
    var modelDownloads: [TranscriptionModelProvisioner.Download] = []
    var retryModelDownloadAction: (TranscriptionModelProvisioner.ModelKey) -> Void = { _ in }
    /// Provider state and current quota rows, including empty/loading/error states.
    var planUsagePresentation: PlansMenuPresentation?
    var planUsageAction: () -> Void = {}
    var planUsageRefresh: (PlanUsageProvider) -> Void = { _ in }
    /// Version of a found, not yet installed update; nil hides the item
    /// (always nil for builds without an update channel).
    let updateVersion: String?
    let updateAction: () -> Void
    let syncNowAction: () -> Void
    /// Why the last Pause/Resume did not go through; nil hides the line.
    var syncPauseError: String?
    var pauseAction: () -> Void = {}
    var resumeAction: () -> Void = {}
    /// The launch's database compaction runs (#850): the daemon is stopped
    /// for it, so Sync Now is off.
    var compactionInProgress = false
    /// The "Run automation ▸" submenu; nil hides it (feature off, or no
    /// quick-run center yet).
    var runAutomationSections: [TrayRunAutomationMenu.Section]?
    var runAutomationAction: (Int64) -> Void = { _ in }
    var openAutomationsAction: () -> Void = {}
    /// Watchman's lines and Hand all running sessions to Watchman (D47: no
    /// Going to sleep item in phase 2); nil hides them.
    var watchman: TrayWatchmanSection?
    let quickCaptureAction: () -> Void
    let voicesAction: () -> Void
    let reviewVoicesAction: () -> Void
    let trainVoicesAction: () -> Void
    let openAction: () -> Void
    let settingsAction: () -> Void

    /// What the daemon is doing, not merely whether its process exists — the
    /// old line said "Syncing in background" whenever the process was alive,
    /// including the hours it spent between syncs or stuck inside one. The
    /// owner's pause wins over a cycle still finishing.
    static func statusText(
        isRunning: Bool, syncPaused: Bool = false, syncProgress: SyncProgress?, now: Date = Date()
    ) -> String {
        guard isRunning else { return "Sync daemon not running" }
        if syncPaused { return TowerText.syncPaused }
        guard let syncProgress, syncProgress.isSyncing(now: now) else {
            return "Daemon running · idle"
        }
        return "Syncing: \(syncProgress.summary)"
    }

    /// Pause Sync, or Resume Sync while the owner's pause holds.
    static func pauseTitle(syncPaused: Bool) -> String {
        syncPaused ? TowerText.resumeSync : TowerText.pauseSync
    }

    /// The tray's line for a model download: its progress, or why it failed.
    static func modelDownloadText(_ download: TranscriptionModelProvisioner.Download, now: Date = Date()) -> String {
        switch download.state {
        case .downloading:
            return download.progressLine(now: now) + " (one-time)"
        case let .failed(message):
            return "\(download.label) download failed: \(message)"
        }
    }

    var body: some View {
        Group {
            Text(Self.statusText(isRunning: isRunning, syncPaused: syncPaused, syncProgress: syncProgress))
            if let backfillLine {
                Text(backfillLine)
            }
            if let daemonError {
                Text("Daemon: \(daemonError)")
            }
            if let cliStoreError {
                Text("CLI store: \(cliStoreError)")
            }
            // One item per line: an NSMenu item carries a single title.
            if let planUsagePresentation {
                PlansTrayRows(model: planUsagePresentation, openPlans: planUsageAction, refresh: planUsageRefresh)
            }
            ForEach(modelDownloads) { download in
                Text(Self.modelDownloadText(download))
                if case .failed = download.state {
                    Button("Retry \(download.label) Download") { retryModelDownloadAction(download.key) }
                }
            }
            if let updateVersion {
                Divider()
                Button("Update to \(updateVersion) available…", action: updateAction)
            }
            Divider()
            // Off while paused too: the paused daemon ignores a trigger.
            Button("Sync Now", action: syncNowAction)
                .disabled(!isRunning || compactionInProgress || syncPaused)
            // Pausing stops sync only; the daemon, the Inbox and every write
            // keep running (mobile Inbox spec §3, mockup §8).
            Button(Self.pauseTitle(syncPaused: syncPaused), action: syncPaused ? resumeAction : pauseAction)
                .disabled(!isRunning || compactionInProgress)
            if let syncPauseError {
                Text(syncPauseError)
            }
            if let runAutomationSections {
                runAutomationMenu(runAutomationSections)
            }
            if let watchman {
                Divider()
                if let line = watchman.statusLine { Text(line) }
                ForEach(watchman.notes, id: \.self) { Text($0) }
                Button(WatchmanArmingCopy.trayHandAll, action: watchman.handAll).disabled(watchman.busy)
            }
            Divider()
            // Shows the global ⌃⌥D (`QuickCaptureHotKey`) beside the item (issue #288).
            Button("New Voice Idea", action: quickCaptureAction)
                .keyboardShortcut("d", modifiers: [.control, .option])
            Divider()
            if voicesPendingCount > 0 {
                Button("Voices to label (\(voicesPendingCount))", action: voicesAction)
            }
            Button("Review voices", action: reviewVoicesAction)
            Button("Train voices", action: trainVoicesAction)
            Divider()
            Button("Open Watchtower", action: openAction)
            Button("Settings…", action: settingsAction)
            Divider()
            Button("Quit Watchtower") {
                // Not NSApp.terminate directly: a presented sheet anywhere
                // makes SwiftUI veto termination before the delegate runs
                // (see TrayAppDelegate.requestQuit).
                TrayAppDelegate.requestQuit()
            }
        }
    }

    /// Grouped by workbench, then Personal (spec §12.7, mockup 7); a disabled
    /// or unreadable recipe is listed but not clickable.
    private func runAutomationMenu(_ sections: [TrayRunAutomationMenu.Section]) -> some View {
        Menu("Run automation") {
            ForEach(sections) { section in
                Section(section.title) {
                    ForEach(section.items) { item in
                        Button(item.label) { runAutomationAction(item.id) }
                            .disabled(!item.isActionable)
                    }
                }
            }
            Divider()
            Button("Open Automations…", action: openAutomationsAction)
        }
    }
}

/// The tray's Watchman part: its status line, what the last Hand all
/// running sessions left to say, and the item itself.
struct TrayWatchmanSection {
    let statusLine: String?
    let notes: [String]
    let busy: Bool
    let handAll: () -> Void
}
