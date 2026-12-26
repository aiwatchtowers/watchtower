import Observation
import SwiftUI

/// A calendar screen: pushed on the Apps stack from the agenda, and on the Inbox stack from the next-meeting row.
enum CalendarRoute: Hashable {
    case event(String)
    case recordings
    /// The recap and transcript of one `meeting_transcript`.
    case recap(Int)
}

/// Settings → Towers → one hub's screen, pushed on the Apps stack (the Chats tab's Switch to Relay…).
struct MacDetailRoute: Hashable {
    let hubID: String
}

/// An Apps tile's screen, pushed on the Apps stack (three tabs spec §3), in the tiles' order.
enum AppsRoute: Hashable, CaseIterable {
    case calendar, recordings, macs, settings, usage
}

/// The Usage screen pushed on the Inbox stack from the usage line (the Apps tile pushes `AppsRoute.usage`).
struct UsageRoute: Hashable {}

/// The selected tab and each tab's stack, owned by `AppEnvironment` so a
/// screen outside the tab (the recorder's "See recordings") can route.
@MainActor
@Observable
final class AppNavigation {
    /// The tab at launch: the Inbox. Nothing persists it.
    var tab: RootTabView.Tab = .inbox
    /// The Chats tab's stack: a conversation, a new chat.
    var chatsPath: [ChatRoute] = []
    /// The Inbox tab's stack: its own screens (`InboxRoute`: a folder, a card, a row's detail, Not delivered) and
    /// the ones Now's stack pushed (`NowStackScreen`: an ask, a session, an event, a recap).
    var inboxPath = NavigationPath()
    /// The Apps tab's stack: a tile's screen (`AppsRoute`) and what it pushes.
    var appsPath = NavigationPath()
    /// The Workbench tab's stack: a tapped alert pushes its screen here.
    /// Once it is shallower than the alert's screen, that screen is gone for good: a different screen later at the
    /// same depth must not stand in for it.
    var workbenchPath = NavigationPath() {
        didSet {
            if let openedAlert, workbenchPath.count < openedAlert.depth { self.openedAlert = nil }
        }
    }
    /// The screen the last alert tap pushed and the stack depth right after, so an alert for the screen still on
    /// top is not shown again (`AlertDestination.foregroundOptions`).
    private(set) var openedAlert: (destination: AlertDestination, depth: Int)?
    /// The workchat or ask form on screen, however it was opened: the screen sets it when it appears and clears it
    /// when it goes (covered, popped or another tab).
    private(set) var visibleAlertScreen: AlertDestination?

    /// The alert screen on top: the visible workchat or ask form, else the screen the last alert tap pushed while it
    /// is still the top of the Workbench tab. A session screen on top that is not an alert screen (the Watchman chat,
    /// no permission card) is not one, even when an alert tap pushed it.
    var alertOnScreen: AlertDestination? {
        if let visibleAlertScreen { return visibleAlertScreen }
        guard visibleSessionScreen == nil else { return nil }
        guard tab == .workbench, let openedAlert, workbenchPath.count == openedAlert.depth else { return nil }
        return openedAlert.destination
    }

    /// The session screen on top, in either mode (workchat or Watchman chat), however it was opened. Unlike
    /// `visibleAlertScreen` it does not quiet the session's alerts: the Watchman chat draws no permission card, so a
    /// permission request for it still needs its banner. The workbench list reads it so it does not push the same
    /// session a second time (`WorkbenchView.opensForClose`).
    private(set) var visibleSessionScreen: AlertDestination?

    /// The session screen on top for the close double-push guard: the one that says so, else the alert screen.
    var sessionScreenOnTop: AlertDestination? { visibleSessionScreen ?? alertOnScreen }

    func sessionScreenAppeared(_ screen: AlertDestination) {
        visibleSessionScreen = screen
    }

    /// Clears only its own screen, as `screenDisappeared`.
    func sessionScreenDisappeared(_ screen: AlertDestination) {
        if visibleSessionScreen == screen { visibleSessionScreen = nil }
    }

    func screenAppeared(_ screen: AlertDestination) {
        visibleAlertScreen = screen
    }

    /// Clears only its own screen: the next screen's appear can land before the covered one's disappear.
    func screenDisappeared(_ screen: AlertDestination) {
        if visibleAlertScreen == screen { visibleAlertScreen = nil }
    }

    /// Selects the Workbench tab and pushes the destination on its stack, from the root. A chat opens on the Chats
    /// tab and a notice on the tab its deeplink names (`NoticeTab.route`).
    func show(_ destination: AlertDestination) {
        if case let .chat(_, conversationID) = destination {
            show(conversation: conversationID)
            return
        }
        if case let .notice(_, deeplink) = destination {
            show(notice: deeplink)
            return
        }
        tab = .workbench
        workbenchPath = NavigationPath()
        switch destination {
        case let .ask(_, askID): workbenchPath.append(AskRoute(id: askID))
        case let .session(_, sessionID): workbenchPath.append(SessionRoute(id: sessionID))
        case .chat, .notice: break
        }
        openedAlert = (destination, workbenchPath.count)
    }

    /// A tapped notice: its tab at the root, and on the Apps tab its tile's screen on the root. No alert screen is
    /// recorded: a notice has none, so a later one is never quieted as "already on screen".
    private func show(notice deeplink: String) {
        let route = NoticeTab.route(deeplink)
        tab = route.tab
        switch route.tab {
        case .apps: appsPath = route.apps.map { NavigationPath([$0]) } ?? NavigationPath()
        case .inbox: inboxPath = NavigationPath()
        case .workbench: workbenchPath = NavigationPath()
        case .chats: chatsPath = []
        }
    }

    /// The Chats tab with one conversation on top, from the root (a chat push, a search hit); `messageID` is the
    /// message to scroll to.
    func show(conversation id: Int64, messageID: Int64? = nil) {
        tab = .chats
        chatsPath = [ChatRoute(id: id, messageID: messageID)]
    }

    /// The Apps stack at Settings → Towers, then this hub's screen when `detail` (`MacsView.opensDetail`): the
    /// Chats tab's Switch to Relay… (mockup 1e), a refused Mac's row in the Inbox.
    func showTowerSettings(hubID: String, detail: Bool) {
        tab = .apps
        var path = NavigationPath()
        path.append(AppsRoute.settings)
        path.append(AppsRoute.macs)
        if detail { path.append(MacDetailRoute(hubID: hubID)) }
        appsPath = path
    }

    /// The Apps tab with the Recordings list on top: one list, never a
    /// stack of them.
    func showRecordings() {
        tab = .apps
        appsPath = NavigationPath([AppsRoute.recordings])
    }

    /// The Inbox stack back at its root: the tab moved to another hub's Inbox (`AppEnvironment.applyRoles`).
    func resetInbox() {
        inboxPath = NavigationPath()
    }

    /// Counts `showSessions`: a workbench screen already on the stack goes to its Sessions.
    private(set) var sessionsAsked = 0

    /// The Workbench tab with one workbench's sessions on top.
    func showSessions(workbenchID: Int64) {
        tab = .workbench
        workbenchPath = NavigationPath([WorkbenchRoute(id: workbenchID)])
        sessionsAsked += 1
    }

    /// Every stack this object owns back at its root, the tab kept: a hub
    /// switch (multi-hub spec §5.6), which also rebuilds the tab tree.
    func resetStacks() {
        chatsPath = []
        inboxPath = NavigationPath()
        appsPath = NavigationPath()
        workbenchPath = NavigationPath()
        openedAlert = nil
        visibleAlertScreen = nil
        visibleSessionScreen = nil
    }
}
