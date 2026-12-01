import DesignKit
import GRDB
import OSLog
import SwiftUI
import WatchtowerCore

struct JiraBoardsSettingsView: View {
    @Environment(AppState.self) private var appState
    var onSelectBoard: (JiraBoard) -> Void = { _ in }
    @State private var boards: [JiraBoard] = []
    /// The enabled sites: the site menu and the site name on a row.
    @State private var sites: [JiraAccount] = []
    @State private var filter = JiraBoardFilter()
    /// The selection as of the last load, filter change or appear — what the
    /// list orders and filters by, so ticking a box neither moves nor hides
    /// the row under the cursor. The DB observation a toggle triggers does
    /// not refresh it.
    @State private var pinned: Set<String> = []
    @State private var observationTask: Task<Void, Never>?
    @State private var toggleError: String?

    @State private var isFetching = false
    // TODO: notifiedBoardIDs resets when the view is recreated. Consider @AppStorage or a static Set if persistent dedup is needed.
    @State private var notifiedBoardIDs: Set<Int> = []

    private var syncManager: JiraBoardSyncManager { .shared }
    /// Analysis runs are owned app-wide so leaving this screen mid-run does not
    /// discard the spinner, the failure, or the post-run refresh.
    private var analysisCenter: JiraBoardAnalysisCenter { .shared }
    private static let log = Logger(subsystem: "com.watchtower.desktop", category: "jira-boards")

    init(onSelectBoard: @escaping (JiraBoard) -> Void = { _ in }) {
        self.onSelectBoard = onSelectBoard
    }

    /// A list already loaded (design shots): with no database in the
    /// environment nothing replaces it.
    init(boards: [JiraBoard], sites: [JiraAccount], filter: JiraBoardFilter) {
        _boards = State(initialValue: boards)
        _sites = State(initialValue: sites)
        _filter = State(initialValue: filter)
        _pinned = State(initialValue: JiraBoardPicker.selected(boards))
    }

    var body: some View {
        SettingsSection(title: "Boards") {
            if boards.isEmpty {
                Text("No boards synced yet")
                    .foregroundStyle(.secondary)
            } else {
                JiraBoardFilterBar(filter: $filter, sites: sites)
                let shown = filter.apply(boards, pinned: pinned)
                if shown.isEmpty {
                    JiraBoardNoMatchRow(query: filter.query) { filter = JiraBoardFilter() }
                } else {
                    // Keyed on rowID, not id: raw board ids collide across
                    // connected sites (migration 00049).
                    ForEach(shown, id: \.rowID) { board in
                        boardRow(board)
                    }
                }
            }

            Button(action: fetchBoards) {
                HStack(spacing: 6) {
                    if isFetching {
                        ProgressView()
                            .controlSize(.small)
                    }
                    Text(boards.isEmpty ? "Fetch Boards" : "Refresh Boards")
                }
            }
            .disabled(isFetching)

            if let err = toggleError ?? analysisError {
                Text(err)
                    .font(.caption)
                    .foregroundStyle(.red)
            }
        }
        .onAppear {
            repin()
            startObserving()
            syncManager.onComplete = { [self] in
                if let db = appState.databaseManager {
                    loadBoards(db: db)
                }
            }
        }
        // An analysis writes its profile from the CLI subprocess, which GRDB's
        // ValueObservation cannot see — reload once each run finishes, whichever
        // screen started it.
        .onChange(of: analysisCenter.completedRuns) {
            if let db = appState.databaseManager {
                loadBoards(db: db)
            }
        }
        .onChange(of: filter) { repin() }
        .onDisappear { observationTask?.cancel() }
    }

    /// The site name shows on a row only when the list spans several sites.
    static func showsSiteColumn(filter: JiraBoardFilter, siteCount: Int) -> Bool {
        filter.accountID == nil && siteCount > 1
    }

    private func repin() {
        pinned = JiraBoardPicker.selected(boards)
    }

    private func siteName(_ board: JiraBoard) -> String? {
        sites.first { Int64($0.id) == board.accountID }?.displayName
    }

