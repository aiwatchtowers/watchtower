import AppKit
import DesignKit
import SwiftUI
@testable import WatchtowerCore
@testable import WatchtowerDesktop

/// The automation start form panel's states (spec 2026-12-08 §3.1, #2683
/// Task 5), on the mockup's sample recipe "Weekly project report" (neutral
/// `ACME` data): filled, a field out of range, the CLI's refusal with the
/// "Finish this form first" notice, a rerun's prefill, a Run on its way.
@MainActor
enum StartFormShotFixtures {
    static let inputs = [
        StartFormField(key: "project", label: "Project", type: .select, options: ["ACME", "Example"], required: true),
        StartFormField(key: "note", label: "Note", type: .textarea),
        StartFormField(key: "only_draft", label: "Only draft, do not send", type: .toggle, defaultValue: .bool(true)),
        StartFormField(key: "days", label: "Days back", type: .number, defaultValue: .number(7), min: 1, max: 90)
    ]

    static var shots: [DesignShot] {
        [
            shot("automation-start-form") { model in
                model.setText("ACME", for: "project")
                model.setText("Focus on the release blockers", for: "note")
            },
            shot("automation-start-form-error") { model in
                model.setNumberText("120", for: "days")
            },
            shot("automation-start-form-refused") { model in
                model.setText("ACME", for: "project")
                model.inlineError = "the start form changed after this run was queued; run it again"
                model.notice = StartFormModel.finishFirstNotice
            },
            shot("automation-start-form-prefilled", rerunOf: 41,
                 initial: ["project": .string("ACME"), "note": .string("Focus on the release blockers"),
                           "only_draft": .bool(false), "days": .number(14)]) { _ in },
            shot("automation-start-form-submitting") { model in
                model.setText("ACME", for: "project")
                model.isSubmitting = true
            }
        ]
    }

    private static func shot(
        _ name: String,
        rerunOf: Int64? = nil,
        initial: [String: StartFormValue]? = nil,
        _ edit: @escaping @MainActor (StartFormModel) -> Void
    ) -> DesignShot {
        DesignShot(name: name, size: NSSize(width: PaneWidth.narrowPage, height: 0)) {
            let subject = StartFormSubject(
                id: 1, name: "Weekly project report",
                lead: "Collects the week's issues of a project and drafts a status note.",
                inputs: inputs, mode: .run)
            let model = StartFormModel(subject: subject, initial: initial ?? StartFormPrefill.defaults(inputs),
                                       rerunOf: rerunOf, locale: Locale(identifier: "en_US"))
            edit(model)
            return AnyView(StartFormView(model: model, run: {}, cancel: {}))
        }
    }
}
