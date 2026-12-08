import Foundation
import Observation
import WatchtowerInterface
import WatchtowerKit
import WatchtowerSync

/// The fixed texts of the start form sheet (#2683).
enum StartFormText {
    static let run = "Run"
    static let cancel = "Cancel"
    /// A form this build cannot read: the recipe never runs without it.
    static let unreadable = "Update Watchtower to fill this form"
    /// A workbench row whose form did not fit the hub's record (`form_on_mac`).
    static let formOnMac = "Run this automation from the Mac"
    static let choose = "Choose"

    static func footer(_ host: TowerHost) -> String {
        switch host {
        case .mac: "Runs on your Mac. You'll get a notice when it ends."
        case .server: "Runs on your tower. You'll get a notice when it ends."
        }
    }

    static func required(_ label: String) -> String { "\(label) is required" }
    static func notANumber(_ label: String) -> String { "\(label) must be a number" }
}

/// Where a manual run goes (#2683): straight out as today, through the
/// confirmation (`confirm: true` without a form), through the start form
/// sheet (which is then also the confirmation), or nowhere — a form this
/// build cannot read.
enum StartFormRoute: Equatable {
    case send
    case confirm
    case form([StartFormField])
    case unreadable

    /// A workbench automation's Run.
    init(_ automation: WorkbenchAutomation) {
        if automation.inputsUnreadable {
            self = .unreadable
        } else if !automation.inputs.isEmpty {
            self = .form(automation.inputs)
        } else {
            self = automation.asksFirst ? .confirm : .send
        }
    }

    /// An Inbox card's Run Now: its automation's form (`automation.inputs`,
    /// absent without one).
    init(card: InboxCard) {
        switch StartFormField.decodeList(card.automation?.inputs?.data) {
        case nil: self = .unreadable
        case let fields? where !fields.isEmpty: self = .form(fields)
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
    }

    /// Why Run cannot send yet: the first field that does not fit, or a
    /// required one left empty, or values past the whole-form limit; nil
    /// when it can.
    var blockingMessage: String? {
        for field in fields {
            if let message = fieldErrors[field.key] { return message }
            if field.required, isMissing(values[field.key]) { return StartFormText.required(field.label) }
        }
        let size = Self.size(values)
        if size > Self.maxValuesBytes {
            return "the start form values are \(size) bytes; the limit is \(Self.maxValuesBytes)"
        }
        return nil
    }

    var canRun: Bool { blockingMessage == nil }

    /// What Run sends (`AutomationRunParams.input`).
    var input: [String: JSONValue] { StartFormValue.jsonObject(values) }

    /// The same values as the tower interface's `ActParams.input` (a JSON
    /// object of strings, bools and finite numbers: it always reads).
    var rawInput: RawJSON? {
        try? RawJSON(data: Self.encoded(values))
    }

    // MARK: - Edits

    /// A text, textarea or select value. A one-line text field takes a line
    /// break as a space; a select cleared to "" has no choice.
    func setText(_ text: String, for key: String) {
        guard let field = field(key) else { return }
        let value = field.type == .text ? Self.oneLine(text) : text
        if field.type == .select, value.isEmpty {
            values[key] = nil
        } else {
            values[key] = .string(value)
        }
        if field.type == .text || field.type == .textarea, value.utf8.count > StartFormPrefill.maxStringBytes {
            fieldErrors[key] = "\(field.label) is \(value.utf8.count) bytes; the limit is \(StartFormPrefill.maxStringBytes)"
        } else {
            fieldErrors[key] = nil
        }
    }

    func setToggle(_ on: Bool, for key: String) {
        guard field(key)?.type == .toggle else { return }
        values[key] = .bool(on)
    }

    /// A number field's text: `.` or the locale's decimal separator. Empty
    /// leaves the value out (an optional field takes its default on the
    /// tower; a required one blocks Run).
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

    // MARK: - Rules

    /// Go's `MaxInputJSONBytes`.
    static let maxValuesBytes = 16384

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

    /// A finite decimal: digits with one optional `.` (or the locale's
    /// separator) and an optional exponent; never `nan`, `inf` or an overflow.
    private func parseNumber(_ text: String) -> Double? {
        let normalised = decimalSeparator == "." ? text : text.replacingOccurrences(of: decimalSeparator, with: ".")
        guard normalised.wholeMatch(of: #/[+-]?(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?/#) != nil,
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

    private static func encoded(_ values: [String: StartFormValue]) -> Data {
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        // Strings, bools and finite numbers always encode.
        return (try? encoder.encode(StartFormValue.jsonObject(values))) ?? Data("{}".utf8)
    }

    private static func size(_ values: [String: StartFormValue]) -> Int {
        encoded(values).count
    }
}
