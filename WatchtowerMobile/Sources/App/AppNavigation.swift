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

/// One of the four tabs, as `AppNavigation` and the column layout name it.
typealias AppTab = RootTabView.Tab

/// The selected tab and each tab's stack, owned by `AppEnvironment` so a
/// screen outside the tab (the recorder's "See recordings") can route.
@MainActor
@Observable
final class AppNavigation {
    /// The tab at launch: the Inbox. Nothing persists it.
    var tab: RootTabView.Tab = .inbox
    /// The Chats tab's stack: a conversation, a new chat.
    var chatsPath: [ChatRoute] = []
    /// Each New chat gets a screen of its own (`chatScreenKey`): bumped whenever `open` shows `ChatRoute.new`, so a
    /// second New chat at the same depth builds a fresh composer. Nothing persists it.
    private(set) var newChatGeneration = 0
    /// The new chat whose first send saved it (`adoptNewChat`): its route now names the conversation, and its screen
    /// keeps the key it was built under, so the live composer stays.
    private var adoptedNewChat: (id: Int64, generation: Int)?
    /// The Inbox tab's stack: its own screens (`InboxRoute`: a folder, a card, a row's detail, Not delivered) and
    /// the ones Now's stack pushed (`NowStackScreen`: an ask, a session, an event, a recap).
    var inboxPath = NavigationPath() {
        didSet { if inboxPath.isEmpty { inboxOpened = nil } }
    }
    /// The route `open` put on the Inbox stack, kept beside the opaque path so the list column can mark its row
    /// (iPhone Duo spec §5); gone once the path is empty.
    private(set) var inboxOpened: AnyHashable?
    /// The Apps tab's stack: a tile's screen (`AppsRoute`) and what it pushes.
    var appsPath = NavigationPath()
    /// The Workbench tab's stack: a tapped alert pushes its screen here.
    /// Once the alert's screen is no longer at its place in the detail part (popped, or replaced by `open`), that
    /// screen is gone for good: a different screen later at the same depth must not stand in for it.
    var workbenchPath: [WorkbenchScreen] = [] {
        didSet {
            if let openedAlert, !alertScreenStands(openedAlert) { self.openedAlert = nil }
        }
    }

    /// The Workbench's list column (iPhone Duo spec §2): the workbench at the bottom of the path, or nothing.
    /// Back to the list (`[]`) and the same workbench written again keep the detail; another workbench empties it.
    /// A screen pushed above the workbench in the list column goes to the detail.
    var workbenchListPath: [WorkbenchScreen] {
        get { workbenchPath.first.map { $0.isWorkbench ? [$0] : [] } ?? [] }
        set {
            var screens = newValue[...]
            let workbench = screens.first?.isWorkbench == true ? screens.removeFirst() : nil
            let rest: [WorkbenchScreen]
            if !screens.isEmpty {
                rest = Array(screens)
            } else if workbench == nil || workbench == workbenchListPath.first {
                rest = workbenchDetailPath
            } else {
                rest = []
            }
            let path = (workbench.map { [$0] } ?? []) + rest
            if path != workbenchPath { workbenchPath = path }
        }
    }

    /// The Workbench's detail column: the path above the workbench. Written, it keeps the workbench read at that
    /// moment, so a pop that lands after the list column changed cannot bring back the old one.
    var workbenchDetailPath: [WorkbenchScreen] {
        get { workbenchListPath.isEmpty ? workbenchPath : Array(workbenchPath.dropFirst()) }
        set {
            let path = workbenchListPath + newValue
            if path != workbenchPath { workbenchPath = path }
        }
    }

    /// The tabs whose list is shown over the opened item in `.overlay` (iPhone Duo spec §1): "Show list" adds the
    /// tab, the backdrop and `open` remove it. Nothing persists it.
    var listOverlay: Set<AppTab> = []

    /// The alert the last alert tap opened, the screen it pushed and the depth of the Workbench's detail right
    /// after, so an alert for the screen still on top is not shown again (`AlertDestination.foregroundOptions`).
    /// The detail's depth, not the whole path's: "‹" back to the workbench list keeps the screen on the right.
    private(set) var openedAlert: (destination: AlertDestination, depth: Int, screen: WorkbenchScreen?)?
    /// The workchat or ask form on screen, however it was opened: the screen sets it when it appears and clears it
    /// when it goes (covered, popped or another tab).
    private(set) var visibleAlertScreen: AlertDestination?

    /// The alert screen on top: the visible workchat or ask form, else the screen the last alert tap pushed while it
    /// is still the top of the Workbench tab. A session screen on top that is not an alert screen (the Watchman chat,
    /// no permission card) is not one, even when an alert tap pushed it.
    var alertOnScreen: AlertDestination? {
        if let visibleAlertScreen { return visibleAlertScreen }
        guard visibleSessionScreen == nil else { return nil }
        guard tab == .workbench, let openedAlert, workbenchDetailPath.count == openedAlert.depth else { return nil }
        return openedAlert.destination
    }

    /// Whether the alert's screen is still where the tap put it: the detail at least that deep, with that screen at
    /// that depth (a screen pushed over it keeps it; a pop below it or another screen in its place does not).
    private func alertScreenStands(_ alert: (destination: AlertDestination, depth: Int, screen: WorkbenchScreen?)) -> Bool {
        let detail = workbenchDetailPath
        guard detail.count >= alert.depth else { return false }
        return alert.depth == 0 || detail[alert.depth - 1] == alert.screen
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
        listOverlay.remove(.workbench)
        switch destination {
        case let .ask(_, askID): workbenchPath = [.ask(AskRoute(id: askID))]
        case let .session(_, sessionID): workbenchPath = [.session(SessionRoute(id: sessionID))]
        case .chat, .notice: workbenchPath = []
        }
        openedAlert = (destination, workbenchDetailPath.count, workbenchDetailPath.last)
    }

