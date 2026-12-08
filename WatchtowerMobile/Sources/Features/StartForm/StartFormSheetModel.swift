import Foundation
import Observation
import UIKit
import WatchtowerInterface
import WatchtowerKit
import WatchtowerSync

/// The fixed texts of the start form sheet (#2683). Lines that name the tower live in `TowerHost`
/// (`startFormFooter`, `startFormOnTower`).
enum StartFormText {
    static let run = "Run"
    static let cancel = "Cancel"
    /// A form this build cannot read: the recipe never runs without it.
    static let unreadable = "Update Watchtower to fill this form"
    static let choose = "Choose"
    /// The automation changed on the tower while its confirmation or form was up, and can no longer run.
    static let changed = "This automation changed on your tower — look at it again before running it"

    static func required(_ label: String) -> String { "\(label) is required" }
    static func notANumber(_ label: String) -> String { "\(label) must be a number" }
}

/// Where a manual run goes (#2683): straight out as today, through the
/// confirmation (`confirm: true` without a form), through the start form
/// sheet (which is then also the confirmation), or nowhere — a form this
/// build cannot read, or (Inbox) a phone the tower does not let run
/// automations with values.
enum StartFormRoute: Equatable {
    case send
    case confirm
    case form([StartFormField])
    case unreadable
    case notAllowed

    /// A workbench automation's Run (its row offers Run only with the start-sessions grant).
    init(_ automation: WorkbenchAutomation) {
        if automation.inputsUnreadable {
            self = .unreadable
        } else if !automation.inputs.isEmpty {
            self = .form(automation.inputs)
        } else {
            self = automation.asksFirst ? .confirm : .send
        }
    }

    /// An Inbox card's Run Now: its automation's form (`automation.inputs`, absent without one). Sending values
    /// needs the start-sessions grant, as the workbench's Run does: without it the form does not open.
    init(card: InboxCard, startSessionsAllowed: Bool) {
        switch StartFormField.decodeList(card.automation?.inputs?.data) {
        case nil: self = .unreadable
        case let fields? where !fields.isEmpty: self = startSessionsAllowed ? .form(fields) : .notAllowed
        default: self = .send
        }
    }
}

/// The open start form sheet's state (#2683, spec §4): the values Run sends,
/// each number field's typed text and why Run is off. A new sheet opens with
/// the recipe's defaults (D10). The Mac's `StartFormModel` follows the same
/// rules.
@MainActor
@Observable
final class StartFormSheetModel: Identifiable {
    let id = UUID()
    let name: String
    let fields: [StartFormField]
    private(set) var values: [String: StartFormValue]
    /// Each number field's text as typed (the default shown first).
    private(set) var numberText: [String: String]
    /// Each field's message while its value cannot be sent.
    private(set) var fieldErrors: [String: String] = [:]
    /// Why Run cannot send yet: the first field that does not fit, a required
    /// one left empty, or values past the whole-form limit; nil when it can.
    /// Worked out once per edit.
    private(set) var blockingMessage: String?
    /// A line over the fields: why this sheet replaced the one the owner filled (the automation changed).
    var notice: String?

    @ObservationIgnored private let decimalSeparator: String

    init(name: String, fields: [StartFormField], initial: [String: StartFormValue]? = nil, locale: Locale = .current) {
        self.name = name
        self.fields = fields
        let start = initial ?? StartFormPrefill.defaults(fields)
        values = start
        decimalSeparator = locale.decimalSeparator ?? "."
        var texts: [String: String] = [:]
        for field in fields where field.type == .number {
            if case let .number(n)? = start[field.key] { texts[field.key] = Self.format(n) } else { texts[field.key] = "" }
        }
        numberText = texts
        blockingMessage = nil
        blockingMessage = blocking()
    }

    var canRun: Bool { blockingMessage == nil }

    /// What Run sends (`AutomationRunParams.input`).
    var input: [String: JSONValue] { StartFormValue.jsonObject(values) }

    /// The same values as the tower interface's `ActParams.input` (a JSON
    /// object of strings, bools and finite numbers: it always reads).
    var rawInput: RawJSON? {
        try? RawJSON(data: Self.wireBytes(values))
    }

    // MARK: - Edits

    /// A text or textarea value. A one-line text field takes a line break as a space.
    func setText(_ text: String, for key: String) {
        guard let field = field(key), field.type == .text || field.type == .textarea else { return }
        let value = field.type == .text ? Self.oneLine(text) : text
        values[key] = .string(value)
        if value.utf8.count > StartFormPrefill.maxStringBytes {
            fieldErrors[key] = "\(field.label) is \(value.utf8.count) bytes; the limit is \(StartFormPrefill.maxStringBytes)"
        } else {
            fieldErrors[key] = nil
        }
        edited()
    }

    /// A select's option by its index (options are told apart by their bytes, as Go compares them); nil clears the
    /// choice.
    func select(_ index: Int?, for key: String) {
        guard let field = field(key), field.type == .select else { return }
        if let index, field.options.indices.contains(index) {
            values[key] = .string(field.options[index])
        } else {
            values[key] = nil
        }
        edited()
    }

