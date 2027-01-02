import SwiftUI
import WatchtowerInterface
import WatchtowerKit

/// A sheet that takes typed text (iPhone Duo spec §7, A3): presented from its tab's host above the columns
/// (`tabSheetHost`), not from the screen that opened it, so a fold that builds the columns again keeps it open with
/// its text. A case carries what the sheet needs; one that edits a model object (`StartFormSheet`,
/// `WatchmanGoalSheet`) holds that object, so it outlives the screen that moved. The sheets' callbacks act through
/// `AppNavigation` (the path, a local push), never through `@State` of the screen that opened them. A sheet that only
/// shows something stays where it is and closes with its screen (`DuoSheetGuardTests.displayOnlyPresenters`). The
/// host also presents the Automations segment's Run confirmation (`AppNavigation.confirmingRun`), which is no sheet.
enum TabSheet: Identifiable {
    /// New target, or a sub-target of `parentID`.
    case newTarget(workbenchID: Int64, parentID: Int64?)
    case startSession(StartSessionRequest)
    case reply(ReplyRequest)
    case startForm(StartFormSheetModel, StartFormOrigin)
    case watchmanCorrection(WatchmanCorrectionRequest)
    case watchmanGoal(WatchmanSessionViewModel)
    case reviewComment(ReviewCommentRequest)
    case tuneChat(ProposalChat)

    var id: String {
        switch self {
        case let .newTarget(workbenchID, parentID): "new-target-\(workbenchID)-\(parentID.map(String.init) ?? "root")"
        case let .startSession(request):
            "start-session-\(request.workbenchID)-\(request.target?.id.description ?? "none")-\(request.runner)"
        case let .reply(request): "reply-\(request.cardID)-\(request.row.id)"
        case let .startForm(model, _): "start-form-\(String(describing: ObjectIdentifier(model)))"
        case let .watchmanCorrection(request): "watchman-correction-\(request.decision.itemID)"
        case let .watchmanGoal(model): "watchman-goal-\(String(describing: ObjectIdentifier(model)))"
        case let .reviewComment(request): "review-comment-\(String(describing: ObjectIdentifier(request.model)))-\(request.paragraph.id)"
        case let .tuneChat(chat): "tune-chat-\(chat.id)"
        }
    }

    /// Whether the model behind the sheet still has it open: the goal form or the start form may close from the
    /// model's side (Cancel, a save, a re-route), and the host then dismisses it.
    @MainActor var isLive: Bool {
        switch self {
        case let .watchmanGoal(model): model.form != nil
        case let .startForm(form, .automations(run)): run.flow.form === form
        default: true
        }
    }

    /// The sheet left the tab's host, by whatever way (a swipe, a navigation that closed its opener, another sheet in
    /// its place): an Automations start form is no longer its run's open form, so the run's next tap does not present
    /// it again (final review C3), and the goal form closes on its model, keeping what was typed for the next open
    /// (`closeForm`): the model outlives the screen (`WatchmanSessionCenter`), whose form watch would present the old
    /// sheet again on the session's next open. The host's `onDismiss` still tells the run it closed
    /// (`AutomationRunModel.closed`). A fold never comes here: it builds the columns again, not the tab's `sheet`.
    @MainActor func left() {
        switch self {
        case let .startForm(form, .automations(run)) where run.flow.form === form: run.flow.form = nil
        case let .watchmanGoal(model): model.closeForm()
        default: break
        }
    }
}

/// New session from the Workbench header, a target's detail or a session's next-step card.
struct StartSessionRequest {
    let workbenchID: Int64
    let target: WorkbenchTarget?
    let fixed: Bool
    /// Who runs the session: the owner, or Watchman (a target's Watchman button).
    var runner: SessionRunner = .me
    /// Where the started session opens.
    let opens: StartedSessionOpen
}

enum StartedSessionOpen {
    /// The Workbench's detail (`WorkbenchView.openStarted`).
    case workbench
    /// A push of the screen that opened the sheet (`AppNavigation.localPush`), kept by a fold as the sheet is.
    case localPush(LocalPushKey)
}

/// Reply… on an Inbox row.
struct ReplyRequest {
    let center: InboxCenter
    let cardID: String
    let row: InboxRefRowModel
}