    private func boardRow(_ board: JiraBoard) -> some View {
        Button { onSelectBoard(board) } label: {
            HStack {
                VStack(alignment: .leading, spacing: 2) {
                    Text(board.name)
                        .fontWeight(.medium)
                    HStack(spacing: 6) {
                        Text(board.projectKey)
                            .font(.caption)
                            .foregroundStyle(.secondary)
                        if Self.showsSiteColumn(filter: filter, siteCount: sites.count), let site = siteName(board) {
                            Text(site)
                                .font(.caption)
                                .foregroundStyle(.secondary)
                                .lineLimit(1)
                        }
                        Text(board.boardType)
                            .font(.caption2)
                            .padding(.horizontal, 6)
                            .padding(.vertical, 2)
                            .background(
                                boardTypeBadgeColor(board.boardType),
                                in: Capsule()
                            )
                        analyzedBadge(board)
                        if board.isConfigChanged {
                            configChangedBadge
                        }
                    }
                }

                Spacer()

                if board.isConfigChanged {
                    reAnalyzeButton(board)
                }

                if syncManager.syncingBoardID == board.id {
                    syncProgressView
                } else {
                    Text("\(board.issueCount) issues")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }

                Toggle(
                    "",
                    isOn: Binding(
                        get: { board.isSelected },
                        set: { newValue in
                            toggleBoard(board, selected: newValue)
                        }
                    )
                )
                .labelsHidden()
                .toggleStyle(.switch)

                Image(systemName: "chevron.right")
                    .font(.caption)
                    .foregroundStyle(.tertiary)
            }
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .onAppear {
            checkAndNotifyConfigChange(board)
        }
    }

    // MARK: - Sync Progress

    private var syncProgressView: some View {
        HStack(spacing: 6) {
            ProgressView()
                .controlSize(.small)
            VStack(alignment: .trailing, spacing: 1) {
                if let p = syncManager.progress, p.done > 0 {
                    Text("\(p.done) issues")
                        .font(.caption)
                        .monospacedDigit()
                    HStack(spacing: 4) {
                        Text(syncPhaseLabel(p.status))
                            .font(.caption2)
                            .foregroundStyle(.secondary)
                        if let elapsed = syncManager.elapsedFormatted {
                            Text(elapsed)
                                .font(.caption2)
                                .foregroundStyle(.tertiary)
                        }
                    }
                } else {
                    Text("Starting sync...")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
            }
        }
    }

    private func syncPhaseLabel(_ status: String?) -> String {
        switch status {
        case "active": return "Active issues"
        case "active_done": return "Active done"
        case "closed": return "Closed issues"
        case "issues": return "Syncing"
        default: return "Syncing"
        }
    }

    // MARK: - Badges

    @ViewBuilder
    private func analyzedBadge(_ board: JiraBoard) -> some View {
        if !board.llmProfileJSON.isEmpty {
            Text("Analyzed")
                .font(.caption2)
                .foregroundStyle(.green)
                .padding(.horizontal, 6)
                .padding(.vertical, 2)
                .background(Color.green.opacity(0.15), in: Capsule())
        } else {
            Text("Not analyzed")
                .font(.caption2)
                .foregroundStyle(.secondary)
                .padding(.horizontal, 6)
                .padding(.vertical, 2)
                .background(Color.gray.opacity(0.15), in: Capsule())
        }
    }

    private var configChangedBadge: some View {
        Text("Config changed")
            .font(.caption2)
            .foregroundStyle(.orange)
            .padding(.horizontal, 6)
            .padding(.vertical, 2)
            .background(Color.orange.opacity(0.15), in: Capsule())
    }

    private func reAnalyzeButton(_ board: JiraBoard) -> some View {
        Button {
            toggleError = nil
            analysisCenter.start(board: board)
        } label: {
            HStack(spacing: 4) {
                if analysisCenter.isAnalyzing(board) {
                    ProgressView().controlSize(.mini)
                }
                Text("Re-analyze")
                    .font(.caption)
            }
        }
        .buttonStyle(.bordered)
        .controlSize(.small)
        .disabled(analysisCenter.isAnalyzing(board))
    }

    /// The first failed analysis among the listed boards, named so the message
    /// is readable in a shared error slot. Survives navigation with the run.
    private var analysisError: String? {
        for board in boards {
            if let err = analysisCenter.error(for: board) {
                return "\(board.name): \(err)"
            }
        }
        return nil
    }

    private func checkAndNotifyConfigChange(_ board: JiraBoard) {
        guard board.isConfigChanged,
              !notifiedBoardIDs.contains(board.id) else { return }
        notifiedBoardIDs.insert(board.id)
        NotificationService.shared
            .sendBoardConfigChangedNotification(boardName: board.name)
    }

    private func boardTypeBadgeColor(
        _ type: String
    ) -> Color {
        switch type {
        case "scrum": return .blue.opacity(0.2)
        case "kanban": return .green.opacity(0.2)
        default: return .gray.opacity(0.2)
        }
    }

    // MARK: - Toggle & Sync

    private func toggleBoard(_ board: JiraBoard, selected: Bool) {
        guard let cliPath = Constants.findCLIPath() else {
            toggleError = "Watchtower CLI not found"
            return
        }

        // Optimistically update local state so the toggle reflects immediately
        if let idx = boards.firstIndex(where: { $0.rowID == board.rowID }) {
            boards[idx].isSelected = selected
        }

        toggleError = nil
        let action = selected ? "select" : "deselect"

        Task.detached {
            let process = Process()
            process.executableURL = URL(fileURLWithPath: cliPath)
            process.arguments = [
                "jira", "--account", String(board.accountID),
                "boards", action, String(board.id)
            ]
            process.environment = await Constants.resolvedEnvironmentAsync()
            process.currentDirectoryURL =
                Constants.processWorkingDirectory()

            let output = await ProcessPipes.run(process)
            if output.exitCode == -1 { // launch failure
                await MainActor.run {
                    toggleError = "Failed to launch CLI"
                }
                return
            }
            let stderrData = Data(output.stderr.utf8)

            if process.terminationStatus != 0 {
                let stderr = String(
                    data: stderrData, encoding: .utf8
                )?.trimmingCharacters(
                    in: .whitespacesAndNewlines
                ) ?? ""
                await MainActor.run {
                    // Revert optimistic update on failure
                    if let idx = boards.firstIndex(where: { $0.rowID == board.rowID }) {
                        boards[idx].isSelected = !selected
                    }
                    toggleError = stderr.isEmpty
                        ? "Failed to \(action) board"
                        : String(stderr.prefix(200))
                }
            } else if selected {
                // Board was enabled — trigger initial sync.
                await MainActor.run {
                    syncManager.startSync(accountID: board.accountID, boardID: board.id)
                }
            }
        }
    }

    // MARK: - Observation

    private func startObserving() {
        guard let db = appState.databaseManager else { return }
        loadBoards(db: db)
        let dbPool = db.dbPool
        observationTask = Task {
            let observation = ValueObservation.tracking { db in
                try JiraQueries.fetchAllBoards(db)
            }
            do {
                for try await newBoards in observation.values(
                    in: dbPool
                ).dropFirst() {
                    guard !Task.isCancelled else { break }
                    self.boards = newBoards
                }
            } catch {
                // The list stops following the database: say so instead of
                // showing a list that silently goes stale.
                Self.log.error("board observation failed: \(error.localizedDescription, privacy: .public)")
                toggleError = "The board list stopped updating: \(error.localizedDescription)"
            }
        }
    }

    /// Reads the boards and the sites, then re-pins the selection: a load
    /// is one of the moments the list may reorder.
    private func loadBoards(db: DatabaseManager) {
        Task {
            let result = try? await db.dbPool.read { db in
                (try JiraQueries.fetchAllBoards(db), try JiraAccountQueries.fetchAll(db))
            }
            if let (loaded, accounts) = result {
                boards = loaded
                sites = JiraBoardPicker.sites(accounts, before: nil)
                if let id = filter.accountID, !sites.contains(where: { Int64($0.id) == id }) {
                    filter.accountID = nil
                }
                repin()
            }
        }
    }

    /// Refreshes the board list from every connected site. `jira boards` is
    /// account-scoped — without `--account` it errors out as soon as a second
    /// site is connected — so this walks the enabled accounts one at a time and
    /// reports whichever ones failed, leaving the sites that answered refreshed.
    private func fetchBoards() {
        guard let cliPath = Constants.findCLIPath() else {
            toggleError = "Watchtower CLI not found"
            return
        }
        guard let db = appState.databaseManager else {
            toggleError = "Database not available"
            return
        }

        isFetching = true
        toggleError = nil
        let dbPool = db.dbPool

        Task.detached {
            let calls: [(account: JiraAccount, arguments: [String])]
            do {
                let all = try await dbPool.read { db in
                    try JiraAccountQueries.fetchAll(db)
                }
                calls = JiraAccountFanOut.invocations(for: all, subcommand: ["boards"])
            } catch {
                await MainActor.run {
                    isFetching = false
                    toggleError = "Failed to load Jira accounts"
                }
                return
            }

            guard !calls.isEmpty else {
                await MainActor.run {
                    isFetching = false
                    toggleError = "No connected Jira sites"
                }
                return
            }

            var failures: [String] = []
            for call in calls {
                let failure = await JiraBoardsCLI.run(
                    cliPath: cliPath,
                    arguments: call.arguments,
                    fallbackMessage: "failed to fetch boards"
                )
                if let failure {
                    failures.append("\(call.account.displayName): \(failure)")
                }
            }

            let message = JiraAccountFanOut.failureMessage(failures)
            await MainActor.run {
                isFetching = false
                toggleError = message
            }
        }
    }
}

/// The board screens' CLI seam — every `watchtower jira boards …` call this
/// screen and `JiraBoardProfileView` fire goes through it, so none of them can
/// drop an exit code again.
enum JiraBoardsCLI {
    /// Runs `arguments`, returning nil on success or a user-facing message on
    /// failure (trimmed stderr, else `fallbackMessage` plus the exit status).
    static func run(
        cliPath: String,
        arguments: [String],
        fallbackMessage: String
    ) async -> String? {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: cliPath)
        process.arguments = arguments
        process.environment = await Constants.resolvedEnvironmentAsync()
        process.currentDirectoryURL = Constants.processWorkingDirectory()

        let output = await ProcessPipes.run(process).trimmed
        if output.exitCode == -1 { // launch failure
            return "Failed to launch CLI"
        }
        guard output.exitCode != 0 else { return nil }
        // With nothing on stderr the exit status is the only diagnostic left.
        return output.stderr.isEmpty
            ? "\(fallbackMessage) (exit \(output.exitCode))"
            : String(output.stderr.prefix(200))
    }
}
