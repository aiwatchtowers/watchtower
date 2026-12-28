import XCTest
@testable import WatchtowerCore

final class PlanUsagePresentationTests: XCTestCase {
    let now = Date(timeIntervalSince1970: 1_792_058_400) // 2026-10-15T10:00:00Z

    func limit(
        _ key: String, _ pct: Double, state: String = "safe", hitAt: Date? = nil, resetsIn: TimeInterval? = 3 * 3600
    ) -> PlanUsageLimit {
        PlanUsageLimit(key: key, label: key == "session" ? "5-hour" : "Weekly", group: key == "session" ? "session" : "weekly",
                       percent: pct, resetsAt: resetsIn.map { now.addingTimeInterval($0) }, severity: "normal",
                       projection: PlanUsageProjection(state: state, hitAt: hitAt, ratePerHour: 0))
    }

    func status(_ limits: [PlanUsageLimit], state: String = "ok", fetchedAgo: TimeInterval = 60) -> PlanUsageStatus {
        PlanUsageStatus(
            state: state, reason: "", plan: "max", fetchedAt: now.addingTimeInterval(-fetchedAgo),
            lastError: "", limits: limits, breakdown: [], provider: .claude
        )
    }

    func testMenuBarText() {
        let s = status([limit("session", 4.4), limit("weekly_all", 59), limit("weekly_scoped:fable", 4)])
        XCTAssertEqual(PlanUsagePresentation.menuBarText(s), "5h 4% · 7d 59%")
        XCTAssertNil(PlanUsagePresentation.menuBarText(nil))
        XCTAssertNil(PlanUsagePresentation.menuBarText(status([], state: "unavailable")))
        XCTAssertNil(PlanUsagePresentation.menuBarText(status([limit("session", 4)], state: "disabled")))
    }

    func testTone() {
        XCTAssertEqual(PlanUsagePresentation.tone(limit("session", 69)), .normal)
        XCTAssertEqual(PlanUsagePresentation.tone(limit("session", 70)), .warning)
        XCTAssertEqual(PlanUsagePresentation.tone(limit("session", 10, state: "will_hit", hitAt: now)), .warning)
        XCTAssertEqual(PlanUsagePresentation.tone(limit("session", 90)), .critical)
        XCTAssertEqual(PlanUsagePresentation.tone(limit("session", 100, state: "hit")), .critical)
    }

    func testStaleWhenFetchedLongAgo() {
        XCTAssertFalse(PlanUsagePresentation.isStale(status([limit("session", 4)], fetchedAgo: 60), now: now))
        XCTAssertTrue(PlanUsagePresentation.isStale(status([limit("session", 4)], fetchedAgo: 16 * 60), now: now))
        XCTAssertTrue(PlanUsagePresentation.isStale(status([limit("session", 4)], state: "error"), now: now))
        XCTAssertFalse(PlanUsagePresentation.menuBarWarning(status([limit("session", 95)], fetchedAgo: 3600), now: now), "stale never warns")
        XCTAssertTrue(PlanUsagePresentation.menuBarWarning(status([limit("session", 95)]), now: now))
    }

    func testProjectionText() {
        let hit = now.addingTimeInterval(90 * 60)
        XCTAssertTrue(PlanUsagePresentation.projectionText(limit("session", 70, state: "will_hit", hitAt: hit), now: now)
            .hasPrefix("At this pace you hit it at "))
        XCTAssertEqual(PlanUsagePresentation.projectionText(limit("session", 10), now: now), "You won't hit it before the reset")
        XCTAssertEqual(PlanUsagePresentation.projectionText(limit("session", 10, state: "collecting"), now: now), "Collecting data…")
        XCTAssertEqual(PlanUsagePresentation.projectionText(limit("session", 100, state: "hit"), now: now), "Limit reached")
        XCTAssertEqual(PlanUsagePresentation.projectionText(limit("session", 0, state: "idle", resetsIn: nil), now: now), "Window not started")
    }

    func testResetText() {
        XCTAssertEqual(PlanUsagePresentation.resetText(limit("session", 4, resetsIn: 3 * 3600 + 12 * 60), now: now).prefix(19), "Resets in 3 h 12 m ")
        XCTAssertEqual(PlanUsagePresentation.resetText(limit("session", 0, resetsIn: nil), now: now), "Not started")
    }

    func testDatesParseNineDigitFraction() {
        let a = PlanUsageDates.parse("2026-10-15T10:00:00.123456789Z")
        XCTAssertEqual(a, now)
        XCTAssertEqual(PlanUsageDates.parse("2026-10-15T10:00:00Z"), now)
        XCTAssertNil(PlanUsageDates.parse(""))
        XCTAssertNil(PlanUsageDates.parse(nil))
        XCTAssertNil(PlanUsageDates.parse("garbage"))
    }

