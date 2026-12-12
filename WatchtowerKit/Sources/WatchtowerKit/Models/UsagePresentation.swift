import Foundation

/// The colour of a usage number (iPhone usage spec D10).
public enum UsageTone: Equatable, Sendable {
    case normal
    /// Orange: 80 % or more, or projected to be reached before the reset.
    case warning
    /// Red: 100 %.
    case critical
    /// Untoned "as of": the numbers may be out of date.
    case stale

    fileprivate var rank: Int {
        switch self {
        case .stale: 0
        case .normal: 1
        case .warning: 2
        case .critical: 3
        }
    }
}

/// What the presentation needs besides the snapshot.
public struct UsageContext: Sendable {
    public let now: Date
    /// The heartbeat says the tower is away: every provider is stale.
    public let towerAway: Bool
    /// The heartbeat's `inbox: policy_off` (the organization's `workbench_only`).
    public let policyOff: Bool
    /// Clock times ("HH:mm") and days are drawn in this calendar's time zone.
    public let calendar: Calendar

    public init(now: Date, towerAway: Bool = false, policyOff: Bool = false, calendar: Calendar = .current) {
        self.now = now
        self.towerAway = towerAway
        self.policyOff = policyOff
        self.calendar = calendar
    }
}

/// One provider card of the Usage screen.
public struct UsageProviderCard: Equatable, Sendable {
    public let title: String
    /// The plan's name, nil when unknown.
    public let planLine: String?
    /// "as of HH:mm" for stale numbers, or why there are no numbers.
    public let statusLine: String?
    public let rows: [UsageLimitRow]
    /// "+N more on the Mac" when the hub capped the limits.
    public let moreLine: String?
    public let tone: UsageTone
}

/// One limit bar of a provider card.
public struct UsageLimitRow: Equatable, Sendable {
    public let label: String
    public let percent: Int
    /// "Resets 16:30" or "Resets Mon 09:00"; nil without a reset time or for stale numbers.
    public let resetText: String?
    public let tone: UsageTone
}

/// One labelled amount of the spend card.
public struct UsageSpendRow: Equatable, Sendable {
    public let label: String
    public let value: String
}

/// The spend card for one period.
public struct UsageSpendCard: Equatable, Sendable {
    /// "$3.20", or "—" when no call had a price.
    public let total: String
    /// "1.2M tokens · 214 calls", with the price caveats.
    public let meta: String
    /// "Counted since 2 Dec" when the ledger is younger than the period.
    public let countedSince: String?
    /// Watchtower, Your automations, Chats, Workbenches (≈).
    public let rows: [UsageSpendRow]
}

/// All the copy and tone of the phone's usage surfaces (iPhone usage spec,
/// "Kit"; mockup frames 1b, 2, 3 and 3b). Pure: `now` comes in through
/// `UsageContext`.
public enum UsagePresentation {
    /// Numbers older than this are stale.
    public static let staleAfter: TimeInterval = 15 * 60

    // MARK: - Inbox line and Apps tile

    /// The Inbox line; nil = no line (no snapshot, the organization's policy
    /// is off, or nothing to say).
    public static func inboxLine(_ s: UsageSnapshot?, _ c: UsageContext) -> (text: String, tone: UsageTone)? {
        guard let s, !c.policyOff else { return nil }
        let shown = shownPlans(s)
        if shown.isEmpty {
            guard let today = todayText(s, c, line: true) else { return nil }
            return ("◔ AI today \(today)", .normal)
        }
        let fresh = shown.filter { !isStale($0, c) }
        if fresh.isEmpty {
            let parts = ["Limits as of \(time(oldestFetch(shown, s), c))"] + shown.map(shortForm)
            return ("◔ " + parts.joined(separator: " · "), .stale)
        }
        let claudeFresh = fresh.contains { $0.provider == claude }
        let anyReached = fresh.contains { reachedLimit($0) != nil }
        var parts: [String] = []
        for plan in shown {
            if isStale(plan, c) {
                parts.append("\(shortForm(plan)) as of \(time(plan.fetchedAt ?? s.generatedAt, c))")
            } else if let reached = reachedLimit(plan) {
                var part = "\(name(plan)) \(reachedName(reached, in: plan)) \(reached.percent)%"
                if let reset = reached.resetsAt, reset > c.now { part += " · resets \(clock(reset, c))" }
                parts.append(part)
            } else if plan.provider == claude || !claudeFresh {
                parts.append(longForm(plan))
            } else {
                parts.append("\(name(plan)) \(mostRestrictive(plan, c.now)?.percent ?? 0)%")
            }
        }
        if !anyReached, let today = todayText(s, c, line: true) { parts.append("today \(today)") }
        return ("◔ " + parts.joined(separator: " · "), tone(fresh, c.now))
    }

