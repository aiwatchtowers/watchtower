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
    @State private var confirming: WorkbenchAutomation?
    /// The start form open for a recipe with one (#2683), and its recipe.
    @State private var form: StartFormSheetModel?
    @State private var formAutomation: WorkbenchAutomation?
    @State private var sendError: String?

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
                if let sendError {
                    Text(sendError).font(.footnote).foregroundStyle(.red)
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
            confirming.map { AutomationRunText.confirmTitle($0.name) } ?? "",
            isPresented: Binding(get: { confirming != nil }, set: { if !$0 { confirming = nil } }),
            titleVisibility: .visible,
            presenting: confirming
        ) { automation in
            Button(AutomationRunText.run) { submit(automation, sheet: nil) }
            Button("Cancel", role: .cancel) {}
        }
        .sheet(item: $form) { sheet in
            StartFormSheet(model: sheet, host: TowerHost(replica.snapshot.heartbeat, device: env.linkedDevice?.deviceID)) { filled in
                // The sheet is the confirmation of a `confirm: true` recipe.
                if let automation = formAutomation { submit(automation, sheet: filled) }
            }
        }
    }

    private func tap(_ automation: WorkbenchAutomation) {
        sendError = nil
        switch StartFormRoute(automation) {
        case .send: send(automation) { try await writer.runAutomation($0, workbenchID: workbenchID) }
        case .confirm: confirming = automation
        case let .form(fields):
            formAutomation = automation
            form = StartFormSheetModel(name: automation.name, fields: fields)
        case .unreadable: sendError = StartFormText.unreadable
        case .notAllowed: sendError = AutomationRunText.notAllowed(TowerHost(replica.snapshot.heartbeat, device: env.linkedDevice?.deviceID))
        }
    }

    /// The confirmation's or the sheet's Run: sent only when the automation is still what was presented; a changed
    /// one takes its new route (#2683).
    private func submit(_ presented: WorkbenchAutomation, sheet: StartFormSheetModel?) {
        let current = WorkbenchAutomationsModel.current(presented, workbenchID: workbenchID, in: replica.snapshot)
        switch WorkbenchAutomationsModel.submit(presented: presented, current: current) {
        case let .send(automation):
            if let sheet {
                send(automation) { try await writer.runAutomation($0, workbenchID: workbenchID, sheet: sheet) }
            } else {
                send(automation) { try await writer.runAutomation($0, workbenchID: workbenchID, confirmed: true) }
            }
        case let .reroute(changed): tap(changed)
        case let .refuse(message): sendError = message
        }
    }

    /// Sends the run with the automation as the replica holds it now.
    private func send(_ automation: WorkbenchAutomation, _ run: @escaping (WorkbenchAutomation) async throws -> Bool) {
        let current = WorkbenchAutomationsModel.current(automation, workbenchID: workbenchID, in: replica.snapshot)
        Task {
            do {
                sendError = nil
                _ = try await run(current)
            } catch {
                sendError = BoardWriteText.sendError(error)
            }
        }
    }

    private func dismiss(_ failure: WorkbenchAutomationsModel.Failure) {
        do {
            try writer.dismissRun(failure)
        } catch {
            sendError = error.localizedDescription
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