    func testBanner() {
        XCTAssertNil(PlanUsagePresentation.banner(status([limit("session", 4)]), now: now))
        XCTAssertEqual(PlanUsagePresentation.banner(status([], state: "unavailable"), now: now),
                       "Sign in to Claude Code to see your plan limits.")
        XCTAssertEqual(PlanUsagePresentation.banner(status([], state: "disabled"), now: now),
                       "Claude plan limits are turned off in Features.")
        let err = PlanUsageStatus(state: "error", reason: "", plan: "max", fetchedAt: nil,
                                  lastError: "HTTP 500", limits: [], breakdown: [], provider: .claude)
        XCTAssertEqual(PlanUsagePresentation.banner(err, now: now), "Couldn't update: HTTP 500.")
        XCTAssertTrue(PlanUsagePresentation.banner(status([], state: "error"), now: now)?
            .contains("Showing numbers from") == true)
    }

    func testWindowStart() {
        let reset = now.addingTimeInterval(3600)
        XCTAssertEqual(PlanUsagePresentation.windowStart(key: "session", resetsAt: reset), reset.addingTimeInterval(-5 * 3600))
        XCTAssertEqual(PlanUsagePresentation.windowStart(key: "weekly_all", resetsAt: reset), reset.addingTimeInterval(-7 * 86400))
        XCTAssertNil(PlanUsagePresentation.windowStart(key: "weekly_scoped:x", resetsAt: reset))
    }

    func testPercentText() {
        XCTAssertEqual(PlanUsagePresentation.percentText(42.4), "42 %")
    }

    func testBannerTrimsTrailingDot() {
        let err = PlanUsageStatus(state: "error", reason: "", plan: "max", fetchedAt: nil,
                                  lastError: "HTTP 500.", limits: [], breakdown: [], provider: .claude)
        XCTAssertEqual(PlanUsagePresentation.banner(err, now: now), "Couldn't update: HTTP 500.")
    }

    // MARK: Buckets of a module's own reader (agy)

    private func agyLimit(_ window: String, _ percent: Double, state: String = "collecting", minutes: Int? = nil) -> PlanUsageLimit {
        PlanUsageLimit(key: "agy:\(window)", label: window == "5h" ? "5 hours" : "Weekly", group: window == "5h" ? "session" : "weekly",
                       percent: percent, resetsAt: now.addingTimeInterval(3 * 3600), severity: nil,
                       projection: PlanUsageProjection(state: state, hitAt: nil, ratePerHour: 0),
                       windowDurationMinutes: minutes ?? (window == "5h" ? 300 : 10080))
    }

    private func reading(
        _ provider: PlanUsageProvider, _ limits: [PlanUsageLimit], state: String = "ok", reason: String = "", fetchedAgo: TimeInterval? = 60
    ) -> PlanUsageStatus {
        PlanUsageStatus(state: state, reason: reason, plan: "", fetchedAt: fetchedAgo.map { now.addingTimeInterval(-$0) },
                        lastError: "", limits: limits, breakdown: [], provider: provider)
    }

    private func screen(_ statuses: [PlanUsageStatus], errors: [PlanUsageProvider: PlansOperationError] = [:]) -> PlansScreenPresentation {
        PlansScreenPresentation(statuses: Dictionary(uniqueKeysWithValues: statuses.map { ($0.provider, $0) }), errors: errors, now: now)
    }

    /// Claude's, Codex's and then the module's card, in the registry's order;
    /// each row is a bucket the reader gave.
    func testAgyBucketsInCard() throws {
        let model = screen([reading(.agy, [agyLimit("5h", 65), agyLimit("weekly", 40)])])
        XCTAssertEqual(model.providers.map(\.id), [.claude, .codex, .agy])
        let card = model.providers[2]
        XCTAssertEqual(card.presentation.title, "Antigravity")
        XCTAssertEqual(card.presentation.limits.map(\.title), ["5 hours", "Weekly"])
        XCTAssertEqual(card.session?.percent, "65 %")
        XCTAssertEqual(card.primary?.percent, "40 %")
        let popup = PlansPopupPresentation(screen: model).providers[2]
        XCTAssertEqual(popup.groups.map(\.title), ["5 hours", "Weekly"])
        XCTAssertEqual(popup.groups.flatMap(\.quotas).map(\.duration), ["5h", "7d"])
        XCTAssertEqual(popup.groups.flatMap(\.quotas).filter(\.isSelected).map(\.id), ["agy:5h"])
        let tray = try PlansPresentation.tray(reading(.agy, [agyLimit("5h", 65), agyLimit("weekly", 40)]), now: now)
        XCTAssertEqual(tray.count, 2)
        XCTAssertTrue(tray[0].hasPrefix("Antigravity · 5 hours: 65 %"), tray[0])
        XCTAssertTrue(tray[1].hasPrefix("Antigravity · Weekly: 40 %"), tray[1])
    }

