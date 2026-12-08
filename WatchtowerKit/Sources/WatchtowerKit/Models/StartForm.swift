import Foundation
import WatchtowerSync

/// One value of an automation's start form (spec §2): text, textarea and
/// select are a string, a toggle a bool, a number a finite double. Its JSON is
/// the plain JSON value — the phone's copy of the Mac's `StartFormValue`
/// (WatchtowerCore), sent as `AutomationRunParams.input` /
/// `ActParams.input`.
public enum StartFormValue: Codable, Hashable, Sendable {
    case string(String)
    case number(Double)
    case bool(Bool)

    public init(from decoder: Decoder) throws {
        let c = try decoder.singleValueContainer()
        if let s = try? c.decode(String.self) {
            self = .string(s)
        } else if let b = try? c.decode(Bool.self) {
            self = .bool(b)
        } else {
            self = .number(try c.decode(Double.self))
        }
    }

    /// Byte for byte, as Go compares them: Swift's `==` on strings would join an NFC value and its NFD twin.
    public static func == (lhs: Self, rhs: Self) -> Bool {
        switch (lhs, rhs) {
        case let (.string(a), .string(b)): a.utf8.elementsEqual(b.utf8)
        case let (.number(a), .number(b)): a == b
        case let (.bool(a), .bool(b)): a == b
        default: false
        }
    }

    public func hash(into hasher: inout Hasher) {
        switch self {
        case let .string(s): hasher.combine(0); hasher.combine(Data(s.utf8))
        case let .number(n): hasher.combine(1); hasher.combine(n)
        case let .bool(b): hasher.combine(2); hasher.combine(b)
        }
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()
        switch self {
        case let .string(s): try c.encode(s)
        case let .number(n): try c.encode(n)
        case let .bool(b): try c.encode(b)
        }
    }

    /// The value on the relay wire: a whole number travels as an integer
    /// (`7`, not `7.0`), as the Go validator reads either.
    public var jsonValue: JSONValue {
        switch self {
        case let .string(s): return .string(s)
        case let .bool(b): return .bool(b)
        case let .number(n):
            if n == n.rounded(), abs(n) < 9.0e15 { return .integer(Int64(n)) }
            return .double(n)
        }
    }

    /// A whole form's values as the wire object.
    public static func jsonObject(_ values: [String: Self]) -> [String: JSONValue] {
        values.mapValues(\.jsonValue)
    }

