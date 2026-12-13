import Foundation
import WatchtowerKit
import XCTest

/// The copy and tone of the phone's usage line, tile and screen cards
/// (iPhone usage spec D10, F1–F7, F15; mockup frames 1b and 3b). Every date is
/// fixed: Saturday 12 Dec 2026, UTC, "now" 14:00 unless a test says otherwise.
final class UsagePresentationTests: XCTestCase {
    private typealias Limit = UsageSnapshot.Limit
    private typealias Plan = UsageSnapshot.Plan

    private static let calendar: Calendar = {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = TimeZone(identifier: "UTC") ?? .current
        return calendar
    }()

    /// 12 Dec 2026 at hh:mm UTC (`day` shifts the date).
    private func at(_ hour: Int, _ minute: Int, day: Int = 12) -> Date {
        let seconds: Int = (day - 12) * 86_400 + hour * 3_600 + minute * 60
        return Date(timeIntervalSince1970: 1_797_033_600 + TimeInterval(seconds))
    }

    private func context(now: Date? = nil, away: Bool = false, policyOff: Bool = false) -> UsageContext {
        UsageContext(now: now ?? at(14, 0), towerAway: away, policyOff: policyOff, calendar: Self.calendar)
    }

    // MARK: - Fixtures

    private func session(_ percent: Int, reset: Date?, projection: String = "", hitAt: Date? = nil) -> Limit {
        Limit(key: "session", label: "5-hour", windowMins: 300, percent: percent, resetsAt: reset, primary: true,
              projectionState: projection, hitAt: hitAt)
    }

    private func claude(
        fetched: Date?, session: Int = 42, reset: Date? = nil, projection: String = "", hitAt: Date? = nil
    ) -> Plan {
        Plan(provider: "claude", title: "Claude", tool: "Claude Code", state: "ok", plan: "Max", fetchedAt: fetched, limits: [
            self.session(session, reset: reset ?? at(16, 30), projection: projection, hitAt: hitAt),
            Limit(key: "weekly_all", label: "Weekly", windowMins: 10_080, percent: 61, resetsAt: at(9, 0, day: 14),
                  primary: true),
            Limit(key: "weekly_scoped:opus", label: "Weekly · Opus", windowMins: 10_080, percent: 12,
                  resetsAt: at(9, 0, day: 14))
        ])
    }

    /// Codex with one 5-hour window at 18 % (`week` adds a week window).
    private func codex(fetched: Date?, week: Int? = nil, projection: String = "", hitAt: Date? = nil) -> Plan {
        var limits = [Limit(key: "codex_5h", label: "5 hours", windowMins: 300, percent: 18, resetsAt: at(17, 10),
                            projectionState: projection, hitAt: hitAt)]
        if let week {
            limits.append(Limit(key: "codex_week", label: "Weekly", windowMins: 10_080, percent: week,
                                resetsAt: at(11, 0, day: 17)))
        }
        return Plan(provider: "codex", title: "Codex", tool: "Codex", state: "ok", plan: "Pro", fetchedAt: fetched, limits: limits)
    }

    private func unavailable(_ provider: String, _ reason: String) -> Plan {
        let (title, tool) = provider == "claude" ? ("Claude", "Claude Code") : ("Codex", "Codex")
        return Plan(provider: provider, title: title, tool: tool, state: "unavailable", reason: reason, fetchedAt: nil)
    }

    private func period(
        _ name: String = "today",
        cost: Double? = 3.20,
        estimate: Bool = false,
        lowerBound: Bool = false,
        workbenches: Double? = 0.50,
        built: Date? = nil
    ) -> UsageSnapshot.Period {
        let (start, end) = window(name, built: built ?? at(14, 0))
        return UsageSnapshot.Period(period: name, costUsd: cost, costIsEstimate: estimate, costIsLowerBound: lowerBound,
                                    tokens: 1_200_000, calls: 214,
                                    watchtower: 1.10, ownAutomations: 0.40, chats: 1.20, workbenches: workbenches,
                                    start: start, end: end)
    }

    /// The window a UTC Mac would publish for a period built at `built`.
    private func window(_ name: String, built: Date) -> (Date, Date) {
        switch name {
        case "today":
            let midnight = Self.calendar.startOfDay(for: built)
            return (midnight, midnight.addingTimeInterval(86_400))
        case "7d": return (built.addingTimeInterval(-7 * 86_400), built)
        default: return (built.addingTimeInterval(-30 * 86_400), built)
        }
    }

    private var spend: UsageSnapshot.Spend {
        UsageSnapshot.Spend(ledgerSince: at(8, 0, day: 2), periods: [period()])
    }

    private func snapshot(
        _ plans: [Plan], enabled: Bool = true, spend: UsageSnapshot.Spend?? = .none, generated: Date? = nil
    ) -> UsageSnapshot {
        UsageSnapshot(generatedAt: generated ?? at(14, 0), plansEnabled: enabled, plans: plans,
                      spend: spend ?? self.spend, spendError: "")
    }