    /// The Apps tile's subtitle, in the Inbox line's tone.
    public static func tileSubtitle(_ s: UsageSnapshot?, _ c: UsageContext) -> (text: String, tone: UsageTone) {
        if c.policyOff { return ("Off by your organization's policy", .normal) }
        guard let s else { return ("Not on this Mac yet", .normal) }
        let shown = shownPlans(s)
        if shown.isEmpty {
            if !s.plansEnabled { return ("Plan limits are off on the Mac", .normal) }
            if let today = todayText(s, c, line: false) { return ("AI today \(today)", .normal) }
            return ("No numbers yet", .normal)
        }
        let fresh = shown.filter { !isStale($0, c) }
        if fresh.isEmpty { return ("Limits as of \(time(oldestFetch(shown, s), c))", .stale) }
        let parts = shown.map { plan in
            if isStale(plan, c) {
                return "\(shortForm(plan)) as of \(time(plan.fetchedAt ?? s.generatedAt, c))"
            }
            return "\(name(plan)) \(tilePercent(plan, c.now))%"
        }
        return (parts.joined(separator: " · "), tone(fresh, c.now))
    }

    /// The tone of one limit, fresh: red at 100 %, orange from 80 % or when
    /// the window is projected to be reached before it resets.
    public static func limitTone(_ l: UsageSnapshot.Limit, now: Date) -> UsageTone {
        if l.percent >= 100 { return .critical }
        if l.percent >= 80 || willHit(l, now) { return .warning }
        return .normal
    }

    // MARK: - Usage screen

    /// The screen's note above the cards when plan limits are off on the Mac.
    public static func plansNotice(_ s: UsageSnapshot) -> String? {
        s.plansEnabled ? nil : "Plan limits are off on the Mac (Feature Manager). AI spend below is still counted."
    }

    /// The spend card's place when the Mac published no spend.
    public static func spendNotice(_ s: UsageSnapshot) -> String? {
        s.spend == nil ? "Spend unavailable on the Mac" : nil
    }

    /// One provider's card. The caller shows no cards when `plansNotice` is set.
    public static func providerCard(_ p: UsageSnapshot.Plan, _ c: UsageContext) -> UsageProviderCard {
        let planLine = p.plan.isEmpty ? nil : p.plan
        let more = p.limitsMore > 0 ? "+\(p.limitsMore) more on the Mac" : nil
        guard p.state == "ok" else {
            return UsageProviderCard(
                title: name(p), planLine: planLine, statusLine: statusText(p), rows: [], moreLine: nil, tone: .normal
            )
        }
        let stale = isStale(p, c)
        let rows = p.limits.map { l in
            UsageLimitRow(
                label: l.label, percent: l.percent,
                resetText: stale ? nil : resetText(l, c),
                tone: stale ? .stale : limitTone(l, now: c.now)
            )
        }
        let status = stale ? p.fetchedAt.map { "as of \(time($0, c))" } ?? "Not fetched yet" : nil
        return UsageProviderCard(
            title: name(p), planLine: planLine, statusLine: status, rows: rows, moreLine: more,
            tone: stale ? .stale : maxTone(p.limits.map { limitTone($0, now: c.now) })
        )
    }

