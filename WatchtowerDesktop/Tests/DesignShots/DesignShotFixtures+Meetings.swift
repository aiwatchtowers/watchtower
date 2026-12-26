import DesignKit
import Foundation
import SwiftUI
import WatchtowerCore
import WatchtowerTestSupport
import XCTest
@testable import WatchtowerDesktop

/// The Meetings tab (spec 2026-12-25-meetings-tab-design, mockup
/// meetings-tab): the schedule, and the search in recordings in each of its
/// states. The real views over a sample database.
@MainActor
enum MeetingsShotFixtures {
    private struct Failure: Error {}

    private static let size = NSSize(width: 960, height: 640)
    private static var paths: [String] = []
    private static var models: [CalendarViewModel] = []
    private static var flows: [GoogleConnectFlow] = []
    private static var stubs: [GatedLoginStub] = []

    static func cleanUp() {
        flows.forEach { $0.cancel() }
        flows = []
        stubs.forEach { $0.reap() }
        stubs = []
        models.forEach { $0.stopObserving() }
        models = []
        paths.forEach { TestDatabase.cleanup(path: $0) }
        paths = []
    }

    static var shots: [DesignShot] {
        [
            shot("meetings-schedule") { _ in },
            shot("meetings-search-open") { search in
                search.open()
                search.openRecordingID = 1
            },
            shot("meetings-search-typed") { search in
                search.open()
                search.text = "launch"
                await showPlaces(search)
            },
            shot("meetings-search-filter", isFilterShown: true) { search in
                search.open()
                search.filters.when = .days30
                await search.loadPeople()
                search.filters.person = longEmail
            },
            shot("meetings-search-nothing") { search in
                search.open()
                search.text = "what we decided about pricing"
            },
            shot("meetings-search-nothing-private") { search in
                search.open()
                search.text = "what we decided about pricing"
                search.filters.only = [.isPrivate]
            },
            stateShot("meetings-search-loading") { readers in
                readers.list = { try await Task.sleep(for: .seconds(3600)); return [] }
            },
            stateShot("meetings-search-failed", settles: true) { readers in
                readers.list = { throw Failure() }
            },
            stateShot("meetings-search-people-failed", settles: true, isFilterShown: true) { readers in
                readers.people = { throw Failure() }
            },
            noCalendarShot("meetings-none-recordings"),
            noCalendarShot("meetings-none-empty", recordings: false),
            noCalendarShot("meetings-none-signing-in") { _, flow, stub in
                flow.connect()
                guard let run = flow.connectTask else { throw Failure() }
                _ = try await stub.nextRun(or: run)
            },
            noCalendarShot("meetings-recordings-failed", hidden: "meeting_transcripts"),
            noCalendarShot("meetings-checking", readsAccounts: false),
            noCalendarShot("meetings-check-failed", hidden: "calendar_accounts")
        ]
    }

    // MARK: Shots

    /// The whole tab without a calendar. A read of the `hidden` table fails;
    /// without `readsAccounts` nothing is known of the calendars yet.
    private static func noCalendarShot(
        _ name: String,
        recordings: Bool = true,
        readsAccounts: Bool = true,
        hidden: String? = nil,
        edit: @escaping @MainActor (AppState, GoogleConnectFlow, GatedLoginStub) async throws -> Void = { _, _, _ in }
    ) -> DesignShot {
        DesignShot(name: name, prepare: {
            let appState = try await app(calendar: false, recordings: recordings, readsAccounts: readsAccounts, hidden: hidden)
            guard let pool = appState.databaseManager?.dbPool else { throw Failure() }
            let stub = try GatedLoginStub()
            stubs.append(stub)
            let flow = GoogleConnectFlow(cliPath: { stub.path }, restartDaemon: {}, loginEnvironment: { [:] })
            flows.append(flow)
            flow.configure(dbPool: pool)
            await flow.calendar.checkStatusAsync()
            await appState.recordingSearch?.refresh()
            try await edit(appState, flow, stub)
            return AnyView(
                CalendarEventsView(google: flow)
                    .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
                    .detailBackground()
                    .environment(appState))
        }, size: size)
    }

    /// The whole tab with a connected calendar, after `edit` of its search.
    private static func shot(
        _ name: String, isFilterShown: Bool = false, edit: @escaping @MainActor (RecordingSearchModel) async -> Void
    ) -> DesignShot {
        DesignShot(name: name, prepare: {
            let appState = try await app()
            guard let search = appState.recordingSearch else { throw Failure() }
            await edit(search)
            await search.settle()
            return screen(appState, search: search, isFilterShown: isFilterShown)
        }, size: size)
    }

    /// The search alone, with one of its reads replaced.
    private static func stateShot(
        _ name: String,
        settles: Bool = false,
        isFilterShown: Bool = false,
        change: @escaping @MainActor (inout RecordingSearchReaders) -> Void
    ) -> DesignShot {
        DesignShot(name: name, prepare: {
            let appState = try await app()
            guard let pool = appState.databaseManager?.dbPool else { throw Failure() }
            var readers = RecordingSearchReaders.live(pool)
            change(&readers)
            let search = RecordingSearchModel(readers: readers)
            search.open()
            if settles { await search.settle() }
            if isFilterShown { await search.loadPeople() }
            return AnyView(
                overlay(RecordingSearchView(model: search, onOpenEvent: nil), search: search, isFilterShown: isFilterShown)
                    .environment(appState))
        }, size: size)
    }

    private static func screen(_ appState: AppState, search: RecordingSearchModel, isFilterShown: Bool) -> AnyView {
        AnyView(overlay(CalendarEventsView(), search: search, isFilterShown: isFilterShown).environment(appState))
    }

