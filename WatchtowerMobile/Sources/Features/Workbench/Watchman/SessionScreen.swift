import SwiftUI
import WatchtowerKit
import WatchtowerSync

/// A screen of the Watchman mode: the chat, and the drill-ins, which open over the session's screen or over the chat.
/// A session taken back while a drill-in is open keeps it on screen (it says when its item is gone).
enum WatchmanRoute: Hashable {
    /// The chat with Watchman (`WatchmanChatScreen`); pushed by the session's screen only.
    case chat
    case progress, journal
    case item(Int64)
    case criterion(Int64)
    /// One of the goal's decisions, by its Watchman item.
    case decision(Int64)
}

/// One session as the phone opens it: while Watchman has the session with a goal, the goal, the row that pushes the
/// chat with Watchman (`WatchmanChatScreen`) and the journal (`WatchmanSessionOverview`), else the workchat (an older
/// Mac that publishes no Watchman record included, which then shows no Watchman entry). Over both:
/// what is on its way or was refused, the toast after a Take back, the goal-reached card and the sheets.
struct SessionScreen: View {
    @Environment(AppEnvironment.self) private var env
    let replica: WorkbenchReplicaModel
    let sessionID: Int64
    let store: ReplicaStore
    let requester: SessionChatRequester

    var body: some View {
        SessionScreenContent(
            model: env.watchmanSessions.model(sessionID: sessionID), replica: replica, store: store, requester: requester)
    }
}

struct SessionScreenContent: View {
    @Environment(AppEnvironment.self) private var env
    @Environment(\.columnTab) private var columnTab
    @Environment(\.localPushScope) private var pushScope
    let model: WatchmanSessionViewModel
    let replica: WorkbenchReplicaModel
    let store: ReplicaStore
    let requester: SessionChatRequester
    @State private var finishError: String?

    private var sessionID: Int64 { model.sessionID }

    /// The tab this screen is on, for the goal sheet and the Watchman push.
    private var sheetTab: AppTab { columnTab ?? env.navigation.tab }

    /// The Watchman screen pushed over this one, kept by the navigation (`localPush`) so a fold pushes it again.
    private var routeKey: LocalPushKey { LocalPushKey(tab: sheetTab, slot: "session-\(sessionID)-watchman", scope: pushScope) }

    /// Leaving the chat forgets the drill-in pushed over it.
    private var routes: Binding<WatchmanRoute?> {
        let navigation = env.navigation
        let key = routeKey
        let overChat = WatchmanChatScreen.detailKey(sessionID: sessionID, tab: sheetTab, pushKey: key)
        return Binding(
            get: { navigation.localPush(key, as: WatchmanRoute.self).wrappedValue },
            set: {
                navigation.setLocalPush($0, for: key)
                if $0 != .chat { navigation.clearLocalPush(overChat) }
            })
    }

    private var route: WatchmanRoute? {
        get { routes.wrappedValue }
        nonmutating set { routes.wrappedValue = newValue }
    }

    var body: some View {
        Group {
            switch model.screen {
            case .workchat:
                WorkchatView(
                    replica: replica, sessionID: sessionID, store: store, requester: requester,
                    recordConfirm: env.recordConfirm, readingPlaces: env.chats.readingPlaces,
                    handOver: model.canHandOver ? { openHandOver() } : nil)
            case .watchman:
                watchmanOverview
            }
        }
        .reportsSessionScreen(sessionID, as: "session")
        .safeAreaInset(edge: .top, spacing: 0) {
            WatchmanLines(model: model, feedback: env.watchmanSessions.feedback, taken: env.chats.taken, onReached: reached)
        }
        // A message for Watchman that could not start is told here too, so his chat's record is asked for; the chat
        // itself starts only when its row is opened.
        .task(id: env.chats.isReachable) { env.chats.taken.requestRecord(session: sessionID) }
        .overlay(alignment: .bottom) {
            if let toast = model.toast { WatchmanToastView(toast: toast) { model.undo() } }
        }
        .toolbar {
            // A session Watchman has gets these entries in its one ⋯ menu.
            if model.showsWatchmanButton, model.screen == .workchat {
                ToolbarItem(placement: .topBarTrailing) {
                    WatchmanMenu(model: model, open: { route = $0 }, editGoal: openGoal)
                }
            }
        }
        .dismissesOwnPushes { [routes] in routes.wrappedValue = nil }
        .navigationDestination(item: routes) { route in
            pushed(route)
                .detailRoot(isFirst: false)
                .environment(\.localPushScope, routeKey.slot)
        }
        .presentsWatchmanGoal(model, in: sheetTab, scope: pushScope)
        .coversChat(while: model.form != nil)
        .chatCoverScope()
        .alert("Couldn't send", isPresented: Binding(get: { finishError != nil }, set: { if !$0 { finishError = nil } })) {
            Button("OK", role: .cancel) {}
        } message: {
            Text(finishError ?? "")
        }
    }

