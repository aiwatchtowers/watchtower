import Foundation
import WatchtowerSync

/// The applied echo's `result` of a `session_close` action: `outcome` (`closed` | `kept`), `summary`, and `kept[]`
/// of `{kind, name, reason, detail}`.
public struct SessionCloseResult: Equatable {
    public enum Outcome: Equatable {
        case closed
        case kept
    }

    public struct KeptItem: Equatable {
        public let kind: String
        public let name: String
        public let reason: String
        public let detail: String

        public init(kind: String, name: String, reason: String, detail: String) {
            self.kind = kind
            self.name = name
            self.reason = reason
            self.detail = detail
        }
    }

    public let outcome: Outcome
    public let summary: String
    public let kept: [KeptItem]

    public init(outcome: Outcome, summary: String, kept: [KeptItem]) {
        self.outcome = outcome
        self.summary = summary
        self.kept = kept
    }

    /// Nil for no result. A missing or unknown `outcome` is `.kept`: the row stays unless the hub said `closed`.
    public static func decode(_ result: [String: JSONValue]?) -> Self? {
        guard let result else { return nil }
        let outcome: Outcome = result["outcome"] == .string("closed") ? .closed : .kept
        var items: [KeptItem] = []
        if case .array(let values)? = result["kept"] {
            for case .object(let fields) in values {
                items.append(KeptItem(
                    kind: text(fields["kind"]),
                    name: text(fields["name"]),
                    reason: text(fields["reason"]),
                    detail: text(fields["detail"])
                ))
            }
        }
        return Self(outcome: outcome, summary: text(result["summary"]), kept: items)
    }

    private static func text(_ value: JSONValue?) -> String {
        if case .string(let string)? = value { return string }
        return ""
    }
}
