import SwiftUI
import WatchtowerKit

/// The Workbench tab's Automations segment (ask #692): the workbench's
/// automations with Run. Running is all the phone does; a `confirm: true`
/// recipe asks first.
struct WorkbenchAutomationsView: View {
    @Environment(AppEnvironment.self) private var env
    let replica: WorkbenchReplicaModel
    let writer: BoardWriter
    let workbenchID: Int64
    let now: Date

    var body: some View {
        let run = self.run
        let model = WorkbenchAutomationsModel(
            workbenchID: workbenchID, snapshot: replica.snapshot,
            grant: replica.snapshot.grant(for: env.linkedDevice?.deviceID), inFlight: writer.inFlight, now: now
        )
        ScrollView {
            LazyVStack(alignment: .leading, spacing: Spacing.regular) {
                if let notAllowed = model.notAllowed {
                    Text(notAllowed).font(.footnote).foregroundStyle(.secondary).textSelection(.enabled)
                }
                if let message = run.flow.message {
                    Text(message).font(.footnote).foregroundStyle(.red)
                }
                VStack(spacing: 0) {
                    ForEach(Array(model.rows.enumerated()), id: \.element.id) { index, row in
                        if index > 0 { CardRowDivider() }
                        AutomationRow(row: row, run: { run.tap(row.automation) }, dismiss: { run.dismiss($0) })
                    }
                }
                .card(padding: EdgeInsets(top: Spacing.tight, leading: Spacing.medium, bottom: Spacing.tight, trailing: Spacing.medium))
                Text(AutomationRunText.footer).font(.footnote).foregroundStyle(.secondary)
            }
            .padding(.horizontal, Spacing.large)
            .padding(.bottom, Spacing.large)
        }
        .background(Color(.systemBackground))
        // No dialog here: the Run confirmation is the Workbench tab host's (`TabSheetHost`). A fold builds this
        // segment again, and SwiftUI closes a dialog of a view it builds again and resets its binding, which
        // cleared the confirmation (#1538). On the host it closes once the segment is left or covered
        // (`AppNavigation.workbenchSegments`, `closeConfirmationOffScreen`) or the run is dropped with its workbench.
    }

    /// This workbench's run, kept by the navigation (`AppNavigation.automationRuns`); its start form and its
    /// confirmation open on the Workbench tab's host (`TabSheet.startForm`, `AppNavigation.confirmingRun`), so a
    /// fold keeps them.
    private var run: AutomationRunModel {
        Self.run(workbenchID, replica: replica, writer: writer, env: env)
    }

    /// The navigation's run for `workbenchID`, made on first use with the replica and writer given.
    static func run(_ workbenchID: Int64, replica: WorkbenchReplicaModel, writer: BoardWriter, env: AppEnvironment) -> AutomationRunModel {
        let navigation = env.navigation
        return navigation.automationRun(workbenchID) {
            let run = AutomationRunModel(workbenchID: workbenchID, replica: replica, writer: writer) { [weak env] in env?.linkedDevice?.deviceID }
            run.presentForm = { [weak run, weak navigation] form in
                guard let run, let navigation else { return }
                navigation.present(.startForm(form, .automations(run)), in: .workbench)
            }
            run.presentConfirmation = { [weak run, weak navigation] in
                guard let run, let navigation else { return }
                navigation.presentConfirmation(of: run)
            }
            return run
        }
    }
}

/// One automation: its kind and last run, and Run or why it does not run.
private struct AutomationRow: View {
    let row: WorkbenchAutomationsModel.Row
    let run: () -> Void
    let dismiss: (WorkbenchAutomationsModel.Failure) -> Void

    private static let insets = EdgeInsets(top: Spacing.regular, leading: 0, bottom: Spacing.regular, trailing: 0)

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.tight) {
            FlatRow(icon: row.icon, title: row.automation.name, titleLineLimit: 2, insets: Self.insets) {
                MetaLine(items: row.meta)
            } trailing: {
                trailing
            }
            if let failure = row.failure {
                HStack(alignment: .firstTextBaseline) {
                    Text(failure.message).font(.footnote).foregroundStyle(.red)
                    Spacer(minLength: Spacing.regular)
                    Button("Dismiss") { dismiss(failure) }.font(.footnote)
                }
                .padding(.bottom, Spacing.tight)
            }
        }
    }

    @ViewBuilder private var trailing: some View {
        switch row.action {
        case .run:
            Button(action: run) {
                Label(AutomationRunText.run, systemImage: "play.fill")
            }
            .buttonStyle(.bordered)
            .controlSize(.small)
            .accessibilityLabel("Run \(row.automation.name)")
        case let .sending(text):
            HStack(spacing: Spacing.tight) {
                ProgressView().controlSize(.small)
                Text(text).font(TypeScale.meta).foregroundStyle(.secondary)
            }
        case .running:
            Pill(text: AutomationRunText.running, tone: .blue)
        case let .unavailable(reason):
            Text(reason).font(TypeScale.meta).foregroundStyle(.tertiary)
        }
    }
}