    private func line(_ s: UsageSnapshot?, _ c: UsageContext? = nil) -> (String, UsageTone)? {
        UsagePresentation.inboxLine(s, c ?? context()).map { ($0.text, $0.tone) }
    }

    private func assertLine(
        _ s: UsageSnapshot,
        _ c: UsageContext?,
        _ text: String,
        _ tone: UsageTone,
        file: StaticString = #filePath,
        line lineNumber: UInt = #line
    ) {
        let got = line(s, c)
        XCTAssertEqual(got?.0, text, file: file, line: lineNumber)
        XCTAssertEqual(got?.1, tone, file: file, line: lineNumber)
    }

    private func tile(_ s: UsageSnapshot?, _ c: UsageContext? = nil) -> (String, UsageTone) {
        let got = UsagePresentation.tileSubtitle(s, c ?? context())
        return (got.text, got.tone)
    }

    // MARK: - Inbox line

    func testLineNormal() {
        assertLine(snapshot([claude(fetched: at(13, 58)), codex(fetched: at(13, 58))]),
                   nil, "◔ Claude 5h 42% · week 61% · Codex 18% · today $3.20", .normal)
    }

    func testEightyPercentIsWarning() {
        assertLine(snapshot([claude(fetched: at(13, 58), session: 86), codex(fetched: at(13, 58))]),
                   nil, "◔ Claude 5h 86% · week 61% · Codex 18% · today $3.20", .warning)
        XCTAssertEqual(UsagePresentation.limitTone(session(80, reset: nil), now: at(14, 0)), .warning)
        XCTAssertEqual(UsagePresentation.limitTone(session(79, reset: nil), now: at(14, 0)), .normal)
    }

    func testHundredIsCritical() {
        assertLine(snapshot([claude(fetched: at(13, 58), session: 100), codex(fetched: at(13, 58))]),
                   nil, "◔ Claude 5h 100% · resets 16:30 · Codex 18%", .critical)
    }

    func testWillHitBeforeResetIsOrange() {
        let plan = claude(fetched: at(13, 58), projection: "will_hit", hitAt: at(16, 10))
        assertLine(snapshot([plan, codex(fetched: at(13, 58))]),
                   nil, "◔ Claude 5h 42% · week 61% · Codex 18% · today $3.20", .warning)
        XCTAssertEqual(UsagePresentation.limitTone(plan.limits[0], now: at(14, 0)), .warning)
        let noReset = session(42, reset: nil, projection: "will_hit", hitAt: at(16, 10))
        XCTAssertEqual(UsagePresentation.limitTone(noReset, now: at(14, 0)), .warning)
    }

    func testWillHitAfterResetIsNormal() {
        let plan = claude(fetched: at(13, 58), projection: "will_hit", hitAt: at(16, 45))
        assertLine(snapshot([plan, codex(fetched: at(13, 58))]),
                   nil, "◔ Claude 5h 42% · week 61% · Codex 18% · today $3.20", .normal)
        // A hit time already past, or a "safe" projection, is no warning either.
        let past = session(42, reset: at(16, 30), projection: "will_hit", hitAt: at(13, 0))
        XCTAssertEqual(UsagePresentation.limitTone(past, now: at(14, 0)), .normal)
        let safe = session(42, reset: at(16, 30), projection: "safe", hitAt: at(16, 10))
        XCTAssertEqual(UsagePresentation.limitTone(safe, now: at(14, 0)), .normal)
    }

    func testAwayTowerShowsAsOfUntoned() {
        // Mockup 1b: Claude's highest primary limit reads 42 %.
        let plan = Plan(provider: "claude", title: "Claude", tool: "Claude Code", state: "ok", fetchedAt: at(14, 5),
                        limits: [session(42, reset: at(16, 30))])
        let away = context(now: at(14, 10), away: true)
        let s = snapshot([plan, codex(fetched: at(14, 5))])
        assertLine(s, away, "◔ Limits as of 14:05 · Claude 42% · Codex 18%", .stale)
        XCTAssertEqual(tile(s, away).0, "Limits as of 14:05")
        XCTAssertEqual(tile(s, away).1, .stale)
        XCTAssertEqual(UsagePresentation.providerCard(plan, away).rows.map(\.tone), [.stale])
        XCTAssertEqual(UsagePresentation.providerCard(plan, away).rows.map(\.resetText), [nil])
        // A 100 % read while away is not trusted: short form, untoned, spend still dropped.
        let reached = snapshot([claude(fetched: at(14, 5), session: 100), codex(fetched: at(14, 5))])
        assertLine(reached, away, "◔ Limits as of 14:05 · Claude 100% · Codex 18%", .stale)
    }

