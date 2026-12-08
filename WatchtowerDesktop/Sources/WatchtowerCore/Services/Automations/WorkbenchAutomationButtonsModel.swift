import Foundation

/// The workbench header's ⚡ automations menu (spec §12.4): what a click
/// does, how each item looks. A click on a runnable button only queues
/// a run through `AutomationsViewModel.runNow` (`automations run <id>
/// --json`, AUTO-09); every other state opens something instead.
package enum WorkbenchAutomationButtonsModel {
    package enum Action: Equatable, Sendable {
        /// A `confirm: true` recipe: "Run <label>?" first.
        case confirmThenRun(label: String)
        case run
        /// A run in progress opens on its card; no second run starts.
        case openRun(Int64)
        /// The card of an unconfirmed recipe (its banner leads to the editor, which confirms).
        case openConfirmSheet
        case openCard
    }

    /// An active run wins over the recipe's state: it is what the owner
    /// wants to see, and a second click must not start another. A start
    /// form is a `confirm` recipe's confirmation: no dialog before it.
    package static func action(for button: AutomationHeaderButton) -> Action {
        if let runID = button.activeRunID { return .openRun(runID) }
        switch button.state {
        case .runnable: return button.confirm && !button.hasInputs ? .confirmThenRun(label: button.label) : .run
        case .needsConfirmation: return .openConfirmSheet
        case .disabled, .parseError: return .openCard
        }
    }

    /// What a click does instead of a run, or why the button is dimmed; nil
    /// for a runnable one (the view says "Run <label>"). An active run wins,
    /// as it does in `action(for:)`.
    package static func help(for button: AutomationHeaderButton) -> String? {
        if button.activeRunID != nil { return "Running — show the run" }
        return switch button.state {
        case .runnable: nil
        case .needsConfirmation: "Needs your confirmation"
        case .disabled: "Disabled"
        case .parseError: "Parse error"
        }
    }

    /// A queued, running or waiting run, or the run call still in flight.
    package static func isSpinning(_ button: AutomationHeaderButton, busy: Bool) -> Bool {
        button.activeRunID != nil || busy
    }

    /// Any button spinning: the ⚡ menu's label shows progress instead of the bolt.
    package static func isAnyActive(_ buttons: [AutomationHeaderButton], busy: Set<Int64>) -> Bool {
        buttons.contains { isSpinning($0, busy: busy.contains($0.automationID)) }
    }

    /// A menu item's text: the label, plus what a click does instead of a run.
    package static func menuTitle(for button: AutomationHeaderButton) -> String {
        help(for: button).map { "\(button.label) — \($0)" } ?? button.label
    }

    package static func confirmTitle(label: String) -> String {
        "Run \(label)?"
    }

    /// A click decided against the automation as it is now: `action` and
    /// `button` from that snapshot (a form added or removed since the list
    /// was read is honoured), and `automation`, the snapshot a run then
    /// uses. nil `automation` when it could not be read: the list's button
    /// decides and the run reads it once more.
    package struct Click {
        package let action: Action
        package let button: AutomationHeaderButton
        package let automation: Automation?

        package init(action: Action, button: AutomationHeaderButton, automation: Automation?) {
            self.action = action
            self.button = button
            self.automation = automation
        }

        /// The dialog's **Run** of a `.confirmThenRun` click: the same snapshot.
        package var confirmed: Self { Self(action: .run, button: button, automation: automation) }
    }

    /// A click on `button`. Only a runnable one reads the automation again;
    /// a start form already up comes forward first and nothing else happens
    /// (D15). A failed read throws (the menu shows it) — never the stale
    /// listed action; an automation gone since runs by id and the CLI answers.
    @MainActor
    package static func click(_ button: AutomationHeaderButton, vm: AutomationsViewModel) async throws -> Click? {
        let listed = action(for: button)
        switch listed {
        case .run, .confirmThenRun:
            if vm.launcher.bringOpenFormForward() { return nil }
            guard let automation = try await vm.currentAutomation(button.automationID) else {
                return Click(action: listed, button: button, automation: nil)
            }
            let now = AutomationQueries.headerButton(automation, activeRunID: button.activeRunID)
            return Click(action: action(for: now), button: now, automation: automation)
        default:
            return Click(action: listed, button: button, automation: nil)
        }
    }

    /// The failure alert closed after showing `shown`: the shared error is
    /// cleared only when it is the one shown (the Automations tab would show
    /// it again); a read error of the menu's own leaves it alone.
    @MainActor
    package static func dismissFailure(shown: String, vm: AutomationsViewModel) {
        if vm.lastError == shown { vm.lastError = nil }
    }

    /// Carries out `click`: a run uses its snapshot. See `perform(_:on:vm:open:)`.
    @MainActor
    @discardableResult
    package static func perform(
        _ click: Click,
        vm: AutomationsViewModel,
        open: (_ automationID: Int64, _ runID: Int64?) -> Void
    ) async -> Bool {
        if click.action == .run, let automation = click.automation {
            return await vm.runNow(automation) == .done
        }
        return await perform(click.action, on: click.button, vm: vm, open: open)
    }

    /// Carries out a click. `.confirmThenRun` does nothing here: the view
    /// shows the dialog, whose **Run** performs `.run`. `open` shows the
    /// Automations tab on an automation's card, with a run's steps open.
    /// False only when the run call failed (`vm.lastError` says why) or
    /// another call on the automation was in flight.
    @MainActor
    @discardableResult
    package static func perform(
        _ action: Action,
        on button: AutomationHeaderButton,
        vm: AutomationsViewModel,
        open: (_ automationID: Int64, _ runID: Int64?) -> Void
    ) async -> Bool {
        switch action {
        case .confirmThenRun:
            break
        case .run:
            return await vm.runNow(button.automationID) == .done
        case let .openRun(runID):
            open(button.automationID, runID)
        case .openConfirmSheet:
            vm.pendingConfirmID = button.automationID
            open(button.automationID, nil)
        case .openCard:
            open(button.automationID, nil)
        }
        return true
    }
}
