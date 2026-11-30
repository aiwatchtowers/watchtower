import SwiftUI

/// The Apps tab (three tabs spec §3): its own stack, the header row (§4), a link per tile — Calendar, Recordings, Towers, Settings — and
/// every screen they push: the agenda's event and recap, Settings → Towers → a hub.
struct AppsView: View {
    @Environment(AppEnvironment.self) private var env

    var body: some View {
        @Bindable var navigation = env.navigation
        NavigationStack(path: $navigation.appsPath) {
            List(AppsRoute.allCases, id: \.self) { route in
                NavigationLink(value: route) {
                    Label(Self.title(of: route), systemImage: Self.systemImage(of: route))
                }
            }
            // The header row over the content, on the content's background: the content scrolls under it.
            .safeAreaInset(edge: .top, spacing: 0) {
                TimelineView(.periodic(from: .now, by: 30)) { context in
                    TabHeaderRow(now: context.date, showsFreshness: false)
                }
                .padding(.horizontal, Spacing.large)
                .background(Color(.systemGroupedBackground))
            }
            .tabRoot()
            .hubSwitcher()
            .navigationDestination(for: AppsRoute.self) { route in
                switch route {
                case .calendar: AgendaScreen()
                case .recordings: RecordingsListView()
                case .macs: MacsView()
                case .settings: SettingsView()
                }
            }
            .navigationDestination(for: MacDetailRoute.self) { MacDetailView(hubID: $0.hubID) }
            // The agenda's Recordings button, its events, and an event's Open recap.
            .navigationDestination(for: CalendarRoute.self) { NowStackDestination(screen: .calendar($0), replica: env.workbenchReplica) }
            .navigationDestination(for: String.self) { NowStackDestination(screen: .event($0), replica: env.workbenchReplica) }
        }
    }

    private static func title(of route: AppsRoute) -> String {
        switch route {
        case .calendar: "Calendar"
        case .recordings: RecordingsListModel.screenTitle
        case .macs: "Towers"
        case .settings: "Settings"
        }
    }

    private static func systemImage(of route: AppsRoute) -> String {
        switch route {
        case .calendar: "calendar"
        case .recordings: "waveform"
        case .macs: "desktopcomputer"
        case .settings: "gearshape"
        }
    }
}