    func testOneProviderStaleKeepsTheOther() {
        // Codex's will_hit would be orange if it were fresh; stale, it adds nothing.
        let s = snapshot([claude(fetched: at(13, 58)),
                          codex(fetched: at(13, 40), projection: "will_hit", hitAt: at(16, 0))])
        assertLine(s, nil, "◔ Claude 5h 42% · week 61% · Codex 18% as of 13:40 · today $3.20", .normal)
        let tile = tile(s)
        XCTAssertEqual(tile.0, "Claude 61% · Codex 18% as of 13:40")
        XCTAssertEqual(tile.1, .normal)
    }

    func testStaleProviderAfter15Minutes() {
        let fresh = snapshot([claude(fetched: at(13, 46)), unavailable("codex", "not_fetched")])
        assertLine(fresh, nil, "◔ Claude 5h 42% · week 61% · today $3.20", .normal)
        let stale = snapshot([claude(fetched: at(13, 44)), unavailable("codex", "not_fetched")])
        assertLine(stale, nil, "◔ Limits as of 13:44 · Claude 61%", .stale)
        XCTAssertEqual(UsagePresentation.providerCard(stale.plans[0], context()).statusLine, "as of 13:44")
        XCTAssertEqual(UsagePresentation.providerCard(stale.plans[0], context()).tone, .stale)
    }

    func testPlansOffLine() {
        let s = snapshot([claude(fetched: at(13, 58)), codex(fetched: at(13, 58))], enabled: false)
        assertLine(s, nil, "◔ AI today $3.20", .normal)
        XCTAssertEqual(tile(s).0, "Plan limits are off on the Mac")
        XCTAssertEqual(UsagePresentation.plansNotice(s),
                       "Plan limits are off on the Mac (Feature Manager). AI spend below is still counted.")
        XCTAssertNil(UsagePresentation.plansNotice(snapshot([])))
    }

    func testPlansOffDecidesFirst() {
        // With plan limits off a provider may still read unavailable/not_fetched (no status row):
        // the phone reads plans_enabled first and says "off", not "no numbers yet".
        let s = snapshot([unavailable("claude", "not_fetched"), unavailable("codex", "not_fetched")],
                         enabled: false, spend: .some(nil))
        XCTAssertNil(line(s))
        XCTAssertEqual(tile(s).0, "Plan limits are off on the Mac")
        XCTAssertNotNil(UsagePresentation.plansNotice(s))
    }

    func testAPIKeyClaudeLeftOutOfLine() {
        let s = snapshot([unavailable("claude", "unsupported_auth"), codex(fetched: at(13, 58), week: 33)])
        // F7: no Claude shown, so Codex takes Claude's long form.
        assertLine(s, nil, "◔ Codex 5h 18% · week 33% · today $3.20", .normal)
        XCTAssertEqual(tile(s).0, "Codex 33%")
        let card = UsagePresentation.providerCard(s.plans[0], context())
        XCTAssertEqual(card.title, "Claude")
        XCTAssertEqual(card.statusLine, "Plan limits don't apply: Claude Code signs in with an API key.")
        XCTAssertTrue(card.rows.isEmpty)
    }

    func testNotFetchedProviderCopy() {
        let s = snapshot([unavailable("claude", "not_fetched"), unavailable("codex", "not_fetched")])
        assertLine(s, nil, "◔ AI today $3.20", .normal)
        XCTAssertEqual(tile(s).0, "AI today $3.20")
        let card = UsagePresentation.providerCard(s.plans[1], context())
        XCTAssertEqual(card.statusLine, "Codex limits are not fetched yet on the Mac.")
        XCTAssertTrue(card.statusLine?.contains("not fetched yet") ?? false)
    }

    func testErrorAndOffProviderCards() {
        let error = Plan(provider: "codex", title: "Codex", tool: "Codex", state: "error", reason: "timeout", fetchedAt: nil)
        XCTAssertEqual(UsagePresentation.providerCard(error, context()).statusLine,
                       "Couldn't read Codex limits on the Mac (timeout). The Mac retries on its own.")
        let off = Plan(provider: "claude", title: "Claude", tool: "Claude Code", state: "off", fetchedAt: nil)
        XCTAssertEqual(UsagePresentation.providerCard(off, context()).statusLine,
                       "Plan limits are off on the Mac (Feature Manager).")
    }

