import Foundation

/// What `watchtower agents history --json` prints (#3124, spec §5): the
/// agents' spend per day, week or month, Watchtower's own AI beside it in
/// the All view, and the tuning markers. Mirrors the Go `History` in
/// `internal/agentreport` (keys pinned by `TestAgentsHistoryJSON_PinnedKeys`,
/// the fixture by `TestDesktopHistoryFixture`).
package struct AgentHistory: Decodable, Equatable, Sendable {
    /// `day`, `week` or `month`.
    package let by: String
    /// `all`, `claude` or `codex`.
    package let agent: String
    /// nil in the All view (every workbench).
    package let workbench: Int64?
    /// The first bucket's start and today, YYYY-MM-DD.
    package let from: String
    package let to: String
    package let buckets: [AgentHistoryBucket]
    package let totals: AgentHistoryTotals
    /// Oldest first; none when the key is absent.
    package let markers: [AgentHistoryMarker]

    enum CodingKeys: String, CodingKey {
        case by, agent, workbench, from, to, buckets, totals, markers
    }

    package init(from decoder: any Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        by = try container.decode(String.self, forKey: .by)
        agent = try container.decode(String.self, forKey: .agent)
        workbench = try container.decodeIfPresent(Int64.self, forKey: .workbench)
        from = try container.decode(String.self, forKey: .from)
        to = try container.decode(String.self, forKey: .to)
        buckets = try container.decode([AgentHistoryBucket].self, forKey: .buckets)
        totals = try container.decode(AgentHistoryTotals.self, forKey: .totals)
        markers = try container.decodeIfPresent([AgentHistoryMarker].self, forKey: .markers) ?? []
    }
}

/// One day, week (from Monday) or calendar month, local.
package struct AgentHistoryBucket: Decodable, Equatable, Sendable {
    /// YYYY-MM-DD.
    package let start: String
    package let sessions: Int
    package let cost: AgentSpendCategories
    /// Watchtower's own AI; nil for one workbench (D12).
    package let ownAIUSD: Double?
    package let costPerSession: Double

    enum CodingKeys: String, CodingKey {
        case start, sessions, cost
        case ownAIUSD = "own_ai_usd", costPerSession = "cost_per_session"
    }
}

/// The buckets' sums; `avgPerBucket` and `workShare` are of the agents'
/// spend only.
package struct AgentHistoryTotals: Decodable, Equatable, Sendable {
    package let agentsUSD: Double
    package let ownAIUSD: Double?
    package let avgPerBucket: Double
    package let workShare: Double

    enum CodingKeys: String, CodingKey {
        case agentsUSD = "agents_usd", ownAIUSD = "own_ai_usd"
        case avgPerBucket = "avg_per_bucket", workShare = "work_share"
    }
}

/// A tuning change (`claude_md`, `rules`, `skills`, `coach`) and the median
/// session cost 7 days each side of it.
package struct AgentHistoryMarker: Decodable, Equatable, Sendable {
    /// RFC 3339, local.
    package let at: String
    package let kind: String
    package let label: String
    package let before: AgentHistorySide
    package let after: AgentHistorySide
    /// nil when either side has fewer than 5 sessions ("too early to tell").
    package let effectPct: Double?

    enum CodingKeys: String, CodingKey {
        case at, kind, label, before, after
        case effectPct = "effect_pct"
    }
}

/// One side of a marker.
package struct AgentHistorySide: Decodable, Equatable, Sendable {
    package let sessions: Int
    package let medianCost: Double

    enum CodingKeys: String, CodingKey {
        case sessions
        case medianCost = "median_cost"
    }
}
