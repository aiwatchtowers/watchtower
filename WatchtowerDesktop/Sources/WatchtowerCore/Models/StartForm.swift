import Foundation

/// One value of a start form (spec §2): text, textarea and select are a
/// string, a toggle a bool, a number a finite double. Its JSON is the plain
/// JSON value, as `automation_runs.input_json` and `--input` carry it.
package enum StartFormValue: Codable, Equatable, Sendable {
    case string(String)
    case number(Double)
    case bool(Bool)

    package init(from decoder: Decoder) throws {
        let c = try decoder.singleValueContainer()
        if let s = try? c.decode(String.self) {
            self = .string(s)
        } else if let b = try? c.decode(Bool.self) {
            self = .bool(b)
        } else {
            self = .number(try c.decode(Double.self))
        }
    }

    package func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        switch self {
        case let .string(s): try c.encode(s)
        case let .number(n): try c.encode(n)
        case let .bool(b): try c.encode(b)
        }
    }

    /// `values` as one JSON object, keys sorted: the `--input` text.
    package static func json(_ values: [String: Self]) -> String {
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        // Strings, bools and finite numbers always encode.
        guard let data = try? encoder.encode(values) else { return "{}" }
        return String(bytes: data, encoding: .utf8) ?? "{}"
    }

    /// A `*_json` object column (`automation_runs.input_json`); nil when NULL,
    /// empty or undecodable.
    package static func decodeObject(_ text: String?) -> [String: Self]? {
        guard let text, !text.isEmpty else { return nil }
        return try? JSONDecoder().decode([String: Self].self, from: Data(text.utf8))
    }
}

/// One start-form field as Go's `automations.InputField` writes it
/// (`automations.inputs_json`, `show --json` `inputs`, `validate --json`
/// `fields.inputs`): keys `key,label,type,options,default,required,min,max`,
/// absent optional keys omitted.
package struct StartFormField: Codable, Equatable, Sendable {
    /// A type this build does not know decodes (and renders) as `text`.
    package enum Kind: String, Codable, Sendable {
        case text, textarea, select, toggle, number
    }

    package let key: String
    package let label: String
    package let type: Kind
    /// Select only.
    package let options: [String]
    package let defaultValue: StartFormValue?
    package let required: Bool
    /// Number only.
    package let min: Double?
    package let max: Double?

    package init(
        key: String,
        label: String,
        type: Kind,
        options: [String] = [],
        defaultValue: StartFormValue? = nil,
        required: Bool = false,
        min: Double? = nil,
        max: Double? = nil
    ) {
        self.key = key
        self.label = label
        self.type = type
        self.options = options
        self.defaultValue = defaultValue
        self.required = required
        self.min = min
        self.max = max
    }

    private enum CodingKeys: String, CodingKey {
        case key, label, type, options, defaultValue = "default", required, min, max
    }

    package init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        key = try c.decode(String.self, forKey: .key)
        label = try c.decode(String.self, forKey: .label)
        type = Kind(rawValue: try c.decodeIfPresent(String.self, forKey: .type) ?? "") ?? .text
        options = try c.decodeIfPresent([String].self, forKey: .options) ?? []
        defaultValue = try c.decodeIfPresent(StartFormValue.self, forKey: .defaultValue)
        required = try c.decodeIfPresent(Bool.self, forKey: .required) ?? false
        min = try c.decodeIfPresent(Double.self, forKey: .min)
        max = try c.decodeIfPresent(Double.self, forKey: .max)
    }

    package func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(key, forKey: .key)
        try c.encode(label, forKey: .label)
        try c.encode(type, forKey: .type)
        if !options.isEmpty { try c.encode(options, forKey: .options) }
        try c.encodeIfPresent(defaultValue, forKey: .defaultValue)
        if required { try c.encode(required, forKey: .required) }
        try c.encodeIfPresent(min, forKey: .min)
        try c.encodeIfPresent(max, forKey: .max)
    }

    /// `automations.inputs_json`: `[]` when NULL, empty, `'[]'` or
    /// undecodable (no form; the CLI still judges every run).
    package static func decodeList(_ text: String?) -> [Self] {
        guard let text, !text.isEmpty else { return [] }
        return (try? JSONDecoder().decode([Self].self, from: Data(text.utf8))) ?? []
    }
}

/// The start form's prefill rule (spec §2, D8/D10), one pure function on the
/// Mac; the phone's Kit copy passes the same fixture
/// (`WatchtowerKit/Tests/Fixtures/automations/start_form_prefill_cases.json`).
package enum StartFormPrefill {
    /// Go's `MaxInputStringBytes`: text and textarea values, in UTF-8 bytes.
    package static let maxStringBytes = 4096

    /// A new form (D10): each field's default; a toggle without one is
    /// false; a field without a default stays absent.
    package static func defaults(_ schema: [StartFormField]) -> [String: StartFormValue] {
        var out: [String: StartFormValue] = [:]
        for field in schema {
            if let value = field.defaultValue {
                out[field.key] = value
            } else if field.type == .toggle {
                out[field.key] = .bool(false)
            }
        }
        return out
    }

    /// A rerun's form (D8): the defaults, with each remembered value whose
    /// key is still in the form and which still fits its field; every other
    /// remembered key is dropped. nil remembered = the defaults.
    package static func values(
        schema: [StartFormField],
        from remembered: [String: StartFormValue]?
    ) -> [String: StartFormValue] {
        var out = defaults(schema)
        guard let remembered else { return out }
        for field in schema {
            if let value = remembered[field.key], fits(value, field) { out[field.key] = value }
        }
        return out
    }

    /// Whether `value` passes Go's `ValidateInput` for `field`: its type, a
    /// select value still among the options, a number inside min/max, a
    /// string within 4096 bytes (one line for text); an empty string does
    /// not fill a required field.
    package static func fits(_ value: StartFormValue, _ field: StartFormField) -> Bool {
        switch (field.type, value) {
        case let (.text, .string(s)), let (.textarea, .string(s)):
            guard s.utf8.count <= maxStringBytes, !(field.required && s.isEmpty) else { return false }
            return field.type == .textarea || !isMultiline(s)
        case let (.select, .string(s)):
            return field.options.contains(s)
        case (.toggle, .bool):
            return true
        case let (.number, .number(n)):
            return n.isFinite && (field.min.map { n >= $0 } ?? true) && (field.max.map { n <= $0 } ?? true)
        default:
            return false
        }
    }

    /// Go's `lineBreaks`: what breaks a one-line text field on screen — CR,
    /// LF, NEL and the Unicode line and paragraph separators.
    package static let lineBreaks: Set<Unicode.Scalar> = ["\r", "\n", "\u{85}", "\u{2028}", "\u{2029}"]

    package static func isMultiline(_ s: String) -> Bool {
        s.unicodeScalars.contains { lineBreaks.contains($0) }
    }
}