    /// The index of a select's chosen option: the option with the value's exact UTF-8 bytes.
    func selectedIndex(_ key: String) -> Int? {
        guard let field = field(key), case let .string(s)? = values[key] else { return nil }
        return field.options.firstIndex { $0.utf8.elementsEqual(s.utf8) }
    }

    func setToggle(_ on: Bool, for key: String) {
        guard field(key)?.type == .toggle else { return }
        values[key] = .bool(on)
        edited()
    }

    /// A number field's text: ASCII digits with `.` or the locale's decimal separator. Empty leaves the value out
    /// (an optional field takes its default on the tower; a required one blocks Run).
    func setNumberText(_ text: String, for key: String) {
        guard let field = field(key), field.type == .number else { return }
        numberText[key] = text
        let trimmed = text.trimmingCharacters(in: .whitespaces)
        if trimmed.isEmpty {
            values[key] = nil
            fieldErrors[key] = field.required ? StartFormText.required(field.label) : nil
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
            fieldErrors[key] = StartFormText.notANumber(field.label)
        }
        edited()
    }

    /// The stepper's − / +: one step from the value (an empty field starts
    /// at min, else 0), held inside min/max.
    func step(_ key: String, by delta: Double) {
        guard let field = field(key), field.type == .number else { return }
        var next = number(key).map { $0 + delta } ?? field.min ?? 0
        if let lo = field.min { next = Swift.max(next, lo) }
        if let hi = field.max { next = Swift.min(next, hi) }
        setNumberText(Self.format(next), for: key)
    }

    func number(_ key: String) -> Double? {
        if case let .number(n)? = values[key] { return n }
        return nil
    }

    func text(_ key: String) -> String {
        if case let .string(s)? = values[key] { return s }
        return ""
    }

    func toggle(_ key: String) -> Bool {
        if case let .bool(b)? = values[key] { return b }
        return false
    }

    /// A number field's keyboard: the decimal pad has no minus, so a field that may go below zero gets the
    /// keyboard with punctuation.
    static func keyboard(for field: StartFormField) -> UIKeyboardType {
        (field.min ?? -1) >= 0 ? .decimalPad : .numbersAndPunctuation
    }

    // MARK: - Rules

    /// Go's `MaxInputJSONBytes`.
    static let maxValuesBytes = 16384

    private func edited() {
        blockingMessage = blocking()
    }

    private func blocking() -> String? {
        for field in fields {
            if let message = fieldErrors[field.key] { return message }
            if field.required, isMissing(values[field.key]) { return StartFormText.required(field.label) }
        }
        let size = Self.wireBytes(values).count
        if size > Self.maxValuesBytes {
            return "the start form values are \(size) bytes; the limit is \(Self.maxValuesBytes)"
        }
        return nil
    }

    private func field(_ key: String) -> StartFormField? {
        fields.first { $0.key == key }
    }

    private func isMissing(_ value: StartFormValue?) -> Bool {
        switch value {
        case nil: true
        case let .string(s)?: s.isEmpty
        default: false
        }
    }

    /// A finite decimal in ASCII digits: one optional `.` (or the locale's
    /// separator) and an optional exponent; never `nan`, `inf`, an overflow or
    /// another script's digits.
    private func parseNumber(_ text: String) -> Double? {
        let normalised = decimalSeparator == "." ? text : text.replacingOccurrences(of: decimalSeparator, with: ".")
        guard normalised.wholeMatch(of: #/[+-]?([0-9]+\.?[0-9]*|\.[0-9]+)([eE][+-]?[0-9]+)?/#) != nil,
              let n = Double(normalised), n.isFinite else { return nil }
        return n
    }

    /// Go's `checkInputRange` text, numbers as Go writes them (`1e+06`), as on the Mac.
    private static func rangeMessage(_ n: Double, _ field: StartFormField) -> String? {
        if let min = field.min, n < min { return "\(field.label) must be at least \(StartFormValue.goNumberText(min))" }
        if let max = field.max, n > max { return "\(field.label) must be at most \(StartFormValue.goNumberText(max))" }
        return nil
    }

    /// 7 → "7", 7.5 → "7.5".
    static func format(_ n: Double) -> String {
        n == n.rounded() && abs(n) < 1e15 ? String(Int64(n)) : String(n)
    }

    private static func oneLine(_ text: String) -> String {
        String(text.map { $0.unicodeScalars.contains { StartFormPrefill.lineBreaks.contains($0) } ? " " : $0 })
    }

    /// The values as the relay carries them (`RelayCoder`'s encoder, which writes `/` as `\/`): the bytes the
    /// hub's raw-size check measures, never fewer than the stored form Go measures after it.
    static func wireBytes(_ values: [String: StartFormValue]) -> Data {
        // Strings, bools and finite numbers always encode.
        (try? RelayCoder.makeEncoder().encode(StartFormValue.jsonObject(values))) ?? Data("{}".utf8)
    }
}

extension BoardWriter {
    /// The start form's Run on a workbench automation: the sheet is the confirmation (`confirmed`), its values
    /// the `input`.
    @discardableResult
    func runAutomation(_ automation: WorkbenchAutomation, workbenchID: Int64, sheet: StartFormSheetModel) async throws -> Bool {
        try await runAutomation(automation, workbenchID: workbenchID, confirmed: true, input: sheet.input)
    }
}
