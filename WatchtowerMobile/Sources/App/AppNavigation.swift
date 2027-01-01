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
    private var newChatGeneration = 0
    /// The new chat whose first send saved it (`adoptNewChat`): its route now names the conversation, and its screen
    /// keeps the key it was built under, so the live composer stays.
    private var adoptedNewChat: (id: Int64, generation: Int)?
    /// The Inbox tab's stack: its own screens (`InboxRoute`: a folder, a card, a row's detail, Not delivered) and
    /// the ones Now's stack pushed (`NowStackScreen`: an ask, a session, an event, a recap).
    var inboxPath = NavigationPath() {
        didSet {
            if inboxPath.isEmpty { inboxOpened = nil }
            if !localPushes.isEmpty || !goalsOnScreen.isEmpty || sheet[.inbox] != nil { pruneLocalPushes() }
        }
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
            // The pushes and the sheet first: a start form that closed with its workbench lets its run go too.
            if !localPushes.isEmpty || !goalsOnScreen.isEmpty || sheet[.workbench] != nil { pruneLocalPushes() }
            forgetClosedWorkbench()
            closeCoveredConfirmation(over: oldValue)
        }
    }

    /// The sheet that takes typed text open on each tab (iPhone Duo spec §7, A3), presented by the tab's
    /// `tabSheetHost` above its columns, so a fold that builds the columns again keeps it and its text. Written by
    /// the screens that open one (`present`), the host (a close) and `resetStacks`; all on the main actor, the last
    /// write wins. In memory only, like the paths. A sheet closes with its opener: once the tab's path it was opened
    /// on no longer stands (`sheetBases`, the rule of `localPushes`), once a local push it was opened inside is
    /// popped (`sheetOwners`), an alert tap (`show`) or an Inbox reset. A sheet that goes by any of these ways closes
    /// its model's side too (`TabSheet.left`), so a start form is not presented again by its run's next tap.
    var sheet: [AppTab: TabSheet] = [:] {
        didSet {
            sheetBases = sheetBases.filter { sheet[$0.key] != nil }
            sheetOwners = sheetOwners.filter { sheet[$0.key] != nil }
            for (tab, old) in oldValue where sheet[tab]?.id != old.id { old.left() }
        }
    }
    /// The tab's path when its sheet was presented (`present`).
    @ObservationIgnored private var sheetBases: [AppTab: LocalPushEntry.Base] = [:]
    /// The local pushes the screen that presented the tab's sheet sat in (`present(_:in:scope:)`): once one of them
    /// is popped (its own Back, an alert tap's `dismissesOwnPushes`, a prune), the sheet closes with its opener.
    @ObservationIgnored private var sheetOwners: [AppTab: Set<LocalPushKey>] = [:]

    /// Each session's workchat draft and each target's comment draft, kept here and not in the screen's `@State`, so
    /// a fold that builds the screen again keeps the typed text and the staged images (iPhone Duo spec §7). Written
    /// by those screens only; dropped by a hub switch (`resetStacks`), whose ids are another hub's.
    @ObservationIgnored private var workchatDrafts: [Int64: WorkchatDraft] = [:]
    var commentDrafts: [Int64: TargetCommentDraft] = [:]

    /// `sessionID`'s workchat draft, made the first time.
    func workchatDraft(_ sessionID: Int64) -> WorkchatDraft {
        if let draft = workchatDrafts[sessionID] { return draft }
        let draft = WorkchatDraft()
        workchatDrafts[sessionID] = draft
        return draft
    }

    /// The screens a screen pushed itself (`navigationDestination(item:)`), kept here and not in the
    /// screen's `@State`, so a fold that builds the stack again pushes them again (iPhone Duo spec §7, A3). Each is
    /// dropped once the path under it changes (`pruneLocalPushes`). In memory only, like the paths.
    private(set) var localPushes: [LocalPushKey: LocalPushEntry] = [:] {
        didSet {
            for (tab, owners) in sheetOwners where owners.contains(where: { localPushes[$0] == nil }) { dismissSheet(in: tab) }
            guard !goalsOnScreen.isEmpty else { return }
            // A session screen inside a push that went, or that shows another screen now, is gone with its goal.
            let gone = oldValue.filter { localPushes[$0.key]?.value != $0.value.value }.keys
            let kept = goalsOnScreen.filter { goal, _ in !gone.contains { goal.isInside($0) } }
            if kept.count != goalsOnScreen.count { goalsOnScreen = kept }
        }
    }

    /// The goal each open session screen shows in its Watchman view, by the screen's place (`GoalOnScreen.key`): when
    /// another session becomes the goal's umbrella, the screen goes on showing the goal through that one
    /// (`SessionScreenContent.followedSession`). Kept here so a fold keeps it; dropped with the path or the push under
    /// it, like `localPushes`, and by a tap that asks for the session itself (`forgetFollowedGoal`).
    private(set) var goalsOnScreen: [LocalPushKey: LocalPushEntry] = [:]

    /// The Automations segment's run of each workbench (its confirmation, start form and line under the rows), kept
    /// here so a fold that builds the segment again keeps the start form's sheet and what its Run does. Not
    /// observed: the segment adds its run while its body is built (`automationRun`), and watches the run itself.
    /// Dropped with its workbench (`forgetClosedWorkbench`, so a reopened one shows no old line), when the hub's
    /// session is replaced (`forgetAutomationRuns`: the run holds that session's replica and writer) and on a hub
    /// switch (`resetStacks`).
    @ObservationIgnored private(set) var automationRuns: [Int64: AutomationRunModel] = [:]

    /// `workbenchID`'s run, made by `make` the first time.
    func automationRun(_ workbenchID: Int64, make: () -> AutomationRunModel) -> AutomationRunModel {
        if let run = automationRuns[workbenchID] { return run }
        let run = make()
        automationRuns[workbenchID] = run
        return run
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

    /// The layout the tabs are drawn in, measured once above the tab view (`measuresColumnMode`, its one writer), so
    /// it follows the window whichever tab is selected; `.stack` until it measured. An alert tap reads it: in two
    /// columns it keeps the Workbench's list column.
    var columnMode: ColumnMode = .stack {
        didSet { if columnMode != oldValue { layoutRevision += 1 } }
    }
    /// Bumped on every change of `columnMode`: a board built again compares it with the one it last showed in
    /// (`BoardMemory.revision`), so a fold and back (columns → overlay → columns, or through the one stack) still
    /// counts as a rebuild though the mode is the same again.
    private(set) var layoutRevision = 0

    /// The segment the opened workbench shows (Sessions, Board, Automations), so a fold that builds the list column
    /// again opens it where it was. In memory only, like the paths. Written by that workbench's `WorkbenchView` on
    /// the path (a segment tap) and by `showSessions` (a start's Show sessions opens it on Sessions); both run on the
    /// main actor, the last write wins. Forgotten once the workbench leaves the path (back to the list, another workbench, an alert tap on
    /// an iPhone): reopened, a workbench opens on Sessions, as on an iPhone today.
    var workbenchSegments: [Int64: WorkbenchView.Segment] = [:] {
        didSet {
            // Leaving Automations closes its Run confirmation: left set, it would come back with the segment (final
            // review F4). A fold builds the segment again without a write here, so it keeps the dialog.
            for (id, run) in automationRuns where oldValue[id] == .automations && workbenchSegments[id] != .automations {
                run.flow.confirming = nil
            }
        }
    }
    /// The opened workbench's board filter and search, kept and forgotten as `workbenchSegments`, and also dropped
    /// when the owner leaves its Board segment. Written by its `BoardView` (the filter, search and column mode) and
    /// cleared by its `WorkbenchView` (a segment change); both run on the main actor, so the last write wins.
    var workbenchBoards: [Int64: BoardMemory] = [:]

    /// Bumped by an alert tap (`show(_:)`): the Workbench screens close the screens they pushed themselves
    /// (`navigationDestination(item:)`, `dismissesOwnPushes`), so the alert's screen is the one on top.
    private(set) var ownPushDismissals = 0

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

    /// Drops the segment, board memory and Automations run of every workbench but the one the path opens. A run
    /// whose start form is still the tab's open sheet stays: the sheet's Run and close reach it.
    private func forgetClosedWorkbench() {
        let opened: Int64? = if case let .workbench(route)? = workbenchPath.first { route.id } else { nil }
        if workbenchSegments.keys.contains(where: { $0 != opened }) { workbenchSegments = workbenchSegments.filter { $0.key == opened } }
        if workbenchBoards.keys.contains(where: { $0 != opened }) { workbenchBoards = workbenchBoards.filter { $0.key == opened } }
        if automationRuns.keys.contains(where: { $0 != opened }) {
            let shown: AutomationRunModel? = if case let .startForm(_, .automations(run))? = sheet[.workbench] { run } else { nil }
            automationRuns = automationRuns.filter { $0.key == opened || $0.value === shown }
        }
    }

    /// A push over the opened workbench in one stack (a row's link, the close queue's next session) covers its
    /// Automations segment: its Run confirmation closes, or it would come back over the list on Back (final review
    /// round 3). A fold writes no path, so it keeps the dialog; in two columns the list stays beside the detail.
    private func closeCoveredConfirmation(over old: [WorkbenchScreen]) {
        guard columnMode == .stack, workbenchPath.count > max(old.count, 1),
              case let .workbench(route)? = workbenchPath.first else { return }
        automationRuns[route.id]?.flow.confirming = nil
    }

    /// Drops every Automations run, and a start form one of them has open: the hub's session was replaced under the
    /// same hub (a route move), so their replica and writer are the closed session's (`AppEnvironment.add`).
    func forgetAutomationRuns() {
        for (tab, open) in sheet {
            if case .startForm(_, .automations) = open { dismissSheet(in: tab) }
        }
        automationRuns = [:]
    }

    /// Whether the alert's screen is still where the tap put it: the detail at least that deep, with that screen at
    /// that depth (a screen pushed over it keeps it; a pop below it or another screen in its place does not).
    private func alertScreenStands(_ alert: (destination: AlertDestination, depth: Int, screen: WorkbenchScreen?)) -> Bool {
        let detail = workbenchDetailPath
        guard detail.count >= alert.depth else { return false }
        return alert.depth == 0 || detail[alert.depth - 1] == alert.screen
    }

    /// The session screen on top, in either mode (workchat or Watchman) or its Watchman chat, however it was opened.
    /// Unlike `visibleAlertScreen` it does not quiet the session's alerts: the Watchman screens draw no permission
    /// card, so a permission request still needs its banner. The workbench list reads it so it does not push the same
    /// session a second time (`WorkbenchView.opensForClose`).
    private(set) var visibleSessionScreen: AlertDestination?
    /// Which of the session's screens reported it: SwiftUI orders the one appearing and the one leaving either way.
    private var sessionScreenOwner = ""

    /// The session screen on top for the close double-push guard: the one that says so, else the alert screen.
    var sessionScreenOnTop: AlertDestination? { visibleSessionScreen ?? alertOnScreen }

    func sessionScreenAppeared(_ screen: AlertDestination, by owner: String = "session") {
        visibleSessionScreen = screen
        sessionScreenOwner = owner
    }

    /// Clears only its own screen, as `screenDisappeared`: not the session's other screen that is on top now.
    func sessionScreenDisappeared(_ screen: AlertDestination, by owner: String = "session") {
        if visibleSessionScreen == screen, sessionScreenOwner == owner { visibleSessionScreen = nil }
    }

    /// The screen that reported `old` shows `new` in the same place (the goal's next umbrella).
    func sessionScreenMoved(from old: AlertDestination, to new: AlertDestination, by owner: String) {
        if visibleSessionScreen == old, sessionScreenOwner == owner { visibleSessionScreen = new }
    }

    func screenAppeared(_ screen: AlertDestination) {
        visibleAlertScreen = screen
    }

    /// Clears only its own screen: the next screen's appear can land before the covered one's disappear.
    func screenDisappeared(_ screen: AlertDestination) {
        if visibleAlertScreen == screen { visibleAlertScreen = nil }
    }

    /// Selects the Workbench tab and opens the destination's screen on top of it. A chat opens on the Chats tab and a
    /// notice on the tab its deeplink names (`NoticeTab.route`). On an iPhone (`.stack`) the screen is the whole path.
    /// In `.overlay` and `.columns` it is pushed on top of the detail, unless the detail's top screen is already it:
    /// the workbench in the list column and what the detail showed stay under it (iPhone Duo spec §4), as a close
    /// result is pushed. Either way the screens the Workbench's screens pushed themselves close first
    /// (`ownPushDismissals`), so the requested screen is the visible one, never a second copy under a local one.
    func show(_ destination: AlertDestination) {
        if case let .session(_, sessionID) = destination { forgetFollowedGoal(of: sessionID, in: .workbench) }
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
        let screen: WorkbenchScreen
        switch destination {
        case let .ask(_, askID): screen = .ask(AskRoute(id: askID))
        case let .session(_, sessionID): screen = .session(SessionRoute(id: sessionID))
        case .chat, .notice: return
        }
        // A sheet whose opener the new path drops closes with it (`pruneLocalPushes`): in one stack the alert's
        // screen replaces the list; in two columns the list that opened it stays.
        ownPushDismissals += 1
        if columnMode == .stack {
            workbenchPath = [screen]
        } else if workbenchPath.last != screen {
            // The same screen already on top is not stacked twice.
            workbenchPath.append(screen)
        }
        openedAlert = (destination, workbenchDetailPath.count, workbenchDetailPath.last)
    }

    /// Opens `route` as the tab's detail, from a row in its list column (`RouteLink`, iPhone Duo spec §3): the
    /// detail is replaced, not pushed on, and the tab's list overlay closes. On the Workbench a workbench goes to
    /// the list column and any other screen above it; a route the tab does not show changes nothing, and so does
    /// the Apps tab, which has no list column.
    func open(_ route: some Hashable, in tab: AppTab) {
        listOverlay.remove(tab)
        if let session = route as? SessionRoute { forgetFollowedGoal(of: session.id, in: tab) }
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
    /// one. The screen stays (`chatScreenKey`). A stack no longer at a new chat changes nothing.
    func adoptNewChat(_ id: Int64) {
        guard chatsPath.first?.isNew == true else { return }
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
            return (screen.isWorkbench ? workbenchListPath.first : workbenchOpened) == screen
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

    /// The Inbox stack back at its root: the tab moved to another hub's Inbox (`AppEnvironment.applyRoles`). A card's
    /// sheet (Reply, Run Now's form) goes with its card; Tune Inbox stays, now on the root: its chat is bound to the
    /// tower on screen, not to the holder (`ProposalChat`).
    func resetInbox() {
        if case .tuneChat = sheet[.inbox] {
            sheetBases[.inbox] = .inbox(NavigationPath())
        } else {
            dismissSheet(in: .inbox)
        }
        inboxPath = NavigationPath()
    }

    /// Counts `showSessions`: a workbench screen already on the stack goes to its Sessions.
    private(set) var sessionsAsked = 0

    /// The Workbench tab with one workbench's sessions on top.
    func showSessions(workbenchID: Int64) {
        tab = .workbench
        workbenchPath = [.workbench(WorkbenchRoute(id: workbenchID))]
        // A workbench screen built for this path opens on Sessions too, not on a segment it remembered.
        workbenchSegments[workbenchID] = .sessions
        sessionsAsked += 1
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
        // Workbench ids are the hub's own.
        workbenchSegments = [:]
        workbenchBoards = [:]
        openedAlert = nil
        visibleAlertScreen = nil
        visibleSessionScreen = nil
        sheet = [:]
        localPushes = [:]
        goalsOnScreen = [:]
        automationRuns = [:]
        workchatDrafts = [:]
        commentDrafts = [:]
    }
}

// MARK: - Sheets and local pushes that outlive a fold (iPhone Duo spec §7, A3)

/// One screen a screen pushed itself, by the tab it is on and a slot its owner names (`"workchat-11-report"`).
/// `scope` is the place of the screen that pushes (`\.localPushScope`): two screens of the same session or target
/// on one stack never share a push.
struct LocalPushKey: Hashable {
    let tab: AppTab
    let slot: String

    init(tab: AppTab, slot: String, scope: String = "") {
        self.tab = tab
        self.slot = scope.isEmpty ? slot : "\(scope)/\(slot)"
    }

    /// Whether the screen this key names sits in the screen `push` shows.
    func isInside(_ push: Self) -> Bool { tab == push.tab && slot.hasPrefix(push.slot + "/") }
}

/// The goal an open session screen shows, and the session whose Watchman view it shows it through: the opened one, or
/// the goal's umbrella now.
struct GoalOnScreen: Hashable {
    let opened: Int64
    /// The goal's target; nil once the screen shows the opened session itself, kept for `past`.
    let goal: Int64?
    let session: Int64
    /// The sessions the goal was shown through before, oldest first: what a change made here ended with is still said
    /// (`GoalFollow.pastShown`).
    var past: [Int64] = []

    static func key(opened: Int64, tab: AppTab, scope: String) -> LocalPushKey {
        LocalPushKey(tab: tab, slot: "session-\(opened)-goal", scope: scope)
    }
}

extension EnvironmentValues {
    /// Where the screen sits, for its local pushes' keys (`LocalPushKey.scope`): `d<depth>` on the Workbench's path
    /// (`WorkbenchPathSlot`), a local push's own key inside it, empty elsewhere. Mode-independent, so a fold keeps it.
    @Entry var localPushScope = ""
}

/// One screen of the Workbench's path at its place: `depth` counts the screens above the workbench under it, the
/// same in one stack and in the detail column, and through Back in the list column. The stacks push and bind these
/// (`WorkbenchPathSlot.slots`), so a screen keys its local pushes by its place (`\.localPushScope`), and the same
/// session twice on the path is two screens.
struct WorkbenchPathSlot: Hashable {
    let screen: WorkbenchScreen
    let depth: Int

    var scope: String { "d\(depth)" }

    static func slots(_ screens: [WorkbenchScreen], from start: Int = 0) -> [Self] {
        var depth = start
        return screens.map { screen in
            defer { if !screen.isWorkbench { depth += 1 } }
            return Self(screen: screen, depth: depth)
        }
    }

    /// `path` as the slots a `NavigationStack` binds; a write keeps only the screens.
    @MainActor
    static func binding(_ path: Binding<[WorkbenchScreen]>) -> Binding<[Self]> {
        Binding(get: { slots(path.wrappedValue) }, set: { path.wrappedValue = $0.map(\.screen) })
    }
}

/// A screen a `RouteLink` pushed on the Inbox stack above its first one (`\.routeWrap == .inbox`), with its place:
/// the Inbox path is opaque, so the place rides with the value. A screen keys its local pushes by it
/// (`\.localPushScope`), so the same session twice on the path is two screens, as on the Workbench. Kept in the
/// path, so a fold keeps it.
struct InboxPathSlot: Hashable {
    let route: AnyHashable
    let depth: Int

    var scope: String { "i\(depth)" }
}

/// What a local push shows, and the tab's path when it was pushed: the push goes once that path no longer stands.
struct LocalPushEntry {
    enum Base {
        case workbench([WorkbenchScreen])
        case inbox(NavigationPath)
        /// A tab whose path is not followed (Chats, Apps): kept until a hub switch.
        case other
    }

    let value: AnyHashable
    let base: Base
}

extension AppNavigation {
    /// Opens `sheet` on `tab`'s host. The same sheet already open stays as it is (its text kept). `scope`: the
    /// presenting screen's `\.localPushScope`; the local pushes it sits in own the sheet, which closes once one of
    /// them is popped (final review C4).
    func present(_ sheet: TabSheet, in tab: AppTab, scope: String = "") {
        if self.sheet[tab]?.id == sheet.id { return }
        self.sheet[tab] = sheet
        sheetBases[tab] = base(of: tab)
        let owners = localPushes.keys.filter { $0.tab == tab && (scope == $0.slot || scope.hasPrefix($0.slot + "/")) }
        sheetOwners[tab] = owners.isEmpty ? nil : Set(owners)
    }

    func dismissSheet(in tab: AppTab) {
        sheet[tab] = nil
    }

    /// The local push in `key`, as a binding for `navigationDestination(item:)`. A push without a value is `true`
    /// as `Bool`, not `navigationDestination(isPresented:)`, which held the main thread (`WorkchatView`'s Report).
    func localPush<Value: Hashable>(_ key: LocalPushKey, as _: Value.Type = Value.self) -> Binding<Value?> {
        Binding(
            get: { self.localPushes[key]?.value.base as? Value },
            set: { self.setLocalPush($0, for: key) }
        )
    }

    /// Pops the screen kept under `key`, if one is kept.
    func clearLocalPush(_ key: LocalPushKey) {
        if localPushes[key] != nil { localPushes[key] = nil }
    }

    func setLocalPush(_ value: (some Hashable)?, for key: LocalPushKey) {
        guard let value else { return clearLocalPush(key) }
        localPushes[key] = LocalPushEntry(value: AnyHashable(value), base: base(of: key.tab))
    }

    private func base(of tab: AppTab) -> LocalPushEntry.Base {
        switch tab {
        case .workbench: .workbench(workbenchPath)
        case .inbox: .inbox(inboxPath)
        case .chats, .apps: .other
        }
    }

    func goalOnScreen(_ key: LocalPushKey) -> GoalOnScreen? { goalsOnScreen[key]?.value.base as? GoalOnScreen }

    func setGoalOnScreen(_ goal: GoalOnScreen?, for key: LocalPushKey) {
        guard goalOnScreen(key) != goal else { return }
        goalsOnScreen[key] = goal.map { LocalPushEntry(value: AnyHashable($0), base: base(of: key.tab)) }
    }

    /// The owner asks for `sessionID` itself: a screen opened for it that shows its goal through another session shows
    /// the session again.
    fileprivate func forgetFollowedGoal(of sessionID: Int64, in tab: AppTab) {
        for key in goalsOnScreen.keys where key.tab == tab {
            guard let shown = goalOnScreen(key), shown.opened == sessionID, shown.session != sessionID else { continue }
            goalsOnScreen[key] = nil
        }
    }

    /// The Workbench detail's first screen as the list marks it: a session screen that follows its goal counts as the
    /// session it shows.
    var workbenchOpened: WorkbenchScreen? {
        let first = workbenchDetailPath.first
        guard case let .session(route)? = first, let first else { return first }
        let key = GoalOnScreen.key(opened: route.id, tab: .workbench, scope: WorkbenchPathSlot(screen: first, depth: 0).scope)
        return goalOnScreen(key).map { .session(SessionRoute(id: $0.session)) } ?? first
    }

    /// Drops the local pushes, the goals on screen, and the tab's sheet, whose path no longer stands (`stands`).
    fileprivate func pruneLocalPushes() {
        let goals = goalsOnScreen.filter { stands($0.value.base) }
        if goals.count != goalsOnScreen.count { goalsOnScreen = goals }
        let kept = localPushes.filter { stands($0.value.base) }
        if kept.count != localPushes.count { localPushes = kept }
        for (tab, base) in sheetBases where !stands(base) { dismissSheet(in: tab) }
    }

    /// Whether a path a push or a sheet was made on still stands. The Workbench's: the same workbench, and the
    /// detail under the pusher still there, wherever the workbench is (Back in the list column drops the workbench
    /// and keeps the detail, iPhone Duo spec §2); a push the workbench itself made needs that workbench. The
    /// Inbox's (an opaque path): longer, or as long and the same path.
    private func stands(_ base: LocalPushEntry.Base) -> Bool {
        switch base {
        case let .workbench(base):
            Self.stands(base, in: workbenchPath)
        case let .inbox(base):
            inboxPath.count > base.count || inboxPath == base
        case .other:
            true
        }
    }

    static func stands(_ base: [WorkbenchScreen], in path: [WorkbenchScreen]) -> Bool {
        func split(_ screens: [WorkbenchScreen]) -> (WorkbenchScreen?, ArraySlice<WorkbenchScreen>) {
            screens.first?.isWorkbench == true ? (screens.first, screens.dropFirst()) : (nil, screens[...])
        }
        let (baseWorkbench, baseDetail) = split(base)
        let (workbench, detail) = split(path)
        if let baseWorkbench, let workbench, baseWorkbench != workbench { return false }
        if baseDetail.isEmpty { return baseWorkbench == nil || workbench == baseWorkbench }
        return detail.starts(with: baseDetail)
    }
}
