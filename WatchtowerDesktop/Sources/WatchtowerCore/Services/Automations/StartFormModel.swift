import Foundation
import Observation

/// What a start form starts (spec §3.1): the automation, the panel's title
/// and lead, its fields, and which command Run sends.
package struct StartFormSubject: Equatable, Sendable {
    package enum Mode: Equatable, Sendable {
        /// `automations run` (card Run now, palette, tray, keys, Rerun).
        case run
        /// `automations dry-run` (the card's Dry run).
        case dryRun
        /// `automations preview --stdin` of the editor's draft `text` (the
        /// Look step's Dry run, D9).
        case preview(text: String, slug: String?, workbench: Int64?, builtin: String?)
    }

    package let id: Int64
    package let name: String
    /// The description's first paragraph (`QuickRunCatalog.descriptionLead`),
    /// the text today's confirm dialog shows.
    package let lead: String
    /// The form Run fills; `[]` runs without one (no `--input`).
    package let inputs: [StartFormField]
    package let mode: Mode
    /// The recipe has a form this build cannot read: the launcher refuses
    /// to run it rather than run it without its form.
    package let formUnreadable: Bool

    package init(
        id: Int64,
        name: String,
        lead: String,
        inputs: [StartFormField],
        mode: Mode,
        formUnreadable: Bool = false
    ) {
        self.id = id
        self.name = name
        self.lead = lead
        self.inputs = inputs
        self.mode = mode
        self.formUnreadable = formUnreadable
    }

    /// A saved automation's subject: its name, lead and indexed form. A
    /// built-in or a watch recipe takes no start form values (the CLI
    /// refuses `--input` for them): no form.
    package init(automation: Automation, mode: Mode = .run) {
        let takesInput = !automation.isBuiltin && !automation.isWatchRecipe
        self.init(id: automation.id, name: automation.name,
                  lead: QuickRunCatalog.descriptionLead(automation.recipeText),
                  inputs: takesInput ? automation.inputs : [], mode: mode,
                  formUnreadable: takesInput && automation.inputsUnreadable)
    }

    /// The editor's Dry run of draft `text` (`preview`): the form
    /// `validate --json` read (`fields.inputs`), none for a built-in's copy
    /// or a watch draft (a `sync` trigger), which take no values.
    package static func preview(
        text: String,
        slug: String?,
        workbench: Int64?,
        builtin: String?,
        name: String,
        fields: AutomationsCLI.ValidateResult.Fields?
    ) -> Self {
        let takesInput = builtin == nil && !runsAtSlot(recipeText: text)
        return Self(id: 0, name: name, lead: QuickRunCatalog.descriptionLead(text),
                    inputs: takesInput ? fields?.inputs ?? [] : [],
                    mode: .preview(text: text, slug: slug, workbench: workbench, builtin: builtin),
                    formUnreadable: takesInput && fields?.inputsUnreadable == true)
    }

    /// Whether the frontmatter's `trigger:` is `sync` — `trigger: {sync: …}`
    /// or a `sync:` key on the block under `trigger:`.
    package static func runsAtSlot(recipeText: String) -> Bool {
        guard let block = RecipeFrontmatter.block(in: recipeText) else { return false }
        var underTrigger = false
        for raw in block.split(separator: "\n", omittingEmptySubsequences: false) {
            let line = raw.hasSuffix("\r") ? raw.dropLast() : raw
            let content = line.drop { $0 == " " || $0 == "\t" }
            let indented = content.count < line.count
            if !indented {
                underTrigger = false
                guard content.hasPrefix("trigger:") else { continue }
                let rest = content.dropFirst("trigger:".count).trimmingCharacters(in: .whitespaces)
                if rest.isEmpty {
                    underTrigger = true
                } else if rest.hasPrefix("{") {
                    let key = rest.dropFirst().drop { $0 == " " }
                    if key.hasPrefix("sync:") || key.hasPrefix("\"sync\":") { return true }
                }
            } else if underTrigger, content.hasPrefix("sync:") || content.hasPrefix("\"sync\":") {
                return true
            }
        }
        return false
    }
}

