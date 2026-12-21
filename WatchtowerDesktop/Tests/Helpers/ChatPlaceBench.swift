import AppKit
@testable import ChatUI
import GRDB
import SwiftUI
import XCTest
@testable import WatchtowerDesktop
import WatchtowerCore

/// Feeds of the app's real screens in windows that are never shown, with the time and the windows' state set by hand.
@MainActor
final class ChatPlaceBench {
    let appState: AppState
    let store: ChatReadingPlaceStore
    /// What the windows' probes read; a window left out is in sight.
    private var sights: [ObjectIdentifier: ChatFeedSight.Window] = [:]
    private var isAppHidden = false
    private let center = NotificationCenter()
    private let clock = HandClock()
    private var windows: [NSWindow] = []

    init(pool: DatabasePool, appState: AppState? = nil) throws {
        let appState = appState ?? LinearConnectionDetailTests.wired().0
        self.appState = appState
        appState.databaseManager = DatabaseManager(pool: pool)
        store = try XCTUnwrap(appState.readingPlaceStore)
    }

    func close() {
        windows.forEach { $0.close() }
        windows = []
    }

    // MARK: - A screen

    @MainActor
    struct Screen {
        let window: NSWindow
        let host: NSView

        /// The feed's scroll view: the tallest content, so never the composer's field.
        var scroll: NSScrollView {
            get throws {
                let all = Self.all(NSScrollView.self, in: host)
                return try XCTUnwrap(all.max { ($0.documentView?.frame.height ?? 0) < ($1.documentView?.frame.height ?? 0) })
            }
        }

        /// How far the view is above the newest end.
        var offset: CGFloat { get throws { try scroll.contentView.bounds.origin.y } }

        /// The top of each "Message N." in view, from the feed's upper edge down.
        var texts: [Int: CGFloat] {
            get throws {
                let scroll = try scroll
                let view = scroll.convert(scroll.bounds, to: nil)
                var tops: [Int: CGFloat] = [:]
                for text in Self.all(NSTextView.self, in: scroll) where text.string.hasPrefix("Message ") {
                    let frame = text.convert(text.bounds, to: nil)
                    guard frame.intersects(view), let id = Int(text.string.dropFirst(8).prefix { $0.isNumber }) else { continue }
                    tops[id] = view.maxY - frame.maxY
                }
                return tops
            }
        }

        /// The first message in view.
        var top: Int? { get throws { try texts.min { $0.value < $1.value }?.key } }

        /// The screen's own text field.
        var field: PastingTextView { get throws { try XCTUnwrap(Self.all(PastingTextView.self, in: host).first) } }

        private static func all<V: NSView>(_ type: V.Type, in view: NSView) -> [V] {
            ((view as? V).map { [$0] } ?? []) + view.subviews.flatMap { all(type, in: $0) }
        }
    }

