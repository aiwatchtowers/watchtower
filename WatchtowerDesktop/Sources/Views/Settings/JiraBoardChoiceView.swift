import SwiftUI
import GRDB
import WatchtowerCore

/// The add-site sheet's second step (#572): Jira syncs only the boards picked
/// here, and a new site's boards arrive unselected. Fetches the board list of
/// the site the connect added (every enabled site when it added none —
/// `JiraBoardPicker.sites`) with `jira --account N boards`, lists them with
/// the current selection checked (searchable, All / Selected, a site menu
/// when there are several sites; `JiraBoardFilterBar`), and on Done writes
/// only the changes through `jira boards select|deselect`.
/// Skip leaves everything as it is; Connections → Jira and the Jira tabs' empty
/// states keep the Choose Jira boards action. No foreground sync and no
/// daemon restart here: the sheet's `JiraAccountsViewModel.finishBoardStep`
/// wires the daemon once, and the daemon syncs the chosen boards (and starts
/// the site's history backfill) on its own path.
///
/// With `confluence` (#573, the connect asked for Confluence too) the step
/// also selects the new site's recent Confluence spaces once, in the
/// background (`ConfluenceConnectSelection`), and shows one line naming them
/// — not a step of its own.
struct JiraBoardChoiceView: View {
    @Environment(AppState.self) private var appState

    /// Account ids read before the connect; nil lists every enabled site.
    let accountIDsBefore: Set<Int>?
    /// Set when the connect also requested Confluence (`--with-confluence`):
    /// selects the new site's recent spaces once and holds the line.
    var confluence: ConfluenceConnectSelection?
    /// Done (after its writes) or Skip.
    let onClose: () -> Void

    @State private var sites: [JiraAccount] = []
    @State private var boards: [JiraBoard] = []
    @State private var chosen: Set<String> = []
    @State private var filter = JiraBoardFilter()
    /// `chosen` as of the load or the last filter change: the list's order
    /// and the Selected filter, so ticking a box never moves or hides a row.
    @State private var pinned: Set<String> = []
    /// Set by the design-shot init: the list is given, nothing is fetched.
    private let preloaded: Bool
    @State private var isLoading = true
    @State private var isSaving = false
    /// A site's board fetch failed (or the read did): with nothing listed
    /// the step says it couldn't load, not that the site has no boards.
    @State private var loadFailed = false
    @State private var error: String?

    init(
        accountIDsBefore: Set<Int>?,
        confluence: ConfluenceConnectSelection? = nil,
        onClose: @escaping () -> Void
    ) {
        self.accountIDsBefore = accountIDsBefore
        self.confluence = confluence
        self.onClose = onClose
        preloaded = false
    }

