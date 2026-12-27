import Foundation
import WatchtowerSync

/// The tower's plan limits and AI spend, the one `usage-tower` record of the
/// `usage` slice (iPhone usage spec, "Payload"). Read-only on the phone.
///
/// Wire: RelayCoder JSON (snake_case keys, Unix-second dates, null when
/// absent). The `*_clipped` flags are omitted when false. Unknown keys are
/// ignored, so a newer Mac's extra fields never break an older phone. String
/// enums (`state`, `reason`, `projection_state`, `period`) stay plain strings:
/// `UsagePresentation` reads an unknown value as the neutral case.
public struct UsageSnapshot: Codable, Equatable, Sendable {
    public let schema: Int
    public let generatedAt: Date
    /// Plan limits on the Mac (Feature Manager). False decides first: every
    /// provider then reads as off, whatever its own state says.
    public let plansEnabled: Bool
    /// In the hub's order: Claude, Codex, then any other plan once the Mac has read it.
    public let plans: [Plan]
    /// nil when the spend build failed on the Mac; `spendError` says why.
    public let spend: Spend?
    /// "" with a spend, else a class such as "unavailable" or "failed".
    public let spendError: String

    public init(
        schema: Int = 1, generatedAt: Date, plansEnabled: Bool, plans: [Plan], spend: Spend?, spendError: String = ""
    ) {
        self.schema = schema
        self.generatedAt = generatedAt
        self.plansEnabled = plansEnabled
        self.plans = plans
        self.spend = spend
        self.spendError = spendError
    }

    /// One provider's plan limits.
    public struct Plan: Codable, Equatable, Sendable {
        /// The provider's id: "claude", "codex", "agy".
        public let provider: String
        /// The product's name on screens ("Claude"), as the hub's registry gives it.
        public let title: String
        /// The tool that spends the plan on the Mac ("Claude Code").
        public let tool: String
        /// "ok", "off", "unavailable" or "error".
        public let state: String
        /// A public reason code ("not_fetched", "unsupported_auth", "storage", …), "" with `ok`.
        public let reason: String
        /// The plan's name ("Max", "Pro"), "" when unknown.
        public let plan: String
        public let planClipped: Bool? // swiftlint:disable:this discouraged_optional_boolean
        /// When the Mac last read the numbers; nil when it never did.
        public let fetchedAt: Date?
        /// At most 20, in the Mac's order; the rest are counted in `limitsMore`.
        public let limits: [Limit]
        public let limitsMore: Int

        public init(
            provider: String,
            title: String,
            tool: String,
            state: String,
            reason: String = "",
            plan: String = "",
            planClipped: Bool? = nil, // swiftlint:disable:this discouraged_optional_boolean
            fetchedAt: Date?,
            limits: [Limit] = [],
            limitsMore: Int = 0
        ) {
            self.provider = provider
            self.title = title
            self.tool = tool
            self.state = state
            self.reason = reason
            self.plan = plan
            self.planClipped = planClipped
            self.fetchedAt = fetchedAt
            self.limits = limits
            self.limitsMore = limitsMore
        }
    }

    /// One limit window of a plan.
    public struct Limit: Codable, Equatable, Sendable {
        /// Opaque; a clipped key ends in "~" plus 8 hex digits.
        public let key: String
        public let keyClipped: Bool? // swiftlint:disable:this discouraged_optional_boolean
        public let label: String
        public let labelClipped: Bool? // swiftlint:disable:this discouraged_optional_boolean
        public let windowMins: Int?
        /// 0–100, rounded on the Mac.
        public let percent: Int
        public let resetsAt: Date?
        /// Claude's 5-hour and week windows of the primary bucket.
        public let primary: Bool
        /// "will_hit", "safe", or "" when the Mac has no drawable projection.
        public let projectionState: String
        /// When the window is projected to be reached; only with "will_hit".
        public let hitAt: Date?

        public init(
            key: String,
            keyClipped: Bool? = nil, // swiftlint:disable:this discouraged_optional_boolean
            label: String,
            labelClipped: Bool? = nil, // swiftlint:disable:this discouraged_optional_boolean
            windowMins: Int?,
            percent: Int,
            resetsAt: Date?,
            primary: Bool = false,
            projectionState: String = "",
            hitAt: Date? = nil
        ) {
            self.key = key
            self.keyClipped = keyClipped
            self.label = label
            self.labelClipped = labelClipped
            self.windowMins = windowMins
            self.percent = percent
            self.resetsAt = resetsAt
            self.primary = primary
            self.projectionState = projectionState
            self.hitAt = hitAt
        }
    }

    /// What the tower spent on AI.
    public struct Spend: Codable, Equatable, Sendable {
        /// The oldest call the ledger holds; nil when it holds none.
        public let ledgerSince: Date?
        /// "today", "7d" and "30d", in that order.
        public let periods: [Period]

        public init(ledgerSince: Date?, periods: [Period]) {
            self.ledgerSince = ledgerSince
            self.periods = periods
        }
    }

    /// One period's spend: the total over the four sections, then each section.
    public struct Period: Codable, Equatable, Sendable {
        public let period: String
        /// nil when no call in the period had a price.
        public let costUsd: Double?
        public let costIsEstimate: Bool
        /// Some calls had no price, so the total is a lower bound.
        public let costIsLowerBound: Bool
        public let tokens: Int
        public let calls: Int
        public let watchtower: Double?
        public let ownAutomations: Double?
        public let chats: Double?
        /// From agent logs, not the ledger: approximate.
        public let workbenches: Double?
        /// The window the Mac totalled: "today" runs from the Mac's local
        /// midnight to the next one, "7d" and "30d" end when the Mac built
        /// them. Required in schema 1 (the hub and the phone ship together).
        public let start: Date
        public let end: Date

        public init(
            period: String,
            costUsd: Double?,
            costIsEstimate: Bool = false,
            costIsLowerBound: Bool = false,
            tokens: Int,
            calls: Int,
            watchtower: Double?,
            ownAutomations: Double?,
            chats: Double?,
            workbenches: Double?,
            start: Date,
            end: Date
        ) {
            self.period = period
            self.costUsd = costUsd
            self.costIsEstimate = costIsEstimate
            self.costIsLowerBound = costIsLowerBound
            self.tokens = tokens
            self.calls = calls
            self.watchtower = watchtower
            self.ownAutomations = ownAutomations
            self.chats = chats
            self.workbenches = workbenches
            self.start = start
            self.end = end
        }
    }
}