    func testFreshCardRowsAndMore() {
        let plan = Plan(provider: "claude", title: "Claude", tool: "Claude Code", state: "ok", plan: "Max", fetchedAt: at(13, 58),
                        limits: claude(fetched: nil, session: 86).limits, limitsMore: 2)
        let card = UsagePresentation.providerCard(plan, context())
        XCTAssertEqual(card.title, "Claude")
        XCTAssertEqual(card.planLine, "Max")
        XCTAssertNil(card.statusLine)
        XCTAssertEqual(card.moreLine, "+2 more on the Mac")
        XCTAssertEqual(card.tone, .warning)
        XCTAssertEqual(card.rows.map(\.label), ["5-hour", "Weekly", "Weekly · Opus"])
        XCTAssertEqual(card.rows.map(\.tone), [.warning, .normal, .normal])
        // The plan marks its primary windows: the scoped week is dimmed, the primaries are not.
        XCTAssertEqual(card.rows.map(\.dimmed), [false, false, true])
    }

    func testAPlanWithoutPrimaryLimitsDimsNothing() {
        let card = UsagePresentation.providerCard(codex(fetched: at(13, 58), week: 40), context())
        XCTAssertEqual(card.rows.map(\.dimmed), [false, false])
    }

    func testLimitWithoutResetHasNoResetText() {
        let plan = Plan(provider: "claude", title: "Claude", tool: "Claude Code", state: "ok", fetchedAt: at(13, 58), limits: [
            session(42, reset: nil),
            Limit(key: "weekly_all", label: "Weekly", windowMins: 10_080, percent: 61, resetsAt: at(9, 0, day: 14),
                  primary: true),
            Limit(key: "x", label: "Today", windowMins: 60, percent: 5, resetsAt: at(16, 30))
        ])
        let rows = UsagePresentation.providerCard(plan, context()).rows
        XCTAssertEqual(rows.map(\.resetText), [nil, "Resets Mon 09:00", "Resets 16:30"])
        // At 100 % without a reset time the line drops "· resets".
        let reached = Plan(provider: "claude", title: "Claude", tool: "Claude Code", state: "ok", fetchedAt: at(13, 58),
                           limits: [session(100, reset: nil)])
        assertLine(snapshot([reached]), nil, "◔ Claude 5h 100%", .critical)
    }

    func testHundredWithOtherStale() {
        let s = snapshot([claude(fetched: at(13, 58), session: 100), codex(fetched: at(13, 40))])
        assertLine(s, nil, "◔ Claude 5h 100% · resets 16:30 · Codex 18% as of 13:40", .critical)
        let tile = tile(s)
        XCTAssertEqual(tile.0, "Claude 100% · Codex 18% as of 13:40")
        XCTAssertEqual(tile.1, .critical)
    }

    func testStaleHundredIsShortAndUntoned() {
        let s = snapshot([claude(fetched: at(13, 40), session: 100), codex(fetched: at(13, 58), week: 33)])
        assertLine(s, nil, "◔ Claude 100% as of 13:40 · Codex 5h 18% · week 33% · today $3.20", .normal)
    }

    // MARK: - Apps tile

    func testTileFollowsLineTone() {
        for (percent, tone) in [(42, UsageTone.normal), (86, .warning), (100, .critical)] {
            let s = snapshot([claude(fetched: at(13, 58), session: percent), codex(fetched: at(13, 58))])
            XCTAssertEqual(tile(s).1, tone, "\(percent)%")
            XCTAssertEqual(line(s)?.1, tone, "\(percent)%")
        }
        let s = snapshot([claude(fetched: at(13, 58)), codex(fetched: at(13, 58))])
        XCTAssertEqual(tile(s).0, "Claude 61% · Codex 18%")
        let willHit = snapshot([claude(fetched: at(13, 58), projection: "will_hit", hitAt: at(16, 10))])
        XCTAssertEqual(tile(willHit).1, .warning)
    }

    func testTilePolicyOffAndOldMac() {
        XCTAssertNil(line(nil))
        let policy = tile(nil, context(policyOff: true))
        XCTAssertEqual(policy.0, "Off by your organization's policy")
        XCTAssertEqual(policy.1, .normal)
        let oldMac = tile(nil)
        XCTAssertEqual(oldMac.0, "Not on this Mac yet")
        XCTAssertEqual(oldMac.1, .normal)
    }

    func testTileWithSnapshotButNoNumbers() {
        XCTAssertEqual(tile(snapshot([claude(fetched: at(13, 58))], enabled: false)).0,
                       "Plan limits are off on the Mac")
        let allStale = tile(snapshot([claude(fetched: at(13, 30)), codex(fetched: at(13, 40))]))
        XCTAssertEqual(allStale.0, "Limits as of 13:30")
        XCTAssertEqual(allStale.1, .stale)
        let empty = snapshot([unavailable("claude", "not_fetched"), unavailable("codex", "not_fetched")],
                             spend: .some(nil))
        XCTAssertEqual(tile(empty).0, "No numbers yet")
        XCTAssertNil(line(empty))
    }

    // MARK: - Spend card