    /// The spend card for "today", "7d" or "30d"; nil without that period.
    public static func spendCard(_ s: UsageSnapshot, period: String, _ c: UsageContext) -> UsageSpendCard? {
        guard let spend = s.spend, let p = spend.periods.first(where: { $0.period == period }) else { return nil }
        var meta = "\(compact(p.tokens)) \(plural(p.tokens, "token")) · \(p.calls) \(plural(p.calls, "call"))"
        if p.costUsd == nil, p.calls > 0 {
            meta += " · no price"
        } else {
            if p.costIsLowerBound { meta += " · some calls have no price" }
            if p.costIsEstimate { meta += " · partly estimated" }
        }
        var since: String?
        if let ledgerSince = spend.ledgerSince, let start = periodStart(period, from: s.generatedAt, c),
           ledgerSince > start {
            since = "Counted since \(format("d MMM", ledgerSince, c))"
        }
        let rows = [
            UsageSpendRow(label: "Watchtower", value: p.watchtower.map(money) ?? "—"),
            UsageSpendRow(label: "Your automations", value: p.ownAutomations.map(money) ?? "—"),
            UsageSpendRow(label: "Chats", value: p.chats.map(money) ?? "—"),
            UsageSpendRow(label: "Workbenches", value: p.workbenches.map { "≈ " + money($0) } ?? "—")
        ]
        return UsageSpendCard(total: p.costUsd.map(money) ?? "—", meta: meta, countedSince: since, rows: rows)
    }

    // MARK: - Providers

    private static let claude = "claude"

    /// The providers with numbers, Claude first. None while plan limits are off.
    private static func shownPlans(_ s: UsageSnapshot) -> [UsageSnapshot.Plan] {
        guard s.plansEnabled else { return [] }
        let ok = s.plans.filter { $0.state == "ok" }
        return ok.filter { $0.provider == claude } + ok.filter { $0.provider != claude }
    }

    private static func isStale(_ p: UsageSnapshot.Plan, _ c: UsageContext) -> Bool {
        guard !c.towerAway, let fetched = p.fetchedAt else { return true }
        return c.now.timeIntervalSince(fetched) > staleAfter
    }

    private static func oldestFetch(_ plans: [UsageSnapshot.Plan], _ s: UsageSnapshot) -> Date {
        plans.compactMap(\.fetchedAt).min() ?? s.generatedAt
    }

    private static func name(_ p: UsageSnapshot.Plan) -> String {
        switch p.provider {
        case "claude": "Claude"
        case "codex": "Codex"
        default: p.provider.prefix(1).uppercased() + p.provider.dropFirst()
        }
    }

    /// The tool that signs in on the Mac, for the "doesn't apply" copy.
    private static func tool(_ p: UsageSnapshot.Plan) -> String {
        p.provider == claude ? "Claude Code" : name(p)
    }

    /// The first limit at 100 % among the most telling ones; nil when none is reached.
    private static func reachedLimit(_ p: UsageSnapshot.Plan) -> UsageSnapshot.Limit? {
        let primaries = p.limits.filter { $0.primary && $0.percent >= 100 }
        return primaries.first ?? p.limits.first { $0.percent >= 100 }
    }

    /// The first limit at 100 %, else the drawable will_hit with the earliest
    /// hit (as the Mac ranks them), else the highest percent.
    private static func mostRestrictive(_ p: UsageSnapshot.Plan, _ now: Date) -> UsageSnapshot.Limit? {
        p.limits.first { $0.percent >= 100 }
            ?? p.limits.filter { willHit($0, now) }.min { ($0.hitAt ?? .distantFuture) < ($1.hitAt ?? .distantFuture) }
            ?? p.limits.max { $0.percent < $1.percent }
    }

    /// A fresh provider's tile number: a reached limit's percent first, so the
    /// number agrees with the red tone; else Claude's highest primary window
    /// and Codex's most restrictive limit.
    private static func tilePercent(_ p: UsageSnapshot.Plan, _ now: Date) -> Int {
        if let reached = reachedLimit(p) { return reached.percent }
        return p.provider == claude ? shortPercent(p) : mostRestrictive(p, now)?.percent ?? 0
    }

