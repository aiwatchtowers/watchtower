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

    /// Byte for byte, as Go compares them (and the Kit's copy): Swift's `==`
    /// on strings would join an NFC value and its NFD twin.
    package static func == (lhs: Self, rhs: Self) -> Bool {
        switch (lhs, rhs) {
        case let (.string(a), .string(b)): a.utf8.elementsEqual(b.utf8)
        case let (.number(a), .number(b)): a == b
        case let (.bool(a), .bool(b)): a == b
        default: false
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

    /// Go's `formatInputNumber` (`strconv.FormatFloat(x, 'g', -1, 64)`): the
    /// shortest digits, an exponent (`1e+06`, `1e-05`) below 1e-4 or from
    /// 1e6, so the Mac's range messages read as the CLI's.
    package static func goNumberText(_ x: Double) -> String {
        guard x.isFinite else { return "\(x)" }
        guard x != 0 else { return x.sign == .minus ? "-0" : "0" }
        let sign = x < 0 ? "-" : ""
        // Swift's description is the shortest round-trip text, like Go's -1.
        let text = "\(abs(x))"
        let parts = text.lowercased().split(separator: "e", maxSplits: 1)
        var exponent = parts.count == 2 ? Int(parts[1]) ?? 0 : 0
        let mantissa = parts[0].split(separator: ".", maxSplits: 1)
        let whole = String(mantissa[0])
        let fraction = mantissa.count == 2 ? String(mantissa[1]) : ""
        var digits = Array(whole + fraction)
        var point = whole.count + exponent // digits before the decimal point
        while digits.first == "0" {
            digits.removeFirst()
            point -= 1
        }
        while digits.last == "0" { digits.removeLast() }
        exponent = point - 1
        if exponent < -4 || exponent >= 6 {
            let rest = digits.dropFirst()
            let mantissaText = String(digits[0]) + (rest.isEmpty ? "" : "." + String(rest))
            let expSign = exponent < 0 ? "-" : "+"
            let expDigits = String(abs(exponent))
            return sign + mantissaText + "e" + expSign + (expDigits.count < 2 ? "0" + expDigits : expDigits)
        }
        if point <= 0 { return sign + "0." + String(repeating: "0", count: -point) + String(digits) }
        if point >= digits.count { return sign + String(digits) + String(repeating: "0", count: point - digits.count) }
        return sign + String(digits[..<point]) + "." + String(digits[point...])
    }
}

/// One start-form field as Go's `automations.InputField` writes it
/// (`automations.inputs_json`, `show --json` `inputs`, `validate --json`
/// `fields.inputs`): keys `key,label,type,options,default,required,min,max`,
/// absent optional keys omitted.
package struct StartFormField: Codable, Equatable, Sendable {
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

    /// Byte for byte (key, label, options as UTF-8), as Go and the Kit's copy
    /// compare a form: Swift's `==` on strings would take an option and its
    /// NFD twin for the same.
    package static func == (lhs: Self, rhs: Self) -> Bool {
        lhs.key.utf8.elementsEqual(rhs.key.utf8) && lhs.label.utf8.elementsEqual(rhs.label.utf8)
            && lhs.type == rhs.type && lhs.options.count == rhs.options.count
            && zip(lhs.options, rhs.options).allSatisfy { $0.utf8.elementsEqual($1.utf8) }
            && lhs.defaultValue == rhs.defaultValue && lhs.required == rhs.required
            && lhs.min == rhs.min && lhs.max == rhs.max
    }

    private enum CodingKeys: String, CodingKey {
        case key, label, type, options, defaultValue = "default", required, min, max
    }

    /// Strict: a type this build does not know (it could not show the field
    /// as it is) or a value of the wrong shape throws, so the form is
    /// unreadable (`decodeList`) — refused for running and for confirming.
    package init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        key = try c.decode(String.self, forKey: .key)
        label = try c.decode(String.self, forKey: .label)
        let rawType = try c.decode(String.self, forKey: .type)
        guard let kind = Kind(rawValue: rawType) else {
            throw DecodingError.dataCorruptedError(forKey: .type, in: c,
                                                   debugDescription: "unknown field type \(rawType)")
        }
        required = try c.decodeIfPresent(Bool.self, forKey: .required) ?? false
        type = kind
        options = try c.decodeIfPresent([String].self, forKey: .options) ?? []
        min = try c.decodeIfPresent(Double.self, forKey: .min)
        max = try c.decodeIfPresent(Double.self, forKey: .max)
        defaultValue = try c.decodeIfPresent(StartFormValue.self, forKey: .defaultValue)
        if let value = defaultValue, !Self.shapeFits(value, kind) {
            throw DecodingError.dataCorruptedError(forKey: .defaultValue, in: c,
                                                   debugDescription: "default does not fit \(rawType)")
        }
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

    private static func shapeFits(_ value: StartFormValue, _ kind: Kind) -> Bool {
        switch (kind, value) {
        case (.text, .string), (.textarea, .string), (.select, .string), (.toggle, .bool), (.number, .number): true
        default: false
        }
    }

    /// `automations.inputs_json` (or `show --json` `inputs`): `[]` when NULL,
    /// empty or `'[]'`; nil when it cannot be read — not a JSON array, or a
    /// field without its key, label or type, of a type this build does not
    /// know, or of the wrong shape for its type. nil is never "no form": the
    /// run is refused instead.
    package static func decodeList(_ text: String?) -> [Self]? {
        guard let text, !text.isEmpty else { return [] }
        return try? JSONDecoder().decode([Self].self, from: Data(text.utf8))
    }

    /// Every hashed part of the field (AUTO-06: the confirmation shows them
    /// all), unambiguous — strings and options JSON-quoted, so a comma in an
    /// option cannot read as two: `Project (key project; select
    /// ["WT","OPS"]; default "WT"; required)`, `Days back (key days; number
    /// 1 to 90; default 7)`, `Dry (key dry; toggle; default on)`.
    package var summary: String {
        var kind = type.rawValue
        if !options.isEmpty { kind += " " + Self.quoted(options) }
        switch (min, max) {
        case let (lo?, hi?): kind += " \(StartFormValue.goNumberText(lo)) to \(StartFormValue.goNumberText(hi))"
        case let (lo?, nil): kind += " from \(StartFormValue.goNumberText(lo))"
        case let (nil, hi?): kind += " up to \(StartFormValue.goNumberText(hi))"
        case (nil, nil): break
        }
        var parts = ["key \(key)", kind]
        switch defaultValue {
        case let .string(s)?: parts.append("default " + Self.quoted(s))
        case let .number(n)?: parts.append("default \(StartFormValue.goNumberText(n))")
        case let .bool(b)?: parts.append(b ? "default on" : "default off")
        case nil: break
        }
        if required { parts.append("required") }
        return "\(label) (\(parts.joined(separator: "; ")))"
    }

    /// A whole form's `summary`, field by field.
    package static func summary(_ fields: [Self]) -> String {
        fields.map(\.summary).joined(separator: " · ")
    }

    /// `value` as JSON (`"WT"`, `["North, South","East"]`).
    private static func quoted<T: Encodable>(_ value: T) -> String {
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.withoutEscapingSlashes]
        guard let data = try? encoder.encode(value) else { return "\(value)" }
        return String(bytes: data, encoding: .utf8) ?? "\(value)"
    }
}

