import SwiftUI
import WatchtowerCore

/// Project setup's "Automations" section (was Agent Settings') (#2596, spec §5): one row per live
/// bench folder, the main one first — In Git / Only on This Mac, what git
/// does with the folder's recipes, and **Remove from Git…** for recipes an
/// exclude cannot hide. Every change runs `watchtower workbench folder
/// automations`; the section writes nothing itself.
struct AgentSettingsAutomationsSection: View {
    let model: FolderAutomationsViewModel
    let workbenchID: Int64
    /// `WorkbenchesViewModel.benchFolders` of this workbench; nil until read.
    let folders: BenchFolders?
    /// Why `folders` could not be read, if it could not.
    let foldersError: String?
    /// Reads `folders` when nothing has read them yet.
    let loadFolders: () async -> Void
    /// The push center; nil before the database is open.
    var pushes: (any FolderPushStatuses)?
    /// The folder whose **Remove from Git…** waits for its confirmation.
    @State private var confirming: Int64?

    static let dialogTitle = "Remove these recipes from git?"
    static let dialogMessage = "Watchtower stages their removal with `git rm --cached`. The files stay in this folder; "
        + "another checkout that pulls the commit loses its copies, so copy them somewhere outside that checkout first. "
        + "Commit the change yourself."

    /// Reads again when the bench's folders change — a folder moved by
    /// `workbench folder locate` keeps its id, so its path is in the key.
    private var loadKey: [String] {
        guard let folders else { return ["\(workbenchID)", "unread"] }
        return ["\(workbenchID)", "\(folders.homeID ?? 0)"] + folders.live.map { "\($0.id):\($0.folderPath)" }
    }

    /// The sheet's item: any dismissal is a Cancel.
    var question: Binding<PushQuestion?> {
        Binding(get: { model.pendingPushQuestion }, set: { if $0 == nil { model.cancelPush() } })
    }

    var body: some View {
        SettingsSection(title: "Automations", footer: FolderAutomationsRow.footer) {
            let rows = model.folderRows
            switch FolderAutomationsPlaceholder.of(folders: folders, foldersError: foldersError, rows: rows) {
            case .loading: ProgressView().controlSize(.small)
            case .empty: caption(FolderAutomationsPlaceholder.emptyText)
            case .failed(let error): caption(error, color: Tone.error)
            case nil: EmptyView()
            }
            ForEach(rows, id: \.folderID) { row in
                rowView(row)
            }
        }
        .task(id: loadKey) {
            guard let folders else {
                await loadFolders()
                return
            }
            await model.load(workbenchID: workbenchID, folders: folders)
        }
        .task {
            model.pushes = pushes
            await model.refreshPushes()
        }
        .onChange(of: model.readPushes, initial: true) { model.pushesChanged() }
        .sheet(item: question) { question in
            PushRecipesSheet(question: question) {
                model.cancelPush()
            } push: {
                Task { await model.confirmPush() }
            }
        }
        .confirmationDialog(
            Self.dialogTitle,
            isPresented: Binding(get: { confirming != nil }, set: { if !$0 { confirming = nil } }),
            titleVisibility: .visible,
            presenting: confirming
        ) { folderID in
            Button("Remove from Git") { Task { await model.untrack(folderID: folderID) } }
            Button("Cancel", role: .cancel) {}
        } message: { _ in
            Text(LocalizedStringKey(Self.dialogMessage))
        }
    }

    private func rowView(_ row: FolderAutomationsRow) -> some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            SettingRow(title: row.name) {
                if row.showsPicker {
                    picker(row)
                        .disabled(!row.pickerEnabled)
                }
            }
            if row.isLoading {
                HStack(spacing: Spacing.small) {
                    ProgressView().controlSize(.mini)
                    caption(FolderAutomationsRow.readingCaption)
                }
            }
            ForEach(row.captions, id: \.self) { caption($0) }
            ForEach(row.warnings, id: \.self) { caption($0, color: Tone.warning) }
            if let error = row.error {
                caption(error, color: Tone.error)
            }
            if row.offersRemove {
                caption(FolderAutomationsRow.trackedHeader)
                VStack(alignment: .leading, spacing: Spacing.tight) {
                    ForEach(row.stillInGit, id: \.self) { path in
                        Text(path)
                            .font(.caption.monospaced())
                            .foregroundStyle(.secondary)
                            .textSelection(.enabled)
                    }
                }
                .padding(.leading, Spacing.medium)
                HStack {
                    Spacer(minLength: Spacing.medium)
                    Button("Remove from Git…") { confirming = row.folderID }
                        .buttonStyle(.kitSecondary)
                        .controlSize(.small)
                        .disabled(!row.removeEnabled)
                }
            }
        }
        .padding(.bottom, Spacing.small)
        .accessibilityElement(children: .contain)
    }

    private func picker(_ row: FolderAutomationsRow) -> some View {
        KitSegmentedPicker(
            title: "Automations in \(row.name)",
            selection: Binding(
                get: { row.selection },
                set: { mode in
                    guard let mode, mode != row.selection else { return }
                    Task { await model.set(mode, folderID: row.folderID) }
                }
            ),
            segments: [
                KitSegment<FolderAutomationsMode?>(value: FolderAutomationsMode.git, title: "In Git"),
                KitSegment<FolderAutomationsMode?>(value: FolderAutomationsMode.local, title: "Only on This Mac")
            ]
        )
    }

    private func caption(_ text: String, color: Color = .secondary) -> some View {
        Text(text)
            .font(.caption)
            .foregroundStyle(color)
            .fixedSize(horizontal: false, vertical: true)
    }
}

/// The question In Git asks before it pushes recipes that were only on this
/// Mac (spec D10, §6).
struct PushRecipesSheet: View {
    let question: PushQuestion
    let cancel: () -> Void
    let push: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.medium) {
            Text(verbatim: question.title).font(.headline)
            Text(verbatim: question.message)
                .fixedSize(horizontal: false, vertical: true)
            HStack(spacing: Spacing.regular) {
                Spacer()
                Button("Cancel", role: .cancel, action: cancel)
                    .buttonStyle(.kitSecondary)
                    .keyboardShortcut(.cancelAction)
                Button("Push and Switch", action: push)
                    .buttonStyle(.kitPrimary)
                    .keyboardShortcut(.defaultAction)
            }
        }
        .padding(Spacing.page)
        .frame(width: 440)
    }
}