    /// Opens `route` as the tab's detail, from a row in its list column (`RouteLink`, iPhone Duo spec §3): the
    /// detail is replaced, not pushed on, and the tab's list overlay closes. On the Workbench a workbench goes to
    /// the list column and any other screen above it; a route the tab does not show changes nothing, and so does
    /// the Apps tab, which has no list column.
    func open(_ route: some Hashable, in tab: AppTab) {
        listOverlay.remove(tab)
        switch tab {
        case .inbox:
            inboxPath = NavigationPath([route])
            inboxOpened = AnyHashable(route)
        case .chats:
            guard let chat = route as? ChatRoute else { return }
            if chat.isNew {
                newChatGeneration += 1
                adoptedNewChat = nil
            }
            chatsPath = [chat]
        case .workbench:
            guard let screen = WorkbenchScreen(route) else { return }
            if screen.isWorkbench {
                workbenchListPath = [screen]
            } else {
                workbenchDetailPath = [screen]
            }
        case .apps:
            break
        }
    }

    /// The Inbox detail's first screen appeared (`InboxTabView`): a push from the root in `.stack` (a row's link, a
    /// swipe's Open) records its route as `open` does, so after a fold its row is marked and scrolled to (iPhone Duo
    /// spec §5, review I1). A screen deeper than the first changes nothing.
    func noteInboxRoot(_ route: some Hashable) {
        guard inboxPath.count == 1 else { return }
        let opened = AnyHashable(route)
        if inboxOpened != opened { inboxOpened = opened }
    }

    /// The identity of a chat screen on the Chats stack (`ChatsTabView.chatScreen`, #3457): the conversation's id;
    /// a New chat's generation, so each New chat is a fresh screen; and that same generation for the conversation a
    /// new chat became (`adoptNewChat`), so its first send does not rebuild the composer it was typed in.
    func chatScreenKey(_ route: ChatRoute) -> AnyHashable {
        if route.isNew { return AnyHashable("new-\(newChatGeneration)") }
        if let adoptedNewChat, adoptedNewChat.id == route.id { return AnyHashable("new-\(adoptedNewChat.generation)") }
        return AnyHashable(route.id)
    }

    /// A new chat's first send saved it as conversation `id` (review C2): the Chats stack's `.new` becomes that
    /// conversation's route, so its row is marked, a fold reopens the saved chat and the next New chat opens a fresh
    /// one. The screen stays (`chatScreenKey`). A stack no longer at a new chat changes nothing, and neither does the
    /// save of an earlier New chat than the one shown (`generation`, the send's `ChatsCenter.onNewChatCreated` token;
    /// nil is the one shown).
    func adoptNewChat(_ id: Int64, generation: Int? = nil) {
        guard chatsPath.first?.isNew == true, (generation ?? newChatGeneration) == newChatGeneration else { return }
        adoptedNewChat = (id, newChatGeneration)
        chatsPath[0] = ChatRoute(id: id)
    }

    /// Whether `route` is what the tab's detail shows from its list (the row to mark, iPhone Duo spec §5): the
    /// Inbox's last opened route, the Chats' first conversation (by id: a search hit also names a message), the
    /// Workbench's workbench or first detail screen. The Apps tab has no list column.
    func isOpen(_ route: some Hashable, in tab: AppTab) -> Bool {
        switch tab {
        case .inbox:
            return inboxOpened == AnyHashable(route)
        case .chats:
            guard let chat = route as? ChatRoute, let first = chatsPath.first else { return false }
            return chat.id == first.id
        case .workbench:
            guard let screen = WorkbenchScreen(route) else { return false }
            return (screen.isWorkbench ? workbenchListPath.first : workbenchDetailPath.first) == screen
        case .apps:
            return false
        }
    }

    /// A tapped notice: its tab at the root, and on the Apps tab its tile's screen on the root. No alert screen is
    /// recorded: a notice has none, so a later one is never quieted as "already on screen".
    private func show(notice deeplink: String) {
        let route = NoticeTab.route(deeplink)
        tab = route.tab
        listOverlay.remove(route.tab)
        switch route.tab {
        case .apps: appsPath = route.apps.map { NavigationPath([$0]) } ?? NavigationPath()
        case .inbox: inboxPath = NavigationPath()
        case .workbench: workbenchPath = []
        case .chats: chatsPath = []
        }
    }

    /// The Chats tab with one conversation on top, from the root (a chat push, a search hit); `messageID` is the
    /// message to scroll to.
    func show(conversation id: Int64, messageID: Int64? = nil) {
        tab = .chats
        listOverlay.remove(.chats)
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

    /// Every stack this object owns back at its root, the tab kept: a hub
    /// switch (multi-hub spec §5.6), which also rebuilds the tab tree.
    func resetStacks() {
        chatsPath = []
        adoptedNewChat = nil
        inboxPath = NavigationPath()
        appsPath = NavigationPath()
        workbenchPath = []
        listOverlay = []
        openedAlert = nil
        visibleAlertScreen = nil
        visibleSessionScreen = nil
    }
}
