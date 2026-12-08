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
    package let inputs: [StartFormField]
    package let mode: Mode

    package init(id: Int64, name: String, lead: String, inputs: [StartFormField], mode: Mode) {
        self.id = id
        self.name = name
        self.lead = lead
        self.inputs = inputs
        self.mode = mode
    }

    /// A saved automation's subject: its name, lead and indexed form.
    package init(automation: Automation, mode: Mode = .run) {
        self.init(id: automation.id, name: automation.name,
                  lead: QuickRunCatalog.descriptionLead(automation.recipeText),
                  inputs: automation.inputs, mode: mode)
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
    /// A rerun's values from an earlier run (the panel's "Rerun: values
    /// from run #R" note).
    package let prefilled: Bool
    /// What Run sends, number fields included once their text parses and fits.
    package private(set) var values: [String: StartFormValue]
    /// Each number field's text as typed (the default or prefill shown first).
    package private(set) var numberText: [String: String]
    /// Each number field's message while its text cannot be sent.
    package private(set) var fieldErrors: [String: String] = [:]
    /// The CLI's refusal of the last Run (or why Run sent nothing), shown
    /// under the form; nil after a Run the CLI took.
    package var inlineError: String?
    /// Above the buttons: "Finish this form first" (a second manual run while
    /// this form is up, D15); the next edit clears it.
    package var notice: String?
    /// A Run is on its way to the CLI.
    package var isSubmitting = false

    @ObservationIgnored private let decimalSeparator: String

    package init(
        subject: StartFormSubject,
        initial: [String: StartFormValue],
        prefilled: Bool,
        locale: Locale = .current
    ) {
        self.subject = subject
        self.prefilled = prefilled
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
    /// break as a space.
    package func setText(_ text: String, for key: String) {
        guard let field = field(key) else { return }
        values[key] = .string(field.type == .text ? Self.oneLine(text) : text)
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

    /// Go's `checkInputRange` text.
    private static func rangeMessage(_ n: Double, _ field: StartFormField) -> String? {
        if let min = field.min, n < min { return "\(field.label) must be at least \(format(min))" }
        if let max = field.max, n > max { return "\(field.label) must be at most \(format(max))" }
        return nil
    }

    /// 7 → "7", 7.5 → "7.5".
    static func format(_ n: Double) -> String {
        n == n.rounded() && abs(n) < 1e15 ? String(Int64(n)) : String(n)
    }

    private static func oneLine(_ text: String) -> String {
        // "\r\n" is one Character: one space for it.
        String(text.map { $0.unicodeScalars.contains { StartFormPrefill.lineBreaks.contains($0) } ? " " : $0 })
    }
}
