import SwiftUI
import UIKit

/// The four tabs (three tabs spec §1): the Inbox (Now merged in), Workbench, Chats and Apps — on iOS 26 the
/// detached round button beside the bar (`Tab(role: .search)`), before iOS 18 a plain fourth tab. Settings, the
/// Calendar, Recordings and Towers are Apps tiles.
struct RootTabView: View {
    enum Tab: String, CaseIterable, Identifiable {
        case inbox, workbench, chats, apps

        var id: Self { self }

        var title: String {
            switch self {
            case .inbox: InboxPhoneText.tabTitle
            case .workbench: "Workbench"
            case .chats: "Chats"
            case .apps: "Apps"
            }
        }

        var systemImage: String {
            switch self {
            case .inbox: "tray"
            case .workbench: "hammer"
            case .chats: "bubble.left.and.bubble.right"
            case .apps: "square.grid.2x2"
            }
        }

        /// The Inbox tab's badge, orange (set in `init`): what Now's Waiting for you lists for the hub on screen —
        /// open asks, pending permission requests and failed sessions to continue
        /// (`WorkbenchReplicaModel.waitingCount`, #1788) — plus the Inbox's folders' `waiting` (open approvals and
        /// rows that wait on the owner, `InboxCenter.badge`; ask #1349). 0 hides it. The other tabs carry none.
        /// The app icon's badge counts Now's things summed over every hub that can still answer them
        /// (`AppEnvironment.openAskTotal`), so with one Mac the tab badge is the icon's plus the Inbox's rows.
        func badge(waitingCount: Int, inboxWaiting: Int = 0) -> Int {
            switch self {
            case .inbox: waitingCount + inboxWaiting
            case .workbench, .chats, .apps: 0
            }
        }
    }

    @Environment(AppEnvironment.self) private var env
    @Environment(\.scenePhase) private var scenePhase

    /// Whether the environment's safety poll runs in `phase`: only while
    /// active. Inactive (Control Center, the app switcher, a call banner)
    /// pauses it like the background; the return fetches at once unless
    /// the last fetch is only seconds old (`AppEnvironment.setActive`).
    static func isActive(in phase: ScenePhase) -> Bool {
        phase == .active
    }

    /// The Chats tab's frame in the screenshot tour; nil reads the hub on screen.
    private let chatsShot: ChatsShot?
    /// The Inbox tab's frame in the screenshot tour; nil reads the hub on screen.
    private let inboxShot: InboxShot?
    /// The Apps tab's fixed calendar clock in the screenshot tour (`AppsView.calendarNow`); nil reads the tick.
    private let appsCalendarNow: Date?

    init(chatsShot: ChatsShot? = nil, inboxShot: InboxShot? = nil, appsCalendarNow: Date? = nil) {
        self.chatsShot = chatsShot
        self.inboxShot = inboxShot
        self.appsCalendarNow = appsCalendarNow
        Self.configureTabBarAppearance()
    }

    /// The Inbox tab's badge (Now's waiting count and the Inbox's waiting
    /// rows) is a waiting-for-you element, orange. `UITabBarItem.appearance().badgeColor` alone did not reach
    /// the iOS 26 tab bar in the review captures (it drew red), so every
    /// item layout of the tab bar's appearance carries the colour too.
    static func configureTabBarAppearance() {
        UITabBarItem.appearance().badgeColor = PhoneTone.waitingBadgeColor
        let appearance = UITabBarAppearance()
        appearance.configureWithDefaultBackground()
        for layout in [appearance.stackedLayoutAppearance, appearance.inlineLayoutAppearance, appearance.compactInlineLayoutAppearance] {
            layout.normal.badgeBackgroundColor = PhoneTone.waitingBadgeColor
            layout.selected.badgeBackgroundColor = PhoneTone.waitingBadgeColor
        }
        UITabBar.appearance().standardAppearance = appearance
        UITabBar.appearance().scrollEdgeAppearance = appearance
    }