/// The open start form's state (spec §3.1): the values Run sends, the
/// number fields' typed text, the CLI's refusal shown inline and the "Finish
/// this form first" notice. The panel (App) draws it; `AutomationRunLauncher`
/// sends it.
@MainActor
@Observable
package final class StartFormModel {
    package static let finishFirstNotice = "Finish this form first"

    package let subject: StartFormSubject
    /// The run whose values prefilled this form (a Rerun, D8): the panel's
    /// "Rerun: values from run #R". nil for a new form.
    package let rerunOf: Int64?
    package var prefilled: Bool { rerunOf != nil }
    /// What Run sends, number fields included once their text parses and fits.
    package private(set) var values: [String: StartFormValue]
    /// Each number field's text as typed (the default or prefill shown first).
    package private(set) var numberText: [String: String]
    /// Each number field's message while its text cannot be sent.
    package private(set) var fieldErrors: [String: String] = [:]
    /// The CLI's refusal of the last Run (or why Run sent nothing), shown
    /// under the form; cleared when a Run starts.
    package var inlineError: String?
    /// Above the buttons: "Finish this form first" (a second manual run while
    /// this form is up, D15); the next edit clears it.
    package var notice: String?
    /// A Run is on its way to the CLI: Run, Cancel and Esc are off
    /// (`StartFormPresenting`).
    package var isSubmitting = false

    @ObservationIgnored private let decimalSeparator: String

    package init(
        subject: StartFormSubject,
        initial: [String: StartFormValue],
        rerunOf: Int64? = nil,
        locale: Locale = .current
    ) {
        self.subject = subject
        self.rerunOf = rerunOf
        values = initial
        decimalSeparator = locale.decimalSeparator ?? "."
        var texts: [String: String] = [:]
        for field in subject.inputs where field.type == .number {
            if case let .number(n)? = initial[field.key] { texts[field.key] = Self.format(n) } else { texts[field.key] = "" }
        }
        numberText = texts
    }

    /// Why Run cannot send yet: the first required field left empty or
    /// number field that does not parse or fit; nil when it can.
    package var blockingMessage: String? {
        for field in subject.inputs {
            if let message = fieldErrors[field.key] { return message }
            if field.required, isMissing(values[field.key]) { return Self.requiredMessage(field) }
        }
        return nil
    }

    /// Run is on: nothing blocks it and no Run is in flight.
    package var canRun: Bool { blockingMessage == nil && !isSubmitting }

    /// What Run sends.
    package func payload() -> [String: StartFormValue] { values }

    /// A text, textarea or select value. A one-line text field takes a line
    /// break as a space; a text keeps "" (sent as ""), a select cleared to ""
    /// has no choice (the key is left out).
    package func setText(_ text: String, for key: String) {
        guard let field = field(key) else { return }
        switch field.type {
        case .select where text.isEmpty: values[key] = nil
        case .text: values[key] = .string(Self.oneLine(text))
        default: values[key] = .string(text)
        }
        edited()
    }

    package func setToggle(_ on: Bool, for key: String) {
        guard field(key) != nil else { return }
        values[key] = .bool(on)
        edited()
    }

    /// A number field's text: `.` or the locale's decimal separator, the
    /// same rule as the phone. Empty leaves the value out (the CLI fills an
    /// optional field's default; a required one blocks Run).
    package func setNumberText(_ text: String, for key: String) {
        guard let field = field(key), field.type == .number else { return }
        numberText[key] = text
        let trimmed = text.trimmingCharacters(in: .whitespaces)
        if trimmed.isEmpty {
            values[key] = nil
            fieldErrors[key] = field.required ? Self.requiredMessage(field) : nil
        } else if let n = parseNumber(trimmed) {
            if let message = Self.rangeMessage(n, field) {
                values[key] = nil
                fieldErrors[key] = message
            } else {
                values[key] = .number(n)
                fieldErrors[key] = nil
            }
        } else {
            values[key] = nil
            fieldErrors[key] = "\(field.label) must be a number"
        }
        edited()
    }

    private func edited() {
        notice = nil
    }

    private func field(_ key: String) -> StartFormField? {
        subject.inputs.first { $0.key == key }
    }

    private func isMissing(_ value: StartFormValue?) -> Bool {
        switch value {
        case nil: true
        case let .string(s)?: s.isEmpty
        default: false
        }
    }

    /// A finite decimal: digits with one optional `.` (or the locale's
    /// separator) and an optional exponent; never `nan`, `inf` or an overflow.
    private func parseNumber(_ text: String) -> Double? {
        let normalised = decimalSeparator == "." ? text : text.replacingOccurrences(of: decimalSeparator, with: ".")
        guard normalised.wholeMatch(of: #/[+-]?(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?/#) != nil,
              let n = Double(normalised), n.isFinite else { return nil }
        return n
    }

    private static func requiredMessage(_ field: StartFormField) -> String {
        "\(field.label) is required"
    }

    /// Go's `checkInputRange` text, numbers as Go's `formatInputNumber`
    /// writes them (`1e+06`).
    private static func rangeMessage(_ n: Double, _ field: StartFormField) -> String? {
        if let min = field.min, n < min { return "\(field.label) must be at least \(StartFormValue.goNumberText(min))" }
        if let max = field.max, n > max { return "\(field.label) must be at most \(StartFormValue.goNumberText(max))" }
        return nil
    }

    /// A number field's starting text: 7 → "7", 7.5 → "7.5" (no exponent,
    /// for editing).
    static func format(_ n: Double) -> String {
        n == n.rounded() && abs(n) < 1e15 ? String(Int64(n)) : String(n)
    }

    private static func oneLine(_ text: String) -> String {
        // "\r\n" is one Character: one space for it.
        String(text.map { $0.unicodeScalars.contains { StartFormPrefill.lineBreaks.contains($0) } ? " " : $0 })
    }
}
