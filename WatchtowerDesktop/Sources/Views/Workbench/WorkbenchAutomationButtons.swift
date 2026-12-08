import SwiftUI
import WatchtowerCore

/// The workbench's `trigger.button` automations as one ⚡ menu in its header
/// (spec §12.4), plus **New Automation…**. What a click does is
/// `WorkbenchAutomationButtonsModel`'s; a runnable click only queues a run
/// (AUTO-09). Built by the
/// page from `AppState` (its view model, the run opener),
/// so the header needs no `AppState` in the environment.
struct WorkbenchAutomationsMenu: View {
    let project: Workbench
    let vm: AutomationsViewModel
    /// Opens an automation's card, with one run open when given.
    let openRun: (_ automationID: Int64, _ runID: Int64?) -> Void
    /// **New Automation…** (nil: the item is left out).
    var onNewAutomation: (() -> Void)?
    /// The `confirm: true` button whose "Run <label>?" is up.
    @State private var confirming: WorkbenchAutomationButtonsModel.Click?
    /// A failed run call: its label and the CLI's stderr.
    @State private var failure: (label: String, message: String)?

    var body: some View {
        let buttons = vm.headerButtons(projectID: project.id)
        Group {
            if !buttons.isEmpty || onNewAutomation != nil {
                Menu {
                    ForEach(buttons) { button in
                        Button(WorkbenchAutomationButtonsModel.menuTitle(for: button)) {
                            click(button, vm: vm)
                        }
                        .disabled(vm.busy[button.automationID] != nil)
                    }
                    if let onNewAutomation {
                        if !buttons.isEmpty { Divider() }
                        Button("New Automation…", action: onNewAutomation)
                    }
                } label: {
                    if WorkbenchAutomationButtonsModel.isAnyActive(buttons, busy: Set(vm.busy.keys)) {
                        ProgressView().controlSize(.mini)
                    } else {
                        Image(systemName: "bolt")
                    }
                }
                .menuStyle(.button)
                .buttonStyle(.kitIcon(isOn: false))
                .menuIndicator(.hidden)
                .fixedSize()
                .help("Automations of this workbench")
                .accessibilityLabel("Automations")
            }
        }
        // The poll is slow off the Automations tab: opening a workbench
        // reads now, so a new recipe or a finished run shows at once.
        .onAppear { vm.refresh() }
        .alert(
            WorkbenchAutomationButtonsModel.confirmTitle(label: confirming?.button.label ?? ""),
            isPresented: Binding(get: { confirming != nil }, set: { if !$0 { confirming = nil } }),
            presenting: confirming
        ) { pending in
            Button("Run") { perform(pending.confirmed, vm: vm) }
            Button("Cancel", role: .cancel) {}
        }
        .alert(
            "Could not run \(failure?.label ?? "the automation")",
            isPresented: Binding(get: { failure != nil }, set: { if !$0 { dismissFailure(vm) } })
        ) {
            Button("OK", role: .cancel) {}
        } message: {
            Text(failure?.message ?? "")
        }
    }

    /// The alert showed `vm.lastError`; dismissing it clears it, so the
    /// Automations tab does not show the same failure again.
    private func dismissFailure(_ vm: AutomationsViewModel) {
        failure = nil
        vm.lastError = nil
    }

    /// "Ask first" and the start form are decided from the automation as it
    /// is at the click; the dialog's **Run** then runs that same snapshot.
    private func click(_ button: AutomationHeaderButton, vm: AutomationsViewModel) {
        Task {
            let click: WorkbenchAutomationButtonsModel.Click
            do {
                guard let read = try await WorkbenchAutomationButtonsModel.click(button, vm: vm) else { return }
                click = read
            } catch {
                failure = (button.label, "Could not read the automation: \(error.localizedDescription)")
                return
            }
            if case .confirmThenRun = click.action {
                confirming = click
                return
            }
            await run(click, vm: vm)
        }
    }

    private func perform(_ click: WorkbenchAutomationButtonsModel.Click, vm: AutomationsViewModel) {
        Task { await run(click, vm: vm) }
    }

    private func run(_ click: WorkbenchAutomationButtonsModel.Click, vm: AutomationsViewModel) async {
        let ok = await WorkbenchAutomationButtonsModel.perform(click, vm: vm, open: openRun)
        if !ok { failure = (click.button.label, vm.lastError ?? "The automation did not start.") }
    }
}
