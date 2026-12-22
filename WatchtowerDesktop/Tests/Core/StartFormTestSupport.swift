import Foundation
@testable import WatchtowerCore

/// A start-form presenter for the run paths' tests: records each form it
/// is shown and runs `onPresent` while that form is "up"; returning from it
/// is the panel closing (no submit = Cancel).
@MainActor
final class RecordingStartFormPresenter: StartFormPresenting {
    typealias Submit = @MainActor ([String: StartFormValue]) async -> String?

    private(set) var presented: [StartFormModel] = []
    private(set) var broughtForward = 0
    var onPresent: (StartFormModel, @escaping Submit) async -> Void = { _, _ in }

    func present(_ model: StartFormModel, submit: @escaping Submit) async {
        presented.append(model)
        await onPresent(model, submit)
    }

    func bringForward() {
        broughtForward += 1
    }

    private(set) var dismissed = 0
    private var dismissWaiter: CheckedContinuation<Void, Never>?
    /// Called once the form is "up" in `holdingUntilDismissed`.
    var onUp: () -> Void = {}

    func dismiss() {
        dismissed += 1
        dismissWaiter?.resume()
        dismissWaiter = nil
    }

    /// A form that stays up until `dismiss()`; with `submitting`, Run is
    /// pressed first with those text values typed in.
    static func holdingUntilDismissed(
        submitting typed: [String: String]? = nil
    ) -> RecordingStartFormPresenter {
        let presenter = RecordingStartFormPresenter()
        presenter.onPresent = { [weak presenter] model, submit in
            guard let presenter else { return }
            await withCheckedContinuation { (waiter: CheckedContinuation<Void, Never>) in
                presenter.dismissWaiter = waiter
                presenter.onUp()
                if let typed {
                    for (key, text) in typed { model.setText(text, for: key) }
                    Task { @MainActor in _ = await submit(model.payload()) }
                }
            }
        }
        return presenter
    }

    /// Submits the form as it opened (its defaults or prefill), then closes.
    static func submittingAsIs() -> RecordingStartFormPresenter {
        let presenter = RecordingStartFormPresenter()
        presenter.onPresent = { model, submit in _ = await submit(model.payload()) }
        return presenter
    }
}

/// The sample form of the run paths' tests (the mockup's ACME report):
/// a required select and a number with a default.
enum StartFormSample {
    static let inputsJSON = #"[{"key":"project","label":"Project","type":"select","options":["WT","OPS"],"required":true},"#
        + #"{"key":"days","label":"Days back","type":"number","default":7,"min":1,"max":90}]"#
}
