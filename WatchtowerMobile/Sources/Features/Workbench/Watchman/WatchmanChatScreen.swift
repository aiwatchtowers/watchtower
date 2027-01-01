import SwiftUI
import WatchtowerKit

/// The Watchman chat's own screen, pushed by the session's (spec 6.1, D35): the goal in one line, the chat, and the
/// session's ⋯ menu. A detail opened here is pushed over it, so Back returns to the chat. It follows its goal to
/// another session as the session's screen does, and closes itself once the session is taken back; what is typed is
/// kept with the chat, as on any leave.
struct WatchmanChatScreen: View {
    @Environment(AppEnvironment.self) private var env
    /// The session whose screen pushed the chat, and the one its goal is shown through; the chat's pushes keep their keys
    /// when the goal moves to another session.
    let follow: GoalFollow
    let tab: AppTab
    /// The key of the push that shows this screen: the scope of the screens pushed over it.
    let pushKey: LocalPushKey
    /// The scope of the session's screen under it, which the goal sheet belongs to.
    let sessionScope: String
    let openGoal: () -> Void
    let close: () -> Void

    /// The detail pushed over the chat of the session's screen that pushed the chat under `pushKey`.
    static func detailKey(sessionID: Int64, tab: AppTab, pushKey: LocalPushKey) -> LocalPushKey {
        LocalPushKey(tab: tab, slot: "session-\(sessionID)-watchman", scope: pushKey.slot)
    }

    private var detailKey: LocalPushKey { Self.detailKey(sessionID: follow.opened.sessionID, tab: tab, pushKey: pushKey) }

    private var detail: Binding<WatchmanRoute?> { env.navigation.localPush(detailKey, as: WatchmanRoute.self) }

    private var model: WatchmanSessionViewModel { follow.shown }
    private var replica: WorkbenchReplicaModel { follow.replica }

    /// Taken back, with nothing over the chat: a detail or a sheet the owner is in closes first. A record gone for a
    /// moment closes nothing.
    private var isDone: Bool {
        model.record != nil && !follow.showsGoal && detail.wrappedValue == nil && env.navigation.sheet[tab] == nil
    }

    var body: some View {
        WatchmanChatView(model: model, feedback: env.watchmanSessions.feedback, replica: replica, openGoal: openGoal)
            .watchmanSessionActions(model: model, replica: replica, open: { detail.wrappedValue = $0 }, editGoal: openGoal)
            .keepsGoal(follow)
            .reportsSessionScreen(model.sessionID, as: "chat")
            .navigationDestination(item: detail) { route in
                FollowedDetail(follow: follow, route: route) { detail.wrappedValue = nil } open: { detail.wrappedValue = $0 }
                .detailRoot(isFirst: false)
                .environment(\.localPushScope, detailKey.slot)
            }
            .presentsWatchmanGoal(model, in: tab, scope: sessionScope)
            .coversChat(while: model.form != nil)
            .chatCoverScope()
            .onChange(of: isDone, initial: true) { _, isDone in
                if isDone { close() }
            }
    }
}

/// The Watchman chat's header: the goal in one line, cut at the end, 44 points high at any text size. A tap opens the
/// goal's sheet.
struct WatchmanGoalLine: View {
    let goal: String
    let canEdit: Bool
    let open: () -> Void