    func testLowerBoundAndEstimateShowInMeta() throws {
        func card(_ p: UsageSnapshot.Period) throws -> UsageSpendCard {
            let s = snapshot([], spend: UsageSnapshot.Spend(ledgerSince: nil, periods: [p]))
            return try XCTUnwrap(UsagePresentation.spendCard(s, period: "today", context()))
        }
        XCTAssertEqual(try card(period()).meta, "1.2M tokens · 214 calls")
        let lower = try card(period(lowerBound: true))
        XCTAssertTrue(lower.meta.hasSuffix(" · some calls have no price"))
        XCTAssertEqual(lower.total, "$3.20")
        let estimate = try card(period(estimate: true))
        XCTAssertTrue(estimate.meta.hasSuffix(" · partly estimated"))
        XCTAssertEqual(estimate.total, "$3.20")
        XCTAssertEqual(try card(period(estimate: true, lowerBound: true)).meta,
                       "1.2M tokens · 214 calls · some calls have no price · partly estimated")
        let noPrice = try card(period(cost: nil))
        XCTAssertEqual(noPrice.total, "—")
        XCTAssertEqual(noPrice.meta, "1.2M tokens · 214 calls · no price")
    }

    func testSpendRowsOrderAndWorkbenchMark() throws {
        let card = try XCTUnwrap(UsagePresentation.spendCard(snapshot([]), period: "today", context()))
        XCTAssertEqual(card.total, "$3.20")
        XCTAssertFalse(card.total.contains("≈"))
        XCTAssertEqual(card.rows.map(\.label), ["Watchtower", "Your automations", "Chats", "Workbenches"])
        XCTAssertEqual(card.rows.map(\.value), ["$1.10", "$0.40", "$1.20", "≈ $0.50"])
        XCTAssertTrue(card.rows[3].value.hasPrefix("≈ "))
        let nullSection = snapshot([], spend: UsageSnapshot.Spend(ledgerSince: nil, periods: [period(workbenches: nil)]))
        XCTAssertEqual(UsagePresentation.spendCard(nullSection, period: "today", context())?.rows[3].value, "—")
        XCTAssertNil(UsagePresentation.spendCard(snapshot([]), period: "7d", context()))
        let noSpend = snapshot([], spend: .some(nil))
        XCTAssertNil(UsagePresentation.spendCard(noSpend, period: "today", context()))
        XCTAssertEqual(UsagePresentation.spendNotice(noSpend), "Spend unavailable on the Mac")
        XCTAssertNil(UsagePresentation.spendNotice(snapshot([])))
    }

    func testCountedSinceWhenLedgerIsYounger() {
        let s = snapshot([], spend: UsageSnapshot.Spend(
            ledgerSince: at(8, 0, day: 2), periods: [period(), period("7d"), period("30d")]
        ))
        XCTAssertEqual(UsagePresentation.spendCard(s, period: "30d", context())?.countedSince, "Counted since 2 Dec")
        XCTAssertNil(UsagePresentation.spendCard(s, period: "7d", context())?.countedSince)
        XCTAssertNil(UsagePresentation.spendCard(s, period: "today", context())?.countedSince)
    }

    func testTokenCounts() throws {
        func meta(_ tokens: Int, calls: Int) throws -> String {
            let p = UsageSnapshot.Period(period: "today", costUsd: 1, tokens: tokens, calls: calls,
                                         watchtower: nil, ownAutomations: nil, chats: nil, workbenches: nil,
                                         start: at(0, 0), end: at(0, 0, day: 13))
            let s = snapshot([], spend: UsageSnapshot.Spend(ledgerSince: nil, periods: [p]))
            return try XCTUnwrap(UsagePresentation.spendCard(s, period: "today", context())).meta
        }
        XCTAssertEqual(try meta(840_000, calls: 1), "840K tokens · 1 call")
        XCTAssertEqual(try meta(19_200_000, calls: 3_424), "19.2M tokens · 3424 calls")
        XCTAssertEqual(try meta(999_960, calls: 2), "1M tokens · 2 calls")
        XCTAssertEqual(try meta(512, calls: 2), "512 tokens · 2 calls")
    }

    // MARK: - Fix round 1

    func testPolicyOffWinsOverACachedSnapshot() {
        // F14: the replica may still hold the record the hub published before workbench_only.
        let s = snapshot([claude(fetched: at(13, 58)), codex(fetched: at(13, 58))])
        let policy = context(policyOff: true)
        XCTAssertNil(line(s, policy))
        XCTAssertEqual(tile(s, policy).0, "Off by your organization's policy")
        XCTAssertEqual(tile(s, policy).1, .normal)
    }

