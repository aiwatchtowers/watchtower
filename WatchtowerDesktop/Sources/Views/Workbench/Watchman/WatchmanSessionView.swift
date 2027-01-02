import ChatUI
import ChatWire
import DesignKit
import SwiftUI
import WatchtowerCore

/// The Watchman view of a session with a goal (spec 2026-12-09-watchman-mode §4): the chat with Watchman in the main
/// area — or Progress — and the status on the side. A session handed over with no goal keeps the plain look.
struct WatchmanSessionView: View {
    let vm: WorkbenchesViewModel
    let center: WatchmanCenter
    let projectID: Int64
    let sessionID: Int64
    let state: WatchmanArmedState

    /// Held until the view is gone, so the next one finds it after a move.
    @State private var model: WatchmanSessionViewModel
    @State private var chat: WatchmanChat?
    @State private var chatFailed = false
    /// Names this view's follow among those of the other views over the model.
    @State private var token = UUID()

    /// `model`: the one of `sessionID` now (`WatchmanSessionView.model`). Its identity has to be the view's (`.id`), or a
    /// view on screen keeps the model it had before a move.
    init(
        vm: WorkbenchesViewModel,
        center: WatchmanCenter,
        projectID: Int64,
        sessionID: Int64,
        state: WatchmanArmedState,
        model: WatchmanSessionViewModel
    ) {
        self.vm = vm
        self.center = center
        self.projectID = projectID
        self.sessionID = sessionID
        self.state = state
        _model = State(initialValue: model)
    }

    var body: some View {
        Group {
            switch model.phase {
            case .loading:
                ProgressView(WatchmanSessionCopy.loading)
                    .controlSize(.small)
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            case .legacy:
                WatchmanLegacyPane(state: state, openJournal: center.openJournal.map { open in { open(sessionID) } }) {
                    vm.showTargetOnBoard($0, projectID: projectID)
                }
            case let .failed(line):
                WriteErrorBanner(message: line, onClose: nil,
                                 action: .init(title: WatchmanSessionCopy.retry) { Task { await model.load() } })
                    .padding(Spacing.regular)
                    .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
            case .ready:
                ready
            }
        }
        .task { await model.watch() }
        .task(id: model.panel?.targetID) { await openChat(target: model.panel?.targetID) }
        .onChange(of: vm.watchmanTasks[sessionID], initial: true) { _, _ in takeTask() }
        .onChange(of: model.phase) { _, _ in takeTask() }
        .onDisappear { closeChat() }
        .modifier(WatchmanCorrectHost(journal: center.journal?(), sessionID: sessionID))
    }

    private var ready: some View {
        WatchmanReadyPane(model: model, chat: shownChat, chatFailed: chatFailed, actions: actions, state: state)
    }

    /// The goal's chat: this view's, or until it is opened here the one the view before the move has open.
    private var shownChat: WatchmanChat? { chat ?? model.panel.flatMap { center.chats?.opened(target: $0.targetID) } }

    /// The task of a pressed notice, once the goal is read; without one the Board has it.
    private func takeTask() {
        switch model.phase {
        case .loading, .failed: return
        case .legacy:
            if let task = vm.takeWatchmanTask(sessionID: sessionID) { vm.showTargetOnBoard(task, projectID: projectID) }
        case .ready:
            guard let task = vm.takeWatchmanTask(sessionID: sessionID) else { return }
            Task { if await !model.reveal(task: task) { vm.showTargetOnBoard(task, projectID: projectID) } }
        }
    }

    // MARK: - The chat

    private func openChat(target: Int64?) async {
        closeChat()
        guard let target, let chats = center.chats else { return }
        do {
            let opened = try await chats.chat(target: target)
            guard !Task.isCancelled, model.sessionID == sessionID, model.panel?.targetID == target else { return }
            opened.appeared()
            chat = opened
            chatFailed = false
            model.follow(opened, by: token) { [weak opened] in await opened?.follow() }
            await opened.follow()
        } catch {
            NSLog("WatchmanSessionView: opening the chat of target %lld: %@", target, error.localizedDescription)
            chatFailed = true
        }
    }