/// Who sends a start form's values.
enum StartFormOrigin {
    /// The workbench's Automations segment: its run sends and re-routes.
    case automations(AutomationRunModel)
    /// An Inbox card's Run Now.
    case inboxCard(InboxCardModel, center: InboxCenter, host: TowerHost)
}

/// Correct… under one of Watchman's decisions.
struct WatchmanCorrectionRequest {
    let decision: WatchmanSession.Decision
    let feedback: WatchmanFeedbackModel
}

/// A comment on one paragraph of a review ask.
struct ReviewCommentRequest {
    let paragraph: ReviewParagraph
    let review: AskFormModel.Review
    let model: AskViewModel
}

extension View {
    /// The host of `tab`'s typed sheets (`AppNavigation.sheet`), above its columns (`RootTabView`).
    func tabSheetHost(_ tab: AppTab) -> some View {
        modifier(TabSheetHost(tab: tab))
    }
}

private struct TabSheetHost: ViewModifier {
    @Environment(AppEnvironment.self) private var env
    let tab: AppTab
    /// The sheet a swipe or the sheet's own dismiss closed, for its close to reach its model (`dismissed`).
    @State private var closing: TabSheet?
    /// What the sheet marks `coversChat` (Watchman's Correct… at its large height): the chats on the tab read it.
    @State private var cover = ChatCover()

    func body(content: Content) -> some View {
        content
            .environment(\.tabSheetCover, cover)
            .sheet(item: shown, onDismiss: dismissed) { sheet in
                TabSheetContent(sheet: sheet, tab: tab)
                    .environment(cover)
                    .environment(\.tabSheetCover, cover)
            }
            // A card's Reply or start form closes once the card left the feed or was hidden: its opener went too.
            .onChange(of: cardGone, initial: true) { _, gone in
                if gone { env.navigation.dismissSheet(in: tab) }
            }
            .background(alignment: .leading) { runConfirmationAnchor }
    }

    /// The Automations segment's Run confirmation, here and not on the segment: a fold builds the segment again,
    /// which closed its dialog and cleared the confirmation through the binding (#1538). The system draws the
    /// dialog as a popover over the view that presents it, so it is presented by a clear view behind the tab, as
    /// wide as the list where the list is a column (`runConfirmationAnchorWidth`): the dialog opens over the list
    /// it asks about, not in the middle of both columns. The view takes another width on a fold and is not built
    /// again.
    @ViewBuilder private var runConfirmationAnchor: some View {
        if tab == .workbench {
            Color.clear
                .frame(width: runConfirmationAnchorWidth)
                .allowsHitTesting(false)
                .accessibilityHidden(true)
                .confirmationDialog(
                    runConfirmation.map { AutomationRunText.confirmTitle($0.automation.name) } ?? "",
                    isPresented: runConfirmationShown, titleVisibility: .visible, presenting: runConfirmation
                ) { asked in
                    Button(AutomationRunText.run) { asked.run.submit(asked.automation, sheet: nil) }
                    Button("Cancel", role: .cancel) {}
                }
        }
    }

    /// How wide the list with the Automations segment is drawn at the tab's leading edge (`TabColumns`): the list
    /// column in two columns and when it is shown over an opened item in `.overlay`; nil where it fills the tab or
    /// is off screen (no confirmation is up then).
    private var runConfirmationAnchorWidth: CGFloat? {
        let navigation = env.navigation
        switch navigation.columnMode {
        case .columns: return PhoneMetrics.listColumn
        case .overlay:
            let overItem = !navigation.workbenchDetailPath.isEmpty && navigation.listOverlay.contains(.workbench)
            return overItem ? PhoneMetrics.listColumn : nil
        case .stack: return nil
        }
    }

    /// The Run confirmation up on this tab: the run the navigation names (`confirmingRun`, the Workbench tab's
    /// only) and the automation it asks about.
    private var runConfirmation: (run: AutomationRunModel, automation: WorkbenchAutomation)? {
        guard tab == .workbench, let run = env.navigation.confirmingRun, let automation = run.flow.confirming else { return nil }
        return (run, automation)
    }