    func testUnpricedTodayKeepsTheLine() {
        let unpriced = UsageSnapshot.Spend(ledgerSince: nil, periods: [period(cost: nil)])
        let plansOff = snapshot([], enabled: false, spend: unpriced)
        assertLine(plansOff, nil, "◔ AI today 214 calls · no price", .normal)
        let noNumbers = snapshot([unavailable("claude", "not_fetched")], spend: unpriced)
        XCTAssertEqual(tile(noNumbers).0, "AI today 214 calls")
        assertLine(snapshot([claude(fetched: at(13, 58)), codex(fetched: at(13, 58))], spend: unpriced),
                   nil, "◔ Claude 5h 42% · week 61% · Codex 18% · today 214 calls · no price", .normal)
        // No calls and no price: nothing to say about today.
        let idle = UsageSnapshot.Period(period: "today", costUsd: nil, tokens: 0, calls: 0,
                                        watchtower: nil, ownAutomations: nil, chats: nil, workbenches: nil,
                                        start: at(0, 0), end: at(0, 0, day: 13))
        let empty = snapshot([unavailable("claude", "not_fetched")],
                             spend: UsageSnapshot.Spend(ledgerSince: nil, periods: [idle]))
        XCTAssertNil(line(empty))
        XCTAssertEqual(tile(empty).0, "No numbers yet")
    }

    func testYesterdaysSpendIsNotToday() {
        // Built at 23:50 on 11 Dec by a UTC Mac: its today ends at midnight.
        let built = at(23, 50, day: 11)
        let spend = UsageSnapshot.Spend(ledgerSince: nil, periods: [period(built: built), period("7d", built: built)])
        let afterMidnight = context(now: at(0, 5))
        let spendOnly = snapshot([unavailable("claude", "not_fetched")], spend: spend, generated: built)
        XCTAssertNil(line(spendOnly, afterMidnight))
        XCTAssertEqual(tile(spendOnly, afterMidnight).0, "No numbers yet")
        let withPlans = snapshot([claude(fetched: at(23, 58, day: 11)), codex(fetched: at(23, 58, day: 11))],
                                 spend: spend, generated: built)
        assertLine(withPlans, afterMidnight, "◔ Claude 5h 42% · week 61% · Codex 18%", .normal)
        // Before midnight the same record still says today.
        assertLine(withPlans, context(now: at(23, 59, day: 11)),
                   "◔ Claude 5h 42% · week 61% · Codex 18% · today $3.20", .normal)
        // The screen's Today card agrees: no amount once the Mac's day has ended; the rolling periods stay.
        XCTAssertNil(UsagePresentation.spendCard(withPlans, period: "today", afterMidnight))
        XCTAssertNotNil(UsagePresentation.spendCard(withPlans, period: "today", context(now: at(23, 59, day: 11))))
        XCTAssertNotNil(UsagePresentation.spendCard(withPlans, period: "7d", afterMidnight))
    }

    func testTodayFollowsTheMacsDayNotThePhones() {
        // A Los Angeles Mac (UTC-8) and a New York phone (UTC-5). The Mac's 11 Dec runs
        // 08:00 UTC 11 Dec to 08:00 UTC 12 Dec.
        var newYork = Calendar(identifier: .gregorian)
        newYork.timeZone = TimeZone(identifier: "America/New_York") ?? .current
        let today = UsageSnapshot.Period(period: "today", costUsd: 3.20, tokens: 1_200_000, calls: 214,
                                         watchtower: 1.10, ownAutomations: 0.40, chats: 1.20, workbenches: 0.50,
                                         start: at(8, 0, day: 11), end: at(8, 0))
        let s = snapshot([unavailable("claude", "not_fetched")],
                         spend: UsageSnapshot.Spend(ledgerSince: nil, periods: [today]), generated: at(4, 59))
        // 00:00 in New York is 21:00 in Los Angeles: the phone's day has turned, the Mac's has not.
        let nyMidnight = UsageContext(now: at(5, 0), calendar: newYork)
        XCTAssertEqual(UsagePresentation.inboxLine(s, nyMidnight)?.text, "◔ AI today $3.20")
        XCTAssertEqual(UsagePresentation.tileSubtitle(s, nyMidnight).text, "AI today $3.20")
        // From the Mac's midnight on, that total is yesterday's.
        let macMidnight = UsageContext(now: at(8, 0), calendar: newYork)
        XCTAssertNil(UsagePresentation.inboxLine(s, macMidnight))
        XCTAssertEqual(UsagePresentation.tileSubtitle(s, macMidnight).text, "No numbers yet")
    }

    func testStaleTileUsesTheLineNumber() {
        // A stale Codex whose will_hit window is not its highest: line and tile both say 33 %.
        let s = snapshot([claude(fetched: at(13, 58)),
                          codex(fetched: at(13, 40), week: 33, projection: "will_hit", hitAt: at(16, 0))])
        assertLine(s, nil, "◔ Claude 5h 42% · week 61% · Codex 33% as of 13:40 · today $3.20", .normal)
        XCTAssertEqual(tile(s).0, "Claude 61% · Codex 33% as of 13:40")
    }