    /// The list already fetched (design shots): no CLI call, no database.
    init(sites: [JiraAccount], boards: [JiraBoard], filter: JiraBoardFilter) {
        accountIDsBefore = nil
        confluence = nil
        onClose = {}
        preloaded = true
        let chosen = JiraBoardPicker.selected(boards)
        _sites = State(initialValue: sites)
        _boards = State(initialValue: boards)
        _chosen = State(initialValue: chosen)
        _pinned = State(initialValue: chosen)
        _filter = State(initialValue: filter)
        _isLoading = State(initialValue: false)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("Choose Boards")
                .font(.title2)
                .fontWeight(.bold)
            Text("Watchtower syncs issues only from the boards you pick. You can change this later in Boards.")
                .font(.caption)
                .foregroundStyle(.secondary)

            list
                .frame(maxHeight: .infinity)

            if let confluenceLine = confluence?.line {
                Text(confluenceLine)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .textSelection(.enabled)
            }

            if let error {
                Text(error)
                    .font(.caption)
                    .foregroundStyle(.red)
                    .textSelection(.enabled)
            }

            HStack {
                if isLoading || isSaving {
                    ProgressView().controlSize(.small)
                }
                Spacer()
                Button("Skip", action: onClose)
                    .disabled(isSaving)
                Button("Done") { Task { await save() } }
                    .buttonStyle(.borderedProminent)
                    .keyboardShortcut(.defaultAction)
                    .disabled(isLoading || isSaving)
            }
        }
        .task { if !preloaded { await load() } }
        .task { await confluence?.run(accountIDsBefore: accountIDsBefore) }
        .onChange(of: filter) { pinned = chosen }
    }

    @ViewBuilder
    private var list: some View {
        if isLoading {
            Text("Loading boards…")
                .foregroundStyle(.secondary)
        } else if boards.isEmpty {
            VStack(alignment: .leading, spacing: 8) {
                Text(loadFailed ? "Couldn't load boards." : "No boards found on this site.")
                    .foregroundStyle(.secondary)
                Button("Try Again") { Task { await load() } }
            }
        } else {
            VStack(alignment: .leading, spacing: Spacing.regular) {
                JiraBoardFilterBar(filter: $filter, sites: sites)
                let shown = filter.apply(boards, pinned: pinned)
                if shown.isEmpty {
                    JiraBoardNoMatchRow(query: filter.query) { filter = JiraBoardFilter() }
                    Spacer(minLength: 0)
                } else {
                    List(shown, id: \.rowID, rowContent: row)
                        .listStyle(.bordered)
                }
            }
        }
    }

    private func row(_ board: JiraBoard) -> some View {
        Toggle(isOn: binding(for: board)) {
            VStack(alignment: .leading, spacing: 2) {
                Text(board.name)
                HStack(spacing: Spacing.compact) {
                    Text(board.projectKey)
                    // Several sites under All sites: say which one.
                    if JiraBoardsSettingsView.showsSiteColumn(filter: filter, siteCount: sites.count),
                       let site = sites.first(where: { Int64($0.id) == board.accountID }) {
                        Text(site.displayName)
                    }
                }
                .font(.caption)
                .foregroundStyle(.secondary)
            }
        }
        .toggleStyle(.checkbox)
    }

    private func binding(for board: JiraBoard) -> Binding<Bool> {
        Binding(
            get: { chosen.contains(board.rowID) },
            set: { isOn in
                if isOn { chosen.insert(board.rowID) } else { chosen.remove(board.rowID) }
            }
        )
    }

    /// Fetches the listed sites' boards from Jira, then reads them back.
    /// A failed fetch still lists what the database already has.
    private func load() async {
        isLoading = true
        error = nil
        loadFailed = false
        defer { isLoading = false }
        guard let pool = appState.databaseManager?.dbPool else {
            error = "Database not available"
            loadFailed = true
            return
        }
        guard let cliPath = Constants.findCLIPath() else {
            error = "Watchtower CLI not found"
            loadFailed = true
            return
        }
        do {
            let accounts = try await pool.read { db in try JiraAccountQueries.fetchAll(db) }
            sites = JiraBoardPicker.sites(accounts, before: accountIDsBefore)
            if let id = filter.accountID, !sites.contains(where: { Int64($0.id) == id }) {
                filter.accountID = nil
            }
            var failures: [String] = []
            for call in JiraAccountFanOut.invocations(for: sites, subcommand: ["boards"]) {
                if let failure = await JiraBoardsCLI.run(
                    cliPath: cliPath, arguments: call.arguments, fallbackMessage: "failed to fetch boards"
                ) {
                    failures.append("\(call.account.displayName): \(failure)")
                }
            }
            let all = try await pool.read { db in try JiraQueries.fetchAllBoards(db) }
            boards = JiraBoardPicker.boards(all, of: sites)
            chosen = JiraBoardPicker.selected(boards)
            pinned = chosen
            error = JiraAccountFanOut.failureMessage(failures)
            loadFailed = !failures.isEmpty
        } catch {
            self.error = "Failed to load boards: \(error.localizedDescription)"
            loadFailed = true
        }
    }

    /// Writes the changed selections; on a failure the sheet stays open with
    /// the message, so Done can be pressed again.
    private func save() async {
        let calls = JiraBoardPicker.invocations(for: boards, chosen: chosen)
        guard !calls.isEmpty else {
            onClose()
            return
        }
        guard let cliPath = Constants.findCLIPath() else {
            error = "Watchtower CLI not found"
            return
        }
        isSaving = true
        error = nil
        var failures: [String] = []
        for arguments in calls {
            if let failure = await JiraBoardsCLI.run(
                cliPath: cliPath, arguments: arguments, fallbackMessage: "failed to save the board choice"
            ) {
                failures.append(failure)
            }
        }
        isSaving = false
        if let message = JiraAccountFanOut.failureMessage(failures) {
            error = message
            return
        }
        onClose()
    }
}
