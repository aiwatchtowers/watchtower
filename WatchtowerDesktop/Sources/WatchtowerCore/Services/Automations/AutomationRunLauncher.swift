import Foundation

/// Shows a start form (App: `AutomationStartFormPanel`, an `NSPanel`).
@MainActor
package protocol StartFormPresenting: AnyObject {
    /// Puts `model` up and returns when the panel closes. Run calls `submit`
    /// with `model.payload()`: nil means the CLI took it (the panel closes),
    /// else the message to show inline (`model.inlineError`; the panel stays
    /// up). Cancel, Esc, a click outside or quitting closes it without a
    /// submit — but not while `model.isSubmitting`: Run, Cancel and Esc are
    /// off then, and the panel waits for the submit's answer. (The launcher
    /// still waits for an in-flight submit if a panel closes anyway, so a
    /// queued run is never reported cancelled.)
    func present(_ model: StartFormModel, submit: @escaping @MainActor ([String: StartFormValue]) async -> String?) async
    /// Brings the open panel forward (a second manual run while it is up).
    func bringForward()
}

/// The one gate of every manual run on the Mac (spec §3.1): the palette,
/// the tray, the keys, the card's Run now and Dry run, the workbench ⚡ menu,
/// the Inbox's Run Now, Rerun and the editor's Dry run. A recipe without a
/// start form runs exactly as before (same CLI args); one with a form shows
/// it first and sends its values as `--input`. One form at a time (D15).
@MainActor
package final class AutomationRunLauncher {
    package enum Outcome: Equatable, Sendable {
        case ran(AutomationsCLI.RunResult)
        case dryRan(AutomationsCLI.DryRunResult)
        case previewed(AutomationDraftEntry.Result)
        /// The form closed without a run, or another form was already up.
        case cancelled
    }

    /// Thrown for a recipe with a form where no panel can show it: the run
    /// is never started without its form.
    package struct NoPresenter: LocalizedError {
        package var errorDescription: String? { AutomationRunLauncher.noPresenterMessage }
    }

    /// Thrown for a recipe whose form this build cannot read: it is never
    /// run as if it had none.
    package struct FormUnreadable: LocalizedError {
        package var errorDescription: String? { AutomationRunLauncher.formUnreadableMessage }
    }

    package static let noPresenterMessage = "This automation's start form cannot be shown here"
    package static let formUnreadableMessage = "This automation's start form can't be read here — update Watchtower"

    /// One open form's Run: the submit on its way and what it queued.
    @MainActor
    private final class Submission {
        var inFlight: Task<String?, Never>?
        var outcome = Outcome.cancelled
    }

    private let cli: AutomationsCLI
    private let presenter: StartFormPresenting?
    private var openModel: StartFormModel?

    package init(cli: AutomationsCLI, presenter: StartFormPresenting?) {
        self.cli = cli
        self.presenter = presenter
    }

    /// A start form is up, or its Run is still on its way.
    package var formIsOpen: Bool { openModel != nil }

    /// For a `confirm: true` recipe the form is the confirmation: no dialog
    /// before it.
    package static func formIsConfirmation(_ inputs: [StartFormField]) -> Bool {
        !inputs.isEmpty
    }

    /// Runs `subject` in its mode. With a form: a rerun (`remembered` = run
    /// `rerunOf`'s values) opens prefilled by `StartFormPrefill.values` and
    /// names run `rerunOf`, a new run opens with the defaults; the CLI's
    /// refusal of a Run stays in the form; closing it is `.cancelled`.
    /// Without a form it throws the CLI's refusal as before. While a form is
    /// up every run is `.cancelled` and the open form comes forward with
    /// "Finish this form first". A form this build cannot read throws
    /// `FormUnreadable`.
    package func run(
        _ subject: StartFormSubject,
        rerunOf: Int64? = nil,
        remembered: [String: StartFormValue]? = nil
    ) async throws -> Outcome {
        if let open = openModel {
            open.notice = StartFormModel.finishFirstNotice
            presenter?.bringForward()
            return .cancelled
        }
        if subject.formUnreadable { throw FormUnreadable() }
        guard !subject.inputs.isEmpty else {
            return try await perform(subject, rerunOf: rerunOf, input: nil)
        }
        guard let presenter else { throw NoPresenter() }
        let model = StartFormModel(
            subject: subject,
            initial: remembered.map { StartFormPrefill.values(schema: subject.inputs, from: $0) }
                ?? StartFormPrefill.defaults(subject.inputs),
            rerunOf: remembered == nil ? nil : rerunOf
        )
        openModel = model
        defer { openModel = nil }
        let submission = Submission()
        await presenter.present(model) { [self] values in
            await submit(values, model: model, submission: submission, subject: subject, rerunOf: rerunOf)
        }
        // A panel that closed mid-submit: the run may be queued; wait for it.
        if let inFlight = submission.inFlight { _ = await inFlight.value }
        return submission.outcome
    }

    /// One Run press. A press while one is on its way sends nothing and
    /// gets that press's answer; a press after a queued run sends nothing.
    private func submit(
        _ values: [String: StartFormValue],
        model: StartFormModel,
        submission: Submission,
        subject: StartFormSubject,
        rerunOf: Int64?
    ) async -> String? {
        if let inFlight = submission.inFlight { return await inFlight.value }
        guard submission.outcome == .cancelled else { return nil }
        if let message = model.blockingMessage {
            model.inlineError = message
            return message
        }
        model.inlineError = nil
        model.isSubmitting = true
        let task = Task { [self] () -> String? in
            defer {
                model.isSubmitting = false
                submission.inFlight = nil
            }
            do {
                submission.outcome = try await perform(subject, rerunOf: rerunOf, input: values)
                return nil
            } catch {
                let message = AutomationsViewModel.message(for: error)
                model.inlineError = message
                return message
            }
        }
        submission.inFlight = task
        return await task.value
    }

    private func perform(
        _ subject: StartFormSubject,
        rerunOf: Int64?,
        input: [String: StartFormValue]?
    ) async throws -> Outcome {
        switch subject.mode {
        case .run:
            return .ran(try await cli.run(subject.id, rerunOf: rerunOf, input: input))
        case .dryRun:
            return .dryRan(try await cli.dryRun(subject.id, input: input))
        case let .preview(text, slug, workbench, builtin):
            return .previewed(try await cli.preview(text: text, slug: slug, workbench: workbench, builtin: builtin,
                                                    input: input))
        }
    }
}
