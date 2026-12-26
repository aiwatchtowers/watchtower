import ChatUI
import SwiftUI
import WatchtowerCore

/// Project setup's Worktrees section (#2987 spec §4.5): what happens to a
/// session's worktree after it ends, which folders in it are caches, and what
/// the workbench's worktrees take on disk. Every change runs
/// `watchtower workbench worktree-cleanup`; the screen shows the answer, never
/// an edit of its own.
struct ProjectSetupWorktreesSection: View {
    let vm: WorkbenchesViewModel
    let projectID: Int64
    @State private var busy = false
    @State private var draft: String

    init(vm: WorkbenchesViewModel, projectID: Int64, initialDraft: String = "") {
        self.vm = vm
        self.projectID = projectID
        _draft = State(initialValue: initialDraft)
    }

    static let emptyText = "No cache folders found in this project's files. Add one if your build leaves one."
    static let addPlaceholder = "Folder inside the worktree, e.g. .cache"
    static let cacheFooter = "Agents can add or remove folders here through the workbench tool. Each change shows who made it."

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.large) {
            if let state = vm.worktreeCleanup[projectID] {
                modeSection(state)
                foldersSection(state)
                diskSection
            } else if vm.worktreeCleanupErrors[projectID] == nil {
                ProgressView().controlSize(.small)
            }
            if let error = vm.worktreeCleanupErrors[projectID] {
                Text(error)
                    .font(.caption)
                    .foregroundStyle(Tone.error)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        .task(id: projectID) { await vm.loadWorktreeCleanup(projectID: projectID) }
    }

    private func modeSection(_ state: WorktreeCleanupSettings) -> some View {
        let mode = state.modeValue
        return SettingsSection(title: "After a session ends") {
            SettingRow(title: "Clean up", caption: mode.caption) {
                Picker("Clean up", selection: Binding(
                    get: { mode },
                    set: { write(.mode($0.rawValue)) }
                )) {
                    ForEach(WorktreeCleanupMode.allCases, id: \.self) { Text($0.title).tag($0) }
                }
                .labelsHidden()
                .fixedSize()
                .disabled(busy)
            }
        }
    }

    private func foldersSection(_ state: WorktreeCleanupSettings) -> some View {
        SettingsSection(title: "Cache folders", footer: Self.cacheFooter) {
            if state.folders.isEmpty {
                Text(Self.emptyText).font(.caption).foregroundStyle(.secondary)
            }
            ForEach(state.folders) { folder in row(folder) }
            ForEach(state.detectErrors, id: \.folder) { failure in
                Text("\(failure.folder): \(failure.error)")
                    .font(.caption)
                    .foregroundStyle(Tone.warning)
                    .fixedSize(horizontal: false, vertical: true)
            }
            addField
        }
    }

    @ViewBuilder private func row(_ folder: WorktreeCacheFolder) -> some View {
        if folder.isDetected {
            SettingRow(title: folder.path, caption: folder.caption()) {
                Toggle(folder.path, isOn: Binding(
                    get: { folder.enabled },
                    set: { write($0 ? .on(folder.path) : .off(folder.path)) }
                ))
                .labelsHidden()
                .disabled(busy)
            }
        } else {
            SettingRow(title: folder.path, caption: folder.caption()) {
                Button {
                    write(.remove(folder.path))
                } label: {
                    Image(systemName: "minus.circle")
                }
                .buttonStyle(.kitQuiet)
                .help("Remove \(folder.path) from the cache folders")
                .accessibilityLabel("Remove \(folder.path)")
                .disabled(busy)
            }
        }
    }

    private var addField: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            HStack(spacing: Spacing.medium) {
                TextField(Self.addPlaceholder, text: $draft)
                    .textFieldStyle(.kit)
                    .onSubmit(add)
                Button("Add", action: add)
                    .buttonStyle(.kitSecondary)
                    .controlSize(.small)
                    .disabled(busy || draft.trimmingCharacters(in: .whitespaces).isEmpty)
            }
            if let refusal = vm.worktreeCleanupRefusals[projectID] {
                Text(refusal)
                    .font(.caption)
                    .foregroundStyle(Tone.error)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
    }

    private var diskSection: some View {
        SettingsSection(title: "On disk") {
            SettingRow(title: "Worktrees of this workbench", caption: vm.worktreeDisk[projectID]?.line ?? "—") {
                Button("Clean Up…") { vm.openCleanupScreen(projectID: projectID) }
                    .buttonStyle(.kitSecondary)
                    .controlSize(.small)
            }
        }
    }

    /// After an accepted add the field empties, unless the owner typed
    /// something else while the write ran.
    static func shouldClearDraft(_ draft: String, submitted: String) -> Bool {
        draft.trimmingCharacters(in: .whitespaces) == submitted
    }

    private func add() {
        ComposedText.commit()
        let text = draft.trimmingCharacters(in: .whitespaces)
        guard !busy, !text.isEmpty else { return }
        write(.add(text)) {
            if Self.shouldClearDraft(draft, submitted: text) { draft = "" }
        }
    }

    /// One write; the screen waits for the answer. `applied` runs only when
    /// the CLI took the change (a refused add keeps the typed text).
    private func write(_ change: WorktreeCleanupChange, applied: @escaping () -> Void = {}) {
        guard !busy else { return }
        busy = true
        Task {
            if await vm.setWorktreeCleanup(projectID: projectID, change: change) { applied() }
            busy = false
        }
    }
}