    func testMostRestrictivePicksTheEarliestHit() {
        let codex = Plan(provider: "codex", title: "Codex", tool: "Codex", state: "ok", fetchedAt: at(13, 58), limits: [
            Limit(key: "a", label: "5 hours", windowMins: 300, percent: 20, resetsAt: at(17, 10),
                  projectionState: "will_hit", hitAt: at(16, 50)),
            Limit(key: "b", label: "5 hours · Spark", windowMins: 300, percent: 10, resetsAt: at(17, 10),
                  projectionState: "will_hit", hitAt: at(15, 0)),
            Limit(key: "c", label: "Weekly", windowMins: 10_080, percent: 30, resetsAt: at(11, 0, day: 17))
        ])
        let s = snapshot([claude(fetched: at(13, 58)), codex])
        assertLine(s, nil, "◔ Claude 5h 42% · week 61% · Codex 10% · today $3.20", .warning)
        XCTAssertEqual(tile(s).0, "Claude 61% · Codex 10%")
    }

    func testCountedSinceFollowsThePeriodStart() {
        // The window the Mac published decides, not the phone's clock: read on 15 Dec, a 7-day
        // period built on 12 Dec starts 5 Dec, so a ledger from 6 Dec is younger.
        let ledger = at(8, 0, day: 6)
        let later = context(now: at(14, 0, day: 15))
        let built12 = snapshot([], spend: UsageSnapshot.Spend(ledgerSince: ledger, periods: [period("7d")]))
        XCTAssertEqual(UsagePresentation.spendCard(built12, period: "7d", later)?.countedSince, "Counted since 6 Dec")
        let built14 = snapshot([], spend: UsageSnapshot.Spend(
            ledgerSince: ledger, periods: [period("7d", built: at(14, 0, day: 14))]
        ))
        XCTAssertNil(UsagePresentation.spendCard(built14, period: "7d", later)?.countedSince)
    }

    func testUnknownProviderReadsByItsDataNotItsName() {
        // No name check: a plan without primary limits takes the most restrictive one, whatever it is called.
        let acme = Plan(provider: "acme", title: "Acme", tool: "Acme CLI", state: "ok", fetchedAt: at(13, 58), limits: [
            Limit(key: "a_5h", label: "5 hours", windowMins: 300, percent: 18, resetsAt: at(17, 10)),
            Limit(key: "a_day", label: "Daily", windowMins: 1_440, percent: 9, resetsAt: at(0, 0, day: 13))
        ])
        assertLine(snapshot([claude(fetched: at(13, 58)), acme]), nil,
                   "◔ Claude 5h 42% · week 61% · Acme 18% · today $3.20", .normal)
        XCTAssertEqual(tile(snapshot([acme])).0, "Acme 18%")
        let missing = Plan(provider: "acme", title: "Acme", tool: "Acme CLI", state: "unavailable",
                           reason: "cli_missing", fetchedAt: nil)
        XCTAssertEqual(UsagePresentation.providerCard(missing, context()).statusLine, "Acme CLI isn't installed on the Mac.")
        // With a primary window the same "Acme" takes the primary form: its 30 % window, not the higher 70 %.
        let primaryAcme = Plan(provider: "acme", title: "Acme", tool: "Acme CLI", state: "ok", fetchedAt: at(13, 58),
                               limits: [
                                   Limit(key: "a_5h", label: "5 hours", windowMins: 300, percent: 30,
                                         resetsAt: at(17, 10), primary: true),
                                   Limit(key: "a_extra", label: "Extra", windowMins: 1_440, percent: 70,
                                         resetsAt: at(0, 0, day: 13))
                               ])
        assertLine(snapshot([primaryAcme]), nil, "◔ Acme 5h 30% · today $3.20", .normal)
        XCTAssertEqual(tile(snapshot([primaryAcme])).0, "Acme 30%")
    }

    func testPlanWithoutPrimaryWindowsShowsTheBucketNearestItsHit() {
        // Beside a fresh plan with primary windows, a plan with only non-primary ones shows the
        // bucket projected to hit first (10 %), not a "5h · week" form of the others.
        let scoped = Plan(provider: "acme", title: "Acme", tool: "Acme CLI", state: "ok", fetchedAt: at(13, 58),
                          limits: [
                              Limit(key: "a", label: "5 hours", windowMins: 300, percent: 20, resetsAt: at(17, 10),
                                    projectionState: "will_hit", hitAt: at(16, 50)),
                              Limit(key: "b", label: "5 hours · Opus", windowMins: 300, percent: 10, resetsAt: at(17, 10),
                                    projectionState: "will_hit", hitAt: at(15, 0)),
                              Limit(key: "c", label: "Weekly", windowMins: 10_080, percent: 30,
                                    resetsAt: at(11, 0, day: 17))
                          ])
        let s = snapshot([claude(fetched: at(13, 58)), scoped])
        XCTAssertEqual(line(s)?.0, "◔ Claude 5h 42% · week 61% · Acme 10% · today $3.20")
        XCTAssertEqual(tile(s).0, "Claude 61% · Acme 10%")
    }