    func open(_ view: some View) async -> Screen {
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 800, height: 600), styleMask: [.titled],
                              backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        let reading = ChatFeedWindowReading(center: center, window: { [weak self] window in
            self?.sights[ObjectIdentifier(window)] ?? .init(isVisible: true, isMiniaturized: false, isUncovered: true)
        }, isAppHidden: { [weak self] in self?.isAppHidden ?? false })
        let time = ChatPlaceClock(schedule: clock.schedule) { [clock] in clock.date }
        let host = NSHostingView(rootView: view
            .environment(appState)
            .environment(\.chatFeedWindowReading, reading)
            .environment(\.chatPlaceClock, time))
        window.contentView = host
        windows.append(window)
        await settle()
        return Screen(window: window, host: host)
    }

    func close(_ screen: Screen) async {
        screen.window.contentView = nil
        await settle()
        screen.window.close()
        windows.removeAll { $0 === screen.window }
    }

    // MARK: - What the reader does

    /// Scrolls up as a wheel does, in steps, until the feed has noted where the reader stands.
    func scrollUp(_ screen: Screen, by steps: Int = 5, of points: CGFloat = 120) async throws {
        for _ in 0..<steps {
            let scroll = try screen.scroll
            scroll.contentView.scroll(to: NSPoint(x: 0, y: scroll.contentView.bounds.origin.y + points))
            scroll.reflectScrolledClipView(scroll.contentView)
            await settle()
        }
        await rest()
    }

    /// Scrolls up and stops with a message at the top. A place does not tell how much of the gap above a row was in view,
    /// so a feed left there opens with the row itself at the top.
    func scrollUpToAMessage(_ screen: Screen, of key: String) async throws {
        try await scrollUp(screen)
        if store.record(for: key)?.hidden == 0 { try await scrollUp(screen, by: 1, of: 30) }
        XCTAssertGreaterThan(try XCTUnwrap(store.record(for: key), key).hidden, 0, key)
    }

    func type(_ text: String, in screen: Screen) async throws {
        try screen.field.insertText(text, replacementRange: NSRange(location: NSNotFound, length: 0))
        await settle()
    }

    func setCovered(_ covered: Bool, _ screen: Screen) async {
        await setSight(.init(isVisible: true, isMiniaturized: false, isUncovered: !covered), of: screen,
                       telling: NSWindow.didChangeOcclusionStateNotification)
    }

    func setSight(
        _ sight: ChatFeedSight.Window,
        of screen: Screen,
        appHidden: Bool = false,
        telling name: Notification.Name,
        ofApp: Bool = false
    ) async {
        sights[ObjectIdentifier(screen.window)] = sight
        isAppHidden = appHidden
        center.post(name: name, object: ofApp ? nil : screen.window)
        await settle()
    }

    /// The names of all chats with a kept place.
    func keptKeys() throws -> [String] {
        store.flush()
        return try writtenKeys()
    }

    func writtenKeys() throws -> [String] {
        let key = ChatReadingPlaceStore.defaultsKey(scope: try XCTUnwrap(appState.databaseManager).dbPool.path)
        guard let data = AppState.isolatedDefaults.data(forKey: key) else { return [] }
        return try JSONDecoder().decode([String: ChatReadingPlaceRecord].self, from: data).keys.sorted()
    }

    // MARK: - Time

    /// Long enough for a capture, and for the opening to be over.
    func rest() async {
        await settle()
        clock.advance(5)
        await settle()
    }

    /// The run loop alone is not enough: an async test runs in a block of the main queue, which hands out no other
    /// block until the test waits.
    func settle() async {
        for _ in 0..<40 {
            await withCheckedContinuation { turn in DispatchQueue.main.async { turn.resume() } }
            for window in windows {
                window.contentView?.layoutSubtreeIfNeeded()
                window.displayIfNeeded()
            }
            RunLoop.main.run(until: Date().addingTimeInterval(0.005))
        }
    }

    /// Later than every message of a test, so all of them were written before an opening.
    @MainActor
    private final class HandClock {
        private(set) var date = Date(timeIntervalSince1970: 1_900_000_000)
        private var jobs: [(id: Int, due: Date, work: @MainActor () -> Void)] = []
        private var nextID = 0

        var schedule: ChatPlaceSchedule {
            { [self] seconds, work in
                nextID += 1
                let id = nextID
                jobs.append((id, date.addingTimeInterval(seconds), work))
                return { [self] in jobs.removeAll { $0.id == id } }
            }
        }

        func advance(_ seconds: TimeInterval) {
            date += seconds
            while let job = jobs.filter({ $0.due <= date }).min(by: { $0.due < $1.due }) {
                jobs.removeAll { $0.id == job.id }
                job.work()
            }
        }
    }
}

/// Holds what is asked for until the test lets it come.
@MainActor
final class HeldAnswer {
    private var waiters: [CheckedContinuation<Void, Never>] = []
    private var isOpen = false
    private(set) var asked = 0

    func wait() async {
        asked += 1
        guard !isOpen else { return }
        await withCheckedContinuation { waiters.append($0) }
    }

    func release() {
        isOpen = true
        waiters.forEach { $0.resume() }
        waiters = []
    }
}