    /// The goal card, the row to the chat and the journal, with the close's rows and kept card over them.
    private var watchmanOverview: some View {
        let actions = SessionActionsModel.current(sessionID, snapshot: replica.snapshot, env: env, now: .now)
        return WatchmanSessionOverview(model: model, replica: replica) { route = $0 }
            .safeAreaInset(edge: .top, spacing: 0) {
                SessionCloseStatusView(actions: actions, sessionID: sessionID, snapshot: replica.snapshot, now: .now)
            }
            .watchmanSessionActions(model: model, replica: replica, open: { route = $0 }, editGoal: openGoal)
    }

    /// The screen pushed over this one: the chat, or a drill-in, whose In chat opens the chat in its place.
    @ViewBuilder private func pushed(_ route: WatchmanRoute) -> some View {
        if route == .chat {
            WatchmanChatScreen(
                model: model, replica: replica, tab: sheetTab, pushKey: routeKey, sessionScope: pushScope,
                openGoal: openGoal
            ) { self.route = nil }
        } else {
            WatchmanDetailView(
                model: model, feedback: env.watchmanSessions.feedback, route: route,
                inChat: model.screen == .watchman ? { self.route = .chat } : nil
            ) { self.route = $0 }
        }
    }

    private func openGoal() { model.openGoal(targetText: targetText) }

    /// Whether `tab`'s host start sheet has `sessionID`'s hand-over open over itself (final review F2).
    static func startSheetHandsOver(_ sessionID: Int64, on tab: AppTab, env: AppEnvironment) -> Bool {
        guard case .startSession = env.navigation.sheet[tab] else { return false }
        return env.sessionStarts.startSheetHandOvers[tab] == sessionID
    }

    /// What the ⋯ menu of a session Watchman has adds to Watchman's entries: Close Session… under the workchat's terms.
    static func watchmanMenu(actions: SessionActionsModel?) -> [WorkchatMenuItem] {
        actions.map(WorkchatModel.listMenu) ?? []
    }

    /// The target's text: the goal a hand-over starts from while the target has none.
    private var targetText: String {
        let targetID = model.record?.targetID ?? 0
        return replica.snapshot.targets.first { $0.id == targetID }?.text ?? ""
    }

    /// The hand-over sheet, filled from a start of this phone the tower did not confirm or whose hand-over it refused.
    /// `orUnnamed`: also from one that may have started this session; not for the next goal of a session.
    private func openHandOver(orUnnamed: Bool = true) {
        let session = replica.snapshot.session(sessionID)
        let kept = session.flatMap {
            env.sessionStarts.keptWatchmanStart(
                forSession: sessionID, target: $0.targetID, workbench: $0.workbenchID, orUnnamed: orUnnamed)
        }
        env.sessionStarts.openHandOver(model, filledFrom: kept, targetText: targetText)
    }

    private func reached(_ action: WatchmanSessionViewModel.ReachedAction) {
        switch action {
        case .finish:
            Task {
                do {
                    _ = try await env.sessionInputs.finish(sessionID: sessionID)
                } catch {
                    finishError = BoardWriteText.sendError(error)
                }
            }
        case .newGoal: openHandOver(orUnnamed: false)
        case .progress: route = .progress
        }
    }
}