    func testElapsedResetIsLeftOutOfTheLine() {
        // A 100 % window whose reset passed is last-known data: not reached, not red, its
        // number out of the line and the tile, today's spend is back, its row is dimmed
        // without a reset time.
        let s = snapshot([claude(fetched: at(13, 58), session: 100, reset: at(13, 30)), codex(fetched: at(13, 58))])
        assertLine(s, nil, "◔ Claude week 61% · Codex 18% · today $3.20", .normal)
        XCTAssertEqual(tile(s).0, "Claude 61% · Codex 18%")
        XCTAssertEqual(tile(s).1, .normal)
        let card = UsagePresentation.providerCard(s.plans[0], context())
        XCTAssertEqual(card.tone, .normal)
        XCTAssertEqual(card.rows.map(\.dimmed), [true, false, true])
        XCTAssertEqual(card.rows[0].tone, .normal)
        XCTAssertNil(card.rows[0].resetText)
        XCTAssertEqual(UsagePresentation.limitTone(session(100, reset: at(14, 0)), now: at(14, 0)), .normal)
        XCTAssertEqual(UsagePresentation.limitTone(session(100, reset: at(14, 1)), now: at(14, 0)), .critical)
    }

    func testElapsedResetLosesToALiveWindow() {
        // Codex: a lapsed 5-hour window at 100 % and a live week at 85 %: the number is 85.
        let plan = Plan(provider: "codex", title: "Codex", tool: "Codex", state: "ok", fetchedAt: at(13, 58), limits: [
            Limit(key: "codex_5h", label: "5 hours", windowMins: 300, percent: 100, resetsAt: at(13, 0)),
            Limit(key: "codex_week", label: "Weekly", windowMins: 10_080, percent: 85, resetsAt: at(11, 0, day: 17))
        ])
        let withClaude = snapshot([claude(fetched: at(13, 58)), plan])
        assertLine(withClaude, nil, "◔ Claude 5h 42% · week 61% · Codex 85% · today $3.20", .warning)
        XCTAssertEqual(tile(withClaude).0, "Claude 61% · Codex 85%")
        assertLine(snapshot([plan]), nil, "◔ Codex week 85% · today $3.20", .warning)
        XCTAssertEqual(tile(snapshot([plan])).0, "Codex 85%")
    }

    func testAllWindowsLapsedKeepTheLastKnownNumbers() {
        // Every window's reset passed: the last-known numbers stay, untoned.
        let plan = Plan(provider: "claude", title: "Claude", tool: "Claude Code", state: "ok", fetchedAt: at(13, 58), limits: [
            session(100, reset: at(13, 30)),
            Limit(key: "weekly_all", label: "Weekly", windowMins: 10_080, percent: 61, resetsAt: at(13, 0),
                  primary: true)
        ])
        let s = snapshot([plan])
        assertLine(s, nil, "◔ Claude 5h 100% · week 61% · today $3.20", .normal)
        XCTAssertEqual(tile(s).0, "Claude 100%")
        XCTAssertEqual(tile(s).1, .normal)
    }

    func testElapsedResetDoesNotHideAnotherReachedLimit() {
        let plan = Plan(provider: "codex", title: "Codex", tool: "Codex", state: "ok", fetchedAt: at(13, 58), limits: [
            Limit(key: "codex_5h", label: "5 hours", windowMins: 300, percent: 100, resetsAt: at(13, 0)),
            Limit(key: "codex_week", label: "Weekly", windowMins: 10_080, percent: 100, resetsAt: at(11, 0, day: 17))
        ])
        assertLine(snapshot([plan]), nil, "◔ Codex week 100% · resets Thu 11:00", .critical)
    }

    func testReachedSecondaryLimitNamesItselfAndDrivesTheTile() {
        let plan = Plan(provider: "claude", title: "Claude", tool: "Claude Code", state: "ok", fetchedAt: at(13, 58), limits: [
            session(42, reset: at(16, 30)),
            Limit(key: "weekly_all", label: "Weekly", windowMins: 10_080, percent: 61, resetsAt: at(9, 0, day: 14),
                  primary: true),
            Limit(key: "weekly_scoped:opus", label: "Weekly · Opus", windowMins: 10_080, percent: 100,
                  resetsAt: at(9, 0, day: 14))
        ])
        let s = snapshot([plan, codex(fetched: at(13, 58))])
        assertLine(s, nil, "◔ Claude Weekly · Opus 100% · resets Mon 09:00 · Codex 18%", .critical)
        let tile = tile(s)
        XCTAssertEqual(tile.0, "Claude 100% · Codex 18%")
        XCTAssertEqual(tile.1, .critical)
    }
}