    private func closeChat() {
        chat?.disappeared()
        chat = nil
        model.unfollow(by: token)
    }

    // MARK: - Where rows lead

    private var actions: WatchmanSessionActions {
        let vm = vm
        let center = center
        let projectID = projectID
        let sessionID = sessionID
        let model = model
        let chat = shownChat
        return WatchmanSessionActions(
            showTarget: { vm.showTargetOnBoard($0, projectID: projectID) },
            editGoal: { Task { await center.editGoal(sessionID: sessionID, goal: model.panel?.targetID) } },
            openJournal: { center.openJournal?(sessionID) },
            openReport: { vm.showBesideItsSession(.sessionReport(sessionID), sessionID: sessionID, projectID: projectID) },
            openProject: { center.openProjectSettings?(projectID) },
            openSession: { id in Task { await vm.showSession(id: id) } },
            openChanges: { vm.showChanges(sessionID: $0, projectID: projectID) },
            blocks: center.blocks,
            openAsk: { id in Task { await vm.showAsk(id, projectID: projectID) } },
            openItem: { center.openJournalItem?($0) },
            startAgain: { await vm.tryWorkOn(targetID: $0, targetText: $1, projectID: projectID) },
            rereadJournal: { await center.journal?()?.load() },
            finish: { vm.openCleanupScreen(projectID: projectID, sessionID: sessionID) },
            newGoal: !vm.offersWatchman(sessionID, projectID: projectID) ? nil : {
                let name = vm.summaries.first { $0.id == projectID }?.project.name
                Task { await center.handTo(.session(sessionID), workbench: name) }
            },
            inChat: { item in
                guard let message = chat?.message(ofItem: item.id) else { return nil }
                return {
                    model.closeProgress()
                    model.focusMessage = message
                }
            },
            delivery: { center.journal?()?.delivery($0) },
            retrySend: { item in
                guard let journal = center.journal?() else { return }
                Task { await journal.retrySend(item) }
            }
        )
    }

    /// The model of the session's view: the one that came here with its goal, else a new one.
    static func model(_ center: WatchmanCenter, session: Int64) -> WatchmanSessionViewModel {
        center.openViews.model(session: session) {
            WatchmanSessionViewModel(sessionID: session, deps: deps(center, session: session))
        }
    }

    /// The model's reads and writes, through the center (CLI and daemon) and the app's journal (OK, Correct…).
    static func deps(_ center: WatchmanCenter, session: Int64) -> WatchmanSessionViewModel.Deps {
        WatchmanSessionViewModel.Deps(
            read: center.readPanel ?? { _ in nil },
            progress: { [weak center] workbench, session, target in
                await center?.progress(workbench: workbench, session: session, target: target)
                    ?? .failure(WatchmanCenter.EditProblem(line: WatchmanSessionCopy.progressUnreadable))
            },
            ok: { [weak center] item in
                guard let journal = center?.journal?() else { return WatchmanJournalCopy.judgedElsewhere }
                return await journal.okFromSession(item.id)
            },
            correct: { [weak center] item in
                guard let journal = center?.journal?() else { return }
                journal.know([item])
                journal.beginCorrect(item.id, origin: session)
            },
            setMergeCap: { [weak center] target, cap in await center?.setMergeCap(target: target, cap) ?? .notSaved },
            isSavingMerge: { [weak center] in center?.savingMergeCaps.contains($0) ?? false },
            item: center.readItem ?? { _ in nil }
        )
    }
}