    /// How the 100 % form names a reached limit: its window ("5h", "week") when
    /// it is a primary one or the provider marks none (Codex); its own label
    /// otherwise, so a reached "Weekly · Opus" never reads like Claude's week.
    private static func reachedName(_ l: UsageSnapshot.Limit, in p: UsageSnapshot.Plan) -> String {
        l.primary || !p.limits.contains(where: \.primary) ? window(l) : l.label
    }

    /// "<Provider> N%": the highest percent of the primary limits, or of all
    /// limits without a primary one. Used for stale numbers.
    private static func shortForm(_ p: UsageSnapshot.Plan) -> String {
        "\(name(p)) \(shortPercent(p))%"
    }

    private static func shortPercent(_ p: UsageSnapshot.Plan) -> Int {
        let primaries = p.limits.filter(\.primary)
        return (primaries.isEmpty ? p.limits : primaries).map(\.percent).max() ?? 0
    }

    /// "<Provider> 5h N% · week N%": the 5-hour and week windows (the primary
    /// ones when the provider marks any; the highest of each window otherwise),
    /// or the most restrictive limit when it has neither.
    private static func longForm(_ p: UsageSnapshot.Plan) -> String {
        let primaries = p.limits.filter(\.primary)
        let pool = primaries.isEmpty ? p.limits : primaries
        let windows = [300, 10_080].compactMap { mins in
            pool.filter { $0.windowMins == mins }.max { $0.percent < $1.percent }
        }
        let picked = windows.isEmpty ? pool.max { $0.percent < $1.percent }.map { [$0] } ?? [] : windows
        guard !picked.isEmpty else { return shortForm(p) }
        return "\(name(p)) " + picked.map { "\(window($0)) \($0.percent)%" }.joined(separator: " · ")
    }

    /// "5h", "week", "Nh" or "Nd" from the window length; the label without one.
    private static func window(_ l: UsageSnapshot.Limit) -> String {
        guard let mins = l.windowMins, mins > 0 else { return l.label }
        switch mins {
        case 300: return "5h"
        case 10_080: return "week"
        case let m where m.isMultiple(of: 1440): return "\(m / 1440)d"
        case let m where m.isMultiple(of: 60): return "\(m / 60)h"
        default: return "\(mins)m"
        }
    }

    private static func statusText(_ p: UsageSnapshot.Plan) -> String {
        let doesNotApply = "Plan limits don't apply: \(tool(p))"
        switch (p.state, p.reason) {
        case ("off", _), (_, "feature_disabled"):
            return "Plan limits are off on the Mac (Feature Manager)."
        case ("error", let reason):
            let why = reason.isEmpty ? "" : " (\(reason.replacingOccurrences(of: "_", with: " ")))"
            return "Couldn't read \(name(p)) limits on the Mac\(why). The Mac retries on its own."
        case (_, "not_fetched"): return "\(name(p)) limits are not fetched yet on the Mac."
        case (_, "unsupported_auth"): return "\(doesNotApply) signs in with an API key."
        case (_, "cloud_bedrock"): return "\(doesNotApply) runs on Amazon Bedrock."
        case (_, "cloud_vertex"): return "\(doesNotApply) runs on Google Vertex AI."
        case (_, "cloud_foundry"): return "\(doesNotApply) runs on Microsoft Foundry."
        case (_, "cli_missing"): return "\(tool(p)) isn't installed on the Mac."
        case (_, "unsupported_cli"): return "\(tool(p)) on the Mac is too old to report plan limits."
        case (_, "no_credentials"): return "\(tool(p)) isn't signed in on the Mac."
        default: return "\(name(p)) plan limits aren't available on the Mac."
        }
    }

    // MARK: - Tone

    /// A drawable will_hit that lands in the future and before the reset.
    private static func willHit(_ l: UsageSnapshot.Limit, _ now: Date) -> Bool {
        guard l.projectionState == "will_hit", let hit = l.hitAt, hit > now else { return false }
        guard let reset = l.resetsAt else { return true }
        return hit < reset
    }