    /// An account may have the weekly window alone: no surface has a 5-hour
    /// row for it.
    func testAgyWeeklyWindowAlone() throws {
        let status = reading(.agy, [agyLimit("weekly", 43)])
        let model = screen([status])
        let card = model.providers[2]
        XCTAssertEqual(card.presentation.limits.map(\.key), ["agy:weekly"])
        XCTAssertNil(card.session)
        XCTAssertEqual(card.primary?.percent, "43 %")
        XCTAssertTrue(card.otherLimits.isEmpty)
        let popup = PlansPopupPresentation(screen: model).providers[2]
        XCTAssertEqual(popup.groups.flatMap(\.quotas).map(\.duration), ["7d"])
        XCTAssertEqual(try PlansPresentation.tray(status, now: now).count, 1)
        XCTAssertEqual(try PlansPresentation.menuBar([.agy: status], show: true, now: now), "Antigravity 7d 43%")
    }

    /// The menu bar shows the window with the highest use, after Claude's and
    /// Codex's; a used-up one leads with the mark.
    func testAgyMenuBarLine() throws {
        let claude = status([limit("session", 4), limit("weekly_all", 59)])
        func line(_ limits: [PlanUsageLimit]) throws -> String? {
            try PlansPresentation.menuBar([.claude: claude, .agy: reading(.agy, limits)], show: true, now: now)
        }
        XCTAssertEqual(try line([agyLimit("5h", 65), agyLimit("weekly", 40)]), "Claude 5h 4% · 7d 59% · Antigravity 5h 65%")
        XCTAssertEqual(try line([agyLimit("5h", 65), agyLimit("weekly", 80)]), "Claude 5h 4% · 7d 59% · Antigravity 7d 80%")
        XCTAssertEqual(try line([agyLimit("weekly", 100, state: "hit")]), "⚠︎ Claude 5h 4% · 7d 59% · Antigravity 7d 100%")
    }

    /// A failed refresh keeps the last numbers in the card with the usual
    /// line; the menu bar drops them, as they may be long out of date.
    func testAgyStaleSampleKept() throws {
        for (code, text) in [("timeout", "The refresh timed out. Try again."),
                             ("failed", "Couldn't update Antigravity limits. Retry to update."),
                             ("format", "Couldn't update Antigravity limits. Retry to update.")] {
            let status = reading(.agy, [agyLimit("weekly", 43)], state: "error", reason: code, fetchedAgo: 120)
            let model = screen([status])
            let card = model.providers[2]
            XCTAssertEqual(card.presentation.summary, text)
            XCTAssertEqual(card.presentation.limits.map(\.percent), ["43 %"], code)
            XCTAssertEqual(card.presentation.limits.first?.tone, .muted)
            XCTAssertTrue(card.hasError)
            XCTAssertNil(try PlansPresentation.menuBar([.agy: status], show: true, now: now), code)
            let popup = PlansPopupPresentation(screen: model).providers[2]
            XCTAssertFalse(popup.groups.flatMap(\.quotas).contains(where: \.isSelected), "not in the menu bar")
            XCTAssertTrue(PlansOperationError.codes.contains(code))
        }
    }

