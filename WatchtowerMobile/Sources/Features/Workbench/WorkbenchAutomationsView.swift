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
    /// The confirmation, the start form (#2683) and the line under the rows.
    @State private var flow = AutomationRunFlow()

    var body: some View {
        let model = WorkbenchAutomationsModel(
            workbenchID: workbenchID, snapshot: replica.snapshot,
            grant: replica.snapshot.grant(for: env.linkedDevice?.deviceID), inFlight: writer.inFlight, now: now
        )
        ScrollView {
            LazyVStack(alignment: .leading, spacing: Spacing.regular) {
                if let notAllowed = model.notAllowed {
                    Text(notAllowed).font(.footnote).foregroundStyle(.secondary).textSelection(.enabled)
                }
                if let message = flow.message {
                    Text(message).font(.footnote).foregroundStyle(.red)
                }
                VStack(spacing: 0) {
                    ForEach(Array(model.rows.enumerated()), id: \.element.id) { index, row in
                        if index > 0 { CardRowDivider() }
                        AutomationRow(row: row, run: { tap(row.automation) }, dismiss: { dismiss($0) })
                    }
                }
                .card(padding: EdgeInsets(top: Spacing.tight, leading: Spacing.medium, bottom: Spacing.tight, trailing: Spacing.medium))
                Text(AutomationRunText.footer).font(.footnote).foregroundStyle(.secondary)
            }
            .padding(.horizontal, Spacing.large)
            .padding(.bottom, Spacing.large)
        }
        .background(Color(.systemBackground))
        .confirmationDialog(
            flow.confirming.map { AutomationRunText.confirmTitle($0.name) } ?? "",
            isPresented: Binding(get: { flow.confirming != nil }, set: { shown in
                guard !shown else { return }
                flow.confirming = nil
                closed()
            }),
            titleVisibility: .visible,
            presenting: flow.confirming
        ) { automation in
            Button(AutomationRunText.run) { submit(automation, sheet: nil) }
            Button("Cancel", role: .cancel) {}
        }
        .sheet(item: $flow.form, onDismiss: closed) { sheet in
            StartFormSheet(model: sheet, host: host) { filled in
                // The sheet is the confirmation of a `confirm: true` recipe.
                if let automation = flow.formAutomation { submit(automation, sheet: filled) }
            }
        }
    }

    private var host: TowerHost { TowerHost(replica.snapshot.heartbeat, device: env.linkedDevice?.deviceID) }

    private func tap(_ automation: WorkbenchAutomation) {
        send(flow.tap(automation, notAllowed: AutomationRunText.notAllowed(host)))
    }

    /// The confirmation's or the sheet's Run: sent only when the automation is still what was presented; a changed
    /// one takes its new route once the sheet or dialog has closed (#2683).
    private func submit(_ presented: WorkbenchAutomation, sheet: StartFormSheetModel?) {
        let current = WorkbenchAutomationsModel.lookup(presented, workbenchID: workbenchID, in: replica.snapshot)
        send(flow.submit(presented, current: current, sheet: sheet))
        // The dialog may have closed before its button's action ran.
        if flow.confirming == nil, flow.form == nil { closed() }
    }

    /// The sheet or dialog finished closing: a waiting re-route presents now.
    private func closed() {
        send(flow.dismissed(notAllowed: AutomationRunText.notAllowed(host)))
    }

    /// Sends the run with the automation as the replica holds it now, checked again right before the writer: one
    /// that changed or left the workbench meanwhile sends nothing and shows why.
    private func send(_ send: AutomationRunFlow.Send?) {
        guard let send else { return }
        Task {
            let presented = switch send {
            case let .run(automation, _), let .sheet(automation, _): automation
            }
            let current = WorkbenchAutomationsModel.lookup(presented, workbenchID: workbenchID, in: replica.snapshot)
            guard let fresh = flow.revalidate(send, current: current) else { return }
            do {
                switch fresh {
                case let .run(automation, confirmed):
                    try await writer.runAutomation(automation, workbenchID: workbenchID, confirmed: confirmed)
                case let .sheet(automation, sheet):
                    try await writer.runAutomation(automation, workbenchID: workbenchID, sheet: sheet)
                }
            } catch {
                flow.message = BoardWriteText.sendError(error)
            }
        }
    }

    private func dismiss(_ failure: WorkbenchAutomationsModel.Failure) {
        do {
            try writer.dismissRun(failure)
        } catch {
            flow.message = error.localizedDescription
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
