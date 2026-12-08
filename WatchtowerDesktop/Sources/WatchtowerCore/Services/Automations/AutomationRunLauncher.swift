import Foundation

/// Shows a start form (App: `AutomationStartFormPanel`, an `NSPanel`).
@MainActor
package protocol StartFormPresenting: AnyObject {
    /// Puts `model` up and returns when the panel closes. Run calls `submit`
    /// with `model.payload()`: nil means the CLI took it (the panel closes),
    /// else the message to show inline (the panel stays up). Cancel, Esc, a
    /// click outside or quitting closes it without a submit.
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

    package static let noPresenterMessage = "This automation's start form cannot be shown here"

    private let cli: AutomationsCLI
    private let presenter: StartFormPresenting?
    private var openModel: StartFormModel?

    package init(cli: AutomationsCLI, presenter: StartFormPresenting?) {
        self.cli = cli
        self.presenter = presenter
    }

    /// A start form is up.
    package var formIsOpen: Bool { openModel != nil }

    /// For a `confirm: true` recipe the form is the confirmation: no dialog
    /// before it.
    package static func formIsConfirmation(_ inputs: [StartFormField]) -> Bool {
        !inputs.isEmpty
    }

    /// Runs `subject` in its mode. With a form: a rerun (`remembered` = run
    /// `rerunOf`'s values) opens prefilled by `StartFormPrefill.values`, a
    /// new run with the defaults; the CLI's refusal of a Run stays in the
    /// form; closing it is `.cancelled`. Without a form it throws the CLI's
    /// refusal as before. While a form is up every run is `.cancelled` and
    /// the open form comes forward with "Finish this form first".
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
        guard !subject.inputs.isEmpty else {
            return try await perform(subject, rerunOf: rerunOf, input: nil)
        }
        guard let presenter else { throw NoPresenter() }
        let model = StartFormModel(
            subject: subject,
            initial: remembered.map { StartFormPrefill.values(schema: subject.inputs, from: $0) }
                ?? StartFormPrefill.defaults(subject.inputs),
            prefilled: remembered != nil
        )
        openModel = model
        defer { openModel = nil }
        var outcome = Outcome.cancelled
        await presenter.present(model) { [self] values in
            if let message = model.blockingMessage {
                model.inlineError = message
                return message
            }
            guard !model.isSubmitting else { return model.inlineError ?? Self.startingMessage }
            model.isSubmitting = true
            defer { model.isSubmitting = false }
            do {
                outcome = try await perform(subject, rerunOf: rerunOf, input: values)
                model.inlineError = nil
                return nil
            } catch {
                let message = AutomationsViewModel.message(for: error)
                model.inlineError = message
                return message
            }
        }
        return outcome
    }

    private static let startingMessage = "The run is starting"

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
