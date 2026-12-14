import Foundation

/// A document Watchman's sessions ask approval for (`review_design`, `review_spec`, `review_plan`).
public enum WatchmanReviewDoc: String, CaseIterable, Hashable, Sendable {
    case design, spec, plan

    /// The project setting that holds who approves this document.
    var settingKey: String { "review_" + rawValue }
}

/// Who approves a document.
public enum WatchmanReviewer: String, CaseIterable, Hashable, Sendable {
    /// The owner: the review waits in the owner's asks.
    case me
    /// Watchman answers the review.
    case watchman

    /// A value this build does not know reads as `me`, as the tower reads it.
    init(wire: String) {
        self = Self(rawValue: wire) ?? .me
    }
}

/// One document's choice.
public struct WatchmanReview: Equatable, Hashable, Sendable {
    /// The value in force (the default `watchman` while unset).
    public var value: WatchmanReviewer
    /// The owner saved a value for this project; false = the row still has to be asked.
    public var isProjectValue: Bool
    /// What a row asking about it shows first.
    public var preFill: WatchmanReviewer

    public init(value: WatchmanReviewer, isProjectValue: Bool, preFill: WatchmanReviewer) {
        self.value = value
        self.isProjectValue = isProjectValue
        self.preFill = preFill
    }
}

/// Who approves the design, the spec and the plan on a project, as the setup record and the session record carry
/// it. A record without them (an older tower) has none: nothing is shown or sent for them.
public struct WatchmanReviews: Equatable, Hashable, Sendable {
    public var design: WatchmanReview
    public var spec: WatchmanReview
    public var plan: WatchmanReview
    /// Where the pre-fill of the unset ones comes from; "" when none is unset.
    public var hint: String

    public init(design: WatchmanReview, spec: WatchmanReview, plan: WatchmanReview, hint: String = "") {
        self.design = design
        self.spec = spec
        self.plan = plan
        self.hint = hint
    }

    public subscript(doc: WatchmanReviewDoc) -> WatchmanReview {
        get {
            switch doc {
            case .design: design
            case .spec: spec
            case .plan: plan
            }
        }
        set {
            switch doc {
            case .design: design = newValue
            case .spec: spec = newValue
            case .plan: plan = newValue
            }
        }
    }

    /// The documents the project has not stored a choice for, in row order.
    public var unset: [WatchmanReviewDoc] { WatchmanReviewDoc.allCases.filter { !self[$0].isProjectValue } }

    /// The values in force, by document.
    public var values: [WatchmanReviewDoc: WatchmanReviewer] {
        Dictionary(uniqueKeysWithValues: WatchmanReviewDoc.allCases.map { ($0, self[$0].value) })
    }

    /// The three from their wire entries; nil unless all three are there.
    init?(_ entry: (WatchmanReviewDoc) -> WireEntry?, hint: String?) {
        guard let design = entry(.design), let spec = entry(.spec), let plan = entry(.plan) else { return nil }
        self.init(design: design.review, spec: spec.review, plan: plan.review, hint: hint ?? "")
    }

    /// One document's choice on the wire: `{value, source}` and the pre-fill, which the setup record carries apart.
    struct WireEntry {
        let value: String
        let source: String
        let preFill: String?

        var review: WatchmanReview {
            let value = WatchmanReviewer(wire: value)
            return WatchmanReview(
                value: value, isProjectValue: source == "project",
                preFill: preFill.map(WatchmanReviewer.init(wire:)) ?? .me)
        }
    }
}

/// The hand-over's and the settings save's choices, by document; a nil one is not sent.
public struct WatchmanReviewChoices: Codable, Hashable, Sendable {
    public var design: WatchmanReviewer?
    public var spec: WatchmanReviewer?
    public var plan: WatchmanReviewer?

    public init(_ choices: [WatchmanReviewDoc: WatchmanReviewer]) {
        self.init(design: choices[.design], spec: choices[.spec], plan: choices[.plan])
    }

    init(design: WatchmanReviewer?, spec: WatchmanReviewer?, plan: WatchmanReviewer?) {
        self.design = design
        self.spec = spec
        self.plan = plan
    }

    public var byDoc: [WatchmanReviewDoc: WatchmanReviewer] {
        var out: [WatchmanReviewDoc: WatchmanReviewer] = [:]
        for doc in WatchmanReviewDoc.allCases {
            let value: WatchmanReviewer? = switch doc {
            case .design: design
            case .spec: spec
            case .plan: plan
            }
            if let value { out[doc] = value }
        }
        return out
    }

    public var isEmpty: Bool { byDoc.isEmpty }
}

extension WatchmanReviewer: Codable {
    public init(from decoder: Decoder) throws {
        self.init(wire: try decoder.singleValueContainer().decode(String.self))
    }

    public func encode(to encoder: Encoder) throws {
        var container = encoder.singleValueContainer()
        try container.encode(rawValue)
    }
}