    /// Without a reading ever, whatever stops it, the card says what is wrong;
    /// the screen does not warn an owner of Claude and Codex alone.
    func testNeverReadOptionalProviderRaisesNoWarning() {
        let claude = reading(.claude, [limit("session", 4), limit("weekly_all", 20)])
        let codex = reading(.codex, [agyLimit("weekly", 10)])
        let plain = screen([claude, codex])
        let install = "Install Antigravity CLI, then retry."
        let retry = "Couldn't update Antigravity limits. Retry to update."
        for (state, code, text) in [("unavailable", "cli_missing", install), ("error", "failed", retry), ("error", "format", retry)] {
            for model in [
                screen([claude, codex, reading(.agy, [], state: state, reason: code, fetchedAgo: nil)]),
                screen([claude, codex], errors: [.agy: PlansOperationError(code: code)])
            ] {
                XCTAssertFalse(model.warning, code)
                XCTAssertEqual(model.statusTitle, plain.statusTitle, code)
                XCTAssertEqual(model.statusDetail, plain.statusDetail, code)
                XCTAssertEqual(model.providers[2].presentation.summary, text)
                XCTAssertTrue(model.providers[2].showsSummary, code)
                let popup = PlansPopupPresentation(screen: model)
                XCTAssertEqual(popup.freshness, "Updated 1 min. ago", code)
                XCTAssertEqual(popup.providers[2].message, text)
                XCTAssertEqual(popup.providers[2].messageTone, .muted, code)
            }
        }
        // Switched off and on again before the first reading: a disabled row without a reason.
        let reenabled = screen([claude, codex, reading(.agy, [], state: "disabled", fetchedAgo: nil)])
        XCTAssertFalse(reenabled.warning)
        XCTAssertEqual(reenabled.statusTitle, plain.statusTitle)
        XCTAssertEqual(PlansPopupPresentation(screen: reenabled).freshness, "Updated 1 min. ago")
        XCTAssertFalse(plain.warning)
        XCTAssertEqual(PlansPopupPresentation(screen: plain).freshness, "Updated 1 min. ago")
        // Once read, or for a provider that is not optional, it is a warning.
        XCTAssertTrue(screen([claude, codex, reading(.agy, [], state: "unavailable", reason: "cli_missing")]).warning)
        XCTAssertTrue(screen([claude, reading(.codex, [], state: "unavailable", reason: "cli_missing", fetchedAgo: nil)]).warning)
        XCTAssertTrue(screen([claude, codex, reading(.agy, [], state: "error", reason: "failed")]).warning)
        // A saved row that cannot be read is a fault of this Mac, not a missing plan.
        XCTAssertTrue(screen([claude, codex], errors: [.agy: PlansOperationError(code: "storage")]).warning)
        let broken = PlanUsageLimit(key: "agy:weekly", label: "Weekly", group: "weekly", percent: .nan, resetsAt: nil, severity: nil,
                                    projection: PlanUsageProjection(state: "idle", hitAt: nil, ratePerHour: 0))
        XCTAssertTrue(screen([claude, codex, reading(.agy, [broken], fetchedAgo: nil)]).warning)
    }

    /// The popup's one line is the time of the providers that were read; with none read it says so.
    func testPopupFreshnessLeavesOutTheNeverReadOptionalProvider() {
        let claude = reading(.claude, [limit("session", 4)])
        let same = screen([claude, reading(.codex, [agyLimit("weekly", 10)])])
        XCTAssertEqual(PlansPopupPresentation(screen: same).freshness, "Updated 1 min. ago")
        let apart = screen([claude, reading(.codex, [agyLimit("weekly", 10)], fetchedAgo: 300)])
        XCTAssertEqual(PlansPopupPresentation(screen: apart).freshness, "Updated independently")
        XCTAssertEqual(PlansPopupPresentation(screen: screen([])).freshness, "Not updated yet")
        let read = screen([claude, reading(.codex, [agyLimit("weekly", 10)]), reading(.agy, [agyLimit("weekly", 43)], fetchedAgo: 300)])
        XCTAssertEqual(PlansPopupPresentation(screen: read).freshness, "Updated independently")
    }

    /// The screen names the provider that has not been read, not the first
    /// other one.
    func testSoleProviderNamesTheUnreadOne() {
        let claude = reading(.claude, [limit("session", 4), limit("weekly_all", 20)])
        let model = screen([claude])
        XCTAssertEqual(model.statusTitle, "Showing Claude only")
        XCTAssertEqual(model.statusDetail, "Codex limits aren't available yet. Refresh Codex to add them.")
        // An optional provider that fails before its first reading changes neither line.
        let signedOut = screen([claude, reading(.agy, [], state: "error", reason: "failed", fetchedAgo: nil)])
        XCTAssertEqual(signedOut.statusTitle, model.statusTitle)
        XCTAssertEqual(signedOut.statusDetail, model.statusDetail)
        let only = screen([reading(.agy, [agyLimit("weekly", 43)])])
        XCTAssertEqual(only.statusTitle, "Showing Antigravity only")
        XCTAssertEqual(only.statusDetail, "Claude limits aren't available yet. Refresh Claude to add them.")
        // A provider that failed is not one still to be read.
        let failed = screen([claude, reading(.codex, [], state: "unavailable", reason: "no_credentials", fetchedAgo: nil)])
        XCTAssertEqual(failed.statusTitle, "Some providers need attention")
    }

    /// Never read yet, as right after an update: the other two plans read as they did before.
    func testUnreadOptionalProviderChangesNoHeadline() {
        let model = screen([reading(.claude, [limit("session", 4), limit("weekly_all", 20)]), reading(.codex, [agyLimit("weekly", 10)])])
        XCTAssertFalse(model.warning)
        XCTAssertNotEqual(model.statusTitle, "Some providers need attention")
        XCTAssertFalse(model.statusTitle.hasPrefix("Showing"))
        XCTAssertNotEqual(PlansPopupPresentation(screen: model).freshness, PlansPopupCopy.attention)
    }
}
