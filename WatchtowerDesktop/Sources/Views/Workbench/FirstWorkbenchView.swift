import SwiftUI
import WatchtowerCore

/// The Workbench tab while there is no workbench (quiet start, screen 5):
/// what a workbench is, then Choose Folder…, the one button that opens the
/// macOS panel. A create that failed says why here.
struct FirstWorkbenchView: View {
    let vm: WorkbenchesViewModel
    /// Remove is offered only while the module is not set up: not after the
    /// last workbench was deleted.
    let modules: ModuleStateStore?
    let chooseFolder: () -> Void

    static let title = "A workbench is a folder where agents work for you"
    static let text = """
        Choose a folder with your project, or make an empty one. Watchtower adds its setup files there, \
        keeps a board of tasks and starts an agent. The agent reads the folder and suggests the first tasks. \
        It creates them only after you agree.
        """
    static let watchmanLine =
        "Watchman answers agents in a workbench. Make one first, then turn Watchman on from Home."

    var body: some View {
        VStack(spacing: Spacing.medium) {
            Image(systemName: "folder.badge.gearshape")
                .font(.largeTitle)
                .foregroundStyle(.secondary)
                .accessibilityHidden(true)
            Text(Self.title).font(.headline).multilineTextAlignment(.center)
            Text(Self.text)
                .foregroundStyle(.secondary)
                .multilineTextAlignment(.center)
                .frame(maxWidth: PaneWidth.narrowPage)
            if vm.explainsForWatchman {
                Text(Self.watchmanLine)
                    .font(.callout)
                    .multilineTextAlignment(.center)
                    .frame(maxWidth: PaneWidth.narrowPage)
            }
            HStack(spacing: Spacing.regular) {
                if vm.isCreating { ProgressView().controlSize(.small) }
                Button("Choose Folder…", action: chooseFolder)
                    .buttonStyle(.kitPrimary)
                    .disabled(vm.isCreating)
                if let modules, modules.presence(.workbench) == .notSetUp {
                    ModuleRemoveButton(row: ModuleTable.row(.workbench), store: modules)
                        .disabled(vm.isCreating)
                }
            }
            ForEach([vm.errorMessage, modules?.errors[.workbench]].compactMap { $0 }, id: \.self) { reason in
                Text(reason)
                    .font(.caption)
                    .foregroundStyle(Tone.error)
                    .multilineTextAlignment(.center)
                    .textSelection(.enabled)
                    .frame(maxWidth: PaneWidth.narrowPage)
            }
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .padding()
        .onDisappear { vm.explanationDisappeared() }
    }
}

/// The workbench list's header, in the chat history's shape ("Chats" + New
/// Chat): its folder button leads to the explanation while there is no workbench.
struct WorkbenchListHeader: View {
    let vm: WorkbenchesViewModel
    let openPanel: () -> Void

    var body: some View {
        HStack(spacing: Spacing.regular) {
            Text("Workbenches").font(.headline)
            Spacer(minLength: 4)
            if vm.isCreating { ProgressView().controlSize(.small) }
            Button { vm.addWorkbench(from: .openFolder, openPanel: openPanel) } label: {
                Image(systemName: "folder.badge.plus")
            }
            .buttonStyle(.borderless)
            // The page, already on screen, has the button.
            .disabled(vm.isCreating || vm.pageShowsError)
            .help("Open Folder…")
            .accessibilityLabel("Open Folder…")
        }
        .padding(.horizontal, Spacing.medium)
        .padding(.vertical, Spacing.regular)
    }
}
