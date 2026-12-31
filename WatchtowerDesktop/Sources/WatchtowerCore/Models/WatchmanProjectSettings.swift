import Foundation

/// Who merges the finished work of a project (`auto_merge`).
package enum WatchmanMergeChoice: String, CaseIterable, Hashable, Sendable {
    /// The owner merges everything.
    case off
    /// Watchman merges tasks into the feature's branch, the owner into main.
    case umbrella
    /// Watchman merges everything.
    case all

    /// The project's stored `auto_merge`; nil when it set none (Go's default, all). An unlisted one is off, as in Go.
    package init(autoMerge: String?) { self = autoMerge.map { Self(rawValue: $0) ?? .off } ?? .all }

    /// The merges Watchman does, the fewest first (the order of Go's `WatchmanProjectSettingKeys["auto_merge"]`).
    package static let narrowestFirst: [Self] = [.off, .umbrella, .all]

    /// Whether fewer merges are Watchman's than with `other`.
    package func isNarrower(than other: Self) -> Bool { Self.narrowestFirst.first { $0 == self || $0 == other } == self && self != other }
}

/// How often Watchman reports on a handed-over goal in its chat
/// (`checkin_every`), in the menu's order.
package enum WatchmanCheckinEvery: String, CaseIterable, Hashable, Sendable {
    case off
    case m15 = "15m"
    case m30 = "30m"
    case every1h = "1h"
    case every2h = "2h"
    case every3h = "3h"
    case every4h = "4h"
    case every6h = "6h"

    /// The value of a project that set none.
    package static let unset: Self = .m30

    /// A stored value: an unlisted one is off, as in Go.
    package init(stored: String) { self = Self(rawValue: stored) ?? .off }
}

/// How many sessions of one goal may run when Watchman starts another
/// (`parallel_sessions`).
package enum WatchmanParallelSessions: String, CaseIterable, Hashable, Sendable {
    case one = "1"
    case two = "2"
    case three = "3"
    case four = "4"
    case five = "5"
    case six = "6"

    package static let unset: Self = .three

    /// A stored value: an unlisted one is 1, the strictest, as in Go.
    package init(stored: String) { self = Self(rawValue: stored) ?? .one }
}

/// Who approves a document of a project's sessions (`review_<doc>`).
package enum WatchmanReviewer: String, CaseIterable, Hashable, Sendable {
    case me
    case watchman

    /// A stored value: an unlisted one is the owner's, as in Go.
    package init(stored: String) { self = Self(rawValue: stored) ?? .me }
}

/// A document a session stops on for approval.
package enum WatchmanReviewDoc: String, CaseIterable, Hashable, Sendable {
    case design
    case spec
    case plan

    /// The `watchman settings` key.
    package var key: String { "review_" + rawValue }
}