    /// A popover opens in a window of its own, which a shot does not see: the
    /// Filter window is drawn at its place over the screen.
    private static func overlay(_ view: some View, search: RecordingSearchModel, isFilterShown: Bool) -> some View {
        view
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            .detailBackground()
            .overlay(alignment: .topLeading) {
                if isFilterShown {
                    RecordingFilterPopover(model: search)
                        .popoverSurface()
                        // The app's popover window has the system's own surface.
                        .background(Surface.window, in: RoundedRectangle(cornerRadius: Radius.container))
                        .overlay {
                            RoundedRectangle(cornerRadius: Radius.container)
                                .strokeBorder(.quaternary, lineWidth: Stroke.hairline)
                        }
                        .padding(.leading, Spacing.large)
                        .padding(.top, 108)
                }
            }
    }

    /// The rows are not on screen yet; read their places before the shot.
    private static func showPlaces(_ search: RecordingSearchModel) async {
        await search.settle()
        for id in search.sections.flatMap({ $0.rows.map(\.id) }) { await search.rowAppeared(id) }
    }

    // MARK: Sample data

    /// Longer than the Filter window is wide.
    private static let longEmail = "anna.smith.launch.planning.and.design.team@example.com"
    private static let longName = "Christopher Alexander Montgomery Smith, launch planning"

    /// What a recap needs to be shown; a row's badge asks only that there is one.
    private static func recap(_ summary: String, decisions: [String] = [], actions: [String] = []) throws -> String {
        let content: [String: Any] = [
            "summary": summary, "key_decisions": decisions, "action_items": actions, "open_questions": [String]()
        ]
        return try XCTUnwrap(String(bytes: JSONSerialization.data(withJSONObject: content), encoding: .utf8))
    }

    private static func app(
        calendar: Bool = true, recordings: Bool = true, readsAccounts: Bool = true, hidden: String? = nil
    ) async throws -> AppState {
        let (manager, path) = try TestDatabase.createDatabaseManager()
        paths.append(path)
        let speakers = segments([
            ("Anna Smith", "We agree on the plan."), ("Bob Lee", "Good."), (longEmail, "Yes."), (longName, "Fine.")
        ])
        let launchRecap = try recap(
            "The team agreed to launch on Tuesday and to keep the old page for one more week.",
            decisions: ["Launch moves to Tuesday.", "The old page stays for one week."],
            actions: ["Update the release notes."])
        let hiringRecap = try recap("Hiring goes on.")
        let designRecap = try recap("Three parts.")
        try await manager.dbPool.write { db in
            if calendar { try TestDatabase.insertCalendarAccount(db) }
            for (id, title, hour) in [
                ("evt-weekly", "Weekly sync", 10), ("evt-planning", "Planning", 15), ("evt-one", "One-on-one", 16)
            ] {
                try TestDatabase.insertCalendarEvent(
                    db, id: id, title: title, startTime: time(day: 0, hour: hour), endTime: time(day: 0, hour: hour, minute: 30))
            }
            try TestDatabase.insertMeetingTranscript(
                db, id: 1, title: "Acme launch review", audioPath: "recordings/acme-launch.m4a", durationSec: 2530,
                transcriptText: "We agree on the plan.", summaryJSON: launchRecap,
                notesMD: "Check the banner on small screens", segmentsJSON: speakers, createdAt: time(day: 0, hour: 9))
            try TestDatabase.insertMeetingTranscript(
                db, id: 2, title: "Voice note about pricing", durationSec: 185,
                transcriptText: "Ask for the new price list.", createdAt: time(day: -1, hour: 18), isPrivate: true)
            try TestDatabase.insertMeetingTranscript(
                db, id: 3, eventID: "evt-weekly", title: "Hiring debrief", durationSec: 1724,
                transcriptText: "The page is late, so the launch moves to Tuesday, and the old page stays until then.",
                summaryJSON: hiringRecap, segmentsJSON: speakers, createdAt: time(day: -1, hour: 11))
            try TestDatabase.insertMeetingTranscript(
                db, id: 4, title: "Design walkthrough", durationSec: 3302,
                transcriptText: "The new page has three parts.", summaryJSON: designRecap,
                notesMD: "Check the launch banner on small screens", createdAt: time(day: -5, hour: 14))
            if !recordings { try db.execute(sql: "DELETE FROM meeting_transcripts") }
            if let hidden { try db.execute(sql: "ALTER TABLE \(hidden) RENAME TO hidden_for_the_shot") }
        }
        let appState = AppState.isolated()
        appState.databaseManager = manager
        appState.initCalendar(dbPool: manager.dbPool)
        if let model = appState.calendarViewModel { models.append(model) }
        guard readsAccounts else { return appState }
        appState.initCalendarAccounts(dbPool: manager.dbPool)
        await appState.calendarAccountsViewModel?.refreshAsync()
        return appState
    }

    private static func segments(_ lines: [(speaker: String, text: String)]) -> String? {
        TranscriptSegments.encode(lines.enumerated().map { index, line in
            TranscriptUtterance(
                idx: index, startSec: Double(index), endSec: Double(index + 1), speaker: line.speaker, text: line.text)
        })
    }

    nonisolated private static func time(day: Int, hour: Int, minute: Int = 0) -> String {
        let calendar = Calendar.current
        let today = calendar.startOfDay(for: Date())
        let date = calendar.date(byAdding: .day, value: day, to: today) ?? today
        let time = calendar.date(bySettingHour: hour, minute: minute, second: 0, of: date) ?? date
        return ISO8601DateFormatter().string(from: time)
    }
}
