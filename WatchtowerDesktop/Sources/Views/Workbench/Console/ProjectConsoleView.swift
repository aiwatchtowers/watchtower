import DesignKit
import SwiftUI
import WatchtowerCore
import WatchtowerInterface

/// The project's Watchman tab (#2731 §4.2): its strip, the setup card
/// until who merges is saved, the feed — Now, the days, Confirm cards, the
/// twin's items with OK / Correct… — and the project chat's composer. The
/// sessions panel and the asks panel stay beside it.
struct ProjectConsoleView: View {
    @Bindable var vm: WorkbenchesViewModel
    let project: Workbench
    let isSplit: Bool
    let isExpanded: Bool
    @Environment(AppState.self) private var appState
    @State private var feed: OrchestratorFeedViewModel?
    @State private var engine: EmbeddedChatEngine?
    @State private var engineError: String?

    var body: some View {
        VStack(spacing: 0) {
            ProjectConsoleStrip(vm: vm, project: project, isSplit: isSplit, isExpanded: isExpanded,
                                onClearChat: feed.map { feed in { Task { await feed.clearChat() } } })
            Divider()
            if let feed {
                ProjectConsoleFeedView(model: feed, pullRequestURL: pullRequestURL) {
                    WatchmanProjectSetupCard(workbenchID: project.id)
                }
                ProjectConsoleComposer(feed: feed, engine: engine, center: appState.embeddedChatCenter,
                                       engineError: engineError)
            } else {
                ScrollView {
                    WatchmanProjectSetupCard(workbenchID: project.id)
                        .frame(maxWidth: Self.maxWidth, alignment: .leading)
                        .padding(Spacing.large)
                        .frame(maxWidth: .infinity)
                }
            }
        }
        .task(id: project.id) { await follow() }
        .onChange(of: engine?.isBusy) { Task { await feed?.reload() } }
    }

    /// Builds the feed and the chat for this project, then follows them while
    /// the tab is on screen: Go and the phone write the same rows, so each
    /// tick asks whether the database changed and reads only then.
    private func follow() async {
        feed?.stop()
        engine = nil
        engineError = nil
        guard let model = appState.makeOrchestratorFeed(workbenchID: project.id) else { return }
        feed = model
        await model.reload()
        await readMergeRepositories(model)
        do {
            engine = try await appState.orchestratorEngine(workbenchID: project.id)
        } catch {
            engineError = "The project chat could not start: \(error.localizedDescription)"
        }
        while !Task.isCancelled {
            try? await Task.sleep(for: Self.rereadEvery)
            guard !Task.isCancelled else { break }
            await model.tick()
            await readMergeRepositories(model)
        }
        model.stop()
    }

    /// A merge card's Open PR needs its session folder's GitHub remote
    /// (read once per folder; a cached one costs nothing per tick).
    private func readMergeRepositories(_ model: OrchestratorFeedViewModel) async {
        let sessions = model.snapshot.entries.compactMap { $0.merge?.sessionID }
        guard !sessions.isEmpty else { return }
        if !sessions.allSatisfy({ id in vm.terminalSessions[project.id]?.contains { $0.id == id } == true }) {
            _ = await vm.loadSessions(projectID: project.id)
        }
        await vm.loadGitHubRepositories(projectID: project.id, sessionIDs: sessions)
    }

    private func pullRequestURL(_ merge: OrchestratorMergeEntry, _ number: Int) -> URL? {
        vm.pullRequestURL(projectID: project.id, sessionID: merge.sessionID, number: number)
    }

    static let maxWidth: CGFloat = 760
    /// Go, the daemon and the phone write the feed's rows from other
    /// processes, which GRDB's observation does not see; a tick with no
    /// commit since costs one `PRAGMA data_version`.
    static let rereadEvery: Duration = .seconds(3)
}