/// Decoded `watchman settings get --json` (`cmd/watchman_settings.go`, keys
/// pinned by `TestWatchmanSettings_JSONKeysPinned`).
package struct WatchmanProjectSettings: Decodable, Equatable, Sendable {
    package struct PreFill: Decodable, Equatable, Sendable {
        package let autoMerge: String
        package let hint: String

        enum CodingKeys: String, CodingKey {
            case autoMerge = "auto_merge"
            case hint
        }
    }

    /// Who approves each document: `me` or `watchman`.
    package struct Reviews: Decodable, Equatable, Sendable {
        package let design: String
        package let spec: String
        package let plan: String

        package subscript(doc: WatchmanReviewDoc) -> String {
            switch doc {
            case .design: design
            case .spec: spec
            case .plan: plan
            }
        }
    }

    /// What the review rows select before the owner picks, and why ("" once
    /// all three are stored).
    package struct ReviewPreFill: Decodable, Equatable, Sendable {
        package let design: String
        package let spec: String
        package let plan: String
        package let hint: String

        var reviews: Reviews { Reviews(design: design, spec: spec, plan: plan) }
    }

    /// Where each value comes from: `project` or `default`.
    package struct Sources: Decodable, Equatable, Sendable {
        package let autoMerge: String
        package let reviewDesign: String?
        package let reviewSpec: String?
        package let reviewPlan: String?
        package let checkinEvery: String?
        package let parallelSessions: String?

        enum CodingKeys: String, CodingKey {
            case autoMerge = "auto_merge"
            case reviewDesign = "review_design"
            case reviewSpec = "review_spec"
            case reviewPlan = "review_plan"
            case checkinEvery = "checkin_every"
            case parallelSessions = "parallel_sessions"
        }

        package subscript(doc: WatchmanReviewDoc) -> String? {
            switch doc {
            case .design: reviewDesign
            case .spec: reviewSpec
            case .plan: reviewPlan
            }
        }
    }

    /// The value in force: the project's own, else the default.
    package let autoMerge: String
    package let sources: Sources
    /// What Go suggests for a project with nothing stored, and why.
    package let preFill: PreFill
    /// The Learning row's line; nil from a CLI that does not print it.
    package let learningLine: String?
    /// The values in force; nil from a CLI that does not print them.
    package let reviews: Reviews?
    package let reviewPreFill: ReviewPreFill?
    /// The report interval in force; nil from a CLI that does not print it.
    package let checkinEvery: String?
    /// The sessions-at-once value in force; nil from a CLI that does not print it.
    package let parallelSessions: String?

    enum CodingKeys: String, CodingKey {
        case sources
        case autoMerge = "auto_merge"
        case checkinEvery = "checkin_every"
        case parallelSessions = "parallel_sessions"
        case preFill = "pre_fill"
        case learningLine = "learning_line"
        case reviews
        case reviewPreFill = "review_pre_fill"
    }

    /// The approvals the project has stored, by document.
    package var storedReviews: [WatchmanReviewDoc: WatchmanReviewer] {
        guard let reviews else { return [:] }
        var stored: [WatchmanReviewDoc: WatchmanReviewer] = [:]
        for doc in WatchmanReviewDoc.allCases where sources[doc] == "project" {
            stored[doc] = WatchmanReviewer(stored: reviews[doc])
        }
        return stored
    }

    /// The documents whose approver the project has not chosen, in order.
    package var missingReviews: [WatchmanReviewDoc] {
        let stored = storedReviews
        return WatchmanReviewDoc.allCases.filter { stored[$0] == nil }
    }

    /// What a missing document's row selects before the owner picks.
    package func reviewPreFill(_ doc: WatchmanReviewDoc) -> WatchmanReviewer {
        reviewPreFill.map { WatchmanReviewer(stored: $0.reviews[doc]) } ?? .me
    }

    /// Why the missing rows read as they do; nil when none is missing.
    package var reviewHint: String? {
        guard !missingReviews.isEmpty, let hint = reviewPreFill?.hint, !hint.isEmpty else { return nil }
        return hint
    }
}

/// Decoded `watchman settings set --json`: with `--if-unset`, `kept` has the
/// project's own values it left alone, by key.
package struct WatchmanSettingsSetReply: Decodable, Equatable, Sendable {
    package let stored: [String]
    package let kept: [String: String]?
}

/// What the database holds for one project's setup. `autoMerge` is nil until
/// the project has its own value (the CLI's source `default`).
package struct WatchmanProjectRows: Equatable, Sendable {
    package let name: String
    package var autoMerge: String?
    package var goal: String
    package var limits: [WatchmanProjectLimit]
    /// The approvals the project stored (`review_<doc>` rows).
    package var reviews: [WatchmanReviewDoc: WatchmanReviewer]
    /// The project's own report interval (`checkin_every`); nil on the default.
    package var checkinEvery: String?
    /// The project's own `parallel_sessions`; nil on the default.
    package var parallelSessions: String?

    package init(
        name: String,
        autoMerge: String?,
        goal: String,
        limits: [WatchmanProjectLimit],
        reviews: [WatchmanReviewDoc: WatchmanReviewer] = [:],
        checkinEvery: String? = nil,
        parallelSessions: String? = nil
    ) {
        (self.name, self.autoMerge, self.goal, self.limits) = (name, autoMerge, goal, limits)
        (self.reviews, self.checkinEvery, self.parallelSessions) = (reviews, checkinEvery, parallelSessions)
    }
}

/// One of the owner's limits (`watchman_extra_limits`); it holds on every project.
package struct WatchmanProjectLimit: Equatable, Identifiable, Sendable {
    package let id: Int64
    package let kind: String
    package let pattern: String
    /// RFC 3339, UTC.
    package let createdAt: String
    /// `chat`, `cli`, or nil for a row from before it was recorded.
    package let addedVia: String?

    package init(id: Int64, kind: String, pattern: String, createdAt: String, addedVia: String?) {
        (self.id, self.kind, self.pattern) = (id, kind, pattern)
        (self.createdAt, self.addedVia) = (createdAt, addedVia)
    }
}
