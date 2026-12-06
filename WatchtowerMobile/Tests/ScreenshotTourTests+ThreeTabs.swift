import SwiftUI
import XCTest
@testable import WatchtowerMobile

extension ScreenshotTourTests {
    /// T1–T6 (three-tabs spec §§3–5): the Apps tab, the Inbox with Now merged in, and the header row on every tab root. Last of
    /// the app shots, since it wakes the Mac, puts it to sleep again and republishes the demo's calendar (around a fixed
    /// 10:00 for T1–T2, then back around the wall clock).
    func captureThreeTabs(host: ScreenshotHost, demo: DemoHub) async throws -> [ScreenshotHost.IndexRow] {
        let env = host.env
        try await wakeDemoMac(demo, env: env)
        let inbox = "Features/Inbox/InboxTabView.swift"
        let apps = "Features/Apps/AppsView.swift"
        // T1 and T2 read a fixed daytime clock (today 10:00) with the calendar seeded around it, so neither frame
        // depends on the wall clock: no meeting falls into tomorrow near midnight, and Record shows only in T2.
        let calendarNow = try XCTUnwrap(Calendar.current.date(bySettingHour: 10, minute: 0, second: 0, of: Date()))
        // The demo roadmap review starts in 25 min: the card shows it, with no Record yet.
        try await reseedCalendar(demo, env: env, around: calendarNow)
        try await host.capture("T1-apps-root", Self.app(.apps, calendarNow: calendarNow)(env))
        // Seeded 20 min back: the roadmap review starts in 5 min, inside Record's window.
        try await reseedCalendar(demo, env: env, around: calendarNow.addingTimeInterval(-20 * 60))
        try await host.capture("T2-apps-meeting-record", Self.app(.apps, calendarNow: calendarNow)(env))
        // Back to the demo's own calendar, around the wall clock, for the Inbox's meeting row.
        try await reseedCalendar(demo, env: env, around: Date())
        try await host.capture("T3-inbox-root-now-merged", Self.app(.inbox)(env))
        try await host.capture("T6-chats-header-row", Self.app(.chats)(env))
        // An older hub publishes no Inbox: its state message sits under the merged Now sections, so the end frame shows it.
        env.activate(DemoSeed.secondary.hubID)
        try await host.capture("T5-inbox-off-older-hub", Self.app(.inbox)(env), endName: "T5e-inbox-off-older-hub")
        env.activate(DemoSeed.primary.hubID)
        try await putDemoMacToSleep(demo, env: env)
        try await host.capture("T4-inbox-mac-asleep", Self.app(.inbox)(env), endName: "T4e-inbox-mac-asleep")
        try await wakeDemoMac(demo, env: env)
        func row(_ number: String, _ view: String, _ source: String, _ reached: String) -> ScreenshotHost.IndexRow {
            ScreenshotHost.IndexRow(number: number, view: view, source: source, reached: reached)
        }
        return [
            row("T1", "AppsView", apps, "full app, Apps tab: next-meeting card (no Record yet) and tiles"),
            row("T2", "AppsView", apps, "full app, Apps tab, calendar 20 min closer: card with Record"),
            row("T3", "InboxTabView", inbox, "full app, Inbox tab: Now's sections merged above the folders"),
            row("T4", "InboxTabView", inbox, "full app, Mac asleep: freshness line in the header, as-of line"),
            row("T4e", "InboxTabView", inbox, "full app, Mac asleep, scrolled to the end: the as-of line above the folders"),
            row("T5", "InboxTabView", inbox, "full app, older hub without the Inbox"),
            row("T5e", "InboxTabView", inbox, "full app, older hub without the Inbox, scrolled to the end"),
            row("T6", "ChatsTabView", "Features/Chats/ChatListView.swift", "full app, Chats tab header row")
        ]
    }

    /// The demo hub publishes its calendar again, seeded around `now`, and the phone pulls it: the roadmap review
    /// then starts 25 min after `now`.
    private func reseedCalendar(_ demo: DemoHub, env: AppEnvironment, around now: Date) async throws {
        let sealing = DemoSeed.hubTransport(inner: demo.transport, seq: DemoSeed.hubSeq(defaults: demo.defaults, now: Date()))
        try await sealing.save(try DemoSeed.calendarRecords(now: now))
        _ = await env.refresh(.pull)
        let start = now.addingTimeInterval(1_500)
        try await poll({
            env.calendarReplica.snapshot.events.contains {
                $0.id == "demo-evt-roadmap" && abs($0.startDate.timeIntervalSince(start)) < 1
            }
        }, "the calendar seeded around \(now)")
    }
}