    var body: some View {
        Button(action: open) {
            HStack(spacing: Spacing.compact) {
                Text(WatchmanPhoneText.goal).fontWeight(.semibold).foregroundStyle(PhoneTone.purple.color)
                Text(goal.split(whereSeparator: \.isNewline).joined(separator: " ")).lineLimit(1).truncationMode(.tail)
                Spacer(minLength: 0)
                Image(systemName: "chevron.right").font(TypeScale.meta).foregroundStyle(.tertiary)
            }
            .font(.footnote)
            .dynamicTypeSize(...DynamicTypeSize.xxxLarge)
            .padding(.horizontal, Spacing.large)
            .frame(height: PhoneMetrics.minTouch)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .background(PhoneTone.purple.color.opacity(ChipTint.fillOpacity), ignoresSafeAreaEdges: [])
        .overlay(alignment: .bottom) { Stroke.hairlineColor.frame(height: Stroke.hairline) }
        .disabled(!canEdit)
        .accessibilityLabel("\(WatchmanPhoneText.goal), \(goal)")
        .accessibilityIdentifier("watchman.goalLine")
    }
}

// MARK: - What the session's screen and its chat share

extension View {
    /// The ⋯ menu of a session Watchman has, with the close's confirmation and the way back once the tower closed it.
    func watchmanSessionActions(
        model: WatchmanSessionViewModel,
        replica: WorkbenchReplicaModel,
        open: @escaping (WatchmanRoute) -> Void,
        editGoal: @escaping () -> Void
    ) -> some View {
        modifier(WatchmanSessionActions(model: model, replica: replica, open: open, editGoal: editGoal))
    }

    /// The goal sheet opens on the tab's host (`TabSheet.watchmanGoal`), which closes it when the model's form goes; a
    /// fold keeps it and what is typed in it (iPhone Duo spec §7, A3).
    /// A start sheet open on the tab that hands this session over draws the goal over itself (`HandOverKeptSheet`,
    /// `SessionStarter.startSheetHandOvers`): this screen beside it does not put the goal in the start sheet's place.
    func presentsWatchmanGoal(_ model: WatchmanSessionViewModel, in tab: AppTab, scope: String) -> some View {
        modifier(WatchmanGoalPresenter(model: model, tab: tab, scope: scope))
    }

    /// Says that this session is on top while the screen is, in any of its screens: the workbench list does not push it
    /// a second time (`WorkbenchView.opensForClose`). Only the workchat quiets its alerts (`WorkchatView`).
    func reportsSessionScreen(_ sessionID: Int64, as owner: String) -> some View {
        modifier(SessionScreenReport(sessionID: sessionID, owner: owner))
    }
}

/// Watchman's entries and the workchat's Close Session… in one ⋯ menu.
private struct WatchmanSessionActions: ViewModifier {
    @Environment(AppEnvironment.self) private var env
    let model: WatchmanSessionViewModel
    let replica: WorkbenchReplicaModel
    let open: (WatchmanRoute) -> Void
    let editGoal: () -> Void
    /// The close confirmation the menu opened.
    @State private var closeShown: SessionActionsModel.CloseConfirmation?

    func body(content: Content) -> some View {
        let actions = SessionActionsModel.current(model.sessionID, snapshot: replica.snapshot, env: env, now: .now)
        content
            .toolbar {
                ToolbarItem(placement: .topBarTrailing) {
                    Menu {
                        WatchmanMenuItems(model: model, open: open, editGoal: editGoal)
                        let items = SessionScreenContent.watchmanMenu(actions: actions)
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
            .sessionCloseFlow(replica: replica, sessionID: model.sessionID, shown: $closeShown)
    }
}

private struct WatchmanGoalPresenter: ViewModifier {
    @Environment(AppEnvironment.self) private var env
    let model: WatchmanSessionViewModel
    let tab: AppTab
    let scope: String

    func body(content: Content) -> some View {
        content.onChange(of: model.form?.id, initial: true) { _, id in
            guard id != nil, !SessionScreenContent.startSheetHandsOver(model.sessionID, on: tab, env: env) else { return }
            env.navigation.present(.watchmanGoal(model), in: tab, scope: scope)
        }
    }
}

private struct SessionScreenReport: ViewModifier {
    @Environment(AppEnvironment.self) private var env
    let sessionID: Int64
    let owner: String

    private var screen: AlertDestination? { env.activeHubID.map { .session(hubID: $0, sessionID: sessionID) } }

    func body(content: Content) -> some View {
        content
            .onAppear { if let screen { env.navigation.sessionScreenAppeared(screen, by: owner) } }
            .onDisappear { if let screen { env.navigation.sessionScreenDisappeared(screen, by: owner) } }
            .onChange(of: screen) { old, new in
                if let old, let new { env.navigation.sessionScreenMoved(from: old, to: new, by: owner) }
            }
    }
}