/// The goal's view once read: the chat — or Progress — beside the side panel, the banners over the chat.
struct WatchmanReadyPane: View {
    let model: WatchmanSessionViewModel
    let chat: WatchmanChat?
    let chatFailed: Bool
    let actions: WatchmanSessionActions
    /// How the session stands with Watchman now: the arming rows, reread by the center.
    let state: WatchmanArmedState

    static let panelWidth = PanelSplitWidth(key: "watchman.sessionPanelWidth", range: 240...440, ideal: 300)

    var body: some View {
        PanelSplit(isPanelShown: true, width: Self.panelWidth) {
            VStack(spacing: 0) {
                banners
                if model.showsProgress {
                    WatchmanProgressView(model: model, actions: actions, since: state.since)
                } else if let chat {
                    WatchmanChatPane(chat: chat, model: model, actions: actions, state: state)
                } else if chatFailed {
                    Text(WatchmanSessionCopy.noChat)
                        .font(.callout)
                        .foregroundStyle(.secondary)
                        .frame(maxWidth: .infinity, maxHeight: .infinity)
                } else {
                    ProgressView().controlSize(.small).frame(maxWidth: .infinity, maxHeight: .infinity)
                }
            }
        } panel: {
            WatchmanSidePanel(model: model, actions: actions, state: state)
        }
    }

    @ViewBuilder private var banners: some View {
        if model.stale {
            WriteErrorBanner(message: WatchmanSessionCopy.stale, onClose: nil)
                .padding(.horizontal, Spacing.regular)
        }
        if model.judgeFailing {
            WatchmanJudgeBanner()
        }
    }
}

/// Presents Correct… for the decisions this session's view opened it on.
private struct WatchmanCorrectHost: ViewModifier {
    let journal: WatchmanJournalViewModel?
    let sessionID: Int64

    func body(content: Content) -> some View {
        if let journal {
            content.sheet(item: journal.correctSheet(of: sessionID)) { _ in WatchmanCorrectSheet(model: journal) }
        } else {
            content
        }
    }
}

/// The last checks failed: the goal stays as it was, the daemon tries again itself.
struct WatchmanJudgeBanner: View {
    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
            Image(systemName: "exclamationmark.triangle.fill").foregroundStyle(Tone.warning)
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text(WatchmanSessionCopy.couldntJudge).font(.callout.weight(.medium))
                Text(WatchmanSessionCopy.couldntJudgeNote).font(.caption).foregroundStyle(.secondary)
            }
        }
        .kitRow(isSelected: false, tint: Tone.warning)
        .padding(.horizontal, Spacing.regular)
        .padding(.top, Spacing.regular)
    }
}

/// A session handed over with no goal (phase 2): who has it and every armed target over it, each with its link, and
/// Journal › to the Inbox's journal narrowed to this session (#3058); the links scroll in a short pane.
struct WatchmanLegacyPane: View {
    let state: WatchmanArmedState
    /// Opens the session's journal; nil (no app wiring) hides the link.
    var openJournal: (() -> Void)?
    let showTarget: (Int64) -> Void

    static let journalTitle = "Journal ›"

    var body: some View {
        ScrollView {
            VStack(spacing: Spacing.regular) {
                Label(WatchmanArmingCopy.paneTitle, systemImage: WatchmanStyle.icon)
                    .foregroundStyle(.secondary)
                if let help = WatchmanArmingCopy.throughHelp(state) {
                    Text(help)
                        .font(.callout)
                        .foregroundStyle(.secondary)
                        .multilineTextAlignment(.center)
                        .fixedSize(horizontal: false, vertical: true)
                    ForEach(state.targets, id: \.self) { target in
                        Button(WatchmanArmingCopy.openTarget(target)) { showTarget(target) }
                            .buttonStyle(.link)
                    }
                }
                if let openJournal {
                    Button(Self.journalTitle, action: openJournal).buttonStyle(.link)
                }
            }
            .padding(Spacing.regular)
            .frame(maxWidth: .infinity)
        }
        .defaultScrollAnchor(.center)
    }
}