    /// Closed by the owner (Cancel, a tap outside, Run), the confirmation goes from its run, which may then present
    /// the re-route it waited for. The close is of the run this body read: one that comes late, after that run was
    /// dropped and another asked, leaves the other's confirmation alone.
    private var runConfirmationShown: Binding<Bool> {
        let navigation = env.navigation
        let asking = tab == .workbench ? navigation.confirmingRun : nil
        return Binding(
            get: { runConfirmation != nil },
            set: { shown in
                guard !shown, let run = asking, navigation.confirmingRun === run else { return }
                run.flow.confirming = nil
                run.closed()
            }
        )
    }

    /// Whether the sheet open on the tab belongs to an Inbox card that is gone.
    private var cardGone: Bool {
        let card: (center: InboxCenter, id: String)? = switch env.navigation.sheet[tab] {
        case let .reply(request)?: (request.center, request.cardID)
        case let .startForm(_, .inboxCard(model, center, _))?: (center, model.id)
        default: nil
        }
        guard let card else { return false }
        guard let found = card.center.card(card.id) else { return true }
        return card.center.hidden.isHidden(card: found)
    }

    private var shown: Binding<TabSheet?> {
        let navigation = env.navigation
        return Binding(
            get: { navigation.sheet[tab].flatMap { $0.isLive ? $0 : nil } },
            set: { new in
                guard new == nil else { return }
                closing = navigation.sheet[tab]
                navigation.dismissSheet(in: tab)
            }
        )
    }

    /// The sheet finished closing: a model-backed one closes its model too, and a start form's run may present the
    /// re-route it waited for. An entry whose model closed it from its own side goes as well.
    private func dismissed() {
        let navigation = env.navigation
        if let open = navigation.sheet[tab], !open.isLive { navigation.dismissSheet(in: tab) }
        guard let closed = closing else { return }
        closing = nil
        switch closed {
        case let .watchmanGoal(model):
            model.closeForm()
        case let .startForm(form, .automations(run)):
            if run.flow.form === form { run.flow.form = nil }
            run.closed()
        default:
            break
        }
    }
}

/// The view of one typed sheet.
private struct TabSheetContent: View {
    @Environment(AppEnvironment.self) private var env
    let sheet: TabSheet
    let tab: AppTab

    var body: some View {
        switch sheet {
        case let .newTarget(workbenchID, parentID):
            NewBoardTargetSheet(
                replica: env.workbenchReplica, writer: env.boardWriter, images: env.activeSession.stagedImages(workbenchID: workbenchID),
                parentID: parentID)
        case let .startSession(request):
            StartSessionSheet(
                workbenchID: request.workbenchID, target: request.target, fixed: request.fixed, runner: request.runner,
                hostTab: tab
            ) { [navigation = env.navigation] id in
                switch request.opens {
                case .workbench: WorkbenchView.openStarted(id, navigation: navigation)
                case let .localPush(key): navigation.setLocalPush(SessionRoute(id: id), for: key)
                }
            }
        case let .reply(request):
            InboxReplySheet(center: request.center, cardID: request.cardID, row: request.row)
        case let .startForm(form, origin):
            startForm(form, origin: origin)
        case let .watchmanCorrection(request):
            WatchmanCorrectSheet(decision: request.decision) { request.feedback.correct(request.decision, text: $0) }
        case let .watchmanGoal(model):
            if let form = model.form {
                WatchmanGoalSheet(model: model, form: form, sessionID: model.sessionID)
            }
        case let .reviewComment(request):
            ReviewCommentSheet(paragraph: request.paragraph, review: request.review, model: request.model) { [navigation = env.navigation, tab] in
                navigation.dismissSheet(in: tab)
            }
        case let .tuneChat(chat):
            InboxTuneSheet(session: chat.session, chats: chat.chats, inbox: chat.inbox)
        }
    }

    @ViewBuilder
    private func startForm(_ form: StartFormSheetModel, origin: StartFormOrigin) -> some View {
        switch origin {
        case let .automations(run):
            StartFormSheet(model: form, host: run.host) { filled in
                // The sheet is the confirmation of a `confirm: true` recipe.
                if let automation = run.flow.formAutomation { run.submit(automation, sheet: filled) }
            }
        case let .inboxCard(model, center, host):
            StartFormSheet(model: form, host: host) { filled in
                Task { await InboxRunNow.send(model, form: filled, center: center) }
            }
        }
    }
}
