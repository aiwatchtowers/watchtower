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
/// A goal has one Watchman view: a session under an umbrella opens as its workchat, with a line that opens the umbrella,
/// and an open overview goes on showing its goal when another session becomes the umbrella (`followedSession`).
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

    // MARK: - The goal on screen

    private var goalKey: LocalPushKey { GoalOnScreen.key(opened: sessionID, tab: sheetTab, scope: pushScope) }

    private var follow: GoalFollow { GoalFollow(env: env, opened: model, replica: replica, key: goalKey) }

    /// The session an open overview shows its goal through, though the opened session does not show it itself: the goal's
    /// umbrella now, or a session of the goal while the new umbrella's record is on its way. Nil: this session's own screen.
    var followedSession: Int64? { follow.followedSession }

    /// `seen`: the goal the screen showed last. A session that is over or taken back while its own overview is open opens
    /// its workchat, whoever shows the goal next; an overview that already moved on stays with the goal.
    /// Records of a tower from before umbrellas, some or all of them, name none to follow: the screen stays with its
    /// own session.
    static func followedSession(
        own: WatchmanSession?, opened: Int64, seen: GoalOnScreen?, records: [WatchmanSession]
    ) -> Int64? {
        guard let seen, let goal = seen.goal else { return nil }
        guard own?.knowsUmbrellas ?? true, records.allSatisfy(\.knowsUmbrellas) else { return nil }
        // The goal's sessions: while there is one, the goal is not over.
        let sessions = ([own].compactMap { $0 } + records.filter { $0.sessionID != opened })
            .filter { $0.armed && $0.goal?.targetID == goal }
        let umbrellas = sessions.filter { $0.umbrellaSessionID == 0 }.map(\.sessionID)
        if umbrellas.contains(opened) { return nil }
        guard own?.armed == true || seen.session != opened else { return nil }
        if let named = own?.umbrellaSessionID, umbrellas.contains(named) { return named }
        if let umbrella = umbrellas.min() { return umbrella }
        // The next umbrella's record is on its way: what is shown stays, else another of the goal's sessions, the
        // opened one first.
        let held = sessions.map(\.sessionID)
        return held.contains(seen.session) ? seen.session : held.contains(opened) ? opened : held.min()
    }

    private var showsGoal: Bool { follow.showsGoal }

    /// The model of the session the overview, the chat and the goal's sheet are for.
    private var shown: WatchmanSessionViewModel { follow.shown }

    // MARK: - Pushes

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
            if showsGoal {
                watchmanOverview
            } else {
                WorkchatView(
                    replica: replica, sessionID: sessionID, store: store, requester: requester,
                    recordConfirm: env.recordConfirm, readingPlaces: env.chats.readingPlaces,
                    umbrella: WatchmanUmbrella(of: model.record, in: replica.snapshot),
                    handOver: model.canHandOver ? { openHandOver() } : nil)
            }
        }
        .modifier(WorkchatPushes(replica: replica, sessionID: sessionID))
        .keepsGoal(follow)
        .reportsSessionScreen(shown.sessionID, as: "session")
        .safeAreaInset(edge: .top, spacing: 0) {
            VStack(spacing: 0) {
                WatchmanLines(model: shown, feedback: env.watchmanSessions.feedback, taken: env.chats.taken, onReached: reached)
                // A change sent before the goal moved still answers to the session it was made on.
                if shown !== model {
                    WatchmanLines(
                        model: model, feedback: env.watchmanSessions.feedback, besides: shown.sessionID, onReached: reached)
                }
                ForEach(follow.pastShown, id: \.sessionID) { past in
                    WatchmanLines(
                        model: past, feedback: env.watchmanSessions.feedback, besides: shown.sessionID, isPast: true, onReached: reached)
                }
            }
        }
        // A message for Watchman that could not start is told here too, so his chat's record is asked for; the chat
        // itself starts only when its row is opened.
        .task(id: env.chats.isReachable) { env.chats.taken.requestRecord(session: shown.sessionID) }
        .overlay(alignment: .bottom) {
            // A Take back moves the goal off the session it was pressed on: the toast and its Undo are that session's.
            if let model = ([shown, model] + follow.pastShown).first(where: { $0.toast != nil }), let toast = model.toast {
                WatchmanToastView(toast: toast) { model.undo() }
            }
        }
        .toolbar {
            // A session Watchman has gets these entries in its one ⋯ menu.
            if model.showsWatchmanButton, !showsGoal {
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
        .presentsWatchmanGoal(shown, in: sheetTab, scope: pushScope)
        .coversChat(while: shown.form != nil || model.form != nil)
        .chatCoverScope()
        .alert("Couldn't send", isPresented: Binding(get: { finishError != nil }, set: { if !$0 { finishError = nil } })) {
            Button("OK", role: .cancel) {}
        } message: {
            Text(finishError ?? "")
        }
    }

    /// The goal card, the row to the chat and the journal, with the close's rows and kept card over them.
    private var watchmanOverview: some View {
        let actions = SessionActionsModel.current(shown.sessionID, snapshot: replica.snapshot, env: env, now: .now)
        return WatchmanSessionOverview(model: shown, replica: replica) { route = $0 }
            .safeAreaInset(edge: .top, spacing: 0) {
                SessionCloseStatusView(actions: actions, sessionID: shown.sessionID, snapshot: replica.snapshot, now: .now)
            }
            .watchmanSessionActions(model: shown, replica: replica, open: { route = $0 }, editGoal: openGoal)
    }

    /// The screen pushed over this one: the chat, or a drill-in, whose In chat opens the chat in its place.
    @ViewBuilder private func pushed(_ route: WatchmanRoute) -> some View {
        if route == .chat {
            WatchmanChatScreen(
                follow: follow, tab: sheetTab, pushKey: routeKey, sessionScope: pushScope, openGoal: openGoal
            ) { self.route = nil }
        } else {
            FollowedDetail(follow: follow, route: route) { self.route = .chat } open: { self.route = $0 }
        }
    }

    private func openGoal() { env.watchmanSessions.openGoal(shown, targetText: targetText(of: shown)) }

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
    private func targetText(of model: WatchmanSessionViewModel) -> String {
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
        env.sessionStarts.openHandOver(model, filledFrom: kept, targetText: targetText(of: model))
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

// MARK: - Following a goal

/// Which session the screens opened for one session show its goal through. SwiftUI does not update a screen while another
/// is pushed over it, so each pushed screen reads this itself instead of taking the session from the one under it.
@MainActor
struct GoalFollow {
    let env: AppEnvironment
    /// The session the screen was opened for.
    let opened: WatchmanSessionViewModel
    let replica: WorkbenchReplicaModel
    /// Where the navigation keeps the goal (`GoalOnScreen.key`).
    let key: LocalPushKey

    private var before: GoalOnScreen? { env.navigation.goalOnScreen(key) }

    var followedSession: Int64? {
        SessionScreenContent.followedSession(
            own: opened.record, opened: opened.sessionID, seen: before, records: replica.snapshot.watchmanSessions)
    }

    var showsGoal: Bool { followedSession != nil || opened.screen == .watchman }

    var shown: WatchmanSessionViewModel {
        guard let followedSession, followedSession != opened.sessionID else { return opened }
        return env.watchmanSessions.model(sessionID: followedSession)
    }

    /// What `key` keeps: the goal on screen now, and whether the tower says anything of the opened session.
    struct Seen: Equatable {
        let goal: GoalOnScreen?
        let hasRecord: Bool
    }

    var seen: Seen {
        let own = opened.screen == .watchman ? opened.record?.goal?.targetID : nil
        let goal = followedSession == nil ? own : before?.goal
        let past = keptPast
        guard goal != nil || !past.isEmpty else { return Seen(goal: nil, hasRecord: opened.record != nil) }
        return Seen(
            goal: GoalOnScreen(opened: opened.sessionID, goal: goal, session: shown.sessionID, past: past),
            hasRecord: opened.record != nil)
    }

    /// The sessions the goal was shown through before, the one shown last at the end.
    private var past: [Int64] {
        guard let before else { return [] }
        let now = shown.sessionID
        return (before.past.filter { $0 != before.session } + [before.session]).filter { $0 != now && $0 != opened.sessionID }
    }

    /// Of these, the last one, whose Take back may not be answered yet, and the ones that still have something to say.
    private var keptPast: [Int64] {
        let past = past
        return past.filter { $0 == past.last || hasWord(env.watchmanSessions.model(sessionID: $0)) }
    }

    private func hasWord(_ model: WatchmanSessionViewModel) -> Bool {
        model.toast != nil || !WatchmanLines.lines(
            model: model, feedback: env.watchmanSessions.feedback, besides: shown.sessionID).isEmpty
    }

    /// The sessions that no longer show the goal and still say what became of a change made on them, a Take back's Undo
    /// among it.
    var pastShown: [WatchmanSessionViewModel] {
        past.map { env.watchmanSessions.model(sessionID: $0) }.filter(hasWord)
    }

    /// A record gone for a moment forgets nothing.
    func keep(_ now: Seen) {
        guard now.goal?.goal != nil || now.hasRecord else { return }
        let before = before
        env.navigation.setGoalOnScreen(now.goal, for: key)
        if let before, let now = now.goal, let goal = now.goal, before.goal == goal, before.session != now.session {
            env.chats.taken.carryChat(of: goal, from: before.session, to: now.session)
        }
    }
}

extension View {
    /// The navigation keeps the goal this screen shows, so a fold and the workbench list know it.
    func keepsGoal(_ follow: GoalFollow) -> some View {
        onChange(of: follow.seen, initial: true) { _, now in follow.keep(now) }
    }
}

/// A drill-in over the session's screen or over the chat, of the session that shows the goal now.
struct FollowedDetail: View {
    let follow: GoalFollow
    let route: WatchmanRoute
    let inChat: () -> Void
    let open: (WatchmanRoute) -> Void

    var body: some View {
        WatchmanDetailView(
            model: follow.shown, feedback: follow.env.watchmanSessions.feedback, route: route,
            inChat: follow.showsGoal ? inChat : nil, open: open)
            .keepsGoal(follow)
    }
}