    /// The highest tone over every limit of the fresh providers.
    private static func tone(_ fresh: [UsageSnapshot.Plan], _ now: Date) -> UsageTone {
        maxTone(fresh.flatMap(\.limits).map { limitTone($0, now: now) })
    }

    private static func maxTone(_ tones: [UsageTone]) -> UsageTone {
        tones.max { $0.rank < $1.rank } ?? .normal
    }

    // MARK: - Formats

    /// Today's spend for the line ("$3.20", or "214 calls · no price" when no
    /// call had a price) and the tile ("$3.20" or "214 calls"). nil without
    /// calls, or when the snapshot was built on an earlier day than `now`:
    /// its "today" is not today any more.
    private static func todayText(_ s: UsageSnapshot, _ c: UsageContext, line: Bool) -> String? {
        guard c.calendar.isDate(s.generatedAt, inSameDayAs: c.now),
              let today = s.spend?.periods.first(where: { $0.period == "today" }) else { return nil }
        if let cost = today.costUsd { return money(cost) }
        guard today.calls > 0 else { return nil }
        let calls = "\(today.calls) \(plural(today.calls, "call"))"
        return line ? calls + " · no price" : calls
    }

    private static func money(_ value: Double) -> String {
        String(format: "$%.2f", value)
    }

    /// "1.2M", "840K", "999".
    private static func compact(_ value: Int) -> String {
        func trimmed(_ x: Double) -> String {
            let text = String(format: "%.1f", x)
            return text.hasSuffix(".0") ? String(text.dropLast(2)) : text
        }
        let thousands = (Double(value) / 1_000 * 10).rounded() / 10
        if thousands >= 1_000 { return trimmed(Double(value) / 1_000_000) + "M" }
        if value >= 1_000 { return trimmed(thousands) + "K" }
        return "\(value)"
    }

    private static func plural(_ count: Int, _ word: String) -> String {
        count == 1 ? word : word + "s"
    }

    private static func resetText(_ l: UsageSnapshot.Limit, _ c: UsageContext) -> String? {
        guard let reset = l.resetsAt, reset > c.now else { return nil }
        return "Resets " + clock(reset, c)
    }

    /// "16:30" later today, "Mon 09:00" on a later day.
    private static func clock(_ date: Date, _ c: UsageContext) -> String {
        format(c.calendar.isDate(date, inSameDayAs: c.now) ? "HH:mm" : "EEE HH:mm", date, c)
    }

    /// The first moment a period counts, from when the Mac built it: that
    /// day's midnight, or 7/30 days back.
    private static func periodStart(_ period: String, from built: Date, _ c: UsageContext) -> Date? {
        switch period {
        case "today": c.calendar.startOfDay(for: built)
        case "7d": built.addingTimeInterval(-7 * 86_400)
        case "30d": built.addingTimeInterval(-30 * 86_400)
        default: nil
        }
    }

    private static func time(_ date: Date, _ c: UsageContext) -> String {
        format("HH:mm", date, c)
    }

    private static func format(_ pattern: String, _ date: Date, _ c: UsageContext) -> String {
        formatters.string(pattern, date, c.calendar)
    }

    private static let formatters = FormatterCache()
}

/// DateFormatters by pattern, calendar and time zone: building one costs more
/// than formatting, and the line and tile are drawn on every replica change.
/// DateFormatter is not Sendable, so the cache keeps them behind a lock and
/// formats under it too.
private final class FormatterCache: @unchecked Sendable {
    private let lock = NSLock()
    private var cache: [String: DateFormatter] = [:]

    func string(_ pattern: String, _ date: Date, _ calendar: Calendar) -> String {
        lock.lock()
        defer { lock.unlock() }
        let key = "\(pattern)|\(calendar.identifier)|\(calendar.timeZone.identifier)"
        if let formatter = cache[key] { return formatter.string(from: date) }
        let formatter = DateFormatter()
        formatter.locale = Locale(identifier: "en_US_POSIX")
        formatter.calendar = calendar
        formatter.timeZone = calendar.timeZone
        formatter.dateFormat = pattern
        cache[key] = formatter
        return formatter.string(from: date)
    }
}