    var body: some View {
        tabs
            // The one writer of `AppNavigation.columnMode` (iPhone Duo spec §1): measured whichever tab is selected.
            .measuresColumnMode()
        // A hub switch rebuilds the tabs, so every tab's stack starts at
        // its root (multi-hub spec §5.6). Only the tabs: the recorder's
        // cover and the REC bar below stay outside it, so the recorder
        // that owns the microphone or the screen (`env.recorder`, maybe
        // another hub's) stays on screen across the switch.
        .id(env.activeHubID)
        // "Session closed" over whatever tab and screen the owner lands on after a close (phone session close).
        .overlay(alignment: .bottom) { CloseToastOverlay() }
        // A minimized capture keeps a red bar above everything: tap to
        // return to the recorder.
        .safeAreaInset(edge: .top, spacing: 0) {
            if env.recorder.isCapturing, !env.recorder.isPresented {
                RecordingMiniBar()
            }
        }
        .fullScreenCover(isPresented: Binding(
            get: { env.recorder.isPresented },
            set: { presented in
                // A swipe-down only minimizes: the capture goes on.
                guard !presented else { return }
                if env.recorder.isCapturing {
                    env.recorder.minimize()
                } else {
                    env.recorder.close()
                }
            }
        )) {
            RecordingView()
        }
        // The safety poll pauses while the app is not active (a
        // recording's audio background mode must not keep it running) and
        // resumes on return. Read at launch too: a launch straight into the
        // background (a silent push) never starts the poll.
        .onChange(of: scenePhase, initial: true) {
            env.setActive(Self.isActive(in: scenePhase))
        }
    }

    /// iOS 18+: the `Tab` API, Apps in the search role's slot (iOS 26's detached round button, the last item before),
    /// read "Apps" by VoiceOver. iOS 17: four `.tabItem`s.
    @ViewBuilder private var tabs: some View {
        @Bindable var navigation = env.navigation
        if #available(iOS 18, *) {
            TabView(selection: $navigation.tab) {
                ForEach(Tab.allCases.filter { $0 != .apps }) { tab in
                    SwiftUI.Tab(tab.title, systemImage: tab.systemImage, value: tab) {
                        content(for: tab)
                    }
                    .badge(badge(of: tab))
                }
                SwiftUI.Tab(value: Tab.apps, role: .search) {
                    content(for: .apps)
                } label: {
                    Label(Tab.apps.title, systemImage: Tab.apps.systemImage)
                }
                .accessibilityLabel(Text(Tab.apps.title))
            }
        } else {
            TabView(selection: $navigation.tab) {
                ForEach(Tab.allCases) { tab in
                    content(for: tab)
                        .tabItem { Label(tab.title, systemImage: tab.systemImage) }
                        .badge(badge(of: tab))
                        .tag(tab)
                }
            }
        }
    }

    private func badge(of tab: Tab) -> Int {
        tab.badge(waitingCount: env.workbenchReplica.waitingCount, inboxWaiting: inboxBadge)
    }

    /// The Inbox's waiting count while the hub the tab reads (the hub on screen, or the holder side of its
    /// workspace) publishes the Inbox.
    private var inboxBadge: Int {
        if let inboxShot { return inboxShot.center.badge(capability: inboxShot.inputs.capability) }
        let heartbeat = env.inboxSession.workbenchReplica.snapshot.heartbeat
        return env.inbox.badge(capability: heartbeat == nil ? InboxCapability.on : heartbeat?.capabilities?.inbox)
    }

    /// A tab's screens, with the host of its typed sheets above its columns (`tabSheetHost`): a fold that builds the
    /// columns again keeps an open sheet and its text (iPhone Duo spec §7, A3).
    private func content(for tab: Tab) -> some View {
        Group {
            switch tab {
            case .inbox:
                InboxTabView(shot: inboxShot)
            case .workbench:
                WorkbenchListView()
            case .chats:
                ChatsTabView(shot: chatsShot)
            case .apps:
                AppsView(calendarNow: appsCalendarNow)
            }
        }
        .tabSheetHost(tab)
    }
}