    /// Go's `formatInputNumber` (`strconv.FormatFloat(x, 'g', -1, 64)`), as
    /// the Mac's copy writes it: the shortest digits, an exponent (`1e+06`,
    /// `1e-05`) below 1e-4 or from 1e6, so range messages read the same on
    /// every platform.
    public static func goNumberText(_ x: Double) -> String {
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

/// One start-form field as Go's `automations.InputField` writes it (the
/// workbench slice's `automations[].inputs`, the tower's
/// `inbox.feed` `automation.inputs`): keys
/// `key,label,type,options,default,required,min,max`, absent optional keys
/// omitted, in any order.
public struct StartFormField: Codable, Hashable, Sendable, Identifiable {
    public enum Kind: String, Codable, Hashable, Sendable {
        case text, textarea, select, toggle, number
    }

    public let key: String
    public let label: String
    public let type: Kind
    /// Select only.
    public let options: [String]
    public let defaultValue: StartFormValue?
    public let required: Bool
    /// Number only.
    public let min: Double?
    public let max: Double?

    public var id: String { key }

    /// Byte for byte (key, label, options as UTF-8), as Go compares a form: Swift's `==` on strings would take an
    /// option and its NFD twin for the same, and a replica holding that edit would never publish it (#2683).
    public static func == (lhs: Self, rhs: Self) -> Bool {
        lhs.key.utf8.elementsEqual(rhs.key.utf8) && lhs.label.utf8.elementsEqual(rhs.label.utf8) && lhs.type == rhs.type
            && lhs.options.count == rhs.options.count
            && zip(lhs.options, rhs.options).allSatisfy { $0.utf8.elementsEqual($1.utf8) }
            && lhs.defaultValue == rhs.defaultValue && lhs.required == rhs.required && lhs.min == rhs.min && lhs.max == rhs.max
    }

    public func hash(into hasher: inout Hasher) {
        hasher.combine(Data(key.utf8))
        hasher.combine(Data(label.utf8))
        hasher.combine(type)
        for option in options { hasher.combine(Data(option.utf8)) }
        hasher.combine(defaultValue)
        hasher.combine(required)
        hasher.combine(min)
        hasher.combine(max)
    }

    public init(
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

    /// Strict, as the Mac: a type this build does not know (it could not show
    /// the field as it is) or a default of the wrong shape throws, so the form
    /// is unreadable (`decodeList`) — "Update Watchtower to fill this form",
    /// never a run without it.
    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        key = try c.decode(String.self, forKey: .key)
        label = try c.decode(String.self, forKey: .label)
        let rawType = try c.decode(String.self, forKey: .type)
        guard let kind = Kind(rawValue: rawType) else {
            throw DecodingError.dataCorruptedError(forKey: .type, in: c,
                                                   debugDescription: "unknown field type \(rawType)")
        }
        type = kind
        required = try c.decodeIfPresent(Bool.self, forKey: .required) ?? false
        options = try c.decodeIfPresent([String].self, forKey: .options) ?? []
        min = try c.decodeIfPresent(Double.self, forKey: .min)
        max = try c.decodeIfPresent(Double.self, forKey: .max)
        defaultValue = try c.decodeIfPresent(StartFormValue.self, forKey: .defaultValue)
        if let value = defaultValue, !Self.shapeFits(value, kind) {
            throw DecodingError.dataCorruptedError(forKey: .defaultValue, in: c,
                                                   debugDescription: "default does not fit \(rawType)")
        }
    }

    public func encode(to encoder: Encoder) throws {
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

    /// A form's JSON array (the tower's `RawJSON`): `[]` when absent or
    /// empty; nil when it cannot be read — not an array, a field without its
    /// key, label or type, of a type this build does not know, or of the
    /// wrong shape. nil is never "no form".
    public static func decodeList(_ data: Data?) -> [Self]? {
        guard let data, !data.isEmpty else { return [] }
        return try? JSONDecoder().decode([Self].self, from: data)
    }
}

/// The start form's prefill rule (spec §2, D8/D10): the Kit's copy of the
/// Mac's `StartFormPrefill` (WatchtowerCore), pinned by the same fixture
/// (`WatchtowerKit/Tests/Fixtures/automations/start_form_prefill_cases.json`).
public enum StartFormPrefill {
    /// Go's `MaxInputStringBytes`: text and textarea values, in UTF-8 bytes.
    public static let maxStringBytes = 4096

    /// A new form (D10): each field's default; a toggle without one is
    /// false; a field without a default stays absent.
    public static func defaults(_ schema: [StartFormField]) -> [String: StartFormValue] {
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

    /// A rerun's form (D8): the defaults, with each remembered value whose key
    /// is still in the form and which still fits its field. nil remembered =
    /// the defaults.
    public static func values(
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
    /// select value byte-equal to one of the options, a number inside
    /// min/max, a string within 4096 bytes (one line for text); an empty
    /// string does not fill a required field.
    public static func fits(_ value: StartFormValue, _ field: StartFormField) -> Bool {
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
    public static func isOption(_ s: String, of field: StartFormField) -> Bool {
        field.options.contains { $0.utf8.elementsEqual(s.utf8) }
    }

    /// Go's `lineBreaks`: CR, LF, NEL and the Unicode line and paragraph
    /// separators.
    public static let lineBreaks: Set<Unicode.Scalar> = ["\r", "\n", "\u{85}", "\u{2028}", "\u{2029}"]

    public static func isMultiline(_ s: String) -> Bool {
        s.unicodeScalars.contains { lineBreaks.contains($0) }
    }
}
