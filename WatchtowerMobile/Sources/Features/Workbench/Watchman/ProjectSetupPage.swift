import Observation
import SwiftUI
import WatchtowerKit
import WatchtowerSync

enum ProjectSetupText {
    static let title = "Project setup"
    static let workflow = "Workflow"
    static let instructions = "Session instructions"
    static let procedure = "Target procedure"
    static let board = "Board"
    static let watchman = "Watchman"
    static let none = "None"
    static let footer = "Who merges, who approves and the goal change here; the rest is read-only."
}

/// The workflow part of `orchestrator_setup-<id>` for the page. A record that does not open keeps the last one.
@MainActor
@Observable
final class ProjectSetupSource {
    private(set) var setup: OrchestratorSetup?
    @ObservationIgnored private var token: AnyObject?

    init(reading: WatchmanSetupReading, workbenchID: Int64) {
        token = reading.observeSetup(workbenchID: workbenchID) { [weak self] payload in
            guard let self else { return }
            if payload == nil {
                setup = nil
            } else if let read = OrchestratorSetup.decode(payload) {
                setup = read
            }
        }
    }
}

/// Project setup from the workbench switcher's Project Setup… (orchestrator spec §5, D14): who merges, who approves and the goal edit
/// here through #2730's Watchman section; instructions, procedure and columns only read.
struct ProjectSetupPage: View {
    let setup: OrchestratorSetup?
    let settings: WatchmanSettingsModel
    let policyOff: Bool
    var host: TowerHost = .mac

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: Spacing.large) {
                if setup?.limitsTruncated == true {
                    Text(WatchmanTowerText.truncated(host)).font(TypeScale.meta).foregroundStyle(.secondary)
                }
                section(ProjectSetupText.workflow) {
                    ProjectSetupField(title: ProjectSetupText.instructions, text: setup?.instructions)
                    ProjectSetupField(title: ProjectSetupText.procedure, text: setup?.procedure)
                    readOnlyLine
                }
                if let columns = setup?.columns, !columns.isEmpty {
                    section(ProjectSetupText.board) {
                        ForEach(columns) { column in
                            VStack(alignment: .leading, spacing: Spacing.tight) {
                                HStack {
                                    Text(column.title).font(.subheadline)
                                    Spacer()
                                    Text(column.status).font(TypeScale.code).foregroundStyle(.secondary)
                                }
                                if !column.description.isEmpty {
                                    Text(column.description).font(TypeScale.meta).foregroundStyle(.secondary)
                                }
                            }
                        }
                        readOnlyLine
                    }
                }
                WatchmanSectionLabel(text: ProjectSetupText.watchman)
                WatchmanSettingsSection(model: settings)
                Text(ProjectSetupText.footer).font(TypeScale.meta).foregroundStyle(.secondary)
            }
            .padding(Spacing.large)
        }
        .scrollDismissesKeyboard(.interactively)
        .background(Color(.systemBackground))
        .navigationTitle(ProjectSetupText.title)
        .navigationBarTitleDisplayMode(.inline)
    }

    private var readOnlyLine: some View {
        Text(WatchmanTowerText.readOnly(host, policyOff: policyOff)).font(TypeScale.meta).foregroundStyle(.secondary)
    }

    private func section(_ title: String, @ViewBuilder content: () -> some View) -> some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            WatchmanSectionLabel(text: title)
            VStack(alignment: .leading, spacing: Spacing.regular) { content() }
                .frame(maxWidth: .infinity, alignment: .leading)
                .card(.plain)
        }
    }

}

/// One read-only text of the setup, drawn whole: the owner reads all of the instructions and the procedure here.
struct ProjectSetupField: View {
    let title: String
    let text: String?

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            Text(title).font(TypeScale.kind).foregroundStyle(.secondary)
            Text(text.flatMap { $0.isEmpty ? nil : $0 } ?? ProjectSetupText.none)
                .font(.subheadline)
                .fixedSize(horizontal: false, vertical: true)
                .textSelection(.enabled)
        }
    }
}

/// The page over the app's replica: the setup record through the same reader as the Watchman settings.
struct ProjectSetupScreen: View {
    @Environment(AppEnvironment.self) private var env
    let replica: WorkbenchReplicaModel
    let workbenchID: Int64
    @State private var source: ProjectSetupSource?

    var body: some View {
        ProjectSetupPage(
            setup: source?.setup, settings: env.watchmanSettings.model(workbenchID: workbenchID),
            policyOff: ProjectSetupPolicy.policyOff(replica.snapshot.heartbeat),
            host: TowerHost(replica.snapshot.heartbeat, device: replica.snapshot.grant(for: env.linkedDevice?.deviceID)?.deviceID))
        .task(id: workbenchID) {
            if let reading = env.watchmanSettings.reading {
                source = ProjectSetupSource(reading: reading, workbenchID: workbenchID)
            }
        }
    }
}
