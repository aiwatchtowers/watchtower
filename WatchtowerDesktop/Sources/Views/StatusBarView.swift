import SwiftUI
import GRDB
import WatchtowerCore

struct StatusBarView: View {
    @Environment(AppState.self) private var appState
    @State private var lastSync: String?
    @State private var stats: WorkspaceStats?
    @State private var backfillLine: String?
    @State private var refreshTask: Task<Void, Never>?
    @State private var refreshGate = ForegroundRefreshGate()
    @AppStorage(MacLoadBarSwitch.key) private var showsMacLoad = MacLoadBarSwitch.isOnByDefault

    /// The app's one `DaemonManager`, polled from `AppState.initialize()`
    /// for the tray too: this bar never starts or stops its poll (board #731).
    private var daemonManager: DaemonManager { appState.daemonManager }

    /// Nil while the saved `mac_load.enabled` is off.
    private var macLoad: MacLoadModel? { appState.sharedConfig.savedMacLoadEnabled ? appState.macLoad : nil }

    var body: some View {
        // A window too narrow for the whole bar loses the Mac's load, not what
        // was there before it. The viewer is on the bar that has the group:
        // one hidden for its width asks for nothing, one hidden by the
        // daemon's "off" still asks, and so comes back by itself.
        ViewThatFits(in: .horizontal) {
            if let macLoad {
                items(load: macLoad).macLoadViewer(.bar, of: macLoad, active: showsMacLoad)
            }
            items(load: nil)
        }
        .font(.caption)
        .foregroundStyle(.secondary)
        .padding(.horizontal, 12)
        .padding(.vertical, 6)
        .background(Color(.windowBackgroundColor))
        .onAppear {
            loadStats()
            // Every 30 s while a window is on screen; back on screen after
            // a skipped one, the stats load at once (board #731).
            refreshGate = ForegroundRefreshGate(isOnScreen: appState.uiVisibility.isOnScreen)
            refreshTask = Task {
                while !Task.isCancelled {
                    try? await Task.sleep(for: .seconds(30))
                    if refreshGate.tick() { loadStats() }
                }
            }
        }
        .onChange(of: appState.uiVisibility.isOnScreen) { _, onScreen in
            if refreshGate.setOnScreen(onScreen) { loadStats() }
        }
        .onDisappear {
            refreshTask?.cancel()
            refreshTask = nil
        }
    }

    private func items(load: MacLoadModel?) -> some View {
        HStack(spacing: 16) {
            // Daemon status
            HStack(spacing: 4) {
                Circle()
                    .fill(daemonManager.isRunning ? .green : .gray)
                    .frame(width: 6, height: 6)
                Text(daemonManager.isRunning ? "Daemon running" : "Daemon stopped")
            }

            Divider().frame(height: 12)

            // Last sync (click to open Usage)
            Group {
                if let lastSync {
                    Text("Synced \(TimeFormatting.relativeTime(from: lastSync))")
                } else {
                    Text("Never synced")
                }
            }
            .contentShape(Rectangle())
            .onTapGesture {
                appState.selectedDestination = .usage
            }

            if let backfillLine {
                Text(backfillLine)
                    .foregroundStyle(.tertiary)
            }

            Spacer()

            if let load { MacLoadBarGroup(model: load, open: appState.openMacLoad) }

            // Subscription plan limits — the menu bar's text, shown here even
            // when the menu bar toggle hides it; nil when the feature is off
            // or no provider has numbers. Click opens Usage → Plans.
            if let planLine = appState.planUsageCenter?.menuBarLabel(showText: true) {
                Button(action: openPlans) {
                    Text(planLine)
                        .monospacedDigit()
                        .lineLimit(1)
                }
                .buttonStyle(.plain)
                .help(PlansScreenCopy.open)

                Divider().frame(height: 12)
            }

            // Stats
            if let stats {
                HStack(spacing: 12) {
                    Label("\(stats.channelCount)", systemImage: "number")
                    Label("\(stats.userCount)", systemImage: "person.2")
                    Label(formatNumber(stats.messageCount), systemImage: "message")
                }
            }

            Divider().frame(height: 12)

            Text("v\(Constants.appVersion)")
                .foregroundStyle(.tertiary)
        }
    }

    private func loadStats() {
        guard let db = appState.databaseManager else { return }
        Task.detached {
            do {
                let (ws, st) = try await db.dbPool.read { db in
                    (try WorkspaceQueries.fetchWorkspace(db), try WorkspaceStats.fetch(db))
                }
                await MainActor.run {
                    lastSync = ws?.syncedAt
                    stats = st
                }
            } catch {
                // Status bar stats are decorative: a failed read keeps the last shown values.
                NSLog("StatusBarView: failed to load stats: %@", error.localizedDescription)
            }
            // Its own read, so a missing history_backfill table cannot blank
            // the stats; a failed read keeps the last line.
            do {
                let line = try await db.dbPool.read { BackfillProgress.line(try BackfillQueries.rows($0)) }
                await MainActor.run { backfillLine = line }
            } catch {
                NSLog("StatusBarView: failed to load backfill line: %@", error.localizedDescription)
            }
        }
    }

    private func openPlans() {
        appState.selectedDestination = .usage
        UserDefaults.standard.set(UsageView.Tab.plan.rawValue, forKey: UsageView.selectedTabKey)
    }

    private func formatNumber(_ n: Int) -> String {
        if n >= 1_000_000 { return String(format: "%.1fM", Double(n) / 1_000_000) }
        if n >= 1_000 { return String(format: "%.1fK", Double(n) / 1_000) }
        return "\(n)"
    }
}