/// The start form's prefill rule (spec §2, D8/D10), one pure function on the
/// Mac; the phone's Kit copy passes the same fixture
/// (`WatchtowerKit/Tests/Fixtures/automations/start_form_prefill_cases.json`),
/// which Go's `TestStartFormPrefillFixture_FitsMatchesValidateInput` pins
/// against `ValidateInput`.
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
    /// select value byte-equal to one of the options (as Go compares, not
    /// Swift's canonical equality), a number inside min/max, a string within
    /// 4096 bytes (one line for text); an empty string does not fill a
    /// required field.
    package static func fits(_ value: StartFormValue, _ field: StartFormField) -> Bool {
        switch (field.type, value) {
        case let (.text, .string(s)), let (.textarea, .string(s)):
            guard s.utf8.count <= maxStringBytes, !(field.required && s.isEmpty) else { return false }
            return field.type == .textarea || !isMultiline(s)
        case let (.select, .string(s)):
            return isOption(s, of: field)
        case (.toggle, .bool):
            return true
        case let (.number, .number(n)):
            return n.isFinite && (field.min.map { n >= $0 } ?? true) && (field.max.map { n <= $0 } ?? true)
        default:
            return false
        }
    }

    /// Go's `slices.Contains(f.Options, s)`: the same UTF-8 bytes.
    package static func isOption(_ s: String, of field: StartFormField) -> Bool {
        field.options.contains { $0.utf8.elementsEqual(s.utf8) }
    }

    /// Go's `lineBreaks`: what breaks a one-line text field on screen — CR,
    /// LF, NEL and the Unicode line and paragraph separators.
    package static let lineBreaks: Set<Unicode.Scalar> = ["\r", "\n", "\u{85}", "\u{2028}", "\u{2029}"]

    package static func isMultiline(_ s: String) -> Bool {
        s.unicodeScalars.contains { lineBreaks.contains($0) }
    }
}