/// The project chat's composer: off while a turn of this chat runs, the
/// phone's too (`composerDisabled`), or another process holds the turn.
/// While on screen it marks its engine shown, so the center's idle sweep
/// keeps it (a turn running here is not cut off).
struct ProjectConsoleComposer: View {
    let feed: OrchestratorFeedViewModel
    let engine: EmbeddedChatEngine?
    let center: EmbeddedChatCenter
    var engineError: String?

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            if let engineError {
                Text(engineError).font(.caption).foregroundStyle(.secondary)
            }
            if let engine {
                EmbeddedChatComposer(engine: engine, placeholder: OrchestratorFeedViewModel.composerPlaceholder)
                    .disabled(Self.isDisabled(feed: feed, engine: engine))
                    .embeddedChatVisibility(engine.spec.key, in: center)
            }
        }
        .frame(maxWidth: ProjectConsoleView.maxWidth)
        .padding(.horizontal, Spacing.large)
        .padding(.bottom, Spacing.medium)
        .frame(maxWidth: .infinity)
    }

    /// The owner's own running turn keeps the field (Stop lives there).
    static func isDisabled(feed: OrchestratorFeedViewModel, engine: EmbeddedChatEngine) -> Bool {
        !engine.isBusy && (feed.composerDisabled || engine.turnHeldElsewhere)
    }
}

/// The tab's strip: how many of the project's sessions are handed to the
/// Watchman and who merges, as in force; ⋯ and the gear open Project setup.
struct ProjectConsoleStrip: View {
    @Bindable var vm: WorkbenchesViewModel
    let project: Workbench
    var isSplit = false
    var isExpanded = false
    /// ⋯ → Clear chat; nil before the feed is built.
    var onClearChat: (() -> Void)?

    static let clearChatTitle = "Clear chat"

    var body: some View {
        KitPaneStrip {
            HStack(spacing: Spacing.small) {
                Circle().fill(WatchmanArmControl.tone).frame(width: IconSize.stateDot, height: IconSize.stateDot)
                ProjectConsoleSummary(text: Self.summary(handed: handed, merge: merge))
            }
        } trailing: {
            Menu {
                Button {
                    vm.openProjectSetup(projectID: project.id)
                } label: {
                    Label("Project Setup…", systemImage: "gearshape")
                }
                if let onClearChat {
                    Button(action: onClearChat) {
                        Label(Self.clearChatTitle, systemImage: "eraser")
                    }
                }
            } label: {
                Image(systemName: "ellipsis")
            }
            .menuStyle(.button)
            .buttonStyle(.kitIcon(isOn: false))
            .menuIndicator(.hidden)
            .fixedSize()
            .help("Watchman actions")
            .accessibilityLabel("Watchman actions")
            Button {
                vm.openProjectSetup(projectID: project.id)
            } label: {
                Label("Project setup", systemImage: "gearshape")
            }
            .buttonStyle(.kitStrip(width: StripButton.width + Spacing.wide))
            .help("The project's workflow, board columns and Watchman")
            if isSplit {
                WorkspacePaneButtons(vm: vm, project: project, pane: .console, isExpanded: isExpanded)
            }
        }
    }

    /// The project's sessions the Watchman has now.
    private var handed: Int {
        guard let watchman = vm.watchman else { return 0 }
        return (vm.terminalSessions[project.id] ?? []).filter { watchman.armedState(sessionID: $0.id).isArmed }.count
    }

    /// Who merges, as in force; nil until the setup is read.
    private var merge: WatchmanMergeChoice? {
        vm.watchman?.setup(workbench: project.id).mergeChoice
    }

    static func summary(handed: Int, merge: WatchmanMergeChoice?) -> String {
        let count = switch handed {
        case 0: "No sessions handed"
        case 1: "1 session handed"
        default: "\(handed) sessions handed"
        }
        guard let merge else { return count }
        let who = switch merge {
        case .off: "you merge"
        case .umbrella: "merge into umbrella"
        case .all: "merge into main"
        }
        return "\(count) · \(who)"
    }
}

/// The strip's line, bold count first.
struct ProjectConsoleSummary: View {
    let text: String

    var body: some View {
        let parts = text.split(separator: " · ", maxSplits: 1).map(String.init)
        let count = Text(verbatim: parts.first ?? "").fontWeight(.semibold)
        let rest = parts.count > 1 ? " · \(parts[1])" : ""
        Text("\(count)\(rest)")
            .font(.caption)
            .lineLimit(1)
    }
}
