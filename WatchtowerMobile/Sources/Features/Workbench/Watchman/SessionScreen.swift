import SwiftUI
import WatchtowerKit
import WatchtowerSync

/// A drill-in of the Watchman mode. It hangs off the session's screen, not off the Watchman chat, so a session taken
/// back while one is open keeps it on screen (it says when its item is gone).
enum WatchmanRoute: Hashable {
    case progress, journal
    case item(Int64)
    case criterion(Int64)
    /// One of the goal's decisions, by its Watchman item.
    case decision(Int64)
}

/// One session as the phone opens it: the Watchman chat while Watchman has the session with a goal, else the
/// workchat (an older Mac that publishes no Watchman record included, which then shows no Watchman entry). Over both:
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
    /// The close confirmation the Watchman chat's ⋯ menu opened.
    @State private var closeShown: SessionActionsModel.CloseConfirmation?

    private var sessionID: Int64 { model.sessionID }

    /// The tab this screen is on, for the goal sheet and the Watchman push.
    private var sheetTab: AppTab { columnTab ?? env.navigation.tab }

    /// The Watchman screen pushed over this one, kept by the navigation (`localPush`) so a fold pushes it again.
    private var routeKey: LocalPushKey { LocalPushKey(tab: sheetTab, slot: "session-\(sessionID)-watchman", scope: pushScope) }

    private var route: WatchmanRoute? {
        get { env.navigation.localPush(routeKey, as: WatchmanRoute.self).wrappedValue }
        nonmutating set { env.navigation.setLocalPush(newValue, for: routeKey) }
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
                watchmanChat
            }
        }
        // The session on top, in either mode: the workbench list does not push it a second time
        // (`WorkbenchView.opensForClose`). Only the workchat quiets its alerts (`WorkchatView`).
        .onAppear { if let alertScreen { env.navigation.sessionScreenAppeared(alertScreen) } }
        .onDisappear { if let alertScreen { env.navigation.sessionScreenDisappeared(alertScreen) } }
        .safeAreaInset(edge: .top, spacing: 0) {
            WatchmanLines(model: model, feedback: env.watchmanSessions.feedback, onReached: reached)
        }
        .overlay(alignment: .bottom) {
            if let toast = model.toast { WatchmanToastView(toast: toast) { model.undo() } }
        }
        .toolbar {
            // The Watchman chat has these entries in its one ⋯ menu.
            if model.showsWatchmanButton, model.screen == .workchat {
                ToolbarItem(placement: .topBarTrailing) {
                    WatchmanMenu(model: model, open: { route = $0 }, editGoal: { model.openGoal(targetText: targetText) })
                }
            }
        }
        .dismissesOwnPushes { [navigation = env.navigation, routeKey] in navigation.setLocalPush(WatchmanRoute?.none, for: routeKey) }
        .navigationDestination(item: env.navigation.localPush(routeKey, as: WatchmanRoute.self)) { route in
            WatchmanDetailView(
                model: model, feedback: env.watchmanSessions.feedback, route: route,
                inChat: model.screen == .watchman ? { self.route = nil } : nil
            ) { self.route = $0 }
            .detailRoot(isFirst: false)
            .environment(\.localPushScope, routeKey.slot)
        }
        // The goal sheet opens on the tab's host (`TabSheet.watchmanGoal`), which closes it when the model's form
        // goes; a fold keeps it and what is typed in it (iPhone Duo spec §7, A3).
        // A start sheet open on the tab that hands this session over draws the goal over itself (`HandOverKeptSheet`,
        // `SessionStarter.startSheetHandOvers`): this screen beside it does not put the goal in the start sheet's place.
        .onChange(of: model.form?.id, initial: true) { _, id in
            guard id != nil, !Self.startSheetHandsOver(sessionID, on: sheetTab, env: env) else { return }
            env.navigation.present(.watchmanGoal(model), in: sheetTab, scope: pushScope)
        }
        .coversChat(while: model.form != nil)
        .chatCoverScope()
        .alert("Couldn't send", isPresented: Binding(get: { finishError != nil }, set: { if !$0 { finishError = nil } })) {
            Button("OK", role: .cancel) {}
        } message: {
            Text(finishError ?? "")
        }
    }

    private var alertScreen: AlertDestination? {
        env.activeHubID.map { .session(hubID: $0, sessionID: sessionID) }
    }

    /// The Watchman chat, with Watchman's entries and the workchat's Close Session… in its one ⋯ menu, the close's
    /// rows and kept card over the chat, the confirmation and the way back once the tower closed the session.
    private var watchmanChat: some View {
        let actions = SessionActionsModel.current(sessionID, snapshot: replica.snapshot, env: env, now: .now)
        return WatchmanChatView(model: model, feedback: env.watchmanSessions.feedback, replica: replica) { route = $0 }
            .safeAreaInset(edge: .top, spacing: 0) {
                SessionCloseStatusView(actions: actions, sessionID: sessionID, snapshot: replica.snapshot, now: .now)
            }
            .toolbar {
                ToolbarItem(placement: .topBarTrailing) {
                    Menu {
                        WatchmanMenuItems(model: model, open: { route = $0 }, editGoal: { model.openGoal(targetText: targetText) })
                        let items = Self.watchmanMenu(actions: actions)
                        if !items.isEmpty { Divider() }
                        ForEach(items, id: \.self) { item in
                            Button(item.title, systemImage: item.systemImage, role: item.isDestructive ? .destructive : nil) {
                                if item == .close { closeShown = actions?.closeConfirmation }
                            }
                        }
                    } label: {
                        Image(systemName: "ellipsis.circle").frame(minWidth: PhoneMetrics.minTouch, minHeight: PhoneMetrics.minTouch)
                    }
                    .accessibilityLabel("Session actions")
                }
            }
            .sessionCloseFlow(replica: replica, sessionID: sessionID, shown: $closeShown)
    }

    /// Whether `tab`'s host start sheet has `sessionID`'s hand-over open over itself (final review F2).
    static func startSheetHandsOver(_ sessionID: Int64, on tab: AppTab, env: AppEnvironment) -> Bool {
        guard case .startSession = env.navigation.sheet[tab] else { return false }
        return env.sessionStarts.startSheetHandOvers[tab] == sessionID
    }

    /// What the Watchman chat's ⋯ menu adds to Watchman's entries: Close Session… under the workchat's terms.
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
