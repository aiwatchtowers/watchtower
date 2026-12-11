import DesignKit
import SwiftUI
import WatchtowerCore

/// The project's Watchman tab (#2731 §4.2): its strip, the setup card
/// until who merges is saved, then the feed — a placeholder until the feed
/// lands (Task 12). The sessions panel and the asks panel stay beside it.
struct ProjectConsoleView: View {
    @Bindable var vm: WorkbenchesViewModel
    let project: Workbench
    let isSplit: Bool
    let isExpanded: Bool

    var body: some View {
        VStack(spacing: 0) {
            ProjectConsoleStrip(vm: vm, project: project, isSplit: isSplit, isExpanded: isExpanded)
            Divider()
            ScrollView {
                VStack(alignment: .leading, spacing: Spacing.large) {
                    WatchmanProjectSetupCard(workbenchID: project.id)
                }
                .frame(maxWidth: Self.maxWidth, alignment: .leading)
                .padding(Spacing.large)
                .frame(maxWidth: .infinity)
            }
        }
    }

    static let maxWidth: CGFloat = 760
}

/// The tab's strip: how many of the project's sessions are handed to the
/// Watchman and who merges, as in force; ⋯ and the gear open Project setup.
struct ProjectConsoleStrip: View {
    @Bindable var vm: WorkbenchesViewModel
    let project: Workbench
    var isSplit = false
    var isExpanded = false

    var body: some View {
        KitPaneStrip {
            HStack(spacing: Spacing.small) {
                Circle().fill(WatchmanArmControl.tone).frame(width: 7, height: 7)
                ProjectConsoleSummary(text: Self.summary(handed: handed, merge: merge))
            }
        } trailing: {
            Menu {
                Button {
                    vm.openProjectSetup(projectID: project.id)
                } label: {
                    Label("Project Setup…", systemImage: "gearshape")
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
